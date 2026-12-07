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

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// fakeConversations plays the consoles' backend.
type fakeConversations struct {
	mu      sync.Mutex
	events  []event
	sent    []string
	sendErr error
	// stream is what Follow delivers, after the events it is asked to skip.
	stream []event
	after  string
}

func (f *fakeConversations) Events(context.Context, string, string) ([]event, error) {
	return f.events, nil
}

func (f *fakeConversations) Send(_ context.Context, _, _, text string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, text)
	return nil
}

func (f *fakeConversations) Follow(ctx context.Context, _, _, after string, handle func(event)) error {
	f.mu.Lock()
	f.after = after
	f.mu.Unlock()
	for _, ev := range f.stream {
		handle(ev)
	}
	<-ctx.Done()
	return ctx.Err()
}

type harness struct {
	t      *testing.T
	client client.Client
	bff    *fakeConversations
	out    bytes.Buffer
	errOut bytes.Buffer
	in     io.Reader
	// seen are the options the last command connected with.
	seen options
}

func newHarness(t *testing.T, objs ...client.Object) *harness {
	t.Helper()
	s := runtime.NewScheme()
	if err := atalayav1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	c := fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&atalayav1.AgentSession{}, &atalayav1.ToolApproval{}, &atalayav1.Agent{}).Build()
	return &harness{t: t, client: c, bff: &fakeConversations{}}
}

func (h *harness) run(args ...string) error {
	h.out.Reset()
	h.errOut.Reset()
	e := &env{in: h.in, out: &h.out, errOut: &h.errOut, connect: func(o options) (client.Client, conversations, string, error) {
		h.seen = o
		namespace := o.namespace
		if namespace == "" {
			namespace = "team-sre" // the namespace of the kubeconfig context
		}
		return h.client, h.bff, namespace, nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return run(ctx, e, args)
}

func (h *harness) mustRun(args ...string) string {
	h.t.Helper()
	if err := h.run(args...); err != nil {
		h.t.Fatalf("kubectl agents %s: %v", strings.Join(args, " "), err)
	}
	return h.out.String()
}

func session(namespace, name, agent string, phase atalayav1.SessionPhase) *atalayav1.AgentSession {
	return &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, CreationTimestamp: metav1.NewTime(time.Now().Add(-5 * time.Minute))},
		Spec:       atalayav1.AgentSessionSpec{Agent: agent},
		Status:     atalayav1.AgentSessionStatus{Phase: phase, Sandbox: name + "-sandbox"},
	}
}

func approval(namespace, name, sessionName string, expires time.Duration) *atalayav1.ToolApproval {
	return &atalayav1.ToolApproval{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name},
		Spec: atalayav1.ToolApprovalSpec{
			Session: sessionName, Agent: "sre-agent", Connector: "dynatrace-prod", Tool: "create_maintenance_window",
			Arguments: `{"durationMinutes":30}`, Rule: atalayav1.ApprovalRule{Grant: "sre-dynatrace", Name: "short-window"},
			ExpiresAt: metav1.NewTime(time.Now().Add(expires)),
		},
	}
}

func TestSessionsList(t *testing.T) {
	waiting := session("team-sre", "s-waiting", "sre-agent", atalayav1.SessionAwaitingApproval)
	waiting.Status.PendingApprovals = []atalayav1.PendingApproval{{Name: "s-waiting-1"}}
	h := newHarness(t, session("team-sre", "s-working", "sre-agent", atalayav1.SessionWorking), waiting,
		session("team-docs", "s-other", "docs-agent", atalayav1.SessionCompleted))

	out := h.mustRun("sessions", "list")
	if !strings.Contains(out, "s-working") || !strings.Contains(out, "s-waiting") || strings.Contains(out, "s-other") {
		t.Errorf("listing of the context's namespace:\n%s", out)
	}
	for _, want := range []string{"NAMESPACE", "PHASE", "AwaitingApproval", "sre-agent", "s-working-sandbox"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if out = h.mustRun("sessions", "list", "-A"); !strings.Contains(out, "s-other") || !strings.Contains(out, "team-docs") {
		t.Errorf("-A does not list every namespace:\n%s", out)
	}
	if out = h.mustRun("sessions", "list", "-n", "team-docs"); !strings.Contains(out, "s-other") || strings.Contains(out, "s-working") {
		t.Errorf("-n team-docs:\n%s", out)
	}
	h.mustRun("sessions", "list", "--namespace", "empty")
	if !strings.Contains(h.errOut.String(), "No sessions found") {
		t.Errorf("an empty listing says nothing: %q", h.errOut.String())
	}
}

func TestSessionsCreate(t *testing.T) {
	h := newHarness(t)
	out := h.mustRun("sessions", "create", "--agent", "sre-agent", "--name", "incident-42", "--input", "why is checkout slow?", "--max-duration", "10m", "-n", "team-a")
	if !strings.Contains(out, "agentsession.agents.tfg.dev/incident-42 created") {
		t.Errorf("output = %q", out)
	}
	var s atalayav1.AgentSession
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "team-a", Name: "incident-42"}, &s); err != nil {
		t.Fatal(err)
	}
	if s.Spec.Agent != "sre-agent" || s.Spec.Input != "why is checkout slow?" || s.Spec.Limits.MaxDuration == nil || s.Spec.Limits.MaxDuration.Duration != 10*time.Minute {
		t.Errorf("spec = %+v", s.Spec)
	}
	if s.Spec.CancelRequested {
		t.Error("a new session asks for its own cancellation")
	}

	var ue usageError
	if err := h.run("sessions", "create"); !errors.As(err, &ue) {
		t.Errorf("create without --agent: %v, want a usage error", err)
	}
}

// --wait returns once the operator has moved the session past Pending.
func TestSessionsCreateWait(t *testing.T) {
	h := newHarness(t)
	go func() {
		ctx := context.Background()
		for i := 0; i < 100; i++ {
			var s atalayav1.AgentSession
			if err := h.client.Get(ctx, client.ObjectKey{Namespace: "team-sre", Name: "s1"}, &s); err == nil {
				s.Status.Phase, s.Status.Sandbox = atalayav1.SessionWorking, "sandbox-1"
				_ = h.client.Status().Update(ctx, &s)
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	out := h.mustRun("sessions", "create", "--agent", "sre-agent", "--name", "s1", "--wait", "--timeout", "5s")
	if !strings.Contains(out, "s1 is Working (sandbox sandbox-1)") {
		t.Errorf("output = %q", out)
	}
}

func TestSessionsCancel(t *testing.T) {
	h := newHarness(t, session("team-sre", "s1", "sre-agent", atalayav1.SessionWorking),
		session("team-sre", "done", "sre-agent", atalayav1.SessionCompleted))
	// Flags may come after the name, as kubectl users write them.
	out := h.mustRun("sessions", "cancel", "s1", "-n", "team-sre")
	if !strings.Contains(out, "cancellation requested") {
		t.Errorf("output = %q", out)
	}
	var s atalayav1.AgentSession
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "team-sre", Name: "s1"}, &s); err != nil {
		t.Fatal(err)
	}
	if !s.Spec.CancelRequested {
		t.Fatal("spec.cancelRequested was not set")
	}
	if s.Status.Phase != atalayav1.SessionWorking {
		t.Error("the plugin wrote the status: only the operator does")
	}
	if out := h.mustRun("sessions", "cancel", "s1"); !strings.Contains(out, "already requested") {
		t.Errorf("second cancel: %q", out)
	}
	if err := h.run("sessions", "cancel", "done"); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Errorf("cancelling a session that ended: %v", err)
	}
	if err := h.run("sessions", "cancel", "missing"); err == nil {
		t.Error("cancelling a session that does not exist succeeded")
	}
	var ue usageError
	if err := h.run("sessions", "cancel"); !errors.As(err, &ue) {
		t.Errorf("cancel without a name: %v", err)
	}
}

func TestApprovals(t *testing.T) {
	decided := approval("team-sre", "old", "s1", time.Hour)
	decided.Spec.Decision = atalayav1.ApprovalRejected
	decided.Status.Phase = atalayav1.ApprovalPhaseRejected
	h := newHarness(t, approval("team-sre", "s1-abc", "s1", 4*time.Minute), approval("team-sre", "s1-late", "s1", -time.Minute), decided)

	out := h.mustRun("approvals", "list")
	for _, want := range []string{"s1-abc", "dynatrace-prod", "create_maintenance_window", `{"durationMinutes":30}`, "sre-dynatrace/short-window", "Pending"} {
		if !strings.Contains(out, want) {
			t.Errorf("list lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "old") {
		t.Errorf("decided approvals are listed without --all:\n%s", out)
	}
	if out = h.mustRun("approvals", "list", "--all"); !strings.Contains(out, "old") || !strings.Contains(out, "Rejected") {
		t.Errorf("--all:\n%s", out)
	}

	out = h.mustRun("approvals", "approve", "s1-abc", "--comment", "ok for staging")
	if !strings.Contains(out, "s1-abc approved") {
		t.Errorf("output = %q", out)
	}
	var a atalayav1.ToolApproval
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "team-sre", Name: "s1-abc"}, &a); err != nil {
		t.Fatal(err)
	}
	if a.Spec.Decision != atalayav1.ApprovalApproved || a.Spec.Comment != "ok for staging" {
		t.Errorf("spec = %+v", a.Spec)
	}
	if a.Spec.Arguments != `{"durationMinutes":30}` || a.Spec.Tool != "create_maintenance_window" {
		t.Error("deciding changed what was asked for")
	}
	if a.Status.Phase != "" {
		t.Error("the plugin wrote the status")
	}

	// One decision only, and none after the expiry.
	if err := h.run("approvals", "reject", "s1-abc"); err == nil || !strings.Contains(err.Error(), "already approved") {
		t.Errorf("deciding twice: %v", err)
	}
	if err := h.run("approvals", "reject", "old"); err == nil || !strings.Contains(err.Error(), "already rejected") {
		t.Errorf("deciding a rejected approval: %v", err)
	}
	if err := h.run("approvals", "approve", "s1-late"); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("approving after the expiry: %v", err)
	}
}

func TestApprovalsReject(t *testing.T) {
	h := newHarness(t, approval("team-sre", "s1-abc", "s1", time.Minute))
	h.mustRun("approvals", "reject", "--comment", "not during the freeze", "s1-abc")
	var a atalayav1.ToolApproval
	if err := h.client.Get(context.Background(), client.ObjectKey{Namespace: "team-sre", Name: "s1-abc"}, &a); err != nil {
		t.Fatal(err)
	}
	if a.Spec.Decision != atalayav1.ApprovalRejected || a.Spec.Comment != "not during the freeze" {
		t.Errorf("spec = %+v", a.Spec)
	}
}

func TestPermissions(t *testing.T) {
	agent := &atalayav1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "sre-agent"},
		Spec:       atalayav1.AgentSpec{Image: "example/agent:1"},
		Status: atalayav1.AgentStatus{ObservedGeneration: 1, EffectivePermissions: []atalayav1.EffectivePermission{{
			Connector: "dynatrace-prod", Tools: []string{"query_metrics", "create_maintenance_window"},
			ApprovalRequired: []string{"create_maintenance_window"}, Grants: []string{"sre-dynatrace"},
		}}},
	}
	bare := &atalayav1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "bare"}, Status: atalayav1.AgentStatus{ObservedGeneration: 1}}
	h := newHarness(t, agent, bare)
	out := h.mustRun("permissions", "sre-agent")
	for _, want := range []string{"CONNECTOR", "dynatrace-prod", "query_metrics, create_maintenance_window", "APPROVAL REQUIRED", "sre-dynatrace"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	h.mustRun("permissions", "bare")
	if !strings.Contains(h.errOut.String(), "no ConnectorGrant selects it") {
		t.Errorf("an agent without grants: %q", h.errOut.String())
	}
	if err := h.run("permissions", "missing"); err == nil {
		t.Error("permissions of an agent that does not exist")
	}
}

func TestChat(t *testing.T) {
	h := newHarness(t, session("team-sre", "s1", "sre-agent", atalayav1.SessionAwaitingInput))
	ms := int64(420)
	h.bff.events = []event{
		{ID: "17", Time: "2026-12-01T10:00:01Z", Type: "status", Phase: "Working"},
		{ID: "18", Time: "2026-12-01T10:00:02Z", Type: "message", Role: "user", Text: "why is checkout slow?"},
	}
	h.bff.stream = []event{
		{ID: "19", Time: "2026-12-01T10:00:09Z", Type: "tool", Connector: "dynatrace-prod", Tool: "query_metrics", Status: "succeeded", DurationMs: &ms, PolicyID: "sre-dynatrace/read"},
		{ID: "20", Time: "2026-12-01T10:00:10Z", Type: "tool", Connector: "dynatrace-prod", Tool: "create_maintenance_window", Status: "awaiting-approval", Arguments: `{"durationMinutes":30}`, Approval: "s1-4f9c"},
		{ID: "21", Time: "2026-12-01T10:00:15Z", Type: "message", Role: "agent", Text: "rolled back"},
		{ID: "22", Time: "2026-12-01T10:00:16Z", Type: "status", Phase: "Completed"},
	}
	// The chat ends by itself when the session does.
	out := h.mustRun("chat", "s1", "roll", "it", "back")
	if len(h.bff.sent) != 1 || h.bff.sent[0] != "roll it back" {
		t.Errorf("sent = %q", h.bff.sent)
	}
	if h.bff.after != "18" {
		t.Errorf("the stream was asked for after %q, want the last entry of the history (18)", h.bff.after)
	}
	for _, want := range []string{
		"user> why is checkout slow?",
		"tool dynatrace-prod/query_metrics succeeded (420 ms) [sre-dynatrace/read]",
		`tool dynatrace-prod/create_maintenance_window awaiting-approval {"durationMinutes":30}`,
		"kubectl agents approvals approve|reject s1-4f9c",
		"agent> rolled back",
		"-- session is Completed",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Index(out, "why is checkout slow") > strings.Index(out, "rolled back") {
		t.Errorf("history must come before the stream:\n%s", out)
	}
}

func TestChatWithoutFollowingAndRefusals(t *testing.T) {
	h := newHarness(t, session("team-sre", "s1", "sre-agent", atalayav1.SessionAwaitingInput),
		session("team-sre", "done", "sre-agent", atalayav1.SessionCompleted))
	h.bff.events = []event{{ID: "1", Time: "2026-12-01T10:00:01Z", Type: "message", Role: "agent", Text: "hello"}}

	out := h.mustRun("chat", "s1", "-m", "status?", "--follow=false", "--history=false")
	if out != "" || len(h.bff.sent) != 1 || h.bff.sent[0] != "status?" {
		t.Errorf("out = %q, sent = %q", out, h.bff.sent)
	}
	// A session that ended shows its conversation and takes no message.
	if out := h.mustRun("chat", "done"); !strings.Contains(out, "agent> hello") {
		t.Errorf("history of an ended session: %q", out)
	}
	if err := h.run("chat", "done", "one more thing"); err == nil || !strings.Contains(err.Error(), "already ended") {
		t.Errorf("message to an ended session: %v", err)
	}
	h.bff.sendErr = errors.New("the session does not take this now (HTTP 409: a task is under way)")
	if err := h.run("chat", "s1", "again"); err == nil || !strings.Contains(err.Error(), "409") {
		t.Errorf("a refused message: %v", err)
	}
	if err := h.run("chat", "missing"); err == nil {
		t.Error("chat with a session that does not exist")
	}
}

// Lines typed while following are sent as messages.
func TestChatSendsTypedLines(t *testing.T) {
	h := newHarness(t, session("team-sre", "s1", "sre-agent", atalayav1.SessionAwaitingInput))
	reader, writer := io.Pipe()
	h.in = reader
	go func() {
		fmt.Fprintln(writer, "first")
		fmt.Fprintln(writer, "")
		fmt.Fprintln(writer, "second")
		for i := 0; i < 200; i++ {
			h.bff.mu.Lock()
			n := len(h.bff.sent)
			h.bff.mu.Unlock()
			if n == 2 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		// The session ends: the stream says so and the chat returns.
		h.bff.mu.Lock()
		h.bff.sendErr = errors.New("over")
		h.bff.mu.Unlock()
		writer.Close()
	}()
	e := &env{in: h.in, out: &h.out, errOut: &h.errOut, connect: func(options) (client.Client, conversations, string, error) {
		return h.client, h.bff, "team-sre", nil
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		for ctx.Err() == nil {
			h.bff.mu.Lock()
			n := len(h.bff.sent)
			h.bff.mu.Unlock()
			if n == 2 {
				cancel()
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	if err := run(ctx, e, []string{"chat", "s1"}); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	h.bff.mu.Lock()
	defer h.bff.mu.Unlock()
	if len(h.bff.sent) != 2 || h.bff.sent[0] != "first" || h.bff.sent[1] != "second" {
		t.Errorf("sent = %q", h.bff.sent)
	}
}

func TestUsageErrors(t *testing.T) {
	h := newHarness(t)
	var ue usageError
	for _, args := range [][]string{{"nonsense"}, {"sessions"}, {"sessions", "destroy"}, {"approvals", "approve"}, {"chat"}, {"permissions"}, {"sessions", "list", "--no-such-flag"}} {
		if err := h.run(args...); !errors.As(err, &ue) {
			t.Errorf("kubectl agents %s: %v, want a usage error", strings.Join(args, " "), err)
		}
	}
	if out := h.mustRun(); !strings.Contains(out, "kubectl agents sessions list") {
		t.Errorf("no arguments must print the usage: %q", out)
	}
	h.mustRun("sessions", "list", "--kubeconfig", "/tmp/k", "--context", "lab")
	if h.seen.kubeconfig != "/tmp/k" || h.seen.context != "lab" {
		t.Errorf("connection flags = %+v", h.seen)
	}
}

// The real client against the contract of docs/bff-api.md, as the API server
// serves it: paths, bodies, the watch form of the stream and the errors.
func TestAggregatedConversations(t *testing.T) {
	var gotBody, gotContentType string
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+consoleAPI+"/namespaces/team-sre/sessions/s1/events", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"items":[{"id":"17","time":"2026-12-01T10:00:01Z","type":"status","phase":"Working"}]}`)
	})
	mux.HandleFunc("POST "+consoleAPI+"/namespaces/team-sre/sessions/s1/messages", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		gotBody, gotContentType = string(body), r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("POST "+consoleAPI+"/namespaces/team-sre/sessions/busy/messages", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"message":"a task is under way"}`)
	})
	mux.HandleFunc("GET "+consoleAPI+"/namespaces/team-sre/sessionevents", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("watch") != "true" || q.Get("session") != "s1" || q.Get("after") != "17" {
			http.Error(w, "bad stream request: "+r.URL.RawQuery, http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": keep-alive\n\nevent: event\nid: 18\ndata: {\"id\":\"18\",\"type\":\"message\",\"role\":\"agent\",\"text\":\"hi\"}\n\n")
		fmt.Fprint(w, "event: event\nid: 19\ndata: {\"id\":\"19\",\"type\":\"status\",\"phase\":\"Completed\"}\n\n")
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	restClient, err := rest.UnversionedRESTClientFor(&rest.Config{
		Host:          server.URL,
		ContentConfig: rest.ContentConfig{GroupVersion: &schema.GroupVersion{}, NegotiatedSerializer: scheme.Codecs.WithoutConversion()},
	})
	if err != nil {
		t.Fatal(err)
	}
	bff := &aggregatedConversations{rest: restClient}
	ctx := context.Background()

	events, err := bff.Events(ctx, "team-sre", "s1")
	if err != nil || len(events) != 1 || events[0].ID != "17" || events[0].Phase != "Working" {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if err := bff.Send(ctx, "team-sre", "s1", `say "hi"`); err != nil {
		t.Fatal(err)
	}
	if gotBody != `{"text":"say \"hi\""}` || gotContentType != "application/json" {
		t.Errorf("message body = %s (%s)", gotBody, gotContentType)
	}
	if err := bff.Send(ctx, "team-sre", "busy", "x"); err == nil || !strings.Contains(err.Error(), "409") || !strings.Contains(err.Error(), "a task is under way") {
		t.Errorf("a 409 from the backend: %v", err)
	}
	if _, err := bff.Events(ctx, "team-sre", "unknown"); err == nil || !strings.Contains(err.Error(), "BFF") {
		t.Errorf("a 404 from the backend must say the backend does not serve it: %v", err)
	}
	var got []event
	if err := bff.Follow(ctx, "team-sre", "s1", "17", func(ev event) { got = append(got, ev) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Text != "hi" || got[1].Phase != "Completed" {
		t.Errorf("stream = %+v", got)
	}
}
