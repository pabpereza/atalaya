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

package bff

import (
	"context"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// SessionResolver tells which session a sandbox pod runs. A record of the
// network that comes from the node (Hubble) names the pod and not the
// session: the session is the AgentSession whose status.sandbox
// is that pod.
type SessionResolver struct {
	// Reader reads AgentSessions (from a cache).
	Reader client.Reader
	// TTL is how long the answer for a namespace is reused; zero: five seconds.
	TTL time.Duration
	// Now is replaceable in tests.
	Now func() time.Time

	mu    sync.Mutex
	known map[string]sessionsOfNamespace
}

type sessionsOfNamespace struct {
	at    time.Time
	byPod map[string]string
}

// Resolve returns the name of the session that runs in the pod, or "" when
// none does (a warm sandbox nobody has claimed) or it cannot be told.
func (r *SessionResolver) Resolve(ctx context.Context, namespace, pod string) string {
	if r == nil || r.Reader == nil || namespace == "" || pod == "" {
		return ""
	}
	now, ttl := time.Now(), r.TTL
	if r.Now != nil {
		now = r.Now()
	}
	if ttl <= 0 {
		ttl = 5 * time.Second
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached, ok := r.known[namespace]; ok && now.Sub(cached.at) < ttl {
		return cached.byPod[pod]
	}
	var list atalayav1.AgentSessionList
	if err := r.Reader.List(ctx, &list, client.InNamespace(namespace)); err != nil {
		return ""
	}
	byPod := map[string]string{}
	for i := range list.Items {
		s := &list.Items[i]
		if s.Status.Sandbox == "" {
			continue
		}
		// A pod name is not reused while its session exists; if two sessions
		// ever name the same sandbox, the one still running is the one.
		if _, taken := byPod[s.Status.Sandbox]; !taken || !sessionEnded(s.Status.Phase) {
			byPod[s.Status.Sandbox] = s.Name
		}
	}
	if r.known == nil {
		r.known = map[string]sessionsOfNamespace{}
	}
	r.known[namespace] = sessionsOfNamespace{at: now, byPod: byPod}
	return byPod[pod]
}

func sessionEnded(p atalayav1.SessionPhase) bool {
	return p == atalayav1.SessionCompleted || p == atalayav1.SessionFailed || p == atalayav1.SessionCancelled
}

// SessionCollector publishes the state of the sessions as metrics, for the
// platform's alerts (deploy/lab/observability/alerts.yaml): how many there
// are in each phase, and how long the oldest one of each agent has been
// waiting for its sandbox.
type SessionCollector struct {
	// Reader reads AgentSessions (from a cache).
	Reader client.Reader
	// Now is replaceable in tests.
	Now func() time.Time
}

var (
	sessionsDesc = prometheus.NewDesc("atalaya_sessions", "Sessions by namespace, agent and phase.", []string{"namespace", "agent", "phase"}, nil)
	waitingDesc  = prometheus.NewDesc("atalaya_session_sandbox_wait_seconds",
		"How long the oldest session of the agent that has no sandbox ready yet has been waiting for it. Absent when none is waiting.", []string{"namespace", "agent"}, nil)
	approvalDesc = prometheus.NewDesc("atalaya_approval_wait_seconds",
		"How long the oldest tool call of the agent that is held for a person has been waiting. Absent when none is held.", []string{"namespace", "agent"}, nil)
)

func (c *SessionCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- sessionsDesc
	ch <- waitingDesc
	ch <- approvalDesc
}

// collectApprovals publishes how long the oldest undecided approval of each
// agent has been waiting for a person.
func (c *SessionCollector) collectApprovals(ctx context.Context, now time.Time, ch chan<- prometheus.Metric) {
	var list atalayav1.ToolApprovalList
	if c.Reader.List(ctx, &list) != nil {
		return
	}
	type key struct{ namespace, agent string }
	oldest := map[key]float64{}
	for i := range list.Items {
		a := &list.Items[i]
		if (a.Status.Phase != "" && a.Status.Phase != atalayav1.ApprovalPhasePending) || a.Status.DecidedAt != nil || a.DeletionTimestamp != nil {
			continue
		}
		k := key{a.Namespace, a.Spec.Agent}
		if age := now.Sub(a.CreationTimestamp.Time).Seconds(); age > oldest[k] {
			oldest[k] = age
		}
	}
	for k, age := range oldest {
		ch <- prometheus.MustNewConstMetric(approvalDesc, prometheus.GaugeValue, age, k.namespace, k.agent)
	}
}

func (c *SessionCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var list atalayav1.AgentSessionList
	if c.Reader == nil || c.Reader.List(ctx, &list) != nil {
		return
	}
	now := time.Now()
	if c.Now != nil {
		now = c.Now()
	}
	c.collectApprovals(ctx, now, ch)
	type key struct{ namespace, agent, phase string }
	counts := map[key]float64{}
	waiting := map[key]float64{}
	for i := range list.Items {
		s := &list.Items[i]
		phase := string(s.Status.Phase)
		if phase == "" {
			phase = string(atalayav1.SessionPending)
		}
		counts[key{s.Namespace, s.Spec.Agent, phase}]++
		// Waiting for its sandbox: not started, not ended, not being deleted.
		if phase == string(atalayav1.SessionPending) && s.Status.StartedAt == nil && s.DeletionTimestamp == nil {
			k := key{s.Namespace, s.Spec.Agent, ""}
			if age := now.Sub(s.CreationTimestamp.Time).Seconds(); age > waiting[k] {
				waiting[k] = age
			}
		}
	}
	for k, n := range counts {
		ch <- prometheus.MustNewConstMetric(sessionsDesc, prometheus.GaugeValue, n, k.namespace, k.agent, k.phase)
	}
	for k, age := range waiting {
		ch <- prometheus.MustNewConstMetric(waitingDesc, prometheus.GaugeValue, age, k.namespace, k.agent)
	}
}
