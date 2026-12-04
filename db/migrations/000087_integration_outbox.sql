-- +goose Up

-- IMM-2998 (epic IMM-2989, ADR 0004 section 6): the outbox that feeds an
-- integration's Notifier. A row says "this happened"; a worker delivers it
-- at least once.
--
-- payload holds identifiers and short labels only (session id, project id,
-- status, the title cut to 100 characters, the unattended and single_reply flags). Never message text, tool input,
-- file content or a secret. A title is derived from user input and is
-- untrusted: a notifier escapes it.
--
-- Claiming: a worker takes rows with FOR UPDATE SKIP LOCKED and stamps
-- locked_until (a lease) and attempts, in one statement, then delivers with
-- no transaction open, and extends the lease row by row just before each
-- delivery; marking a row delivered or failed requires the lease still held. A worker that dies leaves locked_until set; the sweeper
-- finds the expired lease and either frees the row for another attempt or, once
-- attempts reach the cap, dead-letters it (dead_at). A dead row is kept for
-- the undelivered retention window and then deleted.
CREATE TABLE integration_outbox (
    id bigserial NOT NULL,
    organization_id uuid NOT NULL,
    project_id uuid,
    session_id uuid,
    kind text NOT NULL,
    actor_user_id text,
    payload jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    delivered_at timestamp with time zone,
    attempts integer DEFAULT 0 NOT NULL,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    locked_until timestamp with time zone,
    last_error text DEFAULT ''::text NOT NULL,
    dead_at timestamp with time zone,
    CONSTRAINT integration_outbox_pkey PRIMARY KEY (id),
    CONSTRAINT integration_outbox_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT integration_outbox_kind_check CHECK ((kind = ANY (ARRAY['session_finished'::text, 'session_failed'::text, 'approval_needed'::text, 'question_asked'::text]))),
    CONSTRAINT integration_outbox_payload_check CHECK ((jsonb_typeof(payload) = 'object'::text)),
    CONSTRAINT integration_outbox_attempts_check CHECK ((attempts >= 0))
);

-- What a claim scans: rows that are waiting and not leased.
CREATE INDEX integration_outbox_due_idx ON integration_outbox (next_attempt_at)
    WHERE delivered_at IS NULL AND dead_at IS NULL AND locked_until IS NULL;
-- What the sweeper scans for expired leases.
CREATE INDEX integration_outbox_leased_idx ON integration_outbox (locked_until)
    WHERE delivered_at IS NULL AND dead_at IS NULL AND locked_until IS NOT NULL;
-- What retention scans.
CREATE INDEX integration_outbox_created_idx ON integration_outbox (created_at);
CREATE INDEX integration_outbox_delivered_idx ON integration_outbox (delivered_at) WHERE delivered_at IS NOT NULL;

-- The row is written by the table that owns the status, so it is in the same
-- transaction as the status change by construction: a status that is rolled
-- back leaves no row, and a stored status always has its row. Every writer of
-- sessions.status is covered, the run's final write and the launch failures
-- alike, and no write site can forget it.
--
-- Only a session that is not a sub-agent notifies (its parent speaks for it),
-- and only a change INTO idle (the agent finished its turn) or failed.
-- stopped and interrupted are a person's or the server's doing, not news.
-- The organization is the project's.
--
-- Accepted noise, which a notifier filters (the payload carries status,
-- unattended and single_reply for that): UnclaimSession returning a session
-- to idle after a failed resume emits a session_finished, and
-- MarkRunningSessionsInterrupted emits a session_failed per interrupted
-- session at startup (a running session marked failed by a restart). An
-- INSERT with an initial idle or failed status does not enqueue: this is an
-- UPDATE trigger.
-- +goose StatementBegin
CREATE FUNCTION session_status_outbox() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO integration_outbox (organization_id, project_id, session_id, kind, actor_user_id, payload)
    SELECT p.organization_id, NEW.project_id, NEW.id,
           CASE NEW.status WHEN 'failed' THEN 'session_failed' ELSE 'session_finished' END,
           NEW.created_by,
           jsonb_build_object('session_id', NEW.id, 'project_id', NEW.project_id, 'status', NEW.status, 'title', left(NEW.title, 100), 'unattended', NEW.unattended, 'single_reply', NEW.single_reply)
    FROM projects p
    WHERE p.id = NEW.project_id;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER sessions_status_outbox
    AFTER UPDATE OF status ON sessions
    FOR EACH ROW
    WHEN (OLD.status IS DISTINCT FROM NEW.status AND NEW.status IN ('idle', 'failed') AND NEW.parent_session_id IS NULL)
    EXECUTE FUNCTION session_status_outbox();

-- +goose Down

DROP TRIGGER sessions_status_outbox ON sessions;
DROP FUNCTION session_status_outbox();
DROP TABLE integration_outbox;
