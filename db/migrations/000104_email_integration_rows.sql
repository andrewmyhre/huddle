-- +goose Up

-- IMM-3006 (epic IMM-2991, ADR 0004 sections 3.3 and 7A): the email backend
-- moves into organization_integrations (kind email), and the built-in MCP
-- server names are reserved at the database as well as in the API.
--
-- No email data is carried across. The old table sealed each secret as its
-- own box bound to the organization id and column; an integration row seals
-- all its secrets as one box bound to its own row id, and only the running
-- application holds the credentials key that could convert one into the other.
-- The owner decided (2026-12-04) that an organization re-enters its email
-- settings once instead. docs/email.md says so.
--
-- Step 1 refuses the migration when any MCP server already uses a reserved
-- built-in name, and names every offender. It renames nothing: a rename would
-- change the tool names (mcp__<name>__<tool>) that permission rules and
-- tool selections refer to. Rename or remove the server first, then migrate.
-- +goose StatementBegin
DO $$
DECLARE
    clashes text;
BEGIN
    SELECT string_agg(
               CASE
                   WHEN s.project_id IS NOT NULL THEN format('project %L (organization %L): server %L', p.name, po.name, s.name)
                   WHEN s.organization_id IS NOT NULL THEN format('organization %L: server %L', o.name, s.name)
                   WHEN s.owner_user_id IS NOT NULL THEN format('personal servers of user %L: server %L', s.owner_user_id, s.name)
                   ELSE format('install tier: server %L', s.name)
               END, '; ' ORDER BY s.name, s.id)
      INTO clashes
      FROM project_mcp_servers s
      LEFT JOIN projects p ON p.id = s.project_id
      LEFT JOIN organizations po ON po.id = p.organization_id
      LEFT JOIN organizations o ON o.id = s.organization_id
     WHERE s.name IN ('huddle', 'huddle_mail', 'huddle_goal', 'huddle_github', 'huddle_slack', 'huddle_google');
    IF clashes IS NOT NULL THEN
        RAISE EXCEPTION 'cannot reserve the built-in MCP server names: %. Rename or remove these servers, then migrate again. Nothing was changed.', clashes;
    END IF;
END
$$;
-- +goose StatementEnd

-- Step 2: the same names are refused by the table. The earlier check named
-- only huddle.
ALTER TABLE project_mcp_servers DROP CONSTRAINT IF EXISTS project_mcp_servers_name_check;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_name_check
    CHECK (((name ~ '^[a-z]([a-z0-9]|_[a-z0-9])*$') AND (char_length(name) <= 20)
        AND (name <> ALL (ARRAY['huddle'::text, 'huddle_mail'::text, 'huddle_goal'::text, 'huddle_github'::text, 'huddle_slack'::text, 'huddle_google'::text]))));

-- Step 3: the old table goes. IF EXISTS keeps a re-run harmless.
DROP TABLE IF EXISTS organization_email_backends;

-- +goose Down

-- Recreates the empty old table and the old name check. The email rows in
-- organization_integrations stay: the code before this migration never reads
-- them, and the code after it does. Settings entered since the Up have to be
-- entered again on the older code (docs/email.md, "Rollback").
ALTER TABLE project_mcp_servers DROP CONSTRAINT IF EXISTS project_mcp_servers_name_check;
ALTER TABLE project_mcp_servers ADD CONSTRAINT project_mcp_servers_name_check
    CHECK (((name ~ '^[a-z]([a-z0-9]|_[a-z0-9])*$') AND (char_length(name) <= 20) AND (name <> 'huddle'::text)));

CREATE TABLE IF NOT EXISTS organization_email_backends (
    organization_id uuid NOT NULL,
    kind text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    sender_address text NOT NULL,
    sender_domain text DEFAULT ''::text NOT NULL,
    address_template text DEFAULT ''::text NOT NULL,
    ses_region text,
    ses_access_key_id text,
    ses_secret_ciphertext bytea,
    smtp_host text,
    smtp_port integer,
    smtp_tls text,
    smtp_username text,
    smtp_password_ciphertext bytea,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT organization_email_backends_pkey PRIMARY KEY (organization_id),
    CONSTRAINT organization_email_backends_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT organization_email_backends_kind_check CHECK ((kind = ANY (ARRAY['ses'::text, 'smtp'::text]))),
    CONSTRAINT organization_email_backends_sender_check CHECK (((char_length(sender_address) >= 3) AND (char_length(sender_address) <= 254))),
    CONSTRAINT organization_email_backends_domain_check CHECK ((char_length(sender_domain) <= 253)),
    CONSTRAINT organization_email_backends_template_check CHECK ((char_length(address_template) <= 64)),
    CONSTRAINT organization_email_backends_template_domain_check CHECK (((sender_domain <> ''::text) OR (address_template = ''::text))),
    CONSTRAINT organization_email_backends_updated_by_check CHECK ((updated_by <> ''::text)),
    CONSTRAINT organization_email_backends_ses_check CHECK ((
        (kind = 'ses' AND ses_region IS NOT NULL AND ses_access_key_id IS NOT NULL AND ses_secret_ciphertext IS NOT NULL
            AND smtp_host IS NULL AND smtp_port IS NULL AND smtp_tls IS NULL AND smtp_username IS NULL AND smtp_password_ciphertext IS NULL)
        OR (kind = 'smtp' AND smtp_host IS NOT NULL AND smtp_port IS NOT NULL AND smtp_tls IS NOT NULL
            AND ses_region IS NULL AND ses_access_key_id IS NULL AND ses_secret_ciphertext IS NULL)
    )),
    CONSTRAINT organization_email_backends_smtp_port_check CHECK (((smtp_port IS NULL) OR ((smtp_port >= 1) AND (smtp_port <= 65535)))),
    CONSTRAINT organization_email_backends_smtp_tls_check CHECK (((smtp_tls IS NULL) OR (smtp_tls = ANY (ARRAY['starttls'::text, 'implicit'::text])))),
    CONSTRAINT organization_email_backends_smtp_auth_check CHECK (((smtp_username IS NULL) = (smtp_password_ciphertext IS NULL)))
);
