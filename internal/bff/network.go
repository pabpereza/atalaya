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
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// NetworkSource answers the network.* queries (docs/bff-api.md). Where the
// record of the sandboxes' connections is depends on the network provider:
// the egress proxy's log with the standard one, Hubble's flows
// with Cilium's. The answers have the same shape either way.
type NetworkSource interface {
	// Connections per interval, series "allowed" and "denied".
	Connections(ctx context.Context, p QueryParams) (TimeSeries, error)
	// Flows are the connections per agent, destination and verdict.
	Flows(ctx context.Context, p QueryParams) (NetworkFlows, error)
	// Destinations is one row per destination host and port.
	Destinations(ctx context.Context, p QueryParams) (NetworkDestinations, error)
}

// Names of the network sources, as the BFF's flag takes them.
const (
	NetworkSourceProxy  = "proxy"
	NetworkSourceHubble = "hubble"
)

func (b *Backends) network() NetworkSource {
	if b.Network != nil {
		return b.Network
	}
	return proxyLog{b}
}

// logAddressKey is the address the proxy resolved an allowed host to.
const logAddressKey = "destination_address"

// proxyLog reads the egress proxy's record: its counter in Prometheus and
// its "decision" and "closed" lines in Loki.
type proxyLog struct{ b *Backends }

func (s proxyLog) Connections(ctx context.Context, p QueryParams) (TimeSeries, error) {
	out := TimeSeries{Series: []Series{}}
	for _, decision := range []string{"allow", "deny"} {
		q := fmt.Sprintf(`sum(increase(atalaya_egress_decisions_total%s[%s])) or vector(0)`, p.promSelector(`decision="`+decision+`"`), seconds(p.Step))
		samples, err := s.b.promRange(ctx, q, p)
		if err != nil {
			return out, err
		}
		out.Series = append(out.Series, series(verdict(decision), one(samples)))
	}
	return out, nil
}

func (s proxyLog) Flows(ctx context.Context, p QueryParams) (NetworkFlows, error) {
	b, period := s.b, seconds(p.Range)
	out := NetworkFlows{Links: []FlowLink{}}
	by := strings.Join([]string{logNamespaceKey, logAgentKey, logHostKey, logDecisionKey}, ", ")
	samples, err := b.lokiInstant(ctx, fmt.Sprintf(`sum by (%s) (count_over_time(%s%s [%s]))`, by, logStreamEgress, p.logFilter("decision"), period), p.Now)
	if err != nil {
		return out, err
	}
	bytes, err := b.flowBytes(ctx, p, []string{logNamespaceKey, logAgentKey, logHostKey})
	if err != nil {
		return out, err
	}
	for _, s := range samples {
		link := FlowLink{Namespace: s.Labels[logNamespaceKey], Agent: s.Labels[logAgentKey], Destination: s.Labels[logHostKey], Verdict: verdict(s.Labels[logDecisionKey]), Connections: count(last(s))}
		if link.Agent == "" || link.Destination == "" || link.Connections == 0 {
			continue
		}
		if link.Verdict == "allowed" {
			b := bytes[link.Namespace+"|"+link.Agent+"|"+link.Destination]
			link.Bytes = b[0] + b[1]
		}
		out.Links = append(out.Links, link)
	}
	sortLinks(out.Links)
	return out, nil
}

func sortLinks(links []FlowLink) {
	sort.Slice(links, func(i, j int) bool {
		a, b := links[i], links[j]
		if a.Connections != b.Connections {
			return a.Connections > b.Connections
		}
		return a.Namespace+a.Agent+a.Destination+a.Verdict < b.Namespace+b.Agent+b.Destination+b.Verdict
	})
}

func sortDestinations(items []Destination) {
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i], items[j]
		if a.Allowed+a.Denied != b.Allowed+b.Denied {
			return a.Allowed+a.Denied > b.Allowed+b.Denied
		}
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		return a.Port < b.Port
	})
}

func (s proxyLog) Destinations(ctx context.Context, p QueryParams) (NetworkDestinations, error) {
	b, step := s.b, seconds(p.Step)
	out := NetworkDestinations{Items: []Destination{}}
	by := strings.Join([]string{logHostKey, logPortKey, logDecisionKey, logAgentKey}, ", ")
	// A range answer: the last step in which a destination shows up is when it was last seen.
	samples, err := b.lokiRange(ctx, fmt.Sprintf(`sum by (%s) (count_over_time(%s%s [%s]))`, by, logStreamEgress, p.logFilter("decision"), step), p)
	if err != nil {
		return out, err
	}
	bytes, err := b.flowBytes(ctx, p, []string{logHostKey, logPortKey})
	if err != nil {
		return out, err
	}
	// Where each host was, for the map: the address the proxy resolved it to
	// most often. Only asked for when there is a map to draw. The BFF never
	// resolves a name itself: a name an agent chose, looked up from here,
	// would carry data out through DNS (the very channel the proxy closes).
	addresses := map[string]string{}
	if b.Geo != nil && b.Geo.Locator != nil {
		by := strings.Join([]string{logHostKey, logPortKey, logAddressKey}, ", ")
		q := fmt.Sprintf(`sum by (%s) (count_over_time(%s%s [%s]))`, by, logStreamEgress, p.logFilter("decision", logAddressKey+`!=""`), seconds(p.Range))
		found, err := b.lokiInstant(ctx, q, p.Now)
		if err != nil {
			return out, err
		}
		most := map[string]float64{}
		for _, s := range found {
			key := s.Labels[logHostKey] + "|" + s.Labels[logPortKey]
			if n := last(s); n > most[key] || (n == most[key] && s.Labels[logAddressKey] < addresses[key]) {
				most[key], addresses[key] = n, s.Labels[logAddressKey]
			}
		}
	}
	type entry struct {
		Destination
		agents map[string]bool
		seen   float64
	}
	found := map[string]*entry{}
	for _, s := range samples {
		host, portText := s.Labels[logHostKey], s.Labels[logPortKey]
		port, _ := strconv.Atoi(portText)
		if host == "" {
			continue
		}
		e := found[host+"|"+portText]
		if e == nil {
			e = &entry{Destination: Destination{Host: host, Port: port}, agents: map[string]bool{}}
			found[host+"|"+portText] = e
		}
		total := 0.0
		for _, point := range s.Points {
			total += point[1]
			if point[1] > 0 && point[0] > e.seen {
				e.seen = point[0]
			}
		}
		if s.Labels[logDecisionKey] == "allow" {
			e.Allowed += count(total)
		} else {
			e.Denied += count(total)
		}
		if agent := s.Labels[logAgentKey]; agent != "" && total > 0 {
			e.agents[agent] = true
		}
	}
	for key, e := range found {
		if e.Allowed+e.Denied == 0 {
			continue
		}
		e.Agents = []string{}
		for agent := range e.agents {
			e.Agents = append(e.Agents, agent)
		}
		sort.Strings(e.Agents)
		seen := time.Unix(int64(e.seen), 0)
		if seen.After(p.Now) {
			seen = p.Now
		}
		e.LastSeen = seen.UTC().Format(time.RFC3339)
		e.BytesSent, e.BytesReceived = bytes[key][0], bytes[key][1]
		e.Address = addresses[key]
		out.Items = append(out.Items, e.Destination)
	}
	sortDestinations(out.Items)
	return out, nil
}
