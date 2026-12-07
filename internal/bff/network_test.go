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
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/geo"
)

var flowNow = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

func flowParams(namespace, agent string) QueryParams {
	return QueryParams{Namespace: namespace, Agent: agent, Range: time.Hour, Step: 2 * time.Minute, Now: flowNow}
}

// sampleFlows is what Hubble reports of two agents with the Cilium network
// provider: allowed connections preceded by their DNS question, a refused
// DNS question, direct attempts dropped on the node, and old traffic.
func sampleFlows() *FlowStore {
	s := &FlowStore{Now: func() time.Time { return flowNow }}
	at := func(minutes int) time.Time { return flowNow.Add(-time.Duration(minutes) * time.Minute) }
	for i := 0; i < 3; i++ {
		s.Observe(FlowRecord{Time: at(10), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowDNS, Host: "docs.nginx.com", Port: 53, Allowed: true})
		s.Observe(FlowRecord{Time: at(10), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowConnection, Host: "docs.nginx.com", Address: "93.184.216.34", Port: 443, Allowed: true})
	}
	s.Observe(FlowRecord{Time: at(5), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowDNS, Host: "pastebin.com", Port: 53, Reason: "dns-refused"})
	s.Observe(FlowRecord{Time: at(4), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowDNS, Host: "pastebin.com", Port: 53, Reason: "dns-refused"})
	s.Observe(FlowRecord{Time: at(3), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowConnection, Host: "1.1.1.1", Address: "1.1.1.1", Port: 443, Reason: "policy-denied"})
	s.Observe(FlowRecord{Time: at(3), Namespace: "team-docs", Agent: "docs-agent", Kind: FlowConnection, Host: "1.1.1.1", Address: "1.1.1.1", Port: 443, Reason: "policy-denied"})
	s.Observe(FlowRecord{Time: at(2), Namespace: "team-docs", Agent: "docs-agent", Kind: FlowConnection, Host: "kubernetes.default.svc", Address: "10.43.0.1", Port: 443, Reason: "policy-denied"})
	// Outside the hour asked for, inside the retention.
	s.Observe(FlowRecord{Time: at(180), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowConnection, Host: "old.example", Address: "93.184.216.99", Port: 443, Allowed: true})
	// Dropped: older than the retention, or without the fields that identify it.
	s.Observe(FlowRecord{Time: flowNow.Add(-8 * 24 * time.Hour), Namespace: "team-sre", Agent: "sre-agent", Kind: FlowConnection, Host: "ancient.example", Port: 443, Allowed: true})
	s.Observe(FlowRecord{Time: at(1), Namespace: "team-sre", Kind: FlowConnection, Host: "no-agent.example", Port: 443})
	return s
}

func TestFlowStoreAnswersTheNetworkQueries(t *testing.T) {
	b := &Backends{Network: sampleFlows()}
	ctx := context.Background()

	// The Sankey: connections and refused DNS questions, per agent, destination and verdict.
	got, err := b.Query(ctx, "network.flows", flowParams("", ""))
	if err != nil {
		t.Fatal(err)
	}
	want := []FlowLink{
		{Namespace: "team-sre", Agent: "sre-agent", Destination: "docs.nginx.com", Verdict: "allowed", Connections: 3},
		{Namespace: "team-sre", Agent: "sre-agent", Destination: "pastebin.com", Verdict: "denied", Connections: 2},
		{Namespace: "team-docs", Agent: "docs-agent", Destination: "1.1.1.1", Verdict: "denied", Connections: 1},
		{Namespace: "team-docs", Agent: "docs-agent", Destination: "kubernetes.default.svc", Verdict: "denied", Connections: 1},
		{Namespace: "team-sre", Agent: "sre-agent", Destination: "1.1.1.1", Verdict: "denied", Connections: 1},
	}
	links := got.(NetworkFlows).Links
	if len(links) != len(want) {
		t.Fatalf("links: %+v", links)
	}
	for i := range want {
		if links[i] != want[i] {
			t.Errorf("link %d: %+v, want %+v", i, links[i], want[i])
		}
	}

	// Narrowed to a namespace and an agent.
	got, _ = b.Query(ctx, "network.flows", flowParams("team-docs", "docs-agent"))
	if links := got.(NetworkFlows).Links; len(links) != 2 || links[0].Agent != "docs-agent" {
		t.Fatalf("narrowed links: %+v", links)
	}
	got, _ = b.Query(ctx, "network.flows", flowParams("team-sre", "docs-agent"))
	if links := got.(NetworkFlows).Links; links == nil || len(links) != 0 {
		t.Fatalf("an empty period is an empty list: %#v", links)
	}

	// The time series: both series, every interval, zeros included.
	got, _ = b.Query(ctx, "network.connections.timeseries", flowParams("", ""))
	series := got.(TimeSeries).Series
	if len(series) != 2 || series[0].Name != "allowed" || series[1].Name != "denied" || len(series[0].Points) != 30 {
		t.Fatalf("series: %+v", series)
	}
	sum := func(s Series) (total float64) {
		for _, p := range s.Points {
			total += p[1]
		}
		return
	}
	if sum(series[0]) != 3 || sum(series[1]) != 5 {
		t.Fatalf("totals: allowed %v, denied %v", sum(series[0]), sum(series[1]))
	}
	if last := series[0].Points[29][0]; last != float64(flowNow.UnixMilli()) {
		t.Fatalf("the last point is at %v, want the end of the period", last)
	}
	// The three allowed connections were ten minutes ago: in the interval that ends eight minutes ago.
	if p := series[0].Points[25]; p[0] != float64(flowNow.Add(-8*time.Minute).UnixMilli()) || p[1] != 3 {
		t.Fatalf("point of the allowed connections: %v", p)
	}

	// The destinations: one row per host and port; DNS questions on their own row.
	got, _ = b.Query(ctx, "network.destinations", flowParams("", ""))
	items := got.(NetworkDestinations).Items
	find := func(host string, port int) Destination {
		for _, d := range items {
			if d.Host == host && d.Port == port {
				return d
			}
		}
		t.Fatalf("no row for %s:%d in %+v", host, port, items)
		return Destination{}
	}
	if len(items) != 5 {
		t.Fatalf("rows: %+v", items)
	}
	if d := find("docs.nginx.com", 443); d.Allowed != 3 || d.Denied != 0 || d.Address != "93.184.216.34" || d.LastSeen != "2026-12-01T09:50:00Z" || len(d.Agents) != 1 {
		t.Errorf("docs.nginx.com:443: %+v", d)
	}
	if d := find("docs.nginx.com", 53); d.Allowed != 3 {
		t.Errorf("docs.nginx.com:53: %+v", d)
	}
	if d := find("pastebin.com", 53); d.Denied != 2 || d.Allowed != 0 || d.Address != "" || d.LastSeen != "2026-12-01T09:56:00Z" {
		t.Errorf("pastebin.com:53: %+v", d)
	}
	if d := find("1.1.1.1", 443); d.Denied != 2 || len(d.Agents) != 2 || d.Agents[0] != "docs-agent" || d.Agents[1] != "sre-agent" {
		t.Errorf("1.1.1.1:443: %+v", d)
	}
	// No location and no origin unless configured, and the address never leaves the BFF.
	raw, _ := json.Marshal(got)
	for _, forbidden := range []string{"geo", "origin", "ddress", "93.184.216.34"} {
		if strings.Contains(string(raw), forbidden) {
			t.Errorf("the answer carries %q without a geolocation database: %s", forbidden, raw)
		}
	}
}

func TestFlowStoreIsBounded(t *testing.T) {
	s := &FlowStore{Now: func() time.Time { return flowNow }, MaxPerBucket: 10, MaxEntries: 25}
	// A port scan: one minute, a thousand destinations.
	for port := 1; port <= 1000; port++ {
		s.Observe(FlowRecord{Time: flowNow, Namespace: "ns", Agent: "a", Kind: FlowConnection, Host: "10.0.0.9", Address: "10.0.0.9", Port: port})
	}
	if s.entries > 11 {
		t.Fatalf("%d entries kept for one minute, limit 10 and the rest together", s.entries)
	}
	got, _ := s.Flows(context.Background(), flowParams("", ""))
	total := int64(0)
	for _, l := range got.Links {
		total += l.Connections
	}
	if total != 1000 {
		t.Fatalf("%d attempts counted, want every one of the 1000", total)
	}
	// Many minutes: the oldest go first.
	for m := 1; m <= 30; m++ {
		s.Observe(FlowRecord{Time: flowNow.Add(-time.Duration(m) * time.Minute), Namespace: "ns", Agent: "a", Kind: FlowConnection, Host: "h.example", Port: 443, Allowed: true})
	}
	if s.entries > 25 {
		t.Fatalf("%d entries kept, limit 25", s.entries)
	}
	// What is older than the retention is forgotten when time passes.
	later := flowNow.Add(8 * 24 * time.Hour)
	s.Now = func() time.Time { return later }
	s.Observe(FlowRecord{Time: later, Namespace: "ns", Agent: "a", Kind: FlowConnection, Host: "h.example", Port: 443, Allowed: true})
	if len(s.buckets) != 1 || s.entries != 1 {
		t.Fatalf("after the retention: %d intervals, %d entries", len(s.buckets), s.entries)
	}
}

// places is a geolocation database with two addresses.
type places map[string]geo.Location

func (p places) Locate(addr netip.Addr) (geo.Location, bool) {
	if !geo.Public(addr) {
		return geo.Location{}, false
	}
	l, ok := p[addr.String()]
	return l, ok
}

func TestDestinationsAreLocatedWhenThereIsADatabase(t *testing.T) {
	origin, err := ParseGeoOrigin("40.42, -3.70, lab (Madrid)")
	if err != nil {
		t.Fatal(err)
	}
	b := &Backends{Network: sampleFlows(), Geo: &Geo{Origin: origin, Locator: places{
		"93.184.216.34": {Latitude: 37.774929, Longitude: -122.419416, Country: "US", City: "San Francisco"},
		"1.1.1.1":       {Latitude: -33.86, Longitude: 151.2, Country: "AU"},
		"10.43.0.1":     {Latitude: 1, Longitude: 1}, // never asked: not a public address
	}}}
	got, err := b.Query(context.Background(), "network.destinations", flowParams("", ""))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	var answer struct {
		Origin *GeoOrigin `json:"origin"`
		Items  []struct {
			Host string    `json:"host"`
			Port int       `json:"port"`
			Geo  *GeoPoint `json:"geo"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Origin == nil || answer.Origin.Latitude != 40.42 || answer.Origin.Longitude != -3.70 || answer.Origin.Label != "lab (Madrid)" {
		t.Fatalf("origin: %+v", answer.Origin)
	}
	located := map[string]*GeoPoint{}
	for _, item := range answer.Items {
		located[item.Host+"/"+string(rune('0'+item.Port%10))] = item.Geo
	}
	if g := located["docs.nginx.com/3"]; g == nil || g.Latitude != 37.7749 || g.Longitude != -122.4194 || g.Country != "US" || g.City != "San Francisco" {
		t.Errorf("docs.nginx.com:443: %+v", g)
	}
	// Asked for by address: the host is the address.
	if g := located["1.1.1.1/3"]; g == nil || g.Country != "AU" || g.City != "" {
		t.Errorf("1.1.1.1:443: %+v", g)
	}
	// A refused DNS question was never resolved; an address of the cluster is nowhere.
	if located["pastebin.com/3"] != nil || located["kubernetes.default.svc/3"] != nil {
		t.Errorf("located what has no place: %s", raw)
	}
	if strings.Contains(string(raw), `"city":""`) || strings.Contains(string(raw), "ddress") {
		t.Errorf("answer: %s", raw)
	}

	// An origin alone: arcs cannot be drawn, but it is sent.
	b.Geo = &Geo{Origin: origin}
	got, _ = b.Query(context.Background(), "network.destinations", flowParams("", ""))
	if d := got.(NetworkDestinations); d.Origin == nil || d.Items[0].Geo != nil {
		t.Errorf("origin without a database: %+v", d)
	}
}

func TestParseGeoOrigin(t *testing.T) {
	if o, err := ParseGeoOrigin(""); o != nil || err != nil {
		t.Fatalf("empty: %v %v", o, err)
	}
	if o, err := ParseGeoOrigin("40.42,-3.7"); err != nil || o.Label != "" || o.Longitude != -3.7 {
		t.Fatalf("without a label: %+v %v", o, err)
	}
	if o, err := ParseGeoOrigin("40.42,-3.7,Madrid, ES"); err != nil || o.Label != "Madrid, ES" {
		t.Fatalf("label with a comma: %+v %v", o, err)
	}
	for _, bad := range []string{"40.42", "north,west", "91,0", "0,181", "NaN,0"} {
		if _, err := ParseGeoOrigin(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// With the egress proxy as the source, the address is the one the proxy
// logged, and it is only asked for when there is a database to look it up in.
func TestProxyDestinationsAskForAddressesOnlyForTheMap(t *testing.T) {
	var queries []string
	loki := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		queries = append(queries, q)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(q, "destination_address"):
			_, _ = w.Write([]byte(`{"data":{"resultType":"vector","result":[
			  {"metric":{"destination_host":"docs.nginx.com","destination_port":"443","destination_address":"93.184.216.34"},"value":[1796119200,"5"]},
			  {"metric":{"destination_host":"docs.nginx.com","destination_port":"443","destination_address":"93.184.216.35"},"value":[1796119200,"1"]}]}}`))
		case strings.HasSuffix(r.URL.Path, "query_range"):
			_, _ = w.Write([]byte(`{"data":{"resultType":"matrix","result":[
			  {"metric":{"destination_host":"docs.nginx.com","destination_port":"443","decision":"allow","agent_id":"sre-agent"},"values":[[1796119200,"6"]]},
			  {"metric":{"destination_host":"pastebin.com","destination_port":"443","decision":"deny","agent_id":"sre-agent"},"values":[[1796119200,"2"]]}]}}`))
		default:
			_, _ = w.Write([]byte(`{"data":{"resultType":"vector","result":[]}}`))
		}
	}))
	defer loki.Close()
	b := &Backends{Loki: loki.URL, HTTP: loki.Client()}
	p := flowParams("", "")

	got, err := b.Query(context.Background(), "network.destinations", p)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range queries {
		if strings.Contains(q, "destination_address") {
			t.Fatalf("addresses asked for without a database: %s", q)
		}
	}
	if items := got.(NetworkDestinations).Items; len(items) != 2 || items[0].Geo != nil || got.(NetworkDestinations).Origin != nil {
		t.Fatalf("without a database: %+v", got)
	}

	b.Geo = &Geo{Locator: places{"93.184.216.34": {Latitude: 37.77, Longitude: -122.42, Country: "US"}}}
	got, err = b.Query(context.Background(), "network.destinations", p)
	if err != nil {
		t.Fatal(err)
	}
	items := got.(NetworkDestinations).Items
	if items[0].Host != "docs.nginx.com" || items[0].Geo == nil || items[0].Geo.Country != "US" {
		t.Fatalf("allowed host: %+v", items[0])
	}
	if items[1].Host != "pastebin.com" || items[1].Geo != nil {
		t.Fatalf("a refused host was located (it must never be resolved): %+v", items[1])
	}
}

func sandboxSession(namespace, name, agent, sandbox string, phase atalayav1.SessionPhase, age time.Duration) *atalayav1.AgentSession {
	return &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, CreationTimestamp: metav1.NewTime(flowNow.Add(-age))},
		Spec:       atalayav1.AgentSessionSpec{Agent: agent},
		Status:     atalayav1.AgentSessionStatus{Phase: phase, Sandbox: sandbox},
	}
}

func TestSessionOfAPod(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = atalayav1.AddToScheme(scheme)
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		sandboxSession("team-sre", "s-old", "sre-agent", "sbx-1", atalayav1.SessionCompleted, time.Hour),
		sandboxSession("team-sre", "s-new", "sre-agent", "sbx-1", atalayav1.SessionWorking, time.Minute),
		sandboxSession("team-sre", "s-2", "sre-agent", "sbx-2", atalayav1.SessionWorking, time.Minute),
		sandboxSession("team-docs", "d-1", "docs-agent", "sbx-1", atalayav1.SessionWorking, time.Minute),
		sandboxSession("team-docs", "d-2", "docs-agent", "", atalayav1.SessionPending, time.Minute),
	).Build()
	now := flowNow
	r := &SessionResolver{Reader: reader, Now: func() time.Time { return now }}
	ctx := context.Background()
	for _, c := range []struct{ ns, pod, want string }{
		{"team-sre", "sbx-1", "s-new"}, {"team-sre", "sbx-2", "s-2"}, {"team-docs", "sbx-1", "d-1"},
		{"team-sre", "warm-sandbox", ""}, {"other", "sbx-1", ""}, {"", "sbx-1", ""}, {"team-sre", "", ""},
	} {
		if got := r.Resolve(ctx, c.ns, c.pod); got != c.want {
			t.Errorf("%s/%s: %q, want %q", c.ns, c.pod, got, c.want)
		}
	}
	// A session that starts later is found once the short memory expires.
	_ = reader.Create(ctx, sandboxSession("team-sre", "s-3", "sre-agent", "sbx-3", atalayav1.SessionWorking, 0))
	if got := r.Resolve(ctx, "team-sre", "sbx-3"); got != "" {
		t.Errorf("within the TTL the list is not read again: %q", got)
	}
	now = now.Add(6 * time.Second)
	if got := r.Resolve(ctx, "team-sre", "sbx-3"); got != "s-3" {
		t.Errorf("after the TTL: %q", got)
	}
	if got := (*SessionResolver)(nil).Resolve(ctx, "team-sre", "sbx-1"); got != "" {
		t.Errorf("nil resolver: %q", got)
	}
}

func approval(namespace, name, agent string, phase atalayav1.ApprovalPhase, age time.Duration) *atalayav1.ToolApproval {
	return &atalayav1.ToolApproval{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, CreationTimestamp: metav1.NewTime(flowNow.Add(-age))},
		Spec:       atalayav1.ToolApprovalSpec{Session: "s-1", Agent: agent, Connector: "c", Tool: "t"},
		Status:     atalayav1.ToolApprovalStatus{Phase: phase},
	}
}

func TestSessionMetrics(t *testing.T) {
	scheme := runtime.NewScheme()
	_ = atalayav1.AddToScheme(scheme)
	started := sandboxSession("team-sre", "s-1", "sre-agent", "sbx-1", atalayav1.SessionWorking, time.Hour)
	reader := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		started,
		sandboxSession("team-sre", "s-2", "sre-agent", "", atalayav1.SessionPending, 90*time.Second),
		sandboxSession("team-sre", "s-3", "sre-agent", "", "", 300*time.Second), // no status yet
		sandboxSession("team-docs", "d-1", "docs-agent", "sbx-9", atalayav1.SessionCompleted, time.Hour),
		approval("team-sre", "a-1", "sre-agent", atalayav1.ApprovalPhasePending, 20*time.Minute),
		approval("team-sre", "a-2", "sre-agent", "", 5*time.Minute),
		approval("team-sre", "a-3", "sre-agent", atalayav1.ApprovalPhaseApproved, 3*time.Hour), // decided: not waiting
	).Build()
	reg := prometheus.NewRegistry()
	reg.MustRegister(&SessionCollector{Reader: reader, Now: func() time.Time { return flowNow }})
	want := `
# HELP atalaya_approval_wait_seconds How long the oldest tool call of the agent that is held for a person has been waiting. Absent when none is held.
# TYPE atalaya_approval_wait_seconds gauge
atalaya_approval_wait_seconds{agent="sre-agent",namespace="team-sre"} 1200
# HELP atalaya_session_sandbox_wait_seconds How long the oldest session of the agent that has no sandbox ready yet has been waiting for it. Absent when none is waiting.
# TYPE atalaya_session_sandbox_wait_seconds gauge
atalaya_session_sandbox_wait_seconds{agent="sre-agent",namespace="team-sre"} 300
# HELP atalaya_sessions Sessions by namespace, agent and phase.
# TYPE atalaya_sessions gauge
atalaya_sessions{agent="docs-agent",namespace="team-docs",phase="Completed"} 1
atalaya_sessions{agent="sre-agent",namespace="team-sre",phase="Pending"} 2
atalaya_sessions{agent="sre-agent",namespace="team-sre",phase="Working"} 1
`
	if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
		t.Fatal(err)
	}
}
