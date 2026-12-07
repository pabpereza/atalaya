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

// Package identity tells which session is behind a pod. A sandbox proves who
// it is by what it is (its pod), not by what it says: the chain goes from the
// pod to its sandbox claim, from the claim to the session, and the session
// must be active. The egress proxy enters the chain by source IP; the
// decision service enters it by the pod named in the projected token.
package identity

import (
	"context"
	"fmt"
	"net/netip"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Reasons a caller is refused. They are stable: logs, metrics and tests use them.
const (
	ReasonUnknownCaller    = "caller-unknown"
	ReasonNotAnAgent       = "not-an-agent"
	ReasonNotClaimed       = "not-claimed"
	ReasonSessionNotActive = "session-not-active"
	ReasonAgentNotFound    = "agent-not-found"
)

// Error says why a caller has no session identity.
type Error struct {
	Reason string
	Detail string
}

func (e *Error) Error() string { return e.Reason + ": " + e.Detail }

func refuse(reason, format string, args ...any) error {
	return &Error{Reason: reason, Detail: fmt.Sprintf(format, args...)}
}

// Caller is the identity of a sandbox. On error, the fields known so far are
// still filled in, for the logs.
type Caller struct {
	Namespace string
	Pod       string
	Agent     string
	Session   string
	// AgentLabels are the labels of the Agent object, which policies select on.
	AgentLabels map[string]string
}

// PodIPIndex is the cache index of pods by their own IPs.
const PodIPIndex = "atalaya.podIP"

// IndexPods registers PodIPIndex. Host-network pods are left out: they share
// the node's address and can never be an agent.
func IndexPods(ctx context.Context, indexer client.FieldIndexer) error {
	return indexer.IndexField(ctx, &corev1.Pod{}, PodIPIndex, func(o client.Object) []string {
		pod := o.(*corev1.Pod)
		if pod.Spec.HostNetwork {
			return nil
		}
		var ips []string
		for _, ip := range pod.Status.PodIPs {
			ips = append(ips, ip.IP)
		}
		if len(ips) == 0 && pod.Status.PodIP != "" {
			ips = append(ips, pod.Status.PodIP)
		}
		return ips
	})
}

// SessionOfPodFunc follows a pod to the name of the session that claimed it.
// The sandbox provider supplies it.
type SessionOfPodFunc func(ctx context.Context, r client.Reader, pod *corev1.Pod) (string, error)

// Resolver resolves callers from a cache kept up to date by watches, so a
// reused IP never inherits the identity of the pod that had it before.
type Resolver struct {
	// Reader must serve Pods (with PodIPIndex), Agents, AgentSessions and
	// whatever SessionOfPod reads.
	Reader       client.Reader
	SessionOfPod SessionOfPodFunc
}

// ByIP identifies the sandbox that owns a source address.
func (r *Resolver) ByIP(ctx context.Context, ip netip.Addr) (Caller, error) {
	var pods corev1.PodList
	if err := r.Reader.List(ctx, &pods, client.MatchingFields{PodIPIndex: ip.Unmap().String()}); err != nil {
		return Caller{}, refuse(ReasonUnknownCaller, "looking up %s: %v", ip, err)
	}
	var live []*corev1.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		// A finished pod may keep its address in its status after the
		// address has gone to another pod.
		if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
			continue
		}
		live = append(live, p)
	}
	if len(live) != 1 {
		return Caller{}, refuse(ReasonUnknownCaller, "%d pods have the address %s", len(live), ip)
	}
	return r.ByPod(ctx, live[0])
}

// PodRef is the pod a verified token was issued to: the claims a projected
// ServiceAccount token carries about its holder.
type PodRef struct {
	Namespace, Name, UID, ServiceAccount string
}

// ByToken identifies the sandbox a token was issued to. The token must
// already be verified (signature, issuer, audience, expiry): this only checks
// that the pod it names is still the same pod, and follows it to its session.
// A token outlives its pod until it expires, so the pod is looked up by name
// and its UID compared.
func (r *Resolver) ByToken(ctx context.Context, ref PodRef) (Caller, error) {
	c := Caller{Namespace: ref.Namespace, Pod: ref.Name}
	if ref.Namespace == "" || ref.Name == "" || ref.UID == "" || ref.ServiceAccount == "" {
		return c, refuse(ReasonUnknownCaller, "the token is not bound to a pod")
	}
	var pod corev1.Pod
	if err := r.Reader.Get(ctx, client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}, &pod); err != nil {
		return c, refuse(ReasonUnknownCaller, "pod %s/%s of the token: %v", ref.Namespace, ref.Name, err)
	}
	if string(pod.UID) != ref.UID {
		return c, refuse(ReasonUnknownCaller, "the token was issued to an earlier pod named %s/%s", ref.Namespace, ref.Name)
	}
	if pod.Spec.ServiceAccountName != ref.ServiceAccount {
		return c, refuse(ReasonUnknownCaller, "the token's service account is not the one of pod %s/%s", ref.Namespace, ref.Name)
	}
	return r.ByPod(ctx, &pod)
}

// ByPod identifies the session a pod runs.
func (r *Resolver) ByPod(ctx context.Context, pod *corev1.Pod) (Caller, error) {
	c := Caller{Namespace: pod.Namespace, Pod: pod.Name, Agent: pod.Labels[atalayav1.LabelAgent]}
	if c.Agent == "" {
		return c, refuse(ReasonNotAnAgent, "pod %s/%s is not a sandbox", pod.Namespace, pod.Name)
	}
	if pod.DeletionTimestamp != nil || pod.Status.Phase != corev1.PodRunning {
		return c, refuse(ReasonSessionNotActive, "pod %s/%s is not running", pod.Namespace, pod.Name)
	}
	session, err := r.SessionOfPod(ctx, r.Reader, pod)
	if err != nil {
		return c, refuse(ReasonNotClaimed, "%v", err)
	}
	c.Session = session

	var s atalayav1.AgentSession
	if err := r.Reader.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: session}, &s); err != nil {
		return c, refuse(ReasonSessionNotActive, "session %s/%s: %v", pod.Namespace, session, err)
	}
	if s.DeletionTimestamp != nil || !Active(s.Status.Phase) {
		return c, refuse(ReasonSessionNotActive, "session %s/%s is %s", s.Namespace, s.Name, phaseOrUnknown(s))
	}
	if s.Spec.Agent != c.Agent {
		return c, refuse(ReasonSessionNotActive, "session %s/%s belongs to agent %s, the pod to %s", s.Namespace, s.Name, s.Spec.Agent, c.Agent)
	}

	var agent atalayav1.Agent
	if err := r.Reader.Get(ctx, client.ObjectKey{Namespace: pod.Namespace, Name: c.Agent}, &agent); err != nil {
		return c, refuse(ReasonAgentNotFound, "agent %s/%s: %v", pod.Namespace, c.Agent, err)
	}
	c.AgentLabels = atalayav1.EffectiveAgentLabels(&agent)
	return c, nil
}

// Active tells whether a session in this phase may act. Pending sessions may
// not: the operator has not confirmed their sandbox yet.
func Active(phase atalayav1.SessionPhase) bool {
	switch phase {
	case atalayav1.SessionWorking, atalayav1.SessionAwaitingInput, atalayav1.SessionAwaitingApproval:
		return true
	}
	return false
}

func phaseOrUnknown(s atalayav1.AgentSession) string {
	if s.DeletionTimestamp != nil {
		return "being deleted"
	}
	if s.Status.Phase == "" {
		return "not started"
	}
	return string(s.Status.Phase)
}
