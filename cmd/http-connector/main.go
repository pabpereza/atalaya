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

// Command http-connector offers the connectors of type "http" to agents as
// MCP tools: one per named operation of the connector, and a generic
// "http_request". It runs inside the platform, behind the gateway and the
// decision service, which has already checked the method and the path of
// each call against the grants.
//
// For each call it builds the request again from the arguments (the same
// code the decision service judged it with), reads the connector's
// credential from OpenBao, adds it, sends the request to the connector's
// base URL and nowhere else, and records what was sent and what came back.
package main

import (
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/pabpereza/atalaya/internal/connector"
	"github.com/pabpereza/atalaya/internal/secrets/openbao"
)

func main() {
	var flags connector.Flags
	flags.Register(flag.CommandLine, "atalaya-http-connector")
	timeout := flag.Duration("request-timeout", 30*time.Second, "longest one request may take")
	maxResponse := flag.Int64("max-response-bytes", 256<<10, "bytes of a response returned to the agent")
	flag.Parse()

	os.Exit(connector.Serve(flags, func(log *slog.Logger, reg prometheus.Registerer) (connector.Backend, error) {
		bao, err := openbao.New(flags.OpenBao)
		if err != nil {
			return nil, err
		}
		return &connector.HTTP{Secrets: bao, Audit: flags.AuditTrail("http-connector", log, reg), Timeout: *timeout, MaxResponse: *maxResponse}, nil
	}))
}
