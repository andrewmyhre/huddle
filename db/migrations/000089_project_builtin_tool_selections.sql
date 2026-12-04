-- +goose Up

-- Which of a built-in MCP server's tools a project's sessions load (IMM-3001,
-- ADR 0004 section 7A). The sibling of project_mcp_tool_selections (000061) for
-- the servers the API serves itself (huddle_mail, huddle_github, ...), which
-- have no project_mcp_servers row to key on. One row per (project, built-in
-- server name) that restricts the server: tools is the names the project
-- selected, never empty. No row is "All tools", the default, so a tool the
-- server adds later is offered only while there is no row. builtin_name is not
-- a foreign key (a built-in is code, not a row); the API accepts only the
-- reserved built-in names, and the cascade drops the row with the project.
CREATE TABLE project_builtin_tool_selections (
    project_id uuid NOT NULL,
    builtin_name text NOT NULL,
    tools text[] NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_builtin_tool_selections_pkey PRIMARY KEY (project_id, builtin_name),
    CONSTRAINT project_builtin_tool_selections_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_builtin_tool_selections_name_check CHECK ((builtin_name <> ''::text)),
    CONSTRAINT project_builtin_tool_selections_tools_check CHECK (cardinality(tools) > 0),
    CONSTRAINT project_builtin_tool_selections_created_by_check CHECK ((created_by <> ''::text))
);

-- +goose Down

DROP TABLE project_builtin_tool_selections;
