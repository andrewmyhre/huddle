package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// The three rotation queries (IMM-2842) against Postgres, where CI runs them
// (HUDDLE_TEST_DATABASE_URL): the lookup and the name check see only the
// scope and target named, and a shortened expiry never moves later or onto a
// revoked row.
func TestTokenRotationQueries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	orgA, orgB := tokenUUID(t, 0x41), tokenUUID(t, 0x42)
	for _, o := range []struct {
		id   [16]byte
		slug string
	}{{orgA.Bytes, "rot-a"}, {orgB.Bytes, "rot-b"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, $2, $2, 'u1')`, o.id, o.slug); err != nil {
			t.Fatal(err)
		}
	}
	proj := tokenUUID(t, 0x43)
	newProject(t, pool, proj, "rot-proj")
	now := time.Now().Truncate(time.Second)
	mint := func(target TokenTarget, name string, perms []string, expires time.Time) sqlc.ProjectToken {
		t.Helper()
		_, row, err := MintTokenWith(ctx, q, target, name, "", perms, "u1", expires, now)
		if err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		return row
	}
	a := mint(OrganizationTokenTarget(orgA), "one", nil, now.Add(72*time.Hour))
	b := mint(OrganizationTokenTarget(orgB), "one", nil, time.Time{})
	p := mint(ProjectTokenTarget(proj), "one", nil, time.Time{})
	i := mint(InstallTokenTarget(), "one", []string{"Users: Read"}, now.Add(time.Hour))

	get := func(id pgtype.UUID, target TokenTarget) error {
		_, err := q.GetTokenForRotation(ctx, sqlc.GetTokenForRotationParams{ID: id, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID})
		return err
	}
	if err := get(a.ID, OrganizationTokenTarget(orgA)); err != nil {
		t.Errorf("get own = %v", err)
	}
	for name, c := range map[string]struct {
		id     pgtype.UUID
		target TokenTarget
	}{
		"another organization's token":     {b.ID, OrganizationTokenTarget(orgA)},
		"a project token":                  {p.ID, OrganizationTokenTarget(orgA)},
		"an install token":                 {i.ID, OrganizationTokenTarget(orgA)},
		"an organization token as install": {a.ID, InstallTokenTarget()},
		"an install token as project":      {i.ID, ProjectTokenTarget(proj)},
		"a project token as install":       {p.ID, InstallTokenTarget()},
	} {
		if err := get(c.id, c.target); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("get %s = %v, want no rows", name, err)
		}
	}

	// A name is taken per scope and target, so "one" is taken in each of
	// the four places and "two" in none.
	taken := func(target TokenTarget, name string) bool {
		ok, err := q.TokenNameTaken(ctx, sqlc.TokenNameTakenParams{Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, target := range []TokenTarget{OrganizationTokenTarget(orgA), OrganizationTokenTarget(orgB), ProjectTokenTarget(proj), InstallTokenTarget()} {
		if !taken(target, "one") || taken(target, "two") {
			t.Errorf("name check in %+v: one=%v two=%v", target, taken(target, "one"), taken(target, "two"))
		}
	}
	if taken(OrganizationTokenTarget(tokenUUID(t, 0x44)), "one") {
		t.Error("a name is taken in an organization that has no tokens")
	}

	// The expiry only moves earlier, a NULL gets the deadline, and the
	// rotation is recorded once.
	shorten := func(id pgtype.UUID, target TokenTarget, to time.Time, replacement pgtype.UUID) int64 {
		n, err := q.EndRotatedToken(ctx, sqlc.EndRotatedTokenParams{ID: id, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID,
			Deadline: pgtype.Timestamptz{Time: to, Valid: true}, RotatedAt: pgtype.Timestamptz{Time: now, Valid: true}, ReplacedBy: replacement})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	row := func(id pgtype.UUID, target TokenTarget) sqlc.GetTokenForRotationRow {
		r, err := q.GetTokenForRotation(ctx, sqlc.GetTokenForRotationParams{ID: id, Scope: string(target.Scope), ProjectID: target.ProjectID, OrganizationID: target.OrganizationID})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	ot := OrganizationTokenTarget(orgA)
	if shorten(a.ID, ot, now.Add(24*time.Hour), b.ID) != 1 || !row(a.ID, ot).ExpiresAt.Time.Equal(now.Add(24*time.Hour)) {
		t.Errorf("a later expiry was not shortened to the deadline: %v", row(a.ID, ot).ExpiresAt)
	}
	if r := row(a.ID, ot); !r.RotatedAt.Valid {
		t.Error("rotated_at was not recorded")
	}
	// The predecessor of the replacement is the rotated token.
	if r := row(b.ID, OrganizationTokenTarget(orgB)); r.PredecessorName != "one" {
		t.Errorf("predecessor of the replacement = %q, want one", r.PredecessorName)
	}
	// A second rotation of the same row writes nothing.
	if n := shorten(a.ID, ot, now.Add(time.Hour), p.ID); n != 0 || !row(a.ID, ot).ExpiresAt.Time.Equal(now.Add(24*time.Hour)) {
		t.Errorf("a second EndRotatedToken wrote (%d rows)", n)
	}
	soon := mint(ot, "soon", nil, now.Add(2*time.Hour))
	if shorten(soon.ID, ot, now.Add(24*time.Hour), p.ID) != 1 || !row(soon.ID, ot).ExpiresAt.Time.Equal(now.Add(2*time.Hour)) {
		t.Errorf("a later deadline moved the expiry: %v", row(soon.ID, ot).ExpiresAt)
	}
	pt := ProjectTokenTarget(proj)
	if shorten(p.ID, pt, now.Add(24*time.Hour), a.ID) != 1 || !row(p.ID, pt).ExpiresAt.Time.Equal(now.Add(24*time.Hour)) {
		t.Errorf("a token that never expired did not get the deadline: %v", row(p.ID, pt).ExpiresAt)
	}
	// Another scope's row is not touched through the wrong target.
	if n := shorten(b.ID, ot, now.Add(time.Hour), p.ID); n != 0 {
		t.Errorf("shortened another organization's token through A (%d rows)", n)
	}
	if n := shorten(i.ID, pt, now.Add(time.Minute), p.ID); n != 0 {
		t.Errorf("shortened an install token through a project target (%d rows)", n)
	}
	// A revoked row is not touched.
	if _, err := q.RevokeOrganizationToken(ctx, sqlc.RevokeOrganizationTokenParams{ID: b.ID, OrganizationID: orgB}); err != nil {
		t.Fatal(err)
	}
	if n := shorten(b.ID, OrganizationTokenTarget(orgB), now.Add(time.Hour), p.ID); n != 0 || row(b.ID, OrganizationTokenTarget(orgB)).ExpiresAt.Valid {
		t.Errorf("a revoked token's expiry was written (%d rows)", n)
	}
}
