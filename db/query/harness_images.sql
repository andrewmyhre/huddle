-- harness_images.toolbox is unused since IMM-3112 (every catalog image gets
-- the harness injected) and is dropped in a later release; pods of the old
-- code read it during a rolling deploy. No query writes it; the catalog
-- reads still list it only so they keep returning the shared HarnessImage
-- model (a shorter column list makes sqlc emit a Row type per query).

-- name: ListHarnessImages :many
-- The catalog, the builtin stock image first, then by name.
SELECT id, name, description, reference, builtin, created_by, updated_by, created_at, updated_at, memory_limit, memory_request, cpu_limit, image_type, toolbox, registry, repository, tag
FROM harness_images
ORDER BY builtin DESC, name;

-- name: GetHarnessImageForUpdate :one
-- Locks the row for the rest of the transaction. No rows: none.
SELECT id, name, description, reference, builtin, created_by, updated_by, created_at, updated_at, memory_limit, memory_request, cpu_limit, image_type, toolbox, registry, repository, tag
FROM harness_images
WHERE id = sqlc.arg(id)
FOR UPDATE;

-- name: InsertHarnessImage :one
-- toolbox is unused since IMM-3112 but written true, so a pod still on the
-- older code (mid-deploy or after a rollback) injects the harness too.
-- No rows: the catalog has an image of that name.
INSERT INTO harness_images (id, name, description, reference, created_by, updated_by, memory_limit, memory_request, cpu_limit, image_type, toolbox)
VALUES (sqlc.arg(id), sqlc.arg(name), sqlc.arg(description), sqlc.arg(reference), sqlc.arg(created_by), sqlc.arg(created_by), sqlc.narg(memory_limit), sqlc.narg(memory_request), sqlc.narg(cpu_limit), sqlc.narg(image_type), true)
ON CONFLICT ON CONSTRAINT harness_images_name_unique DO NOTHING
RETURNING id, name, description, reference, builtin, created_by, updated_by, created_at, updated_at, memory_limit, memory_request, cpu_limit, image_type, toolbox, registry, repository, tag;

-- name: UpdateHarnessImage :one
UPDATE harness_images
SET name = sqlc.arg(name), description = sqlc.arg(description), reference = sqlc.arg(reference),
    memory_limit = sqlc.narg(memory_limit), memory_request = sqlc.narg(memory_request), cpu_limit = sqlc.narg(cpu_limit), image_type = sqlc.narg(image_type), toolbox = NOT builtin,
    updated_by = sqlc.arg(updated_by), updated_at = now()
WHERE id = sqlc.arg(id)
RETURNING id, name, description, reference, builtin, created_by, updated_by, created_at, updated_at, memory_limit, memory_request, cpu_limit, image_type, toolbox, registry, repository, tag;

-- name: CountHarnessImageProjects :one
-- How many projects allow the image.
SELECT count(*) FROM project_images WHERE image_id = sqlc.arg(image_id);

-- name: DeleteHarnessImage :execrows
-- Never the builtin row.
DELETE FROM harness_images WHERE id = sqlc.arg(id) AND NOT builtin;

-- name: InsertInstanceAuditEvent :exec
INSERT INTO instance_audit_events (id, actor, kind, action, subject, detail)
VALUES (sqlc.arg(id), sqlc.arg(actor), sqlc.arg(kind), sqlc.arg(action), sqlc.arg(subject), sqlc.arg(detail));

-- name: ListInstanceAuditEvents :many
-- Newest first, of one kind, at most row_limit.
SELECT id, actor, kind, action, subject, detail, at
FROM instance_audit_events
WHERE kind = sqlc.arg(kind)
ORDER BY at DESC, id DESC
LIMIT sqlc.arg(row_limit);

-- name: LockProjectForImages :one
-- Locks the project's row for the rest of the transaction, so two changes
-- to one project's images run one after the other (the one-default rule
-- holds). No rows: no such project.
SELECT id FROM projects WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: ListProjectImages :many
-- The images a project allows, with the catalog's fields, the default
-- first, then by name.
SELECT h.id, h.name, h.description, h.reference, h.builtin, h.image_type, pi.is_default, pi.created_by AS allowed_by, pi.created_at AS allowed_at
FROM project_images pi
JOIN harness_images h ON h.id = pi.image_id
WHERE pi.project_id = sqlc.arg(project_id)
ORDER BY pi.is_default DESC, h.name;

-- name: GetHarnessImage :one
SELECT id, name, description, reference, builtin, created_by, updated_by, created_at, updated_at, memory_limit, memory_request, cpu_limit, image_type, toolbox, registry, repository, tag
FROM harness_images
WHERE id = sqlc.arg(id);

-- name: InsertProjectImage :one
-- No rows: the project already allows it.
INSERT INTO project_images (project_id, image_id, is_default, created_by)
VALUES (sqlc.arg(project_id), sqlc.arg(image_id), false, sqlc.arg(created_by))
ON CONFLICT ON CONSTRAINT project_images_pkey DO NOTHING
RETURNING project_id, image_id, is_default, created_by, created_at;

-- name: DeleteProjectImage :one
-- Never the default: it must stop being the default first. No rows: the
-- project does not allow it, or it is the default (the caller tells which
-- from the row it read under the lock).
DELETE FROM project_images
WHERE project_id = sqlc.arg(project_id) AND image_id = sqlc.arg(image_id) AND NOT is_default
RETURNING project_id, image_id, is_default, created_by, created_at;

-- name: ClearProjectDefaultImage :exec
UPDATE project_images SET is_default = false
WHERE project_id = sqlc.arg(project_id) AND is_default;

-- name: SetProjectDefaultImage :execrows
-- 0: the project does not allow the image.
UPDATE project_images SET is_default = true
WHERE project_id = sqlc.arg(project_id) AND image_id = sqlc.arg(image_id);

-- name: CarryOverHarnessImageType :execrows
-- IMM-3109: sets a typed row's reference to the digest the deploy built for
-- its type and forgets the type, once. No rows: the row has no type (already
-- carried over, or never typed).
UPDATE harness_images
SET reference = sqlc.arg(reference), image_type = NULL, updated_by = 'system', updated_at = now()
WHERE id = sqlc.arg(id) AND image_type IS NOT NULL AND NOT builtin;
