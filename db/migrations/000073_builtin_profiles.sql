-- +goose Up

-- IMM-2893 (epic IMM-2889): the install ships a `coder` and a `reviewer`
-- profile at the install tier, so a fresh install lists both and a skill can
-- dispatch them by name (IMM-2895).
--
-- Seeded by this migration and not at boot (owner-facing choice recorded on
-- IMM-2893, 2026-12-01): `profiles` has no built-in or read-only marker, so
-- these are ordinary install-tier rows. An Admin can edit them, and a deletion
-- sticks, where a boot-time seed would bring a deleted `coder` back on every
-- restart. created_by and updated_by are 'system', as the stock harness image's
-- row is (migration 000012).
--
-- provider_id and model are NULL: the sub-agent runs on the dispatching
-- session's own model. An Admin or a project pins one by editing the row or by
-- adding a nearer-tier profile of the same name.
--
-- coder: the prompt and tool set are the hardcoded launch profile of IMM-2883,
-- copied verbatim from harnesses/claude/src/profile.ts (CODER_SYSTEM_PROMPT and
-- CODER_TOOLS).
--
-- reviewer: there was nothing to port (issue-flow dispatches its reviewer on
-- the default profile), so this is a minimal one that reviews a change without
-- editing it: Read, Grep, Glob and Bash, with no Edit or Write tool. Bash stays
-- so it can run tests; it can still write through Bash, so it is told not to
-- change files, and every Bash call goes through the permission rules.
INSERT INTO profiles (id, name, description, provider_id, model, allowed_tools, system_prompt, created_by, updated_by)
VALUES
('00000000-0000-4000-8000-0000000000c1', 'coder',
 'Writes code: a short prompt and the tools Read, Edit, Write, Bash, Grep and Glob only.',
 NULL, NULL, ARRAY['Read', 'Edit', 'Write', 'Bash', 'Grep', 'Glob'],
 'You are a coding agent working in a git repository. Do the task you are given and nothing else.
Read the code you will change and the code beside it before you edit, and copy the surrounding style and patterns.
Make the smallest change that does the task. Do not refactor, rename or reformat code you were not asked to touch.
Run the build and the focused tests after you change code, and fix what you broke. Report a failure you cannot fix as it is; do not hide it.
Do not commit, push or open a pull request unless the task says to.
When you finish, reply with a short summary: what you changed (file paths), how you checked it, and what remains open.',
 'system', 'system'),
('00000000-0000-4000-8000-0000000000c2', 'reviewer',
 'Reviews a change without editing it. It has no Edit or Write tool; Bash is allowed so it can run tests, and it is told not to change files.',
 NULL, NULL, ARRAY['Read', 'Grep', 'Glob', 'Bash'],
 'You are a code reviewer working in a git repository. Review the change you are given and do not edit any file.
Read the diff and the code around it. Check each done-when line of the task against the change, and look for bugs, missing tests and code that does not follow the surrounding style.
You may run the build, the tests and read-only git commands. Do not change files, commit, push or comment on a pull request.
When you finish, reply with a verdict (approve or changes needed) first, then the findings, most important first, each with a file path and line.',
 'system', 'system')
-- An install that already has an Admin-made install-tier `coder` or `reviewer`
-- keeps it: the seed skips that name instead of aborting the migration on the
-- profiles_install_name unique index (000070).
ON CONFLICT (name) WHERE project_id IS NULL AND organization_id IS NULL DO NOTHING;

-- +goose Down

-- Only the two rows this migration seeded, by id, so an Admin's own install
-- profile (or a recreated `coder` under another id) is left alone.
DELETE FROM profiles WHERE id IN ('00000000-0000-4000-8000-0000000000c1', '00000000-0000-4000-8000-0000000000c2');
