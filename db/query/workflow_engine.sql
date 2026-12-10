-- IMM-3035: the workflow run engine. Unlike the run API's queries these are not
-- scoped to a project: the engine works from a run id it was handed by the
-- server itself (a start, or the boot scan), never from a request.

-- name: ListOpenWorkflowRuns :many
-- The runs the engine must pick up at boot: pending (a start that was lost),
-- running (an API restart) and waiting (a run held at an approval gate, IMM-3179). Oldest first, over workflow_runs_open.
SELECT * FROM workflow_runs WHERE status IN ('pending', 'running', 'waiting') ORDER BY created_at, id;

-- name: GetWorkflowRunForEngine :one
SELECT * FROM workflow_runs WHERE id = sqlc.arg(id);

-- name: MarkWorkflowRunRunning :execrows
-- pending or waiting to running. 0 rows: the run is already final (a cancel won).
UPDATE workflow_runs SET status = 'running', updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running', 'waiting');

-- name: MarkWorkflowRunWaiting :execrows
-- running to waiting: at least one approval gate of the run waits (IMM-3179).
-- 0 rows: the run is final (a cancel won) or already waiting.
UPDATE workflow_runs SET status = 'waiting', updated_at = now()
WHERE id = sqlc.arg(id) AND status = 'running';

-- name: FinishWorkflowRun :execrows
-- Ends an open run as finished or failed. status and finished_at are set
-- together (workflow_runs_final_check). 0 rows: the run is already final, for
-- instance cancelled while its last step ran, and nothing is overwritten.
UPDATE workflow_runs SET status = sqlc.arg(status)::text, error = sqlc.arg(error), finished_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running', 'waiting') AND sqlc.arg(status)::text IN ('finished', 'failed');

-- name: CancelWorkflowRunByEngine :execrows
-- A cancel that reached the engine before the API's own write (or with no
-- actor). 0 rows: already final.
UPDATE workflow_runs SET status = 'cancelled', finished_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running', 'waiting');

-- name: CancelOpenWorkflowRunSteps :exec
UPDATE workflow_run_steps SET status = 'cancelled', finished_at = now()
WHERE run_id = sqlc.arg(run_id) AND status IN ('pending', 'running', 'waiting');

-- name: ListWorkflowRunStepsForEngine :many
SELECT * FROM workflow_run_steps WHERE run_id = sqlc.arg(run_id) ORDER BY seq;

-- name: InsertWorkflowRunStep :one
-- Records the start of one execution. Idempotent per (run, seq): a repeat after
-- a restart is no row (the caller reads the existing one). Only for an open run.
-- branch and step_kind are the execution's place in the run (IMM-3165).
INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, session_id, started_at, branch, step_kind)
SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), 'running', sqlc.arg(session_id), now(), sqlc.arg(branch), COALESCE(NULLIF(sqlc.arg(step_kind)::text, ''), 'prompt')
FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running', 'waiting')
ON CONFLICT (run_id, seq) DO NOTHING
RETURNING *;

-- name: InsertSettledWorkflowRunStep :one
-- A join: no session and no waiting, so its row is written already ended (a
-- crash cannot leave one half done). Same rules as InsertWorkflowRunStep for
-- the open run and the repeated seq.
INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, answer, output, error, started_at, finished_at, branch, step_kind)
SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), sqlc.arg(status)::text, sqlc.arg(answer), sqlc.narg(output)::jsonb, sqlc.arg(error), now(), now(), sqlc.arg(branch), COALESCE(NULLIF(sqlc.arg(step_kind)::text, ''), 'prompt')
FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running', 'waiting')
ON CONFLICT (run_id, seq) DO NOTHING
RETURNING *;

-- name: InsertWaitingWorkflowRunStep :one
-- An approval gate reached (IMM-3179, ADR 0005 4.7): no session, status waiting,
-- and the request the person sees, rendered now so a restart or a later edit
-- changes nothing. Same rules as InsertWorkflowRunStep for the open run and the
-- repeated seq.
INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, request, started_at, branch, step_kind)
SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), 'waiting', sqlc.arg(request)::jsonb, now(), sqlc.arg(branch), 'approval'
FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running', 'waiting')
ON CONFLICT (run_id, seq) DO NOTHING
RETURNING *;

-- name: EnqueueWorkflowApprovalNeeded :one
-- The integration outbox row of a gate reached (IMM-3179): the run's project's
-- organization is the row's. The payload carries ids and short labels only.
INSERT INTO integration_outbox (organization_id, project_id, kind, actor_user_id, payload, next_attempt_at)
SELECT p.organization_id, p.id, 'workflow_approval_needed', r.started_by, sqlc.arg(payload)::jsonb, now()
FROM workflow_runs r JOIN projects p ON p.id = r.project_id
WHERE r.id = sqlc.arg(run_id)
RETURNING id;

-- name: FinishWorkflowRunStep :execrows
-- Ends a running execution. 0 rows: it was cancelled meanwhile.
UPDATE workflow_run_steps SET status = sqlc.arg(status)::text, answer_id = sqlc.narg(answer_id), answer = sqlc.arg(answer),
    output = sqlc.narg(output)::jsonb, error = sqlc.arg(error), finished_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running');

-- name: WorkflowOutputSize :one
-- The size the output CHECK measures (pg_column_size of the jsonb value), so
-- the engine refuses an over-cap output itself instead of failing the write.
SELECT pg_column_size(sqlc.arg(output)::jsonb)::int AS size;

-- name: CreateProfiledSession :one
-- CreateSession for a workflow step that runs under a profile: the row and the
-- session_profiles row in one statement (as CreateChildSession does), so a
-- resume reapplies the profile as resolved and never runs wider. No parent.
WITH created AS (
    INSERT INTO sessions (id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, single_reply, unattended, image_id, image_reference, subscription_id)
    VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(created_by), sqlc.arg(title), sqlc.arg(harness_kind), sqlc.narg(provider_id), sqlc.arg(provider_name), sqlc.arg(model), sqlc.arg(status), sqlc.arg(single_reply), sqlc.arg(unattended), sqlc.narg(image_id), sqlc.arg(image_reference), sqlc.narg(subscription_id))
    RETURNING id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id
), prof AS (
    INSERT INTO session_profiles (session_id, profile, tier, allowed_tools, system_prompt)
    SELECT created.id, sqlc.arg(profile)::text, sqlc.arg(profile_tier)::text, sqlc.narg(profile_allowed_tools)::text[], sqlc.arg(profile_system_prompt)::text
    FROM created
)
SELECT id, project_id, created_by, title, harness_kind, provider_id, provider_name, model, status, summary, created_at, updated_at, generation, single_reply, unattended, idempotency_key, request_hash, image_id, image_reference, parent_session_id, parent_tool_call_id, depth, subscription_id FROM created;
