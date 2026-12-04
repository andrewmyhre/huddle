-- +goose Up

-- IMM-2983 (epic IMM-2990): a project's link to a GitHub repository keeps
-- GitHub's numeric repository id beside the name. The name is what a webhook
-- carries and what a person reads, and it changes on a rename or a transfer;
-- the id never does, so a rename event finds the link by id and rewrites the
-- name. Empty for a link whose integration has no such id (a Slack channel's
-- id is already its resource_id).
ALTER TABLE project_integration_links ADD COLUMN resource_external_id text NOT NULL DEFAULT '';
-- The lookup a webhook makes: an organization's links to one repository name.
CREATE INDEX project_integration_links_resource_idx ON project_integration_links (resource_kind, resource_id);

-- +goose Down

DROP INDEX project_integration_links_resource_idx;
ALTER TABLE project_integration_links DROP COLUMN resource_external_id;
