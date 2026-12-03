package db

import (
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

func testUUID(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(s); err != nil {
		t.Fatal(err)
	}
	return u
}

// TestProjectModelAllowed pins the composition: the provider's own list AND
// the project's narrowing, failing closed at either level.
func TestProjectModelAllowed(t *testing.T) {
	t.Parallel()
	const pid, qid = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	p := sqlc.Provider{ID: testUUID(t, pid), AllowedModels: []byte(`["m1","m2"]`)}
	q := sqlc.Provider{ID: testUUID(t, qid), AllowedModels: []byte(`["q1"]`)}
	// A provider whose models nobody chose allows every model.
	unchosen := sqlc.Provider{ID: testUUID(t, pid), AllowedModels: nil}
	corrupt := sqlc.Provider{ID: testUUID(t, pid), AllowedModels: []byte(`{}`)}
	all := ProjectAccess{AllProviders: true}
	onlyPm1 := ProjectAccess{Providers: []ProjectProviderAccess{{ProviderID: pid, Models: []string{"m1"}}}}
	allOfP := ProjectAccess{Providers: []ProjectProviderAccess{{ProviderID: pid, AllModels: true}}}
	widen := ProjectAccess{Providers: []ProjectProviderAccess{{ProviderID: pid, Models: []string{"m3"}}}}
	for _, c := range []struct {
		name     string
		project  ProjectAccess
		provider sqlc.Provider
		model    string
		want     bool
	}{
		{"all providers, provider allows", all, p, "m2", true},
		{"all providers, provider does not allow", all, p, "m3", false},
		{"all providers, provider with no list", all, unchosen, "anything", true},
		{"listed with all models, provider with no list", allOfP, unchosen, "anything", true},
		{"narrowed, provider with no list, listed model", onlyPm1, unchosen, "m1", true},
		{"narrowed, provider with no list, other model", onlyPm1, unchosen, "m2", false},
		{"provider with a corrupt list", all, corrupt, "m1", false},
		{"listed model", onlyPm1, p, "m1", true},
		{"provider allows it but the project narrowed it out", onlyPm1, p, "m2", false},
		{"unlisted provider", onlyPm1, q, "q1", false},
		{"listed with all models", allOfP, p, "m2", true},
		{"listed with all models, provider does not allow", allOfP, p, "m3", false},
		{"project cannot widen", widen, p, "m3", false},
		{"zero access allows nothing", ProjectAccess{}, p, "m1", false},
		{"restricted to no providers, provider with a list", ProjectAccess{Providers: []ProjectProviderAccess{}}, p, "m1", false},
		{"restricted to no providers, provider with no list", ProjectAccess{Providers: []ProjectProviderAccess{}}, unchosen, "anything", false},
		{"listed with neither models nor all", ProjectAccess{Providers: []ProjectProviderAccess{{ProviderID: pid}}}, p, "m1", false},
		{"empty model", all, p, "", false},
		{"invalid provider id", onlyPm1, sqlc.Provider{AllowedModels: []byte(`["m1"]`)}, "m1", false},
	} {
		if got := ProjectModelAllowed(c.project, c.provider, c.model); got != c.want {
			t.Errorf("%s: ProjectModelAllowed = %v, want %v", c.name, got, c.want)
		}
	}
}

// TestProjectAccessFromRows: restrict_providers false is every provider;
// models NULL is every model; a malformed models value allows none.
func TestProjectAccessFromRows(t *testing.T) {
	t.Parallel()
	const pid, other = "11111111-1111-4111-8111-111111111111", "33333333-3333-4333-8333-333333333333"
	proj := sqlc.Project{ID: testUUID(t, pid)}
	if got := ProjectAccessFromRows(proj, nil); !got.AllProviders {
		t.Fatalf("unrestricted = %+v, want AllProviders", got)
	}
	proj.RestrictProviders = true
	rows := []sqlc.ProjectProvider{
		{ProjectID: proj.ID, ProviderID: testUUID(t, "44444444-4444-4444-8444-444444444444"), Models: nil},
		{ProjectID: proj.ID, ProviderID: testUUID(t, "55555555-5555-4555-8555-555555555555"), Models: []byte(`["a"]`)},
		{ProjectID: proj.ID, ProviderID: testUUID(t, "66666666-6666-4666-8666-666666666666"), Models: []byte(`{"a":1}`)},
		{ProjectID: testUUID(t, other), ProviderID: testUUID(t, "77777777-7777-4777-8777-777777777777")},
	}
	got := ProjectAccessFromRows(proj, rows)
	if got.AllProviders || len(got.Providers) != 3 {
		t.Fatalf("restricted = %+v, want three entries of this project", got)
	}
	if !got.Providers[0].AllModels || got.Providers[1].AllModels || len(got.Providers[1].Models) != 1 ||
		got.Providers[2].AllModels || got.Providers[2].Models != nil {
		t.Fatalf("entries = %+v", got.Providers)
	}
	if got := ProjectAccessFromRows(proj, nil); got.AllProviders || len(got.Providers) != 0 {
		t.Fatalf("restricted with no rows = %+v, want none", got)
	}
}

// TestRemoveProjectBindings drops the bindings in one project's domain
// only, and refuses the global domain.
func TestRemoveProjectBindings(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	bind(t, e, "u1", "Contributor", "proj-a")
	bind(t, e, "u1", "Contributor", "proj-b")
	bind(t, e, "u2", AdminRole, Global)
	if err := RemoveProjectBindings(e, "proj-a"); err != nil {
		t.Fatal(err)
	}
	wantAuth(t, e, "u1", "proj-a", "Projects", "Read", false)
	wantAuth(t, e, "u1", "proj-b", "Projects", "Read", true)
	wantAuth(t, e, "u2", "proj-a", "Organizations", "Read", true)
	for _, d := range []string{"", Global} {
		if err := RemoveProjectBindings(e, d); err == nil {
			t.Errorf("RemoveProjectBindings(%q) succeeded, want a refusal", d)
		}
	}
	wantAuth(t, e, "u2", "proj-b", "Organizations", "Read", true)
}
