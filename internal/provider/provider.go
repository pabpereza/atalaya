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

// Package provider defines how the operator drives sandbox runtimes. The
// controllers only talk to SandboxProvider; nothing outside an implementation
// package may import a runtime's API types.
package provider

import (
	"context"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/network"
)

// AgentState is what the runtime reports about an agent.
type AgentState struct {
	// ReadySandboxes is the number of warm sandboxes ready to be claimed.
	ReadySandboxes int32
}

// SessionState is what the runtime reports about a session.
type SessionState struct {
	// Ready is true once the session's sandbox is running and its agent
	// accepts connections on the agent port: a message sent to a ready
	// session finds somebody listening. An agent that never listens does not
	// hold its sessions back for ever: after a grace period the provider
	// reports the session ready anyway, and says so in Message.
	Ready bool
	// Sandbox identifies the sandbox in the runtime.
	Sandbox string
	// Address is where the sandbox is reached inside the cluster (an IP
	// address), once it has one: the gateway's way to the session's agent.
	Address string
	// Message explains why the session is not ready yet, or what is wrong
	// with a session that was given for ready (its agent does not listen).
	Message string
	// RetryAfter, when positive, asks to be called again after that long even
	// if nothing changes in the runtime: the state depends on time passing.
	RetryAfter time.Duration
}

// SandboxProvider creates and tracks the runtime objects behind agents and sessions.
type SandboxProvider interface {
	// EnsureAgent creates or updates everything an agent needs before its
	// first session. Every sandbox of the agent gets the given network, and
	// nothing more open than it.
	EnsureAgent(ctx context.Context, agent *atalayav1.Agent, net network.SandboxNetwork) (AgentState, error)
	// EnsureSession makes sure the session has a sandbox and reports its state.
	EnsureSession(ctx context.Context, session *atalayav1.AgentSession, agent *atalayav1.Agent) (SessionState, error)
	// ReleaseSession frees the sandbox of a session that has ended.
	ReleaseSession(ctx context.Context, session *atalayav1.AgentSession) error
	// AgentObjects and SessionObjects list the runtime types the operator must
	// watch, so that changes to them trigger a reconcile of their owner.
	AgentObjects() []client.Object
	SessionObjects() []client.Object
}
