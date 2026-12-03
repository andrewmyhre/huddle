-- +goose Up

-- IMM-2761 (ADR 0002 3.1, amended): a project's allow-list may hold a
-- whole-cluster entry (kind cluster: every namespace outside the hard
-- floor, one rule), and a namespace row now means one rule for the whole
-- namespace. A cluster row names no namespace, Service or port.
ALTER TABLE project_egress
    DROP CONSTRAINT project_egress_kind_check,
    DROP CONSTRAINT project_egress_namespace_check,
    DROP CONSTRAINT project_egress_target_check;

ALTER TABLE project_egress
    ADD CONSTRAINT project_egress_kind_check CHECK ((kind = ANY (ARRAY['namespace'::text, 'service'::text, 'cluster'::text]))),
    -- A Kubernetes namespace name (a DNS-1123 label), or empty for the
    -- cluster row alone.
    ADD CONSTRAINT project_egress_namespace_check CHECK ((
        (kind = 'cluster'::text AND namespace = ''::text) OR
        (kind <> 'cluster'::text AND namespace ~ '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$'))),
    ADD CONSTRAINT project_egress_target_check CHECK ((
        (kind = ANY (ARRAY['namespace'::text, 'cluster'::text]) AND service = ''::text AND port = 0) OR
        (kind = 'service'::text AND service ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$' AND port >= 0 AND port <= 65535)));

-- +goose Down

DELETE FROM project_egress WHERE kind = 'cluster';

ALTER TABLE project_egress
    DROP CONSTRAINT project_egress_kind_check,
    DROP CONSTRAINT project_egress_namespace_check,
    DROP CONSTRAINT project_egress_target_check;

ALTER TABLE project_egress
    ADD CONSTRAINT project_egress_kind_check CHECK ((kind = ANY (ARRAY['namespace'::text, 'service'::text]))),
    ADD CONSTRAINT project_egress_namespace_check CHECK ((namespace ~ '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$')),
    ADD CONSTRAINT project_egress_target_check CHECK ((
        (kind = 'namespace'::text AND service = ''::text AND port = 0) OR
        (kind = 'service'::text AND service ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$' AND port >= 0 AND port <= 65535)));
