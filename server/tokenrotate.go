package server

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Token rotation (IMM-2842, decision 7 of epic IMM-2836). One core serves the
// project, organization and install routes, so the rules cannot differ by
// scope:
//
//   - The replacement is minted through db.MintTokenWith, so the install
//     token's 365 day cap, the allow-lists and the name pattern apply as they
//     do to any mint.
//   - A token is rotated once: rotated_at and replaced_by are written with
//     the grace, under the row lock, and a second rotation is 409 (rotate the
//     replacement). Two concurrent rotations leave one replacement.
//   - It keeps the old token's scope, target, role and permission set. Its
//     name is the old name plus "-2", or the first "-N" the scope does not
//     yet have; a replacement's own name drops its "-N" first (a-2 gives a-3). Names stay unique in their scope
//     while the old token lives, with no schema change: the old row simply
//     keeps its own name.
//   - It expires after the same lifetime the old token had (its expires_at
//     minus its created_at), counted from now, or never when the old token
//     never expired. An install token always has an expiry, so its
//     replacement does too. A token already in a grace period was rotated, so
//     rotating it is 409 (its lifetime is now short); rotate its replacement.
//   - The old token keeps working until the grace ends and is then refused
//     like any expired token. Its expires_at becomes the earlier of now plus
//     the grace and its own: a grace never extends an expiry.
//   - A revoked token cannot be rotated (409). An expired one can, if it was
//     not rotated: its expiry is left alone and the replacement is minted.
//     Revoking a rotated original ends only that row; its replacement stays
//     live (the revoke queries never follow replaced_by).
//   - A caller that is not a signed-in user is refused by every handler, so a
//     token never rotates a token, whatever a route's permission says.
//   - The change and its audit row (action rotate) are one transaction, for
//     the scopes that have one; the install route records its row after the
//     commit, like its create and revoke.

// TokenRotationGrace is how long the old token keeps working after a
// rotation.
const TokenRotationGrace = 24 * time.Hour

// maxRotationNameTries bounds the search for a free replacement name.
const maxRotationNameTries = 50

// tokenRotateQueries is what a rotation reads and writes.
// *sqlc.Queries (on a transaction) is one.
type tokenRotateQueries interface {
	db.ProjectTokenQueries
	GetTokenForRotation(ctx context.Context, arg sqlc.GetTokenForRotationParams) (sqlc.GetTokenForRotationRow, error)
	TokenNameTaken(ctx context.Context, arg sqlc.TokenNameTakenParams) (bool, error)
	EndRotatedToken(ctx context.Context, arg sqlc.EndRotatedTokenParams) (int64, error)
}

// errRotateAlready is the 409 for a token that was already rotated.
func errRotateAlready() error {
	return huma.Error409Conflict("the token was already rotated; rotate its replacement")
}

// errRotateRevoked is the 409 for a token that is already revoked.
func errRotateRevoked() error {
	return huma.Error409Conflict("the token is revoked and cannot be rotated: create a new one")
}

// rotation is what a rotation did.
type rotation struct {
	Secret string
	// New is the replacement, Old the token it replaces with its new expiry.
	New sqlc.ProjectToken
	Old sqlc.ProjectToken
}

// graceDeadline is when a rotated token must stop working: now plus the
// grace, or its own expiry when that is sooner. It never returns a time later
// than the token's own expiry.
func graceDeadline(expiresAt pgtype.Timestamptz, now time.Time) time.Time {
	d := now.Add(TokenRotationGrace)
	if expiresAt.Valid && expiresAt.Time.Before(d) {
		return expiresAt.Time
	}
	return d
}

// rotateToken replaces token id of target, as actor, at now. check, if not
// nil, is called with the locked old row before anything is written, to
// refuse it (the ceiling). The returned errors are shaped for the caller:
// huma 404 for a token the target does not have, 409 for a revoked one or a
// name that cannot be made unique, and db's mint errors untouched (422).
func rotateToken(ctx context.Context, q tokenRotateQueries, target db.TokenTarget, id pgtype.UUID, actor string, now time.Time,
	check func(sqlc.GetTokenForRotationRow) error) (*rotation, error) {
	old, err := q.GetTokenForRotation(ctx, sqlc.GetTokenForRotationParams{
		ID: id, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID, CreatedBy: userSubjectText(target)})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errNoSuchToken()
	} else if err != nil {
		return nil, err
	}
	if old.RevokedAt.Valid {
		return nil, errRotateRevoked()
	}
	if old.RotatedAt.Valid {
		return nil, errRotateAlready()
	}
	if check != nil {
		if err := check(old); err != nil {
			return nil, err
		}
	}
	name, err := freeRotationName(ctx, q, target, old.Name, old.PredecessorName)
	if err != nil {
		return nil, err
	}
	var role string
	var perms []string
	if old.Role == db.CustomTokenRole {
		// A chosen set: MintTokenWith takes it with no role. A nil set would
		// read as a role, so an empty stored set stays empty, not nil.
		perms = append([]string{}, old.Permissions...)
	} else {
		role = old.Role
	}
	var expires time.Time
	if old.ExpiresAt.Valid {
		life := old.ExpiresAt.Time.Sub(old.CreatedAt.Time)
		// Clock skew between this server and the database can put the old
		// lifetime a moment over the cap it was minted under.
		if target.Scope == db.TokenScopeInstall && life > db.InstallTokenMaxLifetime {
			life = db.InstallTokenMaxLifetime
		}
		if target.Scope == db.TokenScopeUser && life > db.PersonalTokenMaxLifetime {
			life = db.PersonalTokenMaxLifetime
		}
		expires = now.Add(life)
	}
	secret, repl, err := db.MintTokenWith(ctx, q, target, name, role, perms, actor, expires, now)
	if err != nil {
		return nil, err
	}
	deadline := graceDeadline(old.ExpiresAt, now)
	n, err := q.EndRotatedToken(ctx, sqlc.EndRotatedTokenParams{
		RotatedAt: pgtype.Timestamptz{Time: now, Valid: true}, ReplacedBy: repl.ID,
		ID: id, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID, CreatedBy: userSubjectText(target),
		Deadline: pgtype.Timestamptz{Time: deadline, Valid: true}})
	if err != nil {
		return nil, err
	}
	if n != 1 {
		// The row was locked, live and not yet rotated a moment ago:
		// failing rolls the replacement back rather than leave two live
		// tokens.
		return nil, errors.New("rotate: the old token's expiry was not updated")
	}
	return &rotation{Secret: secret, New: repl, Old: sqlc.ProjectToken{
		ID: old.ID, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID, Name: old.Name,
		Role: old.Role, Permissions: old.Permissions, CreatedBy: old.CreatedBy, CreatedAt: old.CreatedAt,
		ExpiresAt: pgtype.Timestamptz{Time: deadline, Valid: true}, RotatedAt: pgtype.Timestamptz{Time: now, Valid: true}, ReplacedBy: repl.ID}}, nil
}

// rotationBase splits a token's name into the base its replacements are
// named from and the suffix number to start after. A token that is itself a
// replacement (predecessor is its predecessor's name, set only through the
// rotated_at link) and ends in -N is named from what comes before the -N, so
// rotating "a-2" gives "a-3", not "a-2-2". A token nobody replaced keeps its
// whole name as the base, so a name that merely ends in a number
// ("build-2024") becomes "build-2024-2".
func rotationBase(name, predecessor string) (base string, last int) {
	if predecessor == "" {
		return name, 1
	}
	i := strings.LastIndex(name, "-")
	if i <= 0 {
		return name, 1
	}
	n, err := strconv.Atoi(name[i+1:])
	if err != nil || n < 2 {
		return name, 1
	}
	return name[:i], n
}

// freeRotationName is base-N for the first N after the token's own suffix
// that target does not have (N starts at 2). A name too long for the pattern
// is the mint's 422 (db returns ErrProjectTokenName); no free name within the
// bound is a 409.
func freeRotationName(ctx context.Context, q tokenRotateQueries, target db.TokenTarget, name, predecessor string) (string, error) {
	base, last := rotationBase(name, predecessor)
	for n := last + 1; n < last+1+maxRotationNameTries; n++ {
		cand := base + "-" + strconv.Itoa(n)
		taken, err := q.TokenNameTaken(ctx, sqlc.TokenNameTakenParams{
			Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID, CreatedBy: userSubjectText(target), Name: cand})
		if err != nil {
			return "", err
		}
		if !taken {
			return cand, nil
		}
	}
	return "", huma.Error409Conflict("this token has been rotated too many times to pick a free name; revoke the old replacements first")
}

// userSubjectText is the created_by filter of a rotation's queries: the user a
// personal token acts as (IMM-2871), NULL (no filter) for every other scope.
func userSubjectText(target db.TokenTarget) pgtype.Text {
	return pgtype.Text{String: target.UserSubject, Valid: target.UserSubject != ""}
}
