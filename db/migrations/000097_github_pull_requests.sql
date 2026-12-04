-- +goose Up

-- IMM-2954 (epic IMM-2990, ADR 0004 section 8): the pull request and check
-- state the GitHub webhook (IMM-2982) delivers for repositories a project
-- links (IMM-2983), kept so a session can show the state of the pull request
-- on its branch. Webhooks are the only source; there is no polling and no
-- backfill of a pull request that was opened before its repository was linked.

-- One row per project, repository (GitHub's numeric id, which survives a
-- rename) and pull request number. repository is the lowercased owner/name
-- last seen, for the link to GitHub; the link a project holds is what scopes
-- a read, never this column. github_updated_at is the pull request's own
-- updated_at: an event older than it is ignored, so a late delivery cannot
-- undo a newer one.
CREATE TABLE github_pull_requests (
    project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    repository_id bigint NOT NULL,
    number integer NOT NULL,
    repository text NOT NULL,
    head_branch text NOT NULL,
    head_sha text NOT NULL,
    -- The repository the head branch lives in; 0 when unknown (a deleted
    -- fork). A pull request is matched to a session's branch only when it
    -- equals repository_id: a fork's branch name is the fork owner's choice.
    head_repository_id bigint NOT NULL DEFAULT 0,
    state text NOT NULL,
    draft boolean NOT NULL DEFAULT false,
    checks text NOT NULL DEFAULT 'none',
    github_updated_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, repository_id, number),
    CONSTRAINT github_pull_requests_state CHECK (state IN ('open', 'closed', 'merged')),
    CONSTRAINT github_pull_requests_checks CHECK (checks IN ('none', 'pending', 'success', 'failure')),
    CONSTRAINT github_pull_requests_number CHECK (number >= 1)
);
CREATE INDEX github_pull_requests_branch_idx ON github_pull_requests (project_id, head_branch);

-- The outcome of each check of one commit (a check_run by name, or the
-- check_suite), keyed by the head sha so a check that arrives before its pull
-- request, or for a commit that is no longer the head, is kept and counts only
-- while its sha is the pull request's head. outcome is success, failure or
-- pending.
CREATE TABLE github_check_outcomes (
    project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    repository_id bigint NOT NULL,
    head_sha text NOT NULL,
    check_key text NOT NULL,
    outcome text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, repository_id, head_sha, check_key),
    CONSTRAINT github_check_outcomes_outcome CHECK (outcome IN ('pending', 'success', 'failure'))
);
CREATE INDEX github_check_outcomes_updated_idx ON github_check_outcomes (updated_at);

-- The webhook deliveries already applied, so a redelivery changes nothing
-- (GitHub delivers at least once). One delivery can name several pull requests
-- (a check on a commit in many), hence pr_number (0: names none). Rows older
-- than a week are deleted as new ones arrive.
CREATE TABLE github_event_deliveries (
    delivery text NOT NULL,
    project_id uuid NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    pr_number integer NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (delivery, project_id, pr_number)
);
CREATE INDEX github_event_deliveries_received_idx ON github_event_deliveries (received_at);

-- The pull request an agent reported (the URL in a tool's output) for a
-- session: the latest one. Display only; it is read only while the project
-- still links the repository.
CREATE TABLE session_pull_requests (
    session_id uuid PRIMARY KEY REFERENCES sessions (id) ON DELETE CASCADE,
    repository text NOT NULL,
    number integer NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT session_pull_requests_number CHECK (number >= 1)
);

-- +goose Down

DROP TABLE session_pull_requests;
DROP TABLE github_event_deliveries;
DROP TABLE github_check_outcomes;
DROP TABLE github_pull_requests;
