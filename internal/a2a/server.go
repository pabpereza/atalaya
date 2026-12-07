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

package a2a

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sync"
	"time"
)

// ErrCanceled is the cause of a task's context when CancelTask stops it.
var ErrCanceled = errors.New("task canceled")

// Handler runs one task: it is called once, with the message that started
// it, and returns when the task is over. A nil error completes the task with
// the returned text as its last message; ErrCanceled (the context's cause
// after CancelTask) cancels it; any other error fails it.
type Handler func(ctx context.Context, run *Run) (reply string, err error)

// Server serves the JSON-RPC binding for one agent. Tasks live in memory:
// an agent in a sandbox lasts as long as its session.
type Server struct {
	Card    AgentCard
	Handler Handler
	// RequestContext, if set, derives the context of a task (or of the rest
	// of it, after an input) from the request that carried the message: this
	// is where a trace context is taken from the headers.
	RequestContext func(ctx context.Context, r *http.Request) context.Context

	mu    sync.Mutex
	tasks map[string]*task
}

// NewID returns a random identifier.
func NewID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func now() string { return time.Now().UTC().Format(time.RFC3339Nano) }

// input is a message that continues a task, with the context it came in.
type input struct {
	message Message
	ctx     context.Context
}

type task struct {
	mu       sync.Mutex
	snapshot Task
	events   []StreamResponse
	changed  chan struct{} // closed and replaced on every event
	inputs   chan input
	cancel   context.CancelCauseFunc
}

func (t *task) emit(ev StreamResponse) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case ev.StatusUpdate != nil:
		t.snapshot.Status = ev.StatusUpdate.Status
		if m := ev.StatusUpdate.Status.Message; m != nil {
			t.snapshot.History = append(t.snapshot.History, *m)
		}
	case ev.ArtifactUpdate != nil:
		t.snapshot.Artifacts = append(t.snapshot.Artifacts, ev.ArtifactUpdate.Artifact)
	}
	t.events = append(t.events, ev)
	close(t.changed)
	t.changed = make(chan struct{})
}

// view returns a copy of the task, the events from an index on, and the
// channel that tells of the next one.
func (t *task) view(from int) (Task, []StreamResponse, <-chan struct{}) {
	t.mu.Lock()
	defer t.mu.Unlock()
	snap := t.snapshot
	snap.History = append([]Message(nil), t.snapshot.History...)
	snap.Artifacts = append([]Artifact(nil), t.snapshot.Artifacts...)
	var evs []StreamResponse
	if from < len(t.events) {
		evs = append(evs, t.events[from:]...)
	}
	return snap, evs, t.changed
}

func (t *task) state() TaskState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.snapshot.Status.State
}

// Run is what a Handler does a task with.
type Run struct {
	TaskID, ContextID string
	// Input is the message that started the task.
	Input Message
	t     *task
}

func (r *Run) status(state TaskState, metadata map[string]any, parts ...Part) {
	st := TaskStatus{State: state, Timestamp: now()}
	if len(parts) > 0 {
		st.Message = &Message{MessageID: NewID(), ContextID: r.ContextID, TaskID: r.TaskID, Role: RoleAgent, Parts: parts, Metadata: metadata}
	}
	r.t.emit(StreamResponse{StatusUpdate: &TaskStatusUpdateEvent{TaskID: r.TaskID, ContextID: r.ContextID, Status: st, Metadata: metadata}})
}

// Say sends a message of the agent while it works.
func (r *Run) Say(text string) { r.status(StateWorking, nil, TextPart(text)) }

// Report sends structured progress while the agent works: metadata tells
// what kind of event it is, the parts carry it.
func (r *Run) Report(metadata map[string]any, parts ...Part) {
	r.status(StateWorking, metadata, parts...)
}

// Artifact publishes an output of the task.
func (r *Run) Artifact(name string, parts ...Part) {
	r.t.emit(StreamResponse{ArtifactUpdate: &TaskArtifactUpdateEvent{
		TaskID: r.TaskID, ContextID: r.ContextID, LastChunk: true,
		Artifact: Artifact{ArtifactID: NewID(), Name: name, Parts: parts},
	}})
}

// Ask puts the task in input-required with a question and waits for the
// client's next message. The returned context is the one that message came
// in (its trace), still canceled by CancelTask.
func (r *Run) Ask(ctx context.Context, question string) (Message, context.Context, error) {
	r.status(StateInputRequired, nil, TextPart(question))
	select {
	case in := <-r.t.inputs:
		r.status(StateWorking, nil)
		next, cancel := context.WithCancelCause(in.ctx)
		// The task's own cancellation still applies to the new context.
		go func() {
			select {
			case <-ctx.Done():
				cancel(context.Cause(ctx))
			case <-next.Done():
			}
		}()
		return in.message, next, nil
	case <-ctx.Done():
		return Message{}, ctx, context.Cause(ctx)
	}
}

func (s *Server) lookup(id string) *task {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[id]
}

// start creates a task for a message and runs the handler.
func (s *Server) start(ctx context.Context, msg Message) *task {
	contextID := msg.ContextID
	if contextID == "" {
		contextID = NewID()
	}
	id := NewID()
	msg.TaskID, msg.ContextID = id, contextID
	t := &task{changed: make(chan struct{}), inputs: make(chan input)}
	t.snapshot = Task{ID: id, ContextID: contextID, Status: TaskStatus{State: StateSubmitted, Timestamp: now()}, History: []Message{msg}}
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	t.cancel = cancel
	s.mu.Lock()
	if s.tasks == nil {
		s.tasks = map[string]*task{}
	}
	s.tasks[id] = t
	s.mu.Unlock()

	run := &Run{TaskID: id, ContextID: contextID, Input: msg, t: t}
	go func() {
		defer cancel(nil)
		run.status(StateWorking, nil)
		reply, err := s.safeHandle(runCtx, run)
		var parts []Part
		if reply != "" {
			parts = []Part{TextPart(reply)}
		}
		switch {
		case err == nil:
			run.status(StateCompleted, nil, parts...)
		case errors.Is(err, ErrCanceled) || errors.Is(context.Cause(runCtx), ErrCanceled):
			run.status(StateCanceled, nil, TextPart("canceled"))
		default:
			run.status(StateFailed, nil, TextPart(err.Error()))
		}
	}()
	return t
}

func (s *Server) safeHandle(ctx context.Context, run *Run) (reply string, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("agent panic: %v", p)
		}
	}()
	return s.Handler(ctx, run)
}

// ServeHTTP serves the agent card and the JSON-RPC endpoint (any other path).
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == AgentCardPath {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Card)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST a JSON-RPC request", http.StatusMethodNotAllowed)
		return
	}
	var req rpcRequest
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil || json.Unmarshal(body, &req) != nil {
		writeRPC(w, nil, nil, rpcError(CodeParseError, "Invalid JSON payload"))
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPC(w, req.ID, nil, rpcError(CodeInvalidRequest, "Request payload validation error"))
		return
	}
	// An empty header means 0.3 (section 3.6), which this server does not speak.
	version := r.Header.Get(VersionHeader)
	if version == "" {
		version = r.URL.Query().Get(VersionHeader)
	}
	if version != Version {
		writeRPC(w, req.ID, nil, rpcError(CodeVersionNotSupported, "The requested A2A protocol version %q is not supported by this agent (it speaks %s)", version, Version))
		return
	}
	ctx := r.Context()
	if s.RequestContext != nil {
		ctx = s.RequestContext(ctx, r)
	}

	switch req.Method {
	case MethodSendMessage, MethodSendStreamingMessage:
		var params SendMessageRequest
		if err := json.Unmarshal(req.Params, &params); err != nil || len(params.Message.Parts) == 0 {
			writeRPC(w, req.ID, nil, rpcError(CodeInvalidParams, "Invalid parameters: a message with at least one part is required"))
			return
		}
		if params.Message.Role == "" {
			params.Message.Role = RoleUser
		}
		t, from, rerr := s.deliver(ctx, params.Message)
		if rerr != nil {
			writeRPC(w, req.ID, nil, rerr)
			return
		}
		if req.Method == MethodSendStreamingMessage {
			s.stream(w, r, req.ID, t, from, true)
			return
		}
		if params.Configuration == nil || !params.Configuration.ReturnImmediately {
			s.settle(r.Context(), t, from)
		}
		snap, _, _ := t.view(0)
		writeRPC(w, req.ID, SendMessageResponse{Task: &snap}, nil)

	case MethodGetTask, MethodCancelTask, MethodSubscribeToTask:
		var params TaskRequest
		if err := json.Unmarshal(req.Params, &params); err != nil || params.ID == "" {
			writeRPC(w, req.ID, nil, rpcError(CodeInvalidParams, "Invalid parameters: id is required"))
			return
		}
		t := s.lookup(params.ID)
		if t == nil {
			writeRPC(w, req.ID, nil, rpcError(CodeTaskNotFound, "Task not found"))
			return
		}
		switch req.Method {
		case MethodGetTask:
			snap, _, _ := t.view(0)
			writeRPC(w, req.ID, snap, nil)
		case MethodCancelTask:
			if t.state().Terminal() {
				writeRPC(w, req.ID, nil, rpcError(CodeTaskNotCancelable, "Task cannot be canceled: it is %s", t.state()))
				return
			}
			t.cancel(ErrCanceled)
			// The handler is given a moment to stop; the answer carries whatever state it reached.
			deadline := time.After(5 * time.Second)
			for !t.state().Terminal() {
				_, _, changed := t.view(0)
				select {
				case <-changed:
				case <-deadline:
					snap, _, _ := t.view(0)
					writeRPC(w, req.ID, snap, nil)
					return
				}
			}
			snap, _, _ := t.view(0)
			writeRPC(w, req.ID, snap, nil)
		case MethodSubscribeToTask:
			if t.state().Terminal() {
				writeRPC(w, req.ID, nil, rpcError(CodeUnsupportedOperation, "The task is in a terminal state"))
				return
			}
			_, evs, _ := t.view(0)
			s.stream(w, r, req.ID, t, len(evs), false)
		}
	default:
		writeRPC(w, req.ID, nil, rpcError(CodeMethodNotFound, "Method not found"))
	}
}

// deliver starts a task for a message, or hands the message to the task it
// names if that task waits for input. It returns the index of the first
// event that follows the message.
func (s *Server) deliver(ctx context.Context, msg Message) (*task, int, *Error) {
	if msg.MessageID == "" {
		msg.MessageID = NewID()
	}
	if msg.TaskID == "" {
		return s.start(ctx, msg), 0, nil
	}
	t := s.lookup(msg.TaskID)
	if t == nil {
		return nil, 0, rpcError(CodeTaskNotFound, "Task not found")
	}
	state := t.state()
	if state.Terminal() {
		return nil, 0, rpcError(CodeUnsupportedOperation, "The task is in a terminal state (%s) and accepts no more messages", state)
	}
	t.mu.Lock()
	from := len(t.events)
	t.snapshot.History = append(t.snapshot.History, msg)
	t.mu.Unlock()
	select {
	case t.inputs <- input{message: msg, ctx: context.WithoutCancel(ctx)}:
		return t, from, nil
	case <-time.After(2 * time.Second):
		return nil, 0, rpcError(CodeUnsupportedOperation, "The task is %s and is not waiting for a message", state)
	}
}

// settle waits until the task is over or waits for its client again. The
// task was just given a message: the state it was in before the message
// (waiting for input) does not count until something has happened since.
func (s *Server) settle(ctx context.Context, t *task, from int) {
	progressed := false
	for {
		_, evs, changed := t.view(from)
		from += len(evs)
		progressed = progressed || len(evs) > 0
		if st := t.state(); st.Terminal() || (st.Interrupted() && progressed && len(evs) == 0) {
			return
		}
		if len(evs) > 0 {
			continue
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// stream writes the task and then its events from an index on, until the
// task is over or waits for its client. After a message (afterMessage) the
// state the task was in before it does not end the stream: a task that was
// waiting for input is only waiting again once it has asked again.
func (s *Server) stream(w http.ResponseWriter, r *http.Request, id json.RawMessage, t *task, from int, afterMessage bool) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeRPC(w, id, nil, rpcError(CodeInternalError, "streaming is not supported on this connection"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	send := func(ev StreamResponse) bool {
		b, err := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: id, Result: ev})
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	snap, _, _ := t.view(from)
	if from > 0 {
		// The events before the index are already known to the client: the task as it was then.
		snap.History, snap.Artifacts = nil, nil
	}
	first := snap
	if from == 0 {
		first.Status = TaskStatus{State: StateSubmitted, Timestamp: snap.Status.Timestamp}
		first.Artifacts = nil
	}
	if !send(StreamResponse{Task: &first}) {
		return
	}
	keepAlive := time.NewTicker(15 * time.Second)
	defer keepAlive.Stop()
	progressed := !afterMessage
	for {
		_, evs, changed := t.view(from)
		for _, ev := range evs {
			if !send(ev) {
				return
			}
		}
		from += len(evs)
		if len(evs) > 0 {
			progressed = true
			continue // look again before deciding the stream is over
		}
		if st := t.state(); st.Terminal() || (st.Interrupted() && progressed) {
			return
		}
		select {
		case <-changed:
		case <-keepAlive.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result any, rerr *Error) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(rpcResponse{JSONRPC: "2.0", ID: id, Result: result, Error: rerr})
}
