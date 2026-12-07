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
	"io"
	"log/slog"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"

	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/telemetry"
)

// auditMode says where the proxy's decisions are kept.
//
// "log": in the proxy's own log only (one "decision" line per request), as
// whoever collects it keeps it.
//
// "postgres": also in the audit database, and before the decision takes
// effect. The proxy then fails closed on its audit trail, like the decision
// service: a connection that policy allows and that cannot be recorded is
// refused with 503 and the reason audit-unavailable. Denials are returned as
// they are (nothing leaves the sandbox either way) and stay in the log. The
// "closed" line of a connection, with its byte counts, is telemetry and is
// only logged.
var auditMode = flag.String("audit", audit.ModeLog, "where decisions are kept: \"log\" (the proxy's log only) or \"postgres\" (also the database named by "+audit.DSNEnvVar+"; connections that cannot be recorded are refused)")

// auditTrail returns the trail of the proxy, or nil in log mode.
func auditTrail(ctx context.Context, log *slog.Logger, reg prometheus.Registerer) audit.Sink {
	if *auditMode == audit.ModeLog {
		return nil
	}
	// No copy on stdout: the proxy's own decision line is that copy.
	sink, _, err := audit.Open(ctx, *auditMode, "egress-proxy", io.Discard, reg)
	if err != nil {
		log.Error("audit trail not available: connections will be refused until it is", "error", err.Error())
	} else {
		log.Info("audit trail", "mode", *auditMode)
	}
	return sink
}

// tracer sets up tracing for the proxy.
func tracer(ctx context.Context, log *slog.Logger) trace.Tracer {
	if _, err := telemetry.Setup(ctx, telemetry.Options{Service: "atalaya-egress-proxy"}); err != nil {
		log.Warn("tracing is off", "error", err.Error())
	}
	return telemetry.Tracer("egress-proxy")
}
