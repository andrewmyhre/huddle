-- +goose Up

-- IMM-2753 (epic IMM-2752): an organization's email backend, the one its
-- agents' mail leaves through. At most one per organization.
--
-- kind is ses (AWS SES v2: region, access key id, secret access key) or smtp
-- (host, port, TLS mode, optional username and password). The two secrets
-- are sealed with secretbox under HUDDLE_CREDENTIALS_KEY, bound to the
-- organization id and the column; no route reads one back, the API only says
-- whether one is set. The CHECKs make a row complete for its kind, so a
-- half-written backend cannot exist.
--
-- sender_address is the From address. When the organization controls a
-- domain, sender_domain names it and address_template is the local part a
-- project's mail may use ({project} and {org} are replaced by the slugs; empty
-- means {project}.{org}); both are empty otherwise. enabled switches the
-- backend off without losing it.
CREATE TABLE organization_email_backends (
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

-- Changes to the backend are audited with the organization's other settings
-- (organization_audit_events, IMM-2567) as kind email: set (created or
-- replaced) and delete. The subject is the backend kind; never a host's
-- credentials.
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['instructions'::text, 'email'::text])));

-- +goose Down

DELETE FROM organization_audit_events WHERE kind = 'email';
ALTER TABLE organization_audit_events DROP CONSTRAINT organization_audit_events_kind_check;
ALTER TABLE organization_audit_events ADD CONSTRAINT organization_audit_events_kind_check
    CHECK ((kind = 'instructions'::text));
DROP TABLE organization_email_backends;
