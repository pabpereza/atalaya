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

// Package openbao is a small client of OpenBao's HTTP API for the platform
// components. A component logs in with a token of its
// own ServiceAccount (Kubernetes auth) and gets the short-lived OpenBao token
// of its role; with it, it reads credentials from a KV v2 engine or has the
// SSH engine sign a certificate. Nothing here logs or returns a secret in an
// error message.
package openbao

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/secrets"
)

// Config locates OpenBao and says how to log in.
type Config struct {
	// Address is the base URL, for example http://openbao.openbao.svc:8200.
	Address string
	// Role is the Kubernetes auth role of the component.
	Role string
	// AuthMount is where Kubernetes auth is mounted; "kubernetes" by default.
	AuthMount string
	// TokenFile holds the component's ServiceAccount token for OpenBao (a
	// projected token with OpenBao's audience). It is read again at every
	// login: the kubelet rotates it.
	TokenFile string
	// HTTPClient is optional.
	HTTPClient *http.Client
}

// Client talks to OpenBao. It is safe for concurrent use.
type Client struct {
	cfg  Config
	http *http.Client

	mu      sync.Mutex
	token   string
	expires time.Time
}

var _ secrets.Reader = (*Client)(nil)

// New checks the configuration; it does not connect.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.Address)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("openbao address %q is not an http(s) URL", cfg.Address)
	}
	if cfg.Role == "" || cfg.TokenFile == "" {
		return nil, errors.New("openbao: role and token file are required")
	}
	if cfg.AuthMount == "" {
		cfg.AuthMount = "kubernetes"
	}
	cfg.Address = strings.TrimRight(cfg.Address, "/")
	c := &Client{cfg: cfg, http: cfg.HTTPClient}
	if c.http == nil {
		c.http = &http.Client{Timeout: 10 * time.Second}
	}
	return c, nil
}

// StatusError is an answer of OpenBao that is not a success.
type StatusError struct {
	Status int
	// Errors are the messages of OpenBao, which never contain secret values.
	Errors []string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("openbao answered %d: %s", e.Status, strings.Join(e.Errors, "; "))
}

// request sends one request and decodes the answer into out.
func (c *Client) request(ctx context.Context, method, path, token string, body, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.cfg.Address+"/v1/"+path, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("X-Vault-Token", token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		// The error of net/http quotes the URL, which holds no secret.
		return fmt.Errorf("openbao: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("openbao: reading the answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var failure struct {
			Errors []string `json:"errors"`
		}
		_ = json.Unmarshal(raw, &failure)
		return &StatusError{Status: resp.StatusCode, Errors: failure.Errors}
	}
	if out == nil || len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// login trades the ServiceAccount token for an OpenBao token.
func (c *Client) login(ctx context.Context) (string, error) {
	jwt, err := os.ReadFile(c.cfg.TokenFile)
	if err != nil {
		return "", fmt.Errorf("openbao: reading the service account token: %w", err)
	}
	var out struct {
		Auth struct {
			ClientToken   string `json:"client_token"`
			LeaseDuration int    `json:"lease_duration"`
		} `json:"auth"`
	}
	err = c.request(ctx, http.MethodPost, "auth/"+c.cfg.AuthMount+"/login", "",
		map[string]string{"role": c.cfg.Role, "jwt": strings.TrimSpace(string(jwt))}, &out)
	if err != nil {
		return "", fmt.Errorf("logging in to openbao with role %s: %w", c.cfg.Role, err)
	}
	if out.Auth.ClientToken == "" {
		return "", errors.New("openbao: login returned no token")
	}
	c.token = out.Auth.ClientToken
	// Renew well before the end of the lease.
	c.expires = time.Now().Add(time.Duration(out.Auth.LeaseDuration) * time.Second * 2 / 3)
	return c.token, nil
}

// do runs an authenticated request, logging in first if needed and once more
// if OpenBao no longer accepts the token.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	c.mu.Lock()
	token := c.token
	var err error
	if token == "" || time.Now().After(c.expires) {
		token, err = c.login(ctx)
	}
	c.mu.Unlock()
	if err != nil {
		return err
	}
	err = c.request(ctx, method, path, token, body, out)
	var status *StatusError
	if errors.As(err, &status) && status.Status == http.StatusForbidden {
		// The token may have been revoked or expired early: one fresh login.
		c.mu.Lock()
		if c.token == token {
			token, err = c.login(ctx)
		} else {
			token, err = c.token, nil
		}
		c.mu.Unlock()
		if err != nil {
			return err
		}
		err = c.request(ctx, method, path, token, body, out)
	}
	return err
}

// splitPath checks a path of the store and splits it into its mount and the rest.
func splitPath(path string) (mount, rest string, err error) {
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("path %q: want <mount>/<path>", path)
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsAny(p, "?#%\\ ") {
			return "", "", fmt.Errorf("path %q is not a plain path", path)
		}
	}
	return parts[0], strings.Join(parts[1:], "/"), nil
}

// Read returns one key of a secret of a KV v2 engine. The path of the
// reference is "<mount>/<path of the secret>".
func (c *Client) Read(ctx context.Context, ref atalayav1.SecretRef) (string, error) {
	mount, rest, err := splitPath(ref.Path)
	if err != nil {
		return "", err
	}
	var out struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	err = c.do(ctx, http.MethodGet, mount+"/data/"+rest, nil, &out)
	var status *StatusError
	if errors.As(err, &status) && status.Status == http.StatusNotFound {
		return "", &secrets.NotFoundError{Ref: secrets.Describe(ref)}
	}
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", secrets.Describe(ref), err)
	}
	key := secrets.KeyOf(ref)
	value, ok := out.Data.Data[key].(string)
	if !ok || value == "" {
		return "", &secrets.NotFoundError{Ref: string(secrets.StoreOf(ref)) + ":" + ref.Path + "#" + key}
	}
	return value, nil
}

// SignRequest asks the SSH engine for a user certificate.
type SignRequest struct {
	// Path of the signing endpoint: "<mount>/sign/<role>".
	Path string
	// PublicKey in authorized_keys format.
	PublicKey string
	Principal string
	TTL       time.Duration
	// KeyID is written in the certificate and shows up in the logs of the host.
	KeyID string
}

// SignSSH has the SSH certificate authority sign a public key. The answer is
// the certificate in authorized_keys format and its serial number. The
// request asks for no extensions: no terminal, no forwarding.
func (c *Client) SignSSH(ctx context.Context, req SignRequest) (certificate string, serial uint64, err error) {
	mount, rest, err := splitPath(req.Path)
	if err != nil {
		return "", 0, err
	}
	if !strings.HasPrefix(rest, "sign/") {
		return "", 0, fmt.Errorf("path %q: want <mount>/sign/<role>", req.Path)
	}
	var out struct {
		Data struct {
			SignedKey    string `json:"signed_key"`
			SerialNumber string `json:"serial_number"`
		} `json:"data"`
	}
	body := map[string]any{
		"public_key":       req.PublicKey,
		"cert_type":        "user",
		"valid_principals": req.Principal,
		"ttl":              strconv.Itoa(int(req.TTL/time.Second)) + "s",
		"extensions":       map[string]string{},
	}
	if req.KeyID != "" {
		body["key_id"] = req.KeyID
	}
	if err := c.do(ctx, http.MethodPost, mount+"/"+rest, body, &out); err != nil {
		return "", 0, fmt.Errorf("signing with %s: %w", req.Path, err)
	}
	if out.Data.SignedKey == "" {
		return "", 0, errors.New("openbao: the SSH engine returned no certificate")
	}
	serial, _ = strconv.ParseUint(out.Data.SerialNumber, 16, 64)
	return strings.TrimSpace(out.Data.SignedKey), serial, nil
}
