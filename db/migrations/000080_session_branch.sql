-- +goose Up

-- IMM-2952 (part of IMM-2230): the git branch a session's workspace is on, as
-- its harness last reported it (BranchReport). One row per session that has
-- reported; an empty branch means it reported none (not a repository, an
-- unborn branch or a detached HEAD), which a later report can set again.
-- A side table rather than a column of sessions, so no session query's
-- column list changes. Deleted with the session.
CREATE TABLE session_branches (
    session_id uuid PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
    branch text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT session_branches_branch_length CHECK ((length(branch) <= 255))
);

-- +goose Down

DROP TABLE session_branches;
