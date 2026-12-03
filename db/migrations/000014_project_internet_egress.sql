-- +goose Up

-- IMM-2486 (ADR 0002 section 10, replacing D2): a project's internet egress
-- toggle. A row means on: each launch's NetworkPolicy then allows every
-- public IPv4 address on TCP 80 and 443 (egress.InternetExceptV4 leaves out
-- the private, loopback, link-local, CGNAT, multicast and reserved blocks and
-- the cluster's own ranges; no IPv6). No row means off, the default. Only an
-- Organization Admin or Owner adds or removes it (ProjectEgress: Create,
-- Delete), and each change writes a project_audit_events row.
CREATE TABLE project_internet_egress (
    project_id uuid NOT NULL,
    enabled_by text NOT NULL,
    enabled_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_internet_egress_pkey PRIMARY KEY (project_id),
    CONSTRAINT project_internet_egress_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_internet_egress_enabled_by_check CHECK ((enabled_by <> ''::text))
);

-- +goose Down

DROP TABLE project_internet_egress;
