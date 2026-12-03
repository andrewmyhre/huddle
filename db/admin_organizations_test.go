package db

import (
	"context"
	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestListOrganizationCounts (IMM-2255): the Admin's list holds every
// organization, an empty one included, with the number of its projects and
// providers and of distinct subjects bound in it or in one of its projects.
// Another organization's rows, a global binding and a binding in a domain
// that is no project of it are not counted, and the row has no content.
func TestListOrganizationCounts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	const full, other, empty = "a8000000-0000-4000-8000-0000000000a1", "a8000000-0000-4000-8000-0000000000a2", "a8000000-0000-4000-8000-0000000000a3"
	const p1, p2, pOther = "a8000000-0000-4000-8000-0000000000b1", "a8000000-0000-4000-8000-0000000000b2", "a8000000-0000-4000-8000-0000000000b3"
	for id, slug := range map[string]string{full: "cnt-full", other: "cnt-other", empty: "cnt-empty"} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, id), Slug: slug, Name: slug, CreatedBy: "creator-" + slug}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range [][3]string{{full, p1, "p1"}, {full, p2, "p2"}, {other, pOther, "p3"}} {
		if _, err := q.CreateProject(ctx, projectIn(t, p[0], p[1], p[2])); err != nil {
			t.Fatal(err)
		}
	}
	for i, org := range []string{full, full, full, other} {
		id := []string{"a8000000-0000-4000-8000-0000000000c1", "a8000000-0000-4000-8000-0000000000c2", "a8000000-0000-4000-8000-0000000000c3", "a8000000-0000-4000-8000-0000000000c4"}[i]
		if _, err := q.CreateProvider(ctx, sqlc.CreateProviderParams{ID: testUUID(t, id), Name: "prov" + id[len(id)-1:], Kind: "anthropic_api_key", BaseUrl: "https://example.test", CredentialCiphertext: []byte("secret"), OrganizationID: testUUID(t, org)}); err != nil {
			t.Fatal(err)
		}
	}
	a := coredb.NewCasbinAdapter(pool)
	fullDomain, otherDomain := OrganizationDomain(testUUID(t, full)), OrganizationDomain(testUUID(t, other))
	for _, r := range [][]string{
		{"m1", OrganizationOwnerRole, fullDomain},
		{"m1", "Contributor", p1}, // the same subject twice: one member
		{"m2", OrganizationAdminRole, fullDomain},
		{"m3", "Contributor", p2}, // a project binding is a member too
		{"m3", "Contributor", pOther},
		{"m4", OrganizationAdminRole, otherDomain},
		{"m5", AdminRole, Global},                                     // global: in no organization's count
		{"m6", "Contributor", "a8000000-0000-4000-8000-0000000000ff"}, // a domain that is no project
	} {
		if err := a.AddPolicy("g", "g", r); err != nil {
			t.Fatal(err)
		}
	}
	// A policy row (not a binding) whose third column happens to equal the
	// domain is no member.
	if _, err := pool.Exec(ctx, `INSERT INTO casbin_rule (ptype, v0, v1, v2) VALUES ('p', 'not-a-member', 'x', $1)`, fullDomain); err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListOrganizationCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type counts struct{ projects, providers, members int64 }
	got := map[string]counts{}
	var slugs []string
	for _, r := range rows {
		got[r.Slug] = counts{r.ProjectCount, r.ProviderCount, r.MemberCount}
		slugs = append(slugs, r.Slug)
	}
	want := map[string]counts{"cnt-full": {2, 3, 3}, "cnt-other": {1, 1, 2}, "cnt-empty": {0, 0, 0}}
	for slug, w := range want {
		if got[slug] != w {
			t.Errorf("%s counts = %+v, want %+v", slug, got[slug], w)
		}
	}
	for i := 1; i < len(slugs); i++ {
		if slugs[i-1] > slugs[i] {
			t.Errorf("rows are not sorted by slug: %v", slugs)
		}
	}
	for _, r := range rows {
		if r.Slug == "cnt-full" && (r.CreatedBy != "creator-cnt-full" || r.Name != "cnt-full" || r.ID != testUUID(t, full)) {
			t.Errorf("cnt-full metadata = %+v", r)
		}
	}
}

// TestDeleteOrganizationLeavesNoStrays (IMM-2255): deleting an organization
// removes, with it, every role binding in its domain, its pending
// invitations (the organization's and its projects'), its providers,
// and nothing of another organization. Bindings in a project's
// domain go with the project delete, which the cascade runs first.
func TestDeleteOrganizationLeavesNoStrays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	store := OrganizationStore{Queries: q, Pool: pool}
	const doomed, kept, dp, kp = "a9000000-0000-4000-8000-0000000000a1", "a9000000-0000-4000-8000-0000000000a2", "a9000000-0000-4000-8000-0000000000b1", "a9000000-0000-4000-8000-0000000000b2"
	for id, slug := range map[string]string{doomed: "stray-doomed", kept: "stray-kept"} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, id), Slug: slug, Name: slug, CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range [][3]string{{doomed, dp, "dp"}, {kept, kp, "kp"}} {
		if _, err := q.CreateProject(ctx, projectIn(t, p[0], p[1], p[2])); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	inv := func(id, org string, project pgtype.UUID, email string) {
		t.Helper()
		if _, err := q.CreateInvitation(ctx, sqlc.CreateInvitationParams{ID: testUUID(t, id), OrganizationID: testUUID(t, org), ProjectID: project, Email: email, Role: "Contributor", InvitedBy: "u1", CreatedAt: pgtype.Timestamptz{Time: now, Valid: true}, ExpiresAt: pgtype.Timestamptz{Time: now.Add(time.Hour), Valid: true}}); err != nil {
			t.Fatal(err)
		}
	}
	inv("a9000000-0000-4000-8000-0000000000d1", doomed, pgtype.UUID{}, "a@example.test")
	inv("a9000000-0000-4000-8000-0000000000d2", doomed, testUUID(t, dp), "b@example.test")
	inv("a9000000-0000-4000-8000-0000000000d3", kept, pgtype.UUID{}, "c@example.test")
	a := coredb.NewCasbinAdapter(pool)
	for _, r := range [][]string{
		{"u1", OrganizationOwnerRole, OrganizationDomain(testUUID(t, doomed))},
		{"u1", OrganizationOwnerRole, OrganizationDomain(testUUID(t, kept))},
	} {
		if err := a.AddPolicy("g", "g", r); err != nil {
			t.Fatal(err)
		}
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The project goes first, as the cascade does it; its invitation goes
	// with it (the composite foreign key), the organization's own stays.
	if _, err := q.DeleteProject(ctx, testUUID(t, dp)); err != nil {
		t.Fatal(err)
	}
	if got := count(`SELECT count(*) FROM organization_invitations WHERE organization_id = $1`, doomed); got != 1 {
		t.Fatalf("invitations of the doomed organization after its project went = %d, want 1 (the project's went with it)", got)
	}
	if n, err := store.DeleteOrganizationWithBindings(ctx, testUUID(t, doomed)); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v; want 1", n, err)
	}
	if got := count(`SELECT count(*) FROM organization_invitations WHERE organization_id = $1`, doomed); got != 0 {
		t.Errorf("invitations left for the deleted organization = %d, want 0", got)
	}
	if got := count(`SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1`, OrganizationDomain(testUUID(t, doomed))); got != 0 {
		t.Errorf("bindings left for the deleted organization = %d, want 0", got)
	}
	if got := count(`SELECT count(*) FROM organization_invitations WHERE organization_id = $1`, kept); got != 1 {
		t.Errorf("the other organization's invitations = %d, want 1", got)
	}
	if got := count(`SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1`, OrganizationDomain(testUUID(t, kept))); got != 1 {
		t.Errorf("the other organization's bindings = %d, want 1", got)
	}
}
