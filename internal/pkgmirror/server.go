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

package pkgmirror

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/identity"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// Actions of the mirror in the audit trail.
const (
	// ActionDownload: a package file (a tarball, a wheel, a source distribution).
	ActionDownload = "package.download"
	// ActionIndex: the index of a package, or the metadata of one of its files.
	ActionIndex = "package.index"
)

// ReasonHeader carries the reason of a refusal, for scripts and tests.
const ReasonHeader = "X-Atalaya-Mirror-Reason"

// Defaults of the upstream registries.
const (
	DefaultNPMRegistry = "https://registry.npmjs.org"
	DefaultPyPIIndex   = "https://pypi.org/simple"
	DefaultPyPIFiles   = "https://files.pythonhosted.org"
)

// maxIndex bounds the index of a package, which is read whole to be
// rewritten. The largest on npm are tens of megabytes.
const maxIndex = 96 << 20

// Metrics of the mirror.
type Metrics struct {
	Requests *prometheus.CounterVec
	Bytes    *prometheus.CounterVec
	Upstream *prometheus.HistogramVec
}

func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_package_mirror_decisions_total", Help: "Requests to the package mirror, by agent, ecosystem, what was asked for (index or file), decision and reason.",
		}, []string{"namespace", "agent", "ecosystem", "kind", "decision", "reason"}),
		Bytes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_package_mirror_bytes_total", Help: "Bytes of package files served to sandboxes, by ecosystem.",
		}, []string{"ecosystem"}),
		Upstream: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "atalaya_package_mirror_upstream_duration_seconds", Help: "Time to the first byte of the public registry's answer.",
			Buckets: []float64{.01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}, []string{"ecosystem", "code"}),
	}
	reg.MustRegister(m.Requests, m.Bytes, m.Upstream)
	return m
}

// Server is the mirror: an HTTP handler that serves
//
//	/npm/...            the npm registry        (npm, pnpm, yarn)
//	/pypi/simple/...    the Python package index (pip, uv, poetry)
//	/pypi/files/...     its distribution files
type Server struct {
	// Ready tells whether sessions are loaded; until then every request is refused.
	Ready func() bool
	// Identify maps a source address to the session of its sandbox.
	Identify func(ctx context.Context, src netip.Addr) (identity.Caller, error)
	// Policy returns the lists in force. It is asked on every request, so
	// that a new configuration applies without a restart.
	Policy func() *Policy
	// Audit records every decision; nil: the log only. An allowed request
	// that cannot be recorded is refused.
	Audit audit.Sink
	// The upstream registries; zero values: the public ones.
	NPMRegistry, PyPIIndex, PyPIFiles *url.URL
	// PublicURL is the address the sandboxes reach the mirror at, written
	// into the indexes; empty: the one of each request (its Host header).
	PublicURL string
	// HTTP reaches the upstreams; nil: a client with timeouts.
	HTTP    *http.Client
	Log     *slog.Logger
	Metrics *Metrics
	Tracer  trace.Tracer
}

func mustURL(s string) *url.URL {
	u, err := url.Parse(s)
	if err != nil {
		panic(err)
	}
	return u
}

func (s *Server) npm() *url.URL {
	if s.NPMRegistry != nil {
		return s.NPMRegistry
	}
	return mustURL(DefaultNPMRegistry)
}

func (s *Server) pypiIndex() *url.URL {
	if s.PyPIIndex != nil {
		return s.PyPIIndex
	}
	return mustURL(DefaultPyPIIndex)
}

func (s *Server) pypiFiles() *url.URL {
	if s.PyPIFiles != nil {
		return s.PyPIFiles
	}
	return mustURL(DefaultPyPIFiles)
}

// DefaultClient is how the mirror reaches the registries: no proxy from the
// environment, no redirects to follow (a registry that redirects is told to
// the caller as an error, not followed to another host) and bounded waits.
func DefaultClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSHandshakeTimeout:   10 * time.Second,
			ResponseHeaderTimeout: 30 * time.Second,
			MaxIdleConnsPerHost:   16,
			IdleConnTimeout:       90 * time.Second,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// request is what the mirror knows about one request.
type request struct {
	start     time.Time
	caller    identity.Caller
	src       string
	ecosystem string
	// kind is "index" or "file".
	kind                string
	name, version, file string
}

func (s *Server) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.Default()
}

func (r *request) action() string {
	if r.kind == "file" {
		return ActionDownload
	}
	return ActionIndex
}

// record writes the decision to the audit trail, the log and the metrics,
// and returns the decision that stands: an allowed request that cannot be
// recorded is refused. Nothing is sampled.
func (s *Server) record(ctx context.Context, req *request, d Decision) Decision {
	if s.Audit != nil {
		e := audit.Event{
			Time: req.start, Kind: audit.KindDecision, Action: req.action(), Decision: audit.Deny,
			Reason: d.Reason, Message: d.Message, PolicyID: d.Rule,
			Namespace: req.caller.Namespace, Pod: req.caller.Pod, Agent: req.caller.Agent, Session: req.caller.Session,
			Duration: time.Since(req.start),
			Attributes: map[string]any{
				"package.ecosystem": req.ecosystem, "package.name": req.name, "package.version": req.version, "package.file": req.file,
			},
		}
		if d.Allowed {
			e.Decision = audit.Allow
		}
		if err := s.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
			s.log().Error("audit record failed", "error", err.Error(), "decision", e.Decision, "reason", e.Reason)
			if d.Allowed {
				d = Decision{Reason: ReasonAuditDown, Rule: d.Rule, Message: "the request could not be recorded in the audit trail"}
			}
		}
	}
	verdict, level := audit.Deny, slog.LevelWarn
	if d.Allowed {
		verdict, level = audit.Allow, slog.LevelInfo
	}
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		span.SetAttributes(
			attribute.String(telemetry.AttrDecision, verdict), attribute.String(telemetry.AttrReason, d.Reason),
			attribute.String(telemetry.AttrPolicyID, d.Rule), attribute.String(telemetry.AttrSessionID, req.caller.Session),
			attribute.String(telemetry.AttrAgentID, req.caller.Agent), attribute.String(telemetry.AttrNamespace, req.caller.Namespace),
			attribute.String("package.ecosystem", req.ecosystem), attribute.String("package.name", req.name), attribute.String("package.version", req.version),
		)
	}
	s.log().LogAttrs(context.Background(), level, "package mirror decision",
		slog.String("event", "decision"), slog.String(telemetry.AttrDecision, verdict), slog.String("reason", d.Reason),
		slog.String(telemetry.AttrPolicyID, d.Rule), slog.String("message", d.Message),
		slog.String(telemetry.AttrSessionID, req.caller.Session), slog.String(telemetry.AttrAgentID, req.caller.Agent),
		slog.String(telemetry.AttrNamespace, req.caller.Namespace), slog.String(telemetry.AttrPod, req.caller.Pod),
		slog.String("source.address", req.src), slog.String("package.ecosystem", req.ecosystem), slog.String("package.request", req.kind),
		slog.String("package.name", req.name), slog.String("package.version", req.version), slog.String("package.file", req.file),
		slog.Float64("duration_ms", float64(time.Since(req.start).Microseconds())/1000))
	if s.Metrics != nil {
		s.Metrics.Requests.WithLabelValues(req.caller.Namespace, req.caller.Agent, req.ecosystem, req.kind, verdict, d.Reason).Inc()
	}
	return d
}

// refuse answers a request that is not served, in the shape npm and pip
// both show to the user.
func refuse(w http.ResponseWriter, d Decision) {
	status := http.StatusForbidden
	switch d.Reason {
	case ReasonBadRequest:
		status = http.StatusNotFound
	case ReasonAuditDown, ReasonNotReady:
		status = http.StatusServiceUnavailable
	case ReasonUpstream:
		status = http.StatusBadGateway
	}
	w.Header().Set(ReasonHeader, d.Reason)
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "atalaya package mirror: " + d.Message, "reason": d.Reason})
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	req := &request{start: time.Now(), kind: "index"}
	ctx := r.Context()
	if s.Tracer != nil {
		var span trace.Span
		ctx, span = s.Tracer.Start(telemetry.Extract(ctx, r.Header), "package-mirror "+r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		r = r.WithContext(ctx)
	}
	deny := func(reason, rule, format string, args ...any) {
		refuse(w, s.record(ctx, req, Decision{Reason: reason, Rule: rule, Message: fmt.Sprintf(format, args...)}))
	}

	path := r.URL.EscapedPath()
	switch {
	case strings.HasPrefix(path, "/npm/"):
		req.ecosystem = NPM
	case strings.HasPrefix(path, "/pypi/"):
		req.ecosystem = PyPI
	}
	srcHost, _, err := net.SplitHostPort(r.RemoteAddr)
	req.src = srcHost
	src, perr := netip.ParseAddr(srcHost)
	if err != nil || perr != nil {
		deny(ReasonUnknownCaller, RuleDefaultDeny, "cannot tell the source address %q", r.RemoteAddr)
		return
	}
	if s.Ready == nil || !s.Ready() || s.Identify == nil {
		deny(ReasonNotReady, RuleDefaultDeny, "the mirror has not loaded the sessions yet")
		return
	}
	// Who is asking, before what is asked: only the sandbox of a session is served.
	caller, err := s.Identify(ctx, src)
	req.caller = caller
	if err != nil {
		var ierr *identity.Error
		if errors.As(err, &ierr) {
			deny(ierr.Reason, RuleDefaultDeny, "%s", ierr.Detail)
		} else {
			deny(ReasonUnknownCaller, RuleDefaultDeny, "%v", err)
		}
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		// Publishing, logging in, the registry's audit endpoint: not through here.
		deny(ReasonBadRequest, RuleInput, "the mirror only serves downloads (GET), not %s", r.Method)
		return
	}
	base := s.PublicURL
	if base == "" {
		base = "http://" + r.Host
	}
	policy := s.Policy()

	switch req.ecosystem {
	case NPM:
		rest := strings.TrimPrefix(path, "/npm/")
		if rest == "-/ping" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, "{}")
			return
		}
		parsed, err := parseNPM(rest)
		if err != nil {
			deny(ReasonBadRequest, RuleInput, "%v", err)
			return
		}
		req.name, req.version, req.file = Normalize(NPM, parsed.Name), parsed.Version, parsed.File
		upstream := s.npm()
		target := strings.TrimSuffix(upstream.String(), "/") + parsed.upstreamPath()
		switch {
		case parsed.File != "":
			req.kind = "file"
			if d := s.record(ctx, req, policy.Decide(NPM, parsed.Name, parsed.Version)); !d.Allowed {
				refuse(w, d)
				return
			}
			s.stream(ctx, w, r, req, target)
		case parsed.Version != "":
			if d := s.record(ctx, req, policy.Decide(NPM, parsed.Name, parsed.Version)); !d.Allowed {
				refuse(w, d)
				return
			}
			s.rewritten(ctx, w, r, req, target, r.Header.Get("Accept"), func(body []byte, _ http.Header) ([]byte, string, error) {
				out, err := rewriteManifest(body, upstream, base+"/npm")
				return out, "application/json", err
			})
		default:
			if d := s.record(ctx, req, policy.DecideIndex(NPM, parsed.Name)); !d.Allowed {
				refuse(w, d)
				return
			}
			s.rewritten(ctx, w, r, req, target, r.Header.Get("Accept"), func(body []byte, header http.Header) ([]byte, string, error) {
				out, removed, err := rewritePackument(body, parsed.Name, policy, upstream, base+"/npm")
				s.removed(req, removed)
				contentType := header.Get("Content-Type")
				if contentType == "" {
					contentType = "application/json"
				}
				return out, contentType, err
			})
		}

	case PyPI:
		parsed, err := parsePyPI(strings.TrimPrefix(path, "/pypi/"))
		if err != nil {
			deny(ReasonBadRequest, RuleInput, "%v", err)
			return
		}
		req.name, req.version = parsed.Name, parsed.Version
		if parsed.File == "" {
			if d := s.record(ctx, req, policy.DecideIndex(PyPI, parsed.Name)); !d.Allowed {
				refuse(w, d)
				return
			}
			files := s.pypiFiles()
			target := strings.TrimSuffix(s.pypiIndex().String(), "/") + "/" + parsed.Name + "/"
			// The upstream is always asked for JSON, which is rewritten without
			// parsing HTML; the client gets the form it asked for.
			wantsJSON := strings.Contains(r.Header.Get("Accept"), pypiJSON)
			s.rewritten(ctx, w, r, req, target, pypiJSON, func(body []byte, _ http.Header) ([]byte, string, error) {
				doc, removed, err := rewriteIndex(body, parsed.Name, policy, files, base+"/pypi")
				if err != nil {
					return nil, "", err
				}
				s.removed(req, removed)
				if wantsJSON {
					out, err := json.Marshal(doc)
					return out, pypiJSON, err
				}
				return indexHTML(doc), "text/html; charset=utf-8", nil
			})
			return
		}
		req.file = parsed.File[strings.LastIndex(parsed.File, "/")+1:]
		if !parsed.Metadata {
			req.kind = "file"
		}
		if d := s.record(ctx, req, policy.Decide(PyPI, parsed.Name, parsed.Version)); !d.Allowed {
			refuse(w, d)
			return
		}
		s.stream(ctx, w, r, req, strings.TrimSuffix(s.pypiFiles().String(), "/")+"/"+(&url.URL{Path: parsed.File}).EscapedPath())

	default:
		deny(ReasonBadRequest, RuleInput, "the mirror serves /npm/ and /pypi/")
	}
}

// removed logs the versions an index was served without.
func (s *Server) removed(req *request, versions []string) {
	if len(versions) == 0 {
		return
	}
	s.log().LogAttrs(context.Background(), slog.LevelInfo, "package mirror: denied versions left out of an index",
		slog.String("event", "index-filtered"), slog.String(telemetry.AttrSessionID, req.caller.Session), slog.String(telemetry.AttrAgentID, req.caller.Agent),
		slog.String(telemetry.AttrNamespace, req.caller.Namespace), slog.String("package.ecosystem", req.ecosystem), slog.String("package.name", req.name),
		slog.Int("package.versions_removed", len(versions)), slog.String("package.versions", strings.Join(versions[:min(len(versions), 20)], ",")))
}

// fetch asks the upstream. Nothing of the sandbox's request goes with it
// but the path that was checked and the Accept header given: no
// credentials, no cookies, no address.
func (s *Server) fetch(ctx context.Context, req *request, method, target, accept string) (*http.Response, error) {
	out, err := http.NewRequestWithContext(ctx, method, target, nil)
	if err != nil {
		return nil, err
	}
	out.Header.Set("User-Agent", "atalaya-package-mirror")
	if accept != "" {
		out.Header.Set("Accept", accept)
	}
	client := s.HTTP
	if client == nil {
		client = DefaultClient()
	}
	started := time.Now()
	res, err := client.Do(out)
	if s.Metrics != nil {
		code := "error"
		if err == nil {
			code = fmt.Sprintf("%dxx", res.StatusCode/100)
		}
		s.Metrics.Upstream.WithLabelValues(req.ecosystem, code).Observe(time.Since(started).Seconds())
	}
	return res, err
}

// upstreamFailed answers when the registry did not give what was asked.
func (s *Server) upstreamFailed(w http.ResponseWriter, req *request, res *http.Response, err error) {
	status, detail := http.StatusBadGateway, "the public registry did not answer"
	if err == nil {
		detail = fmt.Sprintf("the public registry answered %d", res.StatusCode)
		if res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone {
			status = http.StatusNotFound
		}
	} else {
		detail += ": " + err.Error()
	}
	s.log().LogAttrs(context.Background(), slog.LevelWarn, "package mirror upstream error",
		slog.String("event", "upstream-error"), slog.String("package.ecosystem", req.ecosystem), slog.String("package.name", req.name),
		slog.String("package.version", req.version), slog.String("error", detail))
	w.Header().Set(ReasonHeader, ReasonUpstream)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "atalaya package mirror: " + detail, "reason": ReasonUpstream})
}

// stream relays a file as it is: its bytes are what the index's hashes cover.
func (s *Server) stream(ctx context.Context, w http.ResponseWriter, r *http.Request, req *request, target string) {
	res, err := s.fetch(ctx, req, r.Method, target, "")
	if err != nil {
		s.upstreamFailed(w, req, nil, err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		s.upstreamFailed(w, req, res, nil)
		return
	}
	for _, name := range []string{"Content-Type", "Content-Length", "ETag", "Last-Modified"} {
		if v := res.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	w.WriteHeader(http.StatusOK)
	n, _ := io.Copy(w, res.Body)
	if s.Metrics != nil {
		s.Metrics.Bytes.WithLabelValues(req.ecosystem).Add(float64(n))
	}
}

// rewritten fetches a document, rewrites it and serves the result.
func (s *Server) rewritten(ctx context.Context, w http.ResponseWriter, r *http.Request, req *request, target, accept string,
	rewrite func(body []byte, header http.Header) ([]byte, string, error)) {
	res, err := s.fetch(ctx, req, http.MethodGet, target, accept)
	if err != nil {
		s.upstreamFailed(w, req, nil, err)
		return
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		s.upstreamFailed(w, req, res, nil)
		return
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxIndex+1))
	if err == nil && len(body) > maxIndex {
		err = fmt.Errorf("the index is larger than %d bytes", maxIndex)
	}
	var out []byte
	var contentType string
	if err == nil {
		out, contentType, err = rewrite(body, res.Header)
	}
	if err != nil {
		// An index that cannot be rewritten is not served as it came: its
		// links would lead straight to the registry.
		s.upstreamFailed(w, req, nil, fmt.Errorf("its answer could not be used: %w", err))
		return
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(out)
	}
}
