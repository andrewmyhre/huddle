package db

import (
	"context"
	"errors"
	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestDefaultOrganizationID: the constant is a uuid. The baseline no longer
// creates the row (000015 seeded it and 000031 deleted it again), so the id
// is only the one the code names for it.
func TestDefaultOrganizationID(t *testing.T) {
	t.Parallel()
	if got := uuidText(DefaultOrganization()); got != DefaultOrganizationID {
		t.Fatalf("DefaultOrganization() = %s, want %s", got, DefaultOrganizationID)
	}
}

// checkMigratedProjects: the default organization exists with its fixed id
// and slug, want projects exist and every one of them is in it, and a
// project with no organization is refused.
func checkMigratedProjects(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	ctx := context.Background()
	q := sqlc.New(pool)
	org, err := q.GetOrganization(ctx, DefaultOrganization())
	if err != nil {
		t.Fatalf("get the default organization: %v", err)
	}
	if org.Slug != "default" || org.Name != "Default" {
		t.Errorf("default organization = %q %q, want default Default", org.Slug, org.Name)
	}
	projects, err := q.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != want {
		t.Fatalf("%d projects after migrating, want %d", len(projects), want)
	}
	for _, p := range projects {
		if got := uuidText(p.OrganizationID); got != DefaultOrganizationID {
			t.Errorf("project %s is in organization %q, want the default %s", p.Slug, got, DefaultOrganizationID)
		}
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers)
		 VALUES ('44444444-4444-4444-8444-444444444444', 'orphan', 'P', 'u1', false)`); sqlState(err) != "23502" {
		t.Errorf("a project with no organization = %v, want a not-null violation (23502)", err)
	}
}

// TestOrganizationsFreshDatabase: with the default organization present
// (conversationPool recreates it; a fresh install has none since 000031, see
// TestNoDefaultOrganizationOnAFreshInstall), a project can be created in it
// but not in an organization that does not exist.
func TestOrganizationsFreshDatabase(t *testing.T) {
	t.Parallel()
	pool := conversationPool(t)
	checkMigratedProjects(t, pool, 0)
	q := sqlc.New(pool)
	if _, err := q.CreateProject(context.Background(), projectIn(t, DefaultOrganizationID, "55555555-5555-4555-8555-555555555555", "fresh")); err != nil {
		t.Fatalf("create a project in the default organization: %v", err)
	}
	if _, err := q.CreateProject(context.Background(), projectIn(t, "66666666-6666-4666-8666-666666666666", "77777777-7777-4777-8777-777777777777", "nowhere")); sqlState(err) != "23503" {
		t.Errorf("a project in a missing organization = %v, want a foreign key violation (23503)", err)
	}
}

// TestOrganizationProjectSlugs: project slugs are unique per organization,
// organization slugs across the instance, and a slug is looked up within
// one organization (GetProjectIDBySlug), which is how the guard resolves
// one (IMM-2184): the same slug in two organizations names a different
// project in each.
func TestOrganizationProjectSlugs(t *testing.T) {
	t.Parallel()
	checkProjectSlugs(t, conversationPool(t))
}

// checkProjectSlugs is TestOrganizationProjectSlugs over a migrated pool.
func checkProjectSlugs(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	q := sqlc.New(pool)
	const other = "88888888-8888-4888-8888-888888888888"
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, other), Slug: "acme", Name: "Acme", CreatedBy: "u1"}); err != nil {
		t.Fatalf("create organization acme: %v", err)
	}
	const (
		webDefault = "a0000000-0000-4000-8000-00000000000a"
		apiDefault = "b0000000-0000-4000-8000-00000000000b"
		webOther   = "c0000000-0000-4000-8000-00000000000c"
		onlyOther  = "d0000000-0000-4000-8000-00000000000d"
	)
	for _, p := range []struct{ org, id, slug string }{
		{DefaultOrganizationID, webDefault, "web"},
		// A second slug in one organization.
		{DefaultOrganizationID, apiDefault, "api"},
		// The same slug in another organization.
		{other, webOther, "web"},
		{other, onlyOther, "only-acme"},
	} {
		if _, err := q.CreateProject(ctx, projectIn(t, p.org, p.id, p.slug)); err != nil {
			t.Fatalf("create project %s in %s: %v", p.slug, p.org, err)
		}
	}
	// The same slug twice in one organization is refused, in either, by a
	// constraint whose name contains "slug": that is how the project create
	// answers 409 (server/projects.go, writeError).
	for _, org := range []string{DefaultOrganizationID, other} {
		_, err := q.CreateProject(ctx, projectIn(t, org, "e0000000-0000-4000-8000-00000000000e", "web"))
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23505" || !strings.Contains(pgErr.ConstraintName, "slug") {
			t.Errorf("a second web in %s = %v, want a unique violation (23505) on a slug constraint", org, err)
		}
	}
	// Organization slugs are unique across the instance and DNS labels.
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, "f0000000-0000-4000-8000-00000000000f"), Slug: "acme", Name: "Acme 2", CreatedBy: "u1"}); sqlState(err) != "23505" {
		t.Errorf("a second organization acme = %v, want a unique violation (23505)", err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, "f1000000-0000-4000-8000-00000000000f"), Slug: "Not_A_Label", Name: "Bad", CreatedBy: "u1"}); sqlState(err) != "23514" {
		t.Errorf("an organization slug that is not a DNS label = %v, want a check violation (23514)", err)
	}

	// The organization-scoped lookup tells the two apart, and finds nothing
	// for a slug only the other organization has.
	for org, want := range map[string]string{DefaultOrganizationID: webDefault, other: webOther} {
		id, err := q.GetProjectIDBySlug(ctx, sqlc.GetProjectIDBySlugParams{OrganizationID: testUUID(t, org), Slug: "web"})
		if err != nil || uuidText(id) != want {
			t.Errorf("web in %s = %s, %v; want %s", org, uuidText(id), err, want)
		}
	}
	if id, err := q.GetProjectIDBySlug(ctx, sqlc.GetProjectIDBySlugParams{OrganizationID: testUUID(t, DefaultOrganizationID), Slug: "only-acme"}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("only-acme in the default organization = %s, %v; want pgx.ErrNoRows", uuidText(id), err)
	}
}

// TestDeleteOrganization: an organization with a project cannot be
// deleted, and the project survives the attempt; once it has none it can.
func TestDeleteOrganization(t *testing.T) {
	t.Parallel()
	checkDeleteOrganization(t, conversationPool(t))
}

func checkDeleteOrganization(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	q := sqlc.New(pool)
	const org, project = "99999999-9999-4999-8999-999999999999", "aa000000-0000-4000-8000-0000000000aa"
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, org), Slug: "doomed", Name: "Doomed", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, projectIn(t, org, project, "kept")); err != nil {
		t.Fatal(err)
	}
	if n, err := q.DeleteOrganization(ctx, testUUID(t, org)); sqlState(err) != "23001" {
		t.Fatalf("delete an organization with a project = %d, %v; want a restrict violation (23001)", n, err)
	}
	if _, err := q.GetProject(ctx, testUUID(t, project)); err != nil {
		t.Fatalf("the project after the refused delete: %v", err)
	}
	if _, err := q.DeleteProject(ctx, testUUID(t, project)); err != nil {
		t.Fatal(err)
	}
	if n, err := q.DeleteOrganization(ctx, testUUID(t, org)); err != nil || n != 1 {
		t.Fatalf("delete an empty organization = %d, %v; want 1 row", n, err)
	}
}

// projectIn is a CreateProject of slug with id in organization org.
func projectIn(t *testing.T, org, id, slug string) sqlc.CreateProjectParams {
	t.Helper()
	return sqlc.CreateProjectParams{ID: testUUID(t, id), Slug: slug, Name: slug, CreatedBy: "u1", OrganizationID: testUUID(t, org)}
}

// TestOrganizationSlugNotGlobal: migration 000016 refuses an organization
// named "global" with its own CHECK, and only that exact slug: a slug that
// merely contains the word is accepted.
func TestOrganizationSlugNotGlobal(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q := sqlc.New(conversationPool(t))
	_, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, "b1000000-0000-4000-8000-0000000000b1"), Slug: "global", Name: "Global", CreatedBy: "u1"})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "organizations_slug_not_global" {
		t.Fatalf("an organization named global = %v, want a check violation (23514) on organizations_slug_not_global", err)
	}
	for i, slug := range []string{"globals", "global-co", "my-global"} {
		id := testUUID(t, "b2000000-0000-4000-8000-00000000000"+string(rune('0'+i)))
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: slug, Name: slug, CreatedBy: "u1"}); err != nil {
			t.Errorf("an organization named %q: %v, want it accepted", slug, err)
		}
	}
}

// TestDeleteOrganizationWithBindings (IMM-2184 review S2): the
// organization and the bindings stored in its domain go in one
// transaction. A delete refused because the organization has a project
// strips nothing; once it is empty both go, and another organization's
// bindings, the organization's project bindings and global ones stay. A
// second delete finds nothing.
func TestDeleteOrganizationWithBindings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	store := OrganizationStore{Queries: q, Pool: pool}
	const org, other, project = "98999999-9999-4999-8999-999999999999", "97999999-9999-4999-8999-999999999999", "ab000000-0000-4000-8000-0000000000ab"
	for id, slug := range map[string]string{org: "doomed-b", other: "kept-b"} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, id), Slug: slug, Name: slug, CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.CreateProject(ctx, projectIn(t, org, project, "kept-p")); err != nil {
		t.Fatal(err)
	}
	doomed, kept := OrganizationDomain(testUUID(t, org)), OrganizationDomain(testUUID(t, other))
	rules := [][]string{
		{"u1", OrganizationAdminRole, doomed},
		{"u2", OrganizationManagerRole, doomed},
		{"u1", OrganizationAdminRole, kept},
		{"u3", "Contributor", project},
		{"u4", "Manager", Global},
	}
	a := coredb.NewCasbinAdapter(pool)
	for _, r := range rules {
		if err := a.AddPolicy("g", "g", r); err != nil {
			t.Fatal(err)
		}
	}
	count := func(domain string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1 AND v0 IN ('u1', 'u2', 'u3', 'u4')`, domain).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n, err := store.DeleteOrganizationWithBindings(ctx, testUUID(t, org)); sqlState(err) != "23001" || n != 0 {
		t.Fatalf("delete with a project = %d, %v; want 0 and 23001", n, err)
	}
	if got := count(doomed); got != 2 {
		t.Fatalf("bindings in the organization after the refused delete = %d, want 2", got)
	}
	if _, err := q.DeleteProject(ctx, testUUID(t, project)); err != nil {
		t.Fatal(err)
	}
	if n, err := store.DeleteOrganizationWithBindings(ctx, testUUID(t, org)); err != nil || n != 1 {
		t.Fatalf("delete the empty organization = %d, %v; want 1", n, err)
	}
	if _, err := q.GetOrganization(ctx, testUUID(t, org)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the organization after the delete: %v, want pgx.ErrNoRows", err)
	}
	for domain, want := range map[string]int{doomed: 0, kept: 1, project: 1, Global: 1} {
		if got := count(domain); got != want {
			t.Errorf("bindings in %s after the delete = %d, want %d", domain, got, want)
		}
	}
	if n, err := store.DeleteOrganizationWithBindings(ctx, testUUID(t, org)); err != nil || n != 0 {
		t.Errorf("delete it again = %d, %v; want 0, nil", n, err)
	}
}

// TestCreateOrganizationWithOwner (IMM-2247): the organization and its
// creator's Organization Owner binding are written in one transaction.
func TestCreateOrganizationWithOwner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	store := OrganizationStore{Queries: q, Pool: pool}
	const org = "96999999-9999-4999-8999-999999999999"
	row, err := store.CreateOrganizationWithOwner(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, org), Slug: "owned-b", Name: "Owned", CreatedBy: "creator-1"}, "creator-1")
	if err != nil {
		t.Fatal(err)
	}
	if row.Slug != "owned-b" || row.CreatedBy != "creator-1" {
		t.Errorf("row = %+v, want the slug and creator it was given", row)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v0 = 'creator-1' AND v1 = $1 AND v2 = $2`, OrganizationOwnerRole, OrganizationDomain(testUUID(t, org))).Scan(&n); err != nil || n != 1 {
		t.Errorf("Owner bindings of the creator = %d, %v; want 1", n, err)
	}
}

// TestCreateOrganizationWithOwnerRollsBack (IMM-2247): when the Owner
// binding cannot be written (here the identical row already exists, so the
// unique index refuses it after the organization was inserted) the
// organization is not left behind, and a slug refused as a duplicate writes
// no binding. A grantee CheckGrantee refuses is refused before anything is
// written.
func TestCreateOrganizationWithOwnerRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	store := OrganizationStore{Queries: q, Pool: pool}
	const org, taken = "95999999-9999-4999-8999-999999999999", "94999999-9999-4999-8999-999999999999"
	if err := coredb.NewCasbinAdapter(pool).AddPolicy("g", "g", []string{"creator-2", OrganizationOwnerRole, OrganizationDomain(testUUID(t, org))}); err != nil {
		t.Fatal(err)
	}
	_, err := store.CreateOrganizationWithOwner(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, org), Slug: "rolled-b", Name: "Rolled", CreatedBy: "creator-2"}, "creator-2")
	if err == nil || sqlState(err) != "23505" {
		t.Fatalf("create with a binding that clashes = %v, want a unique violation", err)
	}
	if _, err := q.GetOrganization(ctx, testUUID(t, org)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the organization after the failed binding: %v, want pgx.ErrNoRows (rolled back)", err)
	}
	// A duplicate slug writes no binding.
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, taken), Slug: "taken-b", Name: "Taken", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	other := "93999999-9999-4999-8999-999999999999"
	if _, err := store.CreateOrganizationWithOwner(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, other), Slug: "taken-b", Name: "Dup", CreatedBy: "creator-3"}, "creator-3"); sqlState(err) != "23505" {
		t.Fatalf("duplicate slug = %v, want 23505", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v0 = 'creator-3'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("bindings after a duplicate slug = %d, %v; want 0", n, err)
	}
	if _, err := store.CreateOrganizationWithOwner(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, other), Slug: "never-b", Name: "Never", CreatedBy: "Admin"}, "Admin"); !errors.Is(err, ErrSubjectIsRole) {
		t.Errorf("a role name as the creator = %v, want ErrSubjectIsRole", err)
	}
	if _, err := q.GetOrganization(ctx, testUUID(t, other)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("organization for a refused grantee: %v, want none", err)
	}
}

// TestDeleteOrganizationRemovesProviders (IMM-2247): deleting an
// organization removes its providers (and their credentials, which are
// columns of the row), by the ON DELETE CASCADE references of migration
// 000028, and leaves another organization's providers alone. The default organization is deletable like any other.
func TestDeleteOrganizationRemovesProviders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	store := OrganizationStore{Queries: q, Pool: pool}
	const doomed, kept = "92999999-9999-4999-8999-999999999999", "91999999-9999-4999-8999-999999999999"
	for id, slug := range map[string]string{doomed: "doomed-pl", kept: "kept-pl"} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, id), Slug: slug, Name: slug, CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	ids := map[string][1]string{
		doomed: {"92000000-0000-4000-8000-000000000001"},
		kept:   {"91000000-0000-4000-8000-000000000001"},
	}
	for org, pair := range ids {
		if _, err := q.CreateProvider(ctx, sqlc.CreateProviderParams{ID: testUUID(t, pair[0]), Name: "p", Kind: "anthropic_api_key", BaseUrl: "https://example.test", CredentialCiphertext: []byte("secret"), OrganizationID: testUUID(t, org)}); err != nil {
			t.Fatal(err)
		}
	}
	count := func(table, id string) int {
		t.Helper()
		var n int
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE id = $1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n, err := store.DeleteOrganizationWithBindings(ctx, testUUID(t, doomed)); err != nil || n != 1 {
		t.Fatalf("delete = %d, %v; want 1", n, err)
	}
	for org, want := range map[string]int{doomed: 0, kept: 1} {
		if got := count("providers", ids[org][0]); got != want {
			t.Errorf("providers of %s after the delete = %d, want %d", org, got, want)
		}
	}
	// The default organization is deletable once it has no project.
	if n, err := store.DeleteOrganizationWithBindings(ctx, DefaultOrganization()); err != nil || n != 1 {
		t.Errorf("delete the empty default organization = %d, %v; want 1, nil", n, err)
	}
}

// TestListAllProjects (IMM-2930): every project of every
// organization comes back with its organization's name, ordered by
// organization name then project name, so the Admin's picker groups them.
func TestListAllProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	q := sqlc.New(pool)
	const (
		orgZ = "11111111-1111-4111-8111-111111111111"
		orgA = "22222222-2222-4222-8222-222222222222"
	)
	for _, o := range []struct{ id, slug, name string }{{orgZ, "zeta", "Zeta"}, {orgA, "alpha", "Alpha"}} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, o.id), Slug: o.slug, Name: o.name, CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	// Inserted out of order on purpose; the project name is the slug in projectIn.
	for _, p := range []struct{ org, id, slug string }{
		{orgZ, "a0000000-0000-4000-8000-00000000000a", "zebra"},
		{orgA, "b0000000-0000-4000-8000-00000000000b", "beta"},
		{orgZ, "c0000000-0000-4000-8000-00000000000c", "aardvark"},
		{orgA, "d0000000-0000-4000-8000-00000000000d", "alpha-one"},
	} {
		if _, err := q.CreateProject(ctx, projectIn(t, p.org, p.id, p.slug)); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := q.ListAllProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, r := range rows {
		if uuidText(r.OrganizationID) != orgA && uuidText(r.OrganizationID) != orgZ {
			t.Errorf("project %s has an unexpected organization %s", r.Name, uuidText(r.OrganizationID))
		}
		got = append(got, r.OrganizationName+"/"+r.Name)
	}
	want := []string{"Alpha/alpha-one", "Alpha/beta", "Zeta/aardvark", "Zeta/zebra"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("projects = %v, want %v", got, want)
	}

	// Two organizations with one name (every personal organization is
	// "Personal"): their projects must not interleave.
	const (
		perLow  = "00000000-0000-4000-8000-000000000001"
		perHigh = "00000000-0000-4000-8000-000000000002"
	)
	for _, o := range []struct{ id, slug string }{{perLow, "per-low"}, {perHigh, "per-high"}} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, o.id), Slug: o.slug, Name: "Personal", CreatedBy: "u1"}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ org, id, slug string }{
		{perLow, "e0000000-0000-4000-8000-0000000000e1", "p-a"},
		{perHigh, "e0000000-0000-4000-8000-0000000000e2", "p-b"},
		{perLow, "e0000000-0000-4000-8000-0000000000e3", "p-c"},
		{perHigh, "e0000000-0000-4000-8000-0000000000e4", "p-d"},
	} {
		if _, err := q.CreateProject(ctx, projectIn(t, p.org, p.id, p.slug)); err != nil {
			t.Fatal(err)
		}
	}
	rows, err = q.ListAllProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	personal := []string{}
	for _, r := range rows {
		if r.OrganizationName == "Personal" {
			personal = append(personal, uuidText(r.OrganizationID)[35:]+r.Name)
		}
	}
	if strings.Join(personal, ",") != "1p-a,1p-c,2p-b,2p-d" {
		t.Errorf("same-named organizations = %v, want each one's projects together", personal)
	}
}
