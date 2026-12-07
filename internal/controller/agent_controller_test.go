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
	"testing"

	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/ablation"
	netfake "github.com/pabpereza/atalaya/internal/network/fake"
	providerfake "github.com/pabpereza/atalaya/internal/provider/fake"
)

func reconcileAgent(t *testing.T, net *netfake.Provider) (*providerfake.Provider, *atalayav1.Agent, error) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	agent := &atalayav1.Agent{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "sre-agent", Generation: 3},
		Spec:       atalayav1.AgentSpec{Image: "example/agent:1", WarmPool: atalayav1.WarmPool{Replicas: 2}},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&atalayav1.Agent{}).WithObjects(agent).Build()
	sandboxes := providerfake.New()
	r := &AgentReconciler{Client: c, Provider: sandboxes, Network: net}
	_, rerr := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)})
	var got atalayav1.Agent
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(agent), &got); err != nil {
		t.Fatal(err)
	}
	return sandboxes, &got, rerr
}

func TestAgentGetsItsNetworkBeforeItsSandboxes(t *testing.T) {
	net := &netfake.Provider{}
	sandboxes, agent, err := reconcileAgent(t, net)
	if err != nil {
		t.Fatal(err)
	}
	given, ok := sandboxes.Network("team-sre", "sre-agent")
	if !ok || len(given.Egress) == 0 || len(given.Env) == 0 {
		t.Fatalf("the sandbox provider did not receive the rendered network: %+v", given)
	}
	if net.Ensured("team-sre", "sre-agent") != 1 {
		t.Error("the network provider's EnsureAgent did not run")
	}
	for _, typ := range []string{atalayav1.ConditionReady, atalayav1.ConditionEgressEnforced} {
		cond := apimeta.FindStatusCondition(agent.Status.Conditions, typ)
		if cond == nil || cond.Status != metav1.ConditionTrue || cond.ObservedGeneration != 3 {
			t.Errorf("condition %s = %+v", typ, cond)
		}
	}
	if agent.Status.ReadySandboxes != 2 || agent.Status.ObservedGeneration != 3 {
		t.Errorf("status = %+v", agent.Status)
	}
}

// The experimental ablation is honoured only when the operator enables it, and
// is always visible in the Ablation condition (objective O7, internal/ablation).
func TestAblationIsGatedByTheOperatorFlag(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := atalayav1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	build := func(enabled bool) (*providerfake.Provider, *atalayav1.Agent) {
		agent := &atalayav1.Agent{
			ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "sre-agent", Generation: 1,
				Annotations: map[string]string{ablation.AnnotationNoEgressControl: "true"}},
			Spec: atalayav1.AgentSpec{Image: "example/agent:1"},
		}
		c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&atalayav1.Agent{}).WithObjects(agent).Build()
		sandboxes := providerfake.New()
		r := &AgentReconciler{Client: c, Provider: sandboxes, Network: &netfake.Provider{}, Ablation: enabled}
		if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(agent)}); err != nil {
			t.Fatal(err)
		}
		var got atalayav1.Agent
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(agent), &got); err != nil {
			t.Fatal(err)
		}
		return sandboxes, &got
	}

	// Flag off: the annotation is ignored, the sandbox keeps the proxy, and the
	// agent says so.
	sandboxes, agent := build(false)
	net, _ := sandboxes.Network("team-sre", "sre-agent")
	hasProxy := false
	for _, e := range net.Env {
		if e.Name == "HTTPS_PROXY" {
			hasProxy = true
		}
	}
	if !hasProxy {
		t.Error("with ablation off the sandbox must keep the egress proxy")
	}
	if cond := apimeta.FindStatusCondition(agent.Status.Conditions, ablation.ConditionAblation); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "Disabled" {
		t.Errorf("Ablation condition = %+v", cond)
	}
	if cond := apimeta.FindStatusCondition(agent.Status.Conditions, atalayav1.ConditionEgressEnforced); cond == nil || cond.Status != metav1.ConditionTrue {
		t.Errorf("egress must stay enforced with ablation off: %+v", cond)
	}

	// Flag on: the network opens and the conditions reflect it.
	sandboxes, agent = build(true)
	net, _ = sandboxes.Network("team-sre", "sre-agent")
	for _, e := range net.Env {
		if e.Name == "HTTPS_PROXY" {
			t.Error("with ablation on the proxy variable must be stripped")
		}
	}
	if cond := apimeta.FindStatusCondition(agent.Status.Conditions, ablation.ConditionAblation); cond == nil || cond.Status != metav1.ConditionTrue || cond.Reason != "Enabled" {
		t.Errorf("Ablation condition = %+v", cond)
	}
	if cond := apimeta.FindStatusCondition(agent.Status.Conditions, atalayav1.ConditionEgressEnforced); cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "AblationNoEgressControl" {
		t.Errorf("EgressEnforced = %+v", cond)
	}
}

// Without a network the agent gets no sandboxes at all: fail closed.
func TestAgentWithoutNetworkGetsNoSandboxes(t *testing.T) {
	sandboxes, agent, err := reconcileAgent(t, &netfake.Provider{Err: errors.New("egress proxy not found")})
	if err == nil {
		t.Fatal("the reconcile must fail so that it is retried")
	}
	if _, ok := sandboxes.Network("team-sre", "sre-agent"); ok {
		t.Fatal("the sandbox provider was called although the network could not be rendered")
	}
	ready := apimeta.FindStatusCondition(agent.Status.Conditions, atalayav1.ConditionReady)
	enforced := apimeta.FindStatusCondition(agent.Status.Conditions, atalayav1.ConditionEgressEnforced)
	if ready == nil || ready.Status != metav1.ConditionFalse {
		t.Errorf("Ready = %+v", ready)
	}
	if enforced == nil || enforced.Status != metav1.ConditionFalse || enforced.Reason != "NetworkNotReady" {
		t.Errorf("EgressEnforced = %+v", enforced)
	}
}
