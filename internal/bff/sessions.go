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

package bff

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/a2a"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/conversation"
	"github.com/pabpereza/atalaya/internal/session"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// ErrConflict: the session is not in a state that takes the request (409).
type ErrConflict struct{ Reason string }

func (e *ErrConflict) Error() string { return e.Reason }

// ErrUnavailable: something the request needs is not there now (503).
type ErrUnavailable struct{ Reason string }

func (e *ErrUnavailable) Error() string { return e.Reason }

// Sessions is the A2A client of every session. It sends the
// users' messages to the agents through the gateway, follows each task's
// stream, keeps the conversation in the store and tells the operator the
// state of each task. It never writes a session's status: it reports the
// task's state in annotations (atalayav1.AnnotationTaskState) and the
// operator decides the phase.
//
// One instance must run at a time: two would send spec.input once (the
// store arbitrates) but follow, and record, the same streams twice.
type Sessions struct {
	// Reader reads AgentSessions and ToolApprovals from a cache.
	Reader client.Reader
	// Report writes the report annotations of a session.
	Report func(ctx context.Context, namespace, name string, annotations map[string]string) error
	Store  conversation.Store
	// Agent returns the A2A client for a session's agent.
	Agent func(namespace, name string) *a2a.Client
	Audit audit.Sink
	Log   *slog.Logger
	// StartTimeout is how long a sent message waits for the agent to take it.
	StartTimeout time.Duration

	mu      sync.Mutex
	streams map[conversation.Key]*stream
	phases  map[conversation.Key]atalayav1.SessionPhase
	queue   chan func(context.Context)
}

// stream is the stream of a session's task being followed.
type stream struct{ cancel context.CancelFunc }

func keyOf(s *atalayav1.AgentSession) conversation.Key {
	return conversation.Key{Namespace: s.Namespace, Session: s.Name, UID: string(s.UID)}
}

func routed(s *atalayav1.AgentSession) bool {
	return apimeta.IsStatusConditionTrue(s.Status.Conditions, atalayav1.ConditionRouted)
}

func (m *Sessions) tracer() trace.Tracer { return telemetry.Tracer("bff") }

// Run processes what the watches observe, one thing at a time and in
// order, until ctx ends.
func (m *Sessions) Run(ctx context.Context) {
	m.mu.Lock()
	if m.queue == nil {
		m.queue = make(chan func(context.Context), 1024)
	}
	queue := m.queue
	m.mu.Unlock()
	for {
		select {
		case work := <-queue:
			work(ctx)
		case <-ctx.Done():
			return
		}
	}
}

func (m *Sessions) enqueue(work func(context.Context)) {
	m.mu.Lock()
	if m.queue == nil {
		m.queue = make(chan func(context.Context), 1024)
	}
	queue := m.queue
	m.mu.Unlock()
	queue <- work
}

// ObserveSession is called with every AgentSession the watch shows, new or
// changed. It records phase changes in the conversation, sends the first
// message of a session that carries one (spec.input) once its agent can be
// reached, and stops following sessions that are over.
func (m *Sessions) ObserveSession(s *atalayav1.AgentSession) {
	s = s.DeepCopy()
	m.enqueue(func(ctx context.Context) { m.observeSession(ctx, s) })
}

// ForgetSession is called when a session is deleted.
func (m *Sessions) ForgetSession(s *atalayav1.AgentSession) {
	key := keyOf(s)
	m.enqueue(func(context.Context) {
		m.stop(key)
		m.mu.Lock()
		delete(m.phases, key)
		m.mu.Unlock()
	})
}

func (m *Sessions) observeSession(ctx context.Context, s *atalayav1.AgentSession) {
	key := keyOf(s)
	phase := s.Status.Phase
	if phase != "" {
		m.mu.Lock()
		if m.phases == nil {
			m.phases = map[conversation.Key]atalayav1.SessionPhase{}
		}
		known, seen := m.phases[key]
		m.mu.Unlock()
		if !seen {
			// First sight since this process started: the store knows the last phase recorded.
			if last, ok, err := m.Store.Last(ctx, key, conversation.TypeStatus); err == nil && ok {
				known = atalayav1.SessionPhase(last.Phase)
			}
		}
		if known != phase {
			message := ""
			if ready := apimeta.FindStatusCondition(s.Status.Conditions, atalayav1.ConditionReady); ready != nil && session.Terminal(phase) {
				message = ready.Message
			}
			if _, err := m.Store.Append(ctx, key, conversation.Event{Type: conversation.TypeStatus, Phase: string(phase), Message: message}, ""); err != nil {
				m.Log.Error("recording a phase change", "error", err.Error(), "session", key.Namespace+"/"+key.Session)
				return // not remembered: the next update of the session tries again
			}
		}
		m.mu.Lock()
		m.phases[key] = phase
		m.mu.Unlock()
	}

	if session.Terminal(phase) {
		m.stop(key)
		return
	}
	taskState := s.Annotations[atalayav1.AnnotationTaskState]
	if s.Spec.Input != "" && phase == atalayav1.SessionWorking && taskState == "" && routed(s) {
		// The first message comes with the session. Whoever claims the task
		// sends it: once, even if this is observed many times.
		if claimed, err := m.Store.Claim(ctx, key); err != nil || !claimed {
			return
		}
		// Off this queue: an agent that does not listen yet is waited for, and
		// the other sessions must not wait with it.
		s, ctx := s.DeepCopy(), context.WithoutCancel(ctx)
		go func() {
			if err := m.deliver(ctx, s, "", s.Spec.Input, audit.ActorSystem, inputOrigin(s)); err != nil {
				m.Log.Error("sending the session's input", "error", err.Error(), "session", key.Namespace+"/"+key.Session)
				_ = m.Store.Release(ctx, key) // the next change of the session tries again
			}
		}()
		return
	}
	// A task this process is not following (it restarted, or the stream
	// broke) is followed again.
	if taskState == atalayav1.TaskStateWorking || taskState == atalayav1.TaskStateSubmitted {
		m.mu.Lock()
		_, following := m.streams[key]
		m.mu.Unlock()
		if !following && routed(s) {
			if task, ok, err := m.Store.Task(ctx, key); err == nil && ok && task.ID != "" {
				m.follow(context.WithoutCancel(ctx), s, key, nil, task.ID, nil)
			}
		}
	}
}

// ObserveApproval is called with every ToolApproval the watch shows. A call
// that starts waiting for a person becomes an entry of the conversation: the
// agent cannot tell (for it the call is just slow), the platform can.
func (m *Sessions) ObserveApproval(ta *atalayav1.ToolApproval) {
	ta = ta.DeepCopy()
	m.enqueue(func(ctx context.Context) {
		if ta.Spec.Decision != "" || ta.DeletionTimestamp != nil || !time.Now().Before(ta.Spec.ExpiresAt.Time) {
			return
		}
		var s atalayav1.AgentSession
		if err := m.Reader.Get(ctx, types.NamespacedName{Namespace: ta.Namespace, Name: ta.Spec.Session}, &s); err != nil {
			return
		}
		key := keyOf(&s)
		if known, err := m.Store.Has(ctx, key, conversation.TypeTool, "approval", ta.Name); err != nil || known {
			return
		}
		_, err := m.Store.Append(ctx, key, conversation.Event{
			Time: ta.CreationTimestamp.Time, Type: conversation.TypeTool, Connector: ta.Spec.Connector, Tool: ta.Spec.Tool, Arguments: ta.Spec.Arguments,
			Status: conversation.ToolAwaitingApproval, Approval: ta.Name, PolicyID: ta.Spec.Rule.Grant + "/" + ta.Spec.Rule.Name,
		}, "")
		if err != nil {
			m.Log.Error("recording an approval request", "error", err.Error(), "approval", ta.Namespace+"/"+ta.Name)
		}
	})
}

// Send delivers a user's message to the session's agent. It returns once
// the agent has taken the message; what the agent then does arrives in the
// conversation.
func (m *Sessions) Send(ctx context.Context, s *atalayav1.AgentSession, user User, text string) error {
	if strings.TrimSpace(text) == "" {
		return &ErrBadParameter{Problem: "text is required"}
	}
	phase, taskState := s.Status.Phase, s.Annotations[atalayav1.AnnotationTaskState]
	if session.Terminal(phase) {
		return &ErrConflict{Reason: fmt.Sprintf("the session is %s and takes no more messages", phase)}
	}
	if !session.TakesInput(phase, taskState) {
		return &ErrConflict{Reason: fmt.Sprintf("the session is %s: the agent is not waiting for a message", orPending(phase))}
	}
	if !routed(s) {
		return &ErrUnavailable{Reason: "the way to the session's agent is not ready yet"}
	}
	key := keyOf(s)
	taskID := ""
	if phase == atalayav1.SessionAwaitingInput {
		task, ok, err := m.Store.Task(ctx, key)
		if err != nil {
			return &ErrUnavailable{Reason: "the conversation store is not reachable"}
		}
		if !ok || task.ID == "" {
			return &ErrConflict{Reason: "the session waits for input but its task is not known"}
		}
		taskID = task.ID
	} else {
		claimed, err := m.Store.Claim(ctx, key)
		if err != nil {
			return &ErrUnavailable{Reason: "the conversation store is not reachable"}
		}
		if !claimed {
			return &ErrConflict{Reason: "the session's task is already starting"}
		}
	}
	err := m.deliver(ctx, s, taskID, text, audit.ActorUser, user.Name)
	if err != nil && taskID == "" {
		// The task did not start: the session can be started again.
		_ = m.Store.Release(context.WithoutCancel(ctx), key)
	}
	return err
}

// inputOrigin names, in the audit trail, who sent a session's spec.input:
// the AgentSchedule that started the session, or the session
// itself. A schedule is named only if it is both the session's controller
// and its label: an admission policy lets nobody but the operator set either
// (config/admission/session_origin.yaml).
func inputOrigin(s *atalayav1.AgentSession) string {
	if schedule := s.Labels[atalayav1.LabelSchedule]; schedule != "" {
		if owner := metav1.GetControllerOf(s); owner != nil && owner.Kind == "AgentSchedule" && owner.Name == schedule &&
			strings.HasPrefix(owner.APIVersion, atalayav1.GroupVersion.Group+"/") {
			return "agentschedule/" + s.Namespace + "/" + schedule
		}
	}
	return "agentsession/spec.input"
}

func orPending(p atalayav1.SessionPhase) string {
	if p == "" {
		return string(atalayav1.SessionPending)
	}
	return string(p)
}

// deliver records a message (audit trail first, then the conversation) and
// sends it to the agent.
func (m *Sessions) deliver(ctx context.Context, s *atalayav1.AgentSession, taskID, text, actorType, actor string) error {
	key := keyOf(s)
	ctx, span := m.tracer().Start(ctx, "session.message", trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String(telemetry.AttrSessionID, s.Name), attribute.String(telemetry.AttrNamespace, s.Namespace),
		attribute.String(telemetry.AttrAgentID, s.Spec.Agent), attribute.String(telemetry.AttrUser, actor)))
	defer span.End()
	fail := func(err error) error {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	// A message of a user is on record before the agent sees it.
	// The trail keeps who, when and a hash of the text; the text itself is in
	// the conversation.
	sum := sha256.Sum256([]byte(text))
	if err := m.Audit.Record(ctx, audit.Event{
		Kind: audit.KindRecord, Action: audit.ActionMessageSend, ActorType: actorType, ActorName: actor,
		Namespace: s.Namespace, Session: s.Name, Agent: s.Spec.Agent,
		ResourceKind: "AgentSession", ResourceNamespace: s.Namespace, ResourceName: s.Name,
		ArgumentsSHA256: hex.EncodeToString(sum[:]), Message: fmt.Sprintf("message of %d characters sent to the agent", len([]rune(text))),
	}); err != nil {
		m.Log.Error("audit record failed: the message is not sent", "error", err.Error())
		return fail(&ErrUnavailable{Reason: "the message could not be recorded in the audit trail, so it was not sent"})
	}
	if _, err := m.Store.Append(ctx, key, conversation.Event{Type: conversation.TypeMessage, Role: "user", Text: text}, telemetry.TraceID(ctx)); err != nil {
		return fail(&ErrUnavailable{Reason: "the conversation store is not reachable"})
	}

	message := a2a.Message{MessageID: a2a.NewID(), TaskID: taskID, Role: a2a.RoleUser, Parts: []a2a.Part{a2a.TextPart(text)}}
	timeout := m.StartTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	// A sandbox is ready when its container runs, which can be a moment
	// before the agent listens (seen with cold gVisor sandboxes), and its
	// route can lag behind too. A message nothing took is sent again until
	// the agent takes it or the time is up: it is recorded once, above.
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for wait := 100 * time.Millisecond; ; wait = min(2*wait, time.Second) {
		accepted := make(chan error, 1)
		// The stream outlives the request that started it, within the same trace.
		m.follow(context.WithoutCancel(ctx), s, key, &message, taskID, accepted)
		var err error
		select {
		case err = <-accepted:
			if err == nil {
				return nil
			}
		case <-deadline.C:
			// The attempt in flight is withdrawn: it must not be taken after
			// the caller was told it was not.
			m.stop(key)
			return fail(&ErrUnavailable{Reason: "the agent did not answer in time"})
		case <-ctx.Done():
			m.stop(key)
			return fail(ctx.Err())
		}
		if !notThereYet(err) {
			return fail(&ErrUnavailable{Reason: "the agent did not take the message: " + err.Error()})
		}
		select {
		case <-time.After(wait):
		case <-deadline.C:
			return fail(&ErrUnavailable{Reason: "the agent did not take the message: " + err.Error()})
		case <-ctx.Done():
			return fail(ctx.Err())
		}
	}
}

// notThereYet tells whether a message never reached the agent because the
// agent, or the way to it, was not up yet: the connection was refused, or the
// gateway answered that it found no route to the session or nobody listening
// behind it. Only those answers, by their text: any other 404 or 503 may come
// from an agent that took the message, and sending it again could run it twice.
func notThereYet(err error) bool {
	var answer *a2a.HTTPError
	if errors.As(err, &answer) {
		switch answer.Status {
		case http.StatusNotFound:
			return strings.Contains(answer.Body, "route not found")
		case http.StatusServiceUnavailable:
			return strings.Contains(answer.Body, "connection refused")
		}
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

// stop ends the stream of a session, if one is being followed.
func (m *Sessions) stop(key conversation.Key) {
	m.mu.Lock()
	current := m.streams[key]
	delete(m.streams, key)
	m.mu.Unlock()
	if current != nil {
		current.cancel()
	}
}

// follow sends a message (or, with none, subscribes to the session's task)
// and processes the events of the task until the agent closes the stream.
// accepted, if given, receives nil at the first event, or the error that
// kept the message from being taken.
func (m *Sessions) follow(ctx context.Context, s *atalayav1.AgentSession, key conversation.Key, message *a2a.Message, taskID string, accepted chan<- error) {
	ctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	if m.streams == nil {
		m.streams = map[conversation.Key]*stream{}
	}
	if previous := m.streams[key]; previous != nil {
		previous.cancel()
	}
	this := &stream{cancel: cancel}
	m.streams[key] = this
	m.mu.Unlock()

	// The agent cannot tell which session it serves: it is told, as baggage.
	if member, err := baggage.NewMember(telemetry.BaggageSession, s.Name); err == nil {
		if ns, err := baggage.NewMember(telemetry.BaggageNamespace, s.Namespace); err == nil {
			if bag, err := baggage.New(member, ns); err == nil {
				ctx = baggage.ContextWithBaggage(ctx, bag)
			}
		}
	}
	agent := m.Agent(s.Namespace, s.Name)
	namespace, name := s.Namespace, s.Name

	go func() {
		defer cancel()
		operation := a2a.MethodSendStreamingMessage
		if message == nil {
			operation = a2a.MethodSubscribeToTask
		}
		ctx, span := m.tracer().Start(ctx, "a2a "+operation, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
			attribute.String(telemetry.AttrSessionID, name), attribute.String(telemetry.AttrNamespace, namespace),
			attribute.String("rpc.system", "jsonrpc"), attribute.String("rpc.method", operation), attribute.String("a2a.version", a2a.Version)))
		defer span.End()

		follower := &follower{m: m, key: key, namespace: namespace, name: name, taskID: taskID}
		first := true
		each := func(ev a2a.StreamResponse) error {
			if first {
				first = false
				if accepted != nil {
					accepted <- nil
				}
			}
			follower.handle(ctx, ev)
			return nil
		}
		var err error
		if message != nil {
			err = agent.SendStreaming(ctx, a2a.SendMessageRequest{Message: *message}, each)
		} else {
			err = agent.Subscribe(ctx, taskID, each)
		}
		if first && accepted != nil {
			if err == nil {
				err = errors.New("the agent closed the stream without an event")
			}
			accepted <- err
		}
		if err != nil && ctx.Err() == nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			m.Log.Warn("the stream of a session ended with an error", "error", err.Error(), "session", namespace+"/"+name)
		}
		span.SetAttributes(attribute.String("a2a.task.id", follower.taskID), attribute.String("a2a.task.state", follower.state))
		m.mu.Lock()
		// Only if it is still this stream: a newer one may have replaced it.
		if m.streams[key] == this {
			delete(m.streams, key)
		}
		m.mu.Unlock()
	}()
}

// follower turns the events of one task's stream into entries of the
// conversation and reports of the task's state.
type follower struct {
	m               *Sessions
	key             conversation.Key
	namespace, name string
	taskID          string
	state           string
}

func eventTime(timestamp string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, timestamp); err == nil {
		return t
	}
	return time.Now()
}

const maxText = 16 << 10

func clipText(s string) string {
	if len(s) > maxText {
		return s[:maxText] + "…"
	}
	return s
}

func (f *follower) append(ctx context.Context, e conversation.Event) {
	if _, err := f.m.Store.Append(ctx, f.key, e, telemetry.TraceID(ctx)); err != nil {
		f.m.Log.Error("recording a conversation entry", "error", err.Error(), "session", f.namespace+"/"+f.name)
	}
}

func (f *follower) handle(ctx context.Context, ev a2a.StreamResponse) {
	switch {
	case ev.Task != nil:
		f.taskID = ev.Task.ID
		if err := f.m.Store.SetTask(ctx, f.key, conversation.Task{ID: ev.Task.ID, ContextID: ev.Task.ContextID}); err != nil {
			f.m.Log.Error("recording the session's task", "error", err.Error())
		}
		f.report(ctx, ev.Task.Status.State, "")

	case ev.StatusUpdate != nil:
		status := ev.StatusUpdate.Status
		at := eventTime(status.Timestamp)
		detail := ""
		if msg := status.Message; msg != nil {
			detail = msg.Text()
			if kind, _ := ev.StatusUpdate.Metadata[a2a.MetadataEvent].(string); kind == a2a.EventTool {
				for _, part := range msg.Parts {
					var tool a2a.ToolEvent
					if len(part.Data) == 0 || json.Unmarshal(part.Data, &tool) != nil || tool.Tool == "" {
						continue
					}
					f.append(ctx, conversation.Event{
						Time: at, Type: conversation.TypeTool, Connector: tool.Connector, Tool: tool.Tool, Arguments: clipText(tool.Arguments),
						Status: toolStatus(tool.Status), DurationMs: tool.DurationMs, Message: clipText(tool.Message),
					})
				}
			} else if detail != "" && status.State != a2a.StateCanceled {
				f.append(ctx, conversation.Event{Time: at, Type: conversation.TypeMessage, Role: "agent", Text: clipText(detail)})
			}
		}
		// The entries first, the state after: when the session changes
		// phase, what led to it is already in the conversation.
		f.report(ctx, status.State, detail)

	case ev.ArtifactUpdate != nil:
		var texts []string
		for _, part := range ev.ArtifactUpdate.Artifact.Parts {
			switch {
			case part.Text != "":
				texts = append(texts, part.Text)
			case len(part.Data) > 0:
				texts = append(texts, string(part.Data))
			}
		}
		if len(texts) > 0 {
			text := strings.Join(texts, "\n")
			if name := ev.ArtifactUpdate.Artifact.Name; name != "" {
				text = name + ": " + text
			}
			f.append(ctx, conversation.Event{Type: conversation.TypeMessage, Role: "agent", Text: clipText(text)})
		}

	case ev.Message != nil:
		if text := ev.Message.Text(); text != "" {
			f.append(ctx, conversation.Event{Type: conversation.TypeMessage, Role: "agent", Text: clipText(text)})
		}
	}
}

func toolStatus(s string) string {
	switch s {
	case conversation.ToolStarted, conversation.ToolSucceeded, conversation.ToolFailed, conversation.ToolDenied:
		return s
	}
	return conversation.ToolFailed
}

// report tells the operator the state of the task, when it changes.
func (f *follower) report(ctx context.Context, state a2a.TaskState, detail string) {
	reported := session.TaskState(state)
	if reported == "" || reported == f.state {
		return
	}
	f.state = reported
	if err := f.m.Store.SetTask(ctx, f.key, conversation.Task{State: reported}); err != nil {
		f.m.Log.Error("recording the task's state", "error", err.Error())
	}
	annotations := map[string]string{atalayav1.AnnotationTaskState: reported, atalayav1.AnnotationTaskID: f.taskID}
	if state == a2a.StateFailed || state == a2a.StateRejected {
		if len(detail) > 500 {
			detail = detail[:500] + "…"
		}
		annotations[atalayav1.AnnotationTaskMessage] = detail
	}
	// The report must arrive even if the stream is being torn down.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if err = f.m.Report(rctx, f.namespace, f.name, annotations); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	f.m.Log.Error("reporting the task's state", "error", err.Error(), "session", f.namespace+"/"+f.name, "state", reported)
}

// Cancel ends a session on behalf of a user: it asks the agent to stop its
// task (A2A CancelTask) and reports the task as canceled, which the
// operator turns into the Cancelled phase. The session is cancelled even if
// the agent cannot be reached: its sandbox goes away with it.
func (m *Sessions) Cancel(ctx context.Context, s *atalayav1.AgentSession, user User) error {
	if session.Terminal(s.Status.Phase) {
		return &ErrConflict{Reason: fmt.Sprintf("the session already ended (%s)", s.Status.Phase)}
	}
	key := keyOf(s)
	ctx, span := m.tracer().Start(ctx, "session.cancel", trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String(telemetry.AttrSessionID, s.Name), attribute.String(telemetry.AttrNamespace, s.Namespace), attribute.String(telemetry.AttrUser, user.Name)))
	defer span.End()
	if err := m.Audit.Record(ctx, audit.Event{
		Kind: audit.KindRecord, Action: audit.ActionSessionCancel, ActorType: audit.ActorUser, ActorName: user.Name,
		Namespace: s.Namespace, Session: s.Name, Agent: s.Spec.Agent,
		ResourceKind: "AgentSession", ResourceNamespace: s.Namespace, ResourceName: s.Name, Message: "session cancelled from a console",
	}); err != nil {
		return &ErrUnavailable{Reason: "the cancellation could not be recorded in the audit trail, so it was not done"}
	}
	taskID := s.Annotations[atalayav1.AnnotationTaskID]
	if task, ok, err := m.Store.Task(ctx, key); err == nil && ok && task.ID != "" {
		taskID = task.ID
	}
	if taskID != "" && routed(s) {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if _, err := m.Agent(s.Namespace, s.Name).CancelTask(cctx, taskID); err != nil {
			m.Log.Info("the agent did not confirm the cancellation; the session is cancelled anyway", "error", err.Error(), "session", s.Namespace+"/"+s.Name)
		}
		cancel()
	}
	m.stop(key)
	if err := m.Store.SetTask(ctx, key, conversation.Task{State: atalayav1.TaskStateCanceled}); err != nil {
		m.Log.Error("recording the task's state", "error", err.Error())
	}
	annotations := map[string]string{atalayav1.AnnotationTaskState: atalayav1.TaskStateCanceled}
	if taskID != "" {
		annotations[atalayav1.AnnotationTaskID] = taskID
	}
	if err := m.Report(ctx, s.Namespace, s.Name, annotations); err != nil {
		return &ErrUnavailable{Reason: "the cancellation could not be reported: " + err.Error()}
	}
	return nil
}
