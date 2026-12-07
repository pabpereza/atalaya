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

// Package telemetry sets up OpenTelemetry for the platform's processes and
// names the attributes they share, so that one trace can follow a user's
// message from the BFF to the agent, to the decision on each tool call and
// to each connection the agent opens.
//
// Telemetry is not the audit trail: it may be sampled or lost.
package telemetry

import (
	"context"
	"errors"
	"net/http"
	"os"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Attributes common to spans, logs and audit records. Where OpenTelemetry's
// semantic conventions name something (gen_ai.*, k8s.*, server.*), that name
// is used; the rest are the platform's own.
const (
	AttrSessionID   = "session.id"
	AttrAgentID     = "agent.id"
	AttrPolicyID    = "policy.id"
	AttrDecision    = "decision"
	AttrReason      = "decision.reason"
	AttrConnectorID = "connector.id"
	AttrApprovalID  = "approval.id"
	AttrNamespace   = "k8s.namespace.name"
	AttrPod         = "k8s.pod.name"
	AttrUser        = "enduser.id"

	// GenAI semantic conventions.
	AttrGenAIOperation    = "gen_ai.operation.name"
	AttrGenAIToolName     = "gen_ai.tool.name"
	AttrGenAIToolCallID   = "gen_ai.tool.call.id"
	AttrGenAIAgentName    = "gen_ai.agent.name"
	AttrGenAIRequestModel = "gen_ai.request.model"
	AttrGenAIInputTokens  = "gen_ai.usage.input_tokens"
	AttrGenAIOutputTokens = "gen_ai.usage.output_tokens"
	AttrGenAISeed         = "gen_ai.request.seed"
	AttrGenAITemperature  = "gen_ai.request.temperature"
	AttrGenAIConversation = "gen_ai.conversation.id"
	AttrMCPMethod         = "mcp.method.name"

	// BaggageSession and BaggageNamespace carry the session across process
	// boundaries (W3C baggage) to those that cannot work it out themselves.
	BaggageSession   = "session.id"
	BaggageNamespace = "k8s.namespace.name"
)

// Options of Setup.
type Options struct {
	// Service is the service.name of the process.
	Service string
	// Endpoint of an OTLP/gRPC collector ("http://host:4317"). Empty: the
	// OTEL_EXPORTER_OTLP_ENDPOINT variable; if that is empty too, spans are
	// created (trace identifiers still flow and reach the audit trail) and
	// exported nowhere.
	Endpoint string
	// HTTPEndpoint, instead, exports with OTLP/HTTP to this URL of the
	// traces endpoint, through HTTPClient: what a sandbox uses, whose only
	// way to the collector is the gateway.
	HTTPEndpoint string
	HTTPClient   *http.Client
	// Attributes of the resource, besides the service name.
	Attributes []attribute.KeyValue
}

// Setup installs the global tracer provider and propagators. The returned
// function flushes and stops it.
func Setup(ctx context.Context, o Options) (func(context.Context) error, error) {
	otel.SetTextMapPropagator(Propagator())
	res := resource.NewSchemaless(append([]attribute.KeyValue{attribute.String("service.name", o.Service)}, o.Attributes...)...)
	opts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res), sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample()))}

	var exporter sdktrace.SpanExporter
	var err error
	endpoint := o.Endpoint
	if endpoint == "" {
		endpoint = os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
	}
	switch {
	case o.HTTPEndpoint != "":
		httpOpts := []otlptracehttp.Option{otlptracehttp.WithEndpointURL(o.HTTPEndpoint)}
		if o.HTTPClient != nil {
			httpOpts = append(httpOpts, otlptracehttp.WithHTTPClient(o.HTTPClient))
		}
		exporter, err = otlptracehttp.New(ctx, httpOpts...)
	case endpoint != "":
		exporter, err = otlptracegrpc.New(ctx, otlptracegrpc.WithEndpointURL(endpoint))
	}
	if err != nil {
		return nil, err
	}
	if exporter != nil {
		// Short batches: the lab reads a trace seconds after it happens.
		opts = append(opts, sdktrace.WithBatcher(exporter, sdktrace.WithBatchTimeout(time.Second)))
	}
	provider := sdktrace.NewTracerProvider(opts...)
	otel.SetTracerProvider(provider)
	// Export errors are not worth a log line each: telemetry is best effort.
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	return func(ctx context.Context) error {
		err := provider.Shutdown(ctx)
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}, nil
}

// Propagator is what the platform sends between processes: the W3C trace
// context and baggage.
func Propagator() propagation.TextMapPropagator {
	return propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{})
}

// Tracer returns the tracer of a component.
func Tracer(name string) trace.Tracer { return otel.Tracer("github.com/pabpereza/atalaya/" + name) }

// TraceID returns the trace identifier of the context, or "" if there is none.
func TraceID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.HasTraceID() {
		return ""
	}
	return sc.TraceID().String()
}

// SpanID returns the span identifier of the context, or "".
func SpanID(ctx context.Context) string {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.HasSpanID() {
		return ""
	}
	return sc.SpanID().String()
}

// Extract returns ctx with the trace context and baggage found in headers.
func Extract(ctx context.Context, h http.Header) context.Context {
	return Propagator().Extract(ctx, propagation.HeaderCarrier(h))
}

// Inject writes the trace context and baggage of ctx into headers.
func Inject(ctx context.Context, h http.Header) {
	Propagator().Inject(ctx, propagation.HeaderCarrier(h))
}

// PropagationHeaders are the headers Inject writes; a proxy that forwards a
// request to a third party removes them.
var PropagationHeaders = []string{"traceparent", "tracestate", "baggage"}
