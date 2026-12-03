-- +goose Up

-- IMM-2028 (epic IMM-1997): workflows, the first vertical of the Workflows
-- epic. A workflow belongs to one organization: docs/roles.md scopes the
-- Workflow Manager role to an organization (IMM-2254), because a global one
-- would read every organization's workflows, so the plan's "globally-scoped"
-- is the organization here. A project runs the organization's workflows
-- (a later issue).
--
-- This table holds only what a workflow IS: a name and a description. The
-- steps (IMM-2029) and the links between them (IMM-2030) come as their own
-- tables, keyed to workflow_id, so nothing here changes when they land. No
-- trigger column yet: the plan names cron, hook and alert triggers but no
-- issue has defined one.
--
-- Names are human text ("Issue flow"), not slugs, so they may hold spaces and
-- capitals. They are unique within the organization ignoring case, so two
-- workflows cannot differ only by it.
CREATE TABLE workflows (
    id uuid NOT NULL,
    organization_id uuid NOT NULL,
    name text NOT NULL,
    description text NOT NULL DEFAULT '',
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT workflows_pkey PRIMARY KEY (id),
    CONSTRAINT workflows_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT workflows_name_check CHECK (name = btrim(name) AND char_length(name) BETWEEN 1 AND 100),
    CONSTRAINT workflows_description_check CHECK (char_length(description) <= 2000),
    CONSTRAINT workflows_created_by_check CHECK (created_by <> ''),
    CONSTRAINT workflows_updated_by_check CHECK (updated_by <> '')
);

CREATE UNIQUE INDEX workflows_organization_name ON workflows (organization_id, lower(name));

-- +goose Down

DROP TABLE workflows;
