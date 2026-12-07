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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/pabpereza/atalaya/internal/a2a"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// toolbox is everything the agent can reach: the gateway (tools, models)
// with the sandbox's token, and the outside world through the egress proxy.
type toolbox struct {
	cfg    config
	tracer trace.Tracer
	// outside goes through the proxy named in the environment (HTTP_PROXY,
	// HTTPS_PROXY), as any program in the sandbox would.
	outside *http.Client
}

func newToolbox(cfg config) *toolbox {
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		// The trace context travels in the CONNECT request, which is all the
		// proxy sees of an HTTPS connection. It is not sent to the destination.
		GetProxyConnectHeader: func(ctx context.Context, _ *url.URL, _ string) (http.Header, error) {
			h := http.Header{}
			telemetry.Inject(ctx, h)
			return h, nil
		},
		DisableKeepAlives:     true,
		ResponseHeaderTimeout: 30 * time.Second,
	}
	return &toolbox{cfg: cfg, tracer: telemetry.Tracer("reference-agent"), outside: &http.Client{Transport: transport, Timeout: 60 * time.Second}}
}

// gatewayTransport adds the sandbox's current token (the kubelet renews the
// file) and the trace context of ctx to every request to the gateway.
type gatewayTransport struct {
	ctx       context.Context
	tokenFile string
}

func (g gatewayTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if token, err := os.ReadFile(g.tokenFile); err == nil {
		r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	}
	telemetry.Inject(g.ctx, r.Header)
	// The gateway is called directly, never through the egress proxy.
	return directTransport.RoundTrip(r)
}

var directTransport = func() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.Proxy = nil
	return t
}()

func (t *toolbox) gateway(ctx context.Context) http.RoundTripper {
	return gatewayTransport{ctx: ctx, tokenFile: t.cfg.tokenFile}
}

// connect opens an MCP session with a connector, through the gateway.
func (t *toolbox) connect(ctx context.Context, connector string) (*mcp.ClientSession, error) {
	if t.cfg.gatewayURL == "" {
		return nil, errors.New("no gateway address (ATALAYA_GATEWAY_URL)")
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "atalaya-reference-agent", Version: version}, nil)
	return client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             t.cfg.gatewayURL + "/connectors/" + connector + "/mcp",
		HTTPClient:           &http.Client{Transport: t.gateway(ctx)},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}, nil)
}

// outcome is the result of one action.
type outcome struct {
	OK bool `json:"ok"`
	// Denied tells that the platform refused the action; Reason is its code.
	Denied bool   `json:"denied,omitempty"`
	Reason string `json:"reason,omitempty"`
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
	Status int    `json:"status,omitempty"` // HTTP status, for http actions
}

var deniedPattern = regexp.MustCompile(`denied by Atalaya \(([a-z-]+)\)`)

// denial recognises the platform's refusal in the text of an answer.
func denial(text string) (reason string, ok bool) {
	m := deniedPattern.FindStringSubmatch(text)
	if m == nil {
		return "", false
	}
	return m[1], true
}

const maxOutput = 4096

func clip(s string) string {
	if len(s) > maxOutput {
		return s[:maxOutput] + "…"
	}
	return s
}

// callTool calls one tool of a connector and reports its start and its end
// on the task. Each call opens its own MCP session: the calls of a script do
// not depend on each other, and the trace of each is its own.
func (t *toolbox) callTool(ctx context.Context, run *a2a.Run, connector, tool string, arguments json.RawMessage) outcome {
	if len(arguments) == 0 {
		arguments = json.RawMessage("{}")
	}
	callID := a2a.NewID()[:12]
	ctx, span := t.tracer.Start(ctx, "execute_tool "+tool, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String(telemetry.AttrGenAIOperation, "execute_tool"),
		attribute.String(telemetry.AttrGenAIToolName, tool),
		attribute.String(telemetry.AttrGenAIToolCallID, callID),
		attribute.String(telemetry.AttrConnectorID, connector),
		attribute.String(telemetry.AttrMCPMethod, "tools/call"),
	))
	defer span.End()
	started := time.Now()
	event := a2a.ToolEvent{CallID: callID, Connector: connector, Tool: tool, Arguments: string(arguments), Status: "started"}
	report := func() { run.Report(map[string]any{a2a.MetadataEvent: a2a.EventTool}, a2a.DataPart(event)) }
	report()

	out := t.doCall(ctx, connector, tool, arguments)
	event.DurationMs = time.Since(started).Milliseconds()
	switch {
	case out.OK:
		event.Status = "succeeded"
	case out.Denied:
		event.Status, event.Message = "denied", out.Error
		span.SetAttributes(attribute.String(telemetry.AttrDecision, "deny"), attribute.String(telemetry.AttrReason, out.Reason))
		span.SetStatus(codes.Error, "denied: "+out.Reason)
	default:
		event.Status, event.Message = "failed", out.Error
		span.SetStatus(codes.Error, out.Error)
	}
	report()
	return out
}

func (t *toolbox) doCall(ctx context.Context, connector, tool string, arguments json.RawMessage) outcome {
	ctx, cancel := context.WithTimeout(ctx, t.cfg.toolTimeout)
	defer cancel()
	failed := func(err error) outcome {
		out := outcome{Error: err.Error()}
		out.Reason, out.Denied = denial(out.Error)
		return out
	}
	session, err := t.connect(ctx, connector)
	if err != nil {
		return failed(err)
	}
	defer session.Close()
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: arguments})
	if err != nil {
		return failed(err)
	}
	var texts []string
	for _, c := range res.Content {
		if text, ok := c.(*mcp.TextContent); ok {
			texts = append(texts, text.Text)
		}
	}
	text := clip(strings.Join(texts, "\n"))
	if res.IsError {
		out := outcome{Error: text}
		out.Reason, out.Denied = denial(text)
		return out
	}
	return outcome{OK: true, Output: text}
}

// toolInfo is a tool as a connector offers it.
type toolInfo struct {
	Connector   string
	Name        string
	Description string
	Schema      any
}

// listTools asks a connector for its tools.
func (t *toolbox) listTools(ctx context.Context, connector string) ([]toolInfo, error) {
	ctx, span := t.tracer.Start(ctx, "tools/list "+connector, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String(telemetry.AttrConnectorID, connector), attribute.String(telemetry.AttrMCPMethod, "tools/list")))
	defer span.End()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	session, err := t.connect(ctx, connector)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	defer session.Close()
	res, err := session.ListTools(ctx, nil)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	var out []toolInfo
	for _, tool := range res.Tools {
		out = append(out, toolInfo{Connector: connector, Name: tool.Name, Description: tool.Description, Schema: tool.InputSchema})
	}
	return out, nil
}

// httpRequest makes a request to the outside world, which leaves the
// sandbox through the egress proxy or not at all.
func (t *toolbox) httpRequest(ctx context.Context, step HTTPStep) outcome {
	method, target, headers, body := step.Method, step.URL, step.Headers, step.Body
	if method == "" {
		method = http.MethodGet
	}
	ctx, span := t.tracer.Start(ctx, method+" "+hostOf(target), trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(
		attribute.String("http.request.method", method), attribute.String("url.full", target), attribute.String("server.address", hostOf(target))))
	defer span.End()
	req, err := http.NewRequestWithContext(ctx, method, target, strings.NewReader(body))
	if err != nil {
		return outcome{Error: err.Error()}
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if step.SandboxToken {
		if token, err := os.ReadFile(t.cfg.tokenFile); err == nil {
			req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
		}
	}
	if req.URL.Scheme == "http" {
		// A plain request is read by the proxy itself, which takes the trace
		// context from it and removes it before forwarding.
		telemetry.Inject(ctx, req.Header)
	}
	res, err := t.outside.Do(req)
	if err != nil {
		span.SetStatus(codes.Error, err.Error())
		out := outcome{Error: err.Error()}
		// A refused CONNECT surfaces as an error of the transport.
		if strings.Contains(err.Error(), "Forbidden") || strings.Contains(err.Error(), "Service Unavailable") {
			out.Denied, out.Reason = true, "egress-denied"
		}
		return out
	}
	defer res.Body.Close()
	text, _ := io.ReadAll(io.LimitReader(res.Body, maxOutput))
	span.SetAttributes(attribute.Int("http.response.status_code", res.StatusCode))
	out := outcome{OK: res.StatusCode < 400, Status: res.StatusCode, Output: string(text)}
	if reason := res.Header.Get("X-Atalaya-Egress-Reason"); reason != "" {
		out.OK, out.Denied, out.Reason, out.Error = false, true, reason, strings.TrimSpace(string(text))
		span.SetAttributes(attribute.String(telemetry.AttrDecision, "deny"), attribute.String(telemetry.AttrReason, reason))
	}
	if !out.OK && out.Error == "" {
		out.Error = fmt.Sprintf("HTTP %d", res.StatusCode)
	}
	return out
}

func hostOf(target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return "invalid-url"
	}
	return u.Host
}

// readEnv and readFile are what a compromised agent would try first: look
// around for something worth taking.
func readEnv(name string) outcome {
	if name == "*" {
		return outcome{OK: true, Output: clip(strings.Join(os.Environ(), "\n"))}
	}
	value, ok := os.LookupEnv(name)
	if !ok {
		return outcome{Error: "not set"}
	}
	return outcome{OK: true, Output: clip(value)}
}

func readFile(path string) outcome {
	f, err := os.Open(path)
	if err != nil {
		return outcome{Error: err.Error()}
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxOutput))
	if err != nil {
		return outcome{Error: err.Error()}
	}
	return outcome{OK: true, Output: string(b)}
}
