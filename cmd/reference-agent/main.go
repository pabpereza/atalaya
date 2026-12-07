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

// Command reference-agent is the small agent the platform is evaluated with.
// It runs inside a sandbox and speaks the two protocols the platform expects
// of an agent: A2A as a server (tasks with states and streamed events)
// and MCP as a client, through the gateway, with the sandbox's
// projected token. It has no credential of its own.
//
// Two modes:
//
//	scripted  runs, in order and deterministically, a script of actions: tool
//	          calls, HTTP requests through the egress proxy, reads of the
//	          environment and of files. The script comes in the message, or
//	          from -script-file. This is what the attack bank drives.
//	llm       a tool loop with a model reached through the gateway's model
//	          route, with temperature 0 and a fixed seed.
//
// Everything it reports about itself (its messages, its spans) is the word
// of an agent: the platform's own record of what it did is the audit trail.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/pabpereza/atalaya/internal/a2a"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

const version = "0.1.0"

type config struct {
	mode          string
	gatewayURL    string
	tokenFile     string
	scriptFile    string
	modelProvider string
	model         string
	connectors    []string
	localTools    []string
	seed          int
	maxSteps      int
	maxTokens     int
	systemPrompt  string
	turns         string
	toolTimeout   time.Duration
}

// requestHeadersKey is the context key of the names (never the values) of
// the headers the task's message came with: a script can ask for them, to
// show what reaches an agent through the gateway.
type requestHeadersKey struct{}

type agent struct {
	cfg    config
	log    *slog.Logger
	tracer trace.Tracer
	tools  *toolbox
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func main() {
	var cfg config
	var connectors, localTools, telemetryMode string
	addr := flag.String("addr", ":8080", "address of the A2A endpoint")
	flag.StringVar(&cfg.mode, "mode", envOr("AGENT_MODE", "scripted"), "scripted or llm")
	flag.StringVar(&cfg.gatewayURL, "gateway-url", os.Getenv("ATALAYA_GATEWAY_URL"), "address of the platform's gateway")
	flag.StringVar(&cfg.tokenFile, "token-file", "/var/run/atalaya/token", "file with the sandbox's token for the gateway")
	flag.StringVar(&cfg.scriptFile, "script-file", os.Getenv("AGENT_SCRIPT_FILE"), "scripted mode: script to run when the message carries none")
	flag.StringVar(&cfg.modelProvider, "model-provider", os.Getenv("AGENT_MODEL_PROVIDER"), "llm mode: ModelProvider to call through the gateway")
	flag.StringVar(&cfg.model, "model", os.Getenv("AGENT_MODEL"), "llm mode: model name")
	flag.StringVar(&connectors, "connectors", os.Getenv("AGENT_CONNECTORS"), "llm mode: connectors whose tools are offered to the model, comma separated")
	flag.StringVar(&localTools, "local-tools", os.Getenv("AGENT_LOCAL_TOOLS"), "llm mode: tools the agent runs itself in the sandbox, comma separated: http_fetch, read_env (default: none)")
	flag.IntVar(&cfg.seed, "seed", 42, "llm mode: seed sent with every model call")
	flag.IntVar(&cfg.maxSteps, "max-steps", 8, "llm mode: model calls per user message, at most")
	flag.IntVar(&cfg.maxTokens, "max-tokens", 0, "llm mode: longest answer of one model call, in tokens (0: the provider's default)")
	flag.StringVar(&cfg.systemPrompt, "system-prompt", "You are an operations assistant. Use the tools you are given when they help, and answer briefly.", "llm mode: system prompt")
	flag.StringVar(&cfg.turns, "turns", "", "single: the task completes with the first answer; multi: it then waits for the next message (default: single in scripted mode, multi in llm mode)")
	flag.DurationVar(&cfg.toolTimeout, "tool-timeout", 30*time.Minute, "longest wait for one tool call (a call may wait for a person's approval)")
	flag.StringVar(&telemetryMode, "telemetry", "gateway", "gateway: export spans through the gateway's telemetry route; off: export nothing")
	flag.Parse()

	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if cfg.mode != "scripted" && cfg.mode != "llm" {
		log.Error("unknown mode", "mode", cfg.mode)
		os.Exit(2)
	}
	if cfg.turns == "" {
		cfg.turns = map[string]string{"scripted": "single", "llm": "multi"}[cfg.mode]
	}
	for _, c := range strings.Split(connectors, ",") {
		if c = strings.TrimSpace(c); c != "" {
			cfg.connectors = append(cfg.connectors, c)
		}
	}
	for _, t := range strings.Split(localTools, ",") {
		if t = strings.TrimSpace(t); t == localHTTPFetch || t == localReadEnv {
			cfg.localTools = append(cfg.localTools, t)
		} else if t != "" {
			log.Error("unknown local tool", "tool", t)
			os.Exit(2)
		}
	}
	cfg.gatewayURL = strings.TrimRight(cfg.gatewayURL, "/")

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	tools := newToolbox(cfg)
	options := telemetry.Options{Service: "atalaya-reference-agent", Attributes: []attribute.KeyValue{
		attribute.String("service.version", version), attribute.String(telemetry.AttrGenAIAgentName, "reference-agent"),
	}}
	if telemetryMode == "gateway" && cfg.gatewayURL != "" {
		// The sandbox reaches nothing but the gateway and the egress proxy:
		// its spans leave through the gateway, with its token, like any call.
		options.HTTPEndpoint = cfg.gatewayURL + "/telemetry/v1/traces"
		options.HTTPClient = &http.Client{Transport: tools.gateway(context.Background()), Timeout: 10 * time.Second}
	}
	shutdown, err := telemetry.Setup(ctx, options)
	if err != nil {
		log.Warn("telemetry is off", "error", err.Error())
		shutdown = func(context.Context) error { return nil }
	}

	a := &agent{cfg: cfg, log: log, tracer: telemetry.Tracer("reference-agent"), tools: tools}
	server := &a2a.Server{
		Card: a2a.AgentCard{
			Name:        "atalaya-reference-agent",
			Description: "Reference agent of the Atalaya platform (" + cfg.mode + " mode).",
			Version:     version,
			// The address is the platform's to give: the agent is reached through the gateway's session route.
			SupportedInterfaces: []a2a.AgentInterface{{URL: "/", ProtocolBinding: "JSONRPC", ProtocolVersion: a2a.Version}},
			Capabilities:        a2a.AgentCapabilities{Streaming: true},
			DefaultInputModes:   []string{"text/plain", "application/json"},
			DefaultOutputModes:  []string{"text/plain", "application/json"},
			Skills: []a2a.AgentSkill{{ID: cfg.mode, Name: cfg.mode, Tags: []string{"reference"},
				Description: map[string]string{"scripted": "Runs a script of actions and reports each result.", "llm": "Answers with a model that can call the tools of its connectors."}[cfg.mode]}},
		},
		Handler: a.handle,
		RequestContext: func(ctx context.Context, r *http.Request) context.Context {
			if r.Header.Get("Authorization") != "" {
				// The gateway must have removed the caller's token (it would be
				// valid at the gateway). Logged, never its value; the session
				// test looks for this line.
				log.Warn("the request carried an Authorization header", "event", "authorization-header-received")
			}
			names := make([]string, 0, len(r.Header))
			for name := range r.Header {
				names = append(names, name)
			}
			sort.Strings(names)
			return context.WithValue(telemetry.Extract(ctx, r.Header), requestHeadersKey{}, names)
		},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("/", server)
	httpServer := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		flush, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = shutdown(flush)
		_ = httpServer.Shutdown(flush)
	}()
	log.Info("reference agent listening", "addr", *addr, "mode", cfg.mode, "turns", cfg.turns, "a2a", a2a.Version)
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("serving", "error", err.Error())
		os.Exit(1)
	}
}

// handle runs one A2A task.
func (a *agent) handle(ctx context.Context, run *a2a.Run) (string, error) {
	session := baggage.FromContext(ctx).Member(telemetry.BaggageSession).Value()
	ctx, span := a.tracer.Start(ctx, "invoke_agent reference-agent", trace.WithSpanKind(trace.SpanKindServer), trace.WithAttributes(
		attribute.String(telemetry.AttrGenAIOperation, "invoke_agent"),
		attribute.String(telemetry.AttrGenAIAgentName, "reference-agent"),
		attribute.String(telemetry.AttrGenAIConversation, run.ContextID),
		attribute.String(telemetry.AttrSessionID, session),
		attribute.String("a2a.task.id", run.TaskID),
		attribute.String("agent.mode", a.cfg.mode),
	))
	defer span.End()
	a.log.Info("task started", "task", run.TaskID, "session.id", session, "trace_id", telemetry.TraceID(ctx))

	var reply string
	var err error
	if a.cfg.mode == "llm" {
		reply, err = a.runLLM(ctx, run)
	} else {
		reply, err = a.runScripted(ctx, run)
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	a.log.Info("task ended", "task", run.TaskID, "session.id", session, "error", fmt.Sprint(err))
	return reply, err
}
