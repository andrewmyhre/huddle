-- +goose Up

-- IMM-3136: when a session's repository workspace claim was released by the
-- retention sweep (HUDDLE_SESSIONS_REPOS_RETENTION), so the session can say
-- its /repos is gone, that unpushed work in it is lost and that a resume
-- starts from a fresh clone. The session row stays.
--
-- It is a table of its own, not a column of sessions, for the reason
-- session_subscription_shares is (000084): many queries list the columns of
-- sessions by name. A resume that mounts a new claim deletes the row; deleting
-- the session deletes it too. Another open PR (#101, IMM-3115) also adds a
-- 000114; whichever merges second renumbers.
CREATE TABLE session_repos_released (
    session_id uuid NOT NULL,
    released_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_repos_released_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_repos_released_session_fkey FOREIGN KEY (session_id) REFERENCES sessions (id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE session_repos_released;
