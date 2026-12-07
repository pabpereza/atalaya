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

package audit

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// testDatabase creates an empty database with the schema applied and
// returns a pool for the owner and one for the application role.
func testDatabase(t *testing.T) (owner, app *pgxpool.Pool) {
	t.Helper()
	dsn := os.Getenv(TestDSNEnvVar)
	if dsn == "" {
		t.Skipf("%s is not set: run `make test-postgres` to test against the lab's PostgreSQL", TestDSNEnvVar)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connecting: %v", err)
	}
	name := fmt.Sprintf("atalaya_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatalf("creating the test database: %v", err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the DSN must be a URL")
	}
	u.Path = "/" + name
	owner, err = pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Exec(ctx, Schema); err != nil {
		t.Fatalf("applying the schema: %v", err)
	}
	// The same server and database, as the role the platform's components use.
	cfg, _ := pgxpool.ParseConfig(u.String())
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE atalaya_app")
		return err
	}
	app, err = pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		app.Close()
		owner.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})
	return owner, app
}

func refused(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501" // insufficient_privilege
}

func TestPostgresTrailIsAppendOnly(t *testing.T) {
	owner, app := testDatabase(t)
	ctx := context.Background()
	sink := &Postgres{pool: app, Source: "test", Timeout: 3 * time.Second}

	if err := sink.Record(ctx, Event{Kind: KindDecision, Decision: Deny, Reason: "tool-not-allowed", Namespace: "team", Agent: "a", Session: "s1", Connector: "c", Tool: "drop"}); err != nil {
		t.Fatalf("the application role must be able to write: %v", err)
	}
	entries, _, err := sink.List(ctx, Filter{Namespace: "team"})
	if err != nil || len(entries) != 1 {
		t.Fatalf("the application role must be able to read: %v, %d entries", err, len(entries))
	}

	// 1. Privileges: the application role cannot change or remove anything.
	for _, statement := range []string{
		"UPDATE audit_events SET decision = 'allow'",
		"DELETE FROM audit_events",
		"TRUNCATE audit_events",
		"DROP TABLE audit_events",
		"ALTER TABLE audit_events DISABLE TRIGGER audit_events_no_change",
	} {
		if _, err := app.Exec(ctx, statement); !refused(err) {
			t.Errorf("as the application role, %q must be refused; got %v", statement, err)
		}
	}
	// 2. Triggers: not even the owner changes or removes a record by mistake.
	for _, statement := range []string{
		"UPDATE audit_events SET decision = 'allow'",
		"DELETE FROM audit_events",
		"TRUNCATE audit_events",
	} {
		_, err := owner.Exec(ctx, statement)
		if !refused(err) || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("as the owner, %q must be stopped by the trigger; got %v", statement, err)
		}
	}
	entries, _, err = sink.List(ctx, Filter{})
	if err != nil || len(entries) != 1 || entries[0].Decision != Deny {
		t.Fatalf("the record must be intact: %v, %+v", err, entries)
	}
}

func TestPostgresDerivedRecordsAndFilters(t *testing.T) {
	_, app := testDatabase(t)
	ctx := context.Background()
	sink := &Postgres{pool: app, Source: "pdp", Timeout: 3 * time.Second}

	// An approved call that used a credential says three things.
	if err := sink.Record(ctx, Event{
		Kind: KindDecision, Decision: Allow, Reason: "approved", PolicyID: "grant/rule", Namespace: "team", Agent: "sre", Session: "s1",
		Connector: "ops", Tool: "restart", Approval: "s1-abc", Approver: "maria@example.com", CredentialRef: "kubernetes:ops#token", TraceID: "4bf92f3577b34da6a3ce929d0e0e4736",
	}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Record(ctx, Event{Kind: KindRecord, Action: ActionMessageSend, ActorType: ActorUser, ActorName: "pablo", Namespace: "other", Session: "s2", Message: "hello_100%"}); err != nil {
		t.Fatal(err)
	}
	actions := func(f Filter) []string {
		entries, _, err := sink.List(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Action+"|"+e.ActorType+":"+e.ActorName)
		}
		return out
	}
	got := strings.Join(actions(Filter{Namespace: "team"}), " ")
	want := "approval.approve|user:maria@example.com credential.use|agent:team/sre tool.call|agent:team/sre"
	if got != want {
		t.Errorf("records of an approved call:\n got %s\nwant %s", got, want)
	}
	if got := actions(Filter{Action: ActionCredentialUse}); len(got) != 1 {
		t.Errorf("filter by action: %v", got)
	}
	if got := actions(Filter{Actor: "MARIA"}); len(got) != 1 {
		t.Errorf("filter by actor substring: %v", got)
	}
	// Wildcards in what the user typed are text, not patterns.
	if got := actions(Filter{Text: "hello_100%"}); len(got) != 1 {
		t.Errorf("free text: %v", got)
	}
	if got := actions(Filter{Text: "h%o"}); len(got) != 0 {
		t.Errorf("a %% typed by the user must not act as a wildcard: %v", got)
	}
	// An attempt at SQL in a filter is only a value that matches nothing.
	if got := actions(Filter{Namespace: "team' OR '1'='1"}); len(got) != 0 {
		t.Errorf("filter values must never be part of the statement: %v", got)
	}

	// Pages: newest first, each page continues where the previous ended.
	page, more, err := sink.List(ctx, Filter{Limit: 3})
	if err != nil || len(page) != 3 || !more {
		t.Fatalf("first page: %d entries, more=%v, %v", len(page), more, err)
	}
	cursor, err := ParseCursor(Cursor(page[2].ID))
	if err != nil || cursor != page[2].ID {
		t.Fatalf("cursor round trip: %d, %v", cursor, err)
	}
	rest, more, err := sink.List(ctx, Filter{Limit: 3, Before: cursor})
	if err != nil || len(rest) != 1 || more || rest[0].ID >= page[2].ID {
		t.Fatalf("second page: %+v, more=%v, %v", rest, more, err)
	}
	if rest[0].TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Errorf("the trace must be stored with the record: %q", rest[0].TraceID)
	}
}

func TestPostgresFailsWhenTheDatabaseIsGone(t *testing.T) {
	_, app := testDatabase(t)
	sink := &Postgres{pool: app, Source: "test", Timeout: time.Second}
	app.Close()
	if err := sink.Record(context.Background(), Event{Kind: KindDecision, Decision: Allow}); err == nil {
		t.Fatal("a record that is not written must be an error: the caller denies on it")
	}
}

func TestListenAnnouncesNewRecords(t *testing.T) {
	owner, app := testDatabase(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := &Postgres{pool: app, Source: "test", Timeout: 3 * time.Second}
	ready, ids := make(chan struct{}, 1), make(chan int64, 4)
	go Listen(ctx, owner, NotifyChannel, func() { ready <- struct{}{} }, func(id int64) { ids <- id })
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("the listener did not connect")
	}
	if err := sink.Record(ctx, Event{Kind: KindDecision, Decision: Allow, Namespace: "team"}); err != nil {
		t.Fatal(err)
	}
	select {
	case id := <-ids:
		if id <= 0 {
			t.Fatalf("announced id %d", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the new record was not announced")
	}
}

func TestCursorRejectsGarbage(t *testing.T) {
	for _, token := range []string{"", "abc", "djE6LTE", "djI6MQ"} {
		if _, err := ParseCursor(token); err == nil {
			t.Errorf("token %q must be refused", token)
		}
	}
}

func TestTeeFailsOnlyWithTheRequiredSink(t *testing.T) {
	required, copyOK, broken := &Memory{}, &Memory{}, &Memory{Err: errors.New("down")}
	if err := Tee(required, copyOK, broken).Record(context.Background(), Event{Kind: KindDecision}); err != nil {
		t.Fatalf("a failing copy must not fail the record: %v", err)
	}
	if len(required.Events()) != 1 || len(copyOK.Events()) != 1 {
		t.Fatal("the record must reach the required sink and the copies")
	}
	if err := Tee(broken, copyOK).Record(context.Background(), Event{Kind: KindDecision}); err == nil {
		t.Fatal("a failing required sink must fail the record")
	}
}
