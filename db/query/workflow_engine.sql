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
-- output is the run's final output (IMM-3166), null for a run that did not finish.
UPDATE workflow_runs SET status = sqlc.arg(status)::text, error = sqlc.arg(error), output = sqlc.narg(output)::jsonb, finished_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running', 'waiting') AND sqlc.arg(status)::text IN ('finished', 'failed');

-- name: CancelWorkflowRunByEngine :execrows
-- A cancel that reached the engine before the API's own write (or with no
-- actor). 0 rows: already final.
UPDATE workflow_runs SET status = 'cancelled', finished_at = now(), updated_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running', 'waiting');

-- name: CancelOpenWorkflowRunSteps :exec
UPDATE workflow_run_steps SET status = 'cancelled', finished_at = now()
WHERE run_id = sqlc.arg(run_id) AND status IN ('pending', 'running', 'waiting');

-- name: CancelWorkflowRunStep :execrows
-- IMM-3193: ends one open execution cancelled, the in-flight step of a branch a
-- first join released without. 0 rows: it had ended already.
UPDATE workflow_run_steps SET status = 'cancelled', finished_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running', 'waiting');

-- name: SetWorkflowJoinOutput :execrows
-- IMM-3193: rewrites a first join's output when a branch it cancelled had
-- ended on its own as the cancel came, so the join lists what the row says.
-- Only the run's own finished join row, as insertSettled stored it.
UPDATE workflow_run_steps SET output = sqlc.arg(output)::jsonb
WHERE id = sqlc.arg(id) AND run_id = sqlc.arg(run_id) AND step_kind = 'join' AND status = 'finished';

-- name: ListChildWorkflowRunsOfStep :many
-- IMM-3193: the child runs one execution started (a sub_workflow's one, a
-- for_each's items), to cancel with a branch a first join released without.
SELECT id FROM workflow_runs WHERE parent_step_execution_id = sqlc.arg(parent_step_execution_id) ORDER BY item_index, id;

-- name: ListWorkflowRunStepsForEngine :many
SELECT * FROM workflow_run_steps WHERE run_id = sqlc.arg(run_id) ORDER BY seq;

-- name: InsertWorkflowRunStep :one
-- Records the start of one execution. Idempotent per (run, seq): a repeat after
-- a restart is no row (the caller reads the existing one). Only for an open run.
-- branch and step_kind are the execution's place in the run (IMM-3165).
-- scope is a body for-each's frozen outer scope (IMM-3221), written with the
-- row so a restart reads it back; null on every other execution.
INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, session_id, started_at, branch, step_kind, scope)
SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), 'running', sqlc.arg(session_id), now(), sqlc.arg(branch), COALESCE(NULLIF(sqlc.arg(step_kind)::text, ''), 'prompt'), sqlc.narg(scope)::jsonb
FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running', 'waiting')
ON CONFLICT (run_id, seq) DO NOTHING
RETURNING *;

-- name: GetWorkflowRunStepScope :one
-- The frozen outer scope of the execution that started a body child run
-- (IMM-3221, ADR 0006 section 3.4): read once when the child's walk begins, so a
-- restart sees the values the for-each froze, never recomputed ones.
SELECT scope FROM workflow_run_steps WHERE id = sqlc.arg(id);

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
-- repeated seq. The integration outbox row of the gate (the run's project's
-- organization is the row's; the payload carries ids and short labels only) is
-- written by the same statement, so the gate and its notification land together
-- or not at all, and a repeat that inserts no gate queues no second row.
WITH gate AS (
    INSERT INTO workflow_run_steps (id, run_id, seq, step_id, step_name, status, request, started_at, branch, step_kind)
    SELECT sqlc.arg(id), r.id, sqlc.arg(seq), sqlc.arg(step_id), sqlc.arg(step_name), 'waiting', sqlc.arg(request)::jsonb, now(), sqlc.arg(branch), 'approval'
    FROM workflow_runs r WHERE r.id = sqlc.arg(run_id) AND r.status IN ('pending', 'running', 'waiting')
    ON CONFLICT (run_id, seq) DO NOTHING
    RETURNING *
), queued AS (
    INSERT INTO integration_outbox (organization_id, project_id, kind, actor_user_id, payload, next_attempt_at)
    SELECT p.organization_id, p.id, 'workflow_approval_needed', r.started_by, sqlc.arg(payload)::jsonb, now()
    FROM gate g JOIN workflow_runs r ON r.id = g.run_id JOIN projects p ON p.id = r.project_id
    RETURNING id
)
SELECT * FROM gate;

-- name: FinishWorkflowRunStep :execrows
-- Ends a running execution. 0 rows: it was cancelled meanwhile.
UPDATE workflow_run_steps SET status = sqlc.arg(status)::text, answer_id = sqlc.narg(answer_id), answer = sqlc.arg(answer),
    output = sqlc.narg(output)::jsonb, error = sqlc.arg(error), finished_at = now()
WHERE id = sqlc.arg(id) AND status IN ('pending', 'running');

-- name: WorkflowOutputSize :one
-- The size the output CHECK measures (pg_column_size of the jsonb value), so
-- the engine refuses an over-cap output itself instead of failing the write.
SELECT pg_column_size(sqlc.arg(output)::jsonb)::int AS size;

-- name: WorkflowItemSizes :many
-- The size WorkflowOutputSize gives each element of a JSON array, in the
-- array's order (IMM-3240): a for-each body measures its items in one round
-- trip rather than one per item. An element under 127 bytes has the 1-byte
-- header a stored short value has, 3 bytes less than WorkflowOutputSize
-- gives it alone; anything near the 64 KiB item cap measures the same.
SELECT pg_column_size(e.value)::int AS size
FROM jsonb_array_elements(sqlc.arg(list)::jsonb) WITH ORDINALITY AS e(value, n)
ORDER BY e.n;

-- name: InsertChildWorkflowRun :one
-- IMM-3166 (ADR 0005 5.3): the child run of one step execution (item_index 0 for
-- a sub-workflow). Idempotent: the unique (parent_step_execution_id, item_index)
-- makes a repeat after a restart no row, and the caller reads the existing child.
-- No row also when the tree already has max_children child runs (the tree cap).
-- workflow_id is the callee when it still exists, else null: a callee deleted
-- after the run started still runs from the snapshot. item is the item a for-each
-- body's child runs for (IMM-3220), null for a called workflow. permission_mode
-- is the parent's (IMM-3235), so a whole run tree runs in the mode its top run chose.
INSERT INTO workflow_runs (id, project_id, workflow_id, workflow_name, inputs, snapshot, started_by,
    parent_run_id, parent_step_execution_id, root_run_id, depth, item_index, item, permission_mode)
SELECT sqlc.arg(id), p.project_id, (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id)), sqlc.arg(workflow_name),
    sqlc.arg(inputs)::jsonb, sqlc.arg(snapshot)::jsonb, p.started_by,
    p.id, sqlc.arg(parent_step_execution_id), COALESCE(p.root_run_id, p.id), p.depth + 1, sqlc.arg(item_index), sqlc.narg(item)::jsonb, p.permission_mode
FROM workflow_runs p
WHERE p.id = sqlc.arg(parent_run_id) AND p.status IN ('pending', 'running', 'waiting')
  AND (SELECT count(*) FROM workflow_runs c WHERE c.root_run_id = COALESCE(p.root_run_id, p.id)) < sqlc.arg(max_children)::int
ON CONFLICT (parent_step_execution_id, item_index) DO NOTHING
RETURNING *;

-- name: GetChildWorkflowRun :one
SELECT * FROM workflow_runs
WHERE parent_step_execution_id = sqlc.arg(parent_step_execution_id) AND item_index = sqlc.arg(item_index);

-- name: CountWorkflowRunTreeChildren :one
-- The child runs of a tree (every depth), for the 200 cap.
SELECT count(*)::int AS children FROM workflow_runs WHERE root_run_id = sqlc.arg(root_run_id);

-- name: ListWorkflowRunTreeToCancel :many
-- The runs under a run (its children, theirs, and so on) that a cancel of it must
-- end: the ones still open, and the ones the API already marked cancelled in the
-- same transaction (their goroutines and sessions still run). Shallowest first.
-- Served by workflow_runs_parent.
WITH RECURSIVE tree AS (
    SELECT c.id, c.depth, c.status, c.created_at FROM workflow_runs c WHERE c.parent_run_id = sqlc.arg(run_id)
    UNION ALL
    SELECT c.id, c.depth, c.status, c.created_at FROM workflow_runs c JOIN tree t ON c.parent_run_id = t.id
)
SELECT id FROM tree WHERE status IN ('pending', 'running', 'waiting', 'cancelled') ORDER BY depth, created_at, id;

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
