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
	"sort"
	"sync"
	"time"
)

// Kinds of flow record.
const (
	FlowConnection = "connection"
	FlowDNS        = "dns"
)

// FlowRecord is one connection attempt or DNS query of a sandbox, as a
// source that watches the network itself reports it (Hubble, with the
// Cilium network provider).
type FlowRecord struct {
	Time time.Time
	// Namespace, Agent and Pod of the sandbox; Session is the AgentSession
	// that pod runs, when there is one (a warm sandbox has none).
	Namespace, Agent, Pod, Session string
	// Kind is FlowConnection or FlowDNS.
	Kind string
	// Host the destination is known by, and the Address the packet went to
	// (empty for a DNS query).
	Host, Address string
	Port          int
	Allowed       bool
	Reason        string
}

// otherHost stands for the destinations of a minute that did not fit.
const otherHost = "(other)"

type flowKey struct {
	namespace, agent, host string
	port                   int
	dns, allowed           bool
}

type flowCount struct {
	n       int64
	last    time.Time
	address string
}

// FlowStore keeps the flow records in memory, counted per minute, and
// answers the network.* queries from them. It is what stands between a
// source with a short memory (Hubble keeps about a minute per node) and
// queries over hours or days.
//
// The history starts when the process does and is lost when it stops: it
// feeds charts, and it is not the audit trail.
type FlowStore struct {
	// Resolution of the counts; zero: one minute.
	Resolution time.Duration
	// Retention of the history; zero: seven days, the longest range of a query.
	Retention time.Duration
	// MaxPerBucket bounds the distinct destinations kept for one interval (a
	// port scan is thousands); the rest are counted together as "(other)".
	// Zero: 2,000.
	MaxPerBucket int
	// MaxEntries bounds the whole store; the oldest intervals go first.
	// Zero: 500,000.
	MaxEntries int
	// Now is replaceable in tests.
	Now func() time.Time

	mu      sync.RWMutex
	buckets map[int64]map[flowKey]*flowCount
	entries int
}

func (s *FlowStore) resolution() time.Duration {
	if s.Resolution > 0 {
		return s.Resolution
	}
	return time.Minute
}

func (s *FlowStore) retention() time.Duration {
	if s.Retention > 0 {
		return s.Retention
	}
	return 7 * 24 * time.Hour
}

func (s *FlowStore) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Observe counts a record.
func (s *FlowStore) Observe(r FlowRecord) {
	if r.Namespace == "" || r.Agent == "" || r.Host == "" {
		return
	}
	now := s.now()
	if r.Time.IsZero() || r.Time.After(now.Add(time.Minute)) {
		r.Time = now
	}
	if now.Sub(r.Time) > s.retention() {
		return
	}
	perBucket, total := s.MaxPerBucket, s.MaxEntries
	if perBucket <= 0 {
		perBucket = 2000
	}
	if total <= 0 {
		total = 500000
	}
	start := r.Time.Truncate(s.resolution()).Unix()
	key := flowKey{namespace: r.Namespace, agent: r.Agent, host: r.Host, port: r.Port, dns: r.Kind == FlowDNS, allowed: r.Allowed}

	s.mu.Lock()
	defer s.mu.Unlock()
	if s.buckets == nil {
		s.buckets = map[int64]map[flowKey]*flowCount{}
	}
	bucket := s.buckets[start]
	if bucket == nil {
		bucket = map[flowKey]*flowCount{}
		s.buckets[start] = bucket
		s.expire(now)
	}
	c := bucket[key]
	if c == nil {
		if len(bucket) >= perBucket {
			key.host, key.port = otherHost, 0
			r.Address = ""
			c = bucket[key]
		}
		if c == nil {
			c = &flowCount{}
			bucket[key] = c
			s.entries++
		}
	}
	c.n++
	if r.Time.After(c.last) {
		c.last = r.Time
		if r.Address != "" {
			c.address = r.Address
		}
	}
	for s.entries > total && len(s.buckets) > 1 {
		s.dropOldest()
	}
}

// expire forgets the intervals older than the retention. Called with the lock held.
func (s *FlowStore) expire(now time.Time) {
	limit := now.Add(-s.retention()).Unix()
	for start, bucket := range s.buckets {
		if start < limit {
			s.entries -= len(bucket)
			delete(s.buckets, start)
		}
	}
}

func (s *FlowStore) dropOldest() {
	oldest, found := int64(0), false
	for start := range s.buckets {
		if !found || start < oldest {
			oldest, found = start, true
		}
	}
	s.entries -= len(s.buckets[oldest])
	delete(s.buckets, oldest)
}

// each visits the counts of the period that the parameters ask for.
func (s *FlowStore) each(p QueryParams, visit func(start int64, k flowKey, c flowCount)) {
	from, to := p.Now.Add(-p.Range).Unix(), p.Now.Unix()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for start, bucket := range s.buckets {
		if start <= from-int64(s.resolution()/time.Second) || start > to {
			continue
		}
		for k, c := range bucket {
			if (p.Namespace != "" && k.namespace != p.Namespace) || (p.Agent != "" && k.agent != p.Agent) {
				continue
			}
			visit(start, k, *c)
		}
	}
}

// attempt tells whether a count is an attempt to connect somewhere: a
// connection, or a DNS question that was refused (no connection follows
// it). A question that was answered is counted by the connection it leads
// to; it has its own row among the destinations, on port 53.
func attempt(k flowKey) bool { return !k.dns || !k.allowed }

func (s *FlowStore) Connections(_ context.Context, p QueryParams) (TimeSeries, error) {
	n := int(p.Range / p.Step)
	if n < 1 {
		n = 1
	}
	from := p.Now.Add(-p.Range).Unix()
	step := int64(p.Step / time.Second)
	counts := map[bool][]float64{true: make([]float64, n), false: make([]float64, n)}
	s.each(p, func(start int64, k flowKey, c flowCount) {
		if !attempt(k) {
			return
		}
		i := int((start - from) / step)
		if start < from {
			i = 0
		}
		if i >= n {
			i = n - 1
		}
		counts[k.allowed][i] += float64(c.n)
	})
	out := TimeSeries{Series: []Series{}}
	for _, allowed := range []bool{true, false} {
		series := Series{Name: map[bool]string{true: "allowed", false: "denied"}[allowed], Points: [][2]float64{}}
		for i, v := range counts[allowed] {
			// Each point carries the end of its interval, as a range query does.
			series.Points = append(series.Points, [2]float64{float64(from+int64(i+1)*step) * 1000, v})
		}
		out.Series = append(out.Series, series)
	}
	return out, nil
}

func (s *FlowStore) Flows(_ context.Context, p QueryParams) (NetworkFlows, error) {
	type key struct {
		namespace, agent, host string
		allowed                bool
	}
	totals := map[key]int64{}
	s.each(p, func(_ int64, k flowKey, c flowCount) {
		if attempt(k) {
			totals[key{k.namespace, k.agent, k.host, k.allowed}] += c.n
		}
	})
	out := NetworkFlows{Links: []FlowLink{}}
	for k, n := range totals {
		out.Links = append(out.Links, FlowLink{Namespace: k.namespace, Agent: k.agent, Destination: k.host,
			Verdict: map[bool]string{true: "allowed", false: "denied"}[k.allowed], Connections: n})
	}
	sortLinks(out.Links)
	return out, nil
}

func (s *FlowStore) Destinations(_ context.Context, p QueryParams) (NetworkDestinations, error) {
	type key struct {
		host string
		port int
	}
	type entry struct {
		Destination
		agents map[string]bool
		seen   time.Time
	}
	found := map[key]*entry{}
	s.each(p, func(_ int64, k flowKey, c flowCount) {
		e := found[key{k.host, k.port}]
		if e == nil {
			e = &entry{Destination: Destination{Host: k.host, Port: k.port}, agents: map[string]bool{}}
			found[key{k.host, k.port}] = e
		}
		if k.allowed {
			e.Allowed += c.n
		} else {
			e.Denied += c.n
		}
		e.agents[k.agent] = true
		if c.last.After(e.seen) {
			e.seen = c.last
			if c.address != "" {
				e.Address = c.address
			}
		}
		if e.Address == "" {
			e.Address = c.address
		}
	})
	out := NetworkDestinations{Items: []Destination{}}
	for _, e := range found {
		e.Agents = []string{}
		for agent := range e.agents {
			e.Agents = append(e.Agents, agent)
		}
		sort.Strings(e.Agents)
		if e.seen.After(p.Now) {
			e.seen = p.Now
		}
		e.LastSeen = e.seen.UTC().Format(time.RFC3339)
		out.Items = append(out.Items, e.Destination)
	}
	sortDestinations(out.Items)
	return out, nil
}
