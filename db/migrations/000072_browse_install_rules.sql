-- +goose Up

-- IMM-2921 (epic IMM-2919): the browser image's free verbs are allowed by
-- default, as install-tier permission rules (000067), so no project has to
-- add them by hand. They are the eight rules in browseSafeRules
-- (server/browserules.go); a test checks this file against that list.
-- `browse press`, `fill` and `select` get no rule, so they always prompt.
--
-- Each rule names the command by its absolute path, /opt/huddle-browser/browse.
-- A bare `browse` is resolved through PATH, which starts with the writable,
-- persistent /sessions/home/.local/bin, so a copy there would run unasked. The
-- path under /opt is in the read-only image root, and only the browser image
-- has the file, so the rules match nothing on another image. Each is a plain
-- row: an admin can delete it, and a project can switch it off. A deleted row
-- stays deleted, as this runs once.
-- `open <url>` is free, so a URL can carry data out; that is inherent to the
-- owner's free-verb table (IMM-2919).
INSERT INTO install_permission_rules (id, tool_name, rule_content, created_by) VALUES
    ('0b5e2921-0000-4000-8000-000000000001', 'Bash', '/opt/huddle-browser/browse open:*', 'system'),
    ('0b5e2921-0000-4000-8000-000000000002', 'Bash', '/opt/huddle-browser/browse back', 'system'),
    ('0b5e2921-0000-4000-8000-000000000003', 'Bash', '/opt/huddle-browser/browse scroll:*', 'system'),
    ('0b5e2921-0000-4000-8000-000000000004', 'Bash', '/opt/huddle-browser/browse go:*', 'system'),
    ('0b5e2921-0000-4000-8000-000000000005', 'Bash', '/opt/huddle-browser/browse search:*', 'system'),
    ('0b5e2921-0000-4000-8000-000000000006', 'Bash', '/opt/huddle-browser/browse snapshot', 'system'),
    ('0b5e2921-0000-4000-8000-000000000007', 'Bash', '/opt/huddle-browser/browse text', 'system'),
    ('0b5e2921-0000-4000-8000-000000000008', 'Bash', '/opt/huddle-browser/browse screenshot:*', 'system')
ON CONFLICT (tool_name, rule_content) DO NOTHING;

-- +goose Down
DELETE FROM install_permission_rules
WHERE created_by = 'system' AND tool_name = 'Bash' AND rule_content LIKE '/opt/huddle-browser/browse %';
