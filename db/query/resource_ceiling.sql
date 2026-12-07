-- name: GetInstallResourceCeiling :one
-- The most a profile or step may raise a pod's resources to (IMM-3094); each
-- column is NULL when that field has no ceiling, and no rows when
-- install_settings has no row.
SELECT resource_ceiling_memory_limit AS memory_limit, resource_ceiling_memory_request AS memory_request, resource_ceiling_cpu_limit AS cpu_limit
FROM install_settings
WHERE singleton;

-- name: SetInstallResourceCeiling :exec
-- NULL clears a field's ceiling. Writes only the ceiling columns, so the
-- install default provider and permission mode (the same row) are kept.
INSERT INTO install_settings (singleton, resource_ceiling_memory_limit, resource_ceiling_memory_request, resource_ceiling_cpu_limit)
VALUES (true, sqlc.narg(memory_limit), sqlc.narg(memory_request), sqlc.narg(cpu_limit))
ON CONFLICT (singleton) DO UPDATE
SET resource_ceiling_memory_limit = excluded.resource_ceiling_memory_limit,
    resource_ceiling_memory_request = excluded.resource_ceiling_memory_request,
    resource_ceiling_cpu_limit = excluded.resource_ceiling_cpu_limit,
    updated_at = now();
