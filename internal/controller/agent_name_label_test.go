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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/budget"
	"github.com/pabpereza/atalaya/internal/egress"
)

// byName selects exactly one agent through the synthetic label.
var byName = &metav1.LabelSelector{MatchLabels: map[string]string{atalayav1.LabelAgentName: "a"}}

// spoofedAgents: a, and b labelled to pass for a.
func spoofedAgents() (*atalayav1.Agent, *atalayav1.Agent) {
	a := labelledAgent("team-sre", "a", "responder")
	b := labelledAgent("team-sre", "b", "responder")
	b.Labels[atalayav1.LabelAgentName] = "a"
	return a, b
}

// A grant naming agent a applies to a, and not to an agent labelled to pass for it.
func TestGrantSelectsAnAgentByName(t *testing.T) {
	a, b := spoofedAgents()
	grant := sreGrant(atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}})
	grant.Spec.Subjects = []atalayav1.GrantSubject{{AgentSelector: byName}}
	c := governanceClient(t, teamNamespace("team-sre", "sre"), a, b, grant, opsConnector)

	for agent, want := range map[*atalayav1.Agent]int{a: 1, b: 0} {
		got, _, err := EffectivePermissions(context.Background(), c, agent)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != want {
			t.Errorf("agent %s: %d permissions, want %d (%+v)", agent.Name, len(got), want, got)
		}
	}
	r := &ConnectorGrantReconciler{Client: c}
	if _, err := r.Reconcile(context.Background(), request(grant)); err != nil {
		t.Fatal(err)
	}
	var g atalayav1.ConnectorGrant
	_ = c.Get(context.Background(), request(grant).NamespacedName, &g)
	if g.Status.MatchedAgents != 1 {
		t.Errorf("the grant selects %d agents, want 1", g.Status.MatchedAgents)
	}
}

// The same holds for policy bindings (by name or by selector) and budgets.
func TestBindingsAndBudgetsSelectAnAgentByName(t *testing.T) {
	a, b := spoofedAgents()
	policies := []atalayav1.AgentPolicy{{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "web"},
		Spec:       atalayav1.AgentPolicySpec{Egress: &atalayav1.PolicyEgress{Allow: []atalayav1.EgressRule{{Hosts: []atalayav1.HostPattern{"example.com"}}}}},
	}}
	for _, binding := range []atalayav1.PolicyBindingSpec{
		{Policies: []atalayav1.PolicyRef{{Name: "web"}}, AgentSelector: byName},
		{Policies: []atalayav1.PolicyRef{{Name: "web"}}, Agents: []string{"a"}},
	} {
		bindings := []atalayav1.PolicyBinding{{ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "only-a"}, Spec: binding}}
		if n := len(egress.AgentRules(policies, bindings, atalayav1.EffectiveAgentLabels(a)).Allow); n == 0 {
			t.Error("the policy bound to a does not apply to a")
		}
		if n := len(egress.AgentRules(policies, bindings, atalayav1.EffectiveAgentLabels(b)).Allow); n != 0 {
			t.Error("the policy bound to a applies to b, labelled to pass for a")
		}
	}
	bg := &atalayav1.Budget{Spec: atalayav1.BudgetSpec{AgentSelector: byName}}
	if !budget.Selects(bg, atalayav1.EffectiveAgentLabels(a)) || budget.Selects(bg, atalayav1.EffectiveAgentLabels(b)) {
		t.Error("a budget naming a must select a and only a")
	}
}
