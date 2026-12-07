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

package audit

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
)

func TestFailedWritesAreCounted(t *testing.T) {
	reg := prometheus.NewRegistry()
	trail := &Memory{}
	sink := Counted(trail, reg, "pdp")
	expect := func(n string) {
		t.Helper()
		want := "# HELP atalaya_audit_write_failures_total Audit events that could not be written to the audit trail. Whatever needed the record was denied.\n" +
			"# TYPE atalaya_audit_write_failures_total counter\natalaya_audit_write_failures_total{source=\"pdp\"} " + n + "\n"
		if err := testutil.GatherAndCompare(reg, strings.NewReader(want)); err != nil {
			t.Fatal(err)
		}
	}
	// Published at zero before anything fails.
	expect("0")
	if err := sink.Record(context.Background(), Event{Kind: KindDecision}); err != nil {
		t.Fatal(err)
	}
	expect("0")
	trail.Err = errors.New("down")
	for i := 0; i < 3; i++ {
		if err := sink.Record(context.Background(), Event{Kind: KindDecision}); err == nil {
			t.Fatal("the failure was swallowed")
		}
	}
	expect("3")
}

// A trail that could not even be opened counts its refusals too.
func TestUnopenedPostgresTrailCountsItsFailures(t *testing.T) {
	t.Setenv(DSNEnvVar, "")
	reg := prometheus.NewRegistry()
	var out bytes.Buffer
	sink, db, err := Open(context.Background(), ModePostgres, "egress-proxy", &out, reg)
	if err == nil || db != nil {
		t.Fatalf("opened without a DSN: %v %v", db, err)
	}
	if sink.Record(context.Background(), Event{Kind: KindDecision, Decision: Allow}) == nil {
		t.Fatal("a record was accepted without a database")
	}
	if got := testutil.ToFloat64(mustCounter(t, reg)); got != 1 {
		t.Fatalf("failures counted: %v", got)
	}
	// The copy for the process's output is still written.
	if !strings.Contains(out.String(), `"event":"decision"`) {
		t.Fatalf("no copy in the output: %q", out.String())
	}
}

func mustCounter(t *testing.T, reg *prometheus.Registry) prometheus.Collector {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "atalaya_audit_write_failures_total" {
			c := prometheus.NewCounter(prometheus.CounterOpts{Name: "copy"})
			c.Add(f.GetMetric()[0].GetCounter().GetValue())
			return c
		}
	}
	t.Fatal("the counter is not registered")
	return nil
}
