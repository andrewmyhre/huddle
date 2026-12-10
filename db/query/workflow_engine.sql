-- IMM-3035: the workflow run engine. Unlike the run API's queries these are not
-- scoped to a project: the engine works from a run id it was handed by the
-- server itself (a start, or the boot scan), never from a request.

-- name: ListOpenWorkflowRuns :many
-- The runs the engine must pick up at boot: pending (a start that was lost) and
-- running (an API restart). Oldest first, over workflow_runs_open.
SELECT * FROM workflow_runs WHERE status IN ('pending', 'running') ORDER BY created_at, id;

-- name: GetWorkflowRunForEngine :one
SELECT * FROM workflow_runs WHERE id = sqlc.arg(id);

-- name: MarkWorkflowRunRunning :execrows
-- pending to running. 0 rows: the run is already final (a cancel won).
UPDATE workflow_runs SET status = 'running', updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running');

-- name: FinishWorkflowRun :execrows
-- Ends an open run as finished or failed. status and finished_at are set
-- together (workflow_runs_final_check). 0 rows: the run is already final, for
-- instance cancelled while its last step ran, and nothing is overwritten.
UPDATE workflow_runs SET status = sqlc.arg(status)::text, error = sqlc.arg(error), finished_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running') AND sqlc.arg(status)::text IN ('finished', 'failed');

-- name: CancelWorkflowRunByEngine :execrows
-- A cancel that reached the engine before the API's own write (or with no
-- actor). 0 rows: already final.
UPDATE workflow_runs SET status = 'cancelled', finished_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running');

-- name: CancelOpenWorkflowRunSteps :exec
UPDATE workflow_run_steps SET status = 'cancelled', finished_at = now()
WHERE run_id = sqlc.arg(run_id) AND status IN ('pending', 'running');

-- name: ListWorkflowRunStepsForEngine :many
SELECT * FROM workflow_run_steps WHERE run_id = sqlc.arg(run_id) ORDER BY seq;

-- name: InsertWorkflowRunStep :one
-- Records the start of one execution. Idempotent per (run, seq): a repeat after
-- a restart is no row (the caller reads the existing one). Only for an open run.
-- branch and step_kind are the execution's place in the run (IMM-3165).
INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, session_id, started_at, branch, step_kind)
SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), 'running', sqlc.arg(session_id), now(), sqlc.arg(branch), COALESCE(NULLIF(sqlc.arg(step_kind)::text, ''), 'prompt')
FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running')
ON CONFLICT (run_id, seq) DO NOTHING
RETURNING *;

-- name: InsertSettledWorkflowRunStep :one
-- A join: no session and no waiting, so its row is written already ended (a
-- crash cannot leave one half done). Same rules as InsertWorkflowRunStep for
-- the open run and the repeated seq.
INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, answer, output, error, started_at, finished_at, branch, step_kind)
SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), sqlc.arg(status)::text, sqlc.arg(answer), sqlc.narg(output)::jsonb, sqlc.arg(error), now(), now(), sqlc.arg(branch), COALESCE(NULLIF(sqlc.arg(step_kind)::text, ''), 'prompt')
FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running')
ON CONFLICT (run_id, seq) DO NOTHING
RETURNING *;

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
