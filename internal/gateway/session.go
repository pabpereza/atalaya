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

package gateway

import (
	"context"

	"k8s.io/apimachinery/pkg/types"
)

// AgentPort is where an agent with the "a2a-native" adapter serves A2A
// (JSON-RPC binding, at "/") inside its sandbox.
const AgentPort int32 = 8080

// SessionPath is where the BFF reaches the agent of a session under the
// gateway's address.
func SessionPath(namespace, name string) string { return "/sessions/" + namespace + "/" + name }

// TelemetryPath is where sandboxes send their spans (OTLP over HTTP): the
// gateway is their only way to the collector.
const TelemetryPath = "/telemetry"

// SessionRoute is the way to the agent of one session.
type SessionRoute struct {
	// Namespace and Name of the AgentSession.
	Namespace, Name string
	// Address of the session's sandbox, and the port its agent listens on.
	Address string
	Port    int32
}

// SessionGateway is the part of the data plane that carries the
// conversation with the agents: one route per session, which only
// the BFF may call. Every method is idempotent.
//
// It is an interface of its own, next to Gateway, so that a gateway without
// A2A support can still serve connectors and models.
type SessionGateway interface {
	// EnsureSession serves the A2A endpoint of a session's agent at
	// SessionPath. Only Caller may use the route, and the caller's token
	// never reaches the agent.
	EnsureSession(ctx context.Context, route SessionRoute) (Status, error)
	// RemoveSession removes the route of a session; it is not an error if
	// there is none.
	RemoveSession(ctx context.Context, namespace, name string) error
	// Sessions lists the sessions that have a route, so that routes whose
	// session is gone can be removed.
	Sessions(ctx context.Context) ([]types.NamespacedName, error)
	// EnsureTelemetry serves TelemetryPath: spans of the sandboxes go to the
	// given OTLP/HTTP collector ("host:port"). An empty collector removes it.
	EnsureTelemetry(ctx context.Context, collector string) error
}
