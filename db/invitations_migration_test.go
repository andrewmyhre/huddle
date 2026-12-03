package db

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Migration 000032 (IMM-2248): organization_invitations.

// otherOrgInserted adds a second organization and returns its id.
func otherOrgInserted(t *testing.T, pool interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}) string {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO organizations (id, slug, name, created_by) VALUES ('`+otherOrg+`', 'other', 'Other', 'u1')`); err != nil {
		t.Fatalf("second organization: %v", err)
	}
	return otherOrg
}

// TestInvitationsMigrationConstraints: each constraint refuses the row only
// it can refuse.
func TestInvitationsMigrationConstraints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)
	migrateUp(t, cfg)
	const (
		orgA = "55555555-5555-4555-8555-555555555555"
		a    = "11111111-1111-4111-8111-111111111111"
		b    = "22222222-2222-4222-8222-222222222222"
		c    = "33333333-3333-4333-8333-333333333333"
		p    = "44444444-4444-4444-8444-444444444444" // a project in orgA
	)
	for _, q := range []string{
		`INSERT INTO organizations (id, slug, name, created_by) VALUES ('` + orgA + `', 'alpha', 'Alpha', 'u1')`,
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ('` + p + `', 'web', 'Web', 'u1', false, '` + orgA + `')`,
	} {
		if _, err := pool.Exec(ctx, q); err != nil {
			t.Fatalf("fixture: %v", err)
		}
	}
	insert := func(id, org, project, email, role, invitedBy, created, expires string) error {
		proj := "NULL"
		if project != "" {
			proj = "'" + project + "'"
		}
		_, err := pool.Exec(ctx, `INSERT INTO organization_invitations (id, organization_id, project_id, email, role, invited_by, created_at, expires_at)
			VALUES ('`+id+`', '`+org+`', `+proj+`, '`+email+`', '`+role+`', '`+invitedBy+`', `+created+`, `+expires+`)`)
		return err
	}
	const now, later, earlier = "now()", "now() + interval '14 days'", "now() - interval '1 day'"
	if err := insert(a, orgA, "", "a@example.com", "Contributor", "u1", now, later); err != nil {
		t.Fatalf("valid organization invitation: %v", err)
	}
	if err := insert(b, orgA, p, "a@example.com", "Contributor", "u1", now, later); err != nil {
		t.Fatalf("the same email and role in a project of the organization: %v", err)
	}
	for _, tc := range []struct {
		name, wantErr string
		err           error
	}{
		{"duplicate with a NULL project", "organization_invitations_pending_key", insert(c, orgA, "", "a@example.com", "Contributor", "u1", now, later)},
		{"duplicate in the project", "organization_invitations_pending_key", insert(c, orgA, p, "a@example.com", "Contributor", "u1", now, later)},
		{"upper-case email", "organization_invitations_email_check", insert(c, orgA, "", "A@example.com", "Contributor", "u1", now, later)},
		{"padded email", "organization_invitations_email_check", insert(c, orgA, "", " a2@example.com", "Contributor", "u1", now, later)},
		{"no at sign", "organization_invitations_email_check", insert(c, orgA, "", "nobody", "Contributor", "u1", now, later)},
		{"empty local part", "organization_invitations_email_check", insert(c, orgA, "", "@example.com", "Contributor", "u1", now, later)},
		{"empty role", "organization_invitations_role_check", insert(c, orgA, "", "r@example.com", "", "u1", now, later)},
		{"empty inviter", "organization_invitations_invited_by_check", insert(c, orgA, "", "r@example.com", "Contributor", "", now, later)},
		{"expiry not after creation", "organization_invitations_check", insert(c, orgA, "", "r@example.com", "Contributor", "u1", now, earlier)},
		{"unknown organization", "organization_invitations_organization_id_fkey", insert(c, b, "", "r@example.com", "Contributor", "u1", now, later)},
		{"project of another organization", "organization_invitations_project_id_organization_id_fkey", insert(c, otherOrgInserted(t, pool), p, "r@example.com", "Contributor", "u1", now, later)},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), tc.wantErr) {
			t.Errorf("%s: error %v, want one naming %s", tc.name, tc.err, tc.wantErr)
		}
	}

	// Deleting a project, then the organization, takes its invitations.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = '`+p+`'`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_invitations`).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d invitations after deleting the project (%v), want 1: the project's went, the organization's stayed", n, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM organizations WHERE id = '`+orgA+`'`); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_invitations`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d invitations after deleting the organization (%v), want 0", n, err)
	}

}
