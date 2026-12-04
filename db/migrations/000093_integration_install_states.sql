-- +goose Up

-- IMM-2981 (epic IMM-2990, ADR 0004 section 8.1): the one-time state of an
-- App install. An organization admin who starts "Install on GitHub" gets a
-- random token; only its SHA-256 is stored here, bound to the organization and
-- the user. The provider's setup callback hands the token back, and the server
-- consumes the row in one UPDATE (used_at is null, not expired, same user), so
-- a state works once, for the person it was issued to, for a few minutes. It is
-- a nonce, not a signed value: a forged or guessed token has no row. It ties
-- the callback to the admin and the organization; what binds the installation
-- id to that admin is checked separately, against the installations the
-- admin's own GitHub token lists. The table holds no secret: a leaked row
-- cannot be turned back into a token.
CREATE TABLE integration_install_states (
    state_hash bytea NOT NULL,
    organization_id uuid NOT NULL,
    user_id text NOT NULL,
    kind text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    CONSTRAINT integration_install_states_pkey PRIMARY KEY (state_hash),
    CONSTRAINT integration_install_states_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT integration_install_states_hash_check CHECK ((octet_length(state_hash) = 32)),
    CONSTRAINT integration_install_states_user_check CHECK ((user_id <> ''::text)),
    CONSTRAINT integration_install_states_kind_check CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text])))
);
CREATE INDEX integration_install_states_expires_idx ON integration_install_states (expires_at);

-- +goose Down

DROP TABLE integration_install_states;
