-- +goose Up

-- The baseline of huddle-go's own schema: the squash of the former
-- migrations 000001 to 000033 (IMM-2281, ADR D2 in
-- docs/adr/0001-move-onto-go-web-base.md). It is the schema as 000033 left
-- it, minus casbin_rule, which core's own migration creates in core's own
-- ledger (goose_db_version). This file runs in the app's ledger
-- (goose_app_version, db.AppMigration), so its version 1 does not collide
-- with core's version 1.
--
-- No migration inserted a row that survives to 000033 (000015 seeded the
-- default organization and 000031 deleted it again), so a fresh database
-- is schema only. New migrations number on from 000002.
--
-- Generated from the old schema with pg_dump --schema-only and proven equal
-- by the schema-dump diff in the pull request that introduced it.

CREATE TABLE conversation_attachments (
    id uuid NOT NULL,
    conversation_id uuid NOT NULL,
    media_type text NOT NULL,
    data bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE conversation_events (
    conversation_id uuid NOT NULL,
    seq bigint NOT NULL,
    received_at timestamp with time zone NOT NULL,
    kind text NOT NULL,
    event jsonb NOT NULL
);

CREATE TABLE conversation_messages (
    conversation_id uuid NOT NULL,
    n integer NOT NULL,
    prompt_id text NOT NULL,
    prompt text NOT NULL,
    sent_at timestamp with time zone NOT NULL,
    turn_id text DEFAULT ''::text NOT NULL,
    completed_at timestamp with time zone,
    success boolean,
    created_by text DEFAULT ''::text NOT NULL,
    output_schema jsonb,
    structured_output jsonb,
    error text DEFAULT ''::text NOT NULL,
    failure text DEFAULT ''::text NOT NULL,
    reply text DEFAULT ''::text NOT NULL,
    consumed_at timestamp with time zone,
    queued boolean DEFAULT false NOT NULL,
    temperature double precision,
    fresh boolean DEFAULT false NOT NULL,
    attachments jsonb,
    idempotency_key text,
    request_hash bytea,
    CONSTRAINT conversation_messages_failure_check CHECK ((failure = ANY (ARRAY[''::text, 'structured_output_retries'::text, 'structured_output_invalid'::text, 'unattended_tool'::text, 'stopped'::text, 'interrupted'::text]))),
    CONSTRAINT conversation_messages_idempotency_key_check CHECK ((idempotency_key ~ '^[!-~]{1,255}$'::text)),
    CONSTRAINT conversation_messages_idempotency_key_hash CHECK (((idempotency_key IS NULL) = (request_hash IS NULL))),
    CONSTRAINT conversation_messages_n_check CHECK ((n >= 1)),
    CONSTRAINT conversation_messages_output_schema_check CHECK (((output_schema IS NULL) OR (jsonb_typeof(output_schema) = 'object'::text))),
    CONSTRAINT conversation_messages_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT conversation_messages_temperature_check CHECK (((temperature IS NULL) OR ((temperature >= (0)::double precision) AND (temperature <= (2)::double precision))))
);

CREATE TABLE conversations (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    created_by text NOT NULL,
    title text DEFAULT ''::text NOT NULL,
    harness_kind text NOT NULL,
    provider_id uuid,
    provider_name text NOT NULL,
    model text NOT NULL,
    status text NOT NULL,
    summary jsonb,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    generation bigint DEFAULT 1 NOT NULL,
    single_reply boolean DEFAULT false NOT NULL,
    unattended boolean DEFAULT false NOT NULL,
    idempotency_key text,
    request_hash bytea,
    CONSTRAINT conversations_generation_check CHECK ((generation >= 1)),
    CONSTRAINT conversations_idempotency_key_check CHECK ((idempotency_key ~ '^[!-~]{1,255}$'::text)),
    CONSTRAINT conversations_idempotency_key_hash CHECK (((idempotency_key IS NULL) = (request_hash IS NULL))),
    CONSTRAINT conversations_request_hash_check CHECK ((octet_length(request_hash) = 32)),
    CONSTRAINT conversations_status_check CHECK ((status = ANY (ARRAY['running'::text, 'idle'::text, 'failed'::text, 'interrupted'::text, 'stopped'::text])))
);

CREATE TABLE instance_bootstrap (
    id boolean DEFAULT true NOT NULL,
    admin_claimed_at timestamp with time zone DEFAULT now() NOT NULL,
    admin_subject text NOT NULL,
    CONSTRAINT instance_bootstrap_id_check CHECK (id)
);

CREATE TABLE lab_run_events (
    run_id uuid NOT NULL,
    seq bigint NOT NULL,
    received_at timestamp with time zone NOT NULL,
    kind text NOT NULL,
    event jsonb NOT NULL
);

CREATE TABLE lab_run_prompts (
    run_id uuid NOT NULL,
    n integer NOT NULL,
    prompt_id text NOT NULL,
    prompt text NOT NULL,
    sent_at timestamp with time zone NOT NULL,
    turn_id text DEFAULT ''::text NOT NULL,
    completed_at timestamp with time zone,
    success boolean,
    CONSTRAINT lab_run_prompts_n_check CHECK ((n >= 1))
);

CREATE TABLE lab_runs (
    id uuid NOT NULL,
    comparison_id uuid NOT NULL,
    created_by text NOT NULL,
    harness_kind text NOT NULL,
    provider_id uuid,
    provider_name text NOT NULL,
    model text NOT NULL,
    prompt text NOT NULL,
    status text DEFAULT 'running'::text NOT NULL,
    summary jsonb,
    started_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    max_tool_calls_per_turn integer DEFAULT 50 NOT NULL,
    max_turns integer DEFAULT 20 NOT NULL,
    max_provider_errors integer DEFAULT 5 NOT NULL,
    organization_id uuid NOT NULL,
    CONSTRAINT lab_runs_max_provider_errors_check CHECK (((max_provider_errors >= 1) AND (max_provider_errors <= 50))),
    CONSTRAINT lab_runs_max_tool_calls_per_turn_check CHECK (((max_tool_calls_per_turn >= 1) AND (max_tool_calls_per_turn <= 200))),
    CONSTRAINT lab_runs_max_turns_check CHECK ((max_turns >= 1)),
    CONSTRAINT lab_runs_status_check CHECK ((status = ANY (ARRAY['running'::text, 'succeeded'::text, 'failed'::text, 'interrupted'::text, 'stopped'::text])))
);

CREATE TABLE organization_invitations (
    id uuid NOT NULL,
    organization_id uuid NOT NULL,
    project_id uuid,
    email text NOT NULL,
    role text NOT NULL,
    invited_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT organization_invitations_check CHECK ((expires_at > created_at)),
    CONSTRAINT organization_invitations_email_check CHECK (((email = lower(btrim(email))) AND (email ~~ '_%@_%'::text) AND (length(email) <= 254))),
    CONSTRAINT organization_invitations_invited_by_check CHECK ((invited_by <> ''::text)),
    CONSTRAINT organization_invitations_role_check CHECK ((role <> ''::text))
);

CREATE TABLE organizations (
    id uuid NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT organizations_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT organizations_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 100))),
    CONSTRAINT organizations_slug_check CHECK ((slug ~ '^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$'::text)),
    CONSTRAINT organizations_slug_not_global CHECK ((slug <> 'global'::text))
);

CREATE TABLE project_providers (
    project_id uuid NOT NULL,
    provider_id uuid NOT NULL,
    models jsonb,
    organization_id uuid NOT NULL,
    CONSTRAINT project_providers_models_check CHECK (((models IS NULL) OR ((jsonb_typeof(models) = 'array'::text) AND (jsonb_array_length(models) > 0))))
);

CREATE TABLE project_tokens (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    name text NOT NULL,
    secret_sha256 bytea NOT NULL,
    role text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    CONSTRAINT project_tokens_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT project_tokens_name_check CHECK ((name ~ '^[a-z0-9]([a-z0-9._-]{0,62}[a-z0-9])?$'::text)),
    CONSTRAINT project_tokens_role_check CHECK ((role = ANY (ARRAY['Agent Client'::text, 'Project Agent Client'::text]))),
    CONSTRAINT project_tokens_secret_sha256_check CHECK ((octet_length(secret_sha256) = 32))
);

CREATE TABLE projects (
    id uuid NOT NULL,
    slug text NOT NULL,
    name text NOT NULL,
    created_by text NOT NULL,
    restrict_providers boolean NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    default_provider_id uuid,
    default_model text,
    organization_id uuid NOT NULL,
    CONSTRAINT projects_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT projects_default_model_check CHECK (((default_model IS NULL) OR ((char_length(default_model) >= 1) AND (char_length(default_model) <= 200)))),
    CONSTRAINT projects_default_model_with_provider CHECK (((default_provider_id IS NULL) OR (default_model IS NOT NULL))),
    CONSTRAINT projects_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 100))),
    CONSTRAINT projects_slug_check CHECK ((slug ~ '^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$'::text))
);

CREATE TABLE providers (
    id uuid NOT NULL,
    name text NOT NULL,
    kind text NOT NULL,
    base_url text NOT NULL,
    credential_ciphertext bytea,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    concurrency_limit integer,
    allowed_models jsonb,
    run_cap_seconds integer,
    inline_attachments boolean DEFAULT false NOT NULL,
    organization_id uuid NOT NULL,
    CONSTRAINT providers_concurrency_limit_check CHECK ((concurrency_limit > 0)),
    CONSTRAINT providers_kind_check CHECK ((kind = ANY (ARRAY['anthropic_api_key'::text, 'openai_compatible'::text, 'litellm'::text, 'ollama'::text, 'deepseek'::text]))),
    CONSTRAINT providers_run_cap_seconds_check CHECK ((run_cap_seconds >= 60))
);

CREATE TABLE user_settings (
    user_id text NOT NULL,
    show_messages boolean DEFAULT true NOT NULL,
    show_thoughts boolean DEFAULT true NOT NULL,
    show_tool_uses boolean DEFAULT true NOT NULL,
    show_hooks boolean DEFAULT true NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT user_settings_user_id_check CHECK ((user_id <> ''::text))
);

CREATE TABLE users (
    subject text NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    email text DEFAULT ''::text NOT NULL,
    picture text DEFAULT ''::text NOT NULL,
    first_seen timestamp with time zone DEFAULT now() NOT NULL,
    last_seen timestamp with time zone DEFAULT now() NOT NULL,
    blocked_at timestamp with time zone,
    blocked_by text,
    CONSTRAINT users_blocked_pair CHECK ((((blocked_at IS NULL) = (blocked_by IS NULL)) AND ((blocked_by IS NULL) OR (blocked_by <> ''::text)))),
    CONSTRAINT users_subject_check CHECK (((subject <> ''::text) AND (subject !~~ 'token:%'::text)))
);

ALTER TABLE conversation_attachments
    ADD CONSTRAINT conversation_attachments_pkey PRIMARY KEY (id);

ALTER TABLE conversation_events
    ADD CONSTRAINT conversation_events_pkey PRIMARY KEY (conversation_id, seq);

ALTER TABLE conversation_messages
    ADD CONSTRAINT conversation_messages_pkey PRIMARY KEY (conversation_id, n);

ALTER TABLE conversations
    ADD CONSTRAINT conversations_pkey PRIMARY KEY (id);

ALTER TABLE instance_bootstrap
    ADD CONSTRAINT instance_bootstrap_pkey PRIMARY KEY (id);

ALTER TABLE lab_run_events
    ADD CONSTRAINT lab_run_events_pkey PRIMARY KEY (run_id, seq);

ALTER TABLE lab_run_prompts
    ADD CONSTRAINT lab_run_prompts_pkey PRIMARY KEY (run_id, n);

ALTER TABLE lab_runs
    ADD CONSTRAINT lab_runs_pkey PRIMARY KEY (id);

ALTER TABLE organization_invitations
    ADD CONSTRAINT organization_invitations_pkey PRIMARY KEY (id);

ALTER TABLE organizations
    ADD CONSTRAINT organizations_pkey PRIMARY KEY (id);

ALTER TABLE organizations
    ADD CONSTRAINT organizations_slug_key UNIQUE (slug);

ALTER TABLE project_providers
    ADD CONSTRAINT project_providers_pkey PRIMARY KEY (project_id, provider_id);

ALTER TABLE project_tokens
    ADD CONSTRAINT project_tokens_pkey PRIMARY KEY (id);

ALTER TABLE project_tokens
    ADD CONSTRAINT project_tokens_project_id_name_key UNIQUE (project_id, name);

ALTER TABLE project_tokens
    ADD CONSTRAINT project_tokens_secret_sha256_key UNIQUE (secret_sha256);

ALTER TABLE projects
    ADD CONSTRAINT projects_id_organization_id_key UNIQUE (id, organization_id);

ALTER TABLE projects
    ADD CONSTRAINT projects_organization_id_slug_key UNIQUE (organization_id, slug);

ALTER TABLE projects
    ADD CONSTRAINT projects_pkey PRIMARY KEY (id);

ALTER TABLE providers
    ADD CONSTRAINT providers_id_organization_id_key UNIQUE (id, organization_id);

ALTER TABLE providers
    ADD CONSTRAINT providers_organization_id_name_key UNIQUE (organization_id, name);

ALTER TABLE providers
    ADD CONSTRAINT providers_pkey PRIMARY KEY (id);

ALTER TABLE user_settings
    ADD CONSTRAINT user_settings_pkey PRIMARY KEY (user_id);

ALTER TABLE users
    ADD CONSTRAINT users_pkey PRIMARY KEY (subject);

CREATE INDEX conversation_attachments_conversation_id ON conversation_attachments USING btree (conversation_id);

CREATE UNIQUE INDEX conversation_messages_idempotency_key ON conversation_messages USING btree (conversation_id, idempotency_key) WHERE (idempotency_key IS NOT NULL);

CREATE UNIQUE INDEX conversations_idempotency_key ON conversations USING btree (project_id, created_by, idempotency_key) WHERE (idempotency_key IS NOT NULL);

CREATE INDEX conversations_project_id_updated_at ON conversations USING btree (project_id, updated_at DESC);

CREATE INDEX lab_runs_comparison_id ON lab_runs USING btree (comparison_id);

CREATE INDEX lab_runs_organization_id ON lab_runs USING btree (organization_id);

CREATE INDEX lab_runs_started_at ON lab_runs USING btree (started_at DESC);

CREATE INDEX organization_invitations_email_idx ON organization_invitations USING btree (email);

CREATE UNIQUE INDEX organization_invitations_pending_key ON organization_invitations USING btree (organization_id, COALESCE(project_id, '00000000-0000-0000-0000-000000000000'::uuid), email, role);

CREATE INDEX project_providers_provider_id ON project_providers USING btree (provider_id);

CREATE INDEX projects_default_provider_id ON projects USING btree (default_provider_id);

CREATE INDEX users_blocked_idx ON users USING btree (subject) WHERE (blocked_at IS NOT NULL);

ALTER TABLE conversation_attachments
    ADD CONSTRAINT conversation_attachments_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE;

ALTER TABLE conversation_events
    ADD CONSTRAINT conversation_events_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE;

ALTER TABLE conversation_messages
    ADD CONSTRAINT conversation_messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES conversations(id) ON DELETE CASCADE;

ALTER TABLE conversations
    ADD CONSTRAINT conversations_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE conversations
    ADD CONSTRAINT conversations_provider_id_fkey FOREIGN KEY (provider_id) REFERENCES providers(id) ON DELETE SET NULL;

ALTER TABLE lab_run_events
    ADD CONSTRAINT lab_run_events_run_id_fkey FOREIGN KEY (run_id) REFERENCES lab_runs(id) ON DELETE CASCADE;

ALTER TABLE lab_run_prompts
    ADD CONSTRAINT lab_run_prompts_run_id_fkey FOREIGN KEY (run_id) REFERENCES lab_runs(id) ON DELETE CASCADE;

ALTER TABLE lab_runs
    ADD CONSTRAINT lab_runs_organization_id_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE;

ALTER TABLE lab_runs
    ADD CONSTRAINT lab_runs_provider_id_fkey FOREIGN KEY (provider_id) REFERENCES providers(id) ON DELETE SET NULL;

ALTER TABLE organization_invitations
    ADD CONSTRAINT organization_invitations_organization_id_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE;

ALTER TABLE organization_invitations
    ADD CONSTRAINT organization_invitations_project_id_organization_id_fkey FOREIGN KEY (project_id, organization_id) REFERENCES projects(id, organization_id) ON DELETE CASCADE;

ALTER TABLE project_providers
    ADD CONSTRAINT project_providers_project_org_fkey FOREIGN KEY (project_id, organization_id) REFERENCES projects(id, organization_id) ON DELETE CASCADE;

ALTER TABLE project_providers
    ADD CONSTRAINT project_providers_provider_org_fkey FOREIGN KEY (provider_id, organization_id) REFERENCES providers(id, organization_id) ON DELETE CASCADE;

ALTER TABLE project_tokens
    ADD CONSTRAINT project_tokens_project_id_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE;

ALTER TABLE projects
    ADD CONSTRAINT projects_default_provider_org_fkey FOREIGN KEY (default_provider_id, organization_id) REFERENCES providers(id, organization_id) ON DELETE SET NULL (default_provider_id);

ALTER TABLE projects
    ADD CONSTRAINT projects_organization_id_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE RESTRICT;

ALTER TABLE providers
    ADD CONSTRAINT providers_organization_id_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE;


-- +goose Down

DROP TABLE conversation_attachments;
DROP TABLE conversation_events;
DROP TABLE conversation_messages;
DROP TABLE conversations;
DROP TABLE lab_run_events;
DROP TABLE lab_run_prompts;
DROP TABLE lab_runs;
DROP TABLE organization_invitations;
DROP TABLE project_providers;
DROP TABLE project_tokens;
DROP TABLE projects;
DROP TABLE providers;
DROP TABLE organizations;
DROP TABLE instance_bootstrap;
DROP TABLE user_settings;
DROP TABLE users;
