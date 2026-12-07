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

package policy

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Tests of the policy model: AgentPolicies bound with PolicyBindings, deny rules
// that win over any allow, and approval when any matching rule asks for it.

func toolPolicy(name string, tools atalayav1.PolicyTools) atalayav1.AgentPolicy {
	return atalayav1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name},
		Spec:       atalayav1.AgentPolicySpec{Tools: &tools},
	}
}

func bindTo(name string, agents []string, selector *metav1.LabelSelector, policies ...string) atalayav1.PolicyBinding {
	b := atalayav1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name},
		Spec:       atalayav1.PolicyBindingSpec{Agents: agents, AgentSelector: selector},
	}
	for _, p := range policies {
		b.Spec.Policies = append(b.Spec.Policies, atalayav1.PolicyRef{Name: p})
	}
	return b
}

func loadAll(t *testing.T, src Sources) *Engine {
	t.Helper()
	e := &Engine{}
	problems, err := e.LoadAll(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) > 0 {
		t.Fatalf("unexpected problems: %v", problems)
	}
	return e
}

// sreAgent is the agent "sre-agent" of team-sre, with the label policies and
// bindings select it by.
var sreAgent = Subject{
	Namespace:       "team-sre",
	AgentLabels:     map[string]string{"role": "responder", atalayav1.LabelAgentName: "sre-agent"},
	NamespaceLabels: map[string]string{"kubernetes.io/metadata.name": "team-sre"},
}

func TestPolicyDenyWinsOverAGrant(t *testing.T) {
	g := grant("ops", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})
	e := loadAll(t, Sources{
		Grants: []atalayav1.ConnectorGrant{g},
		Policies: []atalayav1.AgentPolicy{toolPolicy("no-prod", atalayav1.PolicyTools{Deny: []atalayav1.ToolMatch{
			{Name: "prod", Connector: "ops", Tools: []string{"restart_service"}, When: []atalayav1.ArgumentCondition{when("environment", atalayav1.ArgumentIn, "production")}},
			{Name: "drop", Connector: "*", Tools: []string{"delete_database"}},
		}})},
		Bindings: []atalayav1.PolicyBinding{bindTo("sre", []string{"sre-agent"}, nil, "no-prod")},
	})
	if d := decide(t, e, sreAgent, "ops", "restart_service", `{"environment":"staging"}`); d.Action != Allow {
		t.Errorf("staging: %+v", d)
	}
	d := decide(t, e, sreAgent, "ops", "restart_service", `{"environment":"production"}`)
	if d.Action != Deny || d.Reason != ReasonDeniedByRule || d.PolicyID() != "AgentPolicy/team-sre/no-prod/prod" {
		t.Errorf("production must be denied by the policy, although the grant allows every tool: %+v", d)
	}
	if d := decide(t, e, sreAgent, "ops", "delete_database", `{}`); d.Action != Deny || d.PolicyID() != "AgentPolicy/team-sre/no-prod/drop" {
		t.Errorf("a deny for every connector: %+v", d)
	}
	// The same policy, not bound to another agent with the same grant: no effect.
	other := Subject{Namespace: "team-sre", AgentLabels: map[string]string{"role": "responder", atalayav1.LabelAgentName: "other"}}
	if d := decide(t, e, other, "ops", "delete_database", `{}`); d.Action != Allow {
		t.Errorf("an unbound agent was restricted: %+v", d)
	}
	// A label that claims the agent's name does not bind: only the effective label does.
	v, err := e.Visible(context.Background(), sreAgent, "ops")
	if err != nil || !v.Hidden["delete_database"] || v.Hidden["restart_service"] {
		t.Errorf("an unconditional deny must hide the tool, a conditional one must not: %+v %v", v, err)
	}
}

func TestGrantDenyRules(t *testing.T) {
	g := grant("ops", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "restart", Tools: []string{"restart_service"}})
	g.Spec.Deny = []atalayav1.ToolMatch{{Name: "no-prod", Tools: []string{"restart_service"}, When: []atalayav1.ArgumentCondition{when("environment", atalayav1.ArgumentIn, "production")}}}
	other := grant("ops-wide", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})
	e := load(t, g, other)
	d := decide(t, e, responder, "ops", "restart_service", `{"environment":"production"}`)
	if d.Action != Deny || d.PolicyID() != "ops/no-prod" {
		t.Errorf("a deny of one grant must win over an allow of another: %+v", d)
	}
	if d := decide(t, e, responder, "ops", "restart_service", `{"environment":"staging"}`); d.Action != Allow {
		t.Errorf("staging: %+v", d)
	}
}

func TestPolicyRequiresApprovalOverAGrantThatDoesNot(t *testing.T) {
	g := grant("ops", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})
	p := toolPolicy("careful", atalayav1.PolicyTools{
		RequireApproval: []atalayav1.ToolMatch{{Name: "restarts", Connector: "ops", Tools: []string{"restart_service"}}},
		ApprovalTimeout: &metav1.Duration{Duration: 2 * time.Minute},
	})
	e := loadAll(t, Sources{
		Grants:   []atalayav1.ConnectorGrant{g},
		Policies: []atalayav1.AgentPolicy{p},
		Bindings: []atalayav1.PolicyBinding{bindTo("responders", nil, &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}}, "careful")},
	})
	d := decide(t, e, sreAgent, "ops", "restart_service", `{}`)
	if d.Action != Approve || d.PolicyID() != "AgentPolicy/team-sre/careful/restarts" || d.ApprovalTimeout != 2*time.Minute {
		t.Errorf("the policy must hold the call with its own timeout: %+v", d)
	}
	if d := decide(t, e, sreAgent, "ops", "status", `{}`); d.Action != Allow {
		t.Errorf("another tool: %+v", d)
	}
	// A policy never grants: without a grant, approval rules leave the call denied.
	e = loadAll(t, Sources{Policies: []atalayav1.AgentPolicy{p}, Bindings: []atalayav1.PolicyBinding{bindTo("all", nil, &metav1.LabelSelector{}, "careful")}})
	if d := decide(t, e, sreAgent, "ops", "restart_service", `{}`); d.Action != Deny || d.Reason != ReasonNoGrant {
		t.Errorf("a policy gave access to a connector: %+v", d)
	}
}

func TestBrokenPolicyClosesEverything(t *testing.T) {
	g := grant("ops", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})
	p := toolPolicy("broken", atalayav1.PolicyTools{Deny: []atalayav1.ToolMatch{
		{Name: "bad", Connector: "ops", Tools: []string{"x"}, When: []atalayav1.ArgumentCondition{when("a", atalayav1.ArgumentMatches, "(")}},
	}})
	e := &Engine{}
	problems, err := e.LoadAll(context.Background(), Sources{
		Grants: []atalayav1.ConnectorGrant{g}, Policies: []atalayav1.AgentPolicy{p},
		Bindings: []atalayav1.PolicyBinding{bindTo("b", []string{"sre-agent"}, nil, "broken")},
	})
	if err != nil || len(problems) != 1 || problems[0].Grant != "AgentPolicy/team-sre/broken" {
		t.Fatalf("problems %v, err %v", problems, err)
	}
	if d := decide(t, e, sreAgent, "ops", "status", `{}`); d.Action != Deny || d.Reason != ReasonPolicyInvalid {
		t.Errorf("a policy that cannot be read must close, not open: %+v", d)
	}
}

func TestBindingOfAnotherNamespaceDoesNotApply(t *testing.T) {
	g := grant("ops", "ops", byAgentLabel("role", "responder"), atalayav1.ToolRule{Name: "all", Tools: []string{"*"}})
	p := toolPolicy("deny-all", atalayav1.PolicyTools{Deny: []atalayav1.ToolMatch{{Name: "all", Connector: "*", Tools: []string{"*"}}}})
	p.Namespace = "team-other"
	b := bindTo("b", []string{"sre-agent"}, nil, "deny-all")
	b.Namespace = "team-other"
	e := loadAll(t, Sources{Grants: []atalayav1.ConnectorGrant{g}, Policies: []atalayav1.AgentPolicy{p}, Bindings: []atalayav1.PolicyBinding{b}})
	if d := decide(t, e, sreAgent, "ops", "status", `{}`); d.Action != Allow {
		t.Errorf("a binding of another namespace applied: %+v", d)
	}
}

func TestTwoBrokenPoliciesStillDecide(t *testing.T) {
	bad := []atalayav1.ArgumentCondition{when("a", atalayav1.ArgumentMatches, "(")}
	p1 := toolPolicy("b1", atalayav1.PolicyTools{Deny: []atalayav1.ToolMatch{{Name: "x", Connector: "ops", Tools: []string{"x"}, When: bad}}})
	p2 := toolPolicy("b2", atalayav1.PolicyTools{Deny: []atalayav1.ToolMatch{{Name: "x", Connector: "ops", Tools: []string{"x"}, When: bad}}})
	e := &Engine{}
	if _, err := e.LoadAll(context.Background(), Sources{Policies: []atalayav1.AgentPolicy{p1, p2},
		Bindings: []atalayav1.PolicyBinding{bindTo("b", []string{"sre-agent"}, nil, "b1", "b2")}}); err != nil {
		t.Fatal(err)
	}
	if d := decide(t, e, sreAgent, "ops", "status", `{}`); d.Action != Deny || d.PolicyID() != "AgentPolicy/team-sre/b1/invalid" {
		t.Errorf("%+v", d)
	}
}
