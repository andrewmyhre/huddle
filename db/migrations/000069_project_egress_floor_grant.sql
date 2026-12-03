-- +goose Up

-- IMM-2914 (epic IMM-2913, ADR 0002 D1 and 3.2 amended, owner 2026-11-30): a
-- project's allow-list may hold a FLOOR GRANT: a namespace or Service row
-- (kind namespace or service) with floor_grant true, which the global Admin
-- alone puts there, for a grantable namespace of the hard floor (kube-system,
-- the old huddle namespaces, ...). It is built like any other namespace or
-- Service rule. The core (huddle-go*, proj-*, cilium-secrets, common-secrets)
-- is never grantable; the API and admission refuse it, so the schema holds
-- none of that list. Only a namespace or Service row can be a grant. The
-- unique key gains floor_grant so a grant and an ordinary row never collide.
ALTER TABLE project_egress
    ADD COLUMN floor_grant boolean DEFAULT false NOT NULL;

ALTER TABLE project_egress
    DROP CONSTRAINT project_egress_unique,
    ADD CONSTRAINT project_egress_floor_grant_check CHECK ((NOT floor_grant OR kind = ANY (ARRAY['namespace'::text, 'service'::text]))),
    ADD CONSTRAINT project_egress_unique UNIQUE (project_id, kind, namespace, service, port, cidr, protocol, ports, floor_grant);

-- A grant is audited in the instance's audit as kind egress_grant (create,
-- delete; the project and the target as subject), and in the project's own as
-- kind egress (enable, disable; the entry as subject, with a floor prefix).
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text, 'egress_grant'::text])));

-- +goose Down

DELETE FROM instance_audit_events WHERE kind = 'egress_grant';
ALTER TABLE instance_audit_events DROP CONSTRAINT instance_audit_events_kind_check;
ALTER TABLE instance_audit_events ADD CONSTRAINT instance_audit_events_kind_check
    CHECK ((kind = ANY (ARRAY['image'::text, 'mcp_server'::text, 'skill'::text, 'permission_rule'::text])));

DELETE FROM project_egress WHERE floor_grant;

ALTER TABLE project_egress
    DROP CONSTRAINT project_egress_unique,
    DROP CONSTRAINT project_egress_floor_grant_check,
    ADD CONSTRAINT project_egress_unique UNIQUE (project_id, kind, namespace, service, port, cidr, protocol, ports);

ALTER TABLE project_egress DROP COLUMN floor_grant;
