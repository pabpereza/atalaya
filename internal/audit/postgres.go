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
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/trace"
)

// Schema is the SQL that creates the audit trail. The owner of the database
// applies it; the platform's components never do (they connect as a role
// that can only insert and read).
//
//go:embed schema.sql
var Schema string

// Actions, as the audit trail and the consoles name them.
const (
	ActionToolCall        = "tool.call"
	ActionConnectorAccess = "connector.access" // an MCP call that is not a tool call
	ActionApprovalRequest = "approval.request"
	ActionApprovalApprove = "approval.approve"
	ActionApprovalReject  = "approval.reject"
	ActionApprovalExpire  = "approval.expire"
	ActionApprovalCancel  = "approval.cancel"
	ActionCredentialUse   = "credential.use"
	ActionEgressConnect   = "egress.connect"
	ActionMessageSend     = "message.send"
	ActionSessionCancel   = "session.cancel"
	ActionExecution       = "connector.execute"       // what a platform connector ran for an agent
	ActionExecutionStart  = "connector.execute.start" // written before it runs: see KindExecutionStarted
	ActionModelUsage      = "model.usage"
)

// Kinds of actor.
const (
	ActorUser   = "user"
	ActorAgent  = "agent"
	ActorSystem = "system"
)

// KindRecord is something that happened and is not a verdict: a message of a
// user, a cancellation.
const KindRecord = "record"

// NotifyChannel is the PostgreSQL channel on which every new record is announced.
const NotifyChannel = "atalaya_audit"

// Postgres stores the audit trail in PostgreSQL. Record returns
// once the transaction is committed, which with synchronous_commit (the
// default) means the record is on disk.
type Postgres struct {
	pool *pgxpool.Pool
	// Source is written on records that name none.
	Source string
	// Timeout bounds one write: a decision does not wait for ever for a
	// database that does not answer.
	Timeout time.Duration
	// WriteDuration, if set, observes the time of each write.
	WriteDuration prometheus.Observer
}

// OpenPostgres connects to the database. It does not fail if the database is
// not reachable yet: writes fail until it is, and callers deny meanwhile.
func OpenPostgres(ctx context.Context, dsn, source string) (*Postgres, error) {
	cfg, err := poolConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("audit database: %w", err)
	}
	return &Postgres{pool: pool, Source: source, Timeout: 3 * time.Second}, nil
}

// DefaultPoolSize is how many connections a component keeps to the audit
// database at most. Every component that writes the trail has its own pool
// (the decision service, the egress proxy, the BFF, the two connectors and
// the package mirror), so the database must admit their sum, or writes are
// refused with "too many clients" and, failing closed, so is what they
// record. An installation sizes a pool with pool_max_conns in its DSN.
const DefaultPoolSize = 8

// poolConfig parses the DSN and sizes the pool: pool_max_conns of the DSN
// (pgx's own parameter) when the installation sets it, DefaultPoolSize
// otherwise.
func poolConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		// The error of the parser may quote the DSN, password included.
		return nil, errors.New("the audit database DSN cannot be parsed")
	}
	if !strings.Contains(dsn, "pool_max_conns=") {
		cfg.MaxConns = DefaultPoolSize
	}
	cfg.MaxConnIdleTime = 5 * time.Minute
	return cfg, nil
}

// Close releases the connections.
func (p *Postgres) Close() { p.pool.Close() }

// Pool gives access to the same database for what lives next to the audit
// trail (the conversation history).
func (p *Postgres) Pool() *pgxpool.Pool { return p.pool }

// Ping tells whether the database answers.
func (p *Postgres) Ping(ctx context.Context) error { return p.pool.Ping(ctx) }

const insertSQL = `INSERT INTO audit_events (
  time, source, kind, action, decision, reason, message, policy_id, actor_type, actor_name,
  namespace, pod, agent, session, resource_kind, resource_namespace, resource_name,
  connector, method, tool, arguments_sha256, arguments, approval, credential_ref,
  destination_host, destination_port, trace_id, span_id, duration_ms, attributes)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30)`

// normalize fills in what a record leaves implicit.
func normalize(e Event) Event {
	if e.Time.IsZero() {
		e.Time = time.Now()
	}
	if e.Action == "" {
		switch {
		case e.Kind == KindApprovalRequested:
			e.Action = ActionApprovalRequest
		case e.Kind == KindExecution:
			e.Action = ActionExecution
		case e.Kind == KindExecutionStarted:
			e.Action = ActionExecutionStart
		case e.Kind == KindUsage:
			e.Action = ActionModelUsage
		case e.DestinationHost != "":
			e.Action = ActionEgressConnect
		case e.Tool != "":
			e.Action = ActionToolCall
		default:
			e.Action = ActionConnectorAccess
		}
	}
	if e.ActorName == "" {
		switch {
		case e.Agent != "":
			e.ActorType, e.ActorName = ActorAgent, e.Namespace+"/"+e.Agent
		case e.Pod != "":
			e.ActorType, e.ActorName = ActorSystem, "pod:"+e.Namespace+"/"+e.Pod
		default:
			e.ActorType, e.ActorName = ActorSystem, "unknown"
		}
	}
	if e.ResourceKind == "" && e.Session != "" {
		e.ResourceKind, e.ResourceNamespace, e.ResourceName = "AgentSession", e.Namespace, e.Session
	}
	return e
}

// expand returns the records one event stands for. A verdict that used a
// credential, or that closes an approval, says two things: each gets its
// own record, so that both can be found by their action.
func expand(e Event) []Event {
	e = normalize(e)
	out := []Event{e}
	if e.Kind != KindDecision {
		return out
	}
	if e.Decision == Allow && e.CredentialRef != "" {
		use := e
		use.Action = ActionCredentialUse
		use.ResourceKind, use.ResourceNamespace, use.ResourceName = "Credential", "", e.CredentialRef
		use.Message = "credential added by the gateway to an allowed call"
		out = append(out, use)
	}
	if e.Approval != "" {
		action := ""
		switch e.Reason {
		case "approved":
			action = ActionApprovalApprove
		case "approval-rejected":
			action = ActionApprovalReject
		case "approval-expired":
			action = ActionApprovalExpire
		case "approval-cancelled":
			action = ActionApprovalCancel
		}
		if action != "" {
			outcome := e
			outcome.Action = action
			outcome.ResourceKind, outcome.ResourceNamespace, outcome.ResourceName = "ToolApproval", e.Namespace, e.Approval
			switch {
			case e.Approver != "":
				outcome.ActorType, outcome.ActorName = ActorUser, e.Approver
			case action == ActionApprovalApprove || action == ActionApprovalReject:
				// Somebody did, through the Kubernetes API: its own audit log knows who.
				outcome.ActorType, outcome.ActorName = ActorUser, "unknown"
			default:
				outcome.ActorType, outcome.ActorName = ActorSystem, "atalaya-pdp"
			}
			out = append(out, outcome)
		}
	}
	return out
}

// Record writes the event, and the records derived from it, in one
// transaction, and returns once it is committed.
func (p *Postgres) Record(ctx context.Context, e Event) error {
	if e.Source == "" {
		e.Source = p.Source
	}
	if e.TraceID == "" {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			e.TraceID, e.SpanID = sc.TraceID().String(), sc.SpanID().String()
		}
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(ctx, p.Timeout)
	defer cancel()
	batch := &pgx.Batch{}
	for _, r := range expand(e) {
		batch.Queue(insertSQL,
			r.Time.UTC(), r.Source, r.Kind, r.Action, r.Decision, r.Reason, r.Message, r.PolicyID, r.ActorType, r.ActorName,
			r.Namespace, r.Pod, r.Agent, r.Session, r.ResourceKind, r.ResourceNamespace, r.ResourceName,
			r.Connector, r.Method, r.Tool, r.ArgumentsSHA256, r.Arguments, r.Approval, r.CredentialRef,
			r.DestinationHost, r.DestinationPort, r.TraceID, r.SpanID, ms(r.Duration), attributes(r))
	}
	// A batch is one implicit transaction: all the records, or none.
	err := p.pool.SendBatch(ctx, batch).Close()
	if p.WriteDuration != nil {
		p.WriteDuration.Observe(time.Since(started).Seconds())
	}
	if err != nil {
		return fmt.Errorf("audit record not written: %w", err)
	}
	return nil
}

// attributes is the JSON of the details the trail has no column for.
func attributes(e Event) []byte {
	extra := map[string]any{}
	for k, v := range e.Attributes {
		extra[k] = v
	}
	if e.ApprovalWait > 0 {
		extra["approval.wait_ms"] = ms(e.ApprovalWait)
	}
	if e.Identity > 0 {
		extra["identity_ms"] = ms(e.Identity)
	}
	if e.Evaluation > 0 {
		extra["evaluation_ms"] = ms(e.Evaluation)
	}
	b, err := json.Marshal(extra)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// Entry is a stored record.
type Entry struct {
	ID int64
	Event
}

// Filter selects records. Empty fields do not filter.
type Filter struct {
	Namespace string
	// Actor is a substring of the actor's name; Action and Decision are exact.
	Actor, Action, Decision string
	// Agent and Session are exact.
	Agent, Session string
	// Text is searched in the actor, the action, the resource, the session
	// and the message.
	Text string
	// Since bounds the records in time.
	Since time.Time
	// Actions, if set, limits the records to these actions.
	Actions []string
	// Before returns only records older than this identifier (the cursor of
	// a page); After, only newer ones.
	Before, After int64
	// Limit is the page size.
	Limit int
}

const selectSQL = `SELECT id, time, source, kind, action, decision, reason, message, policy_id, actor_type, actor_name,
  namespace, pod, agent, session, resource_kind, resource_namespace, resource_name,
  connector, method, tool, arguments_sha256, approval, credential_ref,
  destination_host, destination_port, trace_id, span_id, duration_ms
FROM audit_events`

func like(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s) + "%"
}

// where builds the condition of a filter. Every value is a parameter:
// nothing a caller sends becomes part of the statement.
func (f Filter) where() (string, []any) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, strings.ReplaceAll(cond, "?", "$"+strconv.Itoa(len(args))))
	}
	if f.Namespace != "" {
		add("namespace = ?", f.Namespace)
	}
	if f.Actor != "" {
		add("actor_name ILIKE ?", like(f.Actor))
	}
	if f.Action != "" {
		add("action = ?", f.Action)
	}
	if len(f.Actions) > 0 {
		add("action = ANY(?)", f.Actions)
	}
	if f.Decision != "" {
		add("decision = ?", f.Decision)
	}
	if f.Agent != "" {
		add("agent = ?", f.Agent)
	}
	if f.Session != "" {
		add("session = ?", f.Session)
	}
	if f.Text != "" {
		add("(actor_name || ' ' || action || ' ' || resource_kind || ' ' || resource_name || ' ' || session || ' ' || message) ILIKE ?", like(f.Text))
	}
	if !f.Since.IsZero() {
		add("time >= ?", f.Since.UTC())
	}
	if f.Before > 0 {
		add("id < ?", f.Before)
	}
	if f.After > 0 {
		add("id > ?", f.After)
	}
	if len(conds) == 0 {
		return "", args
	}
	return " WHERE " + strings.Join(conds, " AND "), args
}

// List returns records, newest first, and whether there are more after the page.
func (p *Postgres) List(ctx context.Context, f Filter) ([]Entry, bool, error) {
	if f.Limit <= 0 {
		f.Limit = 50
	}
	where, args := f.where()
	args = append(args, f.Limit+1)
	rows, err := p.pool.Query(ctx, selectSQL+where+" ORDER BY id DESC LIMIT $"+strconv.Itoa(len(args)), args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []Entry
	for rows.Next() {
		var e Entry
		var duration float64
		if err := rows.Scan(&e.ID, &e.Time, &e.Source, &e.Kind, &e.Action, &e.Decision, &e.Reason, &e.Message, &e.PolicyID, &e.ActorType, &e.ActorName,
			&e.Namespace, &e.Pod, &e.Agent, &e.Session, &e.ResourceKind, &e.ResourceNamespace, &e.ResourceName,
			&e.Connector, &e.Method, &e.Tool, &e.ArgumentsSHA256, &e.Approval, &e.CredentialRef,
			&e.DestinationHost, &e.DestinationPort, &e.TraceID, &e.SpanID, &duration); err != nil {
			return nil, false, err
		}
		e.Duration = time.Duration(duration * float64(time.Millisecond))
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(out) > f.Limit
	if more {
		out = out[:f.Limit]
	}
	return out, more, nil
}

// Cursor is the opaque token of a page: the identifier of its last record.
func Cursor(id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte("v1:" + strconv.FormatInt(id, 10)))
}

// ParseCursor reads a token made by Cursor.
func ParseCursor(token string) (int64, error) {
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || !strings.HasPrefix(string(b), "v1:") {
		return 0, errors.New("invalid continue token")
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(string(b), "v1:"), 10, 64)
	if err != nil || id <= 0 {
		return 0, errors.New("invalid continue token")
	}
	return id, nil
}

// Listen calls each with the identifier announced on a notification channel
// of the database (NotifyChannel for new audit records), until ctx ends. It
// reconnects on its own; connected is called every time it (re)connects, so
// that the caller can catch up with what it missed.
func Listen(ctx context.Context, pool *pgxpool.Pool, channel string, connected func(), each func(id int64)) {
	for ctx.Err() == nil {
		err := listenOnce(ctx, pool, channel, connected, each)
		if ctx.Err() != nil {
			return
		}
		_ = err
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
	}
}

func listenOnce(ctx context.Context, pool *pgxpool.Pool, channel string, connected func(), each func(id int64)) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection is closed, not returned: it is left listening otherwise.
	defer func() { _ = conn.Hijack().Close(context.Background()) }()
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{channel}.Sanitize()); err != nil {
		return err
	}
	if connected != nil {
		connected()
	}
	for {
		n, err := conn.Conn().WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if id, perr := strconv.ParseInt(n.Payload, 10, 64); perr == nil {
			each(id)
		}
	}
}

// Tee records in every sink and fails if the first one fails. The first is
// the trail that counts (the database); the rest are copies for whoever
// reads the process's output, and their errors are ignored.
func Tee(required Sink, copies ...Sink) Sink { return tee{required, copies} }

type tee struct {
	required Sink
	copies   []Sink
}

func (t tee) Record(ctx context.Context, e Event) error {
	if e.TraceID == "" {
		if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
			e.TraceID, e.SpanID = sc.TraceID().String(), sc.SpanID().String()
		}
	}
	err := t.required.Record(ctx, e)
	if e.TraceID != "" {
		// The copies are log lines: the trace goes with the other details.
		withTrace := map[string]any{"trace_id": e.TraceID}
		for k, v := range e.Attributes {
			withTrace[k] = v
		}
		e.Attributes = withTrace
	}
	for _, c := range t.copies {
		_ = c.Record(ctx, e)
	}
	return err
}

// Unavailable is the sink of a process that was told to keep the audit
// trail in a database and could not even prepare to: every record fails, so
// everything that needs one is denied.
type Unavailable struct{ Err error }

func (u Unavailable) Record(context.Context, Event) error { return u.Err }

// NewWriteDuration is the histogram of audit write times, by source.
func NewWriteDuration(reg prometheus.Registerer, source string) prometheus.Observer {
	h := prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Name: "atalaya_audit_write_duration_seconds", Help: "Time to write one audit event to the database, commit included.",
		Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 3},
	}, []string{"source"})
	reg.MustRegister(h)
	return h.WithLabelValues(source)
}
