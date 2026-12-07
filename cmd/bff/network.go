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

package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/pabpereza/atalaya/internal/bff"
	"github.com/pabpereza/atalaya/internal/geo"
	"github.com/pabpereza/atalaya/internal/network/cilium/hubble"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// networkOptions are the flags that say where the Network view's data is.
type networkOptions struct {
	Source                                      string
	HubbleRelay, HubbleCAFile, HubbleServerName string
	GeoDatabase, GeoOrigin                      string
	// PlatformNamespace and DNSNamespace are not egress: what a sandbox may
	// send to the gateways and to the cluster DNS is not reported.
	PlatformNamespace, DNSNamespace string
}

// flowMetrics are what the BFF publishes about the flows it reads, so that
// the alerts on egress denials work with either network provider.
type flowMetrics struct {
	Flows     *prometheus.CounterVec
	Lost      prometheus.Counter
	Connected prometheus.Gauge
}

func newFlowMetrics(reg prometheus.Registerer) *flowMetrics {
	m := &flowMetrics{
		Flows: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_network_flows_total", Help: "Connection attempts and DNS queries of the sandboxes, as the network itself reports them (Hubble).",
		}, []string{"namespace", "agent", "kind", "decision"}),
		Lost: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "atalaya_network_flows_lost_total", Help: "Flows Hubble dropped from its buffers before the BFF read them.",
		}),
		Connected: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "atalaya_network_source_connected", Help: "1 while the stream of flows from Hubble Relay is open.",
		}),
	}
	reg.MustRegister(m.Flows, m.Lost, m.Connected)
	return m
}

// flowRecord carries a record of Hubble to what the BFF keeps, with the
// session its pod runs.
func flowRecord(ctx context.Context, r hubble.Record, sessions *bff.SessionResolver) bff.FlowRecord {
	kind := bff.FlowConnection
	if r.Kind == hubble.KindDNS {
		kind = bff.FlowDNS
	}
	return bff.FlowRecord{
		Time: r.Time, Namespace: r.Namespace, Agent: r.Agent, Pod: r.Pod, Session: sessions.Resolve(ctx, r.Namespace, r.Pod),
		Kind: kind, Host: r.Host, Address: r.Address, Port: r.Port, Allowed: r.Allowed, Reason: r.Reason,
	}
}

// logFlow writes a record with the fields the egress proxy uses for its
// decisions (docs/api.md), so that both providers leave the same kind of
// line for whoever collects the output.
func logFlow(log *slog.Logger, r bff.FlowRecord, protocol string) {
	level, decision := slog.LevelInfo, "allow"
	if !r.Allowed {
		level, decision = slog.LevelWarn, "deny"
	}
	log.LogAttrs(context.Background(), level, "network flow",
		slog.String("event", "flow"), slog.String("network.source", bff.NetworkSourceHubble), slog.String("network.kind", r.Kind),
		slog.String(telemetry.AttrSessionID, r.Session), slog.String(telemetry.AttrAgentID, r.Agent),
		slog.String(telemetry.AttrNamespace, r.Namespace), slog.String(telemetry.AttrPod, r.Pod),
		slog.String("destination.host", r.Host), slog.String("destination.address", r.Address), slog.Int("destination.port", r.Port),
		slog.String("network.protocol", protocol), slog.String(telemetry.AttrDecision, decision), slog.String("reason", r.Reason),
		slog.Time("flow.time", r.Time))
}

// setupNetwork builds what answers the network.* queries and places their
// destinations, from the flags. With the Hubble source it also starts
// following the flows, until the context ends.
func setupNetwork(ctx context.Context, o networkOptions, sessions *bff.SessionResolver, reg prometheus.Registerer, log *slog.Logger) (bff.NetworkSource, *bff.Geo, error) {
	var source bff.NetworkSource
	switch o.Source {
	case "", bff.NetworkSourceProxy:
		// nil: the egress proxy's log and metrics.
	case bff.NetworkSourceHubble:
		store := &bff.FlowStore{}
		metrics := newFlowMetrics(reg)
		client, err := hubble.New(hubble.Options{
			Address: o.HubbleRelay, CAFile: o.HubbleCAFile, ServerName: o.HubbleServerName, Log: log,
			Classifier: hubble.Classifier{IgnoreNamespaces: []string{o.PlatformNamespace, o.DNSNamespace}},
			Lost:       func(n uint64) { metrics.Lost.Add(float64(n)) },
			Connected: func(up bool) {
				if up {
					metrics.Connected.Set(1)
				} else {
					metrics.Connected.Set(0)
				}
			},
		})
		if err != nil {
			return nil, nil, err
		}
		go func() {
			err := client.Run(ctx, func(r hubble.Record) {
				record := flowRecord(ctx, r, sessions)
				store.Observe(record)
				decision := "deny"
				if record.Allowed {
					decision = "allow"
				}
				metrics.Flows.WithLabelValues(record.Namespace, record.Agent, record.Kind, decision).Inc()
				logFlow(log, record, r.Protocol)
			})
			if err != nil && ctx.Err() == nil {
				// Not fatal: the rest of the console works without the Network view.
				log.Error("hubble: the Network view has no source", "error", err.Error())
			}
		}()
		source = store
		log.Info("network view: reading Hubble's flows; their history starts now and lives in memory", "relay", o.HubbleRelay)
	default:
		return nil, nil, fmt.Errorf("unknown network source %q (want %q or %q)", o.Source, bff.NetworkSourceProxy, bff.NetworkSourceHubble)
	}

	origin, err := bff.ParseGeoOrigin(o.GeoOrigin)
	if err != nil {
		return nil, nil, err
	}
	var places *bff.Geo
	if origin != nil || o.GeoDatabase != "" {
		places = &bff.Geo{Origin: origin}
	}
	if o.GeoDatabase != "" {
		db, err := geo.Open(o.GeoDatabase)
		if err != nil {
			// The map is an extra: without its database the view shows the
			// rest, as it does when none is configured.
			log.Error("geolocation database not usable: destinations will carry no location", "path", o.GeoDatabase, "error", err.Error())
		} else {
			places.Locator = db
			log.Info("geolocation database loaded", "path", o.GeoDatabase, "type", db.Type, "build_epoch", db.Build)
		}
	}
	return source, places, nil
}
