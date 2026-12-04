-- +goose Up

-- IMM-3040 (epic IMM-2989, ADR 0004): the install tier of an integration's
-- config. A kind that lists the global level was configured only from the
-- environment (IMM-3025); the Admin can now set it from the UI. One row per
-- kind: the public JSON values, and the secret values as one secretbox sealed
-- under the install-integration AAD domain bound to the kind and the column,
-- so a box moved to another kind does not open. The environment still wins:
-- while it supplies a kind's config, this row is ignored and the UI refuses
-- an edit.
CREATE TABLE install_integrations (
    kind text NOT NULL,
    config jsonb DEFAULT '{}'::jsonb NOT NULL,
    secrets_ciphertext bytea,
    secrets_version integer DEFAULT 1 NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT install_integrations_pkey PRIMARY KEY (kind),
    CONSTRAINT install_integrations_kind_check CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text, 'volumes'::text]))),
    CONSTRAINT install_integrations_config_check CHECK ((jsonb_typeof(config) = 'object'::text)),
    CONSTRAINT install_integrations_updated_by_check CHECK ((updated_by <> ''::text))
);

-- The one-time state of a GitHub App manifest flow (the Admin's "Create
-- GitHub App"). Only the SHA-256 is stored, bound to the Admin who started it
-- and an expiry, consumed in one UPDATE as integration_install_states are.
CREATE TABLE integration_manifest_states (
    state_hash bytea NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    -- The Admin confirmed replacing the App already stored (its installations stop working).
    replace_confirmed boolean DEFAULT false NOT NULL,
    CONSTRAINT integration_manifest_states_pkey PRIMARY KEY (state_hash),
    CONSTRAINT integration_manifest_states_hash_check CHECK ((octet_length(state_hash) = 32)),
    CONSTRAINT integration_manifest_states_user_check CHECK ((user_id <> ''::text)),
    CONSTRAINT integration_manifest_states_kind_check CHECK ((kind = 'github'::text))
);
CREATE INDEX integration_manifest_states_expires_idx ON integration_manifest_states (expires_at);

ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text, 'permission_mode'::text, 'directory'::text, 'integration'::text])));

-- +goose Down

DELETE FROM instance_audit_events WHERE kind = 'integration';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text, 'profile'::text, 'permission_mode'::text, 'directory'::text])));
DROP TABLE integration_manifest_states;
DROP TABLE install_integrations;
