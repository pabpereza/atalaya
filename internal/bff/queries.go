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
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The predefined queries (docs/bff-api.md). The consoles name one and pass
// a few typed parameters; the PromQL and LogQL below are the only queries
// this service ever sends, and the only thing a parameter can change in
// them is a label value that has been checked to be a DNS label.

// ErrUnknownQuery: the name is not one of the predefined queries.
var ErrUnknownQuery = errors.New("unknown query")

// ErrBadParameter: a parameter is not what the query takes.
type ErrBadParameter struct{ Problem string }

func (e *ErrBadParameter) Error() string { return e.Problem }

// QueryParams are the parameters of a predefined query, validated.
type QueryParams struct {
	Namespace, Agent string
	Range            time.Duration
	Step             time.Duration
	// Now is the end of the period.
	Now time.Time
}

// ranges are the periods the consoles offer, each with the step that gives
// between 24 and 60 points.
var ranges = map[string]struct{ period, step time.Duration }{
	"1h":  {time.Hour, 2 * time.Minute},
	"6h":  {6 * time.Hour, 10 * time.Minute},
	"24h": {24 * time.Hour, 30 * time.Minute},
	"7d":  {7 * 24 * time.Hour, 4 * time.Hour},
}

// dnsLabel is what a namespace and an agent name are (RFC 1123). Nothing
// else is ever placed inside a query.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)

// ParseRange turns the "range" parameter into a period and its step.
func ParseRange(name string) (period, step time.Duration, err error) {
	if name == "" {
		name = "24h"
	}
	r, ok := ranges[name]
	if !ok {
		return 0, 0, &ErrBadParameter{Problem: "range must be one of 1h, 6h, 24h, 7d"}
	}
	return r.period, r.step, nil
}

// ParseQueryParams validates the parameters of a query.
func ParseQueryParams(values url.Values, now time.Time) (QueryParams, error) {
	p := QueryParams{Namespace: values.Get("namespace"), Agent: values.Get("agent"), Now: now}
	if p.Namespace != "" && !dnsLabel.MatchString(p.Namespace) {
		return p, &ErrBadParameter{Problem: "namespace must be a DNS label"}
	}
	if p.Agent != "" && !dnsLabel.MatchString(p.Agent) {
		return p, &ErrBadParameter{Problem: "agent must be a DNS label"}
	}
	var err error
	p.Range, p.Step, err = ParseRange(values.Get("range"))
	return p, err
}

func seconds(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) + "s" }

// promSelector is the label matchers for the platform's own metrics, whose
// labels are "namespace" and "agent".
func (p QueryParams) promSelector(fixed ...string) string {
	parts := append([]string{}, fixed...)
	if p.Namespace != "" {
		parts = append(parts, `namespace="`+p.Namespace+`"`)
	}
	if p.Agent != "" {
		parts = append(parts, `agent="`+p.Agent+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// The log lines of the decision service and the egress proxy are JSON
// (docs/api.md). Loki's parser turns the dots of their keys into
// underscores, and adds "_extracted" to a key that is also a label of the
// stream: "k8s.namespace.name" in a line is the agent's namespace, the label
// of the same name is the platform's.
const (
	logStream        = `{k8s_namespace_name="atalaya-system", k8s_container_name=~"pdp|egress-proxy"}`
	logStreamPDP     = `{k8s_namespace_name="atalaya-system", k8s_container_name="pdp"}`
	logStreamEgress  = `{k8s_namespace_name="atalaya-system", k8s_container_name="egress-proxy"}`
	logNamespaceKey  = "k8s_namespace_name_extracted"
	logAgentKey      = "agent_id"
	logPolicyKey     = "policy_id"
	logHostKey       = "destination_host"
	logPortKey       = "destination_port"
	logDecisionKey   = "decision"
	logReasonKey     = "reason"
	logBytesSent     = "bytes_sent"
	logBytesReceived = "bytes_received"
)

// logFilter is the pipeline that parses the lines and keeps those of the
// given event, and of the namespace and agent asked for.
func (p QueryParams) logFilter(event string, more ...string) string {
	parts := append([]string{`json`, `event="` + event + `"`}, more...)
	if p.Namespace != "" {
		parts = append(parts, logNamespaceKey+`="`+p.Namespace+`"`)
	}
	if p.Agent != "" {
		parts = append(parts, logAgentKey+`="`+p.Agent+`"`)
	}
	return " | " + strings.Join(parts, " | ")
}

// sample is one series of an answer: its labels and its points.
type sample struct {
	Labels map[string]string
	// Points are [unix seconds, value]; an instant answer has one.
	Points [][2]float64
}

// Backends reaches Prometheus and Loki. Both speak the same answer format.
type Backends struct {
	Prometheus, Loki string
	HTTP             *http.Client
	// Network answers the network.* queries; nil: the egress proxy's log and
	// metrics, which is where the standard network provider leaves them.
	Network NetworkSource
	// Geo places the destinations on the map; nil: they carry no location.
	Geo *Geo
}

// ErrBackend: the observability backend did not answer.
type ErrBackend struct {
	Backend string
	Err     error
}

func (e *ErrBackend) Error() string { return e.Backend + " is not reachable: " + e.Err.Error() }
func (e *ErrBackend) Unwrap() error { return e.Err }

func (b *Backends) get(ctx context.Context, backend, base, path string, params url.Values) ([]sample, error) {
	if base == "" {
		return nil, &ErrBackend{Backend: backend, Err: errors.New("not configured")}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+path+"?"+params.Encode(), nil)
	if err != nil {
		return nil, err
	}
	client := b.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, &ErrBackend{Backend: backend, Err: err}
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return nil, &ErrBackend{Backend: backend, Err: err}
	}
	if res.StatusCode != http.StatusOK {
		return nil, &ErrBackend{Backend: backend, Err: fmt.Errorf("HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(body[:min(len(body), 300)])))}
	}
	var answer struct {
		Data struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []any             `json:"value"`
				Values [][]any           `json:"values"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, &ErrBackend{Backend: backend, Err: fmt.Errorf("unexpected answer: %w", err)}
	}
	point := func(pair []any) ([2]float64, bool) {
		if len(pair) != 2 {
			return [2]float64{}, false
		}
		ts, ok := pair[0].(float64)
		if !ok {
			// Loki writes the time of an instant vector as a number too, and
			// of streams as a string; only vectors and matrices are asked for.
			return [2]float64{}, false
		}
		text, _ := pair[1].(string)
		v, err := strconv.ParseFloat(text, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return [2]float64{}, false
		}
		return [2]float64{ts, v}, true
	}
	var out []sample
	for _, r := range answer.Data.Result {
		s := sample{Labels: r.Metric}
		if p, ok := point(r.Value); ok {
			s.Points = append(s.Points, p)
		}
		for _, pair := range r.Values {
			if p, ok := point(pair); ok {
				s.Points = append(s.Points, p)
			}
		}
		out = append(out, s)
	}
	return out, nil
}

func (b *Backends) promInstant(ctx context.Context, query string, at time.Time) ([]sample, error) {
	return b.get(ctx, "Prometheus", b.Prometheus, "/api/v1/query", url.Values{"query": {query}, "time": {strconv.FormatInt(at.Unix(), 10)}})
}

func (b *Backends) promRange(ctx context.Context, query string, p QueryParams) ([]sample, error) {
	return b.get(ctx, "Prometheus", b.Prometheus, "/api/v1/query_range", url.Values{
		"query": {query}, "start": {strconv.FormatInt(p.Now.Add(-p.Range).Unix(), 10)}, "end": {strconv.FormatInt(p.Now.Unix(), 10)}, "step": {seconds(p.Step)}})
}

func (b *Backends) lokiInstant(ctx context.Context, query string, at time.Time) ([]sample, error) {
	return b.get(ctx, "Loki", b.Loki, "/loki/api/v1/query", url.Values{"query": {query}, "time": {strconv.FormatInt(at.UnixNano(), 10)}})
}

func (b *Backends) lokiRange(ctx context.Context, query string, p QueryParams) ([]sample, error) {
	return b.get(ctx, "Loki", b.Loki, "/loki/api/v1/query_range", url.Values{
		"query": {query}, "start": {strconv.FormatInt(p.Now.Add(-p.Range).UnixNano(), 10)}, "end": {strconv.FormatInt(p.Now.UnixNano(), 10)}, "step": {seconds(p.Step)}})
}

// Shapes of the answers (docs/bff-api.md).

type Series struct {
	Name   string       `json:"name"`
	Points [][2]float64 `json:"points"` // [unix milliseconds, value]
}

type TimeSeries struct {
	Series []Series `json:"series"`
}

type BreakdownItem struct {
	Key   string  `json:"key"`
	Value float64 `json:"value"`
}

type Breakdown struct {
	Items []BreakdownItem `json:"items"`
}

type FlowLink struct {
	Namespace   string `json:"namespace"`
	Agent       string `json:"agent"`
	Destination string `json:"destination"`
	Verdict     string `json:"verdict"`
	Connections int64  `json:"connections"`
	Bytes       int64  `json:"bytes,omitempty"`
}

type NetworkFlows struct {
	Links []FlowLink `json:"links"`
}

type Destination struct {
	Host          string   `json:"host"`
	Port          int      `json:"port"`
	Allowed       int64    `json:"allowed"`
	Denied        int64    `json:"denied"`
	BytesSent     int64    `json:"bytesSent"`
	BytesReceived int64    `json:"bytesReceived"`
	Agents        []string `json:"agents"`
	LastSeen      string   `json:"lastSeen"`
	// Geo is where the address the connections went to is, when it is known.
	Geo *GeoPoint `json:"geo,omitempty"`
	// Address the data plane used for the destination; never sent to the consoles.
	Address string `json:"-"`
}

type NetworkDestinations struct {
	// Origin is where the cluster's connections leave from, from configuration.
	Origin *GeoOrigin    `json:"origin,omitempty"`
	Items  []Destination `json:"items"`
}

type AgentUsage struct {
	Namespace    string `json:"namespace"`
	Agent        string `json:"agent"`
	Model        string `json:"model"`
	InputTokens  int64  `json:"inputTokens"`
	OutputTokens int64  `json:"outputTokens"`
	CostEUR      string `json:"costEUR"`
}

type UsageByAgent struct {
	Items []AgentUsage `json:"items"`
}

// series turns the points of a range answer into what the consoles draw.
func series(name string, s sample) Series {
	out := Series{Name: name, Points: [][2]float64{}}
	for _, p := range s.Points {
		out.Points = append(out.Points, [2]float64{p[0] * 1000, math.Round(p[1]*100) / 100})
	}
	return out
}

// spent says whether an agent used any tokens in the period. The counters of agents that no longer
// call models (or no longer exist) stay in Prometheus while the process that counts lives, and would
// otherwise fill the chart and its legend with flat lines.
func spent(s sample) bool {
	for _, p := range s.Points {
		if p[1] > 0 {
			return true
		}
	}
	return false
}

func count(v float64) int64 { return int64(math.Round(v)) }

func last(s sample) float64 {
	if len(s.Points) == 0 {
		return 0
	}
	return s.Points[len(s.Points)-1][1]
}

func verdict(decision string) string {
	if decision == "allow" {
		return "allowed"
	}
	return "denied"
}

// one returns the single series of an answer that aggregates everything, or
// an empty one.
func one(samples []sample) sample {
	if len(samples) == 0 {
		return sample{}
	}
	return samples[0]
}

// Query answers a predefined query. An unknown name is ErrUnknownQuery.
func (b *Backends) Query(ctx context.Context, id string, p QueryParams) (any, error) {
	step, period := seconds(p.Step), seconds(p.Range)
	switch id {
	case "security.decisions.timeseries":
		// Tool calls and connections together. "approval" counts the calls
		// that were held for a person.
		out := TimeSeries{Series: []Series{}}
		for _, decision := range []string{"allow", "deny"} {
			q := fmt.Sprintf(`(sum(increase(atalaya_pdp_decisions_total%[1]s[%[2]s])) or vector(0)) + (sum(increase(atalaya_egress_decisions_total%[1]s[%[2]s])) or vector(0))`,
				p.promSelector(`decision="`+decision+`"`), step)
			samples, err := b.promRange(ctx, q, p)
			if err != nil {
				return nil, err
			}
			out.Series = append(out.Series, series(decision, one(samples)))
		}
		q := fmt.Sprintf(`sum(count_over_time(%s%s [%s]))`, logStreamPDP, p.logFilter("approval-requested"), step)
		samples, err := b.lokiRange(ctx, q, p)
		if err != nil {
			return nil, err
		}
		out.Series = append(out.Series, series("approval", one(samples)))
		return out, nil

	case "security.denials.by-agent":
		totals := map[string]float64{}
		for _, metric := range []string{"atalaya_pdp_decisions_total", "atalaya_egress_decisions_total"} {
			q := fmt.Sprintf(`sum by (namespace, agent) (increase(%s%s[%s]))`, metric, p.promSelector(`decision="deny"`), period)
			samples, err := b.promInstant(ctx, q, p.Now)
			if err != nil {
				return nil, err
			}
			for _, s := range samples {
				if s.Labels["agent"] == "" {
					continue // callers that could not be identified belong to no agent
				}
				totals[s.Labels["namespace"]+"/"+s.Labels["agent"]] += last(s)
			}
		}
		return breakdown(totals), nil

	case "security.denials.by-rule":
		q := fmt.Sprintf(`sum by (%s, %s) (count_over_time(%s%s [%s]))`, logPolicyKey, logReasonKey, logStream, p.logFilter("decision", `decision="deny"`), period)
		samples, err := b.lokiInstant(ctx, q, p.Now)
		if err != nil {
			return nil, err
		}
		totals := map[string]float64{}
		for _, s := range samples {
			key := s.Labels[logPolicyKey]
			if key == "" || strings.HasPrefix(key, "builtin/") {
				// No rule of somebody's matched: the reason says more.
				key = s.Labels[logReasonKey]
			}
			totals[key] += last(s)
		}
		return breakdown(totals), nil

	case "network.connections.timeseries":
		return b.network().Connections(ctx, p)

	case "network.flows":
		return b.network().Flows(ctx, p)

	case "network.destinations":
		out, err := b.network().Destinations(ctx, p)
		if err != nil {
			return nil, err
		}
		b.Geo.locate(&out)
		return out, nil

	case "usage.tokens.timeseries":
		samples, err := b.promRange(ctx, fmt.Sprintf(`sum by (namespace, agent) (increase(atalaya_llm_tokens_total%s[%s]))`, p.promSelector(), step), p)
		if err != nil {
			return nil, err
		}
		out := TimeSeries{Series: []Series{}}
		for _, s := range samples {
			name := s.Labels["namespace"] + "/" + s.Labels["agent"]
			if p.Namespace != "" {
				name = s.Labels["agent"]
			}
			if spent(s) {
				out.Series = append(out.Series, series(name, s))
			}
		}
		sort.Slice(out.Series, func(i, j int) bool { return out.Series[i].Name < out.Series[j].Name })
		return out, nil

	case "usage.by-agent":
		tokens, err := b.promInstant(ctx, fmt.Sprintf(`sum by (namespace, agent, model, direction) (increase(atalaya_llm_tokens_total%s[%s]))`, p.promSelector(), period), p.Now)
		if err != nil {
			return nil, err
		}
		cost, err := b.promInstant(ctx, fmt.Sprintf(`sum by (namespace, agent, model) (increase(atalaya_llm_cost_eur_total%s[%s]))`, p.promSelector(), period), p.Now)
		if err != nil {
			return nil, err
		}
		found := map[string]*AgentUsage{}
		costs := map[string]float64{}
		at := func(labels map[string]string) *AgentUsage {
			key := labels["namespace"] + "|" + labels["agent"] + "|" + labels["model"]
			u := found[key]
			if u == nil {
				u = &AgentUsage{Namespace: labels["namespace"], Agent: labels["agent"], Model: labels["model"]}
				found[key] = u
			}
			return u
		}
		for _, s := range tokens {
			if s.Labels["direction"] == "output" {
				at(s.Labels).OutputTokens += count(last(s))
			} else {
				at(s.Labels).InputTokens += count(last(s))
			}
		}
		for _, s := range cost {
			at(s.Labels)
			costs[s.Labels["namespace"]+"|"+s.Labels["agent"]+"|"+s.Labels["model"]] += last(s)
		}
		out := UsageByAgent{Items: []AgentUsage{}}
		for key, u := range found {
			if u.InputTokens+u.OutputTokens == 0 && costs[key] == 0 {
				continue
			}
			u.CostEUR = strconv.FormatFloat(costs[key], 'f', 2, 64)
			out.Items = append(out.Items, *u)
		}
		sort.Slice(out.Items, func(i, j int) bool {
			a, b := out.Items[i], out.Items[j]
			if a.InputTokens+a.OutputTokens != b.InputTokens+b.OutputTokens {
				return a.InputTokens+a.OutputTokens > b.InputTokens+b.OutputTokens
			}
			return a.Namespace+a.Agent+a.Model < b.Namespace+b.Agent+b.Model
		})
		return out, nil
	}
	return nil, ErrUnknownQuery
}

// flowBytes sums the bytes of the connections that ended in the period, sent
// and received, by the given keys of the proxy's "closed" lines.
func (b *Backends) flowBytes(ctx context.Context, p QueryParams, by []string) (map[string][2]int64, error) {
	out := map[string][2]int64{}
	for i, field := range []string{logBytesSent, logBytesReceived} {
		q := fmt.Sprintf(`sum by (%s) (sum_over_time(%s%s | unwrap %s [%s]))`, strings.Join(by, ", "), logStreamEgress, p.logFilter("closed"), field, seconds(p.Range))
		samples, err := b.lokiInstant(ctx, q, p.Now)
		if err != nil {
			return nil, err
		}
		for _, s := range samples {
			parts := make([]string, 0, len(by))
			for _, key := range by {
				parts = append(parts, s.Labels[key])
			}
			key := strings.Join(parts, "|")
			pair := out[key]
			pair[i] += count(last(s))
			out[key] = pair
		}
	}
	return out, nil
}

func breakdown(totals map[string]float64) Breakdown {
	out := Breakdown{Items: []BreakdownItem{}}
	for key, value := range totals {
		if v := math.Round(value); v > 0 && key != "" {
			out.Items = append(out.Items, BreakdownItem{Key: key, Value: v})
		}
	}
	sort.Slice(out.Items, func(i, j int) bool {
		if out.Items[i].Value != out.Items[j].Value {
			return out.Items[i].Value > out.Items[j].Value
		}
		return out.Items[i].Key < out.Items[j].Key
	})
	return out
}

// QueryIDs are the names of the predefined queries.
var QueryIDs = []string{
	"security.decisions.timeseries", "security.denials.by-agent", "security.denials.by-rule",
	"network.connections.timeseries", "network.flows", "network.destinations",
	"usage.tokens.timeseries", "usage.by-agent",
}
