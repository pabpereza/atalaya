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
	"errors"
	"reflect"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	gatewayfake "github.com/pabpereza/atalaya/internal/gateway/fake"
	"github.com/pabpereza/atalaya/internal/network"
	providerfake "github.com/pabpereza/atalaya/internal/provider/fake"
)

func governanceClient(t *testing.T, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = atalayav1.AddToScheme(scheme)
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithStatusSubresource(
		&atalayav1.Agent{}, &atalayav1.AgentSession{}, &atalayav1.Connector{}, &atalayav1.ConnectorGrant{},
		&atalayav1.ModelProvider{}, &atalayav1.ToolApproval{}, &atalayav1.AgentSchedule{}, &atalayav1.AgentPolicy{}, &atalayav1.PolicyBinding{}, &atalayav1.ClusterEgressPolicy{}).Build()
}

func request(o client.Object) ctrl.Request {
	return ctrl.Request{NamespacedName: client.ObjectKeyFromObject(o)}
}

func teamNamespace(name, team string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{"team": team}}}
}

func labelledAgent(namespace, name, role string) *atalayav1.Agent {
	return &atalayav1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Labels: map[string]string{"role": role}}, Spec: atalayav1.AgentSpec{Image: "example/agent:1"}}
}

func sreGrant(rules ...atalayav1.ToolRule) *atalayav1.ConnectorGrant {
	return &atalayav1.ConnectorGrant{ObjectMeta: metav1.ObjectMeta{Name: "sre-ops", Generation: 2}, Spec: atalayav1.ConnectorGrantSpec{
		Connector: "ops",
		Subjects: []atalayav1.GrantSubject{{
			NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "sre"}},
			AgentSelector:     &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}},
		}},
		Tools: rules,
	}}
}

var opsConnector = &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: "ops", Generation: 1}, Spec: atalayav1.ConnectorSpec{
	Type: atalayav1.ConnectorMCP, MCP: &atalayav1.MCPConnector{URL: "https://mcp.example/mcp"}}}

func TestGrantStatus(t *testing.T) {
	read := atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}}
	broken := atalayav1.ToolRule{Name: "broken", Tools: []string{"x"}, When: []atalayav1.ArgumentCondition{{Argument: "a", Operator: atalayav1.ArgumentMatches, Values: []string{"("}}}}
	world := []client.Object{
		teamNamespace("team-sre", "sre"), teamNamespace("team-web", "web"),
		labelledAgent("team-sre", "a", "responder"), labelledAgent("team-sre", "b", "responder"),
		labelledAgent("team-sre", "c", "writer"), labelledAgent("team-web", "d", "responder"),
	}
	for _, tc := range []struct {
		name    string
		grant   *atalayav1.ConnectorGrant
		extra   []client.Object
		matched int32
		status  metav1.ConditionStatus
		reason  string
	}{
		{"enforced", sreGrant(read), []client.Object{opsConnector.DeepCopy()}, 2, metav1.ConditionTrue, ReasonGrantEnforced},
		{"connector missing", sreGrant(read), nil, 2, metav1.ConditionFalse, ReasonConnectorNotFound},
		{"rule that cannot be compiled", sreGrant(read, broken), []client.Object{opsConnector.DeepCopy()}, 2, metav1.ConditionFalse, ReasonInvalidRule},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := governanceClient(t, append(append([]client.Object{tc.grant}, world...), tc.extra...)...)
			if _, err := (&ConnectorGrantReconciler{Client: c}).Reconcile(context.Background(), request(tc.grant)); err != nil {
				t.Fatal(err)
			}
			var got atalayav1.ConnectorGrant
			_ = c.Get(context.Background(), client.ObjectKeyFromObject(tc.grant), &got)
			ready := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionReady)
			if got.Status.MatchedAgents != tc.matched || got.Status.ObservedGeneration != 2 || ready == nil || ready.Status != tc.status || ready.Reason != tc.reason {
				t.Errorf("status = %+v", got.Status)
			}
		})
	}
}

func TestAgentStatusShowsEffectivePermissions(t *testing.T) {
	grant := sreGrant(
		atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}},
		atalayav1.ToolRule{Name: "restart", Tools: []string{"restart_service"}, RequireApproval: true},
	)
	c := governanceClient(t, grant, teamNamespace("team-sre", "sre"), teamNamespace("team-web", "web"),
		labelledAgent("team-sre", "a", "responder"), labelledAgent("team-web", "d", "responder"))
	want := []atalayav1.EffectivePermission{{Connector: "ops", Tools: []string{"get_status", "restart_service"}, ApprovalRequired: []string{"restart_service"}, Grants: []string{"sre-ops"}}}

	got, _, err := EffectivePermissions(context.Background(), c, labelledAgent("team-sre", "a", "responder"))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("selected agent: %+v, %v", got, err)
	}
	// Same labels, but the namespace is not the one the grant selects.
	got, _, err = EffectivePermissions(context.Background(), c, labelledAgent("team-web", "d", "responder"))
	if err != nil || len(got) != 0 {
		t.Errorf("agent of another team: %+v, %v", got, err)
	}
}

func approvalFor(name string, expires time.Time, decision atalayav1.ApprovalDecision) *atalayav1.ToolApproval {
	return &atalayav1.ToolApproval{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name, Labels: map[string]string{atalayav1.LabelSession: "s1"}},
		Spec: atalayav1.ToolApprovalSpec{Session: "s1", Agent: "a", Connector: "ops", Tool: "restart_service", Arguments: "{}",
			Rule: atalayav1.ApprovalRule{Grant: "sre-ops", Name: "restart"}, ExpiresAt: metav1.NewTime(expires), Decision: decision},
	}
}

func TestToolApprovalStatus(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		ta      *atalayav1.ToolApproval
		phase   atalayav1.ApprovalPhase
		requeue time.Duration
	}{
		{"undecided", approvalFor("p", now.Add(5*time.Minute), ""), atalayav1.ApprovalPhasePending, 5 * time.Minute},
		{"approved", approvalFor("a", now.Add(5*time.Minute), atalayav1.ApprovalApproved), atalayav1.ApprovalPhaseApproved, 0},
		{"rejected", approvalFor("r", now.Add(5*time.Minute), atalayav1.ApprovalRejected), atalayav1.ApprovalPhaseRejected, 0},
		{"expired", approvalFor("e", now.Add(-time.Second), ""), atalayav1.ApprovalPhaseExpired, 0},
		{"decided after it was marked expired", func() *atalayav1.ToolApproval {
			ta := approvalFor("late", now.Add(-time.Minute), atalayav1.ApprovalApproved)
			ta.Status.Phase = atalayav1.ApprovalPhaseExpired
			return ta
		}(), atalayav1.ApprovalPhaseExpired, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := governanceClient(t, tc.ta)
			res, err := (&ToolApprovalReconciler{Client: c, Now: func() time.Time { return now }}).Reconcile(context.Background(), request(tc.ta))
			if err != nil {
				t.Fatal(err)
			}
			var got atalayav1.ToolApproval
			_ = c.Get(context.Background(), client.ObjectKeyFromObject(tc.ta), &got)
			if got.Status.Phase != tc.phase || res.RequeueAfter != tc.requeue {
				t.Errorf("phase = %s, requeue = %s", got.Status.Phase, res.RequeueAfter)
			}
			if (got.Status.DecidedAt != nil) != (tc.phase != atalayav1.ApprovalPhasePending && tc.name != "decided after it was marked expired") {
				t.Errorf("decidedAt = %v", got.Status.DecidedAt)
			}
		})
	}
}

func TestSessionReflectsPendingApprovals(t *testing.T) {
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	agent := labelledAgent("team-sre", "a", "responder")
	session := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "s1", CreationTimestamp: metav1.NewTime(now.Add(-time.Minute))},
		Spec:       atalayav1.AgentSessionSpec{Agent: "a"},
	}
	other := approvalFor("of-another-session", now.Add(time.Minute), "")
	other.Spec.Session = "s2" // carries the label of s1, but is not about it
	c := governanceClient(t, agent, session,
		approvalFor("pending", now.Add(3*time.Minute), ""),
		approvalFor("decided", now.Add(3*time.Minute), atalayav1.ApprovalApproved),
		approvalFor("expired", now.Add(-time.Second), ""), other)
	sandboxes := providerfake.New()
	if _, err := sandboxes.EnsureAgent(context.Background(), agent, network.SandboxNetwork{}); err != nil {
		t.Fatal(err)
	}
	r := &AgentSessionReconciler{Client: c, Provider: sandboxes, Now: func() time.Time { return now }}
	reconcile := func() (atalayav1.AgentSession, ctrl.Result) {
		t.Helper()
		res, err := r.Reconcile(context.Background(), request(session))
		if err != nil {
			t.Fatal(err)
		}
		var got atalayav1.AgentSession
		_ = c.Get(context.Background(), client.ObjectKeyFromObject(session), &got)
		return got, res
	}
	reconcile() // creates the sandbox
	if err := sandboxes.MarkReady(session); err != nil {
		t.Fatal(err)
	}
	got, res := reconcile()
	if got.Status.Phase != atalayav1.SessionAwaitingApproval {
		t.Errorf("phase = %s, want AwaitingApproval", got.Status.Phase)
	}
	if len(got.Status.PendingApprovals) != 1 || got.Status.PendingApprovals[0].Name != "pending" || got.Status.PendingApprovals[0].Tool != "restart_service" {
		t.Errorf("pendingApprovals = %+v", got.Status.PendingApprovals)
	}
	if res.RequeueAfter != 3*time.Minute {
		t.Errorf("requeue after %s, want the expiry of the pending approval", res.RequeueAfter)
	}

	var ta atalayav1.ToolApproval
	_ = c.Get(context.Background(), client.ObjectKey{Namespace: "team-sre", Name: "pending"}, &ta)
	ta.Spec.Decision = atalayav1.ApprovalRejected
	if err := c.Update(context.Background(), &ta); err != nil {
		t.Fatal(err)
	}
	if got, _ := reconcile(); got.Status.Phase != atalayav1.SessionWorking || len(got.Status.PendingApprovals) != 0 {
		t.Errorf("after the decision: phase = %s, pending = %+v", got.Status.Phase, got.Status.PendingApprovals)
	}
}

func TestConnectorAndModelProviderStatus(t *testing.T) {
	ssh := &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: "hosts"}, Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorSSH}}
	for _, tc := range []struct {
		name      string
		gw        *gatewayfake.Gateway
		connector *atalayav1.Connector
		status    metav1.ConditionStatus
		reason    string
		wantErr   bool
		requeue   time.Duration
	}{
		{"served", &gatewayfake.Gateway{}, opsConnector.DeepCopy(), metav1.ConditionTrue, gateway.ReasonProgrammed, false, gatewayResync},
		{"waiting for the gateway", &gatewayfake.Gateway{Pending: true}, opsConnector.DeepCopy(), metav1.ConditionFalse, gateway.ReasonPending, false, gatewayPending},
		{"not supported yet", &gatewayfake.Gateway{}, ssh, metav1.ConditionFalse, gateway.ReasonNotSupported, false, 0},
		{"gateway unreachable", &gatewayfake.Gateway{Err: errors.New("no such kind")}, opsConnector.DeepCopy(), metav1.ConditionFalse, gateway.ReasonGatewayError, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := governanceClient(t, tc.connector)
			res, err := (&ConnectorReconciler{Client: c, Gateway: tc.gw}).Reconcile(context.Background(), request(tc.connector))
			if (err != nil) != tc.wantErr || res.RequeueAfter != tc.requeue {
				t.Fatalf("err = %v, requeue = %s", err, res.RequeueAfter)
			}
			var got atalayav1.Connector
			_ = c.Get(context.Background(), client.ObjectKeyFromObject(tc.connector), &got)
			ready := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionReady)
			if ready == nil || ready.Status != tc.status || ready.Reason != tc.reason {
				t.Errorf("Ready = %+v", ready)
			}
		})
	}

	// A provider is served to the agents that declare it, and only to them.
	provider := &atalayav1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: "local"}, Spec: atalayav1.ModelProviderSpec{Type: atalayav1.ModelProviderOpenAICompatible, URL: "http://llm:8000/v1"}}
	uses := labelledAgent("team-sre", "a", "responder")
	uses.Spec.Model = &atalayav1.ModelRef{Provider: "local", Name: "m"}
	usesOther := labelledAgent("team-sre", "b", "responder")
	usesOther.Spec.Model = &atalayav1.ModelRef{Provider: "other", Name: "m"}
	gw := &gatewayfake.Gateway{}
	c := governanceClient(t, provider, uses, usesOther, labelledAgent("team-web", "d", "responder"))
	if _, err := (&ModelProviderReconciler{Client: c, Gateway: gw}).Reconcile(context.Background(), request(provider)); err != nil {
		t.Fatal(err)
	}
	if want := []gateway.ModelCaller{{Namespace: "team-sre", ServiceAccount: "a"}}; !reflect.DeepEqual(gw.Providers["local"], want) {
		t.Errorf("callers = %+v, want %+v", gw.Providers["local"], want)
	}
}
