-- +goose Up

-- IMM-3115: when a sub-agent session ended, so a sweep can delete the ones
-- that ended longer ago than a retention. A child is ended once it is stopped
-- or failed; idle (waiting for a message), interrupted (resumable), running
-- and queued are not. updated_at cannot say when: a rename or any other write
-- moves it.
--
-- It is a table of its own, not a column of sessions, for the reason
-- session_subscription_shares is (000084): many queries list the columns of
-- sessions by name. Deleting the session deletes its row.
--
-- The rows are written by triggers on sessions, so every writer of a status
-- is covered, and a pod of the previous release writing a status during a
-- rolling deploy keeps them right without knowing the table exists. Only a
-- session with a parent has a row: top-level sessions are never collected.
-- A change into stopped or failed from another status stamps now; a child
-- that leaves them (a resume) loses its row; a write that keeps the status
-- leaves the stamp alone.
CREATE TABLE session_ends (
    session_id uuid NOT NULL,
    ended_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_ends_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_ends_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);

-- What the sweep scans, oldest first, a page at a time by (ended_at,
-- session_id).
CREATE INDEX session_ends_ended_at_idx ON session_ends (ended_at, session_id);

-- The children whose result could not be delivered to their parent (the
-- parent could not take it within the attempts, or this server stopped first):
-- the child's own session is then the only copy of the reply, so the sweep
-- never deletes one listed here; a person's delete still does. A row is
-- written once and never cleared. Deleting the session deletes its row.
CREATE TABLE session_undelivered_results (
    session_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_undelivered_results_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_undelivered_results_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);

-- +goose StatementBegin
CREATE FUNCTION session_ends_track() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status IN ('stopped', 'failed') THEN
        INSERT INTO session_ends (session_id, ended_at) VALUES (NEW.id, now())
        ON CONFLICT (session_id) DO UPDATE SET ended_at = EXCLUDED.ended_at;
    ELSE
        DELETE FROM session_ends WHERE session_id = NEW.id;
    END IF;
    RETURN NULL;
END
$$;
-- +goose StatementEnd

CREATE TRIGGER sessions_ends_insert
    AFTER INSERT ON sessions
    FOR EACH ROW
    WHEN (NEW.parent_session_id IS NOT NULL AND NEW.status IN ('stopped', 'failed'))
    EXECUTE FUNCTION session_ends_track();

CREATE TRIGGER sessions_ends_update
    AFTER UPDATE OF status ON sessions
    FOR EACH ROW
    WHEN (NEW.parent_session_id IS NOT NULL AND OLD.status IS DISTINCT FROM NEW.status)
    EXECUTE FUNCTION session_ends_track();

-- The children that ended before this migration are stamped now, not with
-- their last write: the retention then counts from the rollout, so the first
-- sweep after it gives them one retention of grace instead of deleting every
-- old child at once.
INSERT INTO session_ends (session_id, ended_at)
SELECT id, now() FROM sessions
WHERE parent_session_id IS NOT NULL AND status IN ('stopped', 'failed');

-- +goose Down

DROP TRIGGER sessions_ends_update ON sessions;
DROP TRIGGER sessions_ends_insert ON sessions;
DROP FUNCTION session_ends_track();
DROP TABLE session_undelivered_results;
DROP TABLE session_ends;
