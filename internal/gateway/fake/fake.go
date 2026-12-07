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

// Package fake is an in-memory Gateway for tests.
package fake

import (
	"context"
	"sync"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
)

// Gateway records what it was asked to serve.
type Gateway struct {
	// Err, when set, is returned by every Ensure call.
	Err error
	// Pending makes Ensure calls report that the gateway has not accepted
	// the configuration yet.
	Pending bool

	mu         sync.Mutex
	Platform   []gateway.TokenIssuer
	Connectors map[string]atalayav1.ConnectorSpec
	Providers  map[string][]gateway.ModelCaller
}

var _ gateway.Gateway = (*Gateway)(nil)

func (g *Gateway) Name() string { return "fake" }

func (g *Gateway) EnsurePlatform(_ context.Context, issuer gateway.TokenIssuer) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Err != nil {
		return g.Err
	}
	g.Platform = append(g.Platform, issuer)
	return nil
}

func (g *Gateway) status(path string) gateway.Status {
	if g.Pending {
		return gateway.Status{Reason: gateway.ReasonPending, Message: "waiting for the gateway", Path: path}
	}
	return gateway.Status{Ready: true, Reason: gateway.ReasonProgrammed, Message: "served at " + path, Path: path}
}

func (g *Gateway) EnsureConnector(_ context.Context, c *atalayav1.Connector) (gateway.Status, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Err != nil {
		return gateway.Status{}, g.Err
	}
	if c.Spec.Type != atalayav1.ConnectorMCP {
		return gateway.Status{}, &gateway.NotSupportedError{What: "connector type " + string(c.Spec.Type)}
	}
	if g.Connectors == nil {
		g.Connectors = map[string]atalayav1.ConnectorSpec{}
	}
	g.Connectors[c.Name] = c.Spec
	return g.status(gateway.ConnectorPath(c.Name)), nil
}

func (g *Gateway) EnsureModelProvider(_ context.Context, p *atalayav1.ModelProvider, callers []gateway.ModelCaller) (gateway.Status, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Err != nil {
		return gateway.Status{}, g.Err
	}
	if g.Providers == nil {
		g.Providers = map[string][]gateway.ModelCaller{}
	}
	g.Providers[p.Name] = append([]gateway.ModelCaller(nil), callers...)
	return g.status(gateway.ModelProviderPath(p.Name)), nil
}
