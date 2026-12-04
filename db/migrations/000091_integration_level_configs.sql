-- +goose Up

-- IMM-3025 (epic IMM-2989, ADR 0004 section 3.3 amended): per-level
-- integration config. The org level is organization_integrations (config plus
-- one sealed secrets box, unchanged); the global level is deploy config and is
-- never stored. This migration adds the other two.
--
-- Project level: one row per project and organization integration, separate
-- from project_integration_links (a link is a resource, this is settings).
-- secrets_ciphertext is the project-level secret fields as one JSON object
-- sealed as one secretbox, bound to the row id and the column under the
-- project domain string (server/projectintegrationconfig.go). The row goes
-- with its project or its integration.
CREATE TABLE project_integration_configs (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    integration_id uuid NOT NULL,
    config jsonb NOT NULL,
    secrets_ciphertext bytea,
    secrets_version integer DEFAULT 1 NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_integration_configs_pkey PRIMARY KEY (id),
    CONSTRAINT project_integration_configs_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_integration_configs_integration_fkey FOREIGN KEY (integration_id) REFERENCES organization_integrations(id) ON DELETE CASCADE,
    CONSTRAINT project_integration_configs_config_check CHECK ((jsonb_typeof(config) = 'object'::text)),
    CONSTRAINT project_integration_configs_secrets_version_check CHECK ((secrets_version >= 1)),
    CONSTRAINT project_integration_configs_updated_by_check CHECK ((updated_by <> ''::text)),
    CONSTRAINT project_integration_configs_project_integration_key UNIQUE (project_id, integration_id)
);
CREATE INDEX project_integration_configs_integration_idx ON project_integration_configs (integration_id);

-- User level: a person's own settings for the integration live on their
-- connection row (the smaller change: no second table, and the row already
-- goes with the integration and is keyed by user). Public values as JSON, the
-- secret ones as one sealed box bound to the connection id and the column
-- config_secrets under the user domain string. A reconnect leaves both alone.
ALTER TABLE user_integration_connections
    ADD COLUMN config jsonb DEFAULT '{}'::jsonb NOT NULL,
    ADD COLUMN config_secrets_ciphertext bytea,
    ADD CONSTRAINT user_integration_connections_config_check CHECK ((jsonb_typeof(config) = 'object'::text));

-- +goose Down

ALTER TABLE user_integration_connections
    DROP CONSTRAINT user_integration_connections_config_check,
    DROP COLUMN config_secrets_ciphertext,
    DROP COLUMN config;
DROP TABLE project_integration_configs;
