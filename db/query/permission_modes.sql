-- name: GetSessionPermissionMode :one
-- No rows: no mode was set, which is ask (IMM-2581).
SELECT session_id, mode, previous_mode, set_by, set_at
FROM session_permission_modes
WHERE session_id = sqlc.arg(session_id);

-- name: SetSessionPermissionMode :one
-- Sets the mode and, when it changed, writes the project's audit row in the
-- same statement, so the two cannot part and the audit's from and to are
-- the row this write replaced (the DO UPDATE reads the old row under its
-- lock). subject is 'conversation <id>'; the statement appends the change.
-- actor is the audit row's actor, usually set_by; a workflow step's mode is
-- set by 'workflow run' with the run's starter as actor (IMM-3235).
-- Returns the mode and the one it replaced, which are equal for a repeat.
WITH up AS (
    INSERT INTO session_permission_modes AS m (session_id, mode, previous_mode, set_by)
    VALUES (sqlc.arg(session_id), sqlc.arg(mode), 'ask', sqlc.arg(set_by))
    ON CONFLICT (session_id) DO UPDATE
    SET previous_mode = m.mode, mode = EXCLUDED.mode, set_by = EXCLUDED.set_by, set_at = now()
    RETURNING mode, previous_mode
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(actor)::text, 'permission_mode', 'set',
           sqlc.arg(subject)::text || ': ' || up.previous_mode || ' -> ' || up.mode
    FROM up
    WHERE up.previous_mode <> up.mode
)
SELECT up.mode, up.previous_mode FROM up;

-- name: InheritPermissionMode :exec
-- A new session starts in the effective default permission mode (IMM-2581,
-- IMM-2928), which the caller resolved (project, organization, install) and
-- passes with the tier's name as set_by. A copy, not a reference: changing a
-- default later leaves existing sessions as they are, and a session that
-- already has a mode keeps it. Not an audited change by a person: the
-- default's own change was.
INSERT INTO session_permission_modes (session_id, mode, previous_mode, set_by)
VALUES (sqlc.arg(session_id), sqlc.arg(mode), 'ask', sqlc.arg(set_by))
ON CONFLICT (session_id) DO NOTHING;

-- name: GetPermissionModeDefaults :one
-- The three tiers' own defaults for a project, each NULL when that tier has
-- none (inherit): the project's row, its organization's setting and the
-- install's. No rows: no such project.
SELECT p.mode AS project_mode, os.default_permission_mode AS organization_mode, i.default_permission_mode AS install_mode
FROM projects pr
LEFT JOIN project_permission_modes p ON p.project_id = pr.id
LEFT JOIN organization_settings os ON os.organization_id = pr.organization_id
LEFT JOIN install_settings i ON i.singleton
WHERE pr.id = sqlc.arg(project_id);

-- name: DeleteProjectPermissionMode :one
-- Back to inherit: removes the project's own default and writes the audit row
-- in the same statement. No rows: the project had none, so nothing changed
-- and nothing is audited.
WITH del AS (
    DELETE FROM project_permission_modes AS d WHERE d.project_id = sqlc.arg(project_id) RETURNING d.mode
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(set_by)::text, 'permission_mode', 'delete',
           'project default: ' || del.mode || ' -> inherit'
    FROM del
)
SELECT del.mode FROM del;

-- name: GetOrganizationPermissionMode :one
-- The organization's own default; mode is NULL when it has none, and no rows
-- when it has no settings row at all.
SELECT default_permission_mode AS mode
FROM organization_settings
WHERE organization_id = sqlc.arg(organization_id);

-- name: SetOrganizationPermissionMode :exec
-- NULL goes back to inherit. Writes only default_permission_mode, so the
-- organization's default provider and project limit (the same row) are kept,
-- and their writers keep this. A new row names the organization as its own
-- provider organization, which the table's CHECK allows with no provider.
INSERT INTO organization_settings (organization_id, provider_organization_id, default_permission_mode)
VALUES (sqlc.arg(organization_id), sqlc.arg(organization_id), sqlc.narg(mode))
ON CONFLICT (organization_id) DO UPDATE
SET default_permission_mode = excluded.default_permission_mode,
    updated_at = now();

-- name: GetInstallPermissionMode :one
-- The install's own default; mode is NULL when it has none, and no rows when
-- install_settings has no row.
SELECT default_permission_mode AS mode
FROM install_settings
WHERE singleton;

-- name: SetInstallPermissionMode :exec
-- NULL goes back to inherit (the built-in ask). Writes only the mode column,
-- so the install default provider (the same row) is kept.
INSERT INTO install_settings (singleton, default_permission_mode)
VALUES (true, sqlc.narg(mode))
ON CONFLICT (singleton) DO UPDATE
SET default_permission_mode = excluded.default_permission_mode,
    updated_at = now();

-- name: LockInstallPermissionMode :exec
-- Serialises two changes of the install default, which has no row to lock
-- until the first is written, so each audit row keeps the mode its own change
-- replaced. Held until the transaction ends.
SELECT pg_advisory_xact_lock(hashtext('install_settings.default_permission_mode'));

-- name: GetProjectPermissionMode :one
-- No rows: no default was set, which is ask.
SELECT project_id, mode, previous_mode, set_by, set_at
FROM project_permission_modes
WHERE project_id = sqlc.arg(project_id);

-- name: SetProjectPermissionMode :one
-- As SetSessionPermissionMode, for the project's default; the audit
-- subject is 'project default'. No row means inherit (IMM-2928), so the
-- first write of a row is a change whatever its mode: it is audited as
-- 'inherit -> <mode>' and returned with inserted true (a new row's
-- previous_mode column is only the placeholder 'ask').
WITH up AS (
    INSERT INTO project_permission_modes AS m (project_id, mode, previous_mode, set_by)
    VALUES (sqlc.arg(project_id), sqlc.arg(mode), 'ask', sqlc.arg(set_by))
    ON CONFLICT (project_id) DO UPDATE
    SET previous_mode = m.mode, mode = EXCLUDED.mode, set_by = EXCLUDED.set_by, set_at = now()
    RETURNING mode, previous_mode, (xmax = 0) AS inserted
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(set_by)::text, 'permission_mode', 'set',
           'project default: ' || CASE WHEN up.inserted THEN 'inherit' ELSE up.previous_mode END || ' -> ' || up.mode
    FROM up
    WHERE up.inserted OR up.previous_mode <> up.mode
)
SELECT up.mode, up.previous_mode, up.inserted FROM up;
