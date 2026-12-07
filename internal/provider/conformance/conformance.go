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

// Package conformance holds the checks every SandboxProvider must pass.
// Each implementation runs them from its own tests.
package conformance

import (
	"context"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/provider"
)

// Harness is a provider plus what the suite cannot do through the interface.
type Harness struct {
	Provider provider.SandboxProvider
	// MarkReady plays the runtime: it makes the sandbox of a session ready
	// (it runs and its agent accepts connections).
	MarkReady func(t *testing.T, session *atalayav1.AgentSession)
	// MarkRunning plays a runtime whose sandbox has started but whose agent
	// does not accept connections (yet, or ever).
	MarkRunning func(t *testing.T, session *atalayav1.AgentSession)
	// Advance lets time pass for the provider.
	Advance func(t *testing.T, d time.Duration)
	// HasSandbox tells whether the runtime still holds a sandbox for the session.
	HasSandbox func(t *testing.T, session *atalayav1.AgentSession) bool
}

func agent(name string, replicas int32) *atalayav1.Agent {
	return &atalayav1.Agent{
		TypeMeta:   metav1.TypeMeta{APIVersion: atalayav1.GroupVersion.String(), Kind: "Agent"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: name, UID: types.UID("uid-" + name)},
		Spec: atalayav1.AgentSpec{
			Image:        "example/agent:1",
			Requirements: atalayav1.AgentRequirements{Isolation: atalayav1.IsolationUserspaceKernel},
			WarmPool:     atalayav1.WarmPool{Replicas: replicas},
		},
	}
}

func session(name, agent string) *atalayav1.AgentSession {
	return &atalayav1.AgentSession{
		TypeMeta:   metav1.TypeMeta{APIVersion: atalayav1.GroupVersion.String(), Kind: "AgentSession"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "team-a", Name: name, UID: types.UID("uid-" + name)},
		Spec:       atalayav1.AgentSessionSpec{Agent: agent},
	}
}

// Run checks a provider. newHarness must return a fresh, empty provider.
func Run(t *testing.T, newHarness func(t *testing.T) Harness) {
	ctx := context.Background()
	net := network.SandboxNetwork{}

	t.Run("EnsureAgent is idempotent", func(t *testing.T) {
		h := newHarness(t)
		a := agent("agent-a", 2)
		for i := 0; i < 3; i++ {
			if _, err := h.Provider.EnsureAgent(ctx, a, net); err != nil {
				t.Fatalf("call %d: %v", i+1, err)
			}
		}
	})

	t.Run("a session is not ready until its sandbox is", func(t *testing.T) {
		h := newHarness(t)
		a, s := agent("agent-a", 0), session("session-1", "agent-a")
		if _, err := h.Provider.EnsureAgent(ctx, a, net); err != nil {
			t.Fatal(err)
		}
		st, err := h.Provider.EnsureSession(ctx, s, a)
		if err != nil {
			t.Fatal(err)
		}
		if st.Ready {
			t.Fatal("ready before the runtime reported a sandbox")
		}
		if st.Message == "" {
			t.Error("a session that is not ready must say why")
		}
		if !h.HasSandbox(t, s) {
			t.Fatal("EnsureSession did not ask the runtime for a sandbox")
		}

		h.MarkReady(t, s)
		st, err = h.Provider.EnsureSession(ctx, s, a)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Ready || st.Sandbox == "" {
			t.Fatalf("after the sandbox is ready: %+v", st)
		}
		// Asking again changes nothing.
		again, err := h.Provider.EnsureSession(ctx, s, a)
		if err != nil || again != st {
			t.Fatalf("EnsureSession is not idempotent: %+v then %+v (%v)", st, again, err)
		}
	})

	// A sandbox that runs is not a session that can be talked to: the first
	// message of a session is sent as soon as it is ready.
	t.Run("a session is not ready while its agent does not listen", func(t *testing.T) {
		h := newHarness(t)
		a, s := agent("agent-a", 0), session("session-1", "agent-a")
		if _, err := h.Provider.EnsureAgent(ctx, a, net); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Provider.EnsureSession(ctx, s, a); err != nil {
			t.Fatal(err)
		}
		h.MarkRunning(t, s)
		st, err := h.Provider.EnsureSession(ctx, s, a)
		if err != nil {
			t.Fatal(err)
		}
		if st.Ready {
			t.Fatal("ready with a sandbox whose agent does not accept connections")
		}
		if st.Message == "" {
			t.Error("a session that is not ready must say why")
		}
		if st.RetryAfter <= 0 {
			t.Error("nothing will tell when the wait is over: RetryAfter must say when to ask again")
		}
		h.MarkReady(t, s)
		st, err = h.Provider.EnsureSession(ctx, s, a)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Ready || st.Message != "" || st.RetryAfter != 0 {
			t.Fatalf("after the agent listens: %+v", st)
		}
	})

	// An agent that never listens (a container that only sleeps) must not
	// keep its sessions pending for ever.
	t.Run("an agent that never listens still gets its session, late and with a warning", func(t *testing.T) {
		h := newHarness(t)
		a, s := agent("agent-a", 0), session("session-1", "agent-a")
		if _, err := h.Provider.EnsureAgent(ctx, a, net); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Provider.EnsureSession(ctx, s, a); err != nil {
			t.Fatal(err)
		}
		h.MarkRunning(t, s)
		waiting, err := h.Provider.EnsureSession(ctx, s, a)
		if err != nil || waiting.Ready || waiting.RetryAfter <= 0 {
			t.Fatalf("while waiting for the agent: %+v (%v)", waiting, err)
		}
		// Just before the announced moment nothing has changed.
		h.Advance(t, waiting.RetryAfter-time.Second)
		if st, err := h.Provider.EnsureSession(ctx, s, a); err != nil || st.Ready {
			t.Fatalf("before the grace period ends: %+v (%v)", st, err)
		}
		h.Advance(t, time.Second)
		st, err := h.Provider.EnsureSession(ctx, s, a)
		if err != nil {
			t.Fatal(err)
		}
		if !st.Ready || st.Sandbox == "" {
			t.Fatalf("after the grace period: %+v", st)
		}
		if st.Message == "" {
			t.Error("a session given for ready without a listening agent must say so")
		}
		if st.RetryAfter != 0 {
			t.Errorf("nothing left to wait for, yet RetryAfter = %s", st.RetryAfter)
		}
	})

	t.Run("sessions do not share sandboxes", func(t *testing.T) {
		h := newHarness(t)
		a := agent("agent-a", 0)
		s1, s2 := session("session-1", "agent-a"), session("session-2", "agent-a")
		if _, err := h.Provider.EnsureAgent(ctx, a, net); err != nil {
			t.Fatal(err)
		}
		for _, s := range []*atalayav1.AgentSession{s1, s2} {
			if _, err := h.Provider.EnsureSession(ctx, s, a); err != nil {
				t.Fatal(err)
			}
		}
		h.MarkReady(t, s1)
		st1, _ := h.Provider.EnsureSession(ctx, s1, a)
		st2, _ := h.Provider.EnsureSession(ctx, s2, a)
		if !st1.Ready || st2.Ready {
			t.Fatalf("readiness leaked between sessions: %+v, %+v", st1, st2)
		}
		h.MarkReady(t, s2)
		st2, _ = h.Provider.EnsureSession(ctx, s2, a)
		if st1.Sandbox == st2.Sandbox {
			t.Fatalf("two sessions report the same sandbox %q", st1.Sandbox)
		}
	})

	t.Run("ReleaseSession frees the sandbox and is idempotent", func(t *testing.T) {
		h := newHarness(t)
		a, s := agent("agent-a", 0), session("session-1", "agent-a")
		if _, err := h.Provider.EnsureAgent(ctx, a, net); err != nil {
			t.Fatal(err)
		}
		if _, err := h.Provider.EnsureSession(ctx, s, a); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			if err := h.Provider.ReleaseSession(ctx, s); err != nil {
				t.Fatalf("release %d: %v", i+1, err)
			}
		}
		if h.HasSandbox(t, s) {
			t.Fatal("the sandbox is still held after ReleaseSession")
		}
		if err := h.Provider.ReleaseSession(ctx, session("never-started", "agent-a")); err != nil {
			t.Fatalf("releasing a session that never had a sandbox: %v", err)
		}
	})

	t.Run("watched objects can be listed", func(t *testing.T) {
		h := newHarness(t)
		_ = h.Provider.AgentObjects()
		_ = h.Provider.SessionObjects()
	})
}
