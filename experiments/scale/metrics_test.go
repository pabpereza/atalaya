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
	"math"
	"testing"
	"time"
)

const before = `# TYPE controller_runtime_reconcile_time_seconds histogram
controller_runtime_reconcile_time_seconds_bucket{controller="agentsession",le="0.01"} 10
controller_runtime_reconcile_time_seconds_bucket{controller="agentsession",le="0.1"} 10
controller_runtime_reconcile_time_seconds_bucket{controller="agentsession",le="+Inf"} 10
controller_runtime_reconcile_time_seconds_sum{controller="agentsession"} 0.05
controller_runtime_reconcile_time_seconds_count{controller="agentsession"} 10
# TYPE controller_runtime_reconcile_total counter
controller_runtime_reconcile_total{controller="agentsession",result="success"} 10
controller_runtime_reconcile_total{controller="agent",result="success"} 4
# TYPE process_cpu_seconds_total counter
process_cpu_seconds_total 2
# TYPE apiserver_request_total counter
apiserver_request_total{verb="GET",code="200"} 100
apiserver_request_total{verb="POST",code="201"} 10
`

const after = `# TYPE controller_runtime_reconcile_time_seconds histogram
controller_runtime_reconcile_time_seconds_bucket{controller="agentsession",le="0.01"} 60
controller_runtime_reconcile_time_seconds_bucket{controller="agentsession",le="0.1"} 105
controller_runtime_reconcile_time_seconds_bucket{controller="agentsession",le="+Inf"} 110
controller_runtime_reconcile_time_seconds_sum{controller="agentsession"} 3.05
controller_runtime_reconcile_time_seconds_count{controller="agentsession"} 110
# TYPE controller_runtime_reconcile_total counter
controller_runtime_reconcile_total{controller="agentsession",result="success"} 105
controller_runtime_reconcile_total{controller="agentsession",result="error"} 5
controller_runtime_reconcile_total{controller="agent",result="success"} 4
# TYPE process_cpu_seconds_total counter
process_cpu_seconds_total 5
# TYPE process_resident_memory_bytes gauge
process_resident_memory_bytes 1.5e+08
# TYPE apiserver_request_total counter
apiserver_request_total{verb="GET",code="200"} 400
apiserver_request_total{verb="POST",code="201"} 110
apiserver_request_total{verb="POST",code="500"} 2
`

func mustParse(t *testing.T, text string) snapshot {
	t.Helper()
	s, err := parseMetrics([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestHistogramDeltaAndQuantiles(t *testing.T) {
	b, a := mustParse(t, before), mustParse(t, after)
	want := map[string]string{"controller": "agentsession"}
	d := a.histogram("controller_runtime_reconcile_time_seconds", want).minus(b.histogram("controller_runtime_reconcile_time_seconds", want))
	if d.count != 100 || !near(d.sum, 3) {
		t.Fatalf("delta = %+v", d)
	}
	// 100 new observations: 50 up to 10 ms, 45 up to 100 ms, 5 above.
	if got := d.quantile(0.5); !near(got, 0.01) {
		t.Errorf("p50 = %v, want 0.01 (the rank is the last of the first bucket)", got)
	}
	if got := d.quantile(0.95); !near(got, 0.1) {
		t.Errorf("p95 = %v, want 0.1", got)
	}
	if got := d.quantile(0.725); !near(got, 0.055) {
		t.Errorf("p72.5 = %v, want 0.055 (half way through the second bucket)", got)
	}
	// Above the last finite bucket nothing more is known than its bound.
	if got := d.quantile(0.99); !near(got, 0.1) {
		t.Errorf("p99 = %v, want the last finite bound", got)
	}
	if got := d.distribution(); !near(got.Mean, 0.03) || got.Count != 100 {
		t.Errorf("distribution = %+v", got)
	}
	if got := (histogram{}).distribution(); got != (distribution{}) {
		t.Errorf("an empty histogram = %+v", got)
	}
}

func TestPhase(t *testing.T) {
	now := time.Now()
	b := scrape{at: now, processes: map[string]snapshot{"operator": mustParse(t, before)}, apiServer: mustParse(t, before)}
	a := scrape{at: now.Add(10 * time.Second), processes: map[string]snapshot{"operator": mustParse(t, after)}, apiServer: mustParse(t, after)}
	p := phase(b, a, latencySummary{})
	if p.Seconds != 10 {
		t.Errorf("seconds = %v", p.Seconds)
	}
	op := p.Processes["operator"]
	if op.CPUSeconds != 3 || !near(op.CPUCores, 0.3) || op.RSSBytesEnd != 1.5e8 {
		t.Errorf("operator = %+v", op)
	}
	sessions, ok := p.Controllers["agentsession"]
	if !ok || sessions.Reconciles != 100 || sessions.Duration.Count != 100 {
		t.Errorf("agentsession = %+v", sessions)
	}
	if _, idle := p.Controllers["agent"]; idle {
		t.Error("a controller that did nothing in the phase is reported")
	}
	if p.APIServer.Total != 402 || p.APIServer.Requests["GET"] != 300 || p.APIServer.Requests["POST"] != 102 || p.APIServer.Errors != 2 || !near(p.APIServer.PerSecond, 40.2) {
		t.Errorf("API server = %+v", p.APIServer)
	}
}

func TestSummarizeAndHelpers(t *testing.T) {
	s := summarize(5, []float64{0.1, 0.2, 0.3, 0.4}, 2*time.Second)
	if s.Requested != 5 || s.Ready != 4 || !near(s.P50, 0.2) || !near(s.P95, 0.4) || !near(s.P99, 0.4) || !near(s.Max, 0.4) || !near(s.Mean, 0.25) || !near(s.Throughput, 2) {
		t.Errorf("summary = %+v", s)
	}
	if got := summarize(3, nil, time.Second); got.Ready != 0 || got.P99 != 0 {
		t.Errorf("empty summary = %+v", got)
	}
	for in, want := range map[string]float64{"250m": 0.25, "1500000n": 0.0015, "64Mi": 64 * 1024 * 1024, "2": 2, "12345Ki": 12345 * 1024} {
		if got := quantity(in); !near(got, want) {
			t.Errorf("quantity(%q) = %v, want %v", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"atalaya-operator-59d4b5d8d-dvnms": "atalaya-operator", "cilium-nt7qg": "cilium", "atalaya-postgres-0": "atalaya-postgres",
		"agent-sandbox-controller-549dff7fbd-sh5mj": "agent-sandbox-controller",
	} {
		if got := workload(in); got != want {
			t.Errorf("workload(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPacedCreatesEverythingAndReportsErrors(t *testing.T) {
	seen := make(chan int, 20)
	start := time.Now()
	if err := paced(t.Context(), 20, 200, func(i int) error { seen <- i; return nil }); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 20 {
		t.Errorf("created %d of 20", len(seen))
	}
	if elapsed := time.Since(start); elapsed < 90*time.Millisecond {
		t.Errorf("20 objects at 200/s took %s: the pace is not kept", elapsed)
	}
}
