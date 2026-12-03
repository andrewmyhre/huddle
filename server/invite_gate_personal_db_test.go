package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// TestInviteOnlyGateOverRealPersonalOrganization (IMM-2735, end to end): a
// user whose only binding is the Owner binding of the personal organization
// that EnsurePersonalOrganization made does not pass the gate; once bound in
// a team organization, they do. Real Postgres, real enforcer, real SQL.
func TestInviteOnlyGateOverRealPersonalOrganization(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(ctx, pool, "")
	if err != nil {
		t.Fatal(err)
	}
	store := db.OrganizationStore{Queries: sqlc.New(pool), Pool: pool}
	authz := CasbinAuthorizer{Enforcer: e, Personal: store}
	const user = "300000000000000000001"

	res, err := store.EnsurePersonalOrganization(ctx, user, db.PersonalProvisioner{})
	if err != nil || !res.Created {
		t.Fatalf("EnsurePersonalOrganization = %+v, %v", res, err)
	}
	if err := db.ReloadBindings(e); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.HasRoleBinding(e, user); err != nil || !ok {
		t.Fatalf("control: the plain rule sees the personal Owner binding = %v, %v; want true", ok, err)
	}
	if ok, err := authz.HasRoleBinding(user); err != nil || ok {
		t.Errorf("personal Owner binding only: HasRoleBinding = %v, %v; want false", ok, err)
	}
	// A binding in a project inside the personal organization does not count either.
	if _, err := e.AddGroupingPolicy(user, "Contributor", pgUUIDString(t, res.GeneralID)); err != nil {
		t.Fatal(err)
	}
	if ok, err := authz.HasBinding(user); err != nil || ok {
		t.Errorf("personal organization and its project only: HasBinding = %v, %v; want false", ok, err)
	}

	team, err := store.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: mustUUID(t, "ee000000-0000-4000-8000-0000000000a1"), Slug: "gate-team", Name: "Team", CreatedBy: "someone"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AddGroupingPolicy(user, db.OrganizationManagerRole, db.OrganizationDomain(team.ID)); err != nil {
		t.Fatal(err)
	}
	if ok, err := authz.HasRoleBinding(user); err != nil || !ok {
		t.Errorf("bound in a team organization: HasRoleBinding = %v, %v; want true", ok, err)
	}
}

func pgUUIDString(t *testing.T, id pgtype.UUID) string {
	t.Helper()
	v, err := id.Value()
	if err != nil || v == nil {
		t.Fatalf("invalid uuid %v: %v", id, err)
	}
	return v.(string)
}
