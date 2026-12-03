-- name: IsProjectHuddleMailEnabled :one
-- Whether the project has opted in to the Huddle Mail built-in MCP server
-- (IMM-2754). No row is off.
SELECT EXISTS (SELECT 1 FROM project_huddle_mail WHERE project_id = sqlc.arg(project_id)) AS enabled;

-- name: EnableProjectHuddleMail :exec
-- Opts a project in; a second call keeps the first one's author and time.
INSERT INTO project_huddle_mail (project_id, enabled_by)
VALUES (sqlc.arg(project_id), sqlc.arg(enabled_by))
ON CONFLICT (project_id) DO NOTHING;

-- name: DisableProjectHuddleMail :execrows
DELETE FROM project_huddle_mail WHERE project_id = sqlc.arg(project_id);

-- name: GetHuddleMailRecipient :one
-- The user an address belongs to, as the users table stores it. A user whose
-- sign-in did not say the address was verified has an empty email, and a
-- blocked user is not mailed, so neither is a match. Case is ignored; when
-- two subjects share an address the first by subject answers. No rows: not a
-- Huddle user the tool may mail.
SELECT subject, email
FROM users
WHERE lower(email) = lower(sqlc.arg(email)::text)
  AND email <> ''
  AND blocked_at IS NULL
ORDER BY subject
LIMIT 1;

-- name: CountHuddleMailSendsBySession :one
SELECT count(*) FROM huddle_mail_sends
WHERE session_id = sqlc.arg(session_id) AND created_at > sqlc.arg(since);

-- name: CountHuddleMailSendsByOrganization :one
SELECT count(*) FROM huddle_mail_sends
WHERE organization_id = sqlc.arg(organization_id) AND created_at > sqlc.arg(since);

-- name: InsertHuddleMailSend :exec
INSERT INTO huddle_mail_sends (id, project_id, project_name, organization_id, session_id, sent_by, recipients, subject)
VALUES (sqlc.arg(id), sqlc.arg(project_id), sqlc.arg(project_name), sqlc.arg(organization_id), sqlc.arg(session_id), sqlc.arg(sent_by), sqlc.arg(recipients)::text[], sqlc.arg(subject));

-- name: SettleHuddleMailSend :exec
UPDATE huddle_mail_sends SET status = sqlc.arg(status), message_id = sqlc.arg(message_id) WHERE id = sqlc.arg(id);
