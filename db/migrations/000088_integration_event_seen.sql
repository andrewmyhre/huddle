-- +goose Up

-- IMM-2997 (epic IMM-2989, ADR 0004 section 4.1): the replay record of the
-- shared inbound webhook route. One row per delivery the route claimed: the
-- integration kind, the organization the verified event routed to, and the
-- provider's delivery id (GitHub X-GitHub-Delivery, Slack event_id). The
-- organization is in the key because Slack Connect can send one event_id to
-- several workspaces of the same app.
--
-- A row is a claim until done_at is set. A claim whose handler died (a pod
-- killed mid-handle) is re-claimed by a redelivery once claimed_at is older
-- than the stale window, so delivery is at-least-once; a done row is a replay,
-- answered 200 with no work. Rows are deleted after seven days by the sweep.
CREATE TABLE integration_event_seen (
    kind text NOT NULL,
    organization_id uuid NOT NULL,
    delivery_key text NOT NULL,
    claimed_at timestamp with time zone DEFAULT now() NOT NULL,
    done_at timestamp with time zone,
    CONSTRAINT integration_event_seen_pkey PRIMARY KEY (kind, organization_id, delivery_key),
    CONSTRAINT integration_event_seen_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT integration_event_seen_kind_check CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text]))),
    CONSTRAINT integration_event_seen_key_check CHECK (((delivery_key <> ''::text) AND (length(delivery_key) <= 256)))
);
CREATE INDEX integration_event_seen_claimed_idx ON integration_event_seen (claimed_at);

-- +goose Down

DROP TABLE integration_event_seen;
