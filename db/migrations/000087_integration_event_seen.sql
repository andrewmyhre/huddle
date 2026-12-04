-- +goose Up

-- IMM-2997 (epic IMM-2989, ADR 0004 section 4.1): the replay record of the
-- shared inbound webhook route. One row per delivery the route accepted: the
-- integration kind and the provider's delivery id (GitHub X-GitHub-Delivery,
-- Slack event_id). A delivery whose row already exists is a replay and is
-- answered 200 with no work. The route verifies the signature before it reads
-- the organization, so the key is (kind, delivery id) and not an integration
-- row. Rows are deleted after seven days by the route's sweep.
CREATE TABLE integration_event_seen (
    kind text NOT NULL,
    delivery_key text NOT NULL,
    received_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT integration_event_seen_pkey PRIMARY KEY (kind, delivery_key),
    CONSTRAINT integration_event_seen_kind_check CHECK ((kind = ANY (ARRAY['github'::text, 'email'::text, 'slack'::text, 'google'::text]))),
    CONSTRAINT integration_event_seen_key_check CHECK (((delivery_key <> ''::text) AND (length(delivery_key) <= 256)))
);
CREATE INDEX integration_event_seen_received_idx ON integration_event_seen (received_at);

-- +goose Down

DROP TABLE integration_event_seen;
