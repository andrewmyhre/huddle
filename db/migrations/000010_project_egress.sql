-- +goose Up

-- IMM-2464 (ADR 0002, 3.1 and D6): a project's egress allow-list. Nothing
-- in the cluster is reachable from a project's harness pods until an
-- Organization Admin puts it here. A row is a whole namespace (kind
-- namespace: every selectable Service port in it, resolved at each launch)
-- or a Service (kind service: every selectable port of it when port is 0,
-- or the one Service port numbered port). Never a selector: the selector
-- and the target port are read from discovery at each launch, so a Service
-- that changes its pods or ports is followed. The hard floor (egress.Floor)
-- is refused by the API at write time and at launch, and by admission.
CREATE TABLE project_egress (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    kind text NOT NULL,
    namespace text NOT NULL,
    service text DEFAULT ''::text NOT NULL,
    port integer DEFAULT 0 NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_egress_pkey PRIMARY KEY (id),
    CONSTRAINT project_egress_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_egress_kind_check CHECK ((kind = ANY (ARRAY['namespace'::text, 'service'::text]))),
    -- A Kubernetes namespace name (a DNS-1123 label).
    CONSTRAINT project_egress_namespace_check CHECK ((namespace ~ '^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$')),
    -- A namespace row names no Service or port; a Service row names a
    -- Service (a DNS-1035 label) and a port, 0 for every port.
    CONSTRAINT project_egress_target_check CHECK ((
        (kind = 'namespace'::text AND service = ''::text AND port = 0) OR
        (kind = 'service'::text AND service ~ '^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$' AND port >= 0 AND port <= 65535))),
    CONSTRAINT project_egress_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT project_egress_unique UNIQUE (project_id, kind, namespace, service, port)
);

-- +goose Down

DROP TABLE project_egress;
