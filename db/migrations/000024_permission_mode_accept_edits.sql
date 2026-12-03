-- +goose Up

-- IMM-2579: the middle permission mode, accept_edits (file edits inside the
-- working directory run without a prompt, everything else is asked). The
-- stored mode and the previous mode may now hold it.
ALTER TABLE conversation_permission_modes DROP CONSTRAINT conversation_permission_modes_mode_check;
ALTER TABLE conversation_permission_modes ADD CONSTRAINT conversation_permission_modes_mode_check
    CHECK ((mode = ANY (ARRAY['ask'::text, 'accept_edits'::text, 'auto'::text])));
ALTER TABLE conversation_permission_modes DROP CONSTRAINT conversation_permission_modes_previous_check;
ALTER TABLE conversation_permission_modes ADD CONSTRAINT conversation_permission_modes_previous_check
    CHECK ((previous_mode = ANY (ARRAY['ask'::text, 'accept_edits'::text, 'auto'::text])));

ALTER TABLE project_permission_modes DROP CONSTRAINT project_permission_modes_mode_check;
ALTER TABLE project_permission_modes ADD CONSTRAINT project_permission_modes_mode_check
    CHECK ((mode = ANY (ARRAY['ask'::text, 'accept_edits'::text, 'auto'::text])));
ALTER TABLE project_permission_modes DROP CONSTRAINT project_permission_modes_previous_check;
ALTER TABLE project_permission_modes ADD CONSTRAINT project_permission_modes_previous_check
    CHECK ((previous_mode = ANY (ARRAY['ask'::text, 'accept_edits'::text, 'auto'::text])));

-- +goose Down

-- A row holding the new mode would break the narrower check, so it goes back
-- to ask first.
UPDATE conversation_permission_modes SET mode = 'ask' WHERE mode = 'accept_edits';
UPDATE conversation_permission_modes SET previous_mode = 'ask' WHERE previous_mode = 'accept_edits';
UPDATE project_permission_modes SET mode = 'ask' WHERE mode = 'accept_edits';
UPDATE project_permission_modes SET previous_mode = 'ask' WHERE previous_mode = 'accept_edits';

ALTER TABLE conversation_permission_modes DROP CONSTRAINT conversation_permission_modes_mode_check;
ALTER TABLE conversation_permission_modes ADD CONSTRAINT conversation_permission_modes_mode_check
    CHECK ((mode = ANY (ARRAY['ask'::text, 'auto'::text])));
ALTER TABLE conversation_permission_modes DROP CONSTRAINT conversation_permission_modes_previous_check;
ALTER TABLE conversation_permission_modes ADD CONSTRAINT conversation_permission_modes_previous_check
    CHECK ((previous_mode = ANY (ARRAY['ask'::text, 'auto'::text])));

ALTER TABLE project_permission_modes DROP CONSTRAINT project_permission_modes_mode_check;
ALTER TABLE project_permission_modes ADD CONSTRAINT project_permission_modes_mode_check
    CHECK ((mode = ANY (ARRAY['ask'::text, 'auto'::text])));
ALTER TABLE project_permission_modes DROP CONSTRAINT project_permission_modes_previous_check;
ALTER TABLE project_permission_modes ADD CONSTRAINT project_permission_modes_previous_check
    CHECK ((previous_mode = ANY (ARRAY['ask'::text, 'auto'::text])));
