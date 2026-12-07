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
	"sort"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	"github.com/pabpereza/atalaya/internal/provider"
	"github.com/pabpereza/atalaya/internal/session"
)

const defaultMaxDuration = 30 * time.Minute

// AgentSessionReconciler gives each session a sandbox, a way for the BFF to
// reach its agent, and its phase. It is the only writer of the session's
// status: the rules are in internal/session.
type AgentSessionReconciler struct {
	client.Client
	Provider provider.SandboxProvider
	// Routes serves the way to each session's agent. Nil: the
	// platform runs without a gateway, and sessions cannot be talked to.
	Routes gateway.SessionGateway
	// Now is replaceable in tests.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentsessions,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=toolapprovals,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentsessions/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=extensions.agents.x-k8s.io,resources=sandboxclaims,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=pods,verbs=get

func terminal(p atalayav1.SessionPhase) bool { return session.Terminal(p) }

// release frees everything a session that is over was using: its sandbox
// and the way to it.
func (r *AgentSessionReconciler) release(ctx context.Context, s *atalayav1.AgentSession) error {
	if r.Routes != nil {
		if err := r.Routes.RemoveSession(ctx, s.Namespace, s.Name); err != nil {
			return err
		}
	}
	return r.Provider.ReleaseSession(ctx, s)
}

func (r *AgentSessionReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	var s atalayav1.AgentSession
	if err := r.Get(ctx, req.NamespacedName, &s); err != nil {
		if apierrors.IsNotFound(err) && r.Routes != nil {
			// The session is gone. Its sandbox goes with it (ownerReferences);
			// its route lives in the platform namespace, where it cannot be owned.
			return ctrl.Result{}, r.Routes.RemoveSession(ctx, req.Namespace, req.Name)
		}
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	now := r.Now()

	if terminal(s.Status.Phase) {
		return ctrl.Result{}, r.release(ctx, &s)
	}

	maxDuration := defaultMaxDuration
	if s.Spec.Limits.MaxDuration != nil {
		maxDuration = s.Spec.Limits.MaxDuration.Duration
	}
	deadline := s.CreationTimestamp.Add(maxDuration)
	observed := session.Observation{
		Current:         s.Status.Phase,
		TaskState:       s.Annotations[atalayav1.AnnotationTaskState],
		CancelRequested: s.Spec.CancelRequested,
		DeadlineReached: !now.Before(deadline),
		// A session started by an AgentSchedule has nobody to answer its
		// agent. The label is set only by the operator: an
		// admission policy keeps it from anybody else (config/admission).
		SingleTurn: s.Labels[atalayav1.LabelSchedule] != "",
	}

	// What ends a session ends it whatever else is going on: no sandbox is
	// asked for, and the one it has is freed.
	if phase, reason := session.Next(observed); terminal(phase) {
		return ctrl.Result{}, r.finish(ctx, &s, phase, reason, now)
	}

	var agent atalayav1.Agent
	if err := r.Get(ctx, types.NamespacedName{Namespace: s.Namespace, Name: s.Spec.Agent}, &agent); err != nil {
		if !apierrors.IsNotFound(err) {
			return ctrl.Result{}, err
		}
		s.Status.Phase = atalayav1.SessionPending
		r.setCondition(&s, "Ready", metav1.ConditionFalse, "AgentNotFound", "agent "+s.Spec.Agent+" does not exist")
		return ctrl.Result{RequeueAfter: 10 * time.Second}, r.updateStatus(ctx, &s)
	}

	st, err := r.Provider.EnsureSession(ctx, &s, &agent)
	if err != nil {
		r.setCondition(&s, "Ready", metav1.ConditionFalse, "SandboxError", err.Error())
		_ = r.updateStatus(ctx, &s)
		return ctrl.Result{}, err
	}
	s.Status.Sandbox = st.Sandbox
	observed.SandboxReady = st.Ready

	// Calls of the session that wait for a person.
	next := deadline
	if st.RetryAfter > 0 && now.Add(st.RetryAfter).Before(next) {
		next = now.Add(st.RetryAfter) // the provider's answer changes with time alone
	}
	s.Status.PendingApprovals = nil
	if st.Ready {
		pending, soonest, err := r.pendingApprovals(ctx, &s, now)
		if err != nil {
			return ctrl.Result{}, err
		}
		s.Status.PendingApprovals = pending
		observed.PendingApprovals = len(pending)
		if len(pending) > 0 && soonest.Before(next) {
			next = soonest // look again when the first of them expires
		}
	}

	// A budget that pauses its agents once it is exhausted (onExceeded: Pause)
	// pauses the session, and resumes it when the period ends or the budget
	// is raised.
	pausedBy := ""
	if st.Ready {
		paused, by, until, err := r.pausedByBudget(ctx, &agent, now)
		if err != nil {
			return ctrl.Result{}, err
		}
		switch {
		case paused:
			observed.Current, pausedBy = atalayav1.SessionPaused, by
			if until.Before(next) {
				next = until
			}
		case observed.Current == atalayav1.SessionPaused:
			observed.Current = atalayav1.SessionWorking
		}
	}

	phase, reason := session.Next(observed)
	if terminal(phase) {
		// Only a single-turn session gets here: its agent answered and waits
		// for a reply nobody will send.
		return ctrl.Result{}, r.finish(ctx, &s, phase, reason, now)
	}
	s.Status.Phase = phase
	if st.Ready {
		if s.Status.StartedAt == nil {
			s.Status.StartedAt = &metav1.Time{Time: now}
			logger.Info("session started", "sandbox", st.Sandbox, "startup", now.Sub(s.CreationTimestamp.Time).Round(time.Millisecond).String())
		}
		message := readyMessage(phase)
		if st.Message != "" {
			// Ready with a caveat: the agent never listened (see SessionState).
			message += " (" + st.Message + ")"
		}
		r.setCondition(&s, "Ready", metav1.ConditionTrue, reason, message)
	} else {
		r.setCondition(&s, "Ready", metav1.ConditionFalse, reason, st.Message)
	}
	if phase == atalayav1.SessionPaused && pausedBy != "" {
		r.setCondition(&s, "Ready", metav1.ConditionFalse, "BudgetExceeded", "paused: budget "+pausedBy+" is exhausted for this period")
	}

	// The way to the agent, once the sandbox is where it will be.
	routePending := false
	if r.Routes != nil {
		routePending = r.route(ctx, &s, st)
	}
	if err := r.updateStatus(ctx, &s); err != nil {
		return ctrl.Result{}, err
	}
	if routePending {
		return ctrl.Result{RequeueAfter: gatewayPending}, nil
	}
	return ctrl.Result{RequeueAfter: max(next.Sub(now), time.Second)}, nil
}

func readyMessage(phase atalayav1.SessionPhase) string {
	switch phase {
	case atalayav1.SessionAwaitingInput:
		return "the agent waits for a message"
	case atalayav1.SessionAwaitingApproval:
		return "a tool call waits for approval"
	case atalayav1.SessionPaused:
		return "the session is paused"
	}
	return "the sandbox is running"
}

// route keeps the gateway's way to the session's agent and reports it in
// the Routed condition. It returns true while the route is not served yet.
func (r *AgentSessionReconciler) route(ctx context.Context, s *atalayav1.AgentSession, st provider.SessionState) bool {
	if !st.Ready || st.Address == "" {
		r.setCondition(s, atalayav1.ConditionRouted, metav1.ConditionFalse, gateway.ReasonPending, "waiting for the sandbox")
		return false // the sandbox's own changes bring the session back here
	}
	status, err := r.Routes.EnsureSession(ctx, gateway.SessionRoute{Namespace: s.Namespace, Name: s.Name, Address: st.Address, Port: gateway.AgentPort})
	switch {
	case err != nil:
		log.FromContext(ctx).Error(err, "serving the session's route")
		r.setCondition(s, atalayav1.ConditionRouted, metav1.ConditionFalse, gateway.ReasonGatewayError, err.Error())
		return true
	case !status.Ready:
		r.setCondition(s, atalayav1.ConditionRouted, metav1.ConditionFalse, status.Reason, status.Message)
		return true
	}
	r.setCondition(s, atalayav1.ConditionRouted, metav1.ConditionTrue, gateway.ReasonProgrammed, status.Message)
	return false
}

// finish ends a session: it frees what the session held and records why.
func (r *AgentSessionReconciler) finish(ctx context.Context, s *atalayav1.AgentSession, phase atalayav1.SessionPhase, reason string, now time.Time) error {
	if err := r.release(ctx, s); err != nil {
		return err
	}
	message := map[string]string{
		session.ReasonTaskCompleted:   "the agent completed its task",
		session.ReasonTaskFailed:      "the agent's task failed",
		session.ReasonTaskRejected:    "the agent rejected the task",
		session.ReasonTaskCanceled:    "the task was cancelled",
		session.ReasonCancelRequested: "cancellation was requested (spec.cancelRequested)",
		session.ReasonMaxDuration:     "the session reached its maximum duration",
		session.ReasonSingleTurnDone:  "scheduled run: the agent answered and nobody will reply, so the session is over",
	}[reason]
	if detail := s.Annotations[atalayav1.AnnotationTaskMessage]; detail != "" && (reason == session.ReasonTaskFailed || reason == session.ReasonTaskRejected) {
		message += ": " + detail
	}
	s.Status.Phase = phase
	s.Status.CompletedAt = &metav1.Time{Time: now}
	s.Status.PendingApprovals = nil
	r.setCondition(s, "Ready", metav1.ConditionFalse, reason, message)
	apimeta.RemoveStatusCondition(&s.Status.Conditions, atalayav1.ConditionRouted)
	log.FromContext(ctx).Info("session ended", "phase", phase, "reason", reason)
	return r.updateStatus(ctx, s)
}

// pendingApprovals lists the session's approval requests nobody has decided
// yet, oldest first, and when the first of them expires.
func (r *AgentSessionReconciler) pendingApprovals(ctx context.Context, s *atalayav1.AgentSession, now time.Time) ([]atalayav1.PendingApproval, time.Time, error) {
	var list atalayav1.ToolApprovalList
	if err := r.List(ctx, &list, client.InNamespace(s.Namespace), client.MatchingLabels{atalayav1.LabelSession: s.Name}); err != nil {
		return nil, time.Time{}, err
	}
	sort.Slice(list.Items, func(i, j int) bool {
		a, b := &list.Items[i], &list.Items[j]
		if !a.CreationTimestamp.Equal(&b.CreationTimestamp) {
			return a.CreationTimestamp.Before(&b.CreationTimestamp)
		}
		return a.Name < b.Name
	})
	var pending []atalayav1.PendingApproval
	var soonest time.Time
	for i := range list.Items {
		ta := &list.Items[i]
		if ta.Spec.Session != s.Name || !pendingApproval(ta, now) {
			continue
		}
		pending = append(pending, atalayav1.PendingApproval{
			Name: ta.Name, Connector: ta.Spec.Connector, Tool: ta.Spec.Tool, ExpiresAt: ta.Spec.ExpiresAt.DeepCopy(),
		})
		if soonest.IsZero() || ta.Spec.ExpiresAt.Time.Before(soonest) {
			soonest = ta.Spec.ExpiresAt.Time
		}
	}
	return pending, soonest, nil
}

func (r *AgentSessionReconciler) setCondition(s *atalayav1.AgentSession, t string, st metav1.ConditionStatus, reason, msg string) {
	apimeta.SetStatusCondition(&s.Status.Conditions, metav1.Condition{Type: t, Status: st, Reason: reason, Message: msg, ObservedGeneration: s.Generation})
}

// updateStatus returns conflicts too: the reconcile is retried with a fresh
// read instead of leaving an outdated status behind.
func (r *AgentSessionReconciler) updateStatus(ctx context.Context, s *atalayav1.AgentSession) error {
	return r.Status().Update(ctx, s)
}

func (r *AgentSessionReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Now == nil {
		r.Now = time.Now
	}
	// An approval request that appears, is decided or goes away changes the
	// status of its session.
	approvals := handler.EnqueueRequestsFromMapFunc(func(_ context.Context, o client.Object) []reconcile.Request {
		ta, ok := o.(*atalayav1.ToolApproval)
		if !ok || ta.Spec.Session == "" {
			return nil
		}
		return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: ta.Namespace, Name: ta.Spec.Session}}}
	})
	b := ctrl.NewControllerManagedBy(mgr).For(&atalayav1.AgentSession{}).Named("agentsession").
		Watches(&atalayav1.ToolApproval{}, approvals).
		Watches(&atalayav1.Budget{}, r.sessionsOfBudget())
	for _, o := range r.Provider.SessionObjects() {
		b = b.Owns(o)
	}
	return b.Complete(r)
}
