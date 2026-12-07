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
	"io"
	"log/slog"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	atalayav1 "github.com/pabpereza/atalaya/api/v1alpha1"
	"github.com/pabpereza/atalaya/internal/audit"
	"github.com/pabpereza/atalaya/internal/sshexec"
)

// The connectors with their audit trail in PostgreSQL: what they
// ran for an agent is written to the database, and a call whose record
// cannot be written does not give the agent anything.

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestHTTPFailsClosedWhenTheTrailCannotBeWritten(t *testing.T) {
	server := newAPI(t, nil)
	down := &audit.Memory{Err: errors.New("the database is down")}
	backend := &HTTP{Secrets: &fakeSecrets{value: secret}, Audit: down}
	c := httpConnector(server.URL, &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api", Key: "token"}})

	// An allowed call: nothing is sent, because the trail could not be told first.
	res := backend.Call(context.Background(), c, caller, "get_item", json.RawMessage(`{"path":{"id":"42"}}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) {
		t.Fatalf("a call that could not be recorded was answered: %+v", res)
	}
	if len(server.requests) != 0 {
		t.Fatalf("the trail is down, yet %d request(s) reached the API", len(server.requests))
	}
	if strings.Contains(res.Text, "/v1/items/42") || strings.Contains(res.Text, "authorization") || strings.Contains(res.Text, secret) {
		t.Fatalf("the withheld answer leaks the API's response: %s", res.Text)
	}
	// A refusal that cannot be recorded is still a refusal, and nothing is sent.
	sent := len(server.requests)
	res = backend.Call(context.Background(), c, caller, "no_such_operation", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) || len(server.requests) != sent {
		t.Fatalf("refusal with the trail down: %+v, %d requests sent", res, len(server.requests)-sent)
	}
}

func TestSSHFailsClosedWhenTheTrailCannotBeWritten(t *testing.T) {
	backend := &SSH{Audit: &audit.Memory{Err: errors.New("the database is down")}}
	c := &atalayav1.Connector{Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorSSH, SSH: &atalayav1.SSHConnector{}}}
	res := backend.Call(context.Background(), c, caller, "shell", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) {
		t.Fatalf("refusal with the trail down: %+v", res)
	}
}

// --audit=postgres without a usable database: the process starts, and every
// call is refused. A missing Secret must not turn the trail off.
func TestPostgresModeWithoutADatabaseRefusesEveryCall(t *testing.T) {
	for name, dsn := range map[string]string{"no DSN": "", "a DSN that cannot be parsed": "postgres://user:pass word@:not-a-port/db"} {
		t.Setenv(audit.DSNEnvVar, dsn)
		sink := Flags{Audit: audit.ModePostgres}.AuditTrail("http-connector", quiet, prometheus.NewRegistry())
		if sink == nil {
			t.Fatalf("%s: no sink", name)
		}
		server := newAPI(t, nil)
		backend := &HTTP{Secrets: &fakeSecrets{value: secret}, Audit: sink}
		res := backend.Call(context.Background(), httpConnector(server.URL, nil), caller, "get_item", json.RawMessage(`{"path":{"id":"42"}}`))
		if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) {
			t.Errorf("%s: the call was answered: %+v", name, res)
		}
	}
	// A database that does not answer: the write fails within its timeout.
	t.Setenv(audit.DSNEnvVar, "postgres://atalaya_app:x@127.0.0.1:1/atalaya?sslmode=disable&connect_timeout=1")
	sink := Flags{Audit: audit.ModePostgres}.AuditTrail("ssh-connector", quiet, prometheus.NewRegistry())
	start := time.Now()
	res := (&SSH{Audit: sink}).Call(context.Background(), &atalayav1.Connector{Spec: atalayav1.ConnectorSpec{Type: atalayav1.ConnectorSSH, SSH: &atalayav1.SSHConnector{}}}, caller, "shell", json.RawMessage(`{}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) {
		t.Errorf("unreachable database: %+v", res)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Errorf("the refusal took %s: a call must not wait for ever for the database", took)
	}
	// The default stays the process's output: nothing above applies.
	t.Setenv(audit.DSNEnvVar, "")
	if sink := (Flags{Audit: audit.ModeLog}).AuditTrail("http-connector", quiet, prometheus.NewRegistry()); sink.Record(context.Background(), audit.Event{Kind: audit.KindExecution}) != nil {
		t.Error("the log trail refused a record")
	}
}

// Against a real PostgreSQL (make test-postgres): the connector's record
// lands in the audit trail, with the connector as its source.
func TestConnectorRecordsInPostgres(t *testing.T) {
	dsn := os.Getenv(audit.TestDSNEnvVar)
	if dsn == "" {
		t.Skipf("%s is not set: run `make test-postgres` to test against the lab's PostgreSQL", audit.TestDSNEnvVar)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	name := fmt.Sprintf("atalaya_test_connector_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("creating the test database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the DSN must be a URL")
	}
	u.Path = "/" + name
	db, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	if _, err := db.Exec(ctx, audit.Schema); err != nil {
		t.Fatalf("applying the schema: %v", err)
	}

	// The connector opens its trail the way its process does: from the flag and the variable.
	t.Setenv(audit.DSNEnvVar, u.String())
	registry := prometheus.NewRegistry()
	sink := Flags{Audit: audit.ModePostgres}.AuditTrail("http-connector", quiet, registry)
	server := newAPI(t, nil)
	backend := &HTTP{Secrets: &fakeSecrets{value: secret}, Audit: sink}
	c := httpConnector(server.URL, &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api", Key: "token"}})
	if res := backend.Call(ctx, c, caller, "get_item", json.RawMessage(`{"path":{"id":"42"}}`)); res.IsError {
		t.Fatalf("allowed call with the trail in PostgreSQL: %s", res.Text)
	}
	if res := backend.Call(ctx, c, caller, "no_such_operation", json.RawMessage(`{}`)); !res.IsError || strings.Contains(res.Text, ReasonAuditUnavailable) {
		t.Fatalf("refused call: %+v", res)
	}

	rows, err := db.Query(ctx, `SELECT source, action, decision, namespace, agent, session, connector, tool, policy_id, credential_ref, attributes::text FROM audit_events ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var decisions []string
	for rows.Next() {
		var source, action, decision, namespace, agent, session, connector, tool, policy, credential, attributes string
		if err := rows.Scan(&source, &action, &decision, &namespace, &agent, &session, &connector, &tool, &policy, &credential, &attributes); err != nil {
			t.Fatal(err)
		}
		if source != "http-connector" || action != audit.ActionExecution || namespace != "team" || agent != "agent" || session != "s1" || connector != "api" || policy != "grant/rule" {
			t.Errorf("record: source=%s action=%s who=%s/%s/%s connector=%s policy=%s", source, action, namespace, agent, session, connector, policy)
		}
		if strings.Contains(attributes, secret) || strings.Contains(credential, secret) {
			t.Errorf("the credential is in the audit trail: %s %s", credential, attributes)
		}
		decisions = append(decisions, decision+":"+tool)
	}
	if got := strings.Join(decisions, ","); got != "allow:get_item,deny:no_such_operation" {
		t.Fatalf("records in the trail: %q", got)
	}
	// And the write is measured, for the alert on a trail that is slow or failing.
	families, _ := registry.Gather()
	measured := false
	for _, f := range families {
		measured = measured || f.GetName() == "atalaya_audit_write_duration_seconds"
	}
	if !measured {
		t.Error("the writes are not measured")
	}
}

// failingAfter is a trail that takes its first records and then goes down:
// the database that falls between the decision and the end of the execution.
type failingAfter struct {
	audit.Memory
	left int
}

func (f *failingAfter) Record(ctx context.Context, e audit.Event) error {
	if f.left <= 0 {
		return errors.New("the database is down")
	}
	f.left--
	return f.Memory.Record(ctx, e)
}

// The trail goes down while the request is on its way: it was sent, so its
// answer is withheld, and the trail already says that it was about to be.
func TestHTTPRecordsTheRequestBeforeSendingIt(t *testing.T) {
	server := newAPI(t, nil)
	trail := &failingAfter{left: 1}
	backend := &HTTP{Secrets: &fakeSecrets{value: secret}, Audit: trail}
	c := httpConnector(server.URL, &atalayav1.CredentialInjection{SecretRef: atalayav1.SecretRef{Path: "platform/connectors/api", Key: "token"}})
	res := backend.Call(context.Background(), c, caller, "get_item", json.RawMessage(`{"path":{"id":"42"}}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) || strings.Contains(res.Text, "/v1/items/42") {
		t.Fatalf("the answer of a request whose outcome could not be recorded: %+v", res)
	}
	if len(server.requests) != 1 {
		t.Fatalf("%d requests reached the API", len(server.requests))
	}
	events := trail.Events()
	if len(events) != 1 || events[0].Kind != audit.KindExecutionStarted || events[0].Session != "s1" || events[0].Attributes["url.path"] != "/v1/items/42" {
		t.Fatalf("the trail must know of the request that was sent: %+v", events)
	}
}

// countingSigner is a certificate authority that refuses to sign and counts
// how often it was asked: asking is the first thing an execution does.
type countingSigner struct{ asked int }

func (s *countingSigner) Sign(context.Context, string, string, string, time.Duration, string) (string, error) {
	s.asked++
	return "", errors.New("no certificate in this test")
}

func sshConnector() *atalayav1.Connector {
	return &atalayav1.Connector{ObjectMeta: metav1.ObjectMeta{Name: "hosts", UID: "ssh-uid"}, Spec: atalayav1.ConnectorSpec{
		Type: atalayav1.ConnectorSSH,
		SSH: &atalayav1.SSHConnector{
			Hosts: []string{"web-01.staging"}, User: "agent",
			Auth:       atalayav1.SSHAuth{SecretRef: atalayav1.SecretRef{Path: "ssh-client-signer/sign/agent-readonly"}, Principal: "agent-readonly"},
			KnownHosts: []string{"web-01.staging ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIDUQ+G5+Fkb8Nuv6a+xbyJ6Tj9AbmBcxYqUplrS/chEL"},
			Commands:   []atalayav1.SSHCommand{{Binary: "df"}},
		},
	}}
}

// An allowed command with the trail down: no certificate is asked for and no
// connection is made. Before, the command ran and only its output was kept.
func TestSSHRunsNothingWhenTheTrailCannotBeWritten(t *testing.T) {
	signer := &countingSigner{}
	backend := &SSH{Runner: &sshexec.Runner{Signer: signer, Timeout: time.Second}, Audit: &audit.Memory{Err: errors.New("the database is down")}}
	res := backend.Call(context.Background(), sshConnector(), caller, SSHTool, json.RawMessage(`{"host":"web-01.staging","command":"df"}`))
	if !res.IsError || !strings.Contains(res.Text, ReasonAuditUnavailable) || !strings.Contains(res.Text, "nothing was run") {
		t.Fatalf("an allowed command with the trail down: %+v", res)
	}
	if signer.asked != 0 {
		t.Fatalf("the trail is down, yet the execution started (%d certificate request(s))", signer.asked)
	}
}

// With the trail up, the record of what is about to run is written before the
// execution starts, and the record of how it ended follows.
func TestSSHRecordsTheCommandBeforeRunningIt(t *testing.T) {
	signer := &countingSigner{}
	trail := &audit.Memory{}
	backend := &SSH{Runner: &sshexec.Runner{Signer: signer, Timeout: time.Second}, Audit: trail}
	res := backend.Call(context.Background(), sshConnector(), caller, SSHTool, json.RawMessage(`{"host":"web-01.staging","command":"df"}`))
	if !res.IsError || signer.asked != 1 {
		t.Fatalf("the execution must have started and failed at the certificate: %+v (%d certificate request(s))", res, signer.asked)
	}
	events := trail.Events()
	if len(events) != 2 {
		t.Fatalf("%d audit events, want the start and the outcome", len(events))
	}
	if s := events[0]; s.Kind != audit.KindExecutionStarted || s.Decision != audit.Allow || s.Reason != ReasonStarted || s.Session != "s1" ||
		s.Attributes["ssh.host"] != "web-01.staging" || s.CredentialRef == "" || !strings.Contains(s.Message, "df") {
		t.Errorf("record written before the execution: %+v", s)
	}
	if o := events[1]; o.Kind != audit.KindExecution || o.Decision != audit.Deny || o.Reason != ReasonCredential {
		t.Errorf("record of the outcome: %+v", o)
	}
	// The two records do not share their attributes: the outcome's must not
	// show up in what was written before.
	if _, leaked := events[0].Attributes["ssh.certificate.issuance_ms"]; leaked {
		t.Error("the record written before the execution carries attributes of its outcome")
	}
}
