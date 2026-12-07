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

// Package connector is the platform side of the connectors that are not
// remote MCP servers: SSH hosts and HTTP APIs. Each is offered to
// agents as an MCP server that runs inside the platform, behind the gateway
// and the decision service like any other connector: by the time a call gets
// here the token has been verified and a grant has allowed the tool and its
// arguments. What this package adds is what only the executor can check (the
// connector's own allow-list), the credential, and the record of what ran.
//
// One process serves every connector of its type, at /connectors/<name>/mcp.
// It keeps no session state, and it believes the identity headers of the
// request, so only the gateway may reach it (a NetworkPolicy sees to that).
package connector

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/identity"
)

// Reasons shared by the connectors, next to those of their own packages.
const (
	ReasonAllowed          = "executed"
	ReasonCallerUnknown    = identity.ReasonUnknownCaller
	ReasonAuditUnavailable = "audit-unavailable"
	ReasonCredential       = "credential-unavailable"
	ReasonUpstream         = "upstream-error"
	ReasonInvalidConnector = "connector-invalid"
)

// Caller is who a call is from, as the decision service resolved it.
type Caller struct {
	Namespace, Pod, Agent, Session string
	// PolicyID is the grant rule that allowed the call.
	PolicyID string
}

// Tool is one tool of a connector, as listed to agents.
type Tool struct {
	Name, Description string
	InputSchema       map[string]any
}

// Result is the answer to a tool call: text for the agent, and whether the
// call failed or was refused.
type Result struct {
	Text    string
	IsError bool
}

// Backend does the work of one type of connector.
type Backend interface {
	Type() atalayav1.ConnectorType
	// Tools lists what the connector offers. An error means the connector
	// cannot be served as written.
	Tools(c *atalayav1.Connector) ([]Tool, error)
	// Call runs one tool call and records it in the audit trail.
	Call(ctx context.Context, c *atalayav1.Connector, caller Caller, tool string, arguments json.RawMessage) Result
}

// Metrics of a connector process.
type Metrics struct {
	Calls    *prometheus.CounterVec
	Duration *prometheus.HistogramVec
}

// NewMetrics registers the metrics.
func NewMetrics(reg prometheus.Registerer) *Metrics {
	m := &Metrics{
		Calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "atalaya_connector_calls_total", Help: "Tool calls that reached a platform connector, by connector, tool and outcome.",
		}, []string{"type", "connector", "tool", "outcome"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "atalaya_connector_call_duration_seconds", Help: "Time a platform connector took to answer a tool call.",
			Buckets: []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30},
		}, []string{"type", "outcome"}),
	}
	reg.MustRegister(m.Calls, m.Duration)
	return m
}

// Server offers the connectors of one type over MCP.
type Server struct {
	// Get returns a Connector by name, from a cache.
	Get     func(ctx context.Context, name string) (*atalayav1.Connector, error)
	Backend Backend
	Metrics *Metrics
	Log     *slog.Logger

	mu      sync.Mutex
	servers map[string]*served
}

// served is the MCP server of one generation of a connector.
type served struct {
	uid        types.UID
	generation int64
	server     *mcp.Server
}

// Refused formats a refusal the way agents see the platform's denials.
func Refused(kind atalayav1.ConnectorType, reason, message string) Result {
	return Result{IsError: true, Text: fmt.Sprintf("refused by the Atalaya %s connector (%s): %s", kind, reason, message)}
}

// server returns the MCP server of a connector, rebuilt when it changes.
func (s *Server) server(r *http.Request) *mcp.Server {
	name := r.PathValue("name")
	c, err := s.Get(r.Context(), name)
	if err != nil || c.DeletionTimestamp != nil || c.Spec.Type != s.Backend.Type() {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur := s.servers[name]; cur != nil && cur.uid == c.UID && cur.generation == c.Generation {
		return cur.server
	}
	tools, err := s.Backend.Tools(c)
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("connector cannot be served", "connector", name, "error", err.Error())
		}
		delete(s.servers, name)
		return nil
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "atalaya-" + string(s.Backend.Type()) + "-connector/" + name, Version: "v1alpha1"}, nil)
	for _, t := range tools {
		server.AddTool(&mcp.Tool{Name: t.Name, Description: t.Description, InputSchema: t.InputSchema}, s.handler(name))
	}
	if s.servers == nil {
		s.servers = map[string]*served{}
	}
	s.servers[name] = &served{uid: c.UID, generation: c.Generation, server: server}
	return server
}

// handler answers the tool calls of one connector.
func (s *Server) handler(name string) mcp.ToolHandler {
	kind := s.Backend.Type()
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		start := time.Now()
		var result Result
		outcome := "refused"
		// The connector is read again: the call must run against what it is now.
		c, err := s.Get(ctx, name)
		var header http.Header
		if req.Extra != nil {
			header = req.Extra.Header
		}
		caller := Caller{
			Namespace: header.Get(identity.HeaderNamespace), Pod: header.Get(identity.HeaderPod),
			Agent: header.Get(identity.HeaderAgent), Session: header.Get(identity.HeaderSession),
			PolicyID: header.Get(identity.HeaderPolicy),
		}
		switch {
		case err != nil || c.DeletionTimestamp != nil || c.Spec.Type != kind:
			result = Refused(kind, ReasonInvalidConnector, "the connector no longer exists")
		case caller.Namespace == "" || caller.Session == "" || caller.Agent == "":
			// The decision service names the session on every call it lets
			// through: a call without one did not come through it.
			result = Refused(kind, ReasonCallerUnknown, "the call carries no session identity")
		default:
			result = s.Backend.Call(ctx, c, caller, req.Params.Name, req.Params.Arguments)
			if !result.IsError {
				outcome = "executed"
			}
		}
		if s.Metrics != nil {
			s.Metrics.Calls.WithLabelValues(string(kind), name, req.Params.Name, outcome).Inc()
			s.Metrics.Duration.WithLabelValues(string(kind), outcome).Observe(time.Since(start).Seconds())
		}
		return &mcp.CallToolResult{IsError: result.IsError, Content: []mcp.Content{&mcp.TextContent{Text: result.Text}}}, nil
	}
}

// Handler serves MCP (streamable HTTP, stateless) at /connectors/{name}/mcp.
func (s *Server) Handler() http.Handler {
	streamable := mcp.NewStreamableHTTPHandler(s.server, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// The gateway calls by Service name, never localhost.
		DisableLocalhostProtection: true,
	})
	mux := http.NewServeMux()
	mux.HandleFunc("/connectors/{name}/mcp", func(w http.ResponseWriter, r *http.Request) {
		if s.server(r) == nil {
			http.Error(w, "no such connector", http.StatusNotFound)
			return
		}
		streamable.ServeHTTP(w, r)
	})
	return mux
}

// answer encodes what a connector hands back to the agent. Unlike
// json.Marshal it leaves "&", "<" and ">" as they are: the output of a
// command is not HTML.
func answer(v any) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// ReasonStarted is the reason of the record a connector writes before it
// runs something (audit.KindExecutionStarted).
const ReasonStarted = "started"

// announce records that a connector is about to act, before it does: the
// call was allowed, and from here on something happens outside the platform.
// It returns false if the record could not be written, and then nothing must
// run: an execution the trail does not know of must not exist. The record of
// the outcome follows, as a separate event of kind "execution".
func announce(ctx context.Context, sink audit.Sink, e audit.Event, message string) bool {
	e.Kind, e.Decision, e.Reason, e.Message = audit.KindExecutionStarted, audit.Allow, ReasonStarted, message
	e.Attributes = maps.Clone(e.Attributes)
	e.Duration = time.Since(e.Time)
	return sink.Record(context.WithoutCancel(ctx), e) == nil
}

// event starts the audit record of a call.
func event(c *atalayav1.Connector, caller Caller, tool string, start time.Time) audit.Event {
	return audit.Event{
		Time: start, Kind: audit.KindExecution, PolicyID: caller.PolicyID,
		Namespace: caller.Namespace, Pod: caller.Pod, Agent: caller.Agent, Session: caller.Session,
		Connector: c.Name, Method: "tools/call", Tool: tool,
	}
}
