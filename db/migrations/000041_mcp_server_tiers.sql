-- +goose Up

-- IMM-2741 (plan item 4a of docs/personal-organization.md, epic IMM-2724): a
-- server definition has a tier. project_mcp_servers keeps its name to avoid
-- churn and gains organization_id and owner_user_id; project_id becomes
-- nullable. At most one of the three is set:
--
--   project_id set      project tier (every row that exists today)
--   organization_id set organization tier
--   owner_user_id set   personal tier: the owner's own account
--   none set            install tier, registered by the Admin
--
-- The connection does not change: project_mcp_oauth is keyed by server_id and
-- there is one row per server at every tier, shared by everyone who can use
-- the server, except at the personal tier where the one owner is the one
-- user. Nothing is keyed by user.
--
-- A personal server's name carries the my_ prefix (so its tools are
-- mcp__my_<name>__, and my_monarch is itself a valid name). The table
-- enforces that half. The other half, that no other tier takes a my_ name,
-- is the API's (validateMCPServerName): a CHECK would also refuse the update
-- of any existing server that was already named my_..., and the proxy
-- updates a server's status on its own.
ALTER TABLE project_mcp_servers ALTER COLUMN project_id DROP NOT NULL;
ALTER TABLE project_mcp_servers ADD COLUMN organization_id uuid;
ALTER TABLE project_mcp_servers ADD COLUMN owner_user_id text;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_organization_fkey
    FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_owner_fkey
    FOREIGN KEY (owner_user_id) REFERENCES users(subject) ON DELETE CASCADE;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_tier_check
    CHECK (num_nonnulls(project_id, organization_id, owner_user_id) <= 1);
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_personal_name_check
    CHECK (owner_user_id IS NULL OR name LIKE 'my\_%');

-- Names are unique per tier. The existing (project_id, name) key stays for
-- the project tier (a NULL project_id never collides in it); the other three
-- tiers get a partial unique index each.
CREATE UNIQUE INDEX project_mcp_servers_organization_name ON project_mcp_servers (organization_id, name)
    WHERE organization_id IS NOT NULL;
CREATE UNIQUE INDEX project_mcp_servers_owner_name ON project_mcp_servers (owner_user_id, name)
    WHERE owner_user_id IS NOT NULL;
CREATE UNIQUE INDEX project_mcp_servers_install_name ON project_mcp_servers (name)
    WHERE project_id IS NULL AND organization_id IS NULL AND owner_user_id IS NULL;

-- A project's way to say no to a server it inherits: enabled = false hides
-- the organization or install server from that project's sessions. There is
-- no row for a server a project has not touched. The server must be one the
-- project can inherit: an install server, or one of the project's own
-- organization. A project's own server has its own enabled flag, and a
-- personal server is not inherited by anyone.
CREATE TABLE project_mcp_overrides (
    project_id uuid NOT NULL,
    server_id uuid NOT NULL,
    enabled boolean NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_mcp_overrides_pkey PRIMARY KEY (project_id, server_id),
    CONSTRAINT project_mcp_overrides_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_mcp_overrides_server_fkey FOREIGN KEY (server_id) REFERENCES project_mcp_servers(id) ON DELETE CASCADE,
    CONSTRAINT project_mcp_overrides_created_by_check CHECK ((created_by <> ''::text))
);

-- +goose StatementBegin
CREATE FUNCTION project_mcp_overrides_inherited() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    s project_mcp_servers%ROWTYPE;
    org uuid;
BEGIN
    SELECT * INTO s FROM project_mcp_servers WHERE id = NEW.server_id;
    SELECT organization_id INTO org FROM projects WHERE id = NEW.project_id;
    IF s.project_id IS NOT NULL OR s.owner_user_id IS NOT NULL
       OR (s.organization_id IS NOT NULL AND s.organization_id IS DISTINCT FROM org) THEN
        RAISE EXCEPTION 'project_mcp_overrides: server % is not inherited by project %', NEW.server_id, NEW.project_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'project_mcp_overrides_inherited';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER project_mcp_overrides_inherited
    BEFORE INSERT OR UPDATE OF project_id, server_id ON project_mcp_overrides
    FOR EACH ROW EXECUTE FUNCTION project_mcp_overrides_inherited();

-- +goose Down

-- Down deletes the organization, install and personal rows, and their OAuth
-- rows go with them.
DROP TRIGGER project_mcp_overrides_inherited ON project_mcp_overrides;
DROP FUNCTION project_mcp_overrides_inherited();
DROP TABLE project_mcp_overrides;
DROP INDEX project_mcp_servers_install_name;
DROP INDEX project_mcp_servers_owner_name;
DROP INDEX project_mcp_servers_organization_name;
-- Only project rows can go back into the old shape; the other tiers (and
-- their OAuth rows, by cascade) have no place in it.
DELETE FROM project_mcp_servers WHERE project_id IS NULL;
ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_personal_name_check;
ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_tier_check;
ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_owner_fkey;
ALTER TABLE project_mcp_servers DROP CONSTRAINT project_mcp_servers_organization_fkey;
ALTER TABLE project_mcp_servers DROP COLUMN owner_user_id;
ALTER TABLE project_mcp_servers DROP COLUMN organization_id;
ALTER TABLE project_mcp_servers ALTER COLUMN project_id SET NOT NULL;
