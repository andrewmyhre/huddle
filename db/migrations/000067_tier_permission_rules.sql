-- +goose Up

-- IMM-2905 (epic IMM-2903): always-allow rules at the organization and the
-- install tier, above the project's own (project_permission_rules, migration
-- 000006). A rule has the same shape at every tier: tool_name and rule_content
-- are the SDK's own rule form (an empty rule_content is a rule on the whole
-- tool), who added it and when.
--
-- The install tier follows the skills and MCP server tiers: a row that no
-- project and no organization owns. Those tables hold all three tiers in one
-- table with nullable owner columns; a rule has no other columns to share, so
-- each tier gets its own table here and the install table simply has no owner
-- column. Rows are unique per owner, tool and content.
CREATE TABLE org_permission_rules (
    id uuid NOT NULL,
    organization_id uuid NOT NULL,
    tool_name text NOT NULL,
    rule_content text DEFAULT ''::text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT org_permission_rules_pkey PRIMARY KEY (id),
    CONSTRAINT org_permission_rules_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT org_permission_rules_tool_name_check CHECK (((char_length(tool_name) >= 1) AND (char_length(tool_name) <= 200))),
    CONSTRAINT org_permission_rules_rule_content_check CHECK ((char_length(rule_content) <= 2000)),
    CONSTRAINT org_permission_rules_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT org_permission_rules_unique UNIQUE (organization_id, tool_name, rule_content)
);

CREATE TABLE install_permission_rules (
    id uuid NOT NULL,
    tool_name text NOT NULL,
    rule_content text DEFAULT ''::text NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT install_permission_rules_pkey PRIMARY KEY (id),
    CONSTRAINT install_permission_rules_tool_name_check CHECK (((char_length(tool_name) >= 1) AND (char_length(tool_name) <= 200))),
    CONSTRAINT install_permission_rules_rule_content_check CHECK ((char_length(rule_content) <= 2000)),
    CONSTRAINT install_permission_rules_created_by_check CHECK ((created_by <> ''::text)),
    CONSTRAINT install_permission_rules_unique UNIQUE (tool_name, rule_content)
);

-- A project switching off a rule it inherits, as skill_overrides (migration
-- 000066) does for a skill. A row means "this project does not use this
-- rule"; no row means it does. The rule is identified by its id, and a deleted
-- rule takes its overrides with it. One table per inherited tier, so each has
-- a plain foreign key and a primary key of (project, rule).
CREATE TABLE org_permission_rule_overrides (
    project_id uuid NOT NULL,
    rule_id uuid NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT org_permission_rule_overrides_pkey PRIMARY KEY (project_id, rule_id),
    CONSTRAINT org_permission_rule_overrides_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT org_permission_rule_overrides_rule_fkey FOREIGN KEY (rule_id) REFERENCES org_permission_rules(id) ON DELETE CASCADE,
    CONSTRAINT org_permission_rule_overrides_created_by_check CHECK (created_by <> '')
);

CREATE INDEX org_permission_rule_overrides_rule ON org_permission_rule_overrides (rule_id);

CREATE TABLE install_permission_rule_overrides (
    project_id uuid NOT NULL,
    rule_id uuid NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT install_permission_rule_overrides_pkey PRIMARY KEY (project_id, rule_id),
    CONSTRAINT install_permission_rule_overrides_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT install_permission_rule_overrides_rule_fkey FOREIGN KEY (rule_id) REFERENCES install_permission_rules(id) ON DELETE CASCADE,
    CONSTRAINT install_permission_rule_overrides_created_by_check CHECK (created_by <> '')
);

CREATE INDEX install_permission_rule_overrides_rule ON install_permission_rule_overrides (rule_id);

-- An organization rule is inherited only by that organization's projects; the
-- trigger is the backstop so a route bug cannot store a switch-off that means
-- nothing or reaches across organizations (as skill_overrides_inherited does).
-- The install tier is inherited by every project, so it needs none.
-- +goose StatementBegin
CREATE FUNCTION org_permission_rule_overrides_inherited() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    rule_org uuid;
    project_org uuid;
BEGIN
    SELECT organization_id INTO rule_org FROM org_permission_rules WHERE id = NEW.rule_id;
    SELECT organization_id INTO project_org FROM projects WHERE id = NEW.project_id;
    IF rule_org IS DISTINCT FROM project_org THEN
        RAISE EXCEPTION 'org_permission_rule_overrides: rule % is not inherited by project %', NEW.rule_id, NEW.project_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'org_permission_rule_overrides_inherited';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER org_permission_rule_overrides_inherited
    BEFORE INSERT OR UPDATE OF project_id, rule_id ON org_permission_rule_overrides
    FOR EACH ROW EXECUTE FUNCTION org_permission_rule_overrides_inherited();

-- +goose Down

DROP TRIGGER org_permission_rule_overrides_inherited ON org_permission_rule_overrides;
DROP FUNCTION org_permission_rule_overrides_inherited();
DROP TABLE install_permission_rule_overrides;
DROP TABLE org_permission_rule_overrides;
DROP TABLE install_permission_rules;
DROP TABLE org_permission_rules;
