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
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// Policies gives the proxy the rules that apply to a caller. It is read on
// every request, so a change in a policy takes effect on the next connection.
type Policies interface {
	For(ctx context.Context, caller identity.Caller) (Rules, Ceiling, error)
}

// Proxy is an HTTP forward proxy (CONNECT for HTTPS, absolute URLs for plain
// HTTP) that only connects where the caller's session may go. Every
// dependency that is missing or fails means "deny".
type Proxy struct {
	// Ready reports whether the caches behind Identify and Policies are in sync.
	Ready func() bool
	// Identify maps a source address to a session.
	Identify func(ctx context.Context, src netip.Addr) (identity.Caller, error)
	Policies Policies
	// Resolve looks a host name up. The proxy dials the addresses it checked,
	// never the name, so there is no second resolution to rebind.
	Resolve func(ctx context.Context, host string) ([]netip.Addr, error)
	// IsCluster reports addresses of the cluster itself; optional.
	IsCluster func(netip.Addr) bool
	// Dial opens the upstream connection; net.Dialer.DialContext by default.
	Dial    func(ctx context.Context, network, address string) (net.Conn, error)
	Log     *slog.Logger
	Metrics *Metrics
	// Audit, if set, is the trail every decision is recorded in before it
	// takes effect. The proxy fails closed on it: a connection
	// that would be allowed and cannot be recorded is refused (reason
	// audit-unavailable). A denial that cannot be recorded is still a
	// denial; it remains in the log.
	Audit audit.Sink
	// Tracer, if set, gives every request a span, in the trace named by the
	// request's own headers when it carries one.
	Tracer trace.Tracer

	once      sync.Once
	transport *http.Transport
}

// Metrics are the Prometheus metrics of the proxy.
type Metrics struct {
	Decisions *prometheus.CounterVec
	Duration  *prometheus.HistogramVec
	Open      prometheus.Gauge
	Bytes     *prometheus.CounterVec
	Upstream  prometheus.Counter
}

// NewMetrics registers the proxy's metrics. Hosts are not a label: their
// number is unbounded and they are in the logs.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Decisions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_egress_decisions_total", Help: "Egress decisions, by agent, verdict and reason.",
		}, []string{"namespace", "agent", "decision", "reason"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "atalaya_egress_decision_duration_seconds", Help: "Time to decide on a request, name resolution included.",
			Buckets: []float64{.0001, .0005, .001, .005, .01, .05, .1, .5, 1, 5},
		}, []string{"decision"}),
		Open: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "atalaya_egress_open_connections", Help: "Connections currently relayed.",
		}),
		Bytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_egress_bytes_total", Help: "Bytes relayed, by agent and direction (sent: from the agent).",
		}, []string{"namespace", "agent", "direction"}),
		Upstream: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "atalaya_egress_upstream_errors_total", Help: "Allowed requests whose destination could not be reached.",
		}),
	}
	reg.MustRegister(m.Decisions, m.Duration, m.Open, m.Bytes, m.Upstream)
	return m
}

const (
	decisionAllow = "allow"
	decisionDeny  = "deny"
	dialTimeout   = 5 * time.Second
)

// request is one proxied request on its way through the checks.
type request struct {
	start  time.Time
	method string
	src    string
	caller identity.Caller
	host   string
	port   int
	addrs  []netip.Addr
}

type addrsKey struct{}

func (p *Proxy) init() {
	p.once.Do(func() {
		if p.Dial == nil {
			p.Dial = (&net.Dialer{}).DialContext
		}
		if p.Log == nil {
			p.Log = slog.Default()
		}
		// Plain HTTP goes out through this transport, which ignores the
		// address in the request and dials the ones that were checked.
		p.transport = &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				req, _ := ctx.Value(addrsKey{}).(*request)
				if req == nil {
					return nil, errors.New("no checked destination")
				}
				return p.dial(ctx, req)
			},
			ResponseHeaderTimeout: 60 * time.Second,
		}
	})
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.init()
	req := &request{start: time.Now(), method: r.Method}
	// The trace context an agent sends with the request (on the CONNECT
	// itself for HTTPS) ties this decision to what the agent was doing. It
	// is telemetry: nothing is decided on it, and it is not forwarded.
	ctx := r.Context()
	if p.Tracer != nil {
		var span trace.Span
		ctx, span = p.Tracer.Start(telemetry.Extract(ctx, r.Header), "egress "+r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		r = r.WithContext(ctx)
	}
	for _, name := range telemetry.PropagationHeaders {
		r.Header.Del(name)
	}
	if d := p.record(ctx, req, p.check(r, req)); !d.Allowed {
		w.Header().Set("X-Atalaya-Egress-Reason", d.Reason)
		status := http.StatusForbidden
		switch d.Reason {
		case ReasonBadRequest:
			status = http.StatusBadRequest
		case ReasonNotReady, ReasonPolicyError, ReasonAuditUnavailable:
			status = http.StatusServiceUnavailable
		}
		http.Error(w, "atalaya egress: denied ("+d.Reason+"): "+d.Message, status)
		return
	}
	if r.Method == http.MethodConnect {
		p.tunnel(w, r, req)
		return
	}
	p.forward(w, r, req)
}

// check runs every test in order and stops at the first that fails.
func (p *Proxy) check(r *http.Request, req *request) Decision {
	ctx := r.Context()
	srcHost, _, err := net.SplitHostPort(r.RemoteAddr)
	req.src = srcHost
	src, perr := netip.ParseAddr(srcHost)
	if err != nil || perr != nil {
		return deny(identity.ReasonUnknownCaller, RuleDefaultDeny, "cannot tell the source address %q", r.RemoteAddr)
	}

	// Destination syntax first, so that the log always names what was asked.
	var target string
	switch {
	case r.Method == http.MethodConnect:
		target = r.Host
	case r.URL.IsAbs() && r.URL.Scheme == "http" && r.URL.Host != "":
		target = r.URL.Host
		if r.URL.Port() == "" {
			target = net.JoinHostPort(r.URL.Hostname(), "80")
		}
	default:
		return deny(ReasonBadRequest, RuleBuiltinInput, "only CONNECT and absolute http:// requests are proxied")
	}
	rawHost, rawPort, err := net.SplitHostPort(target)
	if err != nil {
		req.host = target
		return deny(ReasonBadRequest, RuleBuiltinInput, "bad destination %q", target)
	}
	req.host = rawHost
	port, err := strconv.Atoi(rawPort)
	if err != nil || port < 1 || port > 65535 {
		return deny(ReasonBadRequest, RuleBuiltinInput, "bad port %q", rawPort)
	}
	req.port = port

	if p.Ready == nil || !p.Ready() {
		return deny(ReasonNotReady, RuleDefaultDeny, "the proxy has not loaded sessions and policies yet")
	}
	caller, err := p.Identify(ctx, src)
	req.caller = caller
	if err != nil {
		var ierr *identity.Error
		if errors.As(err, &ierr) {
			return deny(ierr.Reason, RuleDefaultDeny, "%s", ierr.Detail)
		}
		return deny(identity.ReasonUnknownCaller, RuleDefaultDeny, "%v", err)
	}

	host, d := NormalizeHost(rawHost)
	if !d.Allowed {
		return d
	}
	req.host = host
	rules, ceiling, err := p.Policies.For(ctx, caller)
	if err != nil {
		return deny(ReasonPolicyError, RuleDefaultDeny, "cannot read the egress policies: %v", err)
	}
	d = CheckDestination(host, port, rules, ceiling)
	if !d.Allowed {
		return d
	}

	addrs, err := p.Resolve(ctx, host)
	if err != nil {
		return deny(ReasonResolveFailed, d.Rule, "cannot resolve %s", host)
	}
	if ad := CheckAddresses(host, addrs, ceiling, p.IsCluster); !ad.Allowed {
		return ad
	}
	// IPv4 first: many clusters have no IPv6 route out.
	sort.SliceStable(addrs, func(i, j int) bool { return addrs[i].Unmap().Is4() && !addrs[j].Unmap().Is4() })
	req.addrs = addrs
	return d
}

// ReasonAuditUnavailable: the connection was allowed by policy and refused
// because the decision could not be written to the audit trail.
const ReasonAuditUnavailable = "audit-unavailable"

// record writes the decision to the audit trail, the log and the metrics,
// and returns the decision that stands: an allowed connection that cannot
// be recorded is denied. Every decision is recorded; there is no sampling.
func (p *Proxy) record(ctx context.Context, req *request, d Decision) Decision {
	if p.Audit != nil {
		e := audit.Event{
			Time: req.start, Kind: audit.KindDecision, Action: audit.ActionEgressConnect, Decision: audit.Deny,
			Reason: d.Reason, Message: d.Message, PolicyID: d.Rule,
			Namespace: req.caller.Namespace, Pod: req.caller.Pod, Agent: req.caller.Agent, Session: req.caller.Session,
			Method: req.method, DestinationHost: req.host, DestinationPort: req.port, Duration: time.Since(req.start),
		}
		if d.Allowed {
			e.Decision = audit.Allow
		}
		// The record must be written even if the caller is gone.
		if err := p.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
			p.Log.Error("audit record failed", "error", err.Error(), "decision", e.Decision, "reason", e.Reason)
			if d.Allowed {
				d = Decision{Reason: ReasonAuditUnavailable, Rule: d.Rule, Message: "the connection could not be recorded in the audit trail"}
			}
		}
	}
	verdict := decisionDeny
	level := slog.LevelWarn
	if d.Allowed {
		verdict, level = decisionAllow, slog.LevelInfo
	}
	took := time.Since(req.start)
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetName("egress " + req.method + " " + net.JoinHostPort(req.host, strconv.Itoa(req.port)))
		span.SetAttributes(
			attribute.String(telemetry.AttrDecision, verdict), attribute.String(telemetry.AttrReason, d.Reason),
			attribute.String(telemetry.AttrPolicyID, d.Rule), attribute.String(telemetry.AttrSessionID, req.caller.Session),
			attribute.String(telemetry.AttrAgentID, req.caller.Agent), attribute.String(telemetry.AttrNamespace, req.caller.Namespace),
			attribute.String("server.address", req.host), attribute.Int("server.port", req.port),
			attribute.String("http.request.method", req.method), attribute.String("network.verdict", map[bool]string{true: "allowed", false: "denied"}[d.Allowed]),
		)
	}
	p.Log.LogAttrs(context.Background(), level, "egress decision", append(req.attrs(),
		slog.String("event", "decision"),
		slog.String("decision", verdict),
		slog.String("reason", d.Reason),
		slog.String("policy.id", d.Rule),
		slog.String("message", d.Message),
		slog.Float64("duration_ms", float64(took.Microseconds())/1000),
	)...)
	if p.Metrics != nil {
		p.Metrics.Decisions.WithLabelValues(req.caller.Namespace, req.caller.Agent, verdict, d.Reason).Inc()
		p.Metrics.Duration.WithLabelValues(verdict).Observe(took.Seconds())
	}
	return d
}

// attrs are the fields every log line of a request carries. The names follow
// the platform's common schema (agent.id, session.id, policy.id, decision).
func (r *request) attrs() []slog.Attr {
	attrs := []slog.Attr{
		slog.String("session.id", r.caller.Session),
		slog.String("agent.id", r.caller.Agent),
		slog.String("k8s.namespace.name", r.caller.Namespace),
		slog.String("k8s.pod.name", r.caller.Pod),
		slog.String("source.address", r.src),
		slog.String("destination.host", r.host),
		slog.Int("destination.port", r.port),
		slog.String("http.request.method", r.method),
	}
	// The address the host was resolved to and that is dialed first, once
	// the destination has been checked: what the map of the Network view
	// places. A refused host has none; nothing resolves it.
	if len(r.addrs) > 0 {
		attrs = append(attrs, slog.String("destination.address", r.addrs[0].Unmap().String()))
	}
	return attrs
}

// dial connects to the checked addresses, in order.
func (p *Proxy) dial(ctx context.Context, req *request) (net.Conn, error) {
	var last error
	for _, a := range req.addrs {
		dctx, cancel := context.WithTimeout(ctx, dialTimeout)
		conn, err := p.Dial(dctx, "tcp", netip.AddrPortFrom(a.Unmap(), uint16(req.port)).String())
		cancel()
		if err == nil {
			return conn, nil
		}
		last = err
	}
	if last == nil {
		last = errors.New("no address to dial")
	}
	return nil, last
}

func (p *Proxy) upstreamFailed(w http.ResponseWriter, req *request, err error) {
	if p.Metrics != nil {
		p.Metrics.Upstream.Inc()
	}
	p.Log.LogAttrs(context.Background(), slog.LevelWarn, "egress upstream error", append(req.attrs(),
		slog.String("event", "upstream-error"), slog.String("error", err.Error()))...)
	if w != nil {
		http.Error(w, "atalaya egress: cannot reach the destination", http.StatusBadGateway)
	}
}

// closed logs the end of an allowed connection with what it carried.
func (p *Proxy) closed(req *request, sent, received int64) {
	p.Log.LogAttrs(context.Background(), slog.LevelInfo, "egress connection closed", append(req.attrs(),
		slog.String("event", "closed"),
		slog.Int64("bytes_sent", sent),
		slog.Int64("bytes_received", received),
		slog.Float64("duration_ms", float64(time.Since(req.start).Microseconds())/1000),
	)...)
	if p.Metrics != nil {
		p.Metrics.Bytes.WithLabelValues(req.caller.Namespace, req.caller.Agent, "sent").Add(float64(sent))
		p.Metrics.Bytes.WithLabelValues(req.caller.Namespace, req.caller.Agent, "received").Add(float64(received))
	}
}

func (p *Proxy) track() func() {
	if p.Metrics == nil {
		return func() {}
	}
	p.Metrics.Open.Inc()
	return p.Metrics.Open.Dec
}

// tunnel serves CONNECT: a raw relay to the checked address.
func (p *Proxy) tunnel(w http.ResponseWriter, r *http.Request, req *request) {
	upstream, err := p.dial(r.Context(), req)
	if err != nil {
		p.upstreamFailed(w, req, err)
		return
	}
	defer upstream.Close()
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "atalaya egress: tunnelling is not supported on this connection", http.StatusInternalServerError)
		return
	}
	client, buf, err := hj.Hijack()
	if err != nil {
		return
	}
	defer client.Close()
	defer p.track()()
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n")); err != nil {
		return
	}
	var sent, received int64
	done := make(chan struct{})
	go func() {
		// buf may already hold bytes the client sent right after CONNECT.
		sent, _ = io.Copy(upstream, buf)
		closeWrite(upstream)
		close(done)
	}()
	received, _ = io.Copy(client, upstream)
	closeWrite(client)
	// Do not wait for ever for a client that keeps its side open.
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		client.Close()
		upstream.Close()
		<-done
	}
	p.closed(req, sent, received)
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	}
}

type countingBody struct {
	io.ReadCloser
	n *int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	*b.n += int64(n)
	return n, err
}

type countingWriter struct {
	http.ResponseWriter
	n *int64
}

func (w countingWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	*w.n += int64(n)
	return n, err
}

func (w countingWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// forward serves a plain HTTP request through the checked address.
func (p *Proxy) forward(w http.ResponseWriter, r *http.Request, req *request) {
	defer p.track()()
	var sent, received int64
	if r.Body != nil {
		r.Body = countingBody{r.Body, &sent}
	}
	rp := &httputil.ReverseProxy{
		Transport: p.transport,
		// The outgoing request keeps the URL that was checked. Nothing about
		// the caller is added (no X-Forwarded-For), and the Host header
		// cannot differ from the URL.
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.Host = pr.In.URL.Host
			pr.Out.Header.Del("Proxy-Authorization")
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			p.upstreamFailed(w, req, err)
		},
	}
	rp.ServeHTTP(countingWriter{w, &received}, r.WithContext(context.WithValue(r.Context(), addrsKey{}, req)))
	p.closed(req, sent, received)
}
