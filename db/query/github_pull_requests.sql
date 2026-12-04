-- name: ClaimGitHubEventDelivery :execrows
-- Records that a webhook delivery was applied for one project and pull request
-- (IMM-2954). 0 rows: it was applied before, so the caller changes nothing.
-- Rows older than a week are deleted here, so the table does not grow without
-- bound; GitHub does not redeliver after that.
WITH pruned AS (
    DELETE FROM github_event_deliveries WHERE received_at < now() - interval '7 days'
)
INSERT INTO github_event_deliveries (delivery, project_id, pr_number)
VALUES (sqlc.arg(delivery), sqlc.arg(project_id), sqlc.arg(pr_number))
ON CONFLICT DO NOTHING;

-- name: UpsertGitHubPullRequest :execrows
-- A pull_request event for a linked repository. An event whose updated_at is
-- older than the stored one changes nothing (0 rows); an equal one applies, so
-- of two events in the same second the later delivery wins. The checks are
-- not touched here: RefreshGitHubPullRequestChecks recomputes them for the
-- head the row now has, which is how a new head sha drops the old commit's.
INSERT INTO github_pull_requests (project_id, repository_id, number, repository, head_branch, head_sha, head_repository_id, state, draft, github_updated_at)
VALUES (sqlc.arg(project_id), sqlc.arg(repository_id), sqlc.arg(number), sqlc.arg(repository), sqlc.arg(head_branch), sqlc.arg(head_sha), sqlc.arg(head_repository_id), sqlc.arg(state), sqlc.arg(draft), sqlc.arg(github_updated_at))
ON CONFLICT (project_id, repository_id, number) DO UPDATE SET
    repository = EXCLUDED.repository,
    head_branch = EXCLUDED.head_branch,
    head_sha = EXCLUDED.head_sha,
    head_repository_id = EXCLUDED.head_repository_id,
    state = EXCLUDED.state,
    draft = EXCLUDED.draft,
    github_updated_at = EXCLUDED.github_updated_at,
    updated_at = now()
WHERE github_pull_requests.github_updated_at <= EXCLUDED.github_updated_at;

-- name: UpsertGitHubCheckOutcome :exec
-- One check of one commit (IMM-2954). The last delivery wins for a key.
-- Rows untouched for 30 days are deleted here.
WITH pruned AS (
    DELETE FROM github_check_outcomes WHERE updated_at < now() - interval '30 days'
)
INSERT INTO github_check_outcomes (project_id, repository_id, head_sha, check_key, outcome)
VALUES (sqlc.arg(project_id), sqlc.arg(repository_id), sqlc.arg(head_sha), sqlc.arg(check_key), sqlc.arg(outcome))
ON CONFLICT (project_id, repository_id, head_sha, check_key)
DO UPDATE SET outcome = EXCLUDED.outcome, updated_at = now();

-- name: RefreshGitHubPullRequestChecks :execrows
-- Sets the checks summary of every pull request of the project and repository
-- whose head is this sha, from the outcomes of that commit: any failure is
-- failure, else any pending is pending, else success, and none when the
-- commit has no check. A check for a commit that is not the head matches no
-- pull request.
UPDATE github_pull_requests p
SET checks = (
        SELECT CASE
                   WHEN count(*) = 0 THEN 'none'
                   WHEN bool_or(o.outcome = 'failure') THEN 'failure'
                   WHEN bool_or(o.outcome = 'pending') THEN 'pending'
                   ELSE 'success'
               END
        FROM github_check_outcomes o
        WHERE o.project_id = p.project_id AND o.repository_id = p.repository_id AND o.head_sha = p.head_sha
    ),
    updated_at = now()
WHERE p.project_id = sqlc.arg(project_id)
  AND p.repository_id = sqlc.arg(repository_id)
  AND p.head_sha = sqlc.arg(head_sha);

-- name: SetSessionPullRequest :execrows
-- The pull request an agent reported for a session (IMM-2954), fenced like
-- SetSessionBranch on the run's generation, and stored only when the session's
-- project links this repository ("owner/name", lowercased): a URL for any
-- other repository is not kept. 0 rows: superseded, deleted or not linked.
WITH fence AS (
    SELECT s.id, s.project_id
    FROM sessions s
    WHERE s.id = sqlc.arg(session_id)
      AND s.generation = sqlc.arg(generation)
)
INSERT INTO session_pull_requests (session_id, repository, number, updated_at)
SELECT fence.id, sqlc.arg(repository)::text, sqlc.arg(number)::int, now()
FROM fence
WHERE EXISTS (
    SELECT 1
    FROM project_integration_links l
    JOIN organization_integrations i ON i.id = l.integration_id
    WHERE l.project_id = fence.project_id
      AND i.kind = 'github' AND i.enabled
      AND l.resource_kind = 'repository'
      AND l.resource_id = sqlc.arg(repository)::text
)
ON CONFLICT (session_id) DO UPDATE SET repository = EXCLUDED.repository, number = EXCLUDED.number, updated_at = EXCLUDED.updated_at;

-- name: ListSessionPullRequests :many
-- The pull request to show for each of ids (IMM-2954), one row at most per
-- session. Scoping is the caller's, as for ListSessionBranches; this adds the
-- project's own: a pull request is only ever read for the session's project,
-- and only while that project still links the repository through an enabled
-- GitHub integration.
-- First choice is a pull request whose head branch is the session's branch in
-- one of the project's linked repositories, and whose head is in that same
-- repository (a fork's branch name proves nothing): an open one before a
-- closed, then the latest. The pull request the agent reported (any tool
-- output can hold a URL) comes next, and wins only when no branch matches, or
-- when it is the very pull request the branch names. Its state is '' when no
-- webhook has delivered it.
SELECT DISTINCT ON (x.session_id) x.session_id, x.repository, x.number, x.state, x.draft, x.checks, x.reported
FROM (
    SELECT s.id AS session_id, r.repository, r.number,
           COALESCE(p.state, '')::text AS state, COALESCE(p.draft, false)::boolean AS draft, COALESCE(p.checks, '')::text AS checks,
           true AS reported,
           CASE WHEN p.head_branch = b.branch AND p.head_repository_id = p.repository_id THEN 0 ELSE 3 END AS prio,
           COALESCE(p.github_updated_at, r.updated_at) AS at
    FROM sessions s
    JOIN session_pull_requests r ON r.session_id = s.id
    JOIN project_integration_links l ON l.project_id = s.project_id AND l.resource_kind = 'repository' AND l.resource_id = r.repository
    JOIN organization_integrations i ON i.id = l.integration_id AND i.kind = 'github' AND i.enabled
    LEFT JOIN github_pull_requests p ON p.project_id = s.project_id AND p.repository_id::text = l.resource_external_id AND p.number = r.number
    LEFT JOIN session_branches b ON b.session_id = s.id AND b.branch <> ''
    WHERE s.id = ANY (sqlc.arg(ids)::uuid[])
    UNION ALL
    SELECT s.id, p.repository, p.number, p.state, p.draft, p.checks, false,
           CASE p.state WHEN 'open' THEN 1 ELSE 2 END, p.github_updated_at
    FROM sessions s
    JOIN session_branches b ON b.session_id = s.id AND b.branch <> ''
    JOIN github_pull_requests p ON p.project_id = s.project_id AND p.head_branch = b.branch AND p.head_repository_id = p.repository_id
    JOIN project_integration_links l ON l.project_id = s.project_id AND l.resource_kind = 'repository' AND l.resource_external_id = p.repository_id::text
    JOIN organization_integrations i ON i.id = l.integration_id AND i.kind = 'github' AND i.enabled
    WHERE s.id = ANY (sqlc.arg(ids)::uuid[])
) x
ORDER BY x.session_id, x.prio, x.at DESC;
