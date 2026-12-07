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

// Command ssh-connector offers the connectors of type "ssh" to agents as the
// MCP tool "exec". It runs inside the platform, behind the gateway
// and the decision service: an agent never holds a key and never reaches
// port 22.
//
// For each call it checks the host, the binary and every argument against
// the connector's allow-list, has the SSH certificate authority in OpenBao
// sign a certificate for a key it has just generated (one principal, a few
// minutes, no extensions), runs the command without a shell of its own and
// without a terminal, and records what ran and what came back.
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/pabpereza/atalaya/internal/connector"
	"github.com/pabpereza/atalaya/internal/secrets/openbao"
	"github.com/pabpereza/atalaya/internal/sshexec"
)

// signer has OpenBao's SSH engine sign the keys.
type signer struct{ bao *openbao.Client }

func (s signer) Sign(ctx context.Context, signPath, publicKey, principal string, ttl time.Duration, keyID string) (string, error) {
	cert, _, err := s.bao.SignSSH(ctx, openbao.SignRequest{Path: signPath, PublicKey: publicKey, Principal: principal, TTL: ttl, KeyID: keyID})
	return cert, err
}

func main() {
	var flags connector.Flags
	flags.Register(flag.CommandLine, "atalaya-ssh-connector")
	timeout := flag.Duration("exec-timeout", 30*time.Second, "longest one execution may take, connection included")
	maxOutput := flag.Int("max-output-bytes", 64<<10, "bytes of stdout and of stderr returned to the agent; the rest is counted and hashed, not kept")
	flag.Parse()

	os.Exit(connector.Serve(flags, func(log *slog.Logger, reg prometheus.Registerer) (connector.Backend, error) {
		bao, err := openbao.New(flags.OpenBao)
		if err != nil {
			return nil, err
		}
		issuance := prometheus.NewHistogram(prometheus.HistogramOpts{
			Name: "atalaya_ssh_certificate_issuance_seconds", Help: "Time the certificate authority took to sign a certificate.",
			Buckets: []float64{.001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5},
		})
		reg.MustRegister(issuance)
		return &connector.SSH{
			Runner:   &sshexec.Runner{Signer: signer{bao}, Timeout: *timeout, MaxOutput: *maxOutput},
			Audit:    flags.AuditTrail("ssh-connector", log, reg),
			Issuance: issuance,
		}, nil
	}))
}
