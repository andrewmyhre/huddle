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

-- What the sweep scans, oldest first.
CREATE INDEX session_ends_ended_at_idx ON session_ends (ended_at);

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

-- The children that ended before this migration: their last write is the best
-- record of when, and the retention counts from it.
INSERT INTO session_ends (session_id, ended_at)
SELECT id, updated_at FROM sessions
WHERE parent_session_id IS NOT NULL AND status IN ('stopped', 'failed');

-- +goose Down

DROP TRIGGER sessions_ends_update ON sessions;
DROP TRIGGER sessions_ends_insert ON sessions;
DROP FUNCTION session_ends_track();
DROP TABLE session_ends;
