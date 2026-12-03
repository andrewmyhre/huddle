-- +goose Up

-- IMM-2927: the session stream's show-timestamps switch (show_timestamps). It
-- starts off for everyone, existing rows included: a new column's default
-- applies to every row, which is the point, since no one has chosen yet.
-- DefaultUserSettings and the COALESCE default in PatchUserSettings are false
-- in the same change.
ALTER TABLE user_settings
    ADD COLUMN show_timestamps boolean NOT NULL DEFAULT false;

-- +goose Down

ALTER TABLE user_settings
    DROP COLUMN show_timestamps;
