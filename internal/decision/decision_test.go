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

package decision

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/approval"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/policy"
)

const ns = "team-sre"

var token = identity.PodRef{Namespace: ns, Name: "sbx-1", UID: "uid-1", ServiceAccount: "sre-agent"}

type fixture struct {
	*Service
	audit     *audit.Memory
	approvals *approval.Manager
	client    client.Client
	identify  error
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = atalayav1.AddToScheme(scheme)
	session := &atalayav1.AgentSession{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "s1", UID: "session-uid"}}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(session).Build()
	engine := &policy.Engine{}
	selector := []atalayav1.GrantSubject{{AgentSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}}}}
	if _, err := engine.Load(context.Background(), []atalayav1.ConnectorGrant{{
		ObjectMeta: metav1.ObjectMeta{Name: "sre-ops"},
		Spec: atalayav1.ConnectorGrantSpec{Connector: "ops", Subjects: selector,
			ApprovalTimeout: &metav1.Duration{Duration: time.Minute},
			Tools: []atalayav1.ToolRule{
				{Name: "read", Tools: []string{"get_status"}},
				{Name: "restart", Tools: []string{"restart_service"}, RequireApproval: true},
			}},
	}}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{audit: &audit.Memory{}, client: c, approvals: &approval.Manager{Client: c, Reader: c}}
	f.Service = &Service{
		Ready: func() bool { return true },
		Identify: func(context.Context, identity.PodRef) (identity.Caller, error) {
			caller := identity.Caller{Namespace: ns, Pod: "sbx-1", Agent: "sre-agent"}
			if f.identify != nil {
				return caller, f.identify
			}
			caller.Session, caller.AgentLabels = "s1", map[string]string{"role": "responder"}
			return caller, nil
		},
		Connector: func(_ context.Context, name string) (*atalayav1.Connector, error) {
			if name != "ops" {
				return nil, errors.New("not found")
			}
			return &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorMCP,
				MCP: &atalayav1.MCPConnector{URL: "https://mcp.example/mcp", Auth: &atalayav1.CredentialInjection{
					SecretRef: atalayav1.SecretRef{Store: atalayav1.SecretStoreKubernetes, Path: "ops-credential", Key: "token"}}}}}, nil
		},
		NamespaceLabels: func(context.Context, string) (map[string]string, error) { return nil, nil },
		Policy:          engine, Approvals: f.approvals, Audit: f.audit, MaxApprovalWait: 10 * time.Minute,
	}
	return f
}

func toolCall(tool, arguments string) Call {
	return Call{Connector: "ops", Method: MethodToolsCall, Token: token, Params: []byte(`{"name":"` + tool + `","arguments":` + arguments + `}`)}
}

func (f *fixture) last(t *testing.T) audit.Event {
	t.Helper()
	events := f.audit.Events()
	if len(events) == 0 {
		t.Fatal("nothing was recorded")
	}
	return events[len(events)-1]
}

func TestEveryDecisionIsRecordedBeforeItIsReturned(t *testing.T) {
	for _, tc := range []struct {
		name            string
		call            Call
		allow           bool
		reason, policy  string
		credentialInLog bool
	}{
		{"allowed tool", toolCall("get_status", `{"service":"nginx"}`), true, policy.ReasonAllowed, "sre-ops/read", true},
		{"tool without rule", toolCall("delete_database", `{}`), false, policy.ReasonToolNotAllowed, policy.DefaultDenyPolicyID, false},
		{"duplicate keys", toolCall("get_status", `{"a":1,"a":2}`), false, ReasonBadRequest, policy.DefaultDenyPolicyID, false},
		{"arguments not an object", toolCall("get_status", `[1]`), false, ReasonBadRequest, policy.DefaultDenyPolicyID, false},
		{"no tool name", Call{Connector: "ops", Method: MethodToolsCall, Token: token, Params: []byte(`{}`)}, false, ReasonBadRequest, policy.DefaultDenyPolicyID, false},
		{"unknown connector", Call{Connector: "nope", Method: MethodToolsCall, Token: token, Params: []byte(`{"name":"x"}`)}, false, ReasonConnectorUnknown, policy.DefaultDenyPolicyID, false},
		{"no connector", Call{Method: MethodToolsCall, Token: token}, false, ReasonConnectorUnknown, policy.DefaultDenyPolicyID, false},
		{"session method with a grant", Call{Connector: "ops", Method: "tools/list", Token: token}, true, policy.ReasonAllowed, PolicyConnectorAccess, false},
		{"notification", Call{Connector: "ops", Method: "notifications/initialized", Token: token}, true, policy.ReasonAllowed, PolicyConnectorAccess, false},
		{"resources are not offered", Call{Connector: "ops", Method: "resources/read", Token: token}, false, ReasonMethodNotAllowed, policy.DefaultDenyPolicyID, false},
		{"prompts are not offered", Call{Connector: "ops", Method: "prompts/get", Token: token}, false, ReasonMethodNotAllowed, policy.DefaultDenyPolicyID, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			v := f.Decide(context.Background(), tc.call)
			if v.Allow != tc.allow || v.Reason != tc.reason {
				t.Fatalf("verdict = %+v, want allow=%v reason=%s", v, tc.allow, tc.reason)
			}
			e := f.last(t)
			if (e.Decision == audit.Allow) != tc.allow || e.Reason != tc.reason || e.PolicyID != tc.policy {
				t.Errorf("recorded %s/%s by %s", e.Decision, e.Reason, e.PolicyID)
			}
			if e.Agent != "sre-agent" || e.Session != "s1" || e.Pod != "sbx-1" || e.Namespace != ns {
				t.Errorf("recorded caller = %+v", e)
			}
			if (e.CredentialRef == "kubernetes:ops-credential#token") != tc.credentialInLog {
				t.Errorf("credential.ref = %q", e.CredentialRef)
			}
			if e.Arguments != "" {
				t.Error("arguments were recorded although the service was not asked to")
			}
		})
	}
}

func TestFailsClosed(t *testing.T) {
	call := toolCall("get_status", `{}`)
	t.Run("not ready", func(t *testing.T) {
		f := newFixture(t)
		f.Ready = func() bool { return false }
		if v := f.Decide(context.Background(), call); v.Allow || v.Reason != ReasonNotReady {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("caller not identified", func(t *testing.T) {
		f := newFixture(t)
		f.identify = &identity.Error{Reason: identity.ReasonNotClaimed, Detail: "warm pod"}
		if v := f.Decide(context.Background(), call); v.Allow || v.Reason != identity.ReasonNotClaimed {
			t.Fatalf("%+v", v)
		}
		if e := f.last(t); e.Session != "" || e.Pod != "sbx-1" {
			t.Errorf("recorded caller = %+v", e)
		}
	})
	t.Run("policy not loaded", func(t *testing.T) {
		f := newFixture(t)
		f.Policy = &policy.Engine{}
		if v := f.Decide(context.Background(), call); v.Allow || v.Reason != ReasonPolicyUnavailable {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("namespace unreadable", func(t *testing.T) {
		f := newFixture(t)
		f.NamespaceLabels = func(context.Context, string) (map[string]string, error) { return nil, errors.New("boom") }
		if v := f.Decide(context.Background(), call); v.Allow || v.Reason != ReasonPolicyUnavailable {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("audit cannot be written: an allowed call is denied", func(t *testing.T) {
		f := newFixture(t)
		f.audit.Err = errors.New("disk full")
		if v := f.Decide(context.Background(), call); v.Allow || v.Reason != ReasonAuditUnavailable {
			t.Fatalf("%+v", v)
		}
	})
}

// decideHeld runs a call that needs approval and hands the pending ToolApproval to act.
func decideHeld(t *testing.T, f *fixture, ctx context.Context, act func(*atalayav1.ToolApproval)) Verdict {
	t.Helper()
	done := make(chan Verdict, 1)
	go func() { done <- f.Decide(ctx, toolCall("restart_service", `{ "service": "nginx" }`)) }()
	var list atalayav1.ToolApprovalList
	for deadline := time.Now().Add(5 * time.Second); len(list.Items) == 0; {
		if time.Now().After(deadline) {
			t.Fatal("no ToolApproval was created")
		}
		time.Sleep(5 * time.Millisecond)
		_ = f.client.List(context.Background(), &list, client.InNamespace(ns))
	}
	// The request is on record before anybody decides.
	if e := f.last(t); e.Kind != audit.KindApprovalRequested || e.Approval != list.Items[0].Name {
		t.Errorf("recorded before the wait: %+v", e)
	}
	act(&list.Items[0])
	select {
	case v := <-done:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("the held call never returned")
		return Verdict{}
	}
}

func TestApprovals(t *testing.T) {
	t.Run("approved", func(t *testing.T) {
		f := newFixture(t)
		v := decideHeld(t, f, context.Background(), func(ta *atalayav1.ToolApproval) {
			if ta.Spec.Session != "s1" || ta.Spec.Agent != "sre-agent" || ta.Spec.Connector != "ops" || ta.Spec.Tool != "restart_service" ||
				ta.Spec.Arguments != `{"service":"nginx"}` || ta.Spec.Rule != (atalayav1.ApprovalRule{Grant: "sre-ops", Name: "restart"}) {
				t.Errorf("approval spec = %+v", ta.Spec)
			}
			if len(ta.OwnerReferences) != 1 || ta.OwnerReferences[0].UID != types.UID("session-uid") {
				t.Errorf("owner = %+v", ta.OwnerReferences)
			}
			ta.Spec.Decision, ta.Spec.Comment = atalayav1.ApprovalApproved, "go ahead"
			f.approvals.Observe(ta)
		})
		if !v.Allow || v.Reason != ReasonApproved {
			t.Fatalf("%+v", v)
		}
		if e := f.last(t); e.Decision != audit.Allow || e.PolicyID != "sre-ops/restart" || e.Approval == "" || e.CredentialRef == "" {
			t.Errorf("recorded %+v", e)
		}
	})
	t.Run("rejected", func(t *testing.T) {
		f := newFixture(t)
		v := decideHeld(t, f, context.Background(), func(ta *atalayav1.ToolApproval) {
			ta.Spec.Decision, ta.Spec.Comment = atalayav1.ApprovalRejected, "not now"
			f.approvals.Observe(ta)
		})
		if v.Allow || v.Reason != ReasonApprovalRejected || !strings.Contains(v.Message, "not now") {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("approved, but for other arguments", func(t *testing.T) {
		f := newFixture(t)
		v := decideHeld(t, f, context.Background(), func(ta *atalayav1.ToolApproval) {
			ta.Spec.Decision, ta.Spec.Arguments = atalayav1.ApprovalApproved, `{"service":"postgres"}`
			f.approvals.Observe(ta)
		})
		if v.Allow {
			t.Fatalf("an approval that does not describe the call let it through: %+v", v)
		}
	})
	t.Run("an approval of the same name but another object", func(t *testing.T) {
		f := newFixture(t)
		v := decideHeld(t, f, context.Background(), func(ta *atalayav1.ToolApproval) {
			ta.UID, ta.Spec.Decision = "someone-elses", atalayav1.ApprovalApproved
			f.approvals.Observe(ta)
		})
		if v.Allow || v.Reason != ReasonApprovalCancelled {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("deleted while pending", func(t *testing.T) {
		f := newFixture(t)
		v := decideHeld(t, f, context.Background(), func(ta *atalayav1.ToolApproval) { f.approvals.Forget(ta) })
		if v.Allow || v.Reason != ReasonApprovalCancelled {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("expired", func(t *testing.T) {
		f := newFixture(t)
		f.MaxApprovalWait = 1100 * time.Millisecond // also proves the cap on the grant's timeout (1m)
		v := decideHeld(t, f, context.Background(), func(*atalayav1.ToolApproval) {})
		if v.Allow || v.Reason != ReasonApprovalExpired {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("the caller gives up: the request is withdrawn", func(t *testing.T) {
		f := newFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		v := decideHeld(t, f, ctx, func(*atalayav1.ToolApproval) { cancel() })
		if v.Allow || v.Reason != ReasonApprovalCancelled {
			t.Fatalf("%+v", v)
		}
		var list atalayav1.ToolApprovalList
		_ = f.client.List(context.Background(), &list)
		if len(list.Items) != 0 {
			t.Errorf("%d approval(s) left behind", len(list.Items))
		}
		if e := f.last(t); e.Reason != ReasonApprovalCancelled {
			t.Errorf("the abandoned call was not recorded: %+v", e)
		}
	})
	t.Run("approved, but the session ended meanwhile", func(t *testing.T) {
		f := newFixture(t)
		v := decideHeld(t, f, context.Background(), func(ta *atalayav1.ToolApproval) {
			f.identify = &identity.Error{Reason: identity.ReasonSessionNotActive, Detail: "completed"}
			ta.Spec.Decision = atalayav1.ApprovalApproved
			f.approvals.Observe(ta)
		})
		if v.Allow || v.Reason != identity.ReasonSessionNotActive {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("the approval cannot be created", func(t *testing.T) {
		f := newFixture(t)
		f.identify = nil
		f.Identify = func(context.Context, identity.PodRef) (identity.Caller, error) {
			return identity.Caller{Namespace: ns, Pod: "sbx-1", Agent: "sre-agent", Session: "gone", AgentLabels: map[string]string{"role": "responder"}}, nil
		}
		if v := f.Decide(context.Background(), toolCall("restart_service", `{}`)); v.Allow || v.Reason != ReasonApprovalUnavailable {
			t.Fatalf("%+v", v)
		}
	})
}
