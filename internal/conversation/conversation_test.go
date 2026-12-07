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

package conversation

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/pabpereza/atalaya/internal/audit"
)

// conformance is what every Store must do.
func conformance(t *testing.T, s Store) {
	t.Helper()
	ctx := context.Background()
	a := Key{Namespace: "team", Session: "s1", UID: "uid-1"}
	again := Key{Namespace: "team", Session: "s1", UID: "uid-2"} // deleted and created again under the same name
	other := Key{Namespace: "team", Session: "s2", UID: "uid-3"}

	first, err := s.Append(ctx, a, Event{Type: TypeMessage, Role: "user", Text: "hello"}, "trace-1")
	if err != nil || first.ID == "" || first.Time.IsZero() {
		t.Fatalf("append: %+v, %v", first, err)
	}
	second, _ := s.Append(ctx, a, Event{Type: TypeTool, Connector: "ops", Tool: "restart", Status: ToolAwaitingApproval, Approval: "s1-abc", PolicyID: "g/r"}, "")
	third, _ := s.Append(ctx, a, Event{Type: TypeStatus, Phase: "Working"}, "")
	if _, err := s.Append(ctx, other, Event{Type: TypeMessage, Role: "user", Text: "elsewhere"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Append(ctx, again, Event{Type: TypeMessage, Role: "user", Text: "a new session"}, ""); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(ctx, a, "")
	if err != nil || len(all) != 3 || all[0].Text != "hello" || all[1].Approval != "s1-abc" || all[2].Phase != "Working" {
		t.Fatalf("list: %+v, %v", all, err)
	}
	if !(all[0].ID == first.ID && all[1].ID == second.ID && all[2].ID == third.ID) {
		t.Errorf("identifiers of the list differ from those of the appends: %+v", all)
	}
	rest, err := s.List(ctx, a, first.ID)
	if err != nil || len(rest) != 2 || rest[0].ID != second.ID {
		t.Errorf("list after the first entry: %+v, %v", rest, err)
	}
	if none, err := s.List(ctx, a, third.ID); err != nil || len(none) != 0 || none == nil {
		t.Errorf("list after the last entry must be empty, not nil: %+v, %v", none, err)
	}
	if _, err := s.List(ctx, a, "abc"); !errors.Is(err, ErrBadCursor) {
		t.Errorf("a cursor that is not an identifier: %v", err)
	}
	// A session created again under the same name does not inherit the conversation.
	if fresh, _ := s.List(ctx, again, ""); len(fresh) != 1 || fresh[0].Text != "a new session" {
		t.Errorf("conversation of the new session: %+v", fresh)
	}

	if known, err := s.Has(ctx, a, TypeTool, "approval", "s1-abc"); err != nil || !known {
		t.Errorf("Has an entry that exists: %v, %v", known, err)
	}
	if known, _ := s.Has(ctx, other, TypeTool, "approval", "s1-abc"); known {
		t.Error("Has must look in one conversation only")
	}
	if last, ok, err := s.Last(ctx, a, TypeStatus); err != nil || !ok || last.Phase != "Working" {
		t.Errorf("Last: %+v, %v, %v", last, ok, err)
	}
	if _, ok, _ := s.Last(ctx, other, TypeStatus); ok {
		t.Error("Last of a type the conversation does not have")
	}

	// The task of a session is claimed once.
	if claimed, err := s.Claim(ctx, a); err != nil || !claimed {
		t.Fatalf("first claim: %v, %v", claimed, err)
	}
	if claimed, _ := s.Claim(ctx, a); claimed {
		t.Error("the task was claimed twice")
	}
	// A claim whose task never started can be given back, and taken again.
	if err := s.Release(ctx, a); err != nil {
		t.Fatal(err)
	}
	if claimed, _ := s.Claim(ctx, a); !claimed {
		t.Error("a released claim cannot be taken again")
	}
	if err := s.SetTask(ctx, a, Task{ID: "task-1", ContextID: "ctx-1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTask(ctx, a, Task{State: "working"}); err != nil {
		t.Fatal(err)
	}
	if task, ok, err := s.Task(ctx, a); err != nil || !ok || task.ID != "task-1" || task.ContextID != "ctx-1" || task.State != "working" {
		t.Errorf("task: %+v, %v, %v", task, ok, err)
	}
	// Once the task exists the claim stays.
	_ = s.Release(ctx, a)
	if claimed, _ := s.Claim(ctx, a); claimed {
		t.Error("a claim with a task must not be released")
	}
	if _, ok, _ := s.Task(ctx, other); ok {
		t.Error("a session nobody claimed has no task")
	}
}

func TestMemoryStore(t *testing.T) {
	var announced []int64
	m := &Memory{Changed: func(id int64) { announced = append(announced, id) }}
	conformance(t, m)
	if len(announced) != 5 {
		t.Errorf("every new entry must be announced: %v", announced)
	}
	if key, ok, _ := m.Session(context.Background(), announced[0]); !ok || key.Session != "s1" {
		t.Errorf("Session of an entry: %+v, %v", key, ok)
	}
}

// The PostgreSQL store needs a database: see audit.TestDSNEnvVar.
func TestPostgresStore(t *testing.T) {
	dsn := os.Getenv(audit.TestDSNEnvVar)
	if dsn == "" {
		t.Skipf("%s is not set: run `make test-postgres` to test against the lab's PostgreSQL", audit.TestDSNEnvVar)
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("atalaya_test_%d", time.Now().UnixNano())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(dsn)
	u.Path = "/" + name
	owner, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, schema := range []string{audit.Schema, Schema} {
		if _, err := owner.Exec(ctx, schema); err != nil {
			t.Fatalf("applying the schema: %v", err)
		}
	}
	cfg, _ := pgxpool.ParseConfig(u.String())
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE atalaya_app")
		return err
	}
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		app.Close()
		owner.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(ctx)
	})

	store := &Postgres{Pool: app}
	announced := make(chan int64, 16)
	listening := make(chan struct{}, 1)
	listenCtx, stop := context.WithCancel(ctx)
	defer stop()
	go audit.Listen(listenCtx, owner, NotifyChannel, func() { listening <- struct{}{} }, func(id int64) { announced <- id })
	<-listening
	conformance(t, store)
	select {
	case id := <-announced:
		if key, ok, err := store.Session(ctx, id); err != nil || !ok || key.Namespace != "team" {
			t.Errorf("Session of the announced entry %d: %+v, %v, %v", id, key, ok, err)
		}
	case <-time.After(5 * time.Second):
		t.Error("new entries were not announced")
	}

	// The history is not rewritten: the role of the platform's components
	// can add entries and read them, nothing else.
	for _, statement := range []string{"UPDATE conversation_events SET payload = '{}'", "DELETE FROM conversation_events", "TRUNCATE conversation_events"} {
		_, err := app.Exec(ctx, statement)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
			t.Errorf("as the application role, %q must be refused; got %v", statement, err)
		}
	}
}
