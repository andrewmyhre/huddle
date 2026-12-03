-- +goose Up

-- IMM-2567: an organization's agent instructions, shared by every project
-- in it and layered with each project's own (IMM-2566): at a launch the
-- organization's text comes first and the project's after it, under
-- headings that name their sources. One row per organization; no row and an
-- empty body both mean none. The 32768 byte cap is the API's
-- (server/projectinstructions.go, maxInstructionsBytes), repeated here so no
-- other writer can exceed it. The two texts together are capped too
-- (maxCombinedInstructionBytes), which only the API and a launch can check.
CREATE TABLE organization_instructions (
    organization_id uuid NOT NULL,
    body text NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT organization_instructions_pkey PRIMARY KEY (organization_id),
    CONSTRAINT organization_instructions_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT organization_instructions_body_check CHECK ((octet_length(body) <= 32768)),
    CONSTRAINT organization_instructions_updated_by_check CHECK ((updated_by <> ''::text))
);

-- One row per change to an organization's settings (kind instructions, action
-- set or delete). The text is never in the row: the one a change replaced is
-- kept in organization_instruction_revisions, which goes with its event.
CREATE TABLE organization_audit_events (
    id uuid NOT NULL,
    organization_id uuid NOT NULL,
    actor text NOT NULL,
    kind text NOT NULL,
    action text NOT NULL,
    subject text NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT organization_audit_events_pkey PRIMARY KEY (id),
    CONSTRAINT organization_audit_events_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT organization_audit_events_actor_check CHECK ((actor <> ''::text)),
    CONSTRAINT organization_audit_events_kind_check CHECK ((kind = 'instructions'::text)),
    CONSTRAINT organization_audit_events_action_check CHECK ((action = ANY (ARRAY['set'::text, 'delete'::text]))),
    CONSTRAINT organization_audit_events_subject_check CHECK (((char_length(subject) >= 1) AND (char_length(subject) <= 200)))
);

CREATE INDEX organization_audit_events_org_at_idx ON organization_audit_events (organization_id, at DESC, id DESC);

CREATE TABLE organization_instruction_revisions (
    audit_event_id uuid NOT NULL,
    previous_body text NOT NULL,
    CONSTRAINT organization_instruction_revisions_pkey PRIMARY KEY (audit_event_id),
    CONSTRAINT organization_instruction_revisions_event_fkey FOREIGN KEY (audit_event_id) REFERENCES organization_audit_events(id) ON DELETE CASCADE,
    CONSTRAINT organization_instruction_revisions_body_check CHECK ((octet_length(previous_body) <= 32768))
);

-- +goose Down

DROP TABLE organization_instruction_revisions;
DROP TABLE organization_audit_events;
DROP TABLE organization_instructions;
