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

// The organization token queries and the token audit rows of migration 000058
// (IMM-2839, epic IMM-2836). They run only where HUDDLE_TEST_DATABASE_URL is
// set (CI).

// TestOrganizationTokenQueriesStayInTheirOrganization: the list shows an
// organization's own tokens only (not another organization's, not a
// project's, not the install's), a get or a revoke through another
// organization or a project's token id is no row, and a revoke keeps the
// first revoked_at.
func TestOrganizationTokenQueriesStayInTheirOrganization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	orgA, orgB := tokenUUID(t, 0x31), tokenUUID(t, 0x32)
	for _, o := range []struct {
		id   [16]byte
		slug string
	}{{orgA.Bytes, "tok-a"}, {orgB.Bytes, "tok-b"}} {
		if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, $2, $2, 'u1')`, o.id, o.slug); err != nil {
			t.Fatal(err)
		}
	}
	proj := tokenUUID(t, 0x33)
	newProject(t, pool, proj, "tok-proj")
	now := time.Now()
	mint := func(target TokenTarget, name string, perms []string, expires time.Time) sqlc.ProjectToken {
		t.Helper()
		_, row, err := MintTokenWith(ctx, q, target, name, "", perms, "u1", expires, now)
		if err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		return row
	}
	a1 := mint(OrganizationTokenTarget(orgA), "one", nil, time.Time{})
	a2 := mint(OrganizationTokenTarget(orgA), "two", []string{"Projects: Create"}, time.Time{})
	b1 := mint(OrganizationTokenTarget(orgB), "one", nil, time.Time{})
	p1 := mint(ProjectTokenTarget(proj), "one", nil, time.Time{})
	i1 := mint(InstallTokenTarget(), "one", []string{"Users: Read"}, now.Add(time.Hour))

	list, err := q.ListOrganizationTokens(ctx, orgA)
	if err != nil || len(list) != 2 || list[0].ID != a2.ID || list[1].ID != a1.ID {
		t.Fatalf("list of A = %+v, %v; want %s then %s", list, err, a2.ID, a1.ID)
	}
	if len(list[0].Permissions) != 1 || list[0].Permissions[0] != "Projects: Create" || list[0].OrganizationID != orgA {
		t.Errorf("listed row = %+v", list[0])
	}
	if got, err := q.GetOrganizationToken(ctx, sqlc.GetOrganizationTokenParams{ID: a1.ID, OrganizationID: orgA}); err != nil || got.Name != "one" || got.Role != AgentClientRole {
		t.Errorf("get = %+v, %v", got, err)
	}
	for name, id := range map[string]pgtype.UUID{"another organization's token": b1.ID, "a project token": p1.ID, "an install token": i1.ID} {
		if _, err := q.GetOrganizationToken(ctx, sqlc.GetOrganizationTokenParams{ID: id, OrganizationID: orgA}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("get of %s through A = %v, want no rows", name, err)
		}
		if n, err := q.RevokeOrganizationToken(ctx, sqlc.RevokeOrganizationTokenParams{ID: id, OrganizationID: orgA}); err != nil || n != 0 {
			t.Errorf("revoke of %s through A = %d, %v; want 0", name, n, err)
		}
	}
	if n, err := q.RevokeOrganizationToken(ctx, sqlc.RevokeOrganizationTokenParams{ID: a1.ID, OrganizationID: orgA}); err != nil || n != 1 {
		t.Fatalf("revoke = %d, %v; want 1", n, err)
	}
	first, _ := q.ListOrganizationTokens(ctx, orgA)
	if n, err := q.RevokeOrganizationToken(ctx, sqlc.RevokeOrganizationTokenParams{ID: a1.ID, OrganizationID: orgA}); err != nil || n != 0 {
		t.Errorf("second revoke = %d, %v; want 0", n, err)
	}
	again, _ := q.ListOrganizationTokens(ctx, orgA)
	if !again[1].RevokedAt.Valid || !again[1].RevokedAt.Time.Equal(first[1].RevokedAt.Time) {
		t.Errorf("second revoke moved revoked_at: %v then %v", first[1].RevokedAt, again[1].RevokedAt)
	}
	// None of the refused revokes touched the others.
	for name, id := range map[string]pgtype.UUID{"B's": b1.ID, "the project's": p1.ID, "the install's": i1.ID} {
		var revoked bool
		if err := pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM project_tokens WHERE id = $1`, id).Scan(&revoked); err != nil || revoked {
			t.Errorf("%s token was revoked through A (%v)", name, err)
		}
	}
	// The project query does not see an organization token either.
	if _, err := q.GetProjectTokenInProject(ctx, sqlc.GetProjectTokenInProjectParams{ID: a2.ID, ProjectID: proj}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("a project's lookup found an organization token: %v", err)
	}
	if got, err := q.GetProjectTokenInProject(ctx, sqlc.GetProjectTokenInProjectParams{ID: p1.ID, ProjectID: proj}); err != nil || got.Name != "one" {
		t.Errorf("project lookup = %+v, %v", got, err)
	}
}

// TestTokenAuditMigration: 000058 lets both audit tables take kind token with
// the actions create, revoke and rotate, refuses what it should still
// refuse, and its down migration removes those rows and restores the schema.
func TestTokenAuditMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000058")
	if n < 50 {
		t.Fatalf("%d migrations before 000058, want at least 50; the control is broken", n)
	}
	sigBefore := schemaSignature(t, pool)
	seedDefaultOrganization(t, pool)
	const proj = "ffffffff-0000-4000-8000-0000000000e2"
	if _, err := pool.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'PA', 'u1', false, $2)`, proj, DefaultOrganizationID); err != nil {
		t.Fatal(err)
	}
	insProject := func(kind, action string) error {
		_, err := pool.Exec(ctx, `INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', $2, $3, 'ci (Agent Client)')`, proj, kind, action)
		return err
	}
	insOrg := func(kind, action string) error {
		_, err := pool.Exec(ctx, `INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', $2, $3, 'ci (Agent Client)')`, DefaultOrganizationID, kind, action)
		return err
	}
	if insProject("token", "create") == nil || insOrg("token", "create") == nil {
		t.Fatal("kind token was accepted before the migration; the control is broken")
	}
	up := migrationSection(t, "000058_token_audit.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)
	for _, action := range []string{"create", "revoke", "rotate"} {
		if err := insProject("token", action); err != nil {
			t.Errorf("project audit refused token/%s: %v", action, err)
		}
		if err := insOrg("token", action); err != nil {
			t.Errorf("organization audit refused token/%s: %v", action, err)
		}
	}
	if err := insOrg("project", "create"); err != nil {
		t.Errorf("organization audit refused project/create: %v", err)
	}
	if err := insProject("project", "create"); err == nil {
		t.Error("project audit took kind project, which only the organization audit has")
	}
	for name, err := range map[string]error{
		"project: unknown kind":          insProject("tokens", "create"),
		"organization: unknown kind":     insOrg("tokens", "create"),
		"organization: enable on a kind": insOrg("token", "enable"),
	} {
		if err == nil {
			t.Errorf("the table took a row it must refuse: %s", name)
		}
	}
	// What the tables took before, they still take.
	for _, c := range [][2]string{{"secret", "set"}, {"participant", "invite"}, {"session_model", "set"}, {"session_image", "set"}} {
		if err := insProject(c[0], c[1]); err != nil {
			t.Errorf("project audit refused %v: %v", c, err)
		}
	}
	for _, c := range [][2]string{{"instructions", "set"}, {"email", "delete"}, {"mcp_server", "set"}} {
		if err := insOrg(c[0], c[1]); err != nil {
			t.Errorf("organization audit refused %v: %v", c, err)
		}
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000058_token_audit.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than before:\n%s", diff)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM project_audit_events WHERE kind = 'token') + (SELECT count(*) FROM organization_audit_events WHERE kind = 'token')`).Scan(&left); err != nil || left != 0 {
		t.Errorf("down left %d token audit rows (%v)", left, err)
	}
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM project_audit_events) + (SELECT count(*) FROM organization_audit_events)`).Scan(&left); err != nil || left != 7 {
		t.Errorf("down left %d other audit rows, want the 7 earlier kinds (%v)", left, err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}
