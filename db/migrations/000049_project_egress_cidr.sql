-- +goose Up

-- IMM-2762 (ADR 0002 3.2, amended): a project's allow-list may hold a
-- custom CIDR entry (kind cidr): a block, a protocol (tcp, udp, or empty for
-- any) and a port list (empty for every port), one ipBlock rule per row. A
-- cidr row names no namespace, Service or Service port, and the other kinds
-- name no CIDR. The floor (the cluster's own ranges) is enforced by the API
-- when the row is added and when the rule is built, and by admission; it is
-- an install setting, so the schema holds none of it. ports is sorted and
-- distinct, written that way by the API, so two spellings of one rule are one
-- row.
ALTER TABLE project_egress
    ADD COLUMN cidr text DEFAULT ''::text NOT NULL,
    ADD COLUMN protocol text DEFAULT ''::text NOT NULL,
    ADD COLUMN ports integer[] DEFAULT '{}'::integer[] NOT NULL;

ALTER TABLE project_egress
    DROP CONSTRAINT project_egress_kind_check,
    DROP CONSTRAINT project_egress_namespace_check,
    DROP CONSTRAINT project_egress_target_check,
    DROP CONSTRAINT project_egress_unique;

ALTER TABLE project_egress
    ADD CONSTRAINT project_egress_kind_check CHECK ((kind = ANY (ARRAY['namespace'::text, 'service'::text, 'cluster'::text, 'cidr'::text]))),
    ADD CONSTRAINT project_egress_namespace_check CHECK ((
        (kind = ANY (ARRAY['cluster'::text, 'cidr'::text]) AND namespace = ''::text) OR
        (kind = ANY (ARRAY['namespace'::text, 'service'::text]) AND namespace ~ '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$'))),
    ADD CONSTRAINT project_egress_target_check CHECK ((
        (kind = ANY (ARRAY['namespace'::text, 'cluster'::text]) AND service = ''::text AND port = 0) OR
        (kind = 'service'::text AND service ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$' AND port >= 0 AND port <= 65535) OR
        (kind = 'cidr'::text AND service = ''::text AND port = 0))),
    -- A cidr row carries a CIDR, a protocol of tcp, udp or none (ports need
    -- one) and at most 16 ports; every other row carries none of the three.
    ADD CONSTRAINT project_egress_cidr_check CHECK ((
        (kind = 'cidr'::text AND cidr <> ''::text AND protocol = ANY (ARRAY[''::text, 'tcp'::text, 'udp'::text]) AND
            (protocol <> ''::text OR cardinality(ports) = 0) AND cardinality(ports) <= 16) OR
        (kind <> 'cidr'::text AND cidr = ''::text AND protocol = ''::text AND cardinality(ports) = 0))),
    ADD CONSTRAINT project_egress_unique UNIQUE (project_id, kind, namespace, service, port, cidr, protocol, ports);

-- +goose Down

DELETE FROM project_egress WHERE kind = 'cidr';

ALTER TABLE project_egress
    DROP CONSTRAINT project_egress_kind_check,
    DROP CONSTRAINT project_egress_namespace_check,
    DROP CONSTRAINT project_egress_target_check,
    DROP CONSTRAINT project_egress_cidr_check,
    DROP CONSTRAINT project_egress_unique;

ALTER TABLE project_egress
    DROP COLUMN cidr,
    DROP COLUMN protocol,
    DROP COLUMN ports;

ALTER TABLE project_egress
    ADD CONSTRAINT project_egress_kind_check CHECK ((kind = ANY (ARRAY['namespace'::text, 'service'::text, 'cluster'::text]))),
    ADD CONSTRAINT project_egress_namespace_check CHECK ((
        (kind = 'cluster'::text AND namespace = ''::text) OR
        (kind <> 'cluster'::text AND namespace ~ '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$'))),
    ADD CONSTRAINT project_egress_target_check CHECK ((
        (kind = ANY (ARRAY['namespace'::text, 'cluster'::text]) AND service = ''::text AND port = 0) OR
        (kind = 'service'::text AND service ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$' AND port >= 0 AND port <= 65535))),
    ADD CONSTRAINT project_egress_unique UNIQUE (project_id, kind, namespace, service, port);
