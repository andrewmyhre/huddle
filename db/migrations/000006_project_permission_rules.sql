-- +goose Up

-- IMM-2417: a project's always-allow rules. A rule allows a tool call
-- without a prompt in every conversation of the project until someone
-- deletes it. tool_name and rule_content are the SDK's own rule form
-- (Bash(npm test:*) is tool_name Bash, rule_content npm test:*); an empty
-- rule_content is a rule on the whole tool. The harness does the matching.
CREATE TABLE project_permission_rules (
    id uuid NOT NULL,
    project_id uuid NOT NULL,
    tool_name text NOT NULL,
    rule_content text DEFAULT ''::text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT project_permission_rules_pkey PRIMARY KEY (id),
    CONSTRAINT project_permission_rules_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT project_permission_rules_tool_name_check CHECK (((char_length(tool_name) >= 1) AND (char_length(tool_name) <= 200))),
    CONSTRAINT project_permission_rules_rule_content_check CHECK ((char_length(rule_content) <= 2000)),
    CONSTRAINT project_permission_rules_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT project_permission_rules_unique UNIQUE (project_id, tool_name, rule_content)
);

-- +goose Down

DROP TABLE project_permission_rules;
