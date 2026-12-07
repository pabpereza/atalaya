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

package connector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/types"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/policy"
	"github.com/pabpereza/atalaya/internal/secrets"
	"github.com/pabpereza/atalaya/internal/sshexec"
)

// SSHTool is the one tool of an ssh connector.
const SSHTool = "exec"

// SSH runs the "exec" tool of the ssh connectors.
type SSH struct {
	Runner *sshexec.Runner
	Audit  audit.Sink
	// Issuance observes how long the certificate authority takes to sign.
	Issuance prometheus.Histogram

	mu       sync.Mutex
	policies map[types.UID]compiledSSH
}

type compiledSSH struct {
	generation int64
	policy     *sshexec.Policy
	err        error
}

var _ Backend = (*SSH)(nil)

func (b *SSH) Type() atalayav1.ConnectorType { return atalayav1.ConnectorSSH }

// policy compiles the connector once per generation.
func (b *SSH) policy(c *atalayav1.Connector) (*sshexec.Policy, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cur, ok := b.policies[c.UID]; ok && cur.generation == c.Generation {
		return cur.policy, cur.err
	}
	p, err := sshexec.Compile(c.Spec.SSH)
	if b.policies == nil {
		b.policies = map[types.UID]compiledSSH{}
	}
	b.policies[c.UID] = compiledSSH{generation: c.Generation, policy: p, err: err}
	return p, err
}

func (b *SSH) Tools(c *atalayav1.Connector) ([]Tool, error) {
	if _, err := b.policy(c); err != nil {
		return nil, err
	}
	hosts := append([]string(nil), c.Spec.SSH.Hosts...)
	binaries, seen := []string{}, map[string]bool{}
	for _, cmd := range c.Spec.SSH.Commands {
		if !seen[cmd.Binary] {
			seen[cmd.Binary] = true
			binaries = append(binaries, cmd.Binary)
		}
	}
	description := "Run one allow-listed command on a host over SSH, without a shell and without a terminal: " +
		"the command is a binary and its argument vector, never a command line (pipes, redirections and \";\" are not interpreted)."
	if c.Spec.Description != "" {
		description = c.Spec.Description + ". " + description
	}
	return []Tool{{
		Name: SSHTool, Description: description,
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"host":    map[string]any{"type": "string", "enum": hosts, "description": "Host to run the command on."},
				"command": map[string]any{"type": "string", "enum": binaries, "description": "Binary to run."},
				"args":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Arguments, one per element."},
			},
			"required":             []string{"host", "command"},
			"additionalProperties": false,
		},
	}}, nil
}

// execArguments decodes the arguments of "exec" strictly.
func execArguments(raw json.RawMessage) (sshexec.Request, error) {
	var req sshexec.Request
	args, err := policy.ParseArguments(raw)
	if err != nil {
		return req, err
	}
	for k, v := range args {
		switch k {
		case "host":
			s, ok := v.(string)
			if !ok {
				return req, errors.New("host must be a string")
			}
			req.Host = s
		case "command":
			s, ok := v.(string)
			if !ok {
				return req, errors.New("command must be a string")
			}
			req.Command = s
		case "args":
			list, ok := v.([]any)
			if !ok && v != nil {
				return req, errors.New("args must be a list of strings")
			}
			for _, item := range list {
				s, ok := item.(string)
				if !ok {
					return req, errors.New("args must be a list of strings")
				}
				req.Args = append(req.Args, s)
			}
		default:
			return req, fmt.Errorf("unknown argument %q", k)
		}
	}
	return req, nil
}

func (b *SSH) Call(ctx context.Context, c *atalayav1.Connector, caller Caller, tool string, arguments json.RawMessage) Result {
	start := time.Now()
	e := event(c, caller, tool, start)
	e.Attributes = map[string]any{}
	// refuse records the refusal and answers with it.
	refuse := func(reason, message string) Result {
		e.Decision, e.Reason, e.Message = audit.Deny, reason, message
		e.Duration = time.Since(start)
		if err := b.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
			return Refused(b.Type(), ReasonAuditUnavailable, "the refusal could not be recorded")
		}
		return Refused(b.Type(), reason, message)
	}

	if tool != SSHTool {
		return refuse(sshexec.ReasonBadRequest, "ssh connectors only offer the tool \"exec\"")
	}
	p, err := b.policy(c)
	if err != nil {
		return refuse(ReasonInvalidConnector, err.Error())
	}
	req, err := execArguments(arguments)
	if err != nil {
		return refuse(sshexec.ReasonBadRequest, err.Error())
	}
	e.Attributes["ssh.host"], e.Attributes["ssh.user"] = req.Host, p.User
	e.Attributes["process.command_args"] = append([]string{req.Command}, req.Args...)
	argv, err := p.Validate(req)
	if err != nil {
		var refusal *sshexec.Refusal
		if errors.As(err, &refusal) {
			return refuse(refusal.Reason, refusal.Message)
		}
		return refuse(sshexec.ReasonBadRequest, err.Error())
	}

	// The key ID travels in the certificate and shows up in the host's own
	// logs: it ties what the host saw to the session.
	keyID := fmt.Sprintf("atalaya:%s:%s/%s", c.Name, caller.Namespace, caller.Session)
	e.CredentialRef = secrets.Describe(c.Spec.SSH.Auth.SecretRef)
	// Recorded before anything happens: no certificate is asked for and no
	// connection is made unless the trail already says it is about to be.
	if !announce(ctx, b.Audit, e, fmt.Sprintf("about to run %q on %s as %s", argv, req.Host, p.User)) {
		return Refused(b.Type(), ReasonAuditUnavailable, "the execution could not be recorded: nothing was run")
	}
	res, err := b.Runner.Run(ctx, p, req.Host, argv, keyID)
	if b.Issuance != nil && res.Issuance > 0 {
		b.Issuance.Observe(res.Issuance.Seconds())
	}
	e.Attributes["ssh.certificate.issuance_ms"] = float64(res.Issuance.Microseconds()) / 1000
	if res.CertSerial != 0 {
		e.Attributes["ssh.certificate.serial"] = res.CertSerial
		e.Attributes["ssh.certificate.key_id"] = res.CertKeyID
		e.Attributes["ssh.certificate.principal"] = p.Principal
		e.Attributes["ssh.certificate.valid_before"] = res.CertValidBefore.UTC().Format(time.RFC3339)
	}
	if err != nil {
		reason := ReasonUpstream
		var failure *sshexec.Failure
		if errors.As(err, &failure) {
			switch failure.Stage {
			case "certificate":
				reason = ReasonCredential
			case "host-key":
				reason = "host-key-mismatch"
			}
		}
		return refuse(reason, err.Error())
	}

	e.Decision, e.Reason = audit.Allow, ReasonAllowed
	e.Duration = res.Duration
	e.Attributes["process.exit.code"] = res.ExitCode
	e.Attributes["output.bytes"] = res.OutputBytes
	e.Attributes["output.sha256"] = res.OutputSHA256
	e.Attributes["stderr.bytes"] = res.StderrBytes
	e.Attributes["output.truncated"] = res.Truncated
	e.Attributes["timed_out"] = res.TimedOut
	e.Message = fmt.Sprintf("ran %q on %s as %s: exit %d, %d bytes of output (sha256 %s), certificate serial %d",
		argv, req.Host, p.User, res.ExitCode, res.OutputBytes, res.OutputSHA256, res.CertSerial)
	if err := b.Audit.Record(context.WithoutCancel(ctx), e); err != nil {
		// It ran, but nobody would know what the agent learned: keep the output.
		return Refused(b.Type(), ReasonAuditUnavailable, "the command ran, but the execution could not be recorded; its output is withheld")
	}
	return Result{Text: answer(map[string]any{
		"exitCode": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr,
		"truncated": res.Truncated, "timedOut": res.TimedOut,
	})}
}
