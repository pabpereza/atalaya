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

package bff

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/a2a"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/conversation"
)

// The users of the tests and what the cluster's RBAC lets each do with
// agentsessions: verb -> namespaces ("*" is every namespace, cluster-wide
// included).
var rbac = map[string]map[string][]string{
	"viewer":   {"get": {"*"}, "list": {"*"}},
	"operator": {"get": {"team-a"}, "list": {"team-a"}, "update": {"team-a"}},
	"outsider": {"get": {"team-b"}, "list": {"team-b"}},
}

// cluster is a fake API server: it knows the tokens of the users above
// ("token-<user>") and answers access reviews from the table.
type cluster struct {
	mu      sync.Mutex
	reviews []authorizationv1.SubjectAccessReviewSpec
	tokens  int
}

func (c *cluster) clientset() *kubefake.Clientset {
	cs := kubefake.NewSimpleClientset()
	cs.PrependReactor("create", "tokenreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authenticationv1.TokenReview).DeepCopy()
		c.mu.Lock()
		c.tokens++
		c.mu.Unlock()
		if user, ok := strings.CutPrefix(review.Spec.Token, "token-"); ok && rbac[user] != nil {
			review.Status = authenticationv1.TokenReviewStatus{Authenticated: true, User: authenticationv1.UserInfo{Username: user, UID: "uid-" + user, Groups: []string{"system:authenticated"}}}
		}
		return true, review, nil
	})
	cs.PrependReactor("create", "subjectaccessreviews", func(action k8stesting.Action) (bool, runtime.Object, error) {
		review := action.(k8stesting.CreateAction).GetObject().(*authorizationv1.SubjectAccessReview).DeepCopy()
		c.mu.Lock()
		c.reviews = append(c.reviews, review.Spec)
		c.mu.Unlock()
		attrs := review.Spec.ResourceAttributes
		for _, ns := range rbac[review.Spec.User][attrs.Verb] {
			if ns == "*" || (ns == attrs.Namespace && attrs.Namespace != "") {
				review.Status.Allowed = true
			}
		}
		return true, review, nil
	})
	return cs
}

func (c *cluster) lastReview() authorizationv1.SubjectAccessReviewSpec {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reviews[len(c.reviews)-1]
}

// harness is a BFF with a fake cluster, a conversation store in memory and
// a real A2A agent behind an HTTP test server.
type harness struct {
	t       *testing.T
	cluster *cluster
	server  *Server
	handler http.Handler
	store   *conversation.Memory
	trail   *audit.Memory
	reports chan map[string]string
	agent   *httptest.Server
	// notYet is how many requests find the agent not listening yet.
	notYet   atomic.Int32
	manager  *Sessions
	frontCA  *x509.CertPool
	frontTLS func(cn string) *tls.ConnectionState
}

func testSession(namespace, name string, phase atalayav1.SessionPhase, taskState string) *atalayav1.AgentSession {
	s := &atalayav1.AgentSession{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, UID: types.UID("uid-" + name)},
		Spec:       atalayav1.AgentSessionSpec{Agent: "agent"},
		Status:     atalayav1.AgentSessionStatus{Phase: phase},
	}
	if taskState != "" {
		s.Annotations = map[string]string{atalayav1.AnnotationTaskState: taskState}
	}
	if !terminalPhase(phase) && phase != atalayav1.SessionPending {
		s.Status.Conditions = []metav1.Condition{{Type: atalayav1.ConditionRouted, Status: metav1.ConditionTrue, Reason: "Programmed"}}
	}
	return s
}

func terminalPhase(p atalayav1.SessionPhase) bool {
	return p == atalayav1.SessionCompleted || p == atalayav1.SessionFailed || p == atalayav1.SessionCancelled
}

func newHarness(t *testing.T, sessions ...*atalayav1.AgentSession) *harness {
	t.Helper()
	scheme := runtime.NewScheme()
	_ = atalayav1.AddToScheme(scheme)
	builder := fake.NewClientBuilder().WithScheme(scheme)
	for _, s := range sessions {
		builder = builder.WithObjects(s)
	}
	reader := builder.Build()

	h := &harness{t: t, cluster: &cluster{}, store: &conversation.Memory{}, trail: &audit.Memory{}, reports: make(chan map[string]string, 64)}
	hub := &Hub{}
	h.store.Changed = func(id int64) {
		if key, ok, _ := h.store.Session(context.Background(), id); ok {
			hub.NotifyConversation(key)
		}
	}
	// The agent: it says what it was told, asks once if told to, and ends.
	agent := &a2a.Server{Handler: func(ctx context.Context, run *a2a.Run) (string, error) {
		text := run.Input.Text()
		run.Say("got: " + text)
		run.Report(map[string]any{a2a.MetadataEvent: a2a.EventTool}, a2a.DataPart(a2a.ToolEvent{Connector: "ops", Tool: "get_status", Arguments: `{"service":"web"}`, Status: "succeeded", DurationMs: 3}))
		if text == "ask" {
			answer, _, err := run.Ask(ctx, "which one?")
			if err != nil {
				return "", err
			}
			return "you said " + answer.Text(), nil
		}
		if text == "wait" {
			<-ctx.Done()
			return "", context.Cause(ctx)
		}
		return "done", nil
	}}
	h.agent = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if h.notYet.Add(-1) >= 0 {
			// What the gateway answers while nobody listens in the sandbox.
			http.Error(w, "connection refused", http.StatusServiceUnavailable)
			return
		}
		agent.ServeHTTP(w, r)
	}))
	t.Cleanup(h.agent.Close)

	clientset := h.cluster.clientset()
	ca, frontTLS := frontProxyCA(t)
	h.frontCA, h.frontTLS = ca, frontTLS
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	manager := &Sessions{
		Reader: reader,
		Report: func(_ context.Context, _, _ string, annotations map[string]string) error {
			h.reports <- annotations
			return nil
		},
		Store: h.store,
		Agent: func(string, string) *a2a.Client { return &a2a.Client{URL: h.agent.URL, HTTP: h.agent.Client()} },
		Audit: h.trail,
		Log:   log,
	}
	h.manager = manager
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go manager.Run(ctx)
	h.server = &Server{
		Auth: &KubeAuthenticator{Client: clientset, FrontProxy: func() *FrontProxy {
			return &FrontProxy{CA: ca, AllowedNames: []string{"system:auth-proxy"}, UsernameHeaders: []string{"X-Remote-User"}, GroupHeaders: []string{"X-Remote-Group"}, ExtraPrefixes: []string{"X-Remote-Extra-"}}
		}},
		Authz:    &KubeAuthorizer{Client: clientset, Group: PermissionGroup, Resource: PermissionResource},
		Reader:   reader,
		Sessions: manager,
		Store:    h.store,
		Trail:    trailReader{h.trail},
		Hub:      hub,
		Log:      log,
		Poll:     50 * time.Millisecond,
	}
	h.handler = h.server.Handler()
	return h
}

// trailReader serves the records of an audit.Memory, newest first.
type trailReader struct{ m *audit.Memory }

func (r trailReader) List(_ context.Context, f audit.Filter) ([]audit.Entry, bool, error) {
	var out []audit.Entry
	events := r.m.Events()
	for i := len(events) - 1; i >= 0; i-- {
		e := events[i]
		id := int64(i + 1)
		if (f.Namespace != "" && e.Namespace != f.Namespace) || (f.Action != "" && e.Action != f.Action) || (f.After > 0 && id <= f.After) || (f.Before > 0 && id >= f.Before) {
			continue
		}
		if len(f.Actions) > 0 {
			match := false
			for _, a := range f.Actions {
				match = match || a == e.Action
			}
			if !match {
				continue
			}
		}
		out = append(out, audit.Entry{ID: id, Event: e})
	}
	if f.Limit > 0 && len(out) > f.Limit {
		return out[:f.Limit], true, nil
	}
	return out, false, nil
}

// frontProxyCA makes a CA like the API server's request header CA, and
// returns it with a function that makes the TLS state of a connection whose
// client presented a certificate it signed, with the given common name.
func frontProxyCA(t *testing.T) (*x509.CertPool, func(cn string) *tls.ConnectionState) {
	t.Helper()
	newCA := func() (*x509.Certificate, *ecdsa.PrivateKey) {
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "request-header-ca"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		cert, _ := x509.ParseCertificate(der)
		return cert, key
	}
	ca, caKey := newCA()
	otherCA, otherKey := newCA()
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	return pool, func(cn string) *tls.ConnectionState {
		signer, signerKey := ca, caKey
		if name, ok := strings.CutPrefix(cn, "other-ca:"); ok {
			cn, signer, signerKey = name, otherCA, otherKey
		}
		key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		template := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
		der, err := x509.CreateCertificate(rand.Reader, template, signer, &key.PublicKey, signerKey)
		if err != nil {
			t.Fatal(err)
		}
		leaf, _ := x509.ParseCertificate(der)
		return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}}
	}
}

type request struct {
	method, path, token string
	body                any
	headers             map[string]string
	tls                 *tls.ConnectionState
}

func (h *harness) do(r request) (int, string) {
	h.t.Helper()
	var body io.Reader
	if r.body != nil {
		b, _ := json.Marshal(r.body)
		body = bytes.NewReader(b)
	}
	if r.method == "" {
		r.method = http.MethodGet
	}
	req := httptest.NewRequest(r.method, r.path, body)
	if r.token != "" {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	for k, v := range r.headers {
		req.Header.Set(k, v)
	}
	req.TLS = r.tls
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (h *harness) waitReport(want string) {
	h.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case got := <-h.reports:
			if got[atalayav1.AnnotationTaskState] == want {
				return
			}
		case <-deadline:
			h.t.Fatalf("the task state %q was never reported", want)
		}
	}
}

const events = "/api/v1/namespaces/team-a/sessions/s1/events"

// Nothing is served to a request that does not say, credibly, who makes it.
func TestNoIdentityNoData(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	for _, path := range []string{events, events + "/stream", "/api/v1/audit", "/api/v1/decisions", "/api/v1/decisions/stream", "/api/v1/queries/network.flows",
		AggregatedAt + "/namespaces/team-a/sessions/s1/events", AggregatedAt + "/namespaces/team-a/sessionevents?watch=true&session=s1", AggregatedAt + "/audit"} {
		if status, body := h.do(request{path: path}); status != http.StatusUnauthorized || strings.Contains(body, "items") {
			t.Errorf("%s without identity: %d %s", path, status, body)
		}
		if status, _ := h.do(request{path: path, token: "token-nobody"}); status != http.StatusUnauthorized {
			t.Errorf("%s with a token the cluster does not know: %d", path, status)
		}
	}
	for _, path := range []string{"/messages", "/cancel"} {
		if status, _ := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1" + path, body: map[string]string{"text": "hi"}}); status != http.StatusUnauthorized {
			t.Errorf("POST %s without identity: %d", path, status)
		}
	}
	if len(h.trail.Events()) != 0 || len(h.cluster.reviews) != 0 {
		t.Error("a request without identity must not get as far as an authorization check or a record")
	}
}

// The identity headers count only on a connection that the API server's
// front proxy certificate vouches for.
func TestFrontProxyIdentity(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	path := AggregatedAt + "/namespaces/team-a/sessions/s1/events"
	asViewer := map[string]string{"X-Remote-User": "viewer", "X-Remote-Group": "system:authenticated", "X-Remote-Extra-Scopes": "a"}
	cases := []struct {
		name string
		tls  *tls.ConnectionState
		want int
	}{
		{"no TLS client certificate", nil, http.StatusUnauthorized},
		{"TLS without a client certificate", &tls.ConnectionState{}, http.StatusUnauthorized},
		{"certificate of the front proxy", h.frontTLS("system:auth-proxy"), http.StatusOK},
		{"certificate of the right CA with another name", h.frontTLS("somebody-else"), http.StatusUnauthorized},
		{"certificate with the right name from another CA", h.frontTLS("other-ca:system:auth-proxy"), http.StatusUnauthorized},
	}
	for _, c := range cases {
		if status, body := h.do(request{path: path, headers: asViewer, tls: c.tls}); status != c.want {
			t.Errorf("%s: %d %s, want %d", c.name, status, body, c.want)
		}
	}
	// The authorization check is made as the user the API server named.
	review := h.cluster.lastReview()
	if review.User != "viewer" || len(review.Groups) != 1 || review.Groups[0] != "system:authenticated" || len(review.Extra["scopes"]) != 1 {
		t.Errorf("access review for the front proxy's user: %+v", review)
	}
	if h.cluster.tokens != 0 {
		t.Error("a request through the front proxy needs no token review")
	}
	// Over the front proxy's connection, a user it does not name is nobody.
	if status, _ := h.do(request{path: path, tls: h.frontTLS("system:auth-proxy")}); status != http.StatusUnauthorized {
		t.Errorf("front proxy without a user: %d", status)
	}
	// The front proxy's user is authorized like any other: no more.
	asOutsider := map[string]string{"X-Remote-User": "outsider"}
	if status, _ := h.do(request{path: path, headers: asOutsider, tls: h.frontTLS("system:auth-proxy")}); status != http.StatusForbidden {
		t.Errorf("outsider through the front proxy: %d", status)
	}
}

// Every request is authorized as its user, per namespace, on agentsessions.
func TestAuthorizationPerNamespace(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""), testSession("team-b", "s2", atalayav1.SessionWorking, ""))
	send := map[string]string{"text": "hello"}
	cases := []struct {
		user   string
		method string
		path   string
		body   any
		want   int
		verb   string
		ns     string
	}{
		{"viewer", "GET", events, nil, 200, "get", "team-a"},
		{"viewer", "GET", "/api/v1/namespaces/team-b/sessions/s2/events", nil, 200, "get", "team-b"},
		{"viewer", "POST", "/api/v1/namespaces/team-a/sessions/s1/messages", send, 403, "update", "team-a"},
		{"viewer", "POST", "/api/v1/namespaces/team-a/sessions/s1/cancel", map[string]string{}, 403, "update", "team-a"},
		{"viewer", "GET", "/api/v1/audit", nil, 200, "list", ""},
		{"viewer", "GET", "/api/v1/decisions?namespace=team-b", nil, 200, "list", "team-b"},
		{"operator", "GET", events, nil, 200, "get", "team-a"},
		{"operator", "GET", "/api/v1/namespaces/team-b/sessions/s2/events", nil, 403, "get", "team-b"},
		{"operator", "POST", "/api/v1/namespaces/team-b/sessions/s2/messages", send, 403, "update", "team-b"},
		{"operator", "GET", "/api/v1/audit?namespace=team-a", nil, 200, "list", "team-a"},
		{"operator", "GET", "/api/v1/audit?namespace=team-b", nil, 403, "list", "team-b"},
		// Without a namespace the question is about the whole cluster.
		{"operator", "GET", "/api/v1/audit", nil, 403, "list", ""},
		{"operator", "GET", "/api/v1/decisions", nil, 403, "list", ""},
		{"operator", "GET", "/api/v1/decisions/stream", nil, 403, "list", ""},
		{"operator", "GET", "/api/v1/queries/network.flows", nil, 403, "list", ""},
		{"outsider", "GET", events, nil, 403, "get", "team-a"},
		{"outsider", "GET", events + "/stream", nil, 403, "get", "team-a"},
		{"outsider", "GET", "/api/v1/audit?namespace=team-a", nil, 403, "list", "team-a"},
		{"outsider", "GET", "/api/v1/queries/security.denials.by-rule?namespace=team-a", nil, 403, "list", "team-a"},
		// A session the user may not read and one that does not exist look the same to them.
		{"outsider", "GET", "/api/v1/namespaces/team-a/sessions/no-such/events", nil, 403, "get", "team-a"},
		{"viewer", "GET", "/api/v1/namespaces/team-a/sessions/no-such/events", nil, 404, "get", "team-a"},
	}
	for _, c := range cases {
		status, body := h.do(request{method: c.method, path: c.path, token: "token-" + c.user, body: c.body})
		if status != c.want {
			t.Errorf("%s %s %s: %d %s, want %d", c.user, c.method, c.path, status, body, c.want)
			continue
		}
		review := h.cluster.lastReview()
		attrs := review.ResourceAttributes
		if review.User != c.user || attrs.Verb != c.verb || attrs.Namespace != c.ns || attrs.Group != "agents.tfg.dev" || attrs.Resource != "agentsessions" {
			t.Errorf("%s %s %s: access review %s %+v", c.user, c.method, c.path, review.User, *attrs)
		}
		if c.want == http.StatusForbidden && (strings.Contains(body, `"items"`) || strings.Contains(body, "hello")) {
			t.Errorf("%s %s: a refusal carries data: %s", c.user, c.path, body)
		}
	}
	// A refused message leaves no trace in the conversation and never reaches the agent.
	if got, _ := h.store.List(context.Background(), conversation.Key{Namespace: "team-a", Session: "s1", UID: "uid-s1"}, ""); len(got) != 0 {
		t.Errorf("refused messages reached the conversation: %+v", got)
	}
}

func TestQueriesTakeNoQueryLanguage(t *testing.T) {
	h := newHarness(t)
	for path, want := range map[string]int{
		"/api/v1/queries/no.such.query":                                 404,
		"/api/v1/queries/sum(up)":                                       404,
		"/api/v1/queries/network.flows?namespace=a%22%7D+or+vector(1)":  400,
		"/api/v1/queries/network.flows?agent=x%7Cy":                     400,
		"/api/v1/queries/network.flows?range=90d":                       400,
		"/api/v1/queries/network.flows?namespace=team-a":                502, // well formed; no backend in this test
		"/api/v1/audit?decision=maybe":                                  400,
		"/api/v1/audit?continue=garbage":                                400,
		"/api/v1/decisions?kind=other":                                  400,
		"/api/v1/decisions?limit=0":                                     400,
		"/api/v1/namespaces/team-a/sessions/s1/events/stream?after=abc": 404, // no such session
	} {
		if status, body := h.do(request{path: path, token: "token-viewer"}); status != want {
			t.Errorf("%s: %d %s, want %d", path, status, body, want)
		}
	}
	p, err := ParseQueryParams(url.Values{"namespace": {"team-a"}, "agent": {"sre"}, "range": {"6h"}}, time.Unix(0, 0))
	if err != nil || p.promSelector(`decision="deny"`) != `{decision="deny",namespace="team-a",agent="sre"}` || p.Step != 10*time.Minute {
		t.Errorf("parameters: %+v, %v", p, err)
	}
}

// A message goes: audit trail, conversation, agent. The agent's answers come
// back as entries of the conversation and reports of the task's state.
func TestConversationWithAnAgent(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	key := conversation.Key{Namespace: "team-a", Session: "s1", UID: "uid-s1"}
	status, body := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/messages", token: "token-operator", body: map[string]string{"text": "hello"}})
	if status != http.StatusAccepted || body != "" {
		t.Fatalf("send: %d %s", status, body)
	}
	h.waitReport(atalayav1.TaskStateCompleted)
	got, _ := h.store.List(context.Background(), key, "")
	var lines []string
	for _, e := range got {
		lines = append(lines, strings.TrimSpace(e.Type+" "+e.Role+" "+e.Text+e.Tool+" "+e.Status))
	}
	want := "message user hello|message agent got: hello|tool  get_status succeeded|message agent done"
	if strings.Join(lines, "|") != want {
		t.Errorf("conversation:\n got %s\nwant %s", strings.Join(lines, "|"), want)
	}
	records := h.trail.Events()
	if len(records) != 1 || records[0].Action != audit.ActionMessageSend || records[0].ActorType != audit.ActorUser || records[0].ActorName != "operator" ||
		records[0].Session != "s1" || strings.Contains(records[0].Message, "hello") || records[0].ArgumentsSHA256 == "" {
		t.Errorf("audit record of the message: %+v", records)
	}
	if task, ok, _ := h.store.Task(context.Background(), key); !ok || task.ID == "" || task.State != atalayav1.TaskStateCompleted {
		t.Errorf("task of the session: %+v", task)
	}
	// The list call returns what the stream carried.
	status, body = h.do(request{path: events, token: "token-viewer"})
	if status != 200 || !strings.Contains(body, `"text":"got: hello"`) || !strings.Contains(body, `"durationMs":3`) {
		t.Errorf("list: %d %s", status, body)
	}
}

// A message that cannot be recorded in the audit trail is not sent.
func TestMessagesFailClosedOnTheAuditTrail(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	h.trail.Err = errors.New("database down")
	status, body := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/messages", token: "token-operator", body: map[string]string{"text": "hello"}})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("send without audit trail: %d %s", status, body)
	}
	if got, _ := h.store.List(context.Background(), conversation.Key{Namespace: "team-a", Session: "s1", UID: "uid-s1"}, ""); len(got) != 0 {
		t.Errorf("the message reached the conversation without a record: %+v", got)
	}
	status, _ = h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/cancel", token: "token-operator", body: map[string]string{}})
	if status != http.StatusServiceUnavailable {
		t.Errorf("cancel without audit trail: %d", status)
	}
	select {
	case r := <-h.reports:
		t.Errorf("something was reported without a record: %v", r)
	case <-time.After(100 * time.Millisecond):
	}
	// With the trail back, the session can still be started: the failed attempt did not take it.
	h.trail.Err = nil
	if status, body := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/messages", token: "token-operator", body: map[string]string{"text": "hello"}}); status != http.StatusAccepted {
		t.Errorf("send once the trail is back: %d %s", status, body)
	}
}

// A sandbox is ready a moment before its agent listens: a message nobody
// took is sent again, and is on record once.
func TestMessageWaitsForAnAgentThatIsNotListeningYet(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	h.notYet.Store(3)
	status, body := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/messages", token: "token-operator", body: map[string]string{"text": "hello"}})
	if status != http.StatusAccepted {
		t.Fatalf("send to an agent that listens a moment later: %d %s", status, body)
	}
	if n := len(h.trail.Events()); n != 1 {
		t.Errorf("the message is on record %d times, want once", n)
	}
	key := conversation.Key{Namespace: "team-a", Session: "s1", UID: "uid-s1"}
	users := 0
	events, _ := h.store.List(context.Background(), key, "")
	for _, e := range events {
		if e.Type == conversation.TypeMessage && e.Role == "user" {
			users++
		}
	}
	if users != 1 {
		t.Errorf("the message is in the conversation %d times, want once", users)
	}
}

// An answer that may come from an agent that took the message is not a
// reason to send it again.
func TestMessageIsNotSentAgainAfterAnAnswerOfTheAgent(t *testing.T) {
	for _, err := range []error{
		&a2a.HTTPError{Status: http.StatusServiceUnavailable, Body: "overloaded"},
		&a2a.HTTPError{Status: http.StatusNotFound, Body: "no such task"},
		&a2a.HTTPError{Status: http.StatusBadGateway, Body: "upstream reset"},
		errors.New("stream broke"),
	} {
		if notThereYet(err) {
			t.Errorf("%v would be sent again", err)
		}
	}
	for _, err := range []error{
		&a2a.HTTPError{Status: http.StatusServiceUnavailable, Body: "connection refused"},
		&a2a.HTTPError{Status: http.StatusNotFound, Body: "route not found"},
		fmt.Errorf("dial: %w", syscall.ECONNREFUSED),
	} {
		if !notThereYet(err) {
			t.Errorf("%v would not be sent again", err)
		}
	}
}

// An agent that never listens is given up on when the time is up, and the
// session can be started again.
func TestMessageGivesUpOnAnAgentThatNeverListens(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	h.manager.StartTimeout = 400 * time.Millisecond
	h.notYet.Store(1 << 20)
	status, body := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/messages", token: "token-operator", body: map[string]string{"text": "hello"}})
	if status != http.StatusServiceUnavailable {
		t.Fatalf("send to an agent that never listens: %d %s", status, body)
	}
	h.notYet.Store(0)
	if status, body := h.do(request{method: http.MethodPost, path: "/api/v1/namespaces/team-a/sessions/s1/messages", token: "token-operator", body: map[string]string{"text": "hello"}}); status != http.StatusAccepted {
		t.Errorf("send once the agent listens: %d %s", status, body)
	}
}

// Which phases take a message, and which a cancellation (docs/bff-api.md).
func TestPhasesThatTakeInput(t *testing.T) {
	cases := []struct {
		phase     atalayav1.SessionPhase
		task      string
		send      int
		cancel    int
		knownTask bool
	}{
		{atalayav1.SessionPending, "", 409, 202, false},
		{atalayav1.SessionWorking, "", 202, 202, false},
		{atalayav1.SessionWorking, atalayav1.TaskStateWorking, 409, 202, true},
		{atalayav1.SessionAwaitingApproval, atalayav1.TaskStateWorking, 409, 202, true},
		{atalayav1.SessionAwaitingInput, atalayav1.TaskStateInputRequired, 409, 202, false}, // its task is not known: nothing to continue
		{atalayav1.SessionCompleted, atalayav1.TaskStateCompleted, 409, 409, true},
		{atalayav1.SessionFailed, atalayav1.TaskStateFailed, 409, 409, true},
		{atalayav1.SessionCancelled, atalayav1.TaskStateCanceled, 409, 409, true},
	}
	for _, c := range cases {
		h := newHarness(t, testSession("team-a", "s1", c.phase, c.task))
		base := "/api/v1/namespaces/team-a/sessions/s1"
		if status, body := h.do(request{method: http.MethodPost, path: base + "/messages", token: "token-operator", body: map[string]string{"text": "hello"}}); status != c.send {
			t.Errorf("message to a %s session (task %q): %d %s, want %d", c.phase, c.task, status, body, c.send)
		}
		if status, body := h.do(request{method: http.MethodPost, path: base + "/cancel", token: "token-operator", body: map[string]string{}}); status != c.cancel {
			t.Errorf("cancelling a %s session: %d %s, want %d", c.phase, status, body, c.cancel)
		}
	}
}

// Input required: the stream of the task ends there, and the next message
// continues the same task.
func TestQuestionAndAnswer(t *testing.T) {
	waiting := testSession("team-a", "s1", atalayav1.SessionWorking, "")
	h := newHarness(t, waiting)
	key := conversation.Key{Namespace: "team-a", Session: "s1", UID: "uid-s1"}
	base := "/api/v1/namespaces/team-a/sessions/s1"
	if status, body := h.do(request{method: http.MethodPost, path: base + "/messages", token: "token-operator", body: map[string]string{"text": "ask"}}); status != http.StatusAccepted {
		t.Fatalf("send: %d %s", status, body)
	}
	h.waitReport(atalayav1.TaskStateInputRequired)
	// The operator has seen the report: the session is AwaitingInput.
	asked := testSession("team-a", "s1", atalayav1.SessionAwaitingInput, atalayav1.TaskStateInputRequired)
	if err := h.server.Sessions.Send(context.Background(), asked, User{Name: "operator"}, "the blue one"); err != nil {
		t.Fatalf("answer: %v", err)
	}
	h.waitReport(atalayav1.TaskStateCompleted)
	got, _ := h.store.List(context.Background(), key, "")
	last := got[len(got)-1]
	if last.Role != "agent" || last.Text != "you said the blue one" {
		t.Errorf("end of the conversation: %+v", last)
	}
	if n := len(h.trail.Events()); n != 2 {
		t.Errorf("both messages must be on record: %d", n)
	}
}

func TestCancelStopsTheTask(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	base := "/api/v1/namespaces/team-a/sessions/s1"
	if status, body := h.do(request{method: http.MethodPost, path: base + "/messages", token: "token-operator", body: map[string]string{"text": "wait"}}); status != http.StatusAccepted {
		t.Fatalf("send: %d %s", status, body)
	}
	h.waitReport(atalayav1.TaskStateWorking)
	working := testSession("team-a", "s1", atalayav1.SessionWorking, atalayav1.TaskStateWorking)
	if err := h.server.Sessions.Cancel(context.Background(), working, User{Name: "operator"}); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	h.waitReport(atalayav1.TaskStateCanceled)
	records := h.trail.Events()
	if last := records[len(records)-1]; last.Action != audit.ActionSessionCancel || last.ActorName != "operator" {
		t.Errorf("record of the cancellation: %+v", last)
	}
}

// The stream starts after the event the console already has and then
// carries what happens, as it happens.
func TestEventStreamResumes(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	key := conversation.Key{Namespace: "team-a", Session: "s1", UID: "uid-s1"}
	ctx := context.Background()
	for _, text := range []string{"one", "two", "three"} {
		if _, err := h.store.Append(ctx, key, conversation.Event{Type: conversation.TypeMessage, Role: "agent", Text: text}, ""); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(h.handler)
	defer server.Close()
	req, _ := http.NewRequest(http.MethodGet, server.URL+events+"/stream?after=1", nil)
	req.Header.Set("Authorization", "Bearer token-viewer")
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" || res.Header.Get("Cache-Control") != "no-cache" || res.Header.Get("X-Accel-Buffering") != "no" {
		t.Fatalf("stream: %d %v", res.StatusCode, res.Header)
	}
	lines := make(chan string, 32)
	go func() {
		scanner := bufio.NewScanner(res.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
	}()
	next := func() (id, text string) {
		t.Helper()
		deadline := time.After(3 * time.Second)
		for {
			select {
			case line := <-lines:
				if v, ok := strings.CutPrefix(line, "id: "); ok {
					id = v
				}
				if v, ok := strings.CutPrefix(line, "data: "); ok {
					var e conversation.Event
					_ = json.Unmarshal([]byte(v), &e)
					return id, e.Text
				}
			case <-deadline:
				t.Fatal("no event on the stream")
			}
		}
	}
	if id, text := next(); id != "2" || text != "two" {
		t.Errorf("first event after=1: #%s %s", id, text)
	}
	if id, text := next(); id != "3" || text != "three" {
		t.Errorf("second event: #%s %s", id, text)
	}
	if _, err := h.store.Append(ctx, key, conversation.Event{Type: conversation.TypeMessage, Role: "agent", Text: "live"}, ""); err != nil {
		t.Fatal(err)
	}
	if id, text := next(); id != "4" || text != "live" {
		t.Errorf("live event: #%s %s", id, text)
	}
}

// The pass-through to the Kubernetes API carries the user's token and no
// other credential, and nothing that could pass for an identity.
func TestKubeProxyForwardsOnlyTheUsersToken(t *testing.T) {
	var seen http.Header
	var path string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen, path = r.Header.Clone(), r.URL.RequestURI()
		w.Header().Set("Content-Type", "application/json")
		flusher := w.(http.Flusher)
		for _, chunk := range []string{`{"type":"ADDED"}` + "\n", `{"type":"MODIFIED"}` + "\n"} {
			_, _ = io.WriteString(w, chunk)
			flusher.Flush()
			time.Sleep(150 * time.Millisecond)
		}
	}))
	defer api.Close()
	target, _ := url.Parse(api.URL)
	proxy := httptest.NewServer(KubeProxy("/k8s/", target, http.DefaultTransport))
	defer proxy.Close()

	res, err := http.Get(proxy.URL + "/k8s/api/v1/namespaces")
	if err != nil || res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("without a token: %v %v", res.StatusCode, err)
	}
	if seen != nil {
		t.Fatal("a request without a token reached the API server")
	}

	req, _ := http.NewRequest(http.MethodGet, proxy.URL+"/k8s/apis/agents.tfg.dev/v1alpha1/agentsessions?watch=true", nil)
	req.Header.Set("Authorization", "Bearer the-users-token")
	req.Header.Set("X-Remote-User", "system:admin")
	req.Header.Set("X-Remote-Group", "system:masters")
	req.Header.Set("X-Forwarded-For", "10.0.0.1")
	req.Header.Set("Cookie", "session=abc")
	req.Header.Set("Impersonate-User", "somebody")
	started := time.Now()
	res, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	reader := bufio.NewReader(res.Body)
	first, _ := reader.ReadString('\n')
	if !strings.Contains(first, "ADDED") || time.Since(started) > 120*time.Millisecond {
		t.Errorf("the first watch event must arrive before the second is written: %q after %s", first, time.Since(started))
	}
	if path != "/apis/agents.tfg.dev/v1alpha1/agentsessions?watch=true" {
		t.Errorf("path at the API server: %s", path)
	}
	if seen.Get("Authorization") != "Bearer the-users-token" {
		t.Errorf("Authorization at the API server: %q", seen.Get("Authorization"))
	}
	for _, name := range []string{"X-Remote-User", "X-Remote-Group", "X-Forwarded-For", "Cookie"} {
		if seen.Get(name) != "" {
			t.Errorf("%s reached the API server: %q", name, seen.Get(name))
		}
	}
	if seen.Get("Impersonate-User") != "somebody" {
		t.Error("Impersonate-* must pass: the API server authorizes it against the user's token")
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Error("answers of the API server must not be sniffed")
	}
}

func TestStaticFilesCarryTheSecurityHeaders(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "assets"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html></html>"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "assets", "app-abc123.js"), []byte("console.log(1)"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("not part of the console"), 0o644)
	handler := StaticHandler(dir)
	get := func(method, path string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(method, path, nil))
		return rec
	}
	index := get(http.MethodGet, "/")
	if index.Code != 200 || index.Header().Get("Cache-Control") != "no-cache" || index.Header().Get("Content-Security-Policy") != ContentSecurityPolicy ||
		index.Header().Get("X-Content-Type-Options") != "nosniff" || index.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Errorf("index: %d %v", index.Code, index.Header())
	}
	if h := index.Header(); h.Get("Access-Control-Allow-Origin") != "" {
		t.Error("no CORS headers: the API is same-origin only")
	}
	asset := get(http.MethodGet, "/assets/app-abc123.js")
	if asset.Code != 200 || !strings.Contains(asset.Header().Get("Cache-Control"), "immutable") || asset.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("asset: %d %v", asset.Code, asset.Header())
	}
	for _, path := range []string{"/secret.txt", "/assets/", "/assets/../secret.txt", "/assets/missing.js", "/sessions"} {
		if rec := get(http.MethodGet, path); rec.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	if rec := get(http.MethodPost, "/"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /: %d", rec.Code)
	}
}

func TestSelfSignedCertificateIsTrustedThroughItsCA(t *testing.T) {
	cert, ca, err := SelfSigned([]string{"atalaya-bff.atalaya-system.svc", "127.0.0.1"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("the CA is not a certificate")
	}
	for _, name := range []string{"atalaya-bff.atalaya-system.svc", "127.0.0.1"} {
		if _, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: name}); err != nil {
			t.Errorf("verifying for %s: %v", name, err)
		}
	}
	if _, err := cert.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: "other.example"}); err == nil {
		t.Error("the certificate must not be valid for other names")
	}
}

// refusedOverOneConnection sends, over a single HTTP/1.1 connection, a
// request with a body larger than what net/http reads by itself for a
// handler that did not, and then a second request. It returns the two
// statuses; an error means the server gave the connection up.
func refusedOverOneConnection(t *testing.T, addr, path string, header map[string]string) (int, int, error) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	reader := bufio.NewReader(conn)
	body := `{"text":"` + strings.Repeat("a", 600<<10) + `"}`
	send := func(body string) (int, error) {
		req, _ := http.NewRequest(http.MethodPost, "http://"+addr+path, strings.NewReader(body))
		for k, v := range header {
			req.Header.Set(k, v)
		}
		if err := req.Write(conn); err != nil {
			return 0, fmt.Errorf("writing the request: %w", err)
		}
		res, err := http.ReadResponse(reader, req)
		if err != nil {
			return 0, fmt.Errorf("reading the answer: %w", err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.Close {
			return res.StatusCode, errors.New("the server asked to close the connection")
		}
		return res.StatusCode, nil
	}
	first, err := send(body)
	if err != nil {
		return first, 0, err
	}
	second, err := send(`{"text":"again"}`)
	return first, second, err
}

// A request that is refused without its body being read must not cost the
// client its connection: "kubectl port-forward" ends its whole session at
// the TCP reset that follows (seen with the consoles: a 403 to a request
// with a body of more than 256 KiB).
func TestARefusalDoesNotResetTheConnection(t *testing.T) {
	h := newHarness(t, testSession("team-a", "s1", atalayav1.SessionWorking, ""))
	server := httptest.NewServer(h.handler)
	defer server.Close()
	addr := strings.TrimPrefix(server.URL, "http://")
	const messages = "/api/v1/namespaces/team-a/sessions/s1/messages"

	for name, tc := range map[string]struct {
		header map[string]string
		want   int
	}{
		"403: the user may only read":  {map[string]string{"Authorization": "Bearer token-viewer"}, http.StatusForbidden},
		"401: nobody is asking":        {nil, http.StatusUnauthorized},
		"404: no such path, with body": {map[string]string{"Authorization": "Bearer token-viewer"}, http.StatusNotFound},
	} {
		path := messages
		if tc.want == http.StatusNotFound {
			path = "/api/v1/no-such-thing"
		}
		first, second, err := refusedOverOneConnection(t, addr, path, tc.header)
		if err != nil || first != tc.want || second != tc.want {
			t.Errorf("%s: answers %d and %d over one connection, want %d twice (%v)", name, first, second, tc.want, err)
		}
	}

	// Without the draining the same exchange loses the connection: the test
	// above is not passing by accident.
	bare := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }))
	defer bare.Close()
	if _, _, err := refusedOverOneConnection(t, strings.TrimPrefix(bare.URL, "http://"), "/", nil); err == nil {
		t.Error("net/http kept the connection of a refused request with a large unread body: this test proves nothing any more")
	}
}

// The same through the pass-through to the Kubernetes API, which answers 403
// without reading the body and whose transport closes the body it was given.
func TestKubeProxyRefusalDoesNotResetTheConnection(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","code":403}`)
	}))
	defer api.Close()
	target, _ := url.Parse(api.URL)
	proxy := httptest.NewServer(drainUnread(KubeProxy("/k8s/", target, http.DefaultTransport)))
	defer proxy.Close()
	first, second, err := refusedOverOneConnection(t, strings.TrimPrefix(proxy.URL, "http://"),
		"/k8s/apis/agents.tfg.dev/v1alpha1/namespaces/team-a/agentsessions", map[string]string{"Authorization": "Bearer token-viewer"})
	if err != nil || first != http.StatusForbidden || second != http.StatusForbidden {
		t.Fatalf("answers %d and %d over one connection, want 403 twice (%v)", first, second, err)
	}
}
