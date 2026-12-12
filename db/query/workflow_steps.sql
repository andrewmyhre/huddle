-- IMM-2029: the steps of a workflow. A workflow belongs to an organization, so
-- every query names both the workflow and the organization and finds a step
-- only through that pair: another organization's workflow, or another
-- workflow of the same organization, is never read, changed or removed through
-- this one's route.

-- name: ListWorkflowSteps :many
-- In order.
SELECT s.* FROM workflow_steps s
WHERE s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
ORDER BY s.position, s.id;

-- name: GetWorkflowStep :one
SELECT s.* FROM workflow_steps s
WHERE s.id = sqlc.arg(id) AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));

-- name: InsertWorkflowStep :one
-- Appends the step after the last one. No rows: no such workflow in the
-- organization. A name the workflow already has (ignoring case) is a unique
-- violation, as is a concurrent append that took the same position. group_id
-- (IMM-3171, import) is a group of the same workflow that already exists, or null.
-- join_rule (IMM-3193) is all_succeed on every kind but a join.
-- parent_step_id (IMM-3217) is the for-each whose body the step is in, or null
-- for top level; the caller has checked it under the workflow's lock.
-- yield (IMM-3222) is set only on a body step; the caller has checked that too.
INSERT INTO workflow_steps (id, workflow_id, kind, name, prompt, skill_name, profile_name, memory_limit, memory_request, cpu_limit, call_workflow_id, input_map, list_path, concurrency, join_rule, output_fields, show_outputs, group_id, parent_step_id, yield, position, created_by, updated_by)
SELECT sqlc.arg(id), w.id, sqlc.arg(kind), sqlc.arg(name), sqlc.arg(prompt), sqlc.arg(skill_name), sqlc.arg(profile_name),
    sqlc.narg(memory_limit), sqlc.narg(memory_request), sqlc.narg(cpu_limit),
    sqlc.narg(call_workflow_id)::uuid, sqlc.arg(input_map)::jsonb, sqlc.arg(list_path), sqlc.arg(concurrency)::smallint, sqlc.arg(join_rule)::text, sqlc.arg(output_fields)::jsonb, sqlc.arg(show_outputs)::jsonb, sqlc.narg(group_id)::uuid, sqlc.narg(parent_step_id)::uuid, sqlc.arg(yield)::boolean,
    coalesce((SELECT max(s.position) + 1 FROM workflow_steps s WHERE s.workflow_id = w.id), 0),
    sqlc.arg(created_by), sqlc.arg(created_by)
FROM workflows w
WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id)
RETURNING *;

-- name: UpdateWorkflowStep :one
-- Sets the name, the prompt and the skill; the caller sends the
-- values to keep. The position is not here: ReorderWorkflowSteps moves a step.
-- parent_step_id (IMM-3217) and yield (IMM-3222) are checked by the caller
-- under the workflow's lock.
UPDATE workflow_steps s SET name = sqlc.arg(name), prompt = sqlc.arg(prompt), parent_step_id = sqlc.narg(parent_step_id)::uuid, yield = sqlc.arg(yield)::boolean,
    skill_name = sqlc.arg(skill_name), profile_name = sqlc.arg(profile_name),
    memory_limit = sqlc.narg(memory_limit), memory_request = sqlc.narg(memory_request), cpu_limit = sqlc.narg(cpu_limit), group_id = sqlc.narg(group_id),
    call_workflow_id = sqlc.narg(call_workflow_id)::uuid, input_map = sqlc.arg(input_map)::jsonb, list_path = sqlc.arg(list_path), concurrency = sqlc.arg(concurrency)::smallint, join_rule = sqlc.arg(join_rule)::text, output_fields = sqlc.arg(output_fields)::jsonb, show_outputs = sqlc.arg(show_outputs)::jsonb, updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE s.id = sqlc.arg(id) AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
RETURNING *;

-- name: DeleteWorkflowStepLinksAcrossScopes :many
-- IMM-3217 (ADR 0006 section 3.2): removes the links of the step, from or to
-- it, whose other end is in another scope (top level, or one for-each's body).
-- Run after a move of the step to another scope; returns the removed links.
DELETE FROM workflow_step_links l
USING workflow_steps f, workflow_steps t
WHERE l.workflow_id = sqlc.arg(workflow_id)
  AND (l.from_step_id = sqlc.arg(step_id) OR l.to_step_id = sqlc.arg(step_id))
  AND f.id = l.from_step_id AND f.workflow_id = l.workflow_id
  AND t.id = l.to_step_id AND t.workflow_id = l.workflow_id
  AND f.parent_step_id IS DISTINCT FROM t.parent_step_id
  AND l.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
RETURNING l.*;

-- name: DeleteWorkflowStep :execrows
DELETE FROM workflow_steps s
WHERE s.id = sqlc.arg(id) AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));

-- name: CompactWorkflowSteps :exec
-- Renumbers the workflow's steps 0, 1, 2 ... in their current order, closing
-- the gap a delete leaves.
UPDATE workflow_steps s SET position = r.rn - 1
FROM (
    SELECT x.id, (row_number() OVER (ORDER BY x.position, x.id))::int AS rn
    FROM workflow_steps x
    WHERE x.workflow_id = sqlc.arg(workflow_id)
) r
WHERE s.id = r.id AND s.workflow_id = sqlc.arg(workflow_id) AND s.position <> r.rn - 1
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));

-- name: ReorderWorkflowSteps :execrows
-- Gives the listed steps the positions 0, 1, 2 ... in the order listed. The
-- caller lists every step of the workflow once; a step of another workflow
-- named here is not touched.
UPDATE workflow_steps s SET position = (o.ord - 1)::int
FROM unnest(sqlc.arg(ids)::uuid[]) WITH ORDINALITY AS o(id, ord)
WHERE s.id = o.id AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));

-- name: LockWorkflowForUpdate :one
-- Takes the workflow's row lock for the rest of the transaction. Every write
-- of the workflow's step or answer positions takes it first, so two of them
-- never interleave: a move cannot be computed from an order that a delete or an
-- append then changes. No rows: no such workflow in the organization.
SELECT w.id FROM workflows w
WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id)
FOR UPDATE;

-- name: TouchWorkflow :exec
-- A step change is a change to the workflow: its updated_at and updated_by.
UPDATE workflows SET updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id) AND organization_id = sqlc.arg(organization_id);

-- name: ListWorkflowStepAnswers :many
-- Every answer of every step of the workflow, by step then place.
SELECT a.* FROM workflow_step_answers a
JOIN workflow_steps s ON s.id = a.step_id
WHERE s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
ORDER BY a.step_id, a.position;

-- name: InsertWorkflowStepAnswer :one
-- No rows: the step is not in that workflow of that organization.
INSERT INTO workflow_step_answers (id, step_id, label, condition, position)
SELECT sqlc.arg(id), s.id, sqlc.arg(label), sqlc.arg(condition), sqlc.arg(position)::int
FROM workflow_steps s
WHERE s.id = sqlc.arg(step_id) AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
RETURNING *;

-- name: DeleteWorkflowStepAnswersExcept :exec
-- Removes the step's answers whose id is not listed.
DELETE FROM workflow_step_answers a
WHERE a.step_id = sqlc.arg(step_id) AND NOT (a.id = ANY(sqlc.arg(keep)::uuid[]))
  AND a.step_id IN (SELECT s.id FROM workflow_steps s WHERE s.id = sqlc.arg(step_id) AND s.workflow_id = sqlc.arg(workflow_id)
    AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id)));

-- name: ParkWorkflowStepAnswers :exec
-- Gives the step's answers their id as a label, so the next statement may
-- rename them in any order (the label index is checked per row).
UPDATE workflow_step_answers a SET label = a.id::text
WHERE a.step_id = sqlc.arg(step_id)
  AND a.step_id IN (SELECT s.id FROM workflow_steps s WHERE s.id = sqlc.arg(step_id) AND s.workflow_id = sqlc.arg(workflow_id)
    AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id)));

-- name: SetWorkflowStepAnswers :execrows
-- Gives the listed answers of the step their label and place, in one
-- statement. ids, labels, positions, conditions and set_conditions are the
-- same length. An answer's condition is replaced only where set_conditions is
-- true (the caller sent one); otherwise the stored condition is kept.
UPDATE workflow_step_answers a SET label = l.label, position = p.pos,
    condition = CASE WHEN c1.is_set THEN c0.condition ELSE a.condition END
FROM unnest(sqlc.arg(ids)::uuid[]) WITH ORDINALITY AS i(id, n),
     unnest(sqlc.arg(labels)::text[]) WITH ORDINALITY AS l(label, n),
     unnest(sqlc.arg(positions)::int[]) WITH ORDINALITY AS p(pos, n),
     unnest(sqlc.arg(conditions)::text[]) WITH ORDINALITY AS c0(condition, n),
     unnest(sqlc.arg(set_conditions)::bool[]) WITH ORDINALITY AS c1(is_set, n)
WHERE i.n = l.n AND i.n = p.n AND i.n = c0.n AND i.n = c1.n AND a.id = i.id AND a.step_id = sqlc.arg(step_id)
  AND a.step_id IN (SELECT s.id FROM workflow_steps s WHERE s.id = sqlc.arg(step_id) AND s.workflow_id = sqlc.arg(workflow_id)
    AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id)));

-- name: SetWorkflowStepLayout :execrows
-- IMM-3037: places the listed steps on the canvas. It touches only the two
-- canvas columns: not the step's or the workflow's updated_at, and not the
-- order, so it takes no row lock. A step of another workflow named here is not
-- touched; the caller compares the count with the list. ids, xs and ys are the
-- same length.
UPDATE workflow_steps s SET canvas_x = x.v, canvas_y = y.v
FROM unnest(sqlc.arg(ids)::uuid[]) WITH ORDINALITY AS i(id, n),
     unnest(sqlc.arg(xs)::float8[]) WITH ORDINALITY AS x(v, n),
     unnest(sqlc.arg(ys)::float8[]) WITH ORDINALITY AS y(v, n)
WHERE i.n = x.n AND i.n = y.n AND s.id = i.id AND s.workflow_id = sqlc.arg(workflow_id)
  AND s.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));
