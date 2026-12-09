-- IMM-3170: the visual groups of a workflow's steps (ADR 0005 section 4.4).
-- Every query names the workflow and the organization, as the step queries do.

-- name: ListWorkflowStepGroups :many
-- Oldest first.
SELECT g.* FROM workflow_step_groups g
WHERE g.workflow_id = sqlc.arg(workflow_id)
  AND g.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
ORDER BY g.created_at, g.id;

-- name: GetWorkflowStepGroup :one
SELECT g.* FROM workflow_step_groups g
WHERE g.id = sqlc.arg(id) AND g.workflow_id = sqlc.arg(workflow_id)
  AND g.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));

-- name: CountWorkflowStepGroups :one
SELECT count(*) FROM workflow_step_groups g WHERE g.workflow_id = sqlc.arg(workflow_id);

-- name: InsertWorkflowStepGroup :one
-- No rows: no such workflow in the organization.
INSERT INTO workflow_step_groups (id, workflow_id, label, color, created_by, updated_by)
SELECT sqlc.arg(id), w.id, sqlc.arg(label), sqlc.arg(color), sqlc.arg(created_by), sqlc.arg(created_by)
FROM workflows w
WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id)
RETURNING *;

-- name: UpdateWorkflowStepGroup :one
-- The caller sends the values to keep.
UPDATE workflow_step_groups g SET label = sqlc.arg(label), color = sqlc.arg(color),
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE g.id = sqlc.arg(id) AND g.workflow_id = sqlc.arg(workflow_id)
  AND g.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
RETURNING *;

-- name: DeleteWorkflowStepGroup :execrows
-- The foreign key clears group_id on the group's steps and keeps them.
DELETE FROM workflow_step_groups g
WHERE g.id = sqlc.arg(id) AND g.workflow_id = sqlc.arg(workflow_id)
  AND g.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id));
