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
	"net/http"
	"net/http/httptest"
	"testing"
)

// An agent that used no tokens in the period has no line in the chart, even
// though its counter is still in Prometheus.
func TestTokensOverTimeLeaveOutAgentsThatUsedNone(t *testing.T) {
	prom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":{"resultType":"matrix","result":[
		  {"metric":{"namespace":"team-sre","agent":"sre-agent"},"values":[[1796119200,"0"],[1796119320,"42"]]},
		  {"metric":{"namespace":"ablation-lab","agent":"gone"},"values":[[1796119200,"0"],[1796119320,"0"]]}]}}`))
	}))
	defer prom.Close()
	b := &Backends{Prometheus: prom.URL, HTTP: prom.Client()}

	got, err := b.Query(context.Background(), "usage.tokens.timeseries", flowParams("", ""))
	if err != nil {
		t.Fatal(err)
	}
	s := got.(TimeSeries).Series
	if len(s) != 1 || s[0].Name != "team-sre/sre-agent" {
		t.Fatalf("series: %+v", s)
	}
}
