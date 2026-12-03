-- +goose Up

-- IMM-2837 (epic IMM-2836): a token can belong to one organization (every
-- project of it) or to the whole install, not only to one project. The
-- table, the hgo_ secret shape and the lookup stay as they are; scope says
-- which of the three a row is, and exactly one of project_id and
-- organization_id (or neither, for install) names where it applies.
ALTER TABLE project_tokens ADD COLUMN scope text NOT NULL DEFAULT 'project';
ALTER TABLE project_tokens ADD COLUMN organization_id uuid;
ALTER TABLE project_tokens ALTER COLUMN project_id DROP NOT NULL;

ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_organization_id_fkey
    FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE;

ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_scope_check
    CHECK ((scope = ANY (ARRAY['project'::text, 'organization'::text, 'install'::text])));

-- Which id each scope carries: a project token a project and no organization,
-- an organization token an organization and no project, an install token
-- neither. A row that named both, or the wrong one, would be read by the
-- guard as belonging somewhere it was never minted for.
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_scope_target_check
    CHECK ((
        (scope = 'project'::text AND project_id IS NOT NULL AND organization_id IS NULL)
        OR (scope = 'organization'::text AND project_id IS NULL AND organization_id IS NOT NULL)
        OR (scope = 'install'::text AND project_id IS NULL AND organization_id IS NULL)
    ));

-- An install token holds a chosen permission set (there is no install role)
-- and always expires; the longest lifetime (365 days) is the minting code's
-- check, because it is measured from the moment of minting.
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_install_check
    CHECK (((scope <> 'install'::text) OR ((role = 'Custom'::text) AND (expires_at IS NOT NULL))));

-- Projects: Create is the one permission that makes new projects, and only a
-- custom organization token may hold it (decision 3 of IMM-2836): no preset
-- role includes it, and a project token is already inside one project.
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_projects_create_check
    CHECK (((scope = 'organization'::text) OR (permissions IS NULL) OR (NOT ('Projects: Create'::text = ANY (permissions)))));

-- Names are unique per scope: (project_id, name) already is, and a NULL
-- project_id never collides with another NULL, so each of the other two
-- scopes gets its own key. Revoked tokens keep their name, as now.
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_organization_id_name_key UNIQUE (organization_id, name);
CREATE UNIQUE INDEX project_tokens_install_name_key ON project_tokens (name) WHERE (scope = 'install'::text);

-- +goose Down

DELETE FROM project_tokens WHERE scope <> 'project';
DROP INDEX project_tokens_install_name_key;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_organization_id_name_key;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_projects_create_check;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_install_check;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_scope_target_check;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_scope_check;
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_organization_id_fkey;
ALTER TABLE project_tokens DROP COLUMN organization_id;
ALTER TABLE project_tokens DROP COLUMN scope;
ALTER TABLE project_tokens ALTER COLUMN project_id SET NOT NULL;
