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

package sshexec

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

// Signer has the certificate authority sign a public key for one principal.
type Signer interface {
	// Sign returns a user certificate in authorized_keys format.
	Sign(ctx context.Context, signPath, publicKey, principal string, ttl time.Duration, keyID string) (certificate string, err error)
}

// Runner runs validated commands.
type Runner struct {
	Signer Signer
	// Timeout of one execution, connection included; MaxOutput is how many
	// bytes of each of stdout and stderr are kept.
	Timeout   time.Duration
	MaxOutput int
	// Dial is replaceable in tests.
	Dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

// Result of one execution.
type Result struct {
	// ExitCode of the command; -1 if it ended without one (killed, timed out).
	ExitCode       int
	Stdout, Stderr string
	// Truncated: the output was longer than what is kept.
	Truncated bool
	TimedOut  bool
	// OutputBytes and OutputSHA256 cover everything the command wrote to
	// stdout, kept or not; StderrBytes counts what it wrote to stderr.
	OutputBytes  int64
	OutputSHA256 string
	StderrBytes  int64
	// Duration of the whole execution; Issuance is the part spent getting the certificate.
	Duration, Issuance time.Duration
	// The certificate used.
	CertSerial      uint64
	CertKeyID       string
	CertValidBefore time.Time
}

// Failure is an execution that could not happen. Stage says where it stopped.
type Failure struct {
	Stage string // "certificate", "connect", "host-key", "session"
	Err   error
}

func (f *Failure) Error() string { return f.Stage + ": " + f.Err.Error() }
func (f *Failure) Unwrap() error { return f.Err }

// capped keeps the first max bytes written and counts and hashes all of them.
type capped struct {
	mu    sync.Mutex
	max   int
	buf   []byte
	total int64
	sum   hash.Hash
}

func (c *capped) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total += int64(len(p))
	c.sum.Write(p)
	if room := c.max - len(c.buf); room > 0 {
		c.buf = append(c.buf, p[:min(room, len(p))]...)
	}
	return len(p), nil
}

// Run executes an argument vector, already validated by the policy, on a
// host of the connector: a fresh key, a certificate for it that lasts the
// connector's TTL, one connection, one command, no terminal.
func (r *Runner) Run(ctx context.Context, p *Policy, host string, argv []string, keyID string) (Result, error) {
	start := time.Now()
	res := Result{ExitCode: -1, CertKeyID: keyID}
	timeout := r.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	// The key lives in this function only: it is never written anywhere.
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return res, &Failure{"certificate", err}
	}
	keySigner, err := ssh.NewSignerFromKey(private)
	if err != nil {
		return res, &Failure{"certificate", err}
	}
	sshPublic, err := ssh.NewPublicKey(public)
	if err != nil {
		return res, &Failure{"certificate", err}
	}
	signed, err := r.Signer.Sign(ctx, p.SignPath, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sshPublic))), p.Principal, p.TTL, keyID)
	res.Issuance = time.Since(start)
	if err != nil {
		return res, &Failure{"certificate", err}
	}
	parsed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(signed))
	if err != nil {
		return res, &Failure{"certificate", fmt.Errorf("the certificate authority returned something that is not a certificate: %w", err)}
	}
	cert, ok := parsed.(*ssh.Certificate)
	if !ok || cert.CertType != ssh.UserCert {
		return res, &Failure{"certificate", errors.New("the certificate authority returned something that is not a user certificate")}
	}
	// What was asked for is what must come back: one principal, no extensions
	// (no terminal, no forwarding), and a short life.
	if len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != p.Principal {
		return res, &Failure{"certificate", fmt.Errorf("the certificate is for principals %v, want only %s", cert.ValidPrincipals, p.Principal)}
	}
	if len(cert.Extensions) != 0 {
		return res, &Failure{"certificate", errors.New("the certificate carries extensions; the signing role must grant none")}
	}
	res.CertSerial = cert.Serial
	res.CertValidBefore = time.Unix(int64(cert.ValidBefore), 0)
	certSigner, err := ssh.NewCertSigner(cert, keySigner)
	if err != nil {
		return res, &Failure{"certificate", err}
	}

	dial := r.Dial
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	addr := p.Address(host)
	conn, err := dial(ctx, "tcp", addr)
	if err != nil {
		return res, &Failure{"connect", err}
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		// A backstop only: the time limit itself is the context's, below.
		_ = conn.SetDeadline(deadline.Add(5 * time.Second))
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, &ssh.ClientConfig{
		User:              p.User,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(certSigner)},
		HostKeyCallback:   p.HostKeyCallback(host),
		HostKeyAlgorithms: p.HostKeyAlgorithms(host),
	})
	if err != nil {
		var hostKey *HostKeyError
		if errors.As(err, &hostKey) {
			return res, &Failure{"host-key", hostKey}
		}
		return res, &Failure{"connect", err}
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	defer client.Close()

	session, err := client.NewSession()
	if err != nil {
		return res, &Failure{"session", err}
	}
	defer session.Close()
	// No RequestPty, no Setenv, no stdin: one "exec" request and nothing else.
	maxOutput := r.MaxOutput
	if maxOutput <= 0 {
		maxOutput = 64 << 10
	}
	stdout := &capped{max: maxOutput, sum: sha256.New()}
	stderr := &capped{max: maxOutput, sum: sha256.New()}
	session.Stdout, session.Stderr = stdout, stderr
	if err := session.Start(p.CommandLine(argv)); err != nil {
		return res, &Failure{"session", err}
	}
	done := make(chan error, 1)
	go func() { done <- session.Wait() }()
	select {
	case err = <-done:
		// The connection may notice the limit a moment before this does.
		res.TimedOut = ctx.Err() != nil
	case <-ctx.Done():
		res.TimedOut = true
		_ = session.Signal(ssh.SIGKILL)
		_ = client.Close() // ends the session whatever the command does
		<-done
	}
	res.Duration = time.Since(start)

	var exit *ssh.ExitError
	switch {
	case res.TimedOut:
	case err == nil:
		res.ExitCode = 0
	case errors.As(err, &exit):
		res.ExitCode = exit.ExitStatus()
	}
	stdout.mu.Lock()
	stderr.mu.Lock()
	res.Stdout, res.Stderr = string(stdout.buf), string(stderr.buf)
	res.Truncated = stdout.total > int64(len(stdout.buf)) || stderr.total > int64(len(stderr.buf))
	res.OutputBytes, res.StderrBytes = stdout.total, stderr.total
	res.OutputSHA256 = hex.EncodeToString(stdout.sum.Sum(nil))
	stderr.mu.Unlock()
	stdout.mu.Unlock()
	return res, nil
}
