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

// Package conversation keeps the history of the sessions' conversations
// outside the sandboxes: what the user said, what the agent
// answered, the tool calls it made and the phases the session went through.
// It is what the consoles show, in the shape docs/bff-api.md gives it.
package conversation

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Schema is the SQL that creates the tables, applied by the owner of the
// database after the audit schema.
//
//go:embed schema.sql
var Schema string

// NotifyChannel is the PostgreSQL channel on which every new entry is announced.
const NotifyChannel = "atalaya_conversation"

// Types of entry.
const (
	TypeMessage = "message"
	TypeTool    = "tool"
	TypeStatus  = "status"
)

// Statuses of a tool entry.
const (
	ToolStarted          = "started"
	ToolSucceeded        = "succeeded"
	ToolFailed           = "failed"
	ToolDenied           = "denied"
	ToolAwaitingApproval = "awaiting-approval"
)

// Event is one entry of a conversation, exactly as the consoles get it.
type Event struct {
	ID   string    `json:"id"`
	Time time.Time `json:"time"`
	Type string    `json:"type"`

	// message
	Role string `json:"role,omitempty"`
	Text string `json:"text,omitempty"`

	// tool
	Connector  string `json:"connector,omitempty"`
	Tool       string `json:"tool,omitempty"`
	Arguments  string `json:"arguments,omitempty"`
	Status     string `json:"status,omitempty"`
	Approval   string `json:"approval,omitempty"`
	DurationMs int64  `json:"durationMs,omitempty"`
	PolicyID   string `json:"policyId,omitempty"`

	// status
	Phase string `json:"phase,omitempty"`

	// tool and status
	Message string `json:"message,omitempty"`
}

// Key identifies the conversation of one session. The UID tells a session
// from another one created later under the same name.
type Key struct {
	Namespace, Session, UID string
}

// Task is the A2A task behind a session.
type Task struct {
	ID, ContextID string
	// State is the last A2A state seen, as the session's annotation carries it.
	State string
}

// Store keeps conversations.
type Store interface {
	// Append adds an entry and returns it with its identifier. Entries are
	// never changed afterwards.
	Append(ctx context.Context, key Key, e Event, traceID string) (Event, error)
	// List returns the entries of a conversation after the given identifier
	// ("" for all of them), oldest first.
	List(ctx context.Context, key Key, after string) ([]Event, error)
	// Session tells which session an entry belongs to; ok is false if the
	// entry does not exist.
	Session(ctx context.Context, id int64) (key Key, ok bool, err error)
	// Has tells whether the conversation has an entry of the given type
	// whose field (a JSON key of the entry) has the given value.
	Has(ctx context.Context, key Key, typ, field, value string) (bool, error)
	// Last returns the most recent entry of a type, if there is one.
	Last(ctx context.Context, key Key, typ string) (Event, bool, error)
	// Claim reserves the session's task for the caller: it returns true
	// only for the first caller, which is the one that starts the task.
	Claim(ctx context.Context, key Key) (bool, error)
	// Release gives back a claim whose task never started (the agent did
	// not take the message), so that the session can be started again.
	Release(ctx context.Context, key Key) error
	// Task returns the session's task, if it was claimed.
	Task(ctx context.Context, key Key) (Task, bool, error)
	// SetTask records what is known about the session's task; empty fields
	// keep their value.
	SetTask(ctx context.Context, key Key, t Task) error
}

// ErrBadCursor: the "after" of a List is not an identifier.
var ErrBadCursor = errors.New("after must be the id of an event")

func parseAfter(after string) (int64, error) {
	if after == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(after, 10, 64)
	if err != nil || id < 0 {
		return 0, ErrBadCursor
	}
	return id, nil
}

// Postgres is the Store on PostgreSQL.
type Postgres struct{ Pool *pgxpool.Pool }

var _ Store = (*Postgres)(nil)

func (p *Postgres) Append(ctx context.Context, key Key, e Event, traceID string) (Event, error) {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Time = e.Time.UTC()
	e.ID = ""
	payload, err := json.Marshal(e)
	if err != nil {
		return e, err
	}
	var id int64
	err = p.Pool.QueryRow(ctx,
		`INSERT INTO conversation_events (namespace, session, session_uid, time, type, payload, trace_id) VALUES ($1,$2,$3,$4,$5,$6,$7) RETURNING id`,
		key.Namespace, key.Session, key.UID, e.Time, e.Type, payload, traceID).Scan(&id)
	if err != nil {
		return e, err
	}
	e.ID = strconv.FormatInt(id, 10)
	return e, nil
}

func scanEvent(id int64, payload []byte) (Event, error) {
	var e Event
	if err := json.Unmarshal(payload, &e); err != nil {
		return e, err
	}
	e.ID = strconv.FormatInt(id, 10)
	return e, nil
}

func (p *Postgres) List(ctx context.Context, key Key, after string) ([]Event, error) {
	from, err := parseAfter(after)
	if err != nil {
		return nil, err
	}
	rows, err := p.Pool.Query(ctx,
		`SELECT id, payload FROM conversation_events WHERE namespace=$1 AND session=$2 AND session_uid=$3 AND id > $4 ORDER BY id LIMIT 5000`,
		key.Namespace, key.Session, key.UID, from)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			return nil, err
		}
		e, err := scanEvent(id, payload)
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (p *Postgres) Session(ctx context.Context, id int64) (Key, bool, error) {
	var key Key
	err := p.Pool.QueryRow(ctx, `SELECT namespace, session, session_uid FROM conversation_events WHERE id=$1`, id).Scan(&key.Namespace, &key.Session, &key.UID)
	if errors.Is(err, pgx.ErrNoRows) {
		return key, false, nil
	}
	return key, err == nil, err
}

func (p *Postgres) Has(ctx context.Context, key Key, typ, field, value string) (bool, error) {
	var found bool
	err := p.Pool.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM conversation_events WHERE namespace=$1 AND session=$2 AND session_uid=$3 AND type=$4 AND payload->>$5 = $6)`,
		key.Namespace, key.Session, key.UID, typ, field, value).Scan(&found)
	return found, err
}

func (p *Postgres) Last(ctx context.Context, key Key, typ string) (Event, bool, error) {
	var id int64
	var payload []byte
	err := p.Pool.QueryRow(ctx,
		`SELECT id, payload FROM conversation_events WHERE namespace=$1 AND session=$2 AND session_uid=$3 AND type=$4 ORDER BY id DESC LIMIT 1`,
		key.Namespace, key.Session, key.UID, typ).Scan(&id, &payload)
	if errors.Is(err, pgx.ErrNoRows) {
		return Event{}, false, nil
	}
	if err != nil {
		return Event{}, false, err
	}
	e, err := scanEvent(id, payload)
	return e, err == nil, err
}

func (p *Postgres) Claim(ctx context.Context, key Key) (bool, error) {
	tag, err := p.Pool.Exec(ctx, `INSERT INTO session_tasks (namespace, session, session_uid) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, key.Namespace, key.Session, key.UID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

func (p *Postgres) Release(ctx context.Context, key Key) error {
	_, err := p.Pool.Exec(ctx, `DELETE FROM session_tasks WHERE namespace=$1 AND session=$2 AND session_uid=$3 AND task_id = ''`, key.Namespace, key.Session, key.UID)
	return err
}

func (p *Postgres) Task(ctx context.Context, key Key) (Task, bool, error) {
	var t Task
	err := p.Pool.QueryRow(ctx, `SELECT task_id, context_id, state FROM session_tasks WHERE namespace=$1 AND session=$2 AND session_uid=$3`,
		key.Namespace, key.Session, key.UID).Scan(&t.ID, &t.ContextID, &t.State)
	if errors.Is(err, pgx.ErrNoRows) {
		return t, false, nil
	}
	return t, err == nil, err
}

func (p *Postgres) SetTask(ctx context.Context, key Key, t Task) error {
	_, err := p.Pool.Exec(ctx, `INSERT INTO session_tasks (namespace, session, session_uid, task_id, context_id, state) VALUES ($1,$2,$3,$4,$5,$6)
ON CONFLICT (namespace, session, session_uid) DO UPDATE SET
  task_id = CASE WHEN EXCLUDED.task_id <> '' THEN EXCLUDED.task_id ELSE session_tasks.task_id END,
  context_id = CASE WHEN EXCLUDED.context_id <> '' THEN EXCLUDED.context_id ELSE session_tasks.context_id END,
  state = CASE WHEN EXCLUDED.state <> '' THEN EXCLUDED.state ELSE session_tasks.state END,
  updated_at = now()`, key.Namespace, key.Session, key.UID, t.ID, t.ContextID, t.State)
	return err
}

// Memory is a Store in memory, for tests. Changed, if set, is called after
// every Append with the identifier of the new entry, as the database's
// notification would be.
type Memory struct {
	Changed func(id int64)

	mu     sync.Mutex
	next   int64
	events []memoryEvent
	tasks  map[Key]Task
}

type memoryEvent struct {
	id  int64
	key Key
	e   Event
}

var _ Store = (*Memory)(nil)

func (m *Memory) Append(_ context.Context, key Key, e Event, _ string) (Event, error) {
	m.mu.Lock()
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	e.Time = e.Time.UTC()
	m.next++
	id := m.next
	e.ID = strconv.FormatInt(id, 10)
	m.events = append(m.events, memoryEvent{id, key, e})
	changed := m.Changed
	m.mu.Unlock()
	if changed != nil {
		changed(id)
	}
	return e, nil
}

func (m *Memory) List(_ context.Context, key Key, after string) ([]Event, error) {
	from, err := parseAfter(after)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []Event{}
	for _, ev := range m.events {
		if ev.key == key && ev.id > from {
			out = append(out, ev.e)
		}
	}
	return out, nil
}

func (m *Memory) Session(_ context.Context, id int64) (Key, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ev := range m.events {
		if ev.id == id {
			return ev.key, true, nil
		}
	}
	return Key{}, false, nil
}

func (m *Memory) Has(_ context.Context, key Key, typ, field, value string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, ev := range m.events {
		if ev.key != key || ev.e.Type != typ {
			continue
		}
		b, _ := json.Marshal(ev.e)
		var fields map[string]any
		_ = json.Unmarshal(b, &fields)
		if text, ok := fields[field].(string); ok && text == value {
			return true, nil
		}
	}
	return false, nil
}

func (m *Memory) Last(_ context.Context, key Key, typ string) (Event, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := len(m.events) - 1; i >= 0; i-- {
		if m.events[i].key == key && m.events[i].e.Type == typ {
			return m.events[i].e, true, nil
		}
	}
	return Event{}, false, nil
}

func (m *Memory) Claim(_ context.Context, key Key) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks == nil {
		m.tasks = map[Key]Task{}
	}
	if _, taken := m.tasks[key]; taken {
		return false, nil
	}
	m.tasks[key] = Task{}
	return true, nil
}

func (m *Memory) Release(_ context.Context, key Key) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t, ok := m.tasks[key]; ok && t.ID == "" {
		delete(m.tasks, key)
	}
	return nil
}

func (m *Memory) Task(_ context.Context, key Key) (Task, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, ok := m.tasks[key]
	return t, ok, nil
}

func (m *Memory) SetTask(_ context.Context, key Key, t Task) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.tasks == nil {
		m.tasks = map[Key]Task{}
	}
	current := m.tasks[key]
	if t.ID != "" {
		current.ID = t.ID
	}
	if t.ContextID != "" {
		current.ContextID = t.ContextID
	}
	if t.State != "" {
		current.State = t.State
	}
	m.tasks[key] = current
	return nil
}
