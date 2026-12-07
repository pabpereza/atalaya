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

package controller

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/gateway"
)

// SessionRoutes keeps what the gateway serves for the sessions as a whole:
// the telemetry route of the sandboxes, and no route without a live session.
// The session controller removes a session's route when the session ends or
// is deleted; this sweep catches what it missed (a session deleted while the
// operator was down). It runs on the leader, at start and then periodically.
type SessionRoutes struct {
	Reader client.Reader
	Routes gateway.SessionGateway
	// Collector is the OTLP/HTTP collector ("host:port") the sandboxes' spans
	// go to through the gateway; empty: no telemetry route.
	Collector string
	// Interval between sweeps; RetryInterval after a failure.
	Interval, RetryInterval time.Duration
	Log                     logr.Logger
}

func (s *SessionRoutes) NeedLeaderElection() bool { return true }

// Sync does one pass.
func (s *SessionRoutes) Sync(ctx context.Context) error {
	if err := s.Routes.EnsureTelemetry(ctx, s.Collector); err != nil {
		return err
	}
	routed, err := s.Routes.Sessions(ctx)
	if err != nil {
		return err
	}
	for _, key := range routed {
		var session atalayav1.AgentSession
		err := s.Reader.Get(ctx, key, &session)
		switch {
		case apierrors.IsNotFound(err), err == nil && (session.DeletionTimestamp != nil || terminal(session.Status.Phase)):
			if err := s.Routes.RemoveSession(ctx, key.Namespace, key.Name); err != nil {
				return err
			}
			s.Log.Info("removed the route of a session that is gone", "session", key.String())
		case err != nil:
			return err
		}
	}
	return nil
}

func (s *SessionRoutes) Start(ctx context.Context) error {
	interval, retry := s.Interval, s.RetryInterval
	if interval <= 0 {
		interval = 5 * time.Minute
	}
	if retry <= 0 {
		retry = 10 * time.Second
	}
	for {
		wait := interval
		if err := s.Sync(ctx); err != nil {
			s.Log.Error(err, "keeping the session routes")
			wait = retry
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
	}
}
