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

// Package audit records what the platform decided, on a path of its own:
// every policy decision and every use of a credential is written,
// never sampled, and the write is confirmed before the decision takes effect.
package audit

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"time"
)

// Kinds of event.
const (
	// KindDecision is the final verdict on a call.
	KindDecision = "decision"
	// KindApprovalRequested is written when a call starts waiting for a person.
	KindApprovalRequested = "approval-requested"
	// KindExecution is written by a platform connector for what it ran on
	// behalf of an agent: a command over SSH, a request to an HTTP API.
	KindExecution = "execution"
	// KindExecutionStarted is written by a platform connector BEFORE it runs
	// anything: what it is about to do, and for whom. If it cannot be written
	// nothing runs, so the trail always knows of an
	// execution, even if the record of its outcome (KindExecution) is lost.
	KindExecutionStarted = "execution-started"
	// KindUsage is written when a model call ends: the tokens it used and their cost.
	KindUsage = "usage"
)

// Verdicts.
const (
	Allow   = "allow"
	Deny    = "deny"
	Pending = "pending"
)

// Event is one audit record. Field names on the wire follow the convention
// of the egress proxy and of OpenTelemetry (see docs/api.md).
type Event struct {
	Time     time.Time
	Kind     string
	Decision string
	// Reason is a stable code; Message explains it to a person.
	Reason, Message string
	// PolicyID is the rule behind the decision: "<grant>/<rule>" or "builtin/...".
	PolicyID string

	// Who: empty when the caller could not be identified that far.
	Namespace, Pod, Agent, Session string

	// What.
	Connector string
	Method    string // JSON-RPC method of the call
	Tool      string
	// ArgumentsSHA256 identifies the arguments without storing them;
	// Arguments holds them only if the deployment asks for it.
	ArgumentsSHA256 string
	Arguments       string

	// Approval is the ToolApproval behind the decision, if any; ApprovalWait
	// is how long the call was held.
	Approval     string
	ApprovalWait time.Duration

	// CredentialRef names the credential the gateway adds to an allowed call
	// (never its value).
	CredentialRef string

	// Duration is the time to decide, without the wait for a person;
	// Identity and Evaluation are the two parts of it worth watching.
	Duration, Identity, Evaluation time.Duration

	// Attributes are the details of the kinds of event that have them (the
	// host, command and exit code of an execution, the tokens of a model
	// call...), keyed by their name on the wire. Never a secret.
	Attributes map[string]any

	// The fields below are what the PostgreSQL trail adds (postgres.go).

	// Source is the component that writes the record ("pdp", "egress-proxy", "bff").
	Source string
	// Action names what happened: one of the Action constants. Empty: derived
	// from the other fields (a tool call, an approval request...).
	Action string
	// ActorType is "user", "agent" or "system", and ActorName who. Empty: the
	// agent of the session.
	ActorType, ActorName string
	// Resource the action was on, when it is an object of the cluster.
	ResourceKind, ResourceNamespace, ResourceName string
	// Approver is the person who decided the approval behind the record, when known.
	Approver string
	// DestinationHost and DestinationPort of an egress connection.
	DestinationHost string
	DestinationPort int
	// TraceID and SpanID tie the record to the telemetry of the same request.
	// Empty: taken from the context given to Record.
	TraceID, SpanID string
}

// Sink stores audit events. Record returns only once the event is safely
// written; callers must not let a decision take effect if it fails.
type Sink interface {
	Record(ctx context.Context, e Event) error
}

// JSONLog writes one JSON object per line. It is the minimal sink: whoever
// collects the output of the process keeps the trail.
type JSONLog struct {
	mu sync.Mutex
	w  io.Writer
}

// NewJSONLog writes to w, typically os.Stdout.
func NewJSONLog(w io.Writer) *JSONLog { return &JSONLog{w: w} }

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

// Record writes the event in a single Write call, so lines never interleave.
func (l *JSONLog) Record(_ context.Context, e Event) error {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	line := map[string]any{
		"time":               e.Time.UTC().Format(time.RFC3339Nano),
		"event":              e.Kind,
		"decision":           e.Decision,
		"reason":             e.Reason,
		"policy.id":          e.PolicyID,
		"session.id":         e.Session,
		"agent.id":           e.Agent,
		"k8s.namespace.name": e.Namespace,
		"k8s.pod.name":       e.Pod,
		"connector.id":       e.Connector,
		"mcp.method.name":    e.Method,
		"duration_ms":        ms(e.Duration),
		"message":            e.Message,
	}
	optional := func(key, value string) {
		if value != "" {
			line[key] = value
		}
	}
	optional("gen_ai.tool.name", e.Tool)
	optional("tool.arguments.sha256", e.ArgumentsSHA256)
	optional("tool.arguments", e.Arguments)
	optional("approval.id", e.Approval)
	optional("credential.ref", e.CredentialRef)
	if e.Identity > 0 {
		line["identity_ms"] = ms(e.Identity)
	}
	if e.Evaluation > 0 {
		line["evaluation_ms"] = ms(e.Evaluation)
	}
	if e.ApprovalWait > 0 {
		line["approval.wait_ms"] = ms(e.ApprovalWait)
	}
	for key, value := range e.Attributes {
		if _, taken := line[key]; !taken {
			line[key] = value
		}
	}
	b, err := json.Marshal(line)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, err = l.w.Write(append(b, '\n'))
	return err
}

// Memory keeps events in memory, for tests.
type Memory struct {
	mu     sync.Mutex
	events []Event
	// Err, if set, makes every Record fail.
	Err error
}

func (m *Memory) Record(_ context.Context, e Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.Err != nil {
		return m.Err
	}
	m.events = append(m.events, e)
	return nil
}

// Events returns a copy of what was recorded.
func (m *Memory) Events() []Event {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]Event(nil), m.events...)
}
