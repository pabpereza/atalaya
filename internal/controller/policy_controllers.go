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
	"fmt"
	"sort"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/egress"
	"github.com/pabpereza/atalaya/internal/policy"
)

// Reasons of the conditions of the policies.
const (
	ReasonEgressAccepted  = "Accepted"
	ReasonInvalidSelector = "InvalidSelector"
	ReasonPolicyNotFound  = "PolicyNotFound"
	ReasonBound           = "Bound"
	ReasonInvalidPolicy   = "InvalidRule"
)

// boundAgents lists the agents of a namespace the bindings apply a policy to
// (or, with policy empty, any policy), matched with the same labels the egress
// proxy and the decision service use (atalayav1.EffectiveAgentLabels).
func boundAgents(agents []atalayav1.Agent, bindings []atalayav1.PolicyBinding, policy string) int32 {
	var n int32
	for i := range agents {
		if agents[i].DeletionTimestamp != nil {
			continue
		}
		labels := atalayav1.EffectiveAgentLabels(&agents[i])
		for j := range bindings {
			if !bindings[j].Selects(labels) || !(policy == "" || bindsPolicy(bindings[j], policy)) {
				continue
			}
			n++
			break
		}
	}
	return n
}

func bindsPolicy(b atalayav1.PolicyBinding, policy string) bool {
	for _, r := range b.Spec.Policies {
		if r.Name == policy {
			return true
		}
	}
	return false
}

// AgentPolicyReconciler reports on each AgentPolicy: how many
// agents it is bound to and whether all of it can be enforced. Enforcement is
// the egress proxy's, the decision service's and, with Cilium, the network
// policies the agent controller writes; they read the policies directly from
// their watch caches. This status is for people.
type AgentPolicyReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentpolicies;policybindings;clusteregresspolicies,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agentpolicies/status;policybindings/status;clusteregresspolicies/status,verbs=get;update;patch

func (r *AgentPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p atalayav1.AgentPolicy
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if p.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	var agents atalayav1.AgentList
	if err := r.List(ctx, &agents, client.InNamespace(p.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	var bindings atalayav1.PolicyBindingList
	if err := r.List(ctx, &bindings, client.InNamespace(p.Namespace)); err != nil {
		return ctrl.Result{}, err
	}
	var cluster atalayav1.ClusterEgressPolicyList
	if err := r.List(ctx, &cluster); err != nil {
		return ctrl.Result{}, err
	}
	bound := boundAgents(agents.Items, bindings.Items, p.Name)

	accepted := metav1.Condition{Type: atalayav1.ConditionAccepted, ObservedGeneration: p.Generation}
	_, problems := policy.CompileAll(policy.Sources{Policies: []atalayav1.AgentPolicy{p}})
	if len(problems) > 0 {
		var list []string
		for _, pr := range problems {
			list = append(list, pr.Rule+": "+pr.Message)
		}
		accepted.Status, accepted.Reason = metav1.ConditionFalse, ReasonInvalidPolicy
		accepted.Message = "a tool rule cannot be read, so every tool call of the agents it is bound to is denied: " + strings.Join(list, "; ")
	} else {
		accepted.Status, accepted.Reason = metav1.ConditionTrue, ReasonEgressAccepted
		accepted.Message = fmt.Sprintf("applied to %d agent(s)", bound)
		if closed := portsAboveCeiling(&p, egress.BuildCeiling(cluster.Items)); len(closed) > 0 {
			accepted.Message += "; ports closed by the cluster ceiling: " + strings.Join(closed, ", ")
		}
	}

	p.Status.ObservedGeneration = p.Generation
	p.Status.BoundAgents = bound
	apimeta.SetStatusCondition(&p.Status.Conditions, accepted)
	if err := r.Status().Update(ctx, &p); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

// portsAboveCeiling lists the ports the policy opens that the cluster's
// ceiling does not allow: the proxy refuses them whatever the policy says.
func portsAboveCeiling(p *atalayav1.AgentPolicy, ceiling egress.Ceiling) []string {
	if p.Spec.Egress == nil {
		return nil
	}
	allowed := map[int]bool{}
	for _, port := range ceiling.Ports() {
		allowed[port] = true
	}
	seen := map[int]bool{}
	var out []int
	for _, rule := range p.Spec.Egress.Allow {
		for _, port := range rule.Ports {
			if n := int(port); !allowed[n] && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
		if len(rule.Ports) == 0 && !allowed[egress.DefaultPort] && !seen[egress.DefaultPort] {
			seen[egress.DefaultPort] = true
			out = append(out, egress.DefaultPort)
		}
	}
	sort.Ints(out)
	text := make([]string, 0, len(out))
	for _, port := range out {
		text = append(text, strconv.Itoa(port))
	}
	return text
}

func (r *AgentPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// An agent that appears, goes or is relabelled, or a binding that
	// changes, changes how many agents the policies of its namespace reach.
	policiesOfNamespace := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var list atalayav1.AgentPolicyList
		if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace())); err != nil {
			return nil
		}
		return requestsFor(list.Items)
	})
	// The ceiling changes which ports of every policy are closed.
	everyPolicy := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list atalayav1.AgentPolicyList
		if err := r.List(ctx, &list); err != nil {
			return nil
		}
		return requestsFor(list.Items)
	})
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.AgentPolicy{}, builder.WithPredicates(specChanged)).Named("agentpolicy").
		Watches(&atalayav1.Agent{}, policiesOfNamespace, builder.WithPredicates(labelsChanged)).
		Watches(&atalayav1.PolicyBinding{}, policiesOfNamespace, builder.WithPredicates(specChanged)).
		Watches(&atalayav1.ClusterEgressPolicy{}, everyPolicy, builder.WithPredicates(specChanged)).
		Complete(r)
}

func requestsFor(policies []atalayav1.AgentPolicy) []reconcile.Request {
	out := make([]reconcile.Request, 0, len(policies))
	for i := range policies {
		out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&policies[i])})
	}
	return out
}

// PolicyBindingReconciler reports on each PolicyBinding: how many agents it
// applies its policies to, and whether all of them exist.
type PolicyBindingReconciler struct {
	client.Client
}

func (r *PolicyBindingReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var b atalayav1.PolicyBinding
	if err := r.Get(ctx, req.NamespacedName, &b); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if b.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	ready := metav1.Condition{Type: atalayav1.ConditionReady, ObservedGeneration: b.Generation}
	var matched int32
	if b.Spec.AgentSelector != nil {
		if _, err := metav1.LabelSelectorAsSelector(b.Spec.AgentSelector); err != nil {
			ready.Status, ready.Reason = metav1.ConditionFalse, ReasonInvalidSelector
			ready.Message = "agentSelector cannot be read, so it selects no agent: " + err.Error()
		}
	}
	if ready.Reason == "" {
		var agents atalayav1.AgentList
		if err := r.List(ctx, &agents, client.InNamespace(b.Namespace)); err != nil {
			return ctrl.Result{}, err
		}
		matched = boundAgents(agents.Items, []atalayav1.PolicyBinding{b}, "")
		var policies atalayav1.AgentPolicyList
		if err := r.List(ctx, &policies, client.InNamespace(b.Namespace)); err != nil {
			return ctrl.Result{}, err
		}
		exists := map[string]bool{}
		for i := range policies.Items {
			if policies.Items[i].DeletionTimestamp == nil {
				exists[policies.Items[i].Name] = true
			}
		}
		var missing []string
		for _, ref := range b.Spec.Policies {
			if !exists[ref.Name] {
				missing = append(missing, ref.Name)
			}
		}
		if len(missing) > 0 {
			ready.Status, ready.Reason = metav1.ConditionFalse, ReasonPolicyNotFound
			ready.Message = fmt.Sprintf("these AgentPolicies do not exist in %s and add nothing until they do: %s", b.Namespace, strings.Join(missing, ", "))
		} else {
			ready.Status, ready.Reason = metav1.ConditionTrue, ReasonBound
			ready.Message = fmt.Sprintf("%d polic(ies) applied to %d agent(s)", len(b.Spec.Policies), matched)
		}
	}

	b.Status.ObservedGeneration = b.Generation
	b.Status.MatchedAgents = matched
	apimeta.SetStatusCondition(&b.Status.Conditions, ready)
	if err := r.Status().Update(ctx, &b); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *PolicyBindingReconciler) SetupWithManager(mgr ctrl.Manager) error {
	bindingsOfNamespace := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, o client.Object) []reconcile.Request {
		var list atalayav1.PolicyBindingList
		if err := r.List(ctx, &list, client.InNamespace(o.GetNamespace())); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
		return out
	})
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.PolicyBinding{}, builder.WithPredicates(specChanged)).Named("policybinding").
		Watches(&atalayav1.Agent{}, bindingsOfNamespace, builder.WithPredicates(labelsChanged)).
		Watches(&atalayav1.AgentPolicy{}, bindingsOfNamespace, builder.WithPredicates(existenceChanged)).
		Complete(r)
}

// ClusterEgressPolicyReconciler marks each ClusterEgressPolicy as accepted
// and says what ceiling the cluster ends up with. Its fields are checked by
// the API server (CIDRs, host patterns, ports), so there is nothing it can
// refuse: the condition tells people the platform has read it.
type ClusterEgressPolicyReconciler struct {
	client.Client
}

func (r *ClusterEgressPolicyReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p atalayav1.ClusterEgressPolicy
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if p.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	var all atalayav1.ClusterEgressPolicyList
	if err := r.List(ctx, &all); err != nil {
		return ctrl.Result{}, err
	}
	ceiling := egress.BuildCeiling(all.Items)
	ports := make([]string, 0, len(ceiling.Ports()))
	for _, port := range ceiling.Ports() {
		ports = append(ports, strconv.Itoa(port))
	}
	p.Status.ObservedGeneration = p.Generation
	apimeta.SetStatusCondition(&p.Status.Conditions, metav1.Condition{
		Type: atalayav1.ConditionAccepted, Status: metav1.ConditionTrue, Reason: ReasonEgressAccepted, ObservedGeneration: p.Generation,
		Message: fmt.Sprintf("enforced by the egress proxy: %d denied host(s), %d denied range(s) besides the built-in ones; ports open in the cluster: %s",
			len(p.Spec.Deny.Hosts), len(p.Spec.Deny.CIDRs), strings.Join(ports, ", ")),
	})
	if err := r.Status().Update(ctx, &p); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *ClusterEgressPolicyReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// Several ceilings combine: a change to one changes the ports of all.
	every := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list atalayav1.ClusterEgressPolicyList
		if err := r.List(ctx, &list); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
		return out
	})
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.ClusterEgressPolicy{}, builder.WithPredicates(specChanged)).Named("clusteregresspolicy").
		Watches(&atalayav1.ClusterEgressPolicy{}, every, builder.WithPredicates(specChanged)).
		Complete(r)
}
