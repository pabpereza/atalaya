-- Audit trail of the platform: append-only.
--
-- Applied by the owner of the database (deploy/lab/postgres.sh, and the tests). The platform's
-- components connect as "atalaya_app", which may only INSERT and SELECT here. Two things keep
-- the table append-only, on purpose independent of each other:
--   1. privileges: the application role has no UPDATE, DELETE or TRUNCATE;
--   2. triggers: any UPDATE, DELETE or TRUNCATE fails, whoever runs it, the owner included.
-- The statements are idempotent: the file can be applied again after an upgrade.

CREATE TABLE IF NOT EXISTS audit_events (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    time               timestamptz NOT NULL,                 -- when it happened, as the writer saw it
    recorded_at        timestamptz NOT NULL DEFAULT now(),   -- when the database took it
    source             text NOT NULL DEFAULT '',             -- pdp | egress-proxy | bff
    kind               text NOT NULL,                        -- decision | approval-requested | record
    action             text NOT NULL,                        -- tool.call, egress.connect, approval.approve, message.send...
    decision           text NOT NULL DEFAULT '',             -- allow | deny | pending | ''
    reason             text NOT NULL DEFAULT '',
    message            text NOT NULL DEFAULT '',
    policy_id          text NOT NULL DEFAULT '',
    actor_type         text NOT NULL DEFAULT 'system',       -- user | agent | system
    actor_name         text NOT NULL DEFAULT '',
    namespace          text NOT NULL DEFAULT '',
    pod                text NOT NULL DEFAULT '',
    agent              text NOT NULL DEFAULT '',
    session            text NOT NULL DEFAULT '',
    resource_kind      text NOT NULL DEFAULT '',
    resource_namespace text NOT NULL DEFAULT '',
    resource_name      text NOT NULL DEFAULT '',
    connector          text NOT NULL DEFAULT '',
    method             text NOT NULL DEFAULT '',
    tool               text NOT NULL DEFAULT '',
    arguments_sha256   text NOT NULL DEFAULT '',
    arguments          text NOT NULL DEFAULT '',
    approval           text NOT NULL DEFAULT '',
    credential_ref     text NOT NULL DEFAULT '',
    destination_host   text NOT NULL DEFAULT '',
    destination_port   integer NOT NULL DEFAULT 0,
    trace_id           text NOT NULL DEFAULT '',
    span_id            text NOT NULL DEFAULT '',
    duration_ms        double precision NOT NULL DEFAULT 0,
    attributes         jsonb NOT NULL DEFAULT '{}'    -- details without a column of their own; never a secret
);

-- Databases created before the column existed.
ALTER TABLE audit_events ADD COLUMN IF NOT EXISTS attributes jsonb NOT NULL DEFAULT '{}';

CREATE INDEX IF NOT EXISTS audit_events_namespace_id ON audit_events (namespace, id DESC);
CREATE INDEX IF NOT EXISTS audit_events_session_id ON audit_events (namespace, session, id DESC);
CREATE INDEX IF NOT EXISTS audit_events_time ON audit_events (time DESC);

CREATE OR REPLACE FUNCTION audit_events_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_events is append-only: % is not allowed', TG_OP
        USING ERRCODE = 'insufficient_privilege';
END $$;

DROP TRIGGER IF EXISTS audit_events_no_change ON audit_events;
CREATE TRIGGER audit_events_no_change BEFORE UPDATE OR DELETE ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_append_only();

DROP TRIGGER IF EXISTS audit_events_no_truncate ON audit_events;
CREATE TRIGGER audit_events_no_truncate BEFORE TRUNCATE ON audit_events
    FOR EACH STATEMENT EXECUTE FUNCTION audit_events_append_only();

-- Whoever listens (the BFF's decision stream) learns of every new record at commit.
CREATE OR REPLACE FUNCTION audit_events_notify() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('atalaya_audit', NEW.id::text);
    RETURN NULL;
END $$;

DROP TRIGGER IF EXISTS audit_events_inserted ON audit_events;
CREATE TRIGGER audit_events_inserted AFTER INSERT ON audit_events
    FOR EACH ROW EXECUTE FUNCTION audit_events_notify();

DO $$ BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'atalaya_app') THEN
        CREATE ROLE atalaya_app LOGIN;
    END IF;
END $$;

REVOKE ALL ON audit_events FROM PUBLIC, atalaya_app;
GRANT SELECT, INSERT ON audit_events TO atalaya_app;
