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
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
)

// testCA signs certificates the way the certificate authority would.
type testCA struct {
	signer ssh.Signer
	// extensions, if set, are added to every certificate (a misconfigured role).
	extensions map[string]string
	principal  string // overrides the one asked for
	mu         sync.Mutex
	issued     []*ssh.Certificate
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{signer: signer}
}

func (ca *testCA) Sign(_ context.Context, _ string, publicKey, principal string, ttl time.Duration, keyID string) (string, error) {
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(publicKey))
	if err != nil {
		return "", err
	}
	if ca.principal != "" {
		principal = ca.principal
	}
	cert := &ssh.Certificate{
		Key: key, Serial: uint64(len(ca.issued) + 1), CertType: ssh.UserCert, KeyId: keyID,
		ValidPrincipals: []string{principal},
		ValidAfter:      uint64(time.Now().Add(-30 * time.Second).Unix()),
		ValidBefore:     uint64(time.Now().Add(ttl).Unix()),
		Permissions:     ssh.Permissions{Extensions: ca.extensions},
	}
	if err := cert.SignCert(rand.Reader, ca.signer); err != nil {
		return "", err
	}
	ca.mu.Lock()
	ca.issued = append(ca.issued, cert)
	ca.mu.Unlock()
	return string(ssh.MarshalAuthorizedKey(cert)), nil
}

// testHost is an SSH server that only accepts certificates of the CA for the
// principal "agent-readonly", records what it is asked and answers each exec
// request with the handler's output.
type testHost struct {
	addr    string
	hostKey ssh.PublicKey
	mu      sync.Mutex
	execs   []string
	other   []string // every other kind of request: pty-req, env, shell...
	run     func(command string) (stdout string, exit uint32, hang bool)
}

func startTestHost(t *testing.T, ca *testCA) *testHost {
	t.Helper()
	_, private, _ := ed25519.GenerateKey(rand.Reader)
	hostSigner, _ := ssh.NewSignerFromKey(private)
	h := &testHost{hostKey: hostSigner.PublicKey(), run: func(string) (string, uint32, bool) { return "ok\n", 0, false }}
	checker := &ssh.CertChecker{
		IsUserAuthority: func(auth ssh.PublicKey) bool {
			return string(auth.Marshal()) == string(ca.signer.PublicKey().Marshal())
		},
	}
	config := &ssh.ServerConfig{
		PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			cert, ok := key.(*ssh.Certificate)
			if !ok {
				return nil, errors.New("only certificates")
			}
			if !checker.IsUserAuthority(cert.SignatureKey) {
				return nil, errors.New("unknown authority")
			}
			// The account maps to one principal, as AuthorizedPrincipalsFile does.
			if err := checker.CheckCert("agent-readonly", cert); err != nil {
				return nil, err
			}
			return &ssh.Permissions{}, nil
		},
	}
	config.AddHostKey(hostSigner)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	h.addr = listener.Addr().String()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go h.serve(conn, config)
		}
	}()
	return h
}

func (h *testHost) serve(conn net.Conn, config *ssh.ServerConfig) {
	defer conn.Close()
	_, chans, reqs, err := ssh.NewServerConn(conn, config)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for newChannel := range chans {
		if newChannel.ChannelType() != "session" {
			_ = newChannel.Reject(ssh.UnknownChannelType, "sessions only")
			continue
		}
		channel, requests, err := newChannel.Accept()
		if err != nil {
			return
		}
		go func() {
			defer channel.Close()
			for req := range requests {
				if req.Type != "exec" {
					h.mu.Lock()
					h.other = append(h.other, req.Type)
					h.mu.Unlock()
					_ = req.Reply(false, nil)
					continue
				}
				var payload struct{ Command string }
				_ = ssh.Unmarshal(req.Payload, &payload)
				h.mu.Lock()
				h.execs = append(h.execs, payload.Command)
				run := h.run
				h.mu.Unlock()
				_ = req.Reply(true, nil)
				stdout, exit, hang := run(payload.Command)
				_, _ = channel.Write([]byte(stdout))
				if hang {
					time.Sleep(5 * time.Second)
				}
				_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{exit}))
				return
			}
		}()
	}
}

func (h *testHost) connector(knownKey ssh.PublicKey) *atalayav1.SSHConnector {
	host, port, _ := net.SplitHostPort(h.addr)
	var n int
	fmt.Sscan(port, &n)
	c := testConnector()
	c.Hosts = []string{host}
	c.Port = atalayav1.Port(n)
	c.KnownHosts = []string{fmt.Sprintf("[%s]:%s %s", host, port, strings.TrimSpace(string(ssh.MarshalAuthorizedKey(knownKey))))}
	return c
}

func TestRunExecutesExactlyTheValidatedVector(t *testing.T) {
	ca := newTestCA(t)
	host := startTestHost(t, ca)
	p, err := Compile(host.connector(host.hostKey))
	if err != nil {
		t.Fatal(err)
	}
	name, _, _ := net.SplitHostPort(host.addr)
	runner := &Runner{Signer: ca, Timeout: 5 * time.Second, MaxOutput: 1024}

	argv, err := p.Validate(Request{Host: name, Command: "echo", Args: []string{"x'; touch /tmp/pwned; '"}})
	if err != nil {
		t.Fatal(err)
	}
	host.run = func(string) (string, uint32, bool) { return "hello\n", 3, false }
	res, err := runner.Run(context.Background(), p, name, argv, "atalaya:test:ns/session")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.ExitCode != 3 || res.Stdout != "hello\n" || res.OutputBytes != 6 || len(res.OutputSHA256) != 64 || res.Truncated || res.TimedOut {
		t.Errorf("result: %+v", res)
	}
	// One exec request with the quoted command line, and nothing else: no
	// terminal, no environment requests, no shell.
	if len(host.execs) != 1 || host.execs[0] != p.CommandLine(argv) {
		t.Errorf("the host was asked to run %q, want %q", host.execs, p.CommandLine(argv))
	}
	if len(host.other) != 0 {
		t.Errorf("the host got other requests: %v", host.other)
	}
	// The certificate: one principal, the connector's lifetime, no extensions, the key ID given.
	cert := ca.issued[0]
	if len(cert.ValidPrincipals) != 1 || cert.ValidPrincipals[0] != "agent-readonly" || cert.KeyId != "atalaya:test:ns/session" || len(cert.Extensions) != 0 {
		t.Errorf("certificate: principals %v, key id %q, extensions %v", cert.ValidPrincipals, cert.KeyId, cert.Extensions)
	}
	if life := time.Until(time.Unix(int64(cert.ValidBefore), 0)); life <= 0 || life > DefaultTTL+time.Second {
		t.Errorf("the certificate lasts %s, want at most %s", life, DefaultTTL)
	}
	if res.CertSerial != cert.Serial || res.Issuance <= 0 {
		t.Errorf("result does not describe the certificate: %+v", res)
	}

	// A new key and a new certificate for every execution.
	if _, err := runner.Run(context.Background(), p, name, argv, "k"); err != nil {
		t.Fatal(err)
	}
	if len(ca.issued) != 2 || string(ca.issued[0].Key.Marshal()) == string(ca.issued[1].Key.Marshal()) {
		t.Errorf("the second execution reused the key of the first")
	}
}

func TestRunLimits(t *testing.T) {
	ca := newTestCA(t)
	host := startTestHost(t, ca)
	p, _ := Compile(host.connector(host.hostKey))
	name, _, _ := net.SplitHostPort(host.addr)

	host.run = func(string) (string, uint32, bool) { return strings.Repeat("a", 5000), 0, false }
	res, err := (&Runner{Signer: ca, Timeout: 5 * time.Second, MaxOutput: 100}).Run(context.Background(), p, name, []string{"df"}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Stdout) != 100 || !res.Truncated || res.OutputBytes != 5000 {
		t.Errorf("output limit: kept %d bytes of %d, truncated=%v", len(res.Stdout), res.OutputBytes, res.Truncated)
	}

	host.run = func(string) (string, uint32, bool) { return "partial", 0, true }
	start := time.Now()
	res, err = (&Runner{Signer: ca, Timeout: 500 * time.Millisecond}).Run(context.Background(), p, name, []string{"df"}, "k")
	if err != nil {
		t.Fatal(err)
	}
	if !res.TimedOut || res.ExitCode != -1 || time.Since(start) > 3*time.Second {
		t.Errorf("time limit: %+v after %s", res, time.Since(start))
	}
}

func TestRunRefusesWhatItCannotTrust(t *testing.T) {
	ca := newTestCA(t)
	host := startTestHost(t, ca)
	name, _, _ := net.SplitHostPort(host.addr)
	runner := &Runner{Signer: ca, Timeout: 5 * time.Second}
	stage := func(err error) string {
		var f *Failure
		if errors.As(err, &f) {
			return f.Stage
		}
		return fmt.Sprint(err)
	}

	// A host that presents another key than the known one.
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(other)
	impostor, _ := Compile(host.connector(otherSigner.PublicKey()))
	if _, err := runner.Run(context.Background(), impostor, name, []string{"df"}, "k"); stage(err) != "host-key" {
		t.Errorf("unknown host key: got %v, want a host-key failure", err)
	}
	if len(host.execs) != 0 {
		t.Errorf("a command ran on a host that could not be verified: %v", host.execs)
	}

	p, _ := Compile(host.connector(host.hostKey))
	// A certificate authority that grants more than was asked for.
	ca.extensions = map[string]string{"permit-pty": ""}
	if _, err := runner.Run(context.Background(), p, name, []string{"df"}, "k"); stage(err) != "certificate" {
		t.Errorf("certificate with extensions: got %v, want a certificate failure", err)
	}
	ca.extensions = nil
	ca.principal = "root"
	if _, err := runner.Run(context.Background(), p, name, []string{"df"}, "k"); stage(err) != "certificate" {
		t.Errorf("certificate for another principal: got %v, want a certificate failure", err)
	}
	ca.principal = ""

	// A certificate of an authority the host does not trust.
	stranger := newTestCA(t)
	if _, err := (&Runner{Signer: stranger, Timeout: 5 * time.Second}).Run(context.Background(), p, name, []string{"df"}, "k"); stage(err) != "connect" {
		t.Errorf("certificate of another authority: got %v, want the host to refuse the connection", err)
	}
	if len(host.execs) != 0 {
		t.Errorf("commands ran that should not have: %v", host.execs)
	}
}
