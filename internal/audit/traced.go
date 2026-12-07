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

package audit

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Traced copies what each record says onto the span of the request it
// belongs to (the one in the context given to Record), so that the trace of
// a call shows the decision on it and the rule behind it. The record itself
// goes to next unchanged: the span is telemetry, next is the trail.
func Traced(next Sink) Sink { return traced{next} }

type traced struct{ next Sink }

func (t traced) Record(ctx context.Context, e Event) error {
	if span := trace.SpanFromContext(ctx); span.IsRecording() {
		attrs := []attribute.KeyValue{
			attribute.String("decision", e.Decision),
			attribute.String("decision.reason", e.Reason),
			attribute.String("policy.id", e.PolicyID),
			attribute.String("session.id", e.Session),
			attribute.String("agent.id", e.Agent),
			attribute.String("k8s.namespace.name", e.Namespace),
		}
		optional := func(key, value string) {
			if value != "" {
				attrs = append(attrs, attribute.String(key, value))
			}
		}
		optional("connector.id", e.Connector)
		optional("mcp.method.name", e.Method)
		optional("gen_ai.tool.name", e.Tool)
		optional("approval.id", e.Approval)
		optional("server.address", e.DestinationHost)
		if e.DestinationPort != 0 {
			attrs = append(attrs, attribute.Int("server.port", e.DestinationPort))
		}
		if e.Kind == KindDecision {
			span.SetAttributes(attrs...)
		}
		// Every record is also an event of the span: a held call has two.
		span.AddEvent("audit."+e.Kind, trace.WithAttributes(attrs...))
	}
	return t.next.Record(ctx, e)
}
