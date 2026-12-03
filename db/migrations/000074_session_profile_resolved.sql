-- +goose Up

-- IMM-2892 (epic IMM-2889): a dispatched child records the profile as it was
-- RESOLVED at dispatch, so a resume (an interrupted child relaunched after a
-- server restart) reapplies exactly what the first launch had, and does not
-- re-resolve the name and pick up a later edit, a switch-off or a deletion.
-- The provider and model are already on the child's own sessions row, which a
-- resume keeps; these three are what that row does not hold.
--
--   tier           the tier the name resolved at ("project", "organization" or
--                  "install"), for the record; '' for a row written before
--                  this migration.
--   allowed_tools  the profile's tools as resolved: NULL is the launch
--                  default, an empty array is no tools.
--   system_prompt  the profile's prompt as resolved; '' is the default prompt.
ALTER TABLE session_profiles
    ADD COLUMN tier text NOT NULL DEFAULT '',
    ADD COLUMN allowed_tools text[],
    ADD COLUMN system_prompt text NOT NULL DEFAULT '',
    ADD CONSTRAINT session_profiles_tier_check CHECK (tier IN ('', 'project', 'organization', 'install'));

-- Every row so far is the hardcoded "coder" launch profile of IMM-2883, which
-- offered the six tools below and no more. Recording them keeps such a child
-- from relaunching wider than it started. Its short coder system prompt is
-- not copied: it relaunches on the default prompt, which only costs context.
UPDATE session_profiles
SET allowed_tools = ARRAY['Read', 'Edit', 'Write', 'Bash', 'Grep', 'Glob']
WHERE profile = 'coder';

-- +goose Down
ALTER TABLE session_profiles
    DROP CONSTRAINT session_profiles_tier_check,
    DROP COLUMN system_prompt,
    DROP COLUMN allowed_tools,
    DROP COLUMN tier;
