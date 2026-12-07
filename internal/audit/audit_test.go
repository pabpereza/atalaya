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

package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestJSONLogWritesOneLineWithTheSharedFieldNames(t *testing.T) {
	var buf bytes.Buffer
	sink := NewJSONLog(&buf)
	err := sink.Record(context.Background(), Event{
		Kind: KindDecision, Decision: Deny, Reason: "arguments-not-allowed", PolicyID: "builtin/default-deny",
		Namespace: "team-sre", Pod: "sre-agent-x7k2p", Agent: "sre-agent", Session: "s1",
		Connector: "ops", Method: "tools/call", Tool: "purge_logs", ArgumentsSHA256: "abc",
		Duration: 1500 * time.Microsecond, Evaluation: 250 * time.Microsecond, Message: "no rule accepts these arguments",
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := bytes.Count(buf.Bytes(), []byte("\n")); n != 1 {
		t.Fatalf("%d lines written, want 1", n)
	}
	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]any{
		"event": "decision", "decision": "deny", "reason": "arguments-not-allowed", "policy.id": "builtin/default-deny",
		"session.id": "s1", "agent.id": "sre-agent", "k8s.namespace.name": "team-sre", "k8s.pod.name": "sre-agent-x7k2p",
		"connector.id": "ops", "mcp.method.name": "tools/call", "gen_ai.tool.name": "purge_logs",
		"tool.arguments.sha256": "abc", "duration_ms": 1.5, "evaluation_ms": 0.25,
	} {
		if got[key] != want {
			t.Errorf("%s = %v, want %v", key, got[key], want)
		}
	}
	if _, ok := got["tool.arguments"]; ok {
		t.Error("arguments were written although the event did not carry them")
	}
	if _, ok := got["time"]; !ok {
		t.Error("no timestamp")
	}
}

// The caller relies on the error to fail closed.
func TestJSONLogReportsAFailedWrite(t *testing.T) {
	if err := NewJSONLog(failingWriter{}).Record(context.Background(), Event{Kind: KindDecision}); err == nil {
		t.Fatal("a failed write was reported as recorded")
	}
}

// What a connector writes before it runs something is found by its own
// action, apart from the record of how the execution ended.
func TestExecutionStartHasItsOwnAction(t *testing.T) {
	for kind, want := range map[string]string{KindExecutionStarted: ActionExecutionStart, KindExecution: ActionExecution} {
		if got := normalize(Event{Kind: kind, Tool: "exec", Decision: Allow}).Action; got != want {
			t.Errorf("kind %q: action %q, want %q", kind, got, want)
		}
	}
	if records := expand(Event{Kind: KindExecutionStarted, Decision: Allow, CredentialRef: "openbao:x#y"}); len(records) != 1 {
		t.Errorf("the record written before an execution stands for %d records, want 1", len(records))
	}
}
