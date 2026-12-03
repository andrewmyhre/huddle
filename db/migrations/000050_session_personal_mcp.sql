-- +goose Up

-- IMM-2747 (plan item 4g1 of docs/personal-organization.md): the per-session
-- opt-in for personal MCP servers. A personal server attaches to a session
-- only while nobody but the owner is in it; the owner may switch that one
-- session back in knowing that every participant will see the results. A row
-- here is the opt-in, and it is read at each launch, so it takes effect at the
-- next restart. It is a table of its own, not a column of sessions, because
-- many queries list the columns of sessions by name. Deleting the session
-- deletes its row.
CREATE TABLE session_personal_mcp (
    session_id uuid NOT NULL,
    shared_by text NOT NULL,
    shared_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT session_personal_mcp_pkey PRIMARY KEY (session_id),
    CONSTRAINT session_personal_mcp_session_fkey FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE,
    CONSTRAINT session_personal_mcp_shared_by_check CHECK ((shared_by <> ''::text))
);

-- +goose Down

DROP TABLE session_personal_mcp;
