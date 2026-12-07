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

package openbao

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/secrets"
)

// bao is enough of OpenBao: Kubernetes login, one KV v2 secret, SSH signing.
type bao struct {
	*httptest.Server
	logins  int
	revoked bool
	signed  map[string]any
}

func newBao(t *testing.T) *bao {
	b := &bao{}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(status int, v any) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		if r.URL.Path == "/v1/auth/kubernetes/login" {
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["role"] != "atalaya-test" || body["jwt"] != "service-account-jwt" {
				reply(http.StatusForbidden, map[string]any{"errors": []string{"permission denied"}})
				return
			}
			b.logins++
			b.revoked = false
			reply(http.StatusOK, map[string]any{"auth": map[string]any{"client_token": "token-" + string(rune('0'+b.logins)), "lease_duration": 600}})
			return
		}
		if b.revoked || !strings.HasPrefix(r.Header.Get("X-Vault-Token"), "token-") {
			reply(http.StatusForbidden, map[string]any{"errors": []string{"permission denied"}})
			return
		}
		switch r.URL.Path {
		case "/v1/platform/data/connectors/github":
			reply(http.StatusOK, map[string]any{"data": map[string]any{"data": map[string]any{"value": "ghp_default", "token": "ghp_named", "number": 7}}})
		case "/v1/ssh-client-signer/sign/agent-readonly":
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &b.signed)
			reply(http.StatusOK, map[string]any{"data": map[string]any{"signed_key": "ssh-ed25519-cert-v01@openssh.com AAAAcert\n", "serial_number": "1f"}})
		default:
			reply(http.StatusNotFound, map[string]any{"errors": []string{}})
		}
	}))
	t.Cleanup(b.Close)
	return b
}

func newClient(t *testing.T, b *bao) *Client {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("service-account-jwt\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Address: b.URL + "/", Role: "atalaya-test", TokenFile: tokenFile})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRead(t *testing.T) {
	b := newBao(t)
	c := newClient(t, b)
	ctx := context.Background()
	if v, err := c.Read(ctx, atalayav1.SecretRef{Path: "platform/connectors/github"}); err != nil || v != "ghp_default" {
		t.Errorf("default key: %q, %v", v, err)
	}
	if v, err := c.Read(ctx, atalayav1.SecretRef{Path: "platform/connectors/github", Key: "token"}); err != nil || v != "ghp_named" {
		t.Errorf("named key: %q, %v", v, err)
	}
	if b.logins != 1 {
		t.Errorf("logged in %d times for two reads", b.logins)
	}
	var notFound *secrets.NotFoundError
	for name, ref := range map[string]atalayav1.SecretRef{
		"a secret that does not exist": {Path: "platform/connectors/nothing"},
		"a key that does not exist":    {Path: "platform/connectors/github", Key: "nope"},
		"a key that is not a string":   {Path: "platform/connectors/github", Key: "number"},
	} {
		if _, err := c.Read(ctx, ref); !errors.As(err, &notFound) {
			t.Errorf("%s: got %v, want not found", name, err)
		}
	}
	for _, path := range []string{"platform", "platform/../sys/seal", "platform//x", "platform/a?b", "/platform/x", "platform/x/"} {
		if _, err := c.Read(ctx, atalayav1.SecretRef{Path: path}); err == nil {
			t.Errorf("path %q was sent to OpenBao", path)
		}
	}

	// A token OpenBao no longer accepts: one fresh login, then the read.
	b.revoked = true
	if v, err := c.Read(ctx, atalayav1.SecretRef{Path: "platform/connectors/github"}); err != nil || v != "ghp_default" || b.logins != 2 {
		t.Errorf("after the token was revoked: %q, %v, %d logins", v, err, b.logins)
	}
	// No error ever carries a secret.
	_, err := c.Read(ctx, atalayav1.SecretRef{Path: "platform/connectors/github", Key: "nope"})
	if strings.Contains(err.Error(), "ghp_") {
		t.Errorf("an error quotes a secret: %v", err)
	}
}

func TestSignSSH(t *testing.T) {
	b := newBao(t)
	c := newClient(t, b)
	cert, serial, err := c.SignSSH(context.Background(), SignRequest{
		Path: "ssh-client-signer/sign/agent-readonly", PublicKey: "ssh-ed25519 AAAAkey", Principal: "agent-readonly", TTL: 90 * time.Second, KeyID: "atalaya:c:ns/s",
	})
	if err != nil || cert != "ssh-ed25519-cert-v01@openssh.com AAAAcert" || serial != 0x1f {
		t.Fatalf("SignSSH: %q, %d, %v", cert, serial, err)
	}
	// A user certificate for one principal, for the time asked, and with no
	// extensions asked for: no terminal, no forwarding.
	if b.signed["cert_type"] != "user" || b.signed["valid_principals"] != "agent-readonly" || b.signed["ttl"] != "90s" || b.signed["key_id"] != "atalaya:c:ns/s" {
		t.Errorf("request to the certificate authority: %v", b.signed)
	}
	if ext, ok := b.signed["extensions"].(map[string]any); !ok || len(ext) != 0 {
		t.Errorf("extensions asked for: %v", b.signed["extensions"])
	}
	for _, path := range []string{"ssh-client-signer/roles/agent-readonly", "ssh-client-signer/config/ca", "ssh-client-signer"} {
		if _, _, err := c.SignSSH(context.Background(), SignRequest{Path: path, PublicKey: "k", Principal: "p", TTL: time.Minute}); err == nil {
			t.Errorf("path %q is not a signing endpoint and was used", path)
		}
	}
}

func TestNewRefusesIncompleteConfiguration(t *testing.T) {
	for _, cfg := range []Config{
		{Address: "openbao:8200", Role: "r", TokenFile: "/t"},
		{Address: "http://openbao:8200", TokenFile: "/t"},
		{Address: "http://openbao:8200", Role: "r"},
	} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%+v was accepted", cfg)
		}
	}
}
