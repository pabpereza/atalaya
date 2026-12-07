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

package egress

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/pabpereza/atalaya/internal/identity"
)

type staticPolicies struct {
	rules   Rules
	ceiling Ceiling
	err     error
}

func (s staticPolicies) For(context.Context, identity.Caller) (Rules, Ceiling, error) {
	return s.rules, s.ceiling, s.err
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// decisions returns the "decision" log lines written so far.
func (s *syncBuffer) decisions(t *testing.T) []map[string]any {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(s.b.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if m["event"] == "decision" {
			out = append(out, m)
		}
	}
	return out
}

type fixture struct {
	proxy   *Proxy
	server  *httptest.Server
	logs    *syncBuffer
	dialed  []string
	dialMu  sync.Mutex
	client  *http.Client
	resolve map[string][]string
}

// newFixture starts the proxy in front of an upstream test server. Names
// resolve to public addresses of the fixture's table, and the dialer sends
// those to the upstream, so the checks see realistic addresses.
func newFixture(t *testing.T, upstream *httptest.Server) *fixture {
	t.Helper()
	f := &fixture{logs: &syncBuffer{}, resolve: map[string][]string{
		"example.com":      {"93.184.216.34"},
		"es.wikipedia.org": {"208.80.154.224"},
		"rebind.example":   {"127.0.0.1"},
		"mixed.example":    {"93.184.216.34", "10.0.0.5"},
		"metadata.example": {"169.254.169.254"},
	}}
	caller := identity.Caller{Namespace: "team-sre", Pod: "sbx-1", Agent: "sre-agent", Session: "s1"}
	f.proxy = &Proxy{
		Ready:    func() bool { return true },
		Identify: func(context.Context, netip.Addr) (identity.Caller, error) { return caller, nil },
		Policies: staticPolicies{
			rules: Rules{Allow: []Rule{
				{Policy: "AgentPolicy/team-sre/web", Hosts: []string{"example.com", "*.wikipedia.org", "rebind.example", "mixed.example", "metadata.example", "nowhere.example"}, Ports: []int{80, 443}},
			}},
			ceiling: BuildCeiling(nil),
		},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			ips, ok := f.resolve[host]
			if !ok {
				return nil, errors.New("no such host")
			}
			return addrs(ips...), nil
		},
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			f.dialMu.Lock()
			f.dialed = append(f.dialed, address)
			f.dialMu.Unlock()
			if upstream == nil {
				return nil, errors.New("no upstream")
			}
			return (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
		},
		Log:     slog.New(slog.NewJSONHandler(f.logs, nil)),
		Metrics: NewMetrics(prometheus.NewRegistry()),
	}
	f.server = httptest.NewServer(f.proxy)
	t.Cleanup(f.server.Close)
	proxyURL, _ := url.Parse(f.server.URL)
	f.client = &http.Client{Transport: &http.Transport{
		Proxy:           http.ProxyURL(proxyURL),
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // the upstream is a test server
	}}
	return f
}

func (f *fixture) get(t *testing.T, rawURL string) (int, string, string) {
	t.Helper()
	resp, err := f.client.Get(rawURL)
	if err != nil {
		// A refused CONNECT surfaces as a transport error that carries the status.
		return 0, err.Error(), ""
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("X-Atalaya-Egress-Reason")
}

func (f *fixture) lastDecision(t *testing.T) map[string]any {
	t.Helper()
	d := f.logs.decisions(t)
	if len(d) == 0 {
		t.Fatal("no decision was logged")
	}
	return d[len(d)-1]
}

func TestProxyRelaysAllowedHTTPAndHTTPS(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Forwarded-For") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("the proxy leaked caller headers upstream: %v", r.Header)
		}
		io.WriteString(w, "hello from "+r.Host)
	})
	plain := httptest.NewServer(handler)
	defer plain.Close()
	f := newFixture(t, plain)
	status, body, _ := f.get(t, "http://example.com/")
	if status != 200 || body != "hello from example.com" {
		t.Fatalf("plain http: %d %q", status, body)
	}
	if len(f.dialed) != 1 || f.dialed[0] != "93.184.216.34:80" {
		t.Fatalf("dialed %v, want the checked address 93.184.216.34:80", f.dialed)
	}
	d := f.lastDecision(t)
	for key, want := range map[string]any{
		"decision": "allow", "reason": ReasonAllowed, "policy.id": "AgentPolicy/team-sre/web",
		"session.id": "s1", "agent.id": "sre-agent", "k8s.namespace.name": "team-sre", "k8s.pod.name": "sbx-1",
		"destination.host": "example.com", "destination.port": float64(80),
	} {
		if d[key] != want {
			t.Errorf("log field %s = %v, want %v", key, d[key], want)
		}
	}
	if _, ok := d["duration_ms"].(float64); !ok {
		t.Errorf("log has no duration: %v", d)
	}

	secure := httptest.NewTLSServer(handler)
	defer secure.Close()
	f = newFixture(t, secure)
	status, body, _ = f.get(t, "https://es.wikipedia.org/")
	if status != 200 || body != "hello from es.wikipedia.org" {
		t.Fatalf("CONNECT: %d %q", status, body)
	}
	if len(f.dialed) != 1 || f.dialed[0] != "208.80.154.224:443" {
		t.Fatalf("dialed %v, want the checked address", f.dialed)
	}
	if got := testutil.ToFloat64(f.proxy.Metrics.Decisions.WithLabelValues("team-sre", "sre-agent", "allow", ReasonAllowed)); got != 1 {
		t.Errorf("allow counter = %v", got)
	}
}

func TestProxyDeniesAndNeverDials(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a denied request reached the upstream")
	}))
	defer upstream.Close()
	for _, c := range []struct {
		name, url, reason string
	}{
		{"host not in the policies", "http://github.com/", ReasonHostNotAllowed},
		{"host not in the policies, https", "https://github.com/", ReasonHostNotAllowed},
		{"IP literal", "http://1.1.1.1/", ReasonIPLiteral},
		{"IP literal, https", "https://10.96.0.1/", ReasonIPLiteral},
		{"IPv6 literal", "http://[::1]/", ReasonIPLiteral},
		{"decimal IP", "http://2130706433/", ReasonInvalidHost},
		{"single-label name", "http://kubernetes/", ReasonInvalidHost},
		{"port above the ceiling", "http://example.com:22/", ReasonCeilingPort},
		{"port above the ceiling, https", "https://example.com:8443/", ReasonCeilingPort},
		{"allowed name that resolves to loopback", "http://rebind.example/", ReasonDeniedAddress},
		{"allowed name with one internal address", "https://mixed.example/", ReasonDeniedAddress},
		{"allowed name that resolves to cloud metadata", "http://metadata.example/latest/meta-data/", ReasonDeniedAddress},
		{"allowed name that does not resolve", "http://nowhere.example/", ReasonResolveFailed},
	} {
		f := newFixture(t, upstream)
		status, body, header := f.get(t, c.url)
		if strings.HasPrefix(c.url, "http://") {
			if status != http.StatusForbidden || header != c.reason {
				t.Errorf("%s: status %d, reason header %q, body %q", c.name, status, header, body)
			}
		} else if status != 0 || !strings.Contains(body, "Forbidden") {
			t.Errorf("%s: CONNECT was not refused: %d %q", c.name, status, body)
		}
		if len(f.dialed) != 0 {
			t.Errorf("%s: the proxy dialed %v", c.name, f.dialed)
		}
		d := f.lastDecision(t)
		if d["decision"] != "deny" || d["reason"] != c.reason || d["session.id"] != "s1" {
			t.Errorf("%s: logged %v", c.name, d)
		}
		if got := testutil.ToFloat64(f.proxy.Metrics.Decisions.WithLabelValues("team-sre", "sre-agent", "deny", c.reason)); got != 1 {
			t.Errorf("%s: deny counter = %v", c.name, got)
		}
	}
}

func TestProxyFailsClosed(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("a denied request reached the upstream")
	}))
	defer upstream.Close()
	for _, c := range []struct {
		name   string
		break_ func(*Proxy)
		status int
		reason string
	}{
		{"caches not in sync", func(p *Proxy) { p.Ready = func() bool { return false } }, 503, ReasonNotReady},
		{"no readiness check", func(p *Proxy) { p.Ready = nil }, 503, ReasonNotReady},
		{"unknown source", func(p *Proxy) {
			p.Identify = func(context.Context, netip.Addr) (identity.Caller, error) {
				return identity.Caller{}, &identity.Error{Reason: identity.ReasonUnknownCaller, Detail: "0 pods"}
			}
		}, 403, identity.ReasonUnknownCaller},
		{"warm pod that no session claimed", func(p *Proxy) {
			p.Identify = func(context.Context, netip.Addr) (identity.Caller, error) {
				return identity.Caller{Namespace: "team-sre", Pod: "warm-1", Agent: "sre-agent"}, &identity.Error{Reason: identity.ReasonNotClaimed, Detail: "no claim"}
			}
		}, 403, identity.ReasonNotClaimed},
		{"identity lookup error", func(p *Proxy) {
			p.Identify = func(context.Context, netip.Addr) (identity.Caller, error) {
				return identity.Caller{}, errors.New("cache error")
			}
		}, 403, identity.ReasonUnknownCaller},
		{"policies unavailable", func(p *Proxy) { p.Policies = staticPolicies{err: errors.New("cache error")} }, 503, ReasonPolicyError},
		{"no policies", func(p *Proxy) { p.Policies = staticPolicies{ceiling: BuildCeiling(nil)} }, 403, ReasonHostNotAllowed},
	} {
		f := newFixture(t, upstream)
		c.break_(f.proxy)
		status, body, header := f.get(t, "http://example.com/")
		if status != c.status || header != c.reason {
			t.Errorf("%s: status %d, reason %q, body %q; want %d %q", c.name, status, header, body, c.status, c.reason)
		}
		if len(f.dialed) != 0 {
			t.Errorf("%s: the proxy dialed %v", c.name, f.dialed)
		}
	}
}

func TestProxyRefusesNonProxyRequests(t *testing.T) {
	f := newFixture(t, nil)
	resp, err := http.Get(f.server.URL + "/metrics") // origin-form: not a proxy request
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status %d, want 400", resp.StatusCode)
	}
}

func TestProxyReportsUnreachableUpstream(t *testing.T) {
	f := newFixture(t, nil)
	status, _, _ := f.get(t, "http://example.com/")
	if status != http.StatusBadGateway {
		t.Fatalf("status %d, want 502", status)
	}
	if got := testutil.ToFloat64(f.proxy.Metrics.Upstream); got != 1 {
		t.Errorf("upstream error counter = %v", got)
	}
}
