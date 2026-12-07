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

// Package gateway defines how the operator configures the data plane that
// carries the agents' calls to tools and models. The
// controllers only talk to Gateway; nothing outside an implementation
// package may know the gateway's own API types.
package gateway

import (
	"context"
	"fmt"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// Reasons for the Ready condition of what the gateway serves.
const (
	ReasonProgrammed   = "Programmed"   // the gateway accepted the configuration
	ReasonPending      = "Pending"      // written, not yet accepted by the gateway
	ReasonNotSupported = "NotSupported" // valid, but this version cannot serve it yet
	ReasonInvalid      = "Invalid"      // it can never be served as written
	ReasonRejected     = "Rejected"     // the gateway refused the configuration
	ReasonGatewayError = "GatewayError" // the configuration could not be written
)

// Status is how the gateway serves a Connector or a ModelProvider.
type Status struct {
	Ready bool
	// Reason is one of the Reason constants; Message is for people.
	Reason, Message string
	// Path is where agents reach it, under the gateway's address.
	Path string
}

// NotSupportedError marks something the API allows and this gateway cannot
// serve yet. It is a final state, not a failure to retry.
type NotSupportedError struct{ What string }

func (e *NotSupportedError) Error() string { return e.What + " is not supported yet" }

// InvalidError marks a specification that can never be served as written.
type InvalidError struct{ Problem string }

func (e *InvalidError) Error() string { return e.Problem }

// TokenIssuer is what the gateway needs to verify the tokens of the
// sandboxes: who signs them and with which keys.
type TokenIssuer struct {
	// Issuer is the "iss" claim of the cluster's ServiceAccount tokens.
	Issuer string
	// JWKS is the cluster's public signing keys, as a JSON Web Key Set.
	JWKS string
	// Audience is the only audience accepted: tokens for the Kubernetes API
	// or for anything else are refused.
	Audience string
}

// ModelCaller is an agent allowed to call a ModelProvider.
type ModelCaller struct {
	Namespace, ServiceAccount string
}

// Subject is the "sub" claim of the caller's token.
func (c ModelCaller) Subject() string {
	return fmt.Sprintf("system:serviceaccount:%s:%s", c.Namespace, c.ServiceAccount)
}

// Gateway configures the data plane. Every method is idempotent.
type Gateway interface {
	// Name of the implementation.
	Name() string
	// EnsurePlatform keeps the gateway itself in place: its listener for the
	// sandboxes and the verification of their tokens. Requests without a
	// valid token never get past it.
	EnsurePlatform(ctx context.Context, issuer TokenIssuer) error
	// EnsureConnector serves a connector: a route to the external service,
	// with the connector's credential added on the way out and every call
	// sent to the decision service first. It returns NotSupportedError or
	// InvalidError for connectors it cannot serve.
	EnsureConnector(ctx context.Context, connector *atalayav1.Connector) (Status, error)
	// EnsureModelProvider serves a model provider to the given agents, and
	// to nobody else, with the provider's key added on the way out.
	EnsureModelProvider(ctx context.Context, provider *atalayav1.ModelProvider, callers []ModelCaller) (Status, error)
}

// ConnectorPath is where agents reach a connector under the gateway's address.
func ConnectorPath(name string) string { return "/connectors/" + name }

// ModelProviderPath is where agents reach a model provider: the base URL of
// an OpenAI-style client is this path plus "/v1".
func ModelProviderPath(name string) string { return "/models/" + name }
