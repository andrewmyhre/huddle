-- IMM-3258: the sections of a workflow. A list names the workflow and the
-- organization, as the step queries do; a write runs under the workflow's row
-- lock, which already checked the organization.

-- name: ListWorkflowSections :many
-- In the order of their first steps, which is the sections' order.
SELECT ws.* FROM workflow_sections ws
WHERE ws.workflow_id = sqlc.arg(workflow_id)
  AND ws.workflow_id IN (SELECT w.id FROM workflows w WHERE w.id = sqlc.arg(workflow_id) AND w.organization_id = sqlc.arg(organization_id))
ORDER BY (SELECT s.position FROM workflow_steps s WHERE s.id = ws.first_step_id), ws.id;

-- name: ListOrganizationWorkflowSections :many
-- Every section of the organization's workflows, by workflow, then in order.
SELECT ws.* FROM workflow_sections ws
WHERE ws.workflow_id IN (SELECT w.id FROM workflows w WHERE w.organization_id = sqlc.arg(organization_id))
ORDER BY ws.workflow_id, (SELECT s.position FROM workflow_steps s WHERE s.id = ws.first_step_id), ws.id;

-- name: DeleteWorkflowSectionsExcept :exec
DELETE FROM workflow_sections ws
WHERE ws.workflow_id = sqlc.arg(workflow_id) AND NOT (ws.id = ANY(sqlc.arg(keep)::uuid[]));

-- name: SetWorkflowSections :exec
-- Gives each listed section its name, colour and first step in one statement,
-- so two may swap first steps (the unique key is checked at its end). A row
-- that does not change keeps its updated_at.
-- ids, names, colors and first_step_ids are the same length.
UPDATE workflow_sections ws SET name = nm.v, color = c.v, first_step_id = f.v, updated_at = now()
FROM unnest(sqlc.arg(ids)::uuid[]) WITH ORDINALITY AS i(id, n),
     unnest(sqlc.arg(names)::text[]) WITH ORDINALITY AS nm(v, n),
     unnest(sqlc.arg(colors)::text[]) WITH ORDINALITY AS c(v, n),
     unnest(sqlc.arg(first_step_ids)::uuid[]) WITH ORDINALITY AS f(v, n)
WHERE i.n = nm.n AND i.n = c.n AND i.n = f.n AND ws.id = i.id AND ws.workflow_id = sqlc.arg(workflow_id)
  AND (ws.name, ws.color, ws.first_step_id) IS DISTINCT FROM (nm.v, c.v, f.v);

-- name: InsertWorkflowSection :exec
INSERT INTO workflow_sections (id, workflow_id, name, color, first_step_id)
VALUES (sqlc.arg(id), sqlc.arg(workflow_id), sqlc.arg(name), sqlc.arg(color), sqlc.arg(first_step_id));

-- name: MoveWorkflowSection :exec
-- A section whose first step is going away starts at another step instead.
UPDATE workflow_sections SET first_step_id = sqlc.arg(first_step_id), updated_at = now()
WHERE id = sqlc.arg(id) AND workflow_id = sqlc.arg(workflow_id);

-- name: DeleteWorkflowSection :exec
DELETE FROM workflow_sections
WHERE id = sqlc.arg(id) AND workflow_id = sqlc.arg(workflow_id);
