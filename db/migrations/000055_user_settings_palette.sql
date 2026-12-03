-- +goose Up

-- IMM-2802: the signed-in user's palette (colours, type, radius and shadow),
-- chosen from the 20 in the theme gallery. It is separate from theme (000036),
-- which is the light, dark or system mode. 'soft' is the default for anyone who
-- has not chosen, existing rows included. 'baseline' is the palette the app had
-- before the picker.
--
-- There is deliberately no CHECK on the ids: the list lives in the API (the
-- enum on the request and response schema, server.Palettes) and in the UI, and
-- a database constraint would make adding or retiring a palette a migration.
-- The PATCH enum is what refuses an unknown id (422); a UI that reads a stored
-- id it does not know falls back to Soft. TestPaletteListsAgree pins the Go,
-- OpenAPI and UI lists together. DefaultUserSettings and the COALESCE default in
-- PatchUserSettings are 'soft' in the same change.
ALTER TABLE user_settings
    ADD COLUMN palette text NOT NULL DEFAULT 'soft';

-- +goose Down

ALTER TABLE user_settings DROP COLUMN palette;
