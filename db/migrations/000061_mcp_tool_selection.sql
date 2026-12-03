-- +goose Up

-- Which of an MCP server's tools a project's sessions load (IMM-2870). One
-- row per (project, server) that restricts the server: tools is the names
-- the project selected, never empty. No row is "All tools", the behaviour
-- before this table and the default, so a tool the server adds later is
-- offered only while there is no row. The server may be the project's own or
-- one it inherits from its organization or the install (the tiers the
-- project's effective list holds); the API refuses a personal server and a
-- server of another project, and the cascade drops the row with either end.
CREATE TABLE project_mcp_tool_selections (
    project_id uuid NOT NULL,
    server_id uuid NOT NULL,
    tools text[] NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_mcp_tool_selections_pkey PRIMARY KEY (project_id, server_id),
    CONSTRAINT project_mcp_tool_selections_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_mcp_tool_selections_server_fkey FOREIGN KEY (server_id) REFERENCES project_mcp_servers(id) ON DELETE CASCADE,
    CONSTRAINT project_mcp_tool_selections_tools_check CHECK (cardinality(tools) > 0),
    CONSTRAINT project_mcp_tool_selections_created_by_check CHECK ((created_by <> ''::text))
);

-- +goose Down

DROP TABLE project_mcp_tool_selections;
