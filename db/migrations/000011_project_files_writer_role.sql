-- +goose Up

-- IMM-2457: the third project token role, Project Files Writer (the import
-- tool's). project_tokens_role_check named the first two.
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_role_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_role_check
    CHECK ((role = ANY (ARRAY['Agent Client'::text, 'Project Agent Client'::text, 'Project Files Writer'::text])));

-- +goose Down

DELETE FROM project_tokens WHERE role = 'Project Files Writer';
ALTER TABLE project_tokens DROP CONSTRAINT project_tokens_role_check;
ALTER TABLE project_tokens ADD CONSTRAINT project_tokens_role_check
    CHECK ((role = ANY (ARRAY['Agent Client'::text, 'Project Agent Client'::text])));
