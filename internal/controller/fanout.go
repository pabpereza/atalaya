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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"time"

	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/policy"
)

// This file keeps the controllers from reconciling objects that an event
// cannot have changed. Each rule below is derived from what the reconciler
// that is spared actually reads: an event is dropped only when the status it
// would write is, by construction, the one already there. When in doubt (an
// object that cannot be read, an event without the old object) everything is
// reconciled, as before.

// labelsChanged lets through the events that can change what a label
// selector selects: an object that appears or goes, and an update of its
// labels. Changes of its spec, status or annotations are dropped.
var labelsChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		if e.ObjectOld == nil || e.ObjectNew == nil {
			return true
		}
		return !reflect.DeepEqual(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels())
	},
}

// specChanged lets through the events that change what an object asks for:
// it appears, goes, or its generation moves. The API server bumps the
// generation of an object with a status subresource only when its spec
// changes, so status updates (the ones the controllers write themselves)
// are dropped.
var specChanged = predicate.Funcs{
	UpdateFunc: func(e event.UpdateEvent) bool {
		if e.ObjectOld == nil || e.ObjectNew == nil {
			return true
		}
		return e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration()
	},
}

// existenceChanged lets through only an object that appears or goes.
var existenceChanged = predicate.Funcs{
	UpdateFunc: func(event.UpdateEvent) bool { return false },
}

// grantEngines keeps the policy engine compiled for the grants of the
// cluster, so that the controllers do not compile it again for every agent
// they look at. It is the same engine the decision service uses
// (internal/policy), loaded with the same grants: only the compilation is
// shared, never a result.
type grantEngines struct {
	mu     sync.Mutex
	key    string
	engine *policy.Engine
}

// fingerprint identifies what the engine is compiled from: the name and the
// spec of every grant (its rules and its selectors). It is taken from the
// spec itself and not from the generation, so that it holds for any object,
// whoever wrote it.
func fingerprint(grants []atalayav1.ConnectorGrant) (string, error) {
	sorted := make([]*atalayav1.ConnectorGrant, 0, len(grants))
	for i := range grants {
		sorted = append(sorted, &grants[i])
	}
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	h := sha256.New()
	for _, g := range sorted {
		spec, err := json.Marshal(g.Spec)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(h, "%d:%s:%d:", len(g.Name), g.Name, len(spec))
		h.Write(spec)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// For returns an engine loaded with the grants. A nil cache compiles one
// each time.
func (c *grantEngines) For(ctx context.Context, grants []atalayav1.ConnectorGrant) (*policy.Engine, error) {
	if c == nil {
		engine := &policy.Engine{}
		_, err := engine.Load(ctx, grants)
		return engine, err
	}
	key, err := fingerprint(grants)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.engine != nil && c.key == key {
		return c.engine, nil
	}
	engine := &policy.Engine{}
	if _, err := engine.Load(ctx, grants); err != nil {
		return nil, err
	}
	c.key, c.engine = key, engine
	return engine, nil
}

// sharedGrantEngines is the cache of the operator's process.
var sharedGrantEngines = &grantEngines{}

func enqueue(q workqueue.TypedRateLimitingInterface[reconcile.Request], names ...client.ObjectKey) {
	for _, name := range names {
		q.Add(reconcile.Request{NamespacedName: name})
	}
}

// How often, and how long apart at first (it doubles), the grants are listed
// again after a failed listing. Variables for the tests.
var (
	grantListRetries = 5
	grantListBackoff = time.Second
)

// everyGrantLater is what an event does when the grants cannot be listed.
// Without the list nothing can be told about which grants the event changes,
// nor can they be named to reconcile them all; dropping the event would
// leave their status stale until something else touches them. So the listing
// is tried again, apart from the event, and once it works every grant is
// reconciled: the rule of this file when in doubt.
func everyGrantLater(ctx context.Context, r client.Reader, q workqueue.TypedRateLimitingInterface[reconcile.Request], what string, cause error) {
	logger := log.FromContext(ctx)
	logger.Error(cause, "listing grants for "+what+": every grant is reconciled once they can be listed")
	delay, retries := grantListBackoff, grantListRetries
	go func() {
		for attempt := 1; attempt <= retries; attempt++ {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			var grants atalayav1.ConnectorGrantList
			err := r.List(ctx, &grants)
			if err == nil {
				for i := range grants.Items {
					q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&grants.Items[i])})
				}
				return
			}
			cause, delay = err, delay*2
		}
		logger.Error(cause, "the grants could not be listed after "+what+": their status may be out of date until their next event")
	}()
}

// grantsOfAgent is what the grant controller does with an event of an Agent.
//
// The status of a grant counts the agents it selects, and it selects them by
// their namespace, its labels and their own labels. So an agent changes the
// status of a grant only when it appears, goes or changes its labels, and
// only for the grants that select it before or after the change. Every
// other event of an agent (its status, written by the agent controller at
// each reconcile; its spec) leaves every grant as it is.
func grantsOfAgent(r client.Reader, engines *grantEngines) handler.EventHandler {
	// selecting lists the grants that select each of the agents, or every
	// grant when that cannot be told. An error means the grants themselves
	// could not be listed.
	selecting := func(ctx context.Context, agents ...client.Object) ([]client.ObjectKey, error) {
		var grants atalayav1.ConnectorGrantList
		if err := r.List(ctx, &grants); err != nil {
			return nil, err
		}
		if len(grants.Items) == 0 {
			return nil, nil
		}
		all := func() []client.ObjectKey {
			out := make([]client.ObjectKey, 0, len(grants.Items))
			for i := range grants.Items {
				out = append(out, client.ObjectKeyFromObject(&grants.Items[i]))
			}
			return out
		}
		engine, err := engines.For(ctx, grants.Items)
		if err != nil {
			return all(), nil
		}
		selected := map[string]bool{}
		for _, o := range agents {
			agent, ok := o.(*atalayav1.Agent)
			if !ok {
				return all(), nil
			}
			subject, err := subjectOf(ctx, r, agent)
			if err != nil {
				// The namespace cannot be read (it is going away, with the
				// agent): let every grant count again.
				return all(), nil
			}
			names, err := engine.GrantsOf(ctx, subject)
			if err != nil {
				return all(), nil
			}
			for _, n := range names {
				selected[n] = true
			}
		}
		out := make([]client.ObjectKey, 0, len(selected))
		for n := range selected {
			out = append(out, client.ObjectKey{Name: n})
		}
		return out, nil
	}
	// notify enqueues what selecting found, or arranges for every grant
	// to be reconciled when it could not find anything out.
	notify := func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request], agents ...client.Object) {
		names, err := selecting(ctx, agents...)
		if err != nil {
			everyGrantLater(ctx, r, q, "an agent event", err)
			return
		}
		enqueue(q, names...)
	}
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			notify(ctx, q, e.Object)
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			notify(ctx, q, e.Object)
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if e.ObjectOld != nil && e.ObjectNew != nil && reflect.DeepEqual(e.ObjectOld.GetLabels(), e.ObjectNew.GetLabels()) {
				return
			}
			var agents []client.Object
			for _, o := range []client.Object{e.ObjectOld, e.ObjectNew} {
				if o != nil {
					agents = append(agents, o)
				}
			}
			notify(ctx, q, agents...)
		},
		GenericFunc: func(ctx context.Context, e event.GenericEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			notify(ctx, q, e.Object)
		},
	}
}

// grantsOfConnector is what the grant controller does with an event of a
// Connector: a grant only asks whether its connector exists, so only the
// grants that name the connector are reconciled (the events themselves are
// narrowed to its appearing and going with existenceChanged).
func grantsOfConnector(r client.Reader) handler.EventHandler {
	naming := func(ctx context.Context, q workqueue.TypedRateLimitingInterface[reconcile.Request], connector client.Object) {
		if connector == nil {
			return
		}
		var grants atalayav1.ConnectorGrantList
		if err := r.List(ctx, &grants); err != nil {
			everyGrantLater(ctx, r, q, "a connector event", err)
			return
		}
		for i := range grants.Items {
			if grants.Items[i].Spec.Connector == connector.GetName() {
				q.Add(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&grants.Items[i])})
			}
		}
	}
	return handler.Funcs{
		CreateFunc: func(ctx context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			naming(ctx, q, e.Object)
		},
		DeleteFunc: func(ctx context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			naming(ctx, q, e.Object)
		},
		UpdateFunc: func(ctx context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			// As EnqueueRequestsFromMapFunc does: both sides of the update.
			naming(ctx, q, e.ObjectOld)
			if e.ObjectNew != nil && (e.ObjectOld == nil || e.ObjectNew.GetName() != e.ObjectOld.GetName()) {
				naming(ctx, q, e.ObjectNew)
			}
		},
		GenericFunc: func(ctx context.Context, e event.GenericEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			naming(ctx, q, e.Object)
		},
	}
}

// modelProviderOf names the provider an agent declares, if any.
func modelProviderOf(o client.Object) string {
	agent, ok := o.(*atalayav1.Agent)
	if !ok || agent == nil || agent.Spec.Model == nil {
		return ""
	}
	return agent.Spec.Model.Provider
}

// providersOfAgent is what the model provider controller does with an event
// of an Agent.
//
// A provider is served to the agents that name it in spec.model and are not
// being deleted. So an agent changes what the gateway serves for a provider
// only when it appears or goes while naming it, starts or stops naming it,
// or starts being deleted; and only for the provider it names, or named.
// Every other event of an agent (its status, its labels, the rest of its
// spec) leaves every provider as it is.
func providersOfAgent() handler.EventHandler {
	add := func(q workqueue.TypedRateLimitingInterface[reconcile.Request], providers ...string) {
		seen := map[string]bool{}
		for _, p := range providers {
			if p != "" && !seen[p] {
				seen[p] = true
				enqueue(q, client.ObjectKey{Name: p})
			}
		}
	}
	return handler.Funcs{
		CreateFunc: func(_ context.Context, e event.CreateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			add(q, modelProviderOf(e.Object))
		},
		DeleteFunc: func(_ context.Context, e event.DeleteEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			add(q, modelProviderOf(e.Object))
		},
		UpdateFunc: func(_ context.Context, e event.UpdateEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			if e.ObjectOld == nil || e.ObjectNew == nil {
				for _, o := range []client.Object{e.ObjectOld, e.ObjectNew} {
					if o != nil {
						add(q, modelProviderOf(o))
					}
				}
				return
			}
			before, after := modelProviderOf(e.ObjectOld), modelProviderOf(e.ObjectNew)
			deleting := e.ObjectOld.GetDeletionTimestamp().IsZero() != e.ObjectNew.GetDeletionTimestamp().IsZero()
			if before != after || deleting {
				add(q, before, after)
			}
		},
		GenericFunc: func(_ context.Context, e event.GenericEvent, q workqueue.TypedRateLimitingInterface[reconcile.Request]) {
			add(q, modelProviderOf(e.Object))
		},
	}
}
