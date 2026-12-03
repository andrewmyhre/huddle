-- +goose Up

-- IMM-2749 (plan item 4g3 of docs/personal-organization.md): the
-- allow_personal_mcp switches. A personal MCP server attaches to a launch only
-- when both the organization and the project allow it, so the narrower wins.
--
-- A row is an explicit choice; NO row means the default of the organization's
-- kind: off in a team organization and its projects, on in a personal
-- organization and its projects. Keeping the default out of the table means a
-- personal organization needs no backfill, and a switch never has to be
-- rewritten if a default changes.
--
-- Both are side tables keyed by the organization or the project, the same
-- shape as organization_settings (IMM-2730) and install_settings, rather than
-- columns: every organizations and projects query returns the full column
-- list, so a column would change the row type of each of them and of every
-- caller, for a value only the launch and two routes read. Deleting the
-- organization or the project deletes its row.
CREATE TABLE organization_mcp_settings (
    organization_id uuid PRIMARY KEY REFERENCES organizations(id) ON DELETE CASCADE,
    allow_personal_mcp boolean NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT organization_mcp_settings_updated_by_check CHECK (updated_by <> '')
);

CREATE TABLE project_mcp_settings (
    project_id uuid PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
    allow_personal_mcp boolean NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT project_mcp_settings_updated_by_check CHECK (updated_by <> '')
);

-- +goose Down

DROP TABLE project_mcp_settings;
DROP TABLE organization_mcp_settings;
