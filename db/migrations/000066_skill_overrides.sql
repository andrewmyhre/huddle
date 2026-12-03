-- +goose Up

-- IMM-2878 (epic IMM-2875): a project switching off a skill it inherits from
-- its organization or the install, as project_mcp_overrides (migration 000041)
-- does for an MCP server. A row means "this project does not use this skill";
-- no row means it does. The skill is identified by its id, so a re-upload
-- (same id) keeps the choice and a deleted skill takes its overrides with it.
--
-- A project cannot switch off its own skill (it deletes it instead), and a
-- skill of another organization is not inherited at all; the trigger below
-- is the backstop for both, so a route bug cannot store a row that means
-- nothing or reaches across organizations.
CREATE TABLE skill_overrides (
    project_id uuid NOT NULL,
    skill_id uuid NOT NULL,
    created_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT skill_overrides_pkey PRIMARY KEY (project_id, skill_id),
    CONSTRAINT skill_overrides_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT skill_overrides_skill_fkey FOREIGN KEY (skill_id) REFERENCES skills(id) ON DELETE CASCADE,
    CONSTRAINT skill_overrides_created_by_check CHECK (created_by <> '')
);

CREATE INDEX skill_overrides_skill ON skill_overrides (skill_id);

-- +goose StatementBegin
CREATE FUNCTION skill_overrides_inherited() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    s skills%ROWTYPE;
    org uuid;
BEGIN
    SELECT * INTO s FROM skills WHERE id = NEW.skill_id;
    SELECT organization_id INTO org FROM projects WHERE id = NEW.project_id;
    IF s.project_id IS NOT NULL
       OR (s.organization_id IS NOT NULL AND s.organization_id IS DISTINCT FROM org) THEN
        RAISE EXCEPTION 'skill_overrides: skill % is not inherited by project %', NEW.skill_id, NEW.project_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'skill_overrides_inherited';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER skill_overrides_inherited
    BEFORE INSERT OR UPDATE OF project_id, skill_id ON skill_overrides
    FOR EACH ROW EXECUTE FUNCTION skill_overrides_inherited();

-- +goose Down

DROP TRIGGER skill_overrides_inherited ON skill_overrides;
DROP FUNCTION skill_overrides_inherited();
DROP TABLE skill_overrides;
