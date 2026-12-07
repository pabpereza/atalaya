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
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
)

const secret = "s3cr3t-canary-value"

type fakeSecrets struct {
	value string
	err   error
	reads int
}

func (f *fakeSecrets) Read(context.Context, atalayav1.SecretRef) (string, error) {
	f.reads++
	return f.value, f.err
}

// api records what reaches it and echoes its headers and query, the
// credential included, as a careless API might.
type api struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
}

func newAPI(t *testing.T, other *httptest.Server) *api {
	a := &api{}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		a.requests = append(a.requests, r.Clone(context.Background()))
		a.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/redirect") {
			http.Redirect(w, r, other.URL+"/secret", http.StatusFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=abc")
		_ = json.NewEncoder(w).Encode(map[string]any{"authorization": r.Header.Get("Authorization"), "key": r.Header.Get("X-Api-Key"), "query": r.URL.RawQuery, "path": r.URL.EscapedPath()})
	}))
	t.Cleanup(a.Close)
	return a
}

func httpConnector(baseURL string, auth *atalayav1.CredentialInjection) *atalayav1.Connector {
	return &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: "api", UID: "uid"}, Spec: atalayav1.ConnectorSpec{
		Type: atalayav1.ConnectorHTTP,
		HTTP: &atalayav1.HTTPConnector{BaseURL: baseURL + "/v1", Auth: auth, Operations: []atalayav1.HTTPOperation{
			{Name: "get_item", Method: "GET", Path: "/items/{id}"},
			{Name: "redirect", Method: "GET", Path: "/redirect"},
		}},
	}}
}

var caller = Caller{Namespace: "team", Pod: "sbx-1", Agent: "agent", Session: "s1", PolicyID: "grant/rule"}

func TestHTTPInjectsTheCredentialAndNeverHandsItBack(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the connector followed a redirect to another server")
	}))
	defer other.Close()
	ref := atalayav1.SecretRef{Path: "platform/connectors/api", Key: "token"}
	basic := base64.StdEncoding.EncodeToString([]byte(secret))
	for _, tc := range []struct {
		name  string
		auth  *atalayav1.CredentialInjection
		check func(r *http.Request) bool
	}{
		{"bearer", &atalayav1.CredentialInjection{Type: atalayav1.InjectBearer, SecretRef: ref}, func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+secret }},
		{"default is bearer", &atalayav1.CredentialInjection{SecretRef: ref}, func(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+secret }},
		{"basic", &atalayav1.CredentialInjection{Type: atalayav1.InjectBasic, SecretRef: ref}, func(r *http.Request) bool { return r.Header.Get("Authorization") == "Basic "+basic }},
		{"header", &atalayav1.CredentialInjection{Type: atalayav1.InjectHeader, Name: "X-Api-Key", SecretRef: ref}, func(r *http.Request) bool {
			return r.Header.Get("X-Api-Key") == secret && r.Header.Get("Authorization") == ""
		}},
		{"query", &atalayav1.CredentialInjection{Type: atalayav1.InjectQuery, Name: "api_key", SecretRef: ref}, func(r *http.Request) bool {
			return r.URL.Query().Get("api_key") == secret && r.URL.Query().Get("page") == "2"
		}},
	} {
		server := newAPI(t, other)
		trail := &audit.Memory{}
		secrets := &fakeSecrets{value: secret}
		backend := &HTTP{Secrets: secrets, Audit: trail}
		res := backend.Call(context.Background(), httpConnector(server.URL, tc.auth), caller, "get_item", json.RawMessage(`{"path":{"id":"42"},"query":{"page":2}}`))
		if res.IsError {
			t.Errorf("%s: %s", tc.name, res.Text)
			continue
		}
		if len(server.requests) != 1 || !tc.check(server.requests[0]) || server.requests[0].URL.Path != "/v1/items/42" {
			t.Errorf("%s: the API did not get the credential where it wants it: %v %v", tc.name, server.requests[0].URL, server.requests[0].Header)
		}
		// The API echoed the credential; the agent must not get it, in any form.
		if strings.Contains(res.Text, secret) || strings.Contains(res.Text, basic) || !strings.Contains(res.Text, "[credential removed]") {
			t.Errorf("%s: the credential came back to the agent: %s", tc.name, res.Text)
		}
		if strings.Contains(res.Text, "session=abc") {
			t.Errorf("%s: a cookie of the API came back to the agent: %s", tc.name, res.Text)
		}
		// Two records: what was about to be sent, written before it was, and
		// who, what, the answer and which credential, never its value.
		events := trail.Events()
		if len(events) != 2 {
			t.Fatalf("%s: %d audit events", tc.name, len(events))
		}
		if s := events[0]; s.Kind != audit.KindExecutionStarted || s.Reason != ReasonStarted || s.Session != "s1" || s.Tool != "get_item" ||
			s.CredentialRef != "openbao:platform/connectors/api#token" || s.Attributes["url.path"] != "/v1/items/42" || s.Attributes["http.response.status_code"] != nil {
			t.Errorf("%s: record written before the request: %+v", tc.name, s)
		}
		if blob, _ := json.Marshal(events[0]); strings.Contains(string(blob), secret) || strings.Contains(string(blob), basic) {
			t.Errorf("%s: the credential is in the record written before the request: %s", tc.name, blob)
		}
		e := events[1]
		if e.Kind != audit.KindExecution || e.Decision != audit.Allow || e.Session != "s1" || e.Agent != "agent" || e.PolicyID != "grant/rule" || e.Tool != "get_item" ||
			e.CredentialRef != "openbao:platform/connectors/api#token" || e.Attributes["http.request.method"] != "GET" || e.Attributes["url.path"] != "/v1/items/42" ||
			e.Attributes["http.response.status_code"] != 200 || len(e.Attributes["output.sha256"].(string)) != 64 {
			t.Errorf("%s: audit event %+v", tc.name, e)
		}
		if blob, _ := json.Marshal(e); strings.Contains(string(blob), secret) || strings.Contains(string(blob), basic) {
			t.Errorf("%s: the credential is in the audit record: %s", tc.name, blob)
		}
		if secrets.reads != 1 {
			t.Errorf("%s: the credential was read %d times", tc.name, secrets.reads)
		}
	}
}

func TestHTTPRefusals(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("redirect followed") }))
	defer other.Close()
	server := newAPI(t, other)
	bearer := &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api"}}
	trail := &audit.Memory{}
	secrets := &fakeSecrets{value: secret}
	backend := &HTTP{Secrets: secrets, Audit: trail}
	c := httpConnector(server.URL, bearer)

	for _, tc := range []struct{ name, tool, arguments, reason string }{
		{"traversal in a parameter", "get_item", `{"path":{"id":"../admin"}}`, "path-not-canonical"},
		{"traversal in the generic tool", "http_request", `{"method":"GET","path":"/items/../admin"}`, "path-not-canonical"},
		{"another host as the path", "http_request", `{"method":"GET","path":"//` + strings.TrimPrefix(other.URL, "http://") + `/secret"}`, "path-not-canonical"},
		{"Authorization chosen by the agent", "get_item", `{"path":{"id":"1"},"headers":{"Authorization":"Bearer mine"}}`, "header-not-allowed"},
		{"Host chosen by the agent", "get_item", `{"path":{"id":"1"},"headers":{"Host":"evil.example"}}`, "header-not-allowed"},
		{"unknown operation", "drop_table", `{}`, "operation-unknown"},
		{"duplicate keys", "get_item", `{"path":{"id":"1"},"path":{"id":"2"}}`, "bad-request"},
	} {
		res := backend.Call(context.Background(), c, caller, tc.tool, json.RawMessage(tc.arguments))
		if !res.IsError || !strings.Contains(res.Text, "refused by the Atalaya http connector ("+tc.reason+")") {
			t.Errorf("%s: %+v", tc.name, res)
		}
		if e := trail.Events()[len(trail.Events())-1]; e.Decision != audit.Deny || e.Reason != tc.reason {
			t.Errorf("%s: audit event %+v", tc.name, e)
		}
	}
	if len(server.requests) != 0 || secrets.reads != 0 {
		t.Fatalf("refused calls reached the API (%d requests) or the secret store (%d reads)", len(server.requests), secrets.reads)
	}

	// A redirect is an answer, not an order: the agent sees it, nobody follows it.
	res := backend.Call(context.Background(), c, caller, "redirect", json.RawMessage(`{}`))
	if res.IsError || !strings.Contains(res.Text, `"status":302`) || !strings.Contains(res.Text, other.URL+"/secret") {
		t.Errorf("redirect: %+v", res)
	}

	// The credential cannot be read: nothing is sent.
	before := len(server.requests)
	secrets.err = errors.New("openbao sealed")
	res = backend.Call(context.Background(), c, caller, "get_item", json.RawMessage(`{"path":{"id":"1"}}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonCredential) || len(server.requests) != before {
		t.Errorf("without the credential: %+v, %d requests", res, len(server.requests)-before)
	}
	secrets.err = nil

	// The audit trail cannot be written: the answer is withheld.
	trail.Err = errors.New("disk full")
	res = backend.Call(context.Background(), c, caller, "get_item", json.RawMessage(`{"path":{"id":"1"}}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) || strings.Contains(res.Text, "items") {
		t.Errorf("without an audit trail: %+v", res)
	}
	trail.Err = nil

	// Only connectors whose credential lives in OpenBao are served.
	inSecret := httpConnector(server.URL, &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Store: atalayav1.SecretStoreKubernetes, Path: "x", Key: "y"}})
	if _, err := backend.Tools(inSecret); err == nil {
		t.Error("a connector with its credential in a Secret was served")
	}
	if tools, err := backend.Tools(c); err != nil || len(tools) != 3 || tools[2].Name != "http_request" {
		t.Errorf("tools: %+v, %v", tools, err)
	}
}

func TestSSHArguments(t *testing.T) {
	req, err := execArguments(json.RawMessage(`{"host":"web-01","command":"journalctl","args":["-u","nginx"]}`))
	if err != nil || req.Host != "web-01" || req.Command != "journalctl" || strings.Join(req.Args, " ") != "-u nginx" {
		t.Errorf("exec arguments: %+v, %v", req, err)
	}
	for name, raw := range map[string]string{
		"args as a string":   `{"host":"h","command":"df","args":"-h; id"}`,
		"args with a number": `{"host":"h","command":"df","args":[1]}`,
		"args with a list":   `{"host":"h","command":"df","args":[["-h"]]}`,
		"host as a list":     `{"host":["h"],"command":"df"}`,
		"unknown argument":   `{"host":"h","command":"df","env":{"PAGER":"sh"}}`,
		"ssh options":        `{"host":"h","command":"df","options":["-oProxyCommand=id"]}`,
		"another user":       `{"host":"h","command":"df","user":"root"}`,
		"duplicate key":      `{"host":"h","command":"df","command":"rm"}`,
		"not an object":      `["h","df"]`,
	} {
		if _, err := execArguments(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The API may echo the credential in another spelling than the one it was
// sent in: none of them may reach the agent.
func TestScrubRemovesTheEncodedFormsOfTheCredential(t *testing.T) {
	const credential = "s3cr3t/canary+value=="
	redact := []string{credential}
	for name, text := range map[string]string{
		"literal":           "token=" + credential,
		"query-escaped":     "next=/login?token=" + url.QueryEscape(credential),
		"path-escaped":      "/v1/" + url.PathEscape(credential) + "/items",
		"lower-case escape": strings.ToLower(url.QueryEscape(credential)),
		"hexadecimal":       hex.EncodeToString([]byte(credential)),
		"base64":            base64.StdEncoding.EncodeToString([]byte(credential)),
		"base64, URL-safe":  base64.RawURLEncoding.EncodeToString([]byte(credential)),
	} {
		got := scrub(text, redact)
		if !strings.Contains(got, removed) || strings.Contains(got, credential) {
			t.Errorf("%s: %q became %q", name, text, got)
		}
	}
	// Base64 of a longer text that contains the credential, at every
	// alignment and with every length of what follows: what is left must not
	// decode to anything that holds a recognisable part of the credential.
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		for before := 0; before < 6; before++ {
			for after := 0; after < 6; after++ {
				plain := strings.Repeat("A", before) + credential + strings.Repeat("Z", after)
				encoded := enc.EncodeToString([]byte(plain))
				got := scrub("blob: "+encoded, redact)
				if !strings.Contains(got, removed) {
					t.Fatalf("base64 with %d bytes before and %d after was not recognised: %q", before, after, got)
				}
				// At most the two characters at each edge that also depend on
				// the neighbouring bytes may survive.
				left := strings.Replace(strings.TrimPrefix(got, "blob: "), removed, "", 1)
				if len(left) > len(encoded)-(len(credential)*4/3-4) {
					t.Fatalf("too much of the encoded credential is left (%d before, %d after): %q", before, after, got)
				}
			}
		}
	}
	// Ordinary text is left alone, and so is an empty credential.
	if got := scrub("nothing to see", []string{"", credential}); got != "nothing to see" {
		t.Errorf("text without the credential was changed: %q", got)
	}
}

// A body that is not text goes back in base64, which would hide the
// credential from a scrub of the encoded text.
func TestHTTPScrubsABinaryBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(append([]byte{0xff, 0xfe, 0x00}, []byte("key="+strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")+"\xff")...))
	}))
	defer server.Close()
	backend := &HTTP{Secrets: &fakeSecrets{value: secret}, Audit: &audit.Memory{}}
	c := httpConnector(server.URL, &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api", Key: "token"}})
	res := backend.Call(context.Background(), c, caller, "get_item", json.RawMessage(`{"path":{"id":"42"}}`))
	if res.IsError {
		t.Fatal(res.Text)
	}
	var reply struct{ Body, BodyEncoding string }
	if err := json.Unmarshal([]byte(res.Text), &reply); err != nil || reply.BodyEncoding != "base64" {
		t.Fatalf("answer: %s (%v)", res.Text, err)
	}
	raw, err := base64.StdEncoding.DecodeString(reply.Body)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secret)) || !bytes.Contains(raw, []byte(removed)) {
		t.Fatalf("the credential came back inside a binary body: %q", raw)
	}
}
