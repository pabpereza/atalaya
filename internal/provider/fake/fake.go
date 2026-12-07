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

// Package fake is an in-memory SandboxProvider for tests: no cluster, no
// runtime. Sessions become ready when the test says so, or when the listen
// grace of a sandbox that runs without listening has passed.
package fake

import (
	"context"
	"fmt"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
	"github.com/pabpereza/atalaya/internal/provider"
)

// Provider keeps agents and sessions in maps.
type Provider struct {
	mu       sync.Mutex
	agents   map[string]network.SandboxNetwork
	sessions map[string]*sandbox
	clock    time.Duration // time passed since New, moved by Advance
}

// sandbox is what the fake knows of a session's sandbox.
type sandbox struct {
	listening bool          // the agent accepts connections
	running   bool          // the container runs
	since     time.Duration // clock value when it started to run
}

// ListenGrace is how long the fake waits for an agent that runs but does not listen.
const ListenGrace = 30 * time.Second

var _ provider.SandboxProvider = (*Provider)(nil)

// Address is where every sandbox of the fake claims to be (TEST-NET-1).
const Address = "192.0.2.10"

// New returns an empty provider.
func New() *Provider {
	return &Provider{agents: map[string]network.SandboxNetwork{}, sessions: map[string]*sandbox{}}
}

func key(namespace, name string) string { return namespace + "/" + name }

func (p *Provider) EnsureAgent(_ context.Context, agent *atalayav1.Agent, net network.SandboxNetwork) (provider.AgentState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.agents[key(agent.Namespace, agent.Name)] = net
	return provider.AgentState{ReadySandboxes: agent.Spec.WarmPool.Replicas}, nil
}

func (p *Provider) EnsureSession(_ context.Context, session *atalayav1.AgentSession, agent *atalayav1.Agent) (provider.SessionState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.agents[key(agent.Namespace, agent.Name)]; !ok {
		return provider.SessionState{}, fmt.Errorf("agent %s/%s has no runtime yet", agent.Namespace, agent.Name)
	}
	k := key(session.Namespace, session.Name)
	sb, ok := p.sessions[k]
	if !ok {
		sb = &sandbox{}
		p.sessions[k] = sb
	}
	ready := provider.SessionState{Ready: true, Sandbox: "sandbox-" + session.Name, Address: Address}
	switch {
	case sb.listening:
		return ready, nil
	case !sb.running:
		return provider.SessionState{Message: "waiting for the sandbox"}, nil
	}
	if waited := p.clock - sb.since; waited < ListenGrace {
		return provider.SessionState{Sandbox: ready.Sandbox, Message: "waiting for the agent to accept connections", RetryAfter: ListenGrace - waited}, nil
	}
	ready.Message = "the agent does not accept connections: the session runs but cannot be talked to"
	return ready, nil
}

func (p *Provider) ReleaseSession(_ context.Context, session *atalayav1.AgentSession) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, key(session.Namespace, session.Name))
	return nil
}

func (p *Provider) AgentObjects() []client.Object   { return nil }
func (p *Provider) SessionObjects() []client.Object { return nil }

// MarkReady makes the sandbox of a session ready, as the runtime would: it
// runs and its agent accepts connections.
func (p *Provider) MarkReady(session *atalayav1.AgentSession) error {
	return p.mark(session, func(sb *sandbox) { sb.listening = true })
}

// MarkRunning starts the sandbox of a session without its agent listening.
func (p *Provider) MarkRunning(session *atalayav1.AgentSession) error {
	return p.mark(session, func(sb *sandbox) { sb.running, sb.since = true, p.clock })
}

// Advance moves the fake's clock forward.
func (p *Provider) Advance(d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clock += d
}

func (p *Provider) mark(session *atalayav1.AgentSession, change func(*sandbox)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	k := key(session.Namespace, session.Name)
	sb, ok := p.sessions[k]
	if !ok {
		return fmt.Errorf("session %s has no sandbox", k)
	}
	change(sb)
	return nil
}

// HasSandbox tells whether a session currently holds a sandbox.
func (p *Provider) HasSandbox(session *atalayav1.AgentSession) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.sessions[key(session.Namespace, session.Name)]
	return ok
}

// Network returns the network an agent was last given.
func (p *Provider) Network(namespace, name string) (network.SandboxNetwork, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, ok := p.agents[key(namespace, name)]
	return n, ok
}
