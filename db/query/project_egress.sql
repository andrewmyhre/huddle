-- name: LockProjectForEgress :one
-- Locks the project's row for the rest of the transaction, so two writes to
-- one project's allow-list run one after the other (the per-project count
-- holds). No rows: no such project.
SELECT id FROM projects WHERE id = sqlc.arg(id) FOR UPDATE;

-- name: CountProjectEgress :one
SELECT count(*) FROM project_egress WHERE project_id = sqlc.arg(project_id);

-- name: InsertProjectEgress :one
-- No rows: the project already has this entry.
INSERT INTO project_egress (id, project_id, kind, namespace, service, port, cidr, protocol, ports, floor_grant, created_by)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(kind), sqlc.arg(namespace), sqlc.arg(service), sqlc.arg(port),
        sqlc.arg(cidr), sqlc.arg(protocol), sqlc.arg(ports)::integer[], sqlc.arg(floor_grant), sqlc.arg(created_by))
ON CONFLICT ON CONSTRAINT project_egress_unique DO NOTHING
RETURNING id, project_id, kind, namespace, service, port, created_by, created_at, cidr, protocol, ports, floor_grant;

-- name: GetProjectEgress :one
-- One entry of the project, grant or not (IMM-2914). No rows: none.
SELECT id, project_id, kind, namespace, service, port, created_by, created_at, cidr, protocol, ports, floor_grant
FROM project_egress
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id);

-- name: DeleteProjectEgress :one
-- An entry of another project is not touched, and neither is a floor grant:
-- only the global Admin removes one (DeleteProjectEgressGrant, IMM-2914).
-- No rows: none.
DELETE FROM project_egress
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id) AND NOT floor_grant
RETURNING id, project_id, kind, namespace, service, port, created_by, created_at, cidr, protocol, ports, floor_grant;

-- name: DeleteProjectEgressGrant :one
-- A floor grant of the project, removed by the global Admin (IMM-2914). An
-- ordinary entry is not touched. No rows: none.
DELETE FROM project_egress
WHERE id = sqlc.arg(id) AND project_id = sqlc.arg(project_id) AND floor_grant
RETURNING id, project_id, kind, namespace, service, port, created_by, created_at, cidr, protocol, ports, floor_grant;

-- name: ListProjectEgress :many
-- The project's allow-list, by namespace, then Service, then port, which is
-- the order a launch resolves it in.
SELECT id, project_id, kind, namespace, service, port, created_by, created_at, cidr, protocol, ports, floor_grant
FROM project_egress
WHERE project_id = sqlc.arg(project_id)
ORDER BY namespace, service, port, kind, cidr, protocol, ports;

-- name: GetProjectInternetEgress :one
-- IMM-2486. No rows: the project's internet egress is off.
SELECT project_id, enabled_by, enabled_at FROM project_internet_egress WHERE project_id = sqlc.arg(project_id);

-- name: EnableProjectInternetEgress :one
-- No rows: it is on already.
INSERT INTO project_internet_egress (project_id, enabled_by)
VALUES (sqlc.arg(project_id), sqlc.arg(enabled_by))
ON CONFLICT (project_id) DO NOTHING
RETURNING project_id, enabled_by, enabled_at;

-- name: DisableProjectInternetEgress :one
-- No rows: it is off already.
DELETE FROM project_internet_egress WHERE project_id = sqlc.arg(project_id)
RETURNING project_id, enabled_by, enabled_at;
