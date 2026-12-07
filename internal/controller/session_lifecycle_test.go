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
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	gatewayfake "github.com/pabpereza/atalaya/internal/gateway/fake"
	"github.com/pabpereza/atalaya/internal/network"
	providerfake "github.com/pabpereza/atalaya/internal/provider/fake"
)

// lifecycle is a session under the session controller, with a fake sandbox
// provider and a fake gateway.
type lifecycle struct {
	t         *testing.T
	c         client.Client
	r         *AgentSessionReconciler
	sandboxes *providerfake.Provider
	routes    *gatewayfake.Sessions
	session   *atalayav1.AgentSession
	now       time.Time
}

func newLifecycle(t *testing.T, mutate func(*atalayav1.AgentSession)) *lifecycle {
	t.Helper()
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	agent := labelledAgent("team-sre", "a", "responder")
	session := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "s1", CreationTimestamp: metav1.NewTime(now.Add(-time.Minute))},
		Spec:       atalayav1.AgentSessionSpec{Agent: "a"},
	}
	if mutate != nil {
		mutate(session)
	}
	l := &lifecycle{t: t, c: governanceClient(t, agent, session), sandboxes: providerfake.New(), routes: &gatewayfake.Sessions{}, session: session, now: now}
	if _, err := l.sandboxes.EnsureAgent(context.Background(), agent, network.SandboxNetwork{}); err != nil {
		t.Fatal(err)
	}
	l.r = &AgentSessionReconciler{Client: l.c, Provider: l.sandboxes, Routes: l.routes, Now: func() time.Time { return l.now }}
	return l
}

func (l *lifecycle) reconcile() atalayav1.AgentSession {
	l.t.Helper()
	if _, err := l.r.Reconcile(context.Background(), request(l.session)); err != nil {
		l.t.Fatal(err)
	}
	var got atalayav1.AgentSession
	_ = l.c.Get(context.Background(), client.ObjectKeyFromObject(l.session), &got)
	return got
}

// start brings the session to Working with its sandbox and its route.
func (l *lifecycle) start() atalayav1.AgentSession {
	l.t.Helper()
	l.reconcile() // asks for the sandbox
	if err := l.sandboxes.MarkReady(l.session); err != nil {
		l.t.Fatal(err)
	}
	return l.reconcile()
}

// report is what the BFF does: it writes the state of the session's task.
func (l *lifecycle) report(state string) atalayav1.AgentSession {
	l.t.Helper()
	var s atalayav1.AgentSession
	if err := l.c.Get(context.Background(), client.ObjectKeyFromObject(l.session), &s); err != nil {
		l.t.Fatal(err)
	}
	if s.Annotations == nil {
		s.Annotations = map[string]string{}
	}
	s.Annotations[atalayav1.AnnotationTaskState] = state
	if err := l.c.Update(context.Background(), &s); err != nil {
		l.t.Fatal(err)
	}
	return l.reconcile()
}

func TestSessionFollowsItsTask(t *testing.T) {
	l := newLifecycle(t, nil)
	if got := l.reconcile(); got.Status.Phase != atalayav1.SessionPending {
		t.Fatalf("without a sandbox: %s", got.Status.Phase)
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Fatal("a session without a sandbox must have no route")
	}

	got := l.start()
	if got.Status.Phase != atalayav1.SessionWorking || got.Status.StartedAt == nil {
		t.Fatalf("with its sandbox ready: %s", got.Status.Phase)
	}
	route, ok := l.routes.Route("team-sre", "s1")
	if !ok || route.Address != providerfake.Address || route.Port != gateway.AgentPort {
		t.Fatalf("route to the session's agent: %+v (found: %v)", route, ok)
	}
	if !apimeta.IsStatusConditionTrue(got.Status.Conditions, atalayav1.ConditionRouted) {
		t.Errorf("condition Routed: %+v", got.Status.Conditions)
	}

	// From A2A task states to session phases, as the BFF reports the task's states.
	for _, step := range []struct {
		report string
		want   atalayav1.SessionPhase
	}{
		{atalayav1.TaskStateSubmitted, atalayav1.SessionWorking},
		{atalayav1.TaskStateWorking, atalayav1.SessionWorking},
		{atalayav1.TaskStateInputRequired, atalayav1.SessionAwaitingInput},
		{atalayav1.TaskStateWorking, atalayav1.SessionWorking},
		{atalayav1.TaskStateAuthRequired, atalayav1.SessionAwaitingInput},
		{atalayav1.TaskStateWorking, atalayav1.SessionWorking},
	} {
		if got := l.report(step.report); got.Status.Phase != step.want {
			t.Errorf("task %s: phase %s, want %s", step.report, got.Status.Phase, step.want)
		}
	}
	if !l.sandboxes.HasSandbox(l.session) {
		t.Fatal("the session lost its sandbox while it was active")
	}

	got = l.report(atalayav1.TaskStateCompleted)
	if got.Status.Phase != atalayav1.SessionCompleted || got.Status.CompletedAt == nil {
		t.Fatalf("task completed: %s", got.Status.Phase)
	}
	if l.sandboxes.HasSandbox(l.session) {
		t.Error("a session that is over must free its sandbox")
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Error("a session that is over must have no route")
	}
	// Over is over: a later report changes nothing.
	if got := l.report(atalayav1.TaskStateWorking); got.Status.Phase != atalayav1.SessionCompleted {
		t.Errorf("a finished session moved to %s", got.Status.Phase)
	}
}

func TestSessionEndsWithItsTask(t *testing.T) {
	for report, want := range map[string]atalayav1.SessionPhase{
		atalayav1.TaskStateFailed:   atalayav1.SessionFailed,
		atalayav1.TaskStateRejected: atalayav1.SessionFailed,
		atalayav1.TaskStateCanceled: atalayav1.SessionCancelled,
	} {
		l := newLifecycle(t, nil)
		l.start()
		l.report(atalayav1.TaskStateWorking)
		got := l.report(report)
		if got.Status.Phase != want || got.Status.CompletedAt == nil || l.sandboxes.HasSandbox(l.session) {
			t.Errorf("task %s: phase %s (want %s), sandbox kept: %v", report, got.Status.Phase, want, l.sandboxes.HasSandbox(l.session))
		}
	}
}

// Cancelling is declarative: spec.cancelRequested, like any other field.
func TestSessionIsCancelledOnRequest(t *testing.T) {
	l := newLifecycle(t, nil)
	l.start()
	l.report(atalayav1.TaskStateWorking)

	var s atalayav1.AgentSession
	_ = l.c.Get(context.Background(), client.ObjectKeyFromObject(l.session), &s)
	s.Spec.CancelRequested = true
	if err := l.c.Update(context.Background(), &s); err != nil {
		t.Fatal(err)
	}
	got := l.reconcile()
	if got.Status.Phase != atalayav1.SessionCancelled || got.Status.CompletedAt == nil {
		t.Fatalf("after spec.cancelRequested: %s", got.Status.Phase)
	}
	ready := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionReady)
	if ready == nil || ready.Reason != "CancelRequested" {
		t.Errorf("Ready condition: %+v", ready)
	}
	if l.sandboxes.HasSandbox(l.session) {
		t.Error("a cancelled session must free its sandbox")
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Error("a cancelled session must have no route")
	}

	// A session cancelled before it ever got a sandbox never asks for one.
	early := newLifecycle(t, func(s *atalayav1.AgentSession) { s.Spec.CancelRequested = true })
	if got := early.reconcile(); got.Status.Phase != atalayav1.SessionCancelled || early.sandboxes.HasSandbox(early.session) {
		t.Errorf("cancelled from the start: %s, sandbox: %v", got.Status.Phase, early.sandboxes.HasSandbox(early.session))
	}
}

func TestSessionEndsAtItsTimeLimit(t *testing.T) {
	l := newLifecycle(t, nil)
	l.start()
	l.report(atalayav1.TaskStateWorking)
	l.now = l.now.Add(31 * time.Minute)
	got := l.reconcile()
	ready := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionReady)
	if got.Status.Phase != atalayav1.SessionCompleted || ready == nil || ready.Reason != "MaxDurationReached" {
		t.Fatalf("past the time limit: %s, %+v", got.Status.Phase, ready)
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Error("the route must go with the session")
	}
}

// The route lives in the platform namespace, where the session cannot own
// it: it is removed when the session is deleted, and swept if that was missed.
func TestRouteGoesAwayWithTheSession(t *testing.T) {
	l := newLifecycle(t, nil)
	l.start()
	if err := l.c.Delete(context.Background(), l.session); err != nil {
		t.Fatal(err)
	}
	if _, err := l.r.Reconcile(context.Background(), request(l.session)); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Fatal("the route of a deleted session is still served")
	}

	// A route nobody removed (the operator was down when its session went away).
	ctx := context.Background()
	if _, err := l.routes.EnsureSession(ctx, gateway.SessionRoute{Namespace: "team-sre", Name: "gone", Address: providerfake.Address, Port: gateway.AgentPort}); err != nil {
		t.Fatal(err)
	}
	sweep := &SessionRoutes{Reader: l.c, Routes: l.routes, Collector: "otel:4318", Log: logr.Discard()}
	if err := sweep.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := l.routes.Route("team-sre", "gone"); ok {
		t.Error("the sweep left the route of a session that does not exist")
	}
	if l.routes.Telemetry != "otel:4318" {
		t.Errorf("telemetry route: %q", l.routes.Telemetry)
	}
}

// A gateway that has not accepted the route yet is asked again soon, and
// the session says so.
func TestSessionWaitsForItsRoute(t *testing.T) {
	l := newLifecycle(t, nil)
	l.routes.Err = context.DeadlineExceeded
	l.reconcile()
	_ = l.sandboxes.MarkReady(l.session)
	res, err := l.r.Reconcile(context.Background(), request(l.session))
	if err != nil {
		t.Fatal(err)
	}
	var got atalayav1.AgentSession
	_ = l.c.Get(context.Background(), client.ObjectKeyFromObject(l.session), &got)
	routedCondition := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionRouted)
	if routedCondition == nil || routedCondition.Status != metav1.ConditionFalse || res.RequeueAfter != gatewayPending {
		t.Errorf("Routed: %+v, requeue after %s", routedCondition, res.RequeueAfter)
	}
	if got.Status.Phase != atalayav1.SessionWorking {
		t.Errorf("the sandbox runs whatever the route does: %s", got.Status.Phase)
	}
	_ = ctrl.Result{}
}

// A sandbox that runs is not yet a session that can be talked to: the
// session stays Pending, with no route, until its agent listens. Nothing in
// the runtime changes when the wait for an agent that never listens ends, so
// the controller must come back by itself.
func TestSessionWaitsForItsAgentToListen(t *testing.T) {
	l := newLifecycle(t, func(s *atalayav1.AgentSession) { s.Spec.Limits.MaxDuration = &metav1.Duration{Duration: time.Hour} })
	l.reconcile()
	if err := l.sandboxes.MarkRunning(l.session); err != nil {
		t.Fatal(err)
	}
	res, err := l.r.Reconcile(context.Background(), request(l.session))
	if err != nil {
		t.Fatal(err)
	}
	var got atalayav1.AgentSession
	_ = l.c.Get(context.Background(), client.ObjectKeyFromObject(l.session), &got)
	if got.Status.Phase != atalayav1.SessionPending || got.Status.StartedAt != nil {
		t.Fatalf("running sandbox, agent not listening: %s", got.Status.Phase)
	}
	if _, ok := l.routes.Route("team-sre", "s1"); ok {
		t.Error("a route to an agent that does not listen")
	}
	if res.RequeueAfter <= 0 || res.RequeueAfter > providerfake.ListenGrace {
		t.Fatalf("requeue after %s: the controller must look again when the provider's wait ends (%s)", res.RequeueAfter, providerfake.ListenGrace)
	}

	// The agent never listens: the session starts all the same, and says so.
	l.sandboxes.Advance(res.RequeueAfter)
	l.now = l.now.Add(res.RequeueAfter)
	got = l.reconcile()
	if got.Status.Phase != atalayav1.SessionWorking {
		t.Fatalf("after the grace period: %s", got.Status.Phase)
	}
	ready := apimeta.FindStatusCondition(got.Status.Conditions, "Ready")
	if ready == nil || ready.Status != metav1.ConditionTrue || !strings.Contains(ready.Message, "does not accept connections") {
		t.Errorf("the Ready condition must warn that the agent does not listen: %+v", ready)
	}
}
