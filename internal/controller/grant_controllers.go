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
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/policy"
)

// Reasons of the Ready condition of a ConnectorGrant.
const (
	ReasonGrantEnforced     = "Enforced"
	ReasonConnectorNotFound = "ConnectorNotFound"
	ReasonInvalidRule       = "InvalidRule"
)

// subjectOf describes an agent the way the policy sees it.
func subjectOf(ctx context.Context, r client.Reader, agent *atalayav1.Agent) (policy.Subject, error) {
	s := policy.Subject{Namespace: agent.Namespace, AgentLabels: atalayav1.EffectiveAgentLabels(agent)}
	var ns corev1.Namespace
	if err := r.Get(ctx, client.ObjectKey{Name: agent.Namespace}, &ns); err != nil {
		return s, err
	}
	s.NamespaceLabels = ns.Labels
	return s, nil
}

// ConnectorGrantReconciler reports on each grant: how many agents it selects
// and whether all of it can be enforced. Enforcement itself is the decision
// service's, which reads the grants directly; this status is for people, and
// it is computed with the same policy engine so that the two cannot disagree.
type ConnectorGrantReconciler struct {
	client.Client
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=connectorgrants,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=connectorgrants/status,verbs=get;update;patch
// +kubebuilder:rbac:groups="",resources=namespaces,verbs=get;list;watch

func (r *ConnectorGrantReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var g atalayav1.ConnectorGrant
	if err := r.Get(ctx, req.NamespacedName, &g); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if g.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}

	engine := &policy.Engine{}
	problems, err := engine.Load(ctx, []atalayav1.ConnectorGrant{g})
	if err != nil {
		return ctrl.Result{}, err
	}
	var agents atalayav1.AgentList
	if err := r.List(ctx, &agents); err != nil {
		return ctrl.Result{}, err
	}
	var matched int32
	for i := range agents.Items {
		subject, err := subjectOf(ctx, r, &agents.Items[i])
		if err != nil {
			if apierrors.IsNotFound(err) {
				continue // the namespace is going away, and the agent with it
			}
			return ctrl.Result{}, err
		}
		grants, err := engine.GrantsOf(ctx, subject)
		if err != nil {
			return ctrl.Result{}, err
		}
		if len(grants) > 0 {
			matched++
		}
	}

	ready := metav1.Condition{Type: atalayav1.ConditionReady, ObservedGeneration: g.Generation}
	var connector atalayav1.Connector
	switch err := r.Get(ctx, client.ObjectKey{Name: g.Spec.Connector}, &connector); {
	case apierrors.IsNotFound(err):
		ready.Status, ready.Reason = metav1.ConditionFalse, ReasonConnectorNotFound
		ready.Message = fmt.Sprintf("connector %s does not exist: the grant allows nothing until it does", g.Spec.Connector)
	case err != nil:
		return ctrl.Result{}, err
	case len(problems) > 0:
		var list []string
		for _, p := range problems {
			list = append(list, p.Rule+": "+p.Message)
		}
		ready.Status, ready.Reason = metav1.ConditionFalse, ReasonInvalidRule
		ready.Message = "rules left out, they never match: " + strings.Join(list, "; ")
	default:
		ready.Status, ready.Reason = metav1.ConditionTrue, ReasonGrantEnforced
		ready.Message = fmt.Sprintf("enforced by the decision service for %d agent(s)", matched)
	}

	g.Status.ObservedGeneration = g.Generation
	g.Status.MatchedAgents = matched
	apimeta.SetStatusCondition(&g.Status.Conditions, ready)
	if err := r.Status().Update(ctx, &g); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	return ctrl.Result{}, nil
}

func (r *ConnectorGrantReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// The labels of a namespace change what any grant may select: every grant
	// is checked again.
	everyGrant := handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, _ client.Object) []reconcile.Request {
		var list atalayav1.ConnectorGrantList
		if err := r.List(ctx, &list); err != nil {
			return nil
		}
		out := make([]reconcile.Request, 0, len(list.Items))
		for i := range list.Items {
			out = append(out, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&list.Items[i])})
		}
		return out
	})
	// Each watch is narrowed to the events that can change a grant's status
	// (fanout.go): an agent that the grant selects appearing, going or being
	// relabelled; the labels of a namespace; its connector appearing or going.
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.ConnectorGrant{}).Named("connectorgrant").
		Watches(&atalayav1.Agent{}, grantsOfAgent(r.Client, sharedGrantEngines)).
		Watches(&corev1.Namespace{}, everyGrant, builder.WithPredicates(labelsChanged)).
		Watches(&atalayav1.Connector{}, grantsOfConnector(r.Client), builder.WithPredicates(existenceChanged)).
		Complete(r)
}

// EffectivePermissions computes what the grants of the cluster and the
// AgentPolicies bound to an agent let it do, for Agent.status.
// It also returns the names of those policies.
func EffectivePermissions(ctx context.Context, r client.Reader, agent *atalayav1.Agent) ([]atalayav1.EffectivePermission, []string, error) {
	var bindings atalayav1.PolicyBindingList
	if err := r.List(ctx, &bindings, client.InNamespace(agent.Namespace)); err != nil {
		return nil, nil, err
	}
	var policies atalayav1.AgentPolicyList
	if err := r.List(ctx, &policies, client.InNamespace(agent.Namespace)); err != nil {
		return nil, nil, err
	}
	bound := atalayav1.PoliciesOf(policies.Items, bindings.Items, atalayav1.EffectiveAgentLabels(agent))
	boundNames := make([]string, 0, len(bound))
	for i := range bound {
		boundNames = append(boundNames, bound[i].Name)
	}

	var grants atalayav1.ConnectorGrantList
	if err := r.List(ctx, &grants); err != nil {
		return nil, nil, err
	}
	if len(grants.Items) == 0 {
		return nil, boundNames, nil
	}
	subject, err := subjectOf(ctx, r, agent)
	if err != nil {
		return nil, nil, err
	}
	// The engine compiled for these grants is kept between agents (fanout.go).
	engine, err := sharedGrantEngines.For(ctx, grants.Items)
	if err != nil {
		return nil, nil, err
	}
	names, err := engine.GrantsOf(ctx, subject)
	if err != nil {
		return nil, nil, err
	}
	selected := map[string]bool{}
	for _, n := range names {
		selected[n] = true
	}
	var mine []atalayav1.ConnectorGrant
	for i := range grants.Items {
		if selected[grants.Items[i].Name] {
			mine = append(mine, grants.Items[i])
		}
	}
	return policy.EffectivePermissions(mine, bound...), boundNames, nil
}

// ToolApprovalReconciler keeps the status of each approval request: pending
// until a person sets spec.decision or until it expires. The
// decision service acts on the same two facts; the status is their record.
type ToolApprovalReconciler struct {
	client.Client
	// Now is replaceable in tests.
	Now func() time.Time
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=toolapprovals,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=toolapprovals/status,verbs=get;update;patch

// pendingApproval tells whether somebody can still decide the request.
func pendingApproval(ta *atalayav1.ToolApproval, now time.Time) bool {
	return ta.DeletionTimestamp == nil && ta.Spec.Decision == "" && now.Before(ta.Spec.ExpiresAt.Time) &&
		(ta.Status.Phase == "" || ta.Status.Phase == atalayav1.ApprovalPhasePending)
}

func (r *ToolApprovalReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var ta atalayav1.ToolApproval
	if err := r.Get(ctx, req.NamespacedName, &ta); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	now := r.Now()
	switch ta.Status.Phase {
	case atalayav1.ApprovalPhaseApproved, atalayav1.ApprovalPhaseRejected, atalayav1.ApprovalPhaseExpired:
		return ctrl.Result{}, nil // final: a decision that arrives after the expiry changes nothing
	}

	phase, decidedAt := atalayav1.ApprovalPhasePending, (*metav1.Time)(nil)
	switch {
	case ta.Spec.Decision == atalayav1.ApprovalApproved:
		phase, decidedAt = atalayav1.ApprovalPhaseApproved, &metav1.Time{Time: now}
	case ta.Spec.Decision == atalayav1.ApprovalRejected:
		phase, decidedAt = atalayav1.ApprovalPhaseRejected, &metav1.Time{Time: now}
	case !now.Before(ta.Spec.ExpiresAt.Time):
		phase, decidedAt = atalayav1.ApprovalPhaseExpired, ta.Spec.ExpiresAt.DeepCopy()
	}
	result := ctrl.Result{}
	if phase == atalayav1.ApprovalPhasePending {
		result.RequeueAfter = ta.Spec.ExpiresAt.Sub(now)
	}
	if ta.Status.Phase == phase {
		return result, nil
	}
	ta.Status.Phase, ta.Status.DecidedAt = phase, decidedAt
	if err := r.Status().Update(ctx, &ta); err != nil {
		if apierrors.IsConflict(err) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, err
	}
	return result, nil
}

func (r *ToolApprovalReconciler) SetupWithManager(mgr ctrl.Manager) error {
	if r.Now == nil {
		r.Now = time.Now
	}
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.ToolApproval{}).Named("toolapproval").Complete(r)
}
