package server

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The personal token routes over the real test Postgres (IMM-2871): the new
// queries only ever see scope = 'user' rows of the caller, the unique name
// index is per user (409 for the same user, accepted for another), a
// rotation is transactional and finds only the caller's token, and the
// migration's own CHECKs refuse what the API never sends. The rules are
// pinned in personaltokens_test.go on an in-memory store.
const (
	ptdbOrg  = "a8000000-0000-4000-8000-0000000000a1"
	ptdbProj = "a8000000-0000-4000-8000-0000000000a2"
)

func TestPersonalTokensOverPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	q := sqlc.New(pool)
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: mustUUID(t, ptdbOrg), Slug: "ptdb", Name: "ptdb", CreatedBy: "820000000000000000001"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: mustUUID(t, ptdbProj), Slug: "ptdb-p", Name: "p", CreatedBy: "820000000000000000001", OrganizationID: mustUUID(t, ptdbOrg)}); err != nil {
		t.Fatal(err)
	}
	api := NewPersonalTokenAPI(q, zap.NewNop()).WithPool(pool)
	const alice, bob = "820000000000000000001", "820000000000000000002"
	read := []string{db.PersonalScopeReadSessions}
	in := func(name string, scopes []string) *CreatePersonalTokenInput { return createIn(name, scopes, nil) }

	a, err := api.Create(asUser(alice), in("assistant", read))
	if err != nil {
		t.Fatalf("alice create: %v", err)
	}
	if _, err := api.Create(asUser(bob), in("assistant", read)); err != nil {
		t.Errorf("bob's token of the same name = %v, want accepted (names are per user)", err)
	}
	if _, err := api.Create(asUser(alice), in("assistant", read)); persStatus(err) != 409 {
		t.Errorf("alice's duplicate name = %d (%v), want 409", persStatus(err), err)
	}

	// The credential resolves to its user's row, hash only.
	row, err := q.GetProjectTokenBySecret(ctx, db.HashProjectToken(a.Body.Secret))
	if err != nil || row.Scope != "user" || row.CreatedBy != alice || row.Role != db.CustomTokenRole || len(row.Permissions) != 1 || row.ProjectID.Valid || row.OrganizationID.Valid {
		t.Fatalf("stored row = %+v, %v", row, err)
	}
	if usable, why := db.ProjectTokenUsable(row, time.Now()); !usable {
		t.Errorf("a new token is %s", why)
	}

	list, err := api.List(asUser(alice), nil)
	if err != nil || len(list.Body.Tokens) != 1 || list.Body.Tokens[0].ID != a.Body.Token.ID {
		t.Fatalf("alice's list = %+v, %v", list, err)
	}

	// Bob can neither revoke nor rotate alice's token, and nothing changed.
	id := &PersonalTokenInput{TokenID: a.Body.Token.ID}
	if _, err := api.Revoke(asUser(bob), id); persStatus(err) != 404 {
		t.Errorf("bob revoking alice's token = %d (%v), want 404", persStatus(err), err)
	}
	if _, err := api.Rotate(asUser(bob), id); persStatus(err) != 404 {
		t.Errorf("bob rotating alice's token = %d (%v), want 404", persStatus(err), err)
	}
	if got, _ := q.GetProjectTokenBySecret(ctx, db.HashProjectToken(a.Body.Secret)); got.RevokedAt.Valid || got.RotatedAt.Valid {
		t.Fatalf("bob's refused calls changed alice's row: %+v", got)
	}

	// Rotation: a replacement for the same user and scopes, the old one in grace.
	r, err := api.Rotate(asUser(alice), id)
	if err != nil {
		t.Fatalf("rotate: %v", err)
	}
	if r.Body.Token.Name != "assistant-2" || r.Body.Previous.RotatedAt == nil || r.Body.Previous.ExpiresAt.After(time.Now().Add(25*time.Hour)) {
		t.Errorf("rotation = %+v / %+v", r.Body.Token, r.Body.Previous)
	}
	repl, err := q.GetProjectTokenBySecret(ctx, db.HashProjectToken(r.Body.Secret))
	if err != nil || repl.CreatedBy != alice || repl.Scope != "user" {
		t.Errorf("replacement row = %+v, %v", repl, err)
	}
	if _, err := api.Rotate(asUser(alice), id); persStatus(err) != 409 {
		t.Errorf("rotating twice = %d (%v), want 409", persStatus(err), err)
	}

	// Revoke is idempotent and the owner's.
	if _, err := api.Revoke(asUser(alice), &PersonalTokenInput{TokenID: r.Body.Token.ID}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if got, _ := q.GetProjectTokenBySecret(ctx, db.HashProjectToken(r.Body.Secret)); !got.RevokedAt.Valid {
		t.Error("the revoke did not revoke")
	}
	if _, err := api.Revoke(asUser(alice), &PersonalTokenInput{TokenID: r.Body.Token.ID}); err != nil {
		t.Errorf("second revoke = %v, want 204", err)
	}

	// The migration's own checks refuse a row the API never builds.
	ins := func(name, role string, perms []string, expires any, project any) error {
		_, err := pool.Exec(ctx, `INSERT INTO project_tokens (id, scope, project_id, name, secret_sha256, role, created_by, expires_at, permissions)
			VALUES (gen_random_uuid(), 'user', $1, $2, sha256(convert_to($2::text, 'UTF8')), $3, $4, $5, $6)`, project, name, role, alice, expires, perms)
		return err
	}
	exp := time.Now().Add(time.Hour)
	for name, err := range map[string]error{
		"an unknown scope":  ins("chk-a", db.CustomTokenRole, []string{"admin"}, exp, nil),
		"no expiry":         ins("chk-b", db.CustomTokenRole, read, nil, nil),
		"a role":            ins("chk-c", db.AgentClientRole, nil, exp, nil),
		"a project":         ins("chk-d", db.CustomTokenRole, read, exp, "00000000-0000-4000-8000-000000000001"),
		"no scopes at all":  ins("chk-f", db.CustomTokenRole, nil, exp, nil),
		"a role permission": ins("chk-e", db.CustomTokenRole, []string{"AgentMessages: Create"}, exp, nil),
	} {
		if err == nil {
			t.Errorf("the table accepted a personal token with %s", name)
		}
	}
	// A message sent with a personal token is audited in its project (the
	// action check accepts message).
	if err := writePersonalSendAudit(ctx, q, &PersonalToken{ID: "tok-1", Name: "assistant", User: alice}, mustUUID(t, ptdbProj), "s1"); err != nil {
		t.Errorf("the audit table refused a message row: %v", err)
	}
	if err := ins("chk-ok", db.CustomTokenRole, read, exp, nil); err != nil {
		t.Errorf("the table refused a valid personal token: %v", err)
	}
}
