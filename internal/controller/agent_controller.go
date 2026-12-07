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

// Package controller holds the reconcilers of the Atalaya API.
package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/ablation"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/provider"
)

// AgentReconciler keeps the runtime of each Agent in place.
type AgentReconciler struct {
	client.Client
	Provider provider.SandboxProvider
	Network  network.NetworkProvider
	// Ablation enables the experimental per-agent ablation switches of the
	// layered evaluation (internal/ablation, objective O7). Off by default and
	// never set in config/ or the Helm chart: an ordinary installation cannot
	// turn single protection layers off.
	Ablation bool
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agents,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=connectorgrants,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=agents/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=serviceaccounts,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=extensions.agents.x-k8s.io,resources=sandboxtemplates;sandboxwarmpools,verbs=get;list;watch;create;update;patch;delete

func (r *AgentReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var agent atalayav1.Agent
	if err := r.Get(ctx, req.NamespacedName, &agent); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// The network comes first: without it no sandbox is created or updated,
	// so an agent never runs with a network more open than intended.
	enforced := metav1.Condition{Type: atalayav1.ConditionEgressEnforced, ObservedGeneration: agent.Generation}
	net, err := r.Network.SandboxNetwork(ctx, &agent)
	if err == nil {
		err = r.Network.EnsureAgent(ctx, &agent)
	}
	if err != nil {
		enforced.Status, enforced.Reason, enforced.Message = metav1.ConditionFalse, "NetworkNotReady", err.Error()
		err = fmt.Errorf("network: %w", err)
	}

	// The experimental ablation may rewrite the network of this agent (E and C
	// switches) when the operator was started with --enable-ablation. It is
	// visible in the Ablation condition, and off by default.
	egressEnforced := true
	var ablationCond metav1.Condition
	if err == nil {
		net, ablationCond, egressEnforced = ablation.Apply(&agent, net, r.Ablation)
	}

	var state provider.AgentState
	if err == nil {
		state, err = r.Provider.EnsureAgent(ctx, &agent, net)
		if err != nil {
			enforced.Status, enforced.Reason, enforced.Message = metav1.ConditionUnknown, "ProvisioningFailed", "the sandbox template could not be written"
		} else if !egressEnforced {
			enforced.Status, enforced.Reason = metav1.ConditionFalse, "AblationNoEgressControl"
			enforced.Message = "EXPERIMENTAL ablation: egress control is disabled for this agent (network provider: " + r.Network.Name() + ")"
		} else {
			enforced.Status, enforced.Reason = metav1.ConditionTrue, "PolicyApplied"
			enforced.Message = "sandboxes can only reach the platform (network provider: " + r.Network.Name() + ")"
		}
	}

	ready := metav1.Condition{Type: atalayav1.ConditionReady, ObservedGeneration: agent.Generation}
	if err != nil {
		ready.Status, ready.Reason, ready.Message = metav1.ConditionFalse, "ProvisioningFailed", err.Error()
	} else {
		ready.Status, ready.Reason, ready.Message = metav1.ConditionTrue, "Provisioned", "sandbox template and warm pool are in place"
	}
	agent.Status.ObservedGeneration = agent.Generation
	agent.Status.ReadySandboxes = state.ReadySandboxes
	// What the grants let the agent do. On error the last known
	// value stays: it is information for people, not what is enforced.
	if permissions, policies, perr := EffectivePermissions(ctx, r.Client, &agent); perr != nil {
		log.FromContext(ctx).Error(perr, "computing effective permissions")
	} else {
		agent.Status.EffectivePermissions = permissions
		agent.Status.Policies = policies
	}
	apimeta.SetStatusCondition(&agent.Status.Conditions, enforced)
	apimeta.SetStatusCondition(&agent.Status.Conditions, ready)
	if ablationCond.Type != "" {
		apimeta.SetStatusCondition(&agent.Status.Conditions, ablationCond)
	}
	if uerr := r.Status().Update(ctx, &agent); uerr != nil {
		if apierrors.IsConflict(uerr) {
			// Stale read: try again rather than leave an outdated status behind.
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, uerr
	}
	if err != nil {
		log.FromContext(ctx).Error(err, "provisioning agent")
	}
	return ctrl.Result{}, err
}

func (r *AgentReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// A grant, or the labels of a namespace, change the permissions of agents
	// that did not change themselves.
	agents := func(ctx context.Context, opts ...client.ListOption) []reconcile.Request {
		var list atalayav1.AgentList
		if err := r.List(ctx, &list, opts...); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
		return out
	}
	// Only what the permissions are computed from brings the agents back
	// (fanout.go): the spec of a grant, not the status the grant controller
	// writes on it; the labels of a namespace, not the rest of it.
	b := ctrl.NewControllerManagedBy(mgr).For(&atalayav1.Agent{}).Named("agent").
		Watches(&atalayav1.ConnectorGrant{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
			return agents(ctx)
		}), builder.WithPredicates(specChanged)).
		Watches(&corev1.Namespace{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, ns client.Object) []reconcile.Request {
			return agents(ctx, client.InNamespace(ns.GetName()))
		}), builder.WithPredicates(labelsChanged)).
		// The AgentPolicies and their bindings change the permissions shown
		// on the agent and, with a translating provider, its
		// network policy.
		Watches(&atalayav1.AgentPolicy{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, policy client.Object) []reconcile.Request {
			return agents(ctx, client.InNamespace(policy.GetNamespace()))
		}), builder.WithPredicates(specChanged)).
		Watches(&atalayav1.PolicyBinding{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, binding client.Object) []reconcile.Request {
			return agents(ctx, client.InNamespace(binding.GetNamespace()))
		}), builder.WithPredicates(specChanged))
	// A provider that renders the egress policies into the cluster network
	// has to do it again when they change.
	if t, ok := r.Network.(network.PolicyTranslator); ok && t.TranslatesEgressPolicies() {
		b = b.
			Watches(&atalayav1.ClusterEgressPolicy{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
				return agents(ctx)
			}))
	}
	for _, o := range append(r.Provider.AgentObjects(), r.Network.AgentObjects()...) {
		b = b.Owns(o)
	}
	return b.Complete(r)
}
