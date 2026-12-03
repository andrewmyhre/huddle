package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestChangeSessionModel (IMM-2716): the choice and its audit row are one
// statement, fenced on the generation and the choice read, only for a session
// with no harness, and updated_at stays.
func TestChangeSessionModel(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999999")
	newProject(t, pool, project, "test")
	provider := testUUID(t, "11111111-1111-4111-8111-111111111111")
	if _, err := pool.Exec(ctx,
		`INSERT INTO providers (id, name, kind, base_url, organization_id)
		 VALUES ($1, 'Second', 'anthropic_api_key', 'https://api.anthropic.com', '00000000-0000-4000-8000-000000000001')`, provider); err != nil {
		t.Fatalf("insert provider: %v", err)
	}
	id := testUUID(t, "22222222-2222-4222-8222-222222222222")
	createConversation(t, q, pool, id, project, "stopped")
	before, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	args := func(audit string) sqlc.ChangeSessionModelParams {
		return sqlc.ChangeSessionModelParams{ProviderID: provider, ProviderName: "Second", Model: "m2", ID: id,
			Generation: before.Generation, OldProviderID: before.ProviderID, OldModel: before.Model,
			AuditID: testUUID(t, audit), ChangedBy: "u2", OldLabel: "p/m"}
	}
	audits := func() (n int, subject, actor string) {
		if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(max(subject), ''), coalesce(max(actor), '') FROM project_audit_events WHERE kind = 'session_model'`).Scan(&n, &subject, &actor); err != nil {
			t.Fatal(err)
		}
		return
	}

	// A stale generation and a moved choice are no row, and write nothing.
	stale := args("33333333-3333-4333-8333-333333333331")
	stale.Generation++
	if _, err := q.ChangeSessionModel(ctx, stale); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("stale generation = %v, want no rows", err)
	}
	moved := args("33333333-3333-4333-8333-333333333332")
	moved.OldModel = "other"
	if _, err := q.ChangeSessionModel(ctx, moved); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("moved choice = %v, want no rows", err)
	}
	if n, _, _ := audits(); n != 0 {
		t.Fatalf("a fenced write left %d audit rows", n)
	}

	got, err := q.ChangeSessionModel(ctx, args("33333333-3333-4333-8333-333333333333"))
	if err != nil {
		t.Fatalf("ChangeSessionModel: %v", err)
	}
	if got.Model != "m2" || got.ProviderName != "Second" || got.ProviderID != provider || !got.UpdatedAt.Time.Equal(before.UpdatedAt.Time) {
		t.Fatalf("answered %+v, want the second provider on m2 with updated_at unmoved", got)
	}
	if n, subject, actor := audits(); n != 1 || subject != "session "+id.String()+": p/m to Second/m2" || actor != "u2" {
		t.Fatalf("audit = %d %q by %q", n, subject, actor)
	}

	// A session with a harness (running) is not touched.
	running := testUUID(t, "22222222-2222-4222-8222-222222222223")
	createConversation(t, q, pool, running, project, "running")
	r, err := q.GetSession(ctx, running)
	if err != nil {
		t.Fatal(err)
	}
	p := args("33333333-3333-4333-8333-333333333334")
	p.ID, p.Generation, p.OldProviderID, p.OldModel = running, r.Generation, r.ProviderID, r.Model
	if _, err := q.ChangeSessionModel(ctx, p); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("running session = %v, want no rows", err)
	}
	if n, _, _ := audits(); n != 1 {
		t.Fatalf("a refused change wrote an audit row: %d", n)
	}
}

// TestChangeSessionModelOntoASubscription (IMM-2968): the same statement sets
// subscription_id (provider_id then NULL) for an idle session on a provider,
// and never touches a session that already has one.
func TestChangeSessionModelOntoASubscription(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	project := testUUID(t, "99999999-9999-4999-8999-999999999998")
	newProject(t, pool, project, "test-sub")
	sub := testUUID(t, "44444444-4444-4444-8444-444444444444")
	if _, err := pool.Exec(ctx, `INSERT INTO users (subject) VALUES ('owner-sub') ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO user_claude_subscriptions (id, owner_user_id, status) VALUES ($1, 'owner-sub', 'active')`, sub); err != nil {
		t.Fatalf("insert subscription: %v", err)
	}
	id := testUUID(t, "22222222-2222-4222-8222-222222222230")
	createConversation(t, q, pool, id, project, "idle")
	before, err := q.GetSession(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	args := sqlc.ChangeSessionModelParams{ProviderName: "Claude subscription", Model: "sonnet", SubscriptionID: sub, ID: id,
		Generation: before.Generation, OldProviderID: before.ProviderID, OldModel: before.Model,
		AuditID: testUUID(t, "55555555-5555-4555-8555-555555555551"), ChangedBy: "owner-sub", OldLabel: "p/m"}
	got, err := q.ChangeSessionModel(ctx, args)
	if err != nil {
		t.Fatalf("switch: %v", err)
	}
	if got.ProviderID.Valid || got.SubscriptionID != sub || got.Model != "sonnet" {
		t.Fatalf("answered %+v, want a subscription session with no provider", got)
	}
	stored, err := q.GetSession(ctx, id)
	if err != nil || stored.ProviderID.Valid || stored.SubscriptionID != sub {
		t.Fatalf("stored %+v (%v), want subscription_id set and provider_id NULL", stored, err)
	}

	// A session on a subscription is never changed here, even with the choice it has.
	again := args
	again.AuditID = testUUID(t, "55555555-5555-4555-8555-555555555552")
	again.Generation, again.OldProviderID, again.OldModel = stored.Generation, stored.ProviderID, stored.Model
	again.Model = "opus"
	if _, err := q.ChangeSessionModel(ctx, again); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("a subscription session was changed: %v", err)
	}
}
