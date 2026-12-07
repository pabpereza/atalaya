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
	"bytes"
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	dto "github.com/prometheus/client_model/go"
	"github.com/prometheus/common/expfmt"
	"github.com/prometheus/common/model"
	"k8s.io/client-go/kubernetes"
)

// snapshot is one scrape of a metrics endpoint.
type snapshot map[string]*dto.MetricFamily

func parseMetrics(raw []byte) (snapshot, error) {
	parser := expfmt.NewTextParser(model.UTF8Validation)
	families, err := parser.TextToMetricFamilies(bytes.NewReader(raw))
	if err != nil && len(families) == 0 {
		return nil, err
	}
	return families, nil
}

// scrapePod reads /metrics of a pod through the API server's proxy, so that
// the harness needs no network path of its own into the cluster.
func scrapePod(ctx context.Context, cs kubernetes.Interface, namespace, pod, port string) (snapshot, error) {
	raw, err := cs.CoreV1().Pods(namespace).ProxyGet("http", pod, port, "metrics", nil).DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("metrics of %s/%s: %w", namespace, pod, err)
	}
	return parseMetrics(raw)
}

func scrapeAPIServer(ctx context.Context, cs kubernetes.Interface) (snapshot, error) {
	raw, err := cs.Discovery().RESTClient().Get().AbsPath("/metrics").DoRaw(ctx)
	if err != nil {
		return nil, fmt.Errorf("metrics of the API server: %w", err)
	}
	return parseMetrics(raw)
}

func labelsOf(m *dto.Metric) map[string]string {
	out := map[string]string{}
	for _, l := range m.GetLabel() {
		out[l.GetName()] = l.GetValue()
	}
	return out
}

func matches(labels, want map[string]string) bool {
	for k, v := range want {
		if labels[k] != v {
			return false
		}
	}
	return true
}

// value sums a counter or gauge over the series that carry the given labels.
func (s snapshot) value(name string, want map[string]string) float64 {
	family := s[name]
	if family == nil {
		return 0
	}
	total := 0.0
	for _, m := range family.GetMetric() {
		if !matches(labelsOf(m), want) {
			continue
		}
		switch {
		case m.GetCounter() != nil:
			total += m.GetCounter().GetValue()
		case m.GetGauge() != nil:
			total += m.GetGauge().GetValue()
		case m.GetUntyped() != nil:
			total += m.GetUntyped().GetValue()
		}
	}
	return total
}

// byLabel sums a counter per value of one label.
func (s snapshot) byLabel(name, label string, want map[string]string) map[string]float64 {
	out := map[string]float64{}
	family := s[name]
	if family == nil {
		return out
	}
	for _, m := range family.GetMetric() {
		labels := labelsOf(m)
		if matches(labels, want) && m.GetCounter() != nil {
			out[labels[label]] += m.GetCounter().GetValue()
		}
	}
	return out
}

// histogram is a Prometheus histogram summed over some series.
type histogram struct {
	buckets map[float64]float64 // upper bound -> cumulative count
	count   float64
	sum     float64
}

func (s snapshot) histogram(name string, want map[string]string) histogram {
	h := histogram{buckets: map[float64]float64{}}
	family := s[name]
	if family == nil {
		return h
	}
	for _, m := range family.GetMetric() {
		if !matches(labelsOf(m), want) || m.GetHistogram() == nil {
			continue
		}
		h.count += float64(m.GetHistogram().GetSampleCount())
		h.sum += m.GetHistogram().GetSampleSum()
		for _, b := range m.GetHistogram().GetBucket() {
			h.buckets[b.GetUpperBound()] += float64(b.GetCumulativeCount())
		}
	}
	return h
}

// minus is what happened between two scrapes of the same histogram.
func (h histogram) minus(before histogram) histogram {
	out := histogram{buckets: map[float64]float64{}, count: h.count - before.count, sum: h.sum - before.sum}
	for bound, n := range h.buckets {
		out.buckets[bound] = n - before.buckets[bound]
	}
	return out
}

// quantile estimates a quantile as Prometheus' histogram_quantile does: the
// bucket the rank falls in, interpolated linearly. Its resolution is that of
// the buckets, which is why the result names the bucket bounds too.
func (h histogram) quantile(q float64) float64 {
	if h.count <= 0 {
		return math.NaN()
	}
	bounds := make([]float64, 0, len(h.buckets))
	for b := range h.buckets {
		bounds = append(bounds, b)
	}
	sort.Float64s(bounds)
	rank := q * h.count
	lower, below := 0.0, 0.0
	for _, bound := range bounds {
		n := h.buckets[bound]
		if n >= rank {
			if math.IsInf(bound, 1) {
				return lower // beyond the last finite bucket: its bound is all that is known
			}
			if n == below {
				return bound
			}
			return lower + (bound-lower)*(rank-below)/(n-below)
		}
		lower, below = bound, n
	}
	return lower
}

// distribution is how a histogram's change is written to the results.
type distribution struct {
	Count float64 `json:"count"`
	Mean  float64 `json:"mean_s"`
	P50   float64 `json:"p50_s"`
	P95   float64 `json:"p95_s"`
	P99   float64 `json:"p99_s"`
}

func (h histogram) distribution() distribution {
	d := distribution{Count: h.count, P50: clean(h.quantile(0.50)), P95: clean(h.quantile(0.95)), P99: clean(h.quantile(0.99))}
	if h.count > 0 {
		d.Mean = h.sum / h.count
	}
	return d
}

func clean(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

// controllers lists the controllers a controller-runtime process reports on.
func (s snapshot) controllers() []string {
	seen := map[string]bool{}
	if family := s["controller_runtime_reconcile_total"]; family != nil {
		for _, m := range family.GetMetric() {
			seen[labelsOf(m)["controller"]] = true
		}
	}
	out := make([]string, 0, len(seen))
	for c := range seen {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// percentiles of exact samples (nearest rank).
func percentile(sorted []float64, q float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Ceil(q*float64(len(sorted)))) - 1
	if i < 0 {
		i = 0
	}
	return sorted[i]
}

// verbOrder keeps the API server's verbs in a stable, readable order.
func verbOrder(verbs map[string]float64) []string {
	out := make([]string, 0, len(verbs))
	for v := range verbs {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToUpper(out[i]) < strings.ToUpper(out[j]) })
	return out
}
