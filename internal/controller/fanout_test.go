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
	"sort"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
	gatewayfake "github.com/pabpereza/atalaya/internal/gateway/fake"
	"github.com/pabpereza/atalaya/internal/policy"
)

// change is one event of an object, as a watch delivers it.
type change struct {
	name     string
	old, new client.Object
}

// deliver hands the event to the handler and returns what it enqueued.
func deliver(t *testing.T, h handler.EventHandler, c change) []string {
	t.Helper()
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q.ShutDown()
	ctx := context.Background()
	switch {
	case c.old == nil:
		h.Create(ctx, event.CreateEvent{Object: c.new}, q)
	case c.new == nil:
		h.Delete(ctx, event.DeleteEvent{Object: c.old}, q)
	default:
		h.Update(ctx, event.UpdateEvent{ObjectOld: c.old, ObjectNew: c.new}, q)
	}
	var out []string
	for q.Len() > 0 {
		item, _ := q.Get()
		out = append(out, item.Name)
		q.Done(item)
	}
	sort.Strings(out)
	return out
}

func withLabels(o *atalayav1.Agent, labels map[string]string) *atalayav1.Agent {
	c := o.DeepCopy()
	c.Labels = labels
	return c
}

func withModel(o *atalayav1.Agent, provider string) *atalayav1.Agent {
	c := o.DeepCopy()
	c.Spec.Model = nil
	if provider != "" {
		c.Spec.Model = &atalayav1.ModelRef{Provider: provider, Name: "m"}
	}
	return c
}

func withStatus(o *atalayav1.Agent) *atalayav1.Agent {
	c := o.DeepCopy()
	c.Status.ReadySandboxes++
	c.Status.Conditions = append(c.Status.Conditions, metav1.Condition{Type: "Ready", Status: metav1.ConditionTrue, Reason: "Provisioned"})
	return c
}

func deleting(o *atalayav1.Agent) *atalayav1.Agent {
	c := o.DeepCopy()
	c.DeletionTimestamp = &metav1.Time{Time: time.Unix(1700000000, 0)}
	c.Finalizers = []string{"example/keep"}
	return c
}

func webGrant() *atalayav1.ConnectorGrant {
	return &atalayav1.ConnectorGrant{ObjectMeta: metav1.ObjectMeta{Name: "web-ops", Generation: 1}, Spec: atalayav1.ConnectorGrantSpec{
		Connector: "ops",
		Subjects:  []atalayav1.GrantSubject{{NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"team": "web"}}}},
		Tools:     []atalayav1.ToolRule{{Name: "read", Tools: []string{"get_status"}}},
	}}
}

// The events of an agent reach only the grants whose status they can change.
func TestAgentEventsReachOnlyTheGrantsTheyChange(t *testing.T) {
	read := atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}}
	responder := labelledAgent("team-sre", "a", "responder")
	writer := labelledAgent("team-sre", "c", "writer")
	web := labelledAgent("team-web", "d", "responder")
	orphan := labelledAgent("gone", "x", "responder")
	c := governanceClient(t, teamNamespace("team-sre", "sre"), teamNamespace("team-web", "web"), sreGrant(read), webGrant())
	h := grantsOfAgent(c, &grantEngines{})

	for _, tc := range []struct {
		change
		want []string
	}{
		{change{"an agent the grant selects appears", nil, responder}, []string{"sre-ops"}},
		{change{"an agent the grant selects goes", responder, nil}, []string{"sre-ops"}},
		{change{"an agent of another team appears", nil, web}, []string{"web-ops"}},
		{change{"an agent no grant selects appears", nil, writer}, nil},
		{change{"an agent no grant selects goes", writer, nil}, nil},
		{change{"the operator writes the agent's status", responder, withStatus(responder)}, nil},
		{change{"the agent's spec changes", responder, withModel(responder, "local")}, nil},
		{change{"the agent starts being deleted", responder, deleting(responder)}, nil},
		{change{"the agent gets the label the grant selects", writer, withLabels(writer, map[string]string{"role": "responder"})}, []string{"sre-ops"}},
		{change{"the agent loses the label the grant selects", responder, withLabels(responder, nil)}, []string{"sre-ops"}},
		{change{"a label no grant looks at changes", writer, withLabels(writer, map[string]string{"role": "writer", "tier": "2"})}, nil},
		// The namespace cannot be read: every grant counts again, as before.
		{change{"an agent of a namespace that is gone", orphan, nil}, []string{"sre-ops", "web-ops"}},
	} {
		if got := deliver(t, h, tc.change); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: grants reconciled %v, want %v", tc.name, got, tc.want)
		}
	}
}

// What the narrowing leaves out is exactly what would not have changed: for
// each event, every grant is reconciled as the controller did before, and
// any grant whose status moves must have been enqueued by the handler.
func TestNarrowedGrantEventsLoseNoStatusChange(t *testing.T) {
	read := atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}}
	a := labelledAgent("team-sre", "a", "responder")
	b := labelledAgent("team-sre", "b", "writer")
	d := labelledAgent("team-web", "d", "responder")
	ctx := context.Background()

	statuses := func(c client.Client) map[string]atalayav1.ConnectorGrantStatus {
		t.Helper()
		var grants atalayav1.ConnectorGrantList
		if err := c.List(ctx, &grants); err != nil {
			t.Fatal(err)
		}
		out := map[string]atalayav1.ConnectorGrantStatus{}
		for i := range grants.Items {
			g := &grants.Items[i]
			if _, err := (&ConnectorGrantReconciler{Client: c}).Reconcile(ctx, request(g)); err != nil {
				t.Fatal(err)
			}
			var got atalayav1.ConnectorGrant
			if err := c.Get(ctx, client.ObjectKeyFromObject(g), &got); err != nil {
				t.Fatal(err)
			}
			for i := range got.Status.Conditions {
				got.Status.Conditions[i].LastTransitionTime = metav1.Time{}
			}
			out[g.Name] = got.Status
		}
		return out
	}

	for _, ch := range []change{
		{"selected agent appears", nil, labelledAgent("team-sre", "new", "responder")},
		{"unselected agent appears", nil, labelledAgent("team-sre", "new", "writer")},
		{"agent of the other team appears", nil, labelledAgent("team-web", "new", "anything")},
		{"selected agent goes", a, nil},
		{"unselected agent goes", b, nil},
		{"status of a selected agent", a, withStatus(a)},
		{"spec of a selected agent", a, withModel(a, "local")},
		{"selected agent is relabelled out", a, withLabels(a, map[string]string{"role": "writer"})},
		{"unselected agent is relabelled in", b, withLabels(b, map[string]string{"role": "responder"})},
		{"unselected agent is relabelled, still out", b, withLabels(b, map[string]string{"role": "reader"})},
		{"agent of the other team is relabelled", d, withLabels(d, map[string]string{"x": "y"})},
	} {
		t.Run(ch.name, func(t *testing.T) {
			c := governanceClient(t, teamNamespace("team-sre", "sre"), teamNamespace("team-web", "web"),
				opsConnector.DeepCopy(), sreGrant(read), webGrant(), a.DeepCopy(), b.DeepCopy(), d.DeepCopy())
			before := statuses(c)
			// The change happens in the cluster, then its event is delivered.
			switch {
			case ch.old == nil:
				if err := c.Create(ctx, ch.new.DeepCopyObject().(client.Object)); err != nil {
					t.Fatal(err)
				}
			case ch.new == nil:
				if err := c.Delete(ctx, ch.old.DeepCopyObject().(client.Object)); err != nil {
					t.Fatal(err)
				}
			default:
				var current atalayav1.Agent
				if err := c.Get(ctx, client.ObjectKeyFromObject(ch.new), &current); err != nil {
					t.Fatal(err)
				}
				updated := ch.new.DeepCopyObject().(*atalayav1.Agent)
				updated.ResourceVersion = current.ResourceVersion
				if err := c.Update(ctx, updated); err != nil {
					t.Fatal(err)
				}
			}
			enqueued := map[string]bool{}
			for _, name := range deliver(t, grantsOfAgent(c, &grantEngines{}), ch) {
				enqueued[name] = true
			}
			after := statuses(c)
			for name, status := range after {
				if !reflect.DeepEqual(status, before[name]) && !enqueued[name] {
					t.Errorf("the status of %s changes (%+v -> %+v) and the event does not reconcile it", name, before[name], status)
				}
			}
		})
	}
}

// The events of an agent reach only the model providers whose callers they change.
func TestAgentEventsReachOnlyTheProvidersTheyChange(t *testing.T) {
	plain := labelledAgent("team-sre", "a", "responder")
	local := withModel(plain, "local")
	h := providersOfAgent()
	for _, tc := range []struct {
		change
		want []string
	}{
		{change{"an agent that names a provider appears", nil, local}, []string{"local"}},
		{change{"an agent that names a provider goes", local, nil}, []string{"local"}},
		{change{"an agent without a model appears", nil, plain}, nil},
		{change{"an agent without a model goes", plain, nil}, nil},
		{change{"the operator writes the agent's status", local, withStatus(local)}, nil},
		{change{"the agent's labels change", local, withLabels(local, map[string]string{"role": "writer"})}, nil},
		{change{"the agent starts naming a provider", plain, local}, []string{"local"}},
		{change{"the agent stops naming a provider", local, plain}, []string{"local"}},
		{change{"the agent moves to another provider", local, withModel(plain, "other")}, []string{"local", "other"}},
		// An agent that is being deleted is no longer a caller.
		{change{"the agent starts being deleted", local, deleting(local)}, []string{"local"}},
	} {
		if got := deliver(t, h, tc.change); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: providers reconciled %v, want %v", tc.name, got, tc.want)
		}
	}
}

// And nothing is lost there either: the callers of every provider are
// computed as before, and a provider whose callers move must be enqueued.
func TestNarrowedProviderEventsLoseNoCallerChange(t *testing.T) {
	ctx := context.Background()
	provider := func(name string) *atalayav1.ModelProvider {
		return &atalayav1.ModelProvider{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: atalayav1.ModelProviderSpec{Type: atalayav1.ModelProviderOpenAICompatible, URL: "http://llm:8000/v1"}}
	}
	a := withModel(labelledAgent("team-sre", "a", "responder"), "local")
	b := labelledAgent("team-sre", "b", "writer")
	callers := func(c client.Client) map[string][]gateway.ModelCaller {
		t.Helper()
		gw := &gatewayfake.Gateway{}
		for _, name := range []string{"local", "other"} {
			if _, err := (&ModelProviderReconciler{Client: c, Gateway: gw}).Reconcile(ctx, request(provider(name))); err != nil {
				t.Fatal(err)
			}
		}
		return gw.Providers
	}
	for _, ch := range []change{
		{"caller appears", nil, withModel(labelledAgent("team-sre", "new", "x"), "other")},
		{"agent without a model appears", nil, labelledAgent("team-sre", "new", "x")},
		{"caller goes", a, nil},
		{"status of a caller", a, withStatus(a)},
		{"labels of a caller", a, withLabels(a, map[string]string{"role": "x"})},
		{"caller moves", a, withModel(a, "other")},
		{"caller drops its model", a, withModel(a, "")},
		{"agent takes a model", b, withModel(b, "local")},
	} {
		t.Run(ch.name, func(t *testing.T) {
			c := governanceClient(t, provider("local"), provider("other"), a.DeepCopy(), b.DeepCopy())
			before := callers(c)
			switch {
			case ch.old == nil:
				if err := c.Create(ctx, ch.new.DeepCopyObject().(client.Object)); err != nil {
					t.Fatal(err)
				}
			case ch.new == nil:
				if err := c.Delete(ctx, ch.old.DeepCopyObject().(client.Object)); err != nil {
					t.Fatal(err)
				}
			default:
				var current atalayav1.Agent
				if err := c.Get(ctx, client.ObjectKeyFromObject(ch.new), &current); err != nil {
					t.Fatal(err)
				}
				updated := ch.new.DeepCopyObject().(*atalayav1.Agent)
				updated.ResourceVersion = current.ResourceVersion
				if err := c.Update(ctx, updated); err != nil {
					t.Fatal(err)
				}
			}
			enqueued := map[string]bool{}
			for _, name := range deliver(t, providersOfAgent(), ch) {
				enqueued[name] = true
			}
			after := callers(c)
			for _, name := range []string{"local", "other"} {
				if !reflect.DeepEqual(before[name], after[name]) && !enqueued[name] {
					t.Errorf("the callers of %s change (%v -> %v) and the event does not reconcile it", name, before[name], after[name])
				}
			}
		})
	}
}

func TestEventPredicates(t *testing.T) {
	grant := sreGrant()
	status := grant.DeepCopy()
	status.Status.MatchedAgents = 7
	spec := grant.DeepCopy()
	spec.Generation++
	ns := teamNamespace("team-sre", "sre")
	annotated := ns.DeepCopy()
	annotated.Annotations = map[string]string{"a": "b"}
	relabelled := teamNamespace("team-sre", "web")

	for name, tc := range map[string]struct {
		got, want bool
	}{
		"a grant's status is not a change of its spec":   {specChanged.Update(event.UpdateEvent{ObjectOld: grant, ObjectNew: status}), false},
		"a grant's new generation is":                    {specChanged.Update(event.UpdateEvent{ObjectOld: grant, ObjectNew: spec}), true},
		"a new grant passes":                             {specChanged.Create(event.CreateEvent{Object: grant}), true},
		"a grant that goes passes":                       {specChanged.Delete(event.DeleteEvent{Object: grant}), true},
		"an update without the old object passes":        {specChanged.Update(event.UpdateEvent{ObjectNew: spec}), true},
		"a namespace's annotations do not change labels": {labelsChanged.Update(event.UpdateEvent{ObjectOld: ns, ObjectNew: annotated}), false},
		"a namespace's labels do":                        {labelsChanged.Update(event.UpdateEvent{ObjectOld: ns, ObjectNew: relabelled}), true},
		"a new namespace passes":                         {labelsChanged.Create(event.CreateEvent{Object: ns}), true},
		"a namespace that goes passes":                   {labelsChanged.Delete(event.DeleteEvent{Object: ns}), true},
		"a connector that changes still exists":          {existenceChanged.Update(event.UpdateEvent{ObjectOld: opsConnector, ObjectNew: opsConnector}), false},
		"a connector that appears passes":                {existenceChanged.Create(event.CreateEvent{Object: opsConnector}), true},
		"a connector that goes passes":                   {existenceChanged.Delete(event.DeleteEvent{Object: opsConnector}), true},
	} {
		if tc.got != tc.want {
			t.Errorf("%s: got %v", name, tc.got)
		}
	}
}

// A connector only brings back the grants that name it.
func TestConnectorEventsReachItsGrants(t *testing.T) {
	other := webGrant()
	other.Spec.Connector = "tickets"
	c := governanceClient(t, sreGrant(), other)
	if got := deliver(t, grantsOfConnector(c), change{"appears", nil, opsConnector.DeepCopy()}); !reflect.DeepEqual(got, []string{"sre-ops"}) {
		t.Errorf("grants reconciled %v, want [sre-ops]", got)
	}
}

// The engine is compiled once for the same grants, and again when a grant's
// spec changes, whatever its metadata says.
func TestGrantEnginesFollowTheSpec(t *testing.T) {
	ctx := context.Background()
	cache := &grantEngines{}
	read := atalayav1.ToolRule{Name: "read", Tools: []string{"get_status"}}
	first, err := cache.For(ctx, []atalayav1.ConnectorGrant{*sreGrant(read), *webGrant()})
	if err != nil {
		t.Fatal(err)
	}
	// The same grants in another order, with a status: the same engine.
	withStatus := sreGrant(read)
	withStatus.Status.MatchedAgents = 3
	again, _ := cache.For(ctx, []atalayav1.ConnectorGrant{*webGrant(), *withStatus})
	if again != first {
		t.Error("the engine was compiled again for the same grants")
	}
	// A selector changes, the generation does not: a new engine all the same.
	changed := sreGrant(read)
	changed.Spec.Subjects[0].AgentSelector = &metav1.LabelSelector{MatchLabels: map[string]string{"role": "writer"}}
	next, err := cache.For(ctx, []atalayav1.ConnectorGrant{*changed, *webGrant()})
	if err != nil {
		t.Fatal(err)
	}
	if next == first {
		t.Fatal("the engine of the old spec is still in use")
	}
	names, err := next.GrantsOf(ctx, policySubject("team-sre", map[string]string{"team": "sre"}, map[string]string{"role": "writer"}))
	if err != nil || !reflect.DeepEqual(names, []string{"sre-ops"}) {
		t.Errorf("grants of a writer with the new spec: %v, %v", names, err)
	}
	// Without a cache an engine is compiled each time, and works the same.
	var none *grantEngines
	if e, err := none.For(ctx, []atalayav1.ConnectorGrant{*changed}); err != nil || e == nil {
		t.Errorf("no cache: %v, %v", e, err)
	}
}

func policySubject(namespace string, namespaceLabels, agentLabels map[string]string) policy.Subject {
	return policy.Subject{Namespace: namespace, NamespaceLabels: namespaceLabels, AgentLabels: agentLabels}
}

// flakyReader fails to list the grants a number of times, then works.
type flakyReader struct {
	client.Reader
	mu       sync.Mutex
	failures int
}

func (f *flakyReader) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	if _, ok := list.(*atalayav1.ConnectorGrantList); ok {
		f.mu.Lock()
		fail := f.failures > 0
		if fail {
			f.failures--
		}
		f.mu.Unlock()
		if fail {
			return errors.New("the cache is not ready")
		}
	}
	return f.Reader.List(ctx, list, opts...)
}

// An event that arrives while the grants cannot be listed must not be lost:
// it used to be dropped, leaving the status of the grants as it was. Now
// every grant is reconciled as soon as they can be listed again.
func TestEventsAreNotLostWhenTheGrantsCannotBeListed(t *testing.T) {
	oldBackoff := grantListBackoff
	grantListBackoff = time.Millisecond
	defer func() { grantListBackoff = oldBackoff }()

	other := webGrant()
	other.Spec.Connector = "tickets"
	base := governanceClient(t, sreGrant(), other, labelledAgent("team-sre", "a", "responder"))
	for name, tc := range map[string]struct {
		handler func(r client.Reader) handler.EventHandler
		object  client.Object
	}{
		"agent event":     {func(r client.Reader) handler.EventHandler { return grantsOfAgent(r, &grantEngines{}) }, labelledAgent("team-sre", "a", "responder")},
		"connector event": {func(r client.Reader) handler.EventHandler { return grantsOfConnector(r) }, opsConnector.DeepCopy()},
	} {
		t.Run(name, func(t *testing.T) {
			q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			defer q.ShutDown()
			// The listing fails for the event and for the first retry.
			tc.handler(&flakyReader{Reader: base, failures: 2}).Create(context.Background(), event.CreateEvent{Object: tc.object}, q)
			deadline := time.Now().Add(5 * time.Second)
			for q.Len() < 2 && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			var got []string
			for q.Len() > 0 {
				item, _ := q.Get()
				got = append(got, item.Name)
				q.Done(item)
			}
			sort.Strings(got)
			if !reflect.DeepEqual(got, []string{"sre-ops", "web-ops"}) {
				t.Fatalf("grants reconciled after the listing failed: %v, want every grant", got)
			}
		})
	}

	// A listing that never works again is given up, without enqueuing anything.
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	defer q.ShutDown()
	grantsOfConnector(&flakyReader{Reader: base, failures: 1 << 30}).Create(context.Background(), event.CreateEvent{Object: opsConnector.DeepCopy()}, q)
	time.Sleep(100 * time.Millisecond)
	if q.Len() != 0 {
		t.Fatalf("%d grant(s) enqueued although they could never be listed", q.Len())
	}
}
