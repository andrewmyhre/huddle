package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The route over the real queries (IMM-2997): routing through the partial
// unique indexes, the replay table and its sweep. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestIntegrationEventsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	for _, r := range []struct{ id, kind, cfg string }{
		{"22222222-2222-2222-2222-222222222222", "github", `{"installation_id":"42"}`},
		{"33333333-3333-3333-3333-333333333333", "slack", `{"team_id":"T1"}`},
	} {
		if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, $2, $2, 'system')`, r.id, "org-"+r.kind); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES (gen_random_uuid(), $1, $2, $3::jsonb, 'x')`, r.id, r.kind, r.cfg); err != nil {
			t.Fatal(err)
		}
	}
	// A disabled binding routes nowhere.
	if _, err := pool.Exec(ctx, `UPDATE organization_integrations SET enabled = false WHERE kind = 'slack'`); err != nil {
		t.Fatal(err)
	}

	gh, err := q.GetGitHubIntegrationByInstallation(ctx, "42")
	if err != nil || uuidString(gh.OrganizationID) != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("github lookup = %v, %v", gh, err)
	}
	if _, err := q.GetGitHubIntegrationByInstallation(ctx, "43"); err == nil {
		t.Error("an unbound installation id routed")
	}
	if _, err := q.GetSlackIntegrationByTeam(ctx, "T1"); err == nil {
		t.Error("a disabled slack integration routed")
	}

	// The whole route over this store: a delivery, its replay, then a sweep.
	g := newEvRig(t, q)
	b := evBody("42")
	for i := 0; i < 2; i++ {
		if rec := g.post("github", b, sign(b), "d-pg"); rec.Code != http.StatusOK {
			t.Fatalf("delivery %d: status %d: %s", i, rec.Code, rec.Body)
		}
	}
	if len(g.recv.handled) != 1 || g.recv.handled[0].Org != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("handled = %+v, want one event for the github organization", g.recv.handled)
	}
	// The same delivery id under another kind is a different key.
	n, err := q.MarkIntegrationEventSeen(ctx, sqlc.MarkIntegrationEventSeenParams{Kind: "slack", DeliveryKey: "d-pg"})
	if err != nil || n != 1 {
		t.Fatalf("the same id under another kind = %d, %v, want a new row", n, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE integration_event_seen SET received_at = now() - interval '8 days' WHERE kind = 'github'`); err != nil {
		t.Fatal(err)
	}
	gone, err := q.ExpireIntegrationEventsSeen(ctx, IntegrationEventRetention.Seconds())
	if err != nil || gone != 1 {
		t.Fatalf("sweep removed %d, %v, want the 8-day-old github row only", gone, err)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM integration_event_seen`).Scan(&left); err != nil || left != 1 {
		t.Fatalf("rows left = %d, %v, want the slack row", left, err)
	}
}
