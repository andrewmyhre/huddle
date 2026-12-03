-- +goose Up

-- IMM-2876 (epic IMM-2875): skills (the agentskills.io format: a folder with
-- SKILL.md and its files) as a managed resource at three tiers, copying the
-- tiers of project_mcp_servers (migration 000041). A row sits at exactly one
-- tier:
--
--   project_id set      project tier
--   organization_id set organization tier
--   none set            install tier, managed by the Admin
--
-- There is no personal tier (owner decision, 2026-11-28).
--
-- A skill holds ONE bundle, with no versions: a re-upload replaces it
-- (owner decision, 2026-11-28). The bundle is a zip archive in a bytea column,
-- the pattern conversation_attachments uses for uploaded bytes. It lives in
-- its own table so that listing skills never reads it.
--
-- The name and description are copies of SKILL.md's frontmatter, written by
-- the same statement that stores the bundle (the skills package validates
-- both). The CHECKs below are the backstop for the cheap half: the name
-- format, the description bounds, and the size and file-count caps. They
-- mirror skills.MaxBundleBytes, skills.MaxFiles and friends; if a cap there
-- changes, change the matching CHECK in a new migration.
CREATE TABLE skills (
    id uuid NOT NULL,
    project_id uuid,
    organization_id uuid,
    name text NOT NULL,
    description text NOT NULL,
    file_count integer NOT NULL,
    size_bytes bigint NOT NULL,
    sha256 bytea NOT NULL,
    created_by text NOT NULL,
    updated_by text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT skills_pkey PRIMARY KEY (id),
    CONSTRAINT skills_project_fkey FOREIGN KEY (project_id) REFERENCES projects(id) ON DELETE CASCADE,
    CONSTRAINT skills_organization_fkey FOREIGN KEY (organization_id) REFERENCES organizations(id) ON DELETE CASCADE,
    CONSTRAINT skills_tier_check CHECK (num_nonnulls(project_id, organization_id) <= 1),
    CONSTRAINT skills_name_check CHECK (name ~ '^[a-z0-9]+(-[a-z0-9]+)*$' AND char_length(name) <= 64),
    CONSTRAINT skills_description_check CHECK (char_length(description) BETWEEN 1 AND 1024),
    CONSTRAINT skills_file_count_check CHECK (file_count BETWEEN 1 AND 200),
    CONSTRAINT skills_size_check CHECK (size_bytes BETWEEN 1 AND 8388608),
    CONSTRAINT skills_sha256_check CHECK (octet_length(sha256) = 32),
    CONSTRAINT skills_created_by_check CHECK (created_by <> ''),
    CONSTRAINT skills_updated_by_check CHECK (updated_by <> '')
);

-- Names are unique per tier: one partial index each, like the MCP servers.
CREATE UNIQUE INDEX skills_project_name ON skills (project_id, name) WHERE project_id IS NOT NULL;
CREATE UNIQUE INDEX skills_organization_name ON skills (organization_id, name) WHERE organization_id IS NOT NULL;
CREATE UNIQUE INDEX skills_install_name ON skills (name) WHERE project_id IS NULL AND organization_id IS NULL;

CREATE TABLE skill_bundles (
    skill_id uuid NOT NULL,
    bundle bytea NOT NULL,
    CONSTRAINT skill_bundles_pkey PRIMARY KEY (skill_id),
    CONSTRAINT skill_bundles_skill_fkey FOREIGN KEY (skill_id) REFERENCES skills(id) ON DELETE CASCADE,
    CONSTRAINT skill_bundles_size_check CHECK (octet_length(bundle) BETWEEN 1 AND 8388608)
);

-- +goose Down

DROP TABLE skill_bundles;
DROP TABLE skills;
