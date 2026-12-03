-- name: UpsertUser :exec
-- Records a sign-in (IMM-2202): a first one inserts the row; a later one
-- replaces name, email and picture with the ID token's and moves last_seen,
-- keeping first_seen. An empty claim replaces a stored one too: an email
-- Google no longer says is verified must not stay shown.
INSERT INTO users (subject, name, email, picture)
VALUES (sqlc.arg(subject), sqlc.arg(name), sqlc.arg(email), sqlc.arg(picture))
ON CONFLICT (subject) DO UPDATE SET
    name      = excluded.name,
    email     = excluded.email,
    picture   = excluded.picture,
    last_seen = now();

-- name: GetUsersBySubject :many
-- The directory rows for some subjects. A subject with no row (never signed
-- in, or a token:<name>) is simply not returned.
SELECT subject, name, email, picture, first_seen, last_seen, blocked_at, blocked_by
FROM users
WHERE subject = ANY(sqlc.arg(subjects)::text[])
ORDER BY subject;

-- name: IsSubjectBlocked :one
-- Whether a subject is blocked (IMM-2256). The sign-in gate reads this, not
-- the guard's cached copy: a block must hold on the very next sign-in, on
-- any replica. A subject with no row is not blocked.
SELECT EXISTS (SELECT 1 FROM users WHERE subject = sqlc.arg(subject) AND blocked_at IS NOT NULL) AS blocked;

-- name: ListBlockedSubjects :many
-- Every blocked subject, for the guard's in-memory set.
SELECT subject FROM users WHERE blocked_at IS NOT NULL ORDER BY subject;

-- name: BlockUser :one
-- Blocks a subject that has a row. A second block keeps the first one's time
-- and blocker, so blocking twice is the same as once. No row, no result.
UPDATE users
SET blocked_at = coalesce(blocked_at, now()),
    blocked_by = coalesce(blocked_by, sqlc.arg(blocked_by))
WHERE subject = sqlc.arg(subject)
RETURNING subject, name, email, picture, first_seen, last_seen, blocked_at, blocked_by;

-- name: UnblockUser :one
-- Clears a block. No row, no result; an unblocked subject stays unblocked.
UPDATE users
SET blocked_at = NULL, blocked_by = NULL
WHERE subject = sqlc.arg(subject)
RETURNING subject, name, email, picture, first_seen, last_seen, blocked_at, blocked_by;

-- name: ListUsersPage :many
-- The directory for the Admin, by subject, after the subject the last page
-- ended on (empty for the first page).
SELECT subject, name, email, picture, first_seen, last_seen, blocked_at, blocked_by
FROM users
WHERE subject > sqlc.arg(after)::text
ORDER BY subject
LIMIT sqlc.arg(page_size)::int;
