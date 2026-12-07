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
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/conversation"
)

// The two base paths the API is served under (docs/bff-api.md): the web
// console calls the first on the BFF's own origin; the Headlamp plugin calls
// the second through the Kubernetes API server, which serves this API as an
// aggregated API of the cluster.
const (
	BasePath     = "/api/v1"
	APIGroup     = "console.atalaya.dev"
	APIVersion   = "v1alpha1"
	AggregatedAt = "/apis/" + APIGroup + "/" + APIVersion
)

// What every permission of this API is expressed as: verbs on the sessions
// of the cluster. Whoever may read a session may read its conversation;
// whoever may change it may talk to its agent and cancel it; whoever may
// list the sessions of a namespace may see what happened in it.
const (
	PermissionGroup    = "agents.tfg.dev"
	PermissionResource = "agentsessions"
)

// Trail reads the audit trail.
type Trail interface {
	List(ctx context.Context, f audit.Filter) ([]audit.Entry, bool, error)
}

// Hub tells the open streams that there is something new for them. It
// carries no data: each stream then reads what it has not sent yet.
type Hub struct {
	mu   sync.Mutex
	subs map[string]map[chan struct{}]struct{}
}

// Topics of the hub.
const topicAudit = "audit"

func topicConversation(key conversation.Key) string {
	return "conversation/" + key.Namespace + "/" + key.Session + "/" + key.UID
}

// Notify wakes the subscribers of a topic.
func (h *Hub) Notify(topic string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for c := range h.subs[topic] {
		select {
		case c <- struct{}{}:
		default: // already told
		}
	}
}

// NotifyConversation wakes the streams of a session's conversation.
func (h *Hub) NotifyConversation(key conversation.Key) { h.Notify(topicConversation(key)) }

// NotifyAudit wakes the decision streams.
func (h *Hub) NotifyAudit() { h.Notify(topicAudit) }

func (h *Hub) subscribe(topic string) (<-chan struct{}, func()) {
	c := make(chan struct{}, 1)
	h.mu.Lock()
	if h.subs == nil {
		h.subs = map[string]map[chan struct{}]struct{}{}
	}
	if h.subs[topic] == nil {
		h.subs[topic] = map[chan struct{}]struct{}{}
	}
	h.subs[topic][c] = struct{}{}
	h.mu.Unlock()
	return c, func() {
		h.mu.Lock()
		delete(h.subs[topic], c)
		if len(h.subs[topic]) == 0 {
			delete(h.subs, topic)
		}
		h.mu.Unlock()
	}
}

// Metrics of the BFF.
type Metrics struct {
	Requests *prometheus.CounterVec
	// Delivery is the time from an event (as its source timed it) to the
	// moment it is written to a console's stream.
	Delivery prometheus.Histogram
	Streams  prometheus.Gauge
}

// NewMetrics registers the metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Requests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_bff_requests_total", Help: "Requests to the BFF's API, by route and status.",
		}, []string{"route", "code"}),
		Delivery: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "atalaya_bff_event_delivery_seconds", Help: "Time from a conversation event, as its source timed it, to its write on a console's stream.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5},
		}),
		Streams: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "atalaya_bff_open_streams", Help: "Event streams currently open.",
		}),
	}
	reg.MustRegister(m.Requests, m.Delivery, m.Streams)
	return m
}

// Server is the HTTP API of the BFF.
type Server struct {
	Auth  Authenticator
	Authz Authorizer
	// Reader reads AgentSessions (from a cache).
	Reader   client.Reader
	Sessions *Sessions
	Store    conversation.Store
	Trail    Trail
	Backends *Backends
	Hub      *Hub
	// KubeProxy passes /k8s/ through to the Kubernetes API, and Static
	// serves the web console; either may be nil.
	KubeProxy, Static http.Handler
	Metrics           *Metrics
	Log               *slog.Logger
	// KeepAlive is the interval of the comment lines of an idle stream, and
	// Poll how often a stream looks for news nobody announced.
	KeepAlive, Poll time.Duration
	// Now is replaceable in tests.
	Now func() time.Time
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type apiError struct {
	status  int
	message string
}

func (e *apiError) Error() string { return e.message }

func fail(status int, format string, args ...any) error {
	return &apiError{status: status, message: fmt.Sprintf(format, args...)}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// writeError answers with the status and the JSON body the consoles expect.
// What went wrong inside is logged, not told.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	status, message := http.StatusInternalServerError, "internal error"
	var api *apiError
	var conflict *ErrConflict
	var unavailable *ErrUnavailable
	var bad *ErrBadParameter
	var backend *ErrBackend
	switch {
	case errors.As(err, &api):
		status, message = api.status, api.message
	case errors.As(err, &conflict):
		status, message = http.StatusConflict, conflict.Reason
	case errors.As(err, &unavailable):
		status, message = http.StatusServiceUnavailable, unavailable.Reason
	case errors.As(err, &bad):
		status, message = http.StatusBadRequest, bad.Problem
	case errors.Is(err, conversation.ErrBadCursor):
		status, message = http.StatusBadRequest, err.Error()
	case errors.Is(err, ErrUnknownQuery):
		status, message = http.StatusNotFound, "unknown query"
	case errors.As(err, &backend):
		status, message = http.StatusBadGateway, backend.Backend+" is not reachable"
		s.Log.Warn("observability backend", "error", err.Error())
	case errors.Is(err, context.Canceled):
		return
	default:
		s.Log.Error("request failed", "error", err.Error(), "path", r.URL.Path)
	}
	writeJSON(w, status, map[string]string{"message": message})
}

// route wraps an API handler: it establishes who is asking, runs the
// handler and counts the request. Nothing is served to a request without an
// identity.
func (s *Server) route(name string, handle func(w http.ResponseWriter, r *http.Request, u User) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if s.Metrics != nil {
				s.Metrics.Requests.WithLabelValues(name, strconv.Itoa(rec.status)).Inc()
			}
		}()
		user, err := s.Auth.Authenticate(r)
		if err != nil {
			if !errors.Is(err, ErrNoIdentity) {
				s.Log.Warn("authentication failed", "error", err.Error())
				writeJSON(rec, http.StatusServiceUnavailable, map[string]string{"message": "the user could not be authenticated now"})
				return
			}
			rec.Header().Set("WWW-Authenticate", `Bearer realm="atalaya"`)
			writeJSON(rec, http.StatusUnauthorized, map[string]string{"message": "sign in with a Kubernetes token"})
			return
		}
		if err := handle(rec, r, user); err != nil {
			s.writeError(rec, r, err)
		}
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the connection.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// authorize asks whether the user may do verb on the sessions of a
// namespace ("" for the whole cluster) or on one session.
func (s *Server) authorize(ctx context.Context, u User, verb, namespace, name string) error {
	allowed, err := s.Authz.Allowed(ctx, u, verb, namespace, name)
	if err != nil {
		s.Log.Warn("authorization check failed", "error", err.Error())
		return fail(http.StatusServiceUnavailable, "the user's permissions could not be checked now")
	}
	if !allowed {
		where := "in the whole cluster"
		if namespace != "" {
			where = "in namespace " + namespace
		}
		return fail(http.StatusForbidden, "RBAC does not let %s %s %s %s", u.Name, verb, PermissionResource, where)
	}
	return nil
}

// session authorizes the user on one session and returns it. A session the
// user may not read and one that does not exist get the same answer only
// after the permission check: who may not read learns nothing.
func (s *Server) session(ctx context.Context, u User, verb, namespace, name string) (*atalayav1.AgentSession, error) {
	if !dnsLabel.MatchString(namespace) || len(name) > 253 || name == "" {
		return nil, fail(http.StatusBadRequest, "invalid namespace or session name")
	}
	if err := s.authorize(ctx, u, verb, namespace, name); err != nil {
		return nil, err
	}
	var obj atalayav1.AgentSession
	if err := s.Reader.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &obj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fail(http.StatusNotFound, "session %s/%s does not exist", namespace, name)
		}
		return nil, err
	}
	return &obj, nil
}

// Handler is the whole HTTP surface of the BFF.
func (s *Server) Handler() http.Handler {
	api := http.NewServeMux()
	api.HandleFunc("GET /namespaces/{namespace}/sessions/{name}/events", s.route("events", s.listEvents))
	api.HandleFunc("GET /namespaces/{namespace}/sessions/{name}/events/stream", s.route("events-stream", func(w http.ResponseWriter, r *http.Request, u User) error {
		return s.streamEvents(w, r, u, r.PathValue("namespace"), r.PathValue("name"))
	}))
	// The same stream in the shape of a Kubernetes watch: through the API
	// server only a watch (or a few named subresources) may stay open for
	// longer than a minute.
	api.HandleFunc("GET /namespaces/{namespace}/sessionevents", s.route("events-stream", func(w http.ResponseWriter, r *http.Request, u User) error {
		if !watching(r) {
			return fail(http.StatusBadRequest, "sessionevents is a stream: ask for it with watch=true and session=NAME")
		}
		return s.streamEvents(w, r, u, r.PathValue("namespace"), r.URL.Query().Get("session"))
	}))
	api.HandleFunc("POST /namespaces/{namespace}/sessions/{name}/messages", s.route("messages", s.sendMessage))
	api.HandleFunc("POST /namespaces/{namespace}/sessions/{name}/cancel", s.route("cancel", s.cancel))
	api.HandleFunc("GET /queries/{id}", s.route("queries", s.query))
	api.HandleFunc("GET /decisions", s.route("decisions", func(w http.ResponseWriter, r *http.Request, u User) error {
		if watching(r) {
			return s.streamDecisions(w, r, u)
		}
		return s.listDecisions(w, r, u)
	}))
	api.HandleFunc("GET /decisions/stream", s.route("decisions-stream", s.streamDecisions))
	api.HandleFunc("GET /audit", s.route("audit", s.listAudit))
	notFound := func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"message": "not found"})
	}
	api.HandleFunc("/", notFound)

	root := http.NewServeMux()
	root.Handle(BasePath+"/", http.StripPrefix(BasePath, api))
	root.Handle(AggregatedAt+"/", http.StripPrefix(AggregatedAt, api))
	// What the API server asks an aggregated API about itself.
	root.HandleFunc("GET "+AggregatedAt, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, apiResources()) })
	root.HandleFunc("GET /apis/"+APIGroup, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, apiGroup()) })
	root.HandleFunc("GET /apis", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": []any{apiGroup()}})
	})
	root.HandleFunc("GET /openapi/v2", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"swagger": "2.0", "info": map[string]string{"title": "Atalaya console API", "version": APIVersion}, "paths": map[string]any{}})
	})
	root.HandleFunc("GET /openapi/v3", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"paths": map[string]any{}})
	})
	if s.KubeProxy != nil {
		root.Handle("/k8s/", s.KubeProxy)
	}
	if s.Static != nil {
		root.Handle("/", s.Static)
	} else {
		root.HandleFunc("/", notFound)
	}
	// A refusal does not read the body of its request: see drainUnread.
	return drainUnread(root)
}

func watching(r *http.Request) bool {
	v := r.URL.Query().Get("watch")
	return v == "true" || v == "1"
}

func apiGroup() map[string]any {
	version := map[string]string{"groupVersion": APIGroup + "/" + APIVersion, "version": APIVersion}
	return map[string]any{"kind": "APIGroup", "apiVersion": "v1", "name": APIGroup, "versions": []any{version}, "preferredVersion": version}
}

// apiResources describes the API to the API server's discovery. The verbs
// are the ones Kubernetes RBAC must grant on this group for a request to be
// let through to the BFF at all.
func apiResources() map[string]any {
	resource := func(name, kind string, namespaced bool, verbs ...string) map[string]any {
		return map[string]any{"name": name, "singularName": "", "namespaced": namespaced, "kind": kind, "verbs": verbs}
	}
	return map[string]any{
		"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": APIGroup + "/" + APIVersion,
		"resources": []any{
			resource("sessions/events", "ConversationEventList", true, "get"),
			resource("sessionevents", "ConversationEvent", true, "watch"),
			resource("sessions/messages", "Message", true, "create"),
			resource("sessions/cancel", "Cancellation", true, "create"),
			resource("queries", "QueryResult", false, "get"),
			resource("decisions", "Decision", false, "list", "watch"),
			resource("audit", "AuditEntry", false, "list"),
		},
	}
}

func (s *Server) listEvents(w http.ResponseWriter, r *http.Request, u User) error {
	obj, err := s.session(r.Context(), u, "get", r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	events, err := s.Store.List(r.Context(), keyOf(obj), "")
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": events})
	return nil
}

// sse prepares a response for Server-Sent Events and returns the function
// that writes one event.
func (s *Server) sse(w http.ResponseWriter) (send func(event, id string, data any) error, comment func() error, err error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, nil, fail(http.StatusInternalServerError, "streaming is not supported on this connection")
	}
	// A stream has no deadline; the server's write timeout does not apply to it.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	send = func(event, id string, data any) error {
		b, err := json.Marshal(data)
		if err != nil {
			return err
		}
		text := "event: " + event + "\n"
		if id != "" {
			text += "id: " + id + "\n"
		}
		if _, err := fmt.Fprintf(w, "%sdata: %s\n\n", text, b); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	comment = func() error {
		if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
			return err
		}
		flusher.Flush()
		return nil
	}
	return send, comment, nil
}

func (s *Server) intervals() (keepAlive, poll time.Duration) {
	keepAlive, poll = s.KeepAlive, s.Poll
	if keepAlive <= 0 {
		keepAlive = 15 * time.Second
	}
	if poll <= 0 {
		poll = 5 * time.Second
	}
	return keepAlive, poll
}

// follow runs a stream: it calls next whenever the hub announces news for
// the topic (and now and then anyway, in case an announcement was lost), and
// keeps the connection alive in between. recheck, called every minute, ends
// the stream if the user may no longer see it.
func (s *Server) follow(r *http.Request, topic string, comment func() error, recheck func() error, next func(live bool) error) error {
	keepAlive, poll := s.intervals()
	news, stop := s.Hub.subscribe(topic)
	defer stop()
	if s.Metrics != nil {
		s.Metrics.Streams.Inc()
		defer s.Metrics.Streams.Dec()
	}
	alive, look, check := time.NewTicker(keepAlive), time.NewTicker(poll), time.NewTicker(time.Minute)
	defer alive.Stop()
	defer look.Stop()
	defer check.Stop()
	if err := next(false); err != nil {
		return nil // the headers are sent: the stream just ends
	}
	for {
		select {
		case <-news:
			if next(true) != nil {
				return nil
			}
		case <-look.C:
			if next(false) != nil {
				return nil
			}
		case <-alive.C:
			if comment() != nil {
				return nil
			}
		case <-check.C:
			if recheck() != nil {
				return nil
			}
		case <-r.Context().Done():
			return nil
		}
	}
}

func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request, u User, namespace, name string) error {
	obj, err := s.session(r.Context(), u, "get", namespace, name)
	if err != nil {
		return err
	}
	key := keyOf(obj)
	after := r.URL.Query().Get("after")
	if after == "" {
		// Without a starting point the stream starts now.
		events, err := s.Store.List(r.Context(), key, "")
		if err != nil {
			return err
		}
		after = "0"
		if len(events) > 0 {
			after = events[len(events)-1].ID
		}
	} else if _, err := strconv.ParseInt(after, 10, 64); err != nil {
		return conversation.ErrBadCursor
	}
	send, comment, err := s.sse(w)
	if err != nil {
		return err
	}
	recheck := func() error { return s.authorize(r.Context(), u, "get", namespace, name) }
	return s.follow(r, topicConversation(key), comment, recheck, func(live bool) error {
		events, err := s.Store.List(r.Context(), key, after)
		if err != nil {
			return nil // the store will be back; the stream waits
		}
		for _, e := range events {
			if err := send("event", e.ID, e); err != nil {
				return err
			}
			after = e.ID
			if live && s.Metrics != nil {
				s.Metrics.Delivery.Observe(max(s.now().Sub(e.Time), 0).Seconds())
			}
		}
		return nil
	})
}

func (s *Server) sendMessage(w http.ResponseWriter, r *http.Request, u User) error {
	obj, err := s.session(r.Context(), u, "update", r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		return fail(http.StatusBadRequest, "the body must be a JSON object with the text of the message")
	}
	if err := s.Sessions.Send(r.Context(), obj, u, body.Text); err != nil {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

func (s *Server) cancel(w http.ResponseWriter, r *http.Request, u User) error {
	obj, err := s.session(r.Context(), u, "update", r.PathValue("namespace"), r.PathValue("name"))
	if err != nil {
		return err
	}
	if err := s.Sessions.Cancel(r.Context(), obj, u); err != nil {
		return err
	}
	w.WriteHeader(http.StatusAccepted)
	return nil
}

// scope authorizes a request about a namespace, or about the whole cluster
// when it names none, and returns the namespace.
func (s *Server) scope(r *http.Request, u User) (string, error) {
	namespace := r.URL.Query().Get("namespace")
	if namespace != "" && !dnsLabel.MatchString(namespace) {
		return "", fail(http.StatusBadRequest, "namespace must be a DNS label")
	}
	return namespace, s.authorize(r.Context(), u, "list", namespace, "")
}

func (s *Server) query(w http.ResponseWriter, r *http.Request, u User) error {
	// The name first: an unknown query is "not served", whoever asks.
	id := r.PathValue("id")
	known := false
	for _, name := range QueryIDs {
		known = known || name == id
	}
	if !known {
		return ErrUnknownQuery
	}
	params, err := ParseQueryParams(r.URL.Query(), s.now())
	if err != nil {
		return err
	}
	if _, err := s.scope(r, u); err != nil {
		return err
	}
	if s.Backends == nil {
		return &ErrBackend{Backend: "the observability backend", Err: errors.New("not configured")}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	result, err := s.Backends.Query(ctx, id, params)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, result)
	return nil
}

// Decision is a verdict as the consoles show it.
type Decision struct {
	ID        string    `json:"id"`
	Time      time.Time `json:"time"`
	Kind      string    `json:"kind"`
	Decision  string    `json:"decision"`
	Namespace string    `json:"namespace"`
	Agent     string    `json:"agent"`
	Session   string    `json:"session,omitempty"`
	Target    string    `json:"target"`
	PolicyID  string    `json:"policyId,omitempty"`
	Reason    string    `json:"reason,omitempty"`
	Message   string    `json:"message,omitempty"`
}

func decisionOf(e audit.Entry) Decision {
	d := Decision{
		ID: strconv.FormatInt(e.ID, 10), Time: e.Time.UTC(), Kind: "tool", Decision: e.Decision, Namespace: e.Namespace, Agent: e.Agent,
		Session: e.Session, Target: e.Connector + "/" + e.Tool, PolicyID: e.PolicyID, Reason: e.Reason, Message: e.Message,
	}
	switch e.Action {
	case audit.ActionEgressConnect:
		d.Kind, d.Target = "egress", e.DestinationHost+":"+strconv.Itoa(e.DestinationPort)
	case audit.ActionApprovalRequest:
		d.Decision = "approval"
	}
	return d
}

// decisionFilter reads the filters of the decision endpoints. The verdicts
// are records of the audit trail: tool calls, calls held for approval and
// connections.
func decisionFilter(r *http.Request, namespace string) (audit.Filter, error) {
	q := r.URL.Query()
	f := audit.Filter{Namespace: namespace, Agent: q.Get("agent")}
	if f.Agent != "" && !dnsLabel.MatchString(f.Agent) {
		return f, fail(http.StatusBadRequest, "agent must be a DNS label")
	}
	tool, egress := []string{audit.ActionToolCall, audit.ActionApprovalRequest}, []string{audit.ActionEgressConnect}
	switch q.Get("kind") {
	case "":
		f.Actions = append(tool, egress...)
	case "tool":
		f.Actions = tool
	case "egress":
		f.Actions = egress
	default:
		return f, fail(http.StatusBadRequest, "kind must be tool or egress")
	}
	switch q.Get("decision") {
	case "":
	case "allow", "deny":
		f.Decision = q.Get("decision")
	case "approval":
		f.Decision = audit.Pending
	default:
		return f, fail(http.StatusBadRequest, "decision must be allow, deny or approval")
	}
	return f, nil
}

func limitOf(r *http.Request, fallback, maximum int) (int, error) {
	text := r.URL.Query().Get("limit")
	if text == "" {
		return fallback, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 {
		return 0, fail(http.StatusBadRequest, "limit must be a positive number")
	}
	return min(n, maximum), nil
}

func (s *Server) listDecisions(w http.ResponseWriter, r *http.Request, u User) error {
	namespace, err := s.scope(r, u)
	if err != nil {
		return err
	}
	f, err := decisionFilter(r, namespace)
	if err != nil {
		return err
	}
	if f.Limit, err = limitOf(r, 100, 500); err != nil {
		return err
	}
	if s.Trail == nil {
		return &ErrUnavailable{Reason: "the audit trail is not configured"}
	}
	entries, _, err := s.Trail.List(r.Context(), f)
	if err != nil {
		return &ErrUnavailable{Reason: "the audit trail is not reachable"}
	}
	items := make([]Decision, 0, len(entries))
	for _, e := range entries {
		items = append(items, decisionOf(e))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
	return nil
}

func (s *Server) streamDecisions(w http.ResponseWriter, r *http.Request, u User) error {
	namespace, err := s.scope(r, u)
	if err != nil {
		return err
	}
	f, err := decisionFilter(r, namespace)
	if err != nil {
		return err
	}
	if s.Trail == nil {
		return &ErrUnavailable{Reason: "the audit trail is not configured"}
	}
	// The stream starts now: after the newest record there is.
	newest, _, err := s.Trail.List(r.Context(), audit.Filter{Limit: 1})
	if err != nil {
		return &ErrUnavailable{Reason: "the audit trail is not reachable"}
	}
	if len(newest) > 0 {
		f.After = newest[0].ID
	}
	f.Limit = 500
	send, comment, err := s.sse(w)
	if err != nil {
		return err
	}
	recheck := func() error { return s.authorize(r.Context(), u, "list", namespace, "") }
	return s.follow(r, topicAudit, comment, recheck, func(bool) error {
		entries, _, err := s.Trail.List(r.Context(), f)
		if err != nil {
			return nil
		}
		// Newest first in the trail; oldest first on the stream.
		for i := len(entries) - 1; i >= 0; i-- {
			if err := send("decision", "", decisionOf(entries[i])); err != nil {
				return err
			}
			f.After = max(f.After, entries[i].ID)
		}
		return nil
	})
}

// AuditEntry is a record of the trail as the consoles show it.
type AuditEntry struct {
	ID       string         `json:"id"`
	Time     time.Time      `json:"time"`
	Actor    AuditActor     `json:"actor"`
	Action   string         `json:"action"`
	Resource *AuditResource `json:"resource,omitempty"`
	Decision string         `json:"decision,omitempty"`
	PolicyID string         `json:"policyId,omitempty"`
	Session  string         `json:"session,omitempty"`
	TraceID  string         `json:"traceId,omitempty"`
	Message  string         `json:"message,omitempty"`
}

type AuditActor struct {
	Type string `json:"type"`
	Name string `json:"name"`
}

type AuditResource struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
}

func auditEntryOf(e audit.Entry) AuditEntry {
	out := AuditEntry{
		ID: strconv.FormatInt(e.ID, 10), Time: e.Time.UTC(), Actor: AuditActor{Type: e.ActorType, Name: e.ActorName}, Action: e.Action,
		Decision: e.Decision, PolicyID: e.PolicyID, Session: e.Session, TraceID: e.TraceID, Message: e.Message,
	}
	if e.Decision == audit.Pending {
		out.Decision = "approval"
	}
	if e.ResourceName != "" {
		out.Resource = &AuditResource{Kind: e.ResourceKind, Namespace: e.ResourceNamespace, Name: e.ResourceName}
	}
	// What the action was on, when the message does not already say it.
	target := ""
	switch {
	case e.DestinationHost != "":
		target = e.DestinationHost + ":" + strconv.Itoa(e.DestinationPort)
	case e.Tool != "":
		target = e.Connector + "/" + e.Tool
	case e.Connector != "" && e.Method != "":
		target = e.Connector + " (" + e.Method + ")"
	}
	if target != "" && !strings.Contains(out.Message, target) {
		out.Message = strings.TrimSpace(target + ": " + out.Message)
	}
	return out
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, u User) error {
	namespace, err := s.scope(r, u)
	if err != nil {
		return err
	}
	q := r.URL.Query()
	period, _, err := ParseRange(q.Get("range"))
	if err != nil {
		return err
	}
	f := audit.Filter{Namespace: namespace, Actor: q.Get("actor"), Action: q.Get("action"), Text: q.Get("q"), Since: s.now().Add(-period)}
	switch q.Get("decision") {
	case "":
	case "allow", "deny":
		f.Decision = q.Get("decision")
	case "approval":
		f.Decision = audit.Pending
	default:
		return fail(http.StatusBadRequest, "decision must be allow, deny or approval")
	}
	if len(f.Actor) > 253 || len(f.Action) > 100 || len(f.Text) > 500 {
		return fail(http.StatusBadRequest, "a filter is too long")
	}
	if f.Limit, err = limitOf(r, 50, 500); err != nil {
		return err
	}
	if token := q.Get("continue"); token != "" {
		if f.Before, err = audit.ParseCursor(token); err != nil {
			return fail(http.StatusBadRequest, "invalid continue token")
		}
	}
	if s.Trail == nil {
		return &ErrUnavailable{Reason: "the audit trail is not configured"}
	}
	entries, more, err := s.Trail.List(r.Context(), f)
	if err != nil {
		return &ErrUnavailable{Reason: "the audit trail is not reachable"}
	}
	page := map[string]any{}
	items := make([]AuditEntry, 0, len(entries))
	for _, e := range entries {
		items = append(items, auditEntryOf(e))
	}
	page["items"] = items
	if more && len(entries) > 0 {
		page["continue"] = audit.Cursor(entries[len(entries)-1].ID)
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}
