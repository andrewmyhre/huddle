package server

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
)

// TestRouteOrganizationFailsClosed: a handler reached without the guard's
// scope, or with a scope of another organization, acts in none.
func TestRouteOrganizationFailsClosed(t *testing.T) {
	t.Parallel()
	a := mustUUID(t, rigOrgA)
	if _, err := routeOrganization(context.Background(), rigOrgA); err == nil {
		t.Error("routeOrganization with no scope = nil error, want 404")
	}
	other := noteAuthScope(context.Background(), db.Scope{Organization: orgDomain(t, rigOrgB)})
	if _, err := routeOrganization(other, rigOrgA); err == nil {
		t.Error("routeOrganization with another organization's scope = nil error, want 404")
	}
	if _, err := routeOrganization(other, "not-a-uuid"); err == nil {
		t.Error("routeOrganization of a non-uuid = nil error, want 404")
	}
	ok := noteAuthScope(context.Background(), db.Scope{Organization: orgDomain(t, rigOrgA)})
	got, err := routeOrganization(ok, rigOrgA)
	if err != nil || got != (pgtype.UUID{Bytes: a.Bytes, Valid: true}) {
		t.Errorf("routeOrganization with its own scope = %v, %v, want A", got, err)
	}
}
