-- +goose Up

-- IMM-2710: the signed-in user's theme, so the choice follows them across
-- devices. 'system' follows the device's own light or dark setting; 'light'
-- and 'dark' force one. The CHECK refuses any other value at the database.
-- Existing rows take the default. DefaultUserSettings and the COALESCE
-- default in PatchUserSettings are 'system' in the same change.
ALTER TABLE user_settings
    ADD COLUMN theme text NOT NULL DEFAULT 'system' CHECK (theme IN ('system', 'light', 'dark'));

-- +goose Down

ALTER TABLE user_settings DROP COLUMN theme;
