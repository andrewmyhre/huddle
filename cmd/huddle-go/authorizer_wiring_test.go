package main

import (
	"testing"

	"github.com/andrewmyhre/huddle/db"
)

// TestProductionAuthorizerReadsPersonalOrganizations (IMM-2735): the
// authorizer the server runs on must tell personal bindings from invited
// ones with the real organization store, not nil and not a no-op finder.
func TestProductionAuthorizerReadsPersonalOrganizations(t *testing.T) {
	t.Parallel()
	a := newAuthorizer(nil, nil, nil)
	if a.Personal == nil {
		t.Fatal("production authorizer has no Personal finder: the invite-only gate would refuse everyone")
	}
	if _, ok := a.Personal.(db.OrganizationStore); !ok {
		t.Errorf("Personal is %T, want db.OrganizationStore", a.Personal)
	}
}
