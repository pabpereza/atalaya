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

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func agentPolicy(name string, ports ...atalayav1.Port) *atalayav1.AgentPolicy {
	return &atalayav1.AgentPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name, Generation: 3},
		Spec: atalayav1.AgentPolicySpec{Egress: &atalayav1.PolicyEgress{
			Allow: []atalayav1.EgressRule{{Hosts: []atalayav1.HostPattern{"example.com"}, Ports: ports}},
		}},
	}
}

func policyBinding(name string, sel *metav1.LabelSelector, agents []string, policies ...string) *atalayav1.PolicyBinding {
	b := &atalayav1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name, Generation: 4},
		Spec:       atalayav1.PolicyBindingSpec{AgentSelector: sel, Agents: agents},
	}
	for _, p := range policies {
		b.Spec.Policies = append(b.Spec.Policies, atalayav1.PolicyRef{Name: p})
	}
	return b
}

func TestPolicyBindingStatus(t *testing.T) {
	a, b := spoofedAgents()
	world := []client.Object{a, b, labelledAgent("team-sre", "c", "writer"), labelledAgent("team-web", "d", "responder"), agentPolicy("web")}
	for _, tc := range []struct {
		name    string
		binding *atalayav1.PolicyBinding
		matched int32
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		{"every agent of the namespace", policyBinding("all", &metav1.LabelSelector{}, nil, "web"), 3, metav1.ConditionTrue, ReasonBound, "3 agent(s)"},
		{"by label", policyBinding("responders", &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}}, nil, "web"), 2, metav1.ConditionTrue, ReasonBound, ""},
		{"by name, not fooled by b's label", policyBinding("only-a", nil, []string{"a"}, "web"), 1, metav1.ConditionTrue, ReasonBound, ""},
		{"by name through the selector", policyBinding("only-a-too", byName, nil, "web"), 1, metav1.ConditionTrue, ReasonBound, ""},
		{"a policy that does not exist", policyBinding("missing", nil, []string{"a"}, "web", "nope"), 1, metav1.ConditionFalse, ReasonPolicyNotFound, "nope"},
		{"invalid selector", policyBinding("broken", &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{Key: "role", Operator: "Sometimes"}}}, nil, "web"), 0, metav1.ConditionFalse, ReasonInvalidSelector, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := governanceClient(t, append(world, tc.binding)...)
			if _, err := (&PolicyBindingReconciler{Client: c}).Reconcile(context.Background(), request(tc.binding)); err != nil {
				t.Fatal(err)
			}
			var got atalayav1.PolicyBinding
			_ = c.Get(context.Background(), client.ObjectKeyFromObject(tc.binding), &got)
			cond := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionReady)
			if got.Status.MatchedAgents != tc.matched || got.Status.ObservedGeneration != 4 || cond == nil ||
				cond.Status != tc.status || cond.Reason != tc.reason || !strings.Contains(cond.Message, tc.message) {
				t.Errorf("status: matched %d (want %d), %+v", got.Status.MatchedAgents, tc.matched, cond)
			}
		})
	}
}

func TestAgentPolicyStatus(t *testing.T) {
	a, b := spoofedAgents()
	world := []client.Object{a, b, labelledAgent("team-sre", "c", "writer"),
		policyBinding("responders", &metav1.LabelSelector{MatchLabels: map[string]string{"role": "responder"}}, nil, "web", "ssh"),
		policyBinding("named", nil, []string{"c"}, "web")}
	for _, tc := range []struct {
		name    string
		policy  *atalayav1.AgentPolicy
		bound   int32
		status  metav1.ConditionStatus
		reason  string
		message string
	}{
		{"bound by two bindings", agentPolicy("web"), 3, metav1.ConditionTrue, ReasonEgressAccepted, "3 agent(s)"},
		{"ports above the ceiling", agentPolicy("ssh", 22, 443), 2, metav1.ConditionTrue, ReasonEgressAccepted, "closed by the cluster ceiling: 22"},
		{"unbound", agentPolicy("template"), 0, metav1.ConditionTrue, ReasonEgressAccepted, "0 agent(s)"},
		{"a tool rule that cannot be read", func() *atalayav1.AgentPolicy {
			p := agentPolicy("bad")
			p.Spec.Tools = &atalayav1.PolicyTools{Deny: []atalayav1.ToolMatch{{Name: "x", Connector: "ops", Tools: []string{"t"},
				When: []atalayav1.ArgumentCondition{{Argument: "a", Operator: atalayav1.ArgumentMatches, Values: []string{"("}}}}}}
			return p
		}(), 0, metav1.ConditionFalse, ReasonInvalidPolicy, "every tool call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := governanceClient(t, append(world, tc.policy)...)
			if _, err := (&AgentPolicyReconciler{Client: c}).Reconcile(context.Background(), request(tc.policy)); err != nil {
				t.Fatal(err)
			}
			var got atalayav1.AgentPolicy
			_ = c.Get(context.Background(), client.ObjectKeyFromObject(tc.policy), &got)
			cond := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionAccepted)
			if got.Status.BoundAgents != tc.bound || got.Status.ObservedGeneration != 3 || cond == nil ||
				cond.Status != tc.status || cond.Reason != tc.reason || !strings.Contains(cond.Message, tc.message) {
				t.Errorf("status: bound %d (want %d), %+v", got.Status.BoundAgents, tc.bound, cond)
			}
		})
	}
}

func TestClusterEgressPolicyStatus(t *testing.T) {
	p := &atalayav1.ClusterEgressPolicy{ObjectMeta: metav1.ObjectMeta{Name: "ceiling", Generation: 2},
		Spec: atalayav1.ClusterEgressPolicySpec{AllowedPorts: []atalayav1.Port{443}, Deny: atalayav1.EgressDeny{Hosts: []atalayav1.HostPattern{"pastebin.com"}}}}
	c := governanceClient(t, p)
	if _, err := (&ClusterEgressPolicyReconciler{Client: c}).Reconcile(context.Background(), request(p)); err != nil {
		t.Fatal(err)
	}
	var got atalayav1.ClusterEgressPolicy
	_ = c.Get(context.Background(), client.ObjectKeyFromObject(p), &got)
	cond := apimeta.FindStatusCondition(got.Status.Conditions, atalayav1.ConditionAccepted)
	if cond == nil || cond.Status != metav1.ConditionTrue || got.Status.ObservedGeneration != 2 || !strings.Contains(cond.Message, "ports open in the cluster: 443") {
		t.Errorf("status: %+v", got.Status)
	}
}
