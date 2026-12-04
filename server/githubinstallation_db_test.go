package server

import (
	"context"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The installation webhook's store over real Postgres (IMM-2982): clearing
// unbinds routing, a repeat or a stale installation id changes nothing, and
// every change writes one audit row.
func TestGitHubInstallationsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	const org = "55555555-5555-5555-5555-555555555555"
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-ghinst', 'x', 'system')`, org); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES (gen_random_uuid(), $1, 'github', '{"installation_id":42,"account_login":"acme"}'::jsonb, 'x')`, org); err != nil {
		t.Fatal(err)
	}
	s := NewGitHubInstallations(pool)
	audits := func() int {
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND actor = 'github-webhook'`, org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	cfg := func() string {
		var c string
		if err := pool.QueryRow(ctx, `SELECT config::text FROM organization_integrations WHERE organization_id = $1`, org).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}

	// A stale installation id does nothing.
	if ch, err := s.ClearInstallation(ctx, org, "41"); err != nil || ch || audits() != 0 {
		t.Fatalf("stale clear: changed=%v err=%v audits=%d", ch, err, audits())
	}
	if ch, err := s.SetSuspended(ctx, org, "42", false); err != nil || ch || audits() != 0 {
		t.Fatalf("unsuspend of a not-suspended installation: changed=%v err=%v audits=%d", ch, err, audits())
	}
	if ch, err := s.SetSuspended(ctx, org, "42", true); err != nil || !ch || audits() != 1 {
		t.Fatalf("suspend: changed=%v err=%v audits=%d", ch, err, audits())
	}
	if ch, err := s.SetSuspended(ctx, org, "42", true); err != nil || ch || audits() != 1 {
		t.Fatalf("repeat suspend: changed=%v err=%v audits=%d", ch, err, audits())
	}
	if ch, err := s.SetSuspended(ctx, org, "42", false); err != nil || !ch || audits() != 2 {
		t.Fatalf("unsuspend: changed=%v err=%v audits=%d", ch, err, audits())
	}
	if ch, err := s.ClearInstallation(ctx, org, "42"); err != nil || !ch || audits() != 3 {
		t.Fatalf("clear: changed=%v err=%v audits=%d", ch, err, audits())
	}
	if c := cfg(); c != `{}` {
		t.Errorf("config after clear = %s, want {}", c)
	}
	if ch, err := s.ClearInstallation(ctx, org, "42"); err != nil || ch || audits() != 3 {
		t.Fatalf("repeat clear: changed=%v err=%v audits=%d", ch, err, audits())
	}
	// The cleared installation no longer routes.
	if _, err := sqlc.New(pool).GetGitHubIntegrationByInstallation(ctx, "42"); err == nil {
		t.Error("a cleared installation still routes")
	}
}
