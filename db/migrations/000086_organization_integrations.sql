-- +goose Up

-- IMM-2994 (epic IMM-2989, ADR 0004): the storage under the Integration
-- framework. One row per organization and integration kind; the kinds are
-- compiled in, so a new integration is a migration that widens the check.
--
-- config holds the public fields only. secrets_ciphertext is the integration's
-- secret fields as one JSON object sealed as one secretbox, bound to the row id
-- and the column (sealing is IMM-2995; this migration only holds the bytes).
-- secrets_version says which sealing scheme the box uses.
CREATE TABLE organization_integrations (
    id uuid NOT NULL,
    organization_id uuid NOT NULL,
    kind text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    config jsonb NOT NULL,
    secrets_ciphertext bytea,
    secrets_version integer DEFAULT 1 NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT organization_integrations_pkey PRIMARY KEY (id),
    CONSTRAINT organization_integrations_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT organization_integrations_kind_check CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text]))),
    CONSTRAINT organization_integrations_config_check CHECK ((jsonb_typeof(config) = 'object'::text)),
    CONSTRAINT organization_integrations_secrets_version_check CHECK ((secrets_version >= 1)),
    CONSTRAINT organization_integrations_updated_by_check CHECK ((updated_by <> ''::text)),
    CONSTRAINT organization_integrations_org_kind_key UNIQUE (organization_id, kind)
);

-- Inbound routing must be unambiguous: one GitHub App installation and one
-- Slack team belong to at most one organization. A second organization that
-- claims a bound installation or team violates these and gets a 409.
CREATE UNIQUE INDEX organization_integrations_github_installation_key
    ON organization_integrations ((config->>'installation_id'))
    WHERE kind = 'github';
CREATE UNIQUE INDEX organization_integrations_slack_team_key
    ON organization_integrations ((config->>'team_id'))
    WHERE kind = 'slack';

-- The resources a project associates with an organization integration (a
-- repository, a channel). The row goes with its project or its integration.
CREATE TABLE project_integration_links (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    integration_id uuid NOT NULL,
    resource_kind text NOT NULL,
    resource_id text NOT NULL,
    resource_label text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_integration_links_pkey PRIMARY KEY (id),
    CONSTRAINT project_integration_links_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_integration_links_integration_fkey FOREIGN KEY (integration_id) REFERENCES organization_integrations(id) ON DELETE CASCADE,
    CONSTRAINT project_integration_links_resource_kind_check CHECK ((resource_kind <> ''::text)),
    CONSTRAINT project_integration_links_resource_id_check CHECK ((resource_id <> ''::text)),
    CONSTRAINT project_integration_links_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT project_integration_links_resource_key UNIQUE (project_id, integration_id, resource_kind, resource_id)
);
CREATE INDEX project_integration_links_integration_idx ON project_integration_links (integration_id);

-- Every write to an integration is audited with the organization's other
-- settings as kind integration.
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text, 'profile'::text, 'permission_mode'::text, 'integration'::text])));

-- +goose Down

DELETE FROM organization_audit_events WHERE kind = 'integration';
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text, 'mcp_server'::text, 'token'::text, 'project'::text, 'skill'::text, 'permission_rule'::text, 'profile'::text, 'permission_mode'::text])));
DROP TABLE project_integration_links;
DROP TABLE organization_integrations;
