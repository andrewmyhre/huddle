-- Session participants (IMM-2606, migration 000028). user_id is a
-- person's OIDC subject. Every change that is audited writes its
-- project_audit_events row (kind participant) in the same statement, so the
-- two cannot part.

-- name: GetSessionParticipant :one
-- No rows: the person has no row, which is not a participant.
SELECT session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
FROM session_participants
WHERE session_id = sqlc.arg(session_id) AND user_id = sqlc.arg(user_id);

-- name: ListSessionParticipants :many
-- The people in a session now: the owner, the joined and the invited,
-- the owner first, then the joined by when they joined, then the invited by
-- when they were invited. A person who left or declined is not listed.
SELECT session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
FROM session_participants
WHERE session_id = sqlc.arg(session_id) AND state IN ('joined', 'invited')
ORDER BY (role = 'owner') DESC, (state = 'joined') DESC, COALESCE(joined_at, invited_at), user_id;

-- name: InviteSessionParticipant :one
-- Invites a person, or invites them again when they left or declined. No
-- rows: they already have a live row (owner, joined or invited), which is
-- left as it is and not audited. invite_message_n is the message whose
-- mention invited them, NULL for an invitation made directly.
WITH up AS (
    INSERT INTO session_participants AS p (session_id, user_id, role, state, invited_by, invite_message_n)
    VALUES (sqlc.arg(session_id), sqlc.arg(user_id), 'participant', 'invited', sqlc.arg(invited_by), sqlc.narg(invite_message_n))
    ON CONFLICT (session_id, user_id) DO UPDATE
    SET state = 'invited', invited_by = EXCLUDED.invited_by, invited_at = now(),
        joined_at = NULL, left_at = NULL, invite_message_n = EXCLUDED.invite_message_n
    WHERE p.state IN ('left', 'dismissed')
    RETURNING session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(invited_by)::text, 'participant', 'invite',
           left('conversation ' || up.session_id::text || ': ' || up.user_id, 200)
    FROM up
)
SELECT up.session_id, up.user_id, up.role, up.state, up.invited_by, up.invited_at, up.joined_at, up.left_at, up.invite_message_n FROM up;

-- name: JoinSession :one
-- The person accepts their invitation. No rows: they have none open.
WITH up AS (
    UPDATE session_participants AS p
    SET state = 'joined', joined_at = now(), left_at = NULL
    WHERE p.session_id = sqlc.arg(session_id) AND p.user_id = sqlc.arg(user_id) AND p.state = 'invited'
    RETURNING session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, up.user_id, 'participant', 'join',
           left('conversation ' || up.session_id::text || ': ' || up.user_id, 200)
    FROM up
)
SELECT up.session_id, up.user_id, up.role, up.state, up.invited_by, up.invited_at, up.joined_at, up.left_at, up.invite_message_n FROM up;

-- name: DismissSessionInvitation :one
-- The person declines their invitation. No rows: they have none open.
WITH up AS (
    UPDATE session_participants AS p
    SET state = 'dismissed'
    WHERE p.session_id = sqlc.arg(session_id) AND p.user_id = sqlc.arg(user_id) AND p.state = 'invited'
    RETURNING session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, up.user_id, 'participant', 'dismiss',
           left('conversation ' || up.session_id::text || ': ' || up.user_id, 200)
    FROM up
)
SELECT up.session_id, up.user_id, up.role, up.state, up.invited_by, up.invited_at, up.joined_at, up.left_at, up.invite_message_n FROM up;

-- name: LeaveSession :one
-- A joined participant leaves. No rows: they are not a joined participant,
-- or they are the owner, who cannot leave.
WITH up AS (
    UPDATE session_participants AS p
    SET state = 'left', left_at = now()
    WHERE p.session_id = sqlc.arg(session_id) AND p.user_id = sqlc.arg(user_id)
      AND p.role = 'participant' AND p.state = 'joined'
    RETURNING session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, up.user_id, 'participant', 'leave',
           left('conversation ' || up.session_id::text || ': ' || up.user_id, 200)
    FROM up
)
SELECT up.session_id, up.user_id, up.role, up.state, up.invited_by, up.invited_at, up.joined_at, up.left_at, up.invite_message_n FROM up;

-- name: RemoveSessionParticipant :one
-- Removes a participant, or cancels an invitation: the row is deleted, so
-- a later invitation starts afresh. actor is who did it. No rows: the
-- person has no row, or is the owner, who cannot be removed. The row is
-- returned as it was, so the handler can tell a removal from a
-- cancellation.
WITH gone AS (
    DELETE FROM session_participants AS p
    WHERE p.session_id = sqlc.arg(session_id) AND p.user_id = sqlc.arg(user_id) AND p.role = 'participant'
    RETURNING session_id, user_id, role, state, invited_by, invited_at, joined_at, left_at, invite_message_n
), audit AS (
    INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
    SELECT sqlc.arg(audit_id)::uuid, sqlc.arg(project_id)::uuid, sqlc.arg(actor)::text, 'participant', 'remove',
           left('conversation ' || gone.session_id::text || ': ' || gone.user_id, 200)
    FROM gone
)
SELECT gone.session_id, gone.user_id, gone.role, gone.state, gone.invited_by, gone.invited_at, gone.joined_at, gone.left_at, gone.invite_message_n FROM gone;

-- name: InsertSessionMentions :exec
-- Records the people message n mentioned. A repeat changes nothing.
INSERT INTO session_message_mentions (session_id, n, user_id)
SELECT sqlc.arg(session_id), sqlc.arg(n), u
FROM unnest(sqlc.arg(user_ids)::text[]) AS u
ON CONFLICT DO NOTHING;

-- name: ListSessionMentions :many
-- The mentions of a session's messages, by message and person.
SELECT session_id, n, user_id
FROM session_message_mentions
WHERE session_id = sqlc.arg(session_id)
ORDER BY n, user_id;

-- name: ListSessionInvitations :many
-- The caller's open invitations (IMM-2609), newest first, with the session
-- and the message that mentioned them, when one did (cut to 500 characters
-- by the caller's handler). Limited to the projects the caller still reads
-- sessions in, by the same readable set as ListActivity, so an
-- invitation to a project they have left the team of is not listed.
-- participant_count is as in ListActivity (IMM-2713).
SELECT c.id AS session_id, c.project_id, c.title, c.status,
       p.slug AS project_slug, p.name AS project_name,
       o.id AS organization_id, o.slug AS organization_slug, o.name AS organization_name,
       cp.invited_by, cp.invited_at, COALESCE(m.prompt, '')::text AS message,
       ((SELECT count(*) FROM session_participants sp WHERE sp.session_id = c.id AND sp.state IN ('invited', 'joined')) + CASE WHEN EXISTS (SELECT 1 FROM session_participants so WHERE so.session_id = c.id AND so.role = 'owner') THEN 0 ELSE 1 END)::int AS participant_count
FROM session_participants cp
JOIN sessions c ON c.id = cp.session_id
JOIN projects p ON p.id = c.project_id
JOIN organizations o ON o.id = p.organization_id
LEFT JOIN session_messages m ON m.session_id = cp.session_id AND m.n = cp.invite_message_n
WHERE cp.user_id = sqlc.arg(user_id) AND cp.state = 'invited'
  AND (sqlc.arg(all_projects)::bool
       OR p.organization_id = ANY (sqlc.arg(readable_organization_ids)::uuid[])
       OR c.project_id = ANY (sqlc.arg(readable_project_ids)::uuid[]))
ORDER BY cp.invited_at DESC, c.id
LIMIT sqlc.arg(row_limit);
