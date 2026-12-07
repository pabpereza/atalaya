/*
Copyright 2026 Pablo Pérez.

Part of Atalaya, developed as the Trabajo Fin de Estudios (bachelor's thesis)
of the Grado en Ingeniería Informática at UNIR (Universidad Internacional de
La Rioja). Author: Pablo Pérez.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/session"
)

// Reasons of the Ready condition of an AgentSchedule.
const (
	ReasonScheduled       = "Scheduled"
	ReasonSuspended       = "Suspended"
	ReasonInvalidSchedule = "InvalidSchedule"
	ReasonInvalidTimeZone = "InvalidTimeZone"
	ReasonAgentNotFound   = "AgentNotFound"
	ReasonNameTaken       = "SessionNameTaken"
)

const (
	defaultHistoryLimit = 5
	// maxStartingDelay bounds how late a run may start. A run is started only
	// if it is due no longer ago than its own period (the time to the run
	// after it) and never more than this: a reconcile that comes a few
	// seconds late, or an operator that restarts or changes leader, still
	// starts the run; one that was down for longer does not recover what it
	// missed. The missed run is only recorded in
	// status.lastScheduleTime, so that it is not started later either.
	maxStartingDelay = 5 * time.Minute
)

// cronParser reads five-field expressions and the descriptors. Which
// descriptors are accepted is decided in parseSchedule: the parser would
// also take @every, @yearly and @midnight.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow | cron.Descriptor)

var allowedDescriptors = map[string]bool{"@hourly": true, "@daily": true, "@weekly": true, "@monthly": true}

// parseSchedule turns the schedule and time zone of an AgentSchedule into a
// cron schedule. On error it returns the reason of the Ready condition too.
func parseSchedule(spec atalayav1.AgentScheduleSpec) (cron.Schedule, *time.Location, string, error) {
	expr := strings.TrimSpace(spec.Schedule)
	switch {
	case strings.HasPrefix(expr, "@"):
		if !allowedDescriptors[expr] {
			return nil, nil, ReasonInvalidSchedule, fmt.Errorf("%q is not supported: use a five-field cron expression or one of @hourly, @daily, @weekly, @monthly", expr)
		}
	case strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ="):
		// The cron library would take a time zone inside the expression; the
		// API has a field for it, and only one place may say it.
		return nil, nil, ReasonInvalidSchedule, fmt.Errorf("the time zone goes in spec.timeZone, not in the expression")
	case len(strings.Fields(expr)) != 5:
		return nil, nil, ReasonInvalidSchedule, fmt.Errorf("%q is not a five-field cron expression (minute hour day-of-month month day-of-week)", expr)
	}
	sched, err := cronParser.Parse(expr)
	if err != nil {
		return nil, nil, ReasonInvalidSchedule, fmt.Errorf("invalid cron expression %q: %v", expr, err)
	}
	loc := time.UTC
	if spec.TimeZone != "" {
		// time.LoadLocation also takes "Local" and paths: only IANA names are meant.
		if spec.TimeZone == "Local" || strings.HasPrefix(spec.TimeZone, "/") || strings.Contains(spec.TimeZone, "..") {
			return nil, nil, ReasonInvalidTimeZone, fmt.Errorf("unknown time zone %q: use an IANA name such as Europe/Madrid", spec.TimeZone)
		}
		if loc, err = time.LoadLocation(spec.TimeZone); err != nil {
			return nil, nil, ReasonInvalidTimeZone, fmt.Errorf("unknown time zone %q: use an IANA name such as Europe/Madrid", spec.TimeZone)
		}
	}
	return sched, loc, "", nil
}

// lastDue is the most recent time the schedule was due, after earliest and
// no later than now, or zero if there is none. It looks back in growing
// windows so that a schedule that runs every minute and has not run for a
// year costs a handful of steps, not half a million.
func lastDue(sched cron.Schedule, loc *time.Location, earliest, now time.Time) time.Time {
	for _, window := range []time.Duration{time.Minute, time.Hour, 24 * time.Hour, 32 * 24 * time.Hour, 366 * 24 * time.Hour} {
		start := now.Add(-window)
		if start.Before(earliest) {
			start = earliest
		}
		last := time.Time{}
		for t := sched.Next(start.In(loc)); !t.IsZero() && !t.After(now); t = sched.Next(t) {
			last = t
		}
		if !last.IsZero() || !start.After(earliest) {
			return last
		}
	}
	return time.Time{} // nothing in a year (29 February, say): nothing missed worth recording
}

// scheduledSessionName is the name of the session of a run: the schedule's
// name and the minute the run was due, in Unix minutes. Two reconciles of
// the same run give the same name, so the second finds the session made.
// It fits a label value (63 characters), as the sandbox's objects need.
func scheduledSessionName(schedule string, due time.Time) string {
	suffix := "-" + strconv.FormatInt(due.Unix()/60, 10)
	if len(schedule)+len(suffix) <= 63 {
		return schedule + suffix
	}
	// Two long names with the same beginning must not meet: the hash of the
	// whole name tells them apart.
	sum := sha256.Sum256([]byte(schedule))
	hash := "-" + hex.EncodeToString(sum[:])[:6]
	prefix := strings.TrimRight(schedule[:63-len(suffix)-len(hash)], "-.")
	return prefix + hash + suffix
}

// AgentScheduleReconciler starts the runs of each AgentSchedule as
// AgentSessions. It grants nothing: the sessions it creates go
// through the same grants, egress policies, budgets and approvals as those
// of a person.
type AgentScheduleReconciler struct {
	client.Client
	// Now is replaceable in tests.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentschedules,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentschedules/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentsessions,verbs=get;list;watch;create;delete;patch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agents,verbs=get;list;watch

func (r *AgentScheduleReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	var sc atalayav1.AgentSchedule
	if err := r.Get(ctx, req.NamespacedName, &sc); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if sc.DeletionTimestamp != nil {
		return ctrl.Result{}, nil // its sessions go with it (ownerReferences)
	}
	now := r.Now()

	active, finished, byName, err := r.sessionsOf(ctx, &sc)
	if err != nil {
		return ctrl.Result{}, err
	}
	// The history is kept whatever else is wrong with the schedule.
	if err := r.prune(ctx, &sc, finished); err != nil {
		return ctrl.Result{}, err
	}
	sc.Status.ObservedGeneration = sc.Generation
	sc.Status.Active = names(active)

	sched, loc, reason, err := parseSchedule(sc.Spec)
	if err != nil {
		sc.Status.NextScheduleTime = nil
		r.setReady(&sc, metav1.ConditionFalse, reason, err.Error())
		return ctrl.Result{}, r.Status().Update(ctx, &sc) // a change of spec brings it back
	}
	var agent atalayav1.Agent
	if err := r.Get(ctx, types.NamespacedName{Namespace: sc.Namespace, Name: sc.Spec.Agent}, &agent); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		// The agent is looked up in the schedule's namespace only: a schedule
		// cannot run the agent of another team.
		sc.Status.NextScheduleTime = nil
		r.setReady(&sc, metav1.ConditionFalse, ReasonAgentNotFound, fmt.Sprintf("agent %q does not exist in namespace %s", sc.Spec.Agent, sc.Namespace))
		return ctrl.Result{}, r.Status().Update(ctx, &sc) // the agent's creation brings it back
	}
	if sc.Spec.Suspend {
		sc.Status.NextScheduleTime = nil
		r.setReady(&sc, metav1.ConditionTrue, ReasonSuspended, "suspended: no new runs start")
		return ctrl.Result{}, r.Status().Update(ctx, &sc)
	}

	earliest := sc.CreationTimestamp.Time
	if sc.Status.LastScheduleTime != nil && sc.Status.LastScheduleTime.After(earliest) {
		earliest = sc.Status.LastScheduleTime.Time
	}
	message := ""
	if due := lastDue(sched, loc, earliest, now); !due.IsZero() {
		delay := min(sched.Next(due).Sub(due), maxStartingDelay)
		switch {
		case now.Sub(due) > delay:
			message = fmt.Sprintf("; the run due at %s was missed and not started", due.UTC().Format(time.RFC3339))
			logger.Info("scheduled run missed", "due", due)
			sc.Status.LastScheduleTime = &metav1.Time{Time: due}
		default:
			started, note, err := r.run(ctx, &sc, due, active, byName)
			if err != nil {
				return ctrl.Result{}, err
			}
			if note == ReasonNameTaken {
				sc.Status.NextScheduleTime = nil
				r.setReady(&sc, metav1.ConditionFalse, ReasonNameTaken,
					fmt.Sprintf("session %s exists and does not belong to this schedule: the run due at %s did not start", scheduledSessionName(sc.Name, due), due.UTC().Format(time.RFC3339)))
				sc.Status.LastScheduleTime = &metav1.Time{Time: due}
				if err := r.Status().Update(ctx, &sc); err != nil {
					return ctrl.Result{}, err
				}
				return r.requeue(sched, loc, now), nil
			}
			message = note
			sc.Status.LastScheduleTime = &metav1.Time{Time: due}
			if started != "" {
				sc.Status.LastSession = started
				// Sessions cancelled by Replace stay in the list until they end.
				sc.Status.Active = insertSorted(sc.Status.Active, started)
			}
		}
	}

	next := sched.Next(now.In(loc))
	if next.IsZero() {
		sc.Status.NextScheduleTime = nil
		r.setReady(&sc, metav1.ConditionTrue, ReasonScheduled, "the expression has no run in the next five years"+message)
		return ctrl.Result{}, r.Status().Update(ctx, &sc)
	}
	sc.Status.NextScheduleTime = &metav1.Time{Time: next}
	r.setReady(&sc, metav1.ConditionTrue, ReasonScheduled, "next run at "+next.UTC().Format(time.RFC3339)+message)
	if err := r.Status().Update(ctx, &sc); err != nil {
		return ctrl.Result{}, err
	}
	return r.requeue(sched, loc, now), nil
}

// requeue comes back when the next run is due.
func (r *AgentScheduleReconciler) requeue(sched cron.Schedule, loc *time.Location, now time.Time) ctrl.Result {
	next := sched.Next(now.In(loc))
	if next.IsZero() {
		return ctrl.Result{}
	}
	return ctrl.Result{RequeueAfter: max(next.Sub(now), time.Second)}
}

// run starts the run due at the given time, as the concurrency policy says.
// It returns the session it created (empty if none) and a note for the
// Ready condition, or ReasonNameTaken if a session of someone else holds the
// run's name.
func (r *AgentScheduleReconciler) run(ctx context.Context, sc *atalayav1.AgentSchedule, due time.Time, active []*atalayav1.AgentSession, byName map[string]*atalayav1.AgentSession) (string, string, error) {
	logger := log.FromContext(ctx)
	name := scheduledSessionName(sc.Name, due)
	if _, done := byName[name]; done {
		return "", "", nil // this run started already
	}
	policy := sc.Spec.ConcurrencyPolicy
	if policy == "" {
		policy = atalayav1.ConcurrencyForbid
	}
	switch {
	case policy == atalayav1.ConcurrencyForbid && len(active) > 0:
		logger.Info("scheduled run skipped: the previous one is still active", "due", due, "active", names(active))
		return "", fmt.Sprintf("; the run due at %s was skipped because %s is still active (concurrencyPolicy Forbid)", due.UTC().Format(time.RFC3339), active[0].Name), nil
	case policy == atalayav1.ConcurrencyReplace:
		// Cancelling is declarative (spec.cancelRequested): the session
		// controller ends the session and frees its sandbox.
		for _, s := range active {
			if s.Spec.CancelRequested {
				continue
			}
			patch := client.MergeFrom(s.DeepCopy())
			s.Spec.CancelRequested = true
			if err := r.Patch(ctx, s, patch); err != nil && !apierrors.IsNotFound(err) {
				return "", "", err
			}
			logger.Info("scheduled session cancelled to make way for the next run", "session", s.Name)
		}
	}

	s := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: sc.Namespace,
			Name:      name,
			Labels:    map[string]string{atalayav1.LabelSchedule: sc.Name},
		},
		Spec: atalayav1.AgentSessionSpec{
			Agent:  sc.Spec.Agent,
			Input:  sc.Spec.Input,
			Limits: *sc.Spec.Limits.DeepCopy(),
		},
	}
	if err := controllerutil.SetControllerReference(sc, s, r.Scheme()); err != nil {
		return "", "", err
	}
	if err := r.Create(ctx, s); err != nil {
		if !apierrors.IsAlreadyExists(err) {
			return "", "", err
		}
		// Made by an earlier reconcile whose status update was lost, or by
		// somebody else who took the name first.
		var existing atalayav1.AgentSession
		if err := r.Get(ctx, client.ObjectKeyFromObject(s), &existing); err != nil {
			return "", "", err
		}
		if !metav1.IsControlledBy(&existing, sc) {
			return "", ReasonNameTaken, nil
		}
		return "", "", nil
	}
	logger.Info("scheduled run started", "due", due, "session", name)
	return name, "", nil
}

// sessionsOf lists the sessions of the schedule: those it controls, active
// and finished (oldest first). A session that merely carries the label is
// not one of them, so it is neither counted nor deleted.
func (r *AgentScheduleReconciler) sessionsOf(ctx context.Context, sc *atalayav1.AgentSchedule) (active, finished []*atalayav1.AgentSession, byName map[string]*atalayav1.AgentSession, err error) {
	var list atalayav1.AgentSessionList
	if err := r.List(ctx, &list, client.InNamespace(sc.Namespace), client.MatchingLabels{atalayav1.LabelSchedule: sc.Name}); err != nil {
		return nil, nil, nil, err
	}
	byName = map[string]*atalayav1.AgentSession{}
	for i := range list.Items {
		s := &list.Items[i]
		if !metav1.IsControlledBy(s, sc) {
			continue
		}
		byName[s.Name] = s
		if s.DeletionTimestamp != nil {
			continue
		}
		if session.Terminal(s.Status.Phase) {
			finished = append(finished, s)
		} else {
			active = append(active, s)
		}
	}
	sort.Slice(active, func(i, j int) bool { return active[i].Name < active[j].Name })
	sort.Slice(finished, func(i, j int) bool {
		a, b := finished[i], finished[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name // same second: the minute in the name orders them
	})
	return active, finished, byName, nil
}

// prune deletes the oldest finished sessions beyond spec.historyLimit.
func (r *AgentScheduleReconciler) prune(ctx context.Context, sc *atalayav1.AgentSchedule, finished []*atalayav1.AgentSession) error {
	limit := defaultHistoryLimit
	if sc.Spec.HistoryLimit != nil {
		limit = int(max(*sc.Spec.HistoryLimit, 0))
	}
	for i := 0; i < len(finished)-limit; i++ {
		if err := r.Delete(ctx, finished[i], client.PropagationPolicy(metav1.DeletePropagationBackground)); client.IgnoreNotFound(err) != nil {
			return err
		}
		log.FromContext(ctx).Info("finished scheduled session deleted (historyLimit)", "session", finished[i].Name)
	}
	return nil
}

func (r *AgentScheduleReconciler) setReady(sc *atalayav1.AgentSchedule, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&sc.Status.Conditions, metav1.Condition{
		Type: atalayav1.ConditionReady, Status: status, Reason: reason, Message: message, ObservedGeneration: sc.Generation,
	})
}

func names(sessions []*atalayav1.AgentSession) []string {
	var out []string
	for _, s := range sessions {
		out = append(out, s.Name)
	}
	return out
}

func insertSorted(list []string, name string) []string {
	for _, n := range list {
		if n == name {
			return list
		}
	}
	list = append(list, name)
	sort.Strings(list)
	return list
}

func (r *AgentScheduleReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Now == nil {
		r.Now = time.Now
	}
	// An Agent that appears or goes away changes the schedules that name it.
	agents := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var list atalayav1.AgentScheduleList
		if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace())); err != nil {
			return nil
		}
		var reqs []reconcile.Request
		for _, sc := range list.Items {
			if sc.Spec.Agent == o.GetName() {
				reqs = append(reqs, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&sc)})
			}
		}
		return reqs
	})
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.AgentSchedule{}).Named("agentschedule").
		Owns(&atalayav1.AgentSession{}).
		Watches(&atalayav1.Agent{}, agents).
		Complete(r)
}
