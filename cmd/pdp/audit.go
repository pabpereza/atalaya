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
	"flag"
	"log/slog"
	"net/http"
	"os"

	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/grpc"
	"sigs.k8s.io/controller-runtime/pkg/client"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/gateway/agentgateway/extmcp"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// auditMode says where the audit trail is kept. With "postgres" a
// call whose record cannot be written to the database is denied: the
// decision service fails closed on its audit trail.
var auditMode = flag.String("audit", audit.ModeLog, "where the audit trail is kept: \"log\" (the process's output only) or \"postgres\" (the database named by "+audit.DSNEnvVar+", with a copy in the output)")

// AnnotationDecidedBy is written by the API server (config/admission) on a
// ToolApproval when somebody sets its decision: who did.
const AnnotationDecidedBy = "atalaya.dev/decided-by"

// newAuditTrail builds the audit trail of the decision service and sets up
// its tracing. Every record goes, in this order, through:
//   - the name of the person behind an approval, read from the ToolApproval;
//   - the span of the call, which gets the decision and its rule (telemetry);
//   - the trail itself: the database if configured, and stdout always, one
//     JSON object per line (everything else the process logs goes to stderr).
func newAuditTrail(ctx context.Context, log *slog.Logger, reg prometheus.Registerer, reader client.Reader) audit.Sink {
	if _, err := telemetry.Setup(ctx, telemetry.Options{Service: "atalaya-pdp"}); err != nil {
		log.Warn("tracing is off", "error", err.Error())
	}
	sink, _, err := audit.Open(ctx, *auditMode, "pdp", os.Stdout, reg)
	if err != nil {
		log.Error("audit trail not available: calls will be denied until it is", "error", err.Error())
	} else {
		log.Info("audit trail", "mode", *auditMode)
	}
	return approver{reader: reader, next: audit.Traced(sink)}
}

// approver completes the records of decided approvals with who decided.
type approver struct {
	reader client.Reader
	next   audit.Sink
}

func (a approver) Record(ctx context.Context, e audit.Event) error {
	if e.Kind == audit.KindDecision && e.Approval != "" && e.Approver == "" && e.Namespace != "" {
		var ta atalayav1.ToolApproval
		if err := a.reader.Get(ctx, client.ObjectKey{Namespace: e.Namespace, Name: e.Approval}, &ta); err == nil {
			e.Approver = ta.Annotations[AnnotationDecidedBy]
		}
	}
	return a.next.Record(ctx, e)
}

// tracing is the gRPC option that gives every consultation of the gateway
// its span, continuing the trace of the agent's call when the gateway
// forwards its trace context (the "traceparent" header, inside the message).
func tracing() grpc.ServerOption {
	return grpc.ChainUnaryInterceptor(telemetry.UnaryServerSpan(telemetry.Tracer("pdp"), func(req any) http.Header {
		in, ok := req.(*extmcp.McpRequest)
		if !ok {
			return nil
		}
		h := http.Header{}
		for _, header := range in.GetHeaders() {
			h.Add(header.GetKey(), string(header.GetValue()))
		}
		return h
	}))
}
