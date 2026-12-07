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

package identity

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

func pod(name, ip string, mutate ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name, Labels: map[string]string{atalayav1.LabelAgent: "sre-agent"}, Annotations: map[string]string{"claim": "s1"}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, PodIP: ip, PodIPs: []corev1.PodIP{{IP: ip}}},
	}
	for _, m := range mutate {
		m(p)
	}
	return p
}

func session(name string, phase atalayav1.SessionPhase) *atalayav1.AgentSession {
	return &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: name},
		Spec:       atalayav1.AgentSessionSpec{Agent: "sre-agent"},
		Status:     atalayav1.AgentSessionStatus{Phase: phase},
	}
}

// resolver builds a Resolver over a fake cache. The claim chain is replaced by
// the "claim" annotation: the real one is tested with the sandbox provider.
func resolver(t *testing.T, objs ...client.Object) *Resolver {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = clientgoscheme.AddToScheme(scheme)
	_ = atalayav1.AddToScheme(scheme)
	b := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...)
	// The same index function the proxy registers on its cache.
	var index client.IndexerFunc
	_ = IndexPods(context.Background(), indexerFunc(func(_ client.Object, _ string, fn client.IndexerFunc) { index = fn }))
	b = b.WithIndex(&corev1.Pod{}, PodIPIndex, index)
	return &Resolver{Reader: b.Build(), SessionOfPod: func(_ context.Context, _ client.Reader, p *corev1.Pod) (string, error) {
		if s := p.Annotations["claim"]; s != "" {
			return s, nil
		}
		return "", errors.New("no claim")
	}}
}

type indexerFunc func(obj client.Object, field string, fn client.IndexerFunc)

func (f indexerFunc) IndexField(_ context.Context, obj client.Object, field string, fn client.IndexerFunc) error {
	f(obj, field, fn)
	return nil
}

var agent = &atalayav1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "sre-agent", Labels: map[string]string{"role": "responder"}}}

func TestByIPResolvesAnActiveSession(t *testing.T) {
	r := resolver(t, agent, session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7"), pod("other", "10.0.0.8"))
	c, err := r.ByIP(context.Background(), netip.MustParseAddr("10.0.0.7"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Namespace != "team-sre" || c.Pod != "sbx-1" || c.Agent != "sre-agent" || c.Session != "s1" || c.AgentLabels["role"] != "responder" {
		t.Fatalf("caller = %+v", c)
	}
	// The address as an IPv4-mapped IPv6 address is the same caller.
	if c, err := r.ByIP(context.Background(), netip.MustParseAddr("::ffff:10.0.0.7")); err != nil || c.Pod != "sbx-1" {
		t.Fatalf("mapped address: %+v, %v", c, err)
	}
}

func TestByIPRefuses(t *testing.T) {
	deleting := metav1.Now()
	for _, c := range []struct {
		name   string
		objs   []client.Object
		reason string
	}{
		{"address nobody has", []client.Object{agent, session("s1", atalayav1.SessionWorking)}, ReasonUnknownCaller},
		{"two live pods with the address", []client.Object{agent, session("s1", atalayav1.SessionWorking), pod("a", "10.0.0.7"), pod("b", "10.0.0.7")}, ReasonUnknownCaller},
		{"host-network pod", []client.Object{pod("node-agent", "10.0.0.7", func(p *corev1.Pod) { p.Spec.HostNetwork = true })}, ReasonUnknownCaller},
		{"finished pod that kept the address", []client.Object{agent, session("s1", atalayav1.SessionWorking), pod("old", "10.0.0.7", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded })}, ReasonUnknownCaller},
		{"pod that is not a sandbox", []client.Object{pod("web", "10.0.0.7", func(p *corev1.Pod) { p.Labels = nil })}, ReasonNotAnAgent},
		{"warm pod without claim", []client.Object{agent, pod("warm", "10.0.0.7", func(p *corev1.Pod) { p.Annotations = nil })}, ReasonNotClaimed},
		{"pod being deleted", []client.Object{agent, session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7", func(p *corev1.Pod) {
			p.DeletionTimestamp, p.Finalizers = &deleting, []string{"test/hold"}
		})}, ReasonSessionNotActive},
		{"pod not running yet", []client.Object{agent, session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7", func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending })}, ReasonSessionNotActive},
		{"session that does not exist", []client.Object{agent, pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"session not started", []client.Object{agent, session("s1", ""), pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"pending session", []client.Object{agent, session("s1", atalayav1.SessionPending), pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"paused session", []client.Object{agent, session("s1", atalayav1.SessionPaused), pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"completed session", []client.Object{agent, session("s1", atalayav1.SessionCompleted), pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"failed session", []client.Object{agent, session("s1", atalayav1.SessionFailed), pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"cancelled session", []client.Object{agent, session("s1", atalayav1.SessionCancelled), pod("sbx-1", "10.0.0.7")}, ReasonSessionNotActive},
		{"session of another agent", []client.Object{agent, session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7", func(p *corev1.Pod) { p.Labels[atalayav1.LabelAgent] = "other-agent" })}, ReasonSessionNotActive},
		{"agent deleted", []client.Object{session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7")}, ReasonAgentNotFound},
	} {
		_, err := resolver(t, c.objs...).ByIP(context.Background(), netip.MustParseAddr("10.0.0.7"))
		var ierr *Error
		if !errors.As(err, &ierr) {
			t.Errorf("%s: err = %v, want an identity error", c.name, err)
			continue
		}
		if ierr.Reason != c.reason {
			t.Errorf("%s: reason %q (%s), want %q", c.name, ierr.Reason, ierr.Detail, c.reason)
		}
	}
}

// An address freed by one pod and taken by another must resolve to the new
// pod at once: there is no time-based cache to go stale.
func TestReusedAddressGetsTheNewIdentity(t *testing.T) {
	r := resolver(t, agent, session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7"))
	c := r.Reader.(client.Client)
	ctx := context.Background()
	ip := netip.MustParseAddr("10.0.0.7")
	if _, err := r.ByIP(ctx, ip); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(ctx, pod("sbx-1", "10.0.0.7")); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, pod("warm-2", "10.0.0.7", func(p *corev1.Pod) { p.Annotations = nil })); err != nil {
		t.Fatal(err)
	}
	_, err := r.ByIP(ctx, ip)
	var ierr *Error
	if !errors.As(err, &ierr) || ierr.Reason != ReasonNotClaimed {
		t.Fatalf("the new pod inherited the old identity: %v", err)
	}
}

func tokenPod(mutate ...func(*corev1.Pod)) *corev1.Pod {
	return pod("sbx-1", "10.0.0.7", append([]func(*corev1.Pod){func(p *corev1.Pod) {
		p.UID, p.Spec.ServiceAccountName = "uid-1", "sre-agent"
	}}, mutate...)...)
}

func TestByTokenResolvesAnActiveSession(t *testing.T) {
	r := resolver(t, agent, session("s1", atalayav1.SessionWorking), tokenPod())
	c, err := r.ByToken(context.Background(), PodRef{Namespace: "team-sre", Name: "sbx-1", UID: "uid-1", ServiceAccount: "sre-agent"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Pod != "sbx-1" || c.Agent != "sre-agent" || c.Session != "s1" || c.AgentLabels["role"] != "responder" {
		t.Fatalf("caller = %+v", c)
	}
}

func TestByTokenRefuses(t *testing.T) {
	valid := PodRef{Namespace: "team-sre", Name: "sbx-1", UID: "uid-1", ServiceAccount: "sre-agent"}
	with := func(m func(*PodRef)) PodRef { r := valid; m(&r); return r }
	live := []client.Object{agent, session("s1", atalayav1.SessionWorking), tokenPod()}
	for _, c := range []struct {
		name   string
		objs   []client.Object
		ref    PodRef
		reason string
	}{
		{"token not bound to a pod", live, PodRef{Namespace: "team-sre", ServiceAccount: "sre-agent"}, ReasonUnknownCaller},
		{"token without pod UID", live, with(func(r *PodRef) { r.UID = "" }), ReasonUnknownCaller},
		{"pod of the token is gone (session ended)", []client.Object{agent, session("s1", atalayav1.SessionCompleted)}, valid, ReasonUnknownCaller},
		{"a new pod took the name of the token's pod", live, with(func(r *PodRef) { r.UID = "uid-0" }), ReasonUnknownCaller},
		{"token of another service account", live, with(func(r *PodRef) { r.ServiceAccount = "default" }), ReasonUnknownCaller},
		{"pod of the same name in another namespace", live, with(func(r *PodRef) { r.Namespace = "team-web" }), ReasonUnknownCaller},
		{"pod that is not a sandbox", []client.Object{tokenPod(func(p *corev1.Pod) { p.Labels = nil })}, valid, ReasonNotAnAgent},
		{"warm pod nobody claimed", []client.Object{agent, tokenPod(func(p *corev1.Pod) { p.Annotations = nil })}, valid, ReasonNotClaimed},
		{"session completed, pod still there", []client.Object{agent, session("s1", atalayav1.SessionCompleted), tokenPod()}, valid, ReasonSessionNotActive},
		{"session paused", []client.Object{agent, session("s1", atalayav1.SessionPaused), tokenPod()}, valid, ReasonSessionNotActive},
	} {
		_, err := resolver(t, c.objs...).ByToken(context.Background(), c.ref)
		var ierr *Error
		if !errors.As(err, &ierr) || ierr.Reason != c.reason {
			t.Errorf("%s: got %v, want reason %s", c.name, err, c.reason)
		}
	}
}

// The caller's labels carry the synthetic agent label with the agent's own
// name, whatever the object says on that key.
func TestCallerCarriesTheAgentNameLabel(t *testing.T) {
	spoofer := &atalayav1.Agent{ObjectMeta: metav1.ObjectMeta{Namespace: "team-sre", Name: "sre-agent",
		Labels: map[string]string{"role": "responder", atalayav1.LabelAgentName: "somebody-else"}}}
	r := resolver(t, spoofer, session("s1", atalayav1.SessionWorking), pod("sbx-1", "10.0.0.7"))
	c, err := r.ByIP(context.Background(), netip.MustParseAddr("10.0.0.7"))
	if err != nil {
		t.Fatal(err)
	}
	if c.AgentLabels[atalayav1.LabelAgentName] != "sre-agent" || c.AgentLabels["role"] != "responder" {
		t.Fatalf("caller labels = %v", c.AgentLabels)
	}
	if spoofer.Labels[atalayav1.LabelAgentName] != "somebody-else" {
		t.Error("the Agent object itself must not be modified")
	}
}
