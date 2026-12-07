-- Conversation history of the sessions: it lives outside the sandbox, so a session
-- can be read, and continued, whatever happens to the sandbox that ran it.
--
-- Applied by the owner of the database, after internal/audit/schema.sql (which creates the
-- application role). Idempotent.

-- One row per entry of a conversation, in the shape docs/bff-api.md gives to the consoles.
-- Entries are never rewritten: a tool call that changes state is a new entry.
CREATE TABLE IF NOT EXISTS conversation_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    namespace   text NOT NULL,
    session     text NOT NULL,
    session_uid text NOT NULL,          -- a session created again under the same name starts clean
    time        timestamptz NOT NULL,
    type        text NOT NULL,          -- message | tool | status
    payload     jsonb NOT NULL,
    trace_id    text NOT NULL DEFAULT ''
);

CREATE INDEX IF NOT EXISTS conversation_events_session ON conversation_events (namespace, session, session_uid, id);

CREATE OR REPLACE FUNCTION conversation_events_notify() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('atalaya_conversation', NEW.id::text);
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS conversation_events_inserted ON conversation_events;
CREATE TRIGGER conversation_events_inserted AFTER INSERT ON conversation_events
    FOR EACH ROW EXECUTE FUNCTION conversation_events_notify();

-- The A2A task behind each session: one task per session.
CREATE TABLE IF NOT EXISTS session_tasks (
    namespace   text NOT NULL,
    session     text NOT NULL,
    session_uid text NOT NULL,
    task_id     text NOT NULL DEFAULT '',
    context_id  text NOT NULL DEFAULT '',
    state       text NOT NULL DEFAULT '',   -- last A2A task state seen
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (namespace, session, session_uid)
);

REVOKE ALL ON conversation_events, session_tasks FROM PUBLIC, atalaya_app;
GRANT SELECT, INSERT ON conversation_events TO atalaya_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON session_tasks TO atalaya_app;
