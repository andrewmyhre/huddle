-- +goose Up

-- IMM-2959 (epic IMM-2955): "Launch my sessions on my subscription by default".
-- It starts off for everyone, existing rows included: nobody has chosen yet, and
-- a session never lands on a person's plan unless they said so. It only takes
-- effect for a user who has a default subscription (user_claude_subscriptions
-- is_default) that is active and allowed in the project. DefaultUserSettings and
-- the COALESCE default in PatchUserSettings are false in the same change.
ALTER TABLE user_settings
    ADD COLUMN launch_on_subscription boolean NOT NULL DEFAULT false;

-- +goose Down

ALTER TABLE user_settings
    DROP COLUMN launch_on_subscription;
