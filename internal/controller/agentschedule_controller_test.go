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
	"regexp"
	"strings"
	"testing"
	"time"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/session"
)

// scheduleWorld is an AgentSchedule under its controller, with a clock the
// test moves.
type scheduleWorld struct {
	t   *testing.T
	c   client.Client
	r   *AgentScheduleReconciler
	sc  *atalayav1.AgentSchedule
	now time.Time
}

var scheduleCreated = time.Date(2026, 12, 1, 9, 58, 0, 0, time.UTC)

func newScheduleWorld(t *testing.T, mutate func(*atalayav1.AgentSchedule), objs ...client.Object) *scheduleWorld {
	t.Helper()
	sc := &atalayav1.AgentSchedule{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "nightly", UID: "uid-nightly", Generation: 1, CreationTimestamp: metav1.NewTime(scheduleCreated)},
		Spec: atalayav1.AgentScheduleSpec{
			Agent: "a", Input: "Summarise last night's alerts", Schedule: "*/5 * * * *",
			ConcurrencyPolicy: atalayav1.ConcurrencyForbid,
			Limits:            atalayav1.SessionLimits{MaxDuration: &metav1.Duration{Duration: 10 * time.Minute}},
		},
	}
	if mutate != nil {
		mutate(sc)
	}
	objs = append(objs, sc)
	w := &scheduleWorld{t: t, sc: sc, now: time.Date(2026, 12, 1, 10, 0, 10, 0, time.UTC)}
	w.c = governanceClient(t, objs...)
	w.r = &AgentScheduleReconciler{Client: w.c, Now: func() time.Time { return w.now }}
	return w
}

func (w *scheduleWorld) reconcile() (atalayav1.AgentSchedule, time.Duration) {
	w.t.Helper()
	res, err := w.r.Reconcile(context.Background(), request(w.sc))
	if err != nil {
		w.t.Fatal(err)
	}
	var got atalayav1.AgentSchedule
	if err := w.c.Get(context.Background(), client.ObjectKeyFromObject(w.sc), &got); err != nil {
		w.t.Fatal(err)
	}
	return got, res.RequeueAfter
}

// sessions lists every session of the namespace, whoever made it.
func (w *scheduleWorld) sessions() []atalayav1.AgentSession {
	w.t.Helper()
	var list atalayav1.AgentSessionList
	if err := w.c.List(context.Background(), &list); err != nil {
		w.t.Fatal(err)
	}
	return list.Items
}

func (w *scheduleWorld) setPhase(name string, phase atalayav1.SessionPhase) {
	w.t.Helper()
	var s atalayav1.AgentSession
	if err := w.c.Get(context.Background(), types.NamespacedName{Namespace: "team-sre", Name: name}, &s); err != nil {
		w.t.Fatal(err)
	}
	s.Status.Phase = phase
	if err := w.c.Status().Update(context.Background(), &s); err != nil {
		w.t.Fatal(err)
	}
}

func at(hour, minute int) time.Time { return time.Date(2026, 12, 1, hour, minute, 0, 0, time.UTC) }

func ready(t *testing.T, sc atalayav1.AgentSchedule) *metav1.Condition {
	t.Helper()
	c := apimeta.FindStatusCondition(sc.Status.Conditions, atalayav1.ConditionReady)
	if c == nil {
		t.Fatalf("no Ready condition: %+v", sc.Status)
	}
	return c
}

func TestScheduleStartsOneSessionPerRun(t *testing.T) {
	w := newScheduleWorld(t, func(sc *atalayav1.AgentSchedule) { sc.Spec.ConcurrencyPolicy = atalayav1.ConcurrencyAllow }, labelledAgent("team-sre", "a", "responder"))
	got, requeue := w.reconcile()
	sessions := w.sessions()
	if len(sessions) != 1 {
		t.Fatalf("run due at 10:00: %d sessions", len(sessions))
	}
	s := sessions[0]
	if want := scheduledSessionName("nightly", at(10, 0)); s.Name != want {
		t.Errorf("session name %q, want %q", s.Name, want)
	}
	if s.Spec.Agent != "a" || s.Spec.Input != "Summarise last night's alerts" || s.Spec.Limits.MaxDuration.Duration != 10*time.Minute {
		t.Errorf("session spec: %+v", s.Spec)
	}
	if s.Labels[atalayav1.LabelSchedule] != "nightly" {
		t.Errorf("labels: %v", s.Labels)
	}
	if owner := metav1.GetControllerOf(&s); owner == nil || owner.Kind != "AgentSchedule" || owner.Name != "nightly" || owner.UID != "uid-nightly" {
		t.Errorf("controller reference: %+v", owner)
	}
	if !got.Status.LastScheduleTime.Equal(ptr.To(metav1.NewTime(at(10, 0)))) || !got.Status.NextScheduleTime.Equal(ptr.To(metav1.NewTime(at(10, 5)))) {
		t.Errorf("last %v, next %v", got.Status.LastScheduleTime, got.Status.NextScheduleTime)
	}
	if got.Status.LastSession != s.Name || len(got.Status.Active) != 1 || got.Status.Active[0] != s.Name || got.Status.ObservedGeneration != 1 {
		t.Errorf("status: %+v", got.Status)
	}
	if c := ready(t, got); c.Status != metav1.ConditionTrue || c.Reason != ReasonScheduled {
		t.Errorf("Ready: %+v", c)
	}
	if requeue != at(10, 5).Sub(w.now) {
		t.Errorf("requeue after %s, want the time to the next run", requeue)
	}

	// Reconciling again, now or a little later, starts nothing more.
	w.reconcile()
	w.now = w.now.Add(30 * time.Second)
	w.reconcile()
	if n := len(w.sessions()); n != 1 {
		t.Fatalf("reconciling the same run again: %d sessions", n)
	}
	// A status that was lost (the update after creating the session failed)
	// does not start the run twice either.
	got, _ = w.reconcile()
	got.Status.LastScheduleTime = nil
	if err := w.c.Status().Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	w.reconcile()
	if n := len(w.sessions()); n != 1 {
		t.Fatalf("with the status lost: %d sessions", n)
	}

	// The next run, with Allow, starts alongside the active one.
	w.now = at(10, 5).Add(2 * time.Second)
	got, _ = w.reconcile()
	if n := len(w.sessions()); n != 2 || len(got.Status.Active) != 2 || got.Status.LastSession != scheduledSessionName("nightly", at(10, 5)) {
		t.Fatalf("second run: %d sessions, status %+v", n, got.Status)
	}
}

func TestScheduleHonoursItsTimeZone(t *testing.T) {
	w := newScheduleWorld(t, func(sc *atalayav1.AgentSchedule) {
		sc.Spec.Schedule, sc.Spec.TimeZone = "0 8 * * *", "Europe/Madrid"
	}, labelledAgent("team-sre", "a", "responder"))
	got, _ := w.reconcile()
	// 08:00 in Madrid in December is 07:00 UTC; at 10:00 UTC today's has passed.
	if want := time.Date(2026, 12, 2, 7, 0, 0, 0, time.UTC); !got.Status.NextScheduleTime.Time.Equal(want) {
		t.Errorf("next run %v, want %v", got.Status.NextScheduleTime, want)
	}
	if n := len(w.sessions()); n != 0 {
		t.Errorf("no run was due: %d sessions", n)
	}
	w = newScheduleWorld(t, func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "@daily" }, labelledAgent("team-sre", "a", "responder"))
	got, _ = w.reconcile()
	if want := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC); !got.Status.NextScheduleTime.Time.Equal(want) {
		t.Errorf("@daily without a time zone: next run %v, want midnight UTC", got.Status.NextScheduleTime)
	}
}

func TestScheduleForbidSkipsWhileActive(t *testing.T) {
	w := newScheduleWorld(t, nil, labelledAgent("team-sre", "a", "responder"))
	w.reconcile()
	first := scheduledSessionName("nightly", at(10, 0))
	w.setPhase(first, atalayav1.SessionWorking)

	w.now = at(10, 5).Add(time.Second)
	got, _ := w.reconcile()
	if n := len(w.sessions()); n != 1 {
		t.Fatalf("Forbid with a run active: %d sessions", n)
	}
	if c := ready(t, got); !strings.Contains(c.Message, "skipped") || !got.Status.LastScheduleTime.Time.Equal(at(10, 5)) {
		t.Errorf("the skipped run must be recorded: %+v, last %v", c, got.Status.LastScheduleTime)
	}
	// Skipped is skipped: the run does not start when the active one ends.
	w.setPhase(first, atalayav1.SessionCompleted)
	w.now = at(10, 6)
	got, _ = w.reconcile()
	if n := len(w.sessions()); n != 1 || len(got.Status.Active) != 0 {
		t.Fatalf("after the active run ended: %d sessions, active %v", n, got.Status.Active)
	}
	w.now = at(10, 10).Add(time.Second)
	w.reconcile()
	if n := len(w.sessions()); n != 2 {
		t.Fatalf("the next run once nothing is active: %d sessions", n)
	}
}

func TestScheduleReplaceCancelsTheActiveRun(t *testing.T) {
	w := newScheduleWorld(t, func(sc *atalayav1.AgentSchedule) { sc.Spec.ConcurrencyPolicy = atalayav1.ConcurrencyReplace }, labelledAgent("team-sre", "a", "responder"))
	w.reconcile()
	first := scheduledSessionName("nightly", at(10, 0))
	w.setPhase(first, atalayav1.SessionAwaitingApproval)
	w.now = at(10, 5).Add(time.Second)
	got, _ := w.reconcile()
	var old atalayav1.AgentSession
	if err := w.c.Get(context.Background(), types.NamespacedName{Namespace: "team-sre", Name: first}, &old); err != nil {
		t.Fatal(err)
	}
	if !old.Spec.CancelRequested {
		t.Error("Replace must cancel the active run (spec.cancelRequested)")
	}
	second := scheduledSessionName("nightly", at(10, 5))
	if n := len(w.sessions()); n != 2 || got.Status.LastSession != second {
		t.Fatalf("Replace: %d sessions, last %q", n, got.Status.LastSession)
	}
	// Until it ends, the cancelled run is still active.
	if strings.Join(got.Status.Active, ",") != first+","+second {
		t.Errorf("active: %v", got.Status.Active)
	}
}

func TestSuspendedScheduleStartsNothing(t *testing.T) {
	w := newScheduleWorld(t, func(sc *atalayav1.AgentSchedule) { sc.Spec.Suspend = true }, labelledAgent("team-sre", "a", "responder"))
	got, requeue := w.reconcile()
	if n := len(w.sessions()); n != 0 {
		t.Fatalf("suspended: %d sessions", n)
	}
	if c := ready(t, got); c.Reason != ReasonSuspended || got.Status.NextScheduleTime != nil || requeue != 0 {
		t.Errorf("suspended: %+v, next %v, requeue %s", c, got.Status.NextScheduleTime, requeue)
	}
	// Resumed within the run's starting window, the run due starts.
	got.Spec.Suspend = false
	if err := w.c.Update(context.Background(), &got); err != nil {
		t.Fatal(err)
	}
	w.reconcile()
	if n := len(w.sessions()); n != 1 {
		t.Fatalf("resumed: %d sessions", n)
	}
}

func TestInvalidScheduleStartsNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*atalayav1.AgentSchedule)
		reason string
	}{
		{"@every (rejected by the API too)", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "@every 1s" }, ReasonInvalidSchedule},
		{"@every with leading space", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = " @every 1m" }, ReasonInvalidSchedule},
		{"@yearly is not one of the four", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "@yearly" }, ReasonInvalidSchedule},
		{"four fields", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "* * * *" }, ReasonInvalidSchedule},
		{"six fields (seconds)", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "* * * * * *" }, ReasonInvalidSchedule},
		{"minute out of range", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "61 * * * *" }, ReasonInvalidSchedule},
		{"time zone inside the expression", func(sc *atalayav1.AgentSchedule) { sc.Spec.Schedule = "CRON_TZ=UTC * * * * *" }, ReasonInvalidSchedule},
		{"unknown time zone", func(sc *atalayav1.AgentSchedule) { sc.Spec.TimeZone = "Mars/Olympus_Mons" }, ReasonInvalidTimeZone},
		{"the operator's local time", func(sc *atalayav1.AgentSchedule) { sc.Spec.TimeZone = "Local" }, ReasonInvalidTimeZone},
		{"a path", func(sc *atalayav1.AgentSchedule) { sc.Spec.TimeZone = "../../etc/passwd" }, ReasonInvalidTimeZone},
		{"missing agent", func(sc *atalayav1.AgentSchedule) { sc.Spec.Agent = "nobody" }, ReasonAgentNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newScheduleWorld(t, tc.mutate, labelledAgent("team-sre", "a", "responder"))
			got, requeue := w.reconcile()
			c := ready(t, got)
			if c.Status != metav1.ConditionFalse || c.Reason != tc.reason || c.Message == "" {
				t.Errorf("Ready: %+v, want False/%s with a message", c, tc.reason)
			}
			if n := len(w.sessions()); n != 0 || got.Status.NextScheduleTime != nil || requeue != 0 {
				t.Errorf("%d sessions, next %v, requeue %s", n, got.Status.NextScheduleTime, requeue)
			}
		})
	}
}

// The agent is a name in the schedule's own namespace: an agent of the same
// name in another namespace is not reachable from it.
func TestScheduleCannotReachAnotherNamespace(t *testing.T) {
	w := newScheduleWorld(t, func(sc *atalayav1.AgentSchedule) { sc.Spec.Agent = "web-agent" }, labelledAgent("team-web", "web-agent", "responder"))
	got, _ := w.reconcile()
	if c := ready(t, got); c.Status != metav1.ConditionFalse || c.Reason != ReasonAgentNotFound || !strings.Contains(c.Message, "team-sre") {
		t.Errorf("Ready: %+v", c)
	}
	if n := len(w.sessions()); n != 0 {
		t.Fatalf("a session was created for an agent of another namespace: %d", n)
	}
}

func TestMissedRunsAreNotRecovered(t *testing.T) {
	agent := labelledAgent("team-sre", "a", "responder")
	hourly := func(sc *atalayav1.AgentSchedule) {
		sc.Spec.Schedule = "0 * * * *"
		sc.CreationTimestamp = metav1.NewTime(at(1, 0).Add(-24 * time.Hour))
		sc.Status.LastScheduleTime = ptr.To(metav1.NewTime(at(1, 0).Add(-24 * time.Hour)))
	}
	// The operator was down for a day: the runs it missed do not start, and
	// the last of them is recorded so that it never does.
	w := newScheduleWorld(t, hourly, agent)
	w.now = at(10, 30)
	got, _ := w.reconcile()
	if n := len(w.sessions()); n != 0 {
		t.Fatalf("missed runs were started: %d sessions", n)
	}
	if !got.Status.LastScheduleTime.Time.Equal(at(10, 0)) || !got.Status.NextScheduleTime.Time.Equal(at(11, 0)) || !strings.Contains(ready(t, got).Message, "missed") {
		t.Errorf("status: last %v, next %v, %+v", got.Status.LastScheduleTime, got.Status.NextScheduleTime, ready(t, got))
	}
	w.reconcile()
	if n := len(w.sessions()); n != 0 {
		t.Fatalf("the missed run started later: %d sessions", n)
	}

	// A run a couple of minutes late (a restart, a change of leader) still starts.
	w = newScheduleWorld(t, hourly, agent)
	w.now = at(10, 2)
	w.reconcile()
	if n := len(w.sessions()); n != 1 {
		t.Fatalf("a run two minutes late: %d sessions", n)
	}
}

func TestScheduleKeepsItsHistoryLimit(t *testing.T) {
	sc := func(s *atalayav1.AgentSchedule) { s.Spec.HistoryLimit = ptr.To[int32](2) }
	run := func(minute int, phase atalayav1.SessionPhase) *atalayav1.AgentSession {
		s := &atalayav1.AgentSession{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: scheduledSessionName("nightly", at(9, minute)),
				Labels: map[string]string{atalayav1.LabelSchedule: "nightly"}, CreationTimestamp: metav1.NewTime(at(9, minute))},
			Spec:   atalayav1.AgentSessionSpec{Agent: "a"},
			Status: atalayav1.AgentSessionStatus{Phase: phase},
		}
		s.OwnerReferences = []metav1.OwnerReference{{APIVersion: atalayav1.GroupVersion.String(), Kind: "AgentSchedule", Name: "nightly", UID: "uid-nightly", Controller: ptr.To(true)}}
		return s
	}
	// Somebody's session with the label, not made by the schedule: not its history.
	stranger := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "by-hand", Labels: map[string]string{atalayav1.LabelSchedule: "nightly"}, CreationTimestamp: metav1.NewTime(at(8, 0))},
		Spec:       atalayav1.AgentSessionSpec{Agent: "a"}, Status: atalayav1.AgentSessionStatus{Phase: atalayav1.SessionCompleted},
	}
	w := newScheduleWorld(t, sc, labelledAgent("team-sre", "a", "responder"), stranger,
		run(10, atalayav1.SessionCompleted), run(20, atalayav1.SessionFailed), run(30, atalayav1.SessionCancelled),
		run(40, atalayav1.SessionCompleted), run(50, atalayav1.SessionWorking))
	got, _ := w.reconcile()
	left := map[string]bool{}
	for _, s := range w.sessions() {
		left[s.Name] = true
	}
	for minute, kept := range map[int]bool{10: false, 20: false, 30: true, 40: true, 50: true} {
		if left[scheduledSessionName("nightly", at(9, minute))] != kept {
			t.Errorf("run of 9:%d kept: %v, want %v", minute, !kept, kept)
		}
	}
	if !left["by-hand"] {
		t.Error("a session the schedule did not make was deleted")
	}
	// The run of 10:00 was skipped: one of the schedule's is still active.
	if len(got.Status.Active) != 1 || got.Status.Active[0] != scheduledSessionName("nightly", at(9, 50)) {
		t.Errorf("active: %v", got.Status.Active)
	}
}

// A session that takes the name of a run first does not become the run.
func TestScheduleDoesNotAdoptASessionWithItsName(t *testing.T) {
	squatter := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: scheduledSessionName("nightly", at(10, 0))},
		Spec:       atalayav1.AgentSessionSpec{Agent: "a"},
	}
	w := newScheduleWorld(t, nil, labelledAgent("team-sre", "a", "responder"), squatter)
	got, _ := w.reconcile()
	if c := ready(t, got); c.Status != metav1.ConditionFalse || c.Reason != ReasonNameTaken {
		t.Errorf("Ready: %+v", c)
	}
	if got.Status.LastSession != "" || len(w.sessions()) != 1 {
		t.Errorf("status %+v, %d sessions", got.Status, len(w.sessions()))
	}
}

func TestScheduledSessionNameFits(t *testing.T) {
	dns := regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)
	due := at(10, 0)
	if got := scheduledSessionName("nightly", due); got != "nightly-29935320" {
		t.Errorf("short name: %q", got)
	}
	long1 := strings.Repeat("a", 50) + "-report-one"
	long2 := strings.Repeat("a", 50) + "-report-two"
	n1, n2 := scheduledSessionName(long1, due), scheduledSessionName(long2, due)
	for _, n := range []string{n1, n2, scheduledSessionName(strings.Repeat("b", 53)+"-c", due)} {
		if len(n) > 63 || !dns.MatchString(n) {
			t.Errorf("%q (%d characters) is not a DNS label", n, len(n))
		}
	}
	if n1 == n2 {
		t.Errorf("two schedules with the same beginning share session names: %q", n1)
	}
	if scheduledSessionName(long1, due) != n1 || scheduledSessionName(long1, due.Add(time.Minute)) == n1 {
		t.Error("the name must depend on the schedule and the minute alone")
	}
}

// A scheduled run is single-turn: once its agent answers and
// waits for a reply, the operator ends it. A session of a person waits.
func TestScheduledSessionEndsWhenItsAgentWaits(t *testing.T) {
	scheduled := func(s *atalayav1.AgentSession) { s.Labels = map[string]string{atalayav1.LabelSchedule: "nightly"} }

	l := newLifecycle(t, scheduled)
	l.start()
	l.report(atalayav1.TaskStateWorking)
	got := l.report(atalayav1.TaskStateInputRequired)
	c := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionReady)
	if got.Status.Phase != atalayav1.SessionCompleted || got.Status.CompletedAt == nil || c == nil || c.Reason != session.ReasonSingleTurnDone || !strings.Contains(c.Message, "scheduled run") {
		t.Fatalf("scheduled session waiting for input: %s, %+v", got.Status.Phase, c)
	}
	if l.sandboxes.HasSandbox(l.session) {
		t.Error("the ended run must free its sandbox")
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Error("the ended run must have no route")
	}

	person := newLifecycle(t, nil)
	person.start()
	if got := person.report(atalayav1.TaskStateInputRequired); got.Status.Phase != atalayav1.SessionAwaitingInput {
		t.Fatalf("a person's session waiting for input: %s", got.Status.Phase)
	}
}

// A scheduled run held for an approval waits for it, as any other session.
func TestScheduledSessionWaitsForApproval(t *testing.T) {
	l := newLifecycle(t, func(s *atalayav1.AgentSession) { s.Labels = map[string]string{atalayav1.LabelSchedule: "nightly"} })
	l.start()
	if err := l.c.Create(context.Background(), approvalFor("held", l.now.Add(5*time.Minute), "")); err != nil {
		t.Fatal(err)
	}
	if got := l.report(atalayav1.TaskStateWorking); got.Status.Phase != atalayav1.SessionAwaitingApproval {
		t.Fatalf("scheduled run with a call held: %s", got.Status.Phase)
	}
	if got := l.report(atalayav1.TaskStateInputRequired); got.Status.Phase != atalayav1.SessionAwaitingApproval || !l.sandboxes.HasSandbox(l.session) {
		t.Fatalf("a held scheduled run was ended: %s", got.Status.Phase)
	}
}
