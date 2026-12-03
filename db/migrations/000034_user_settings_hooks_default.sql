-- +goose Up

-- IMM-2702: the session log's Lifecycle switch (show_hooks) starts off for
-- a user who has never saved a choice. Only the column default changes.
-- Existing rows are not touched, so a value a user stored (true or false)
-- still wins. DefaultUserSettings and the COALESCE default in
-- PatchUserSettings move to false in the same change.
ALTER TABLE user_settings ALTER COLUMN show_hooks SET DEFAULT false;

-- +goose Down

ALTER TABLE user_settings ALTER COLUMN show_hooks SET DEFAULT true;
