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

package fake

import (
	"context"
	"sort"
	"sync"

	"k8s.io/apimachinery/pkg/types"

	"github.com/pabpereza/atalaya/internal/gateway"
)

// Sessions is an in-memory gateway.SessionGateway.
type Sessions struct {
	// Err, when set, is returned by every call.
	Err error

	mu        sync.Mutex
	routes    map[types.NamespacedName]gateway.SessionRoute
	Telemetry string
}

var _ gateway.SessionGateway = (*Sessions)(nil)

func (s *Sessions) EnsureSession(_ context.Context, r gateway.SessionRoute) (gateway.Status, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return gateway.Status{}, s.Err
	}
	if r.Address == "" {
		return gateway.Status{}, &gateway.InvalidError{Problem: "the sandbox has no address yet"}
	}
	if s.routes == nil {
		s.routes = map[types.NamespacedName]gateway.SessionRoute{}
	}
	s.routes[types.NamespacedName{Namespace: r.Namespace, Name: r.Name}] = r
	path := gateway.SessionPath(r.Namespace, r.Name)
	return gateway.Status{Ready: true, Reason: gateway.ReasonProgrammed, Message: "served at " + path, Path: path}, nil
}

func (s *Sessions) RemoveSession(_ context.Context, namespace, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return s.Err
	}
	delete(s.routes, types.NamespacedName{Namespace: namespace, Name: name})
	return nil
}

func (s *Sessions) Sessions(context.Context) ([]types.NamespacedName, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return nil, s.Err
	}
	out := make([]types.NamespacedName, 0, len(s.routes))
	for key := range s.routes {
		out = append(out, key)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].String() < out[j].String() })
	return out, nil
}

func (s *Sessions) EnsureTelemetry(_ context.Context, collector string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return s.Err
	}
	s.Telemetry = collector
	return nil
}

// Route returns the route of a session, if it has one.
func (s *Sessions) Route(namespace, name string) (gateway.SessionRoute, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.routes[types.NamespacedName{Namespace: namespace, Name: name}]
	return r, ok
}
