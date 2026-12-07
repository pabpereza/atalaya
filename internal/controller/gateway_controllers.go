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
	"sort"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
)

const (
	// gatewayPending is how soon to look again while the gateway has not
	// accepted a configuration, and gatewayRejected while it refuses it for
	// something that may get fixed outside (a Secret that does not exist yet).
	gatewayPending  = 2 * time.Second
	gatewayRejected = 15 * time.Second
	// gatewayResync is how often what the gateway serves is checked again:
	// the operator does not watch the gateway's own objects.
	gatewayResync = 5 * time.Minute
)

// served turns the outcome of a gateway call into the Ready condition and
// when to reconcile again. The returned error is the one worth retrying.
func served(st gateway.Status, err error, generation int64) (metav1.Condition, ctrl.Result, error) {
	ready := metav1.Condition{Type: atalayav1.ConditionReady, Status: metav1.ConditionFalse, ObservedGeneration: generation}
	var notSupported *gateway.NotSupportedError
	var invalid *gateway.InvalidError
	switch {
	case errors.As(err, &notSupported):
		// Final until the object changes: nothing to retry.
		ready.Reason, ready.Message = gateway.ReasonNotSupported, err.Error()
		return ready, ctrl.Result{}, nil
	case errors.As(err, &invalid):
		ready.Reason, ready.Message = gateway.ReasonInvalid, err.Error()
		return ready, ctrl.Result{}, nil
	case err != nil:
		ready.Reason, ready.Message = gateway.ReasonGatewayError, err.Error()
		return ready, ctrl.Result{}, err
	case st.Ready:
		ready.Status, ready.Reason, ready.Message = metav1.ConditionTrue, gateway.ReasonProgrammed, st.Message
		return ready, ctrl.Result{RequeueAfter: gatewayResync}, nil
	case st.Reason == gateway.ReasonRejected:
		ready.Reason, ready.Message = st.Reason, st.Message
		return ready, ctrl.Result{RequeueAfter: gatewayRejected}, nil
	}
	ready.Reason, ready.Message = gateway.ReasonPending, st.Message
	return ready, ctrl.Result{RequeueAfter: gatewayPending}, nil
}

// ConnectorReconciler has the gateway serve each Connector.
type ConnectorReconciler struct {
	client.Client
	Gateway gateway.Gateway
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=connectors,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=connectors/status,verbs=get;update;patch

func (r *ConnectorReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var c atalayav1.Connector
	if err := r.Get(ctx, req.NamespacedName, &c); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if c.DeletionTimestamp != nil {
		return ctrl.Result{}, nil // what the gateway serves for it goes with it (ownerReferences)
	}
	st, err := r.Gateway.EnsureConnector(ctx, &c)
	ready, result, err := served(st, err, c.Generation)
	c.Status.ObservedGeneration = c.Generation
	apimeta.SetStatusCondition(&c.Status.Conditions, ready)
	if uerr := r.Status().Update(ctx, &c); uerr != nil {
		if apierrors.IsConflict(uerr) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, uerr
	}
	if err != nil {
		log.FromContext(ctx).Error(err, "serving connector")
	}
	return result, err
}

func (r *ConnectorReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.Connector{}).Named("connector").Complete(r)
}

// ModelProviderReconciler has the gateway serve each ModelProvider to the
// agents that declare it in spec.model, and to nobody else.
type ModelProviderReconciler struct {
	client.Client
	Gateway gateway.Gateway
}

// +kubebuilder:rbac:groups=agents.tfg.dev,resources=modelproviders,verbs=get;list;watch
// +kubebuilder:rbac:groups=agents.tfg.dev,resources=modelproviders/status,verbs=get;update;patch

func (r *ModelProviderReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	var p atalayav1.ModelProvider
	if err := r.Get(ctx, req.NamespacedName, &p); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if p.DeletionTimestamp != nil {
		return ctrl.Result{}, nil
	}
	var agents atalayav1.AgentList
	if err := r.List(ctx, &agents); err != nil {
		return ctrl.Result{}, err
	}
	var callers []gateway.ModelCaller
	for i := range agents.Items {
		a := &agents.Items[i]
		if a.DeletionTimestamp == nil && a.Spec.Model != nil && a.Spec.Model.Provider == p.Name {
			// The sandboxes of an agent run as the ServiceAccount named after it.
			callers = append(callers, gateway.ModelCaller{Namespace: a.Namespace, ServiceAccount: a.Name})
		}
	}
	sort.Slice(callers, func(i, j int) bool { return callers[i].Subject() < callers[j].Subject() })

	st, err := r.Gateway.EnsureModelProvider(ctx, &p, callers)
	ready, result, err := served(st, err, p.Generation)
	p.Status.ObservedGeneration = p.Generation
	apimeta.SetStatusCondition(&p.Status.Conditions, ready)
	if uerr := r.Status().Update(ctx, &p); uerr != nil {
		if apierrors.IsConflict(uerr) {
			return ctrl.Result{Requeue: true}, nil
		}
		return ctrl.Result{}, uerr
	}
	if err != nil {
		log.FromContext(ctx).Error(err, "serving model provider")
	}
	return result, err
}

func (r *ModelProviderReconciler) SetupWithManager(mgr ctrl.Manager) error {
	// An agent that starts or stops using a provider changes who may call
	// it: the provider it names, and the one it named, are checked again
	// (fanout.go). Nothing else of an agent concerns a provider.
	return ctrl.NewControllerManagedBy(mgr).For(&atalayav1.ModelProvider{}).Named("modelprovider").
		Watches(&atalayav1.Agent{}, providersOfAgent()).Complete(r)
}

// GatewayPlatform keeps the gateway itself configured: its listener and the
// keys it verifies the sandboxes' tokens with. It runs on the leader, at
// start and then periodically, which is what follows a rotation of the
// cluster's signing keys.
type GatewayPlatform struct {
	Gateway gateway.Gateway
	// Issuer reads the cluster's token issuer and its current signing keys.
	Issuer func(ctx context.Context) (issuer, jwks string, err error)
	// Audience of the tokens mounted in the sandboxes.
	Audience string
	// Interval between refreshes; RetryInterval after a failure.
	Interval, RetryInterval time.Duration
	Log                     logr.Logger
}

// The cluster's signing keys, to hand them to the gateway.
// +kubebuilder:rbac:urls=/openid/v1/jwks;/.well-known/openid-configuration,verbs=get

func (p *GatewayPlatform) NeedLeaderElection() bool { return true }

// Sync configures the gateway once.
func (p *GatewayPlatform) Sync(ctx context.Context) error {
	issuer, jwks, err := p.Issuer(ctx)
	if err != nil {
		return err
	}
	return p.Gateway.EnsurePlatform(ctx, gateway.TokenIssuer{Issuer: issuer, JWKS: jwks, Audience: p.Audience})
}

func (p *GatewayPlatform) Start(ctx context.Context) error {
	interval, retry := p.Interval, p.RetryInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if retry <= 0 {
		retry = 10 * time.Second
	}
	healthy := false
	for {
		wait := interval
		if err := p.Sync(ctx); err != nil {
			p.Log.Error(err, "configuring the gateway")
			healthy, wait = false, retry
		} else if !healthy {
			p.Log.Info("gateway configured", "gateway", p.Gateway.Name())
			healthy = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}
