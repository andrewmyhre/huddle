package db

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2733 (plan item 3a of docs/personal-organization.md): organizations.personal_owner
// and OrganizationStore.EnsurePersonalOrganization. These run only where
// HUDDLE_TEST_DATABASE_URL is set (CI).

func personalStore(pool *pgxpool.Pool) OrganizationStore {
	return OrganizationStore{Queries: sqlc.New(pool), Pool: pool}
}

// countWhere runs a SELECT count(*) and fails the test on error.
func countWhere(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

// TestRandomPersonalHex pins the slug source without a database: random hex
// of the asked length, within the slug check, and not derived from anything
// a caller passes (two draws differ, so no subject can be confirmed from a slug).
func TestRandomPersonalHex(t *testing.T) {
	t.Parallel()
	slugCheck := regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	seen := map[string]bool{}
	for _, n := range personalSlugHexLengths {
		h, err := randomPersonalHex(n)
		if err != nil {
			t.Fatal(err)
		}
		if len(h) != n || !regexp.MustCompile(`^[0-9a-f]+$`).MatchString(h) {
			t.Errorf("hex at %d = %q, want %d hex characters", n, h, n)
		}
		if slug := PersonalOrganizationSlugPrefix + h; !slugCheck.MatchString(slug) {
			t.Errorf("slug %q does not fit the organization slug check", slug)
		}
		seen[h] = true
	}
	if len(seen) != len(personalSlugHexLengths) {
		t.Error("two draws of different lengths coincide")
	}
	a, _ := randomPersonalHex(12)
	b, _ := randomPersonalHex(12)
	if a == b {
		t.Errorf("two 12-character draws are both %q", a)
	}
}

// fixedHex is a RandomHex that returns ch repeated n times.
func fixedHex(ch string) func(int) (string, error) {
	return func(n int) (string, error) { return strings.Repeat(ch, n), nil }
}

// TestEnsurePersonalOrganizationCreates: the first call makes the
// organization, the owner's Organization Owner binding and General, together.
func TestEnsurePersonalOrganizationCreates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	res, err := personalStore(pool).EnsurePersonalOrganization(ctx, "u-alice", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	org := res.Organization
	if !res.Created || !res.GeneralID.Valid {
		t.Errorf("first call Created=%v GeneralID.Valid=%v, want both true", res.Created, res.GeneralID.Valid)
	}
	if org.Name != "Personal" || !regexp.MustCompile(`^u-[0-9a-f]{12}$`).MatchString(org.Slug) || strings.Contains(org.Slug, "alice") || org.CreatedBy != "u-alice" || org.IsInstall {
		t.Errorf("organization = %+v", org)
	}
	if !org.PersonalOwner.Valid || org.PersonalOwner.String != "u-alice" {
		t.Errorf("personal_owner = %+v, want u-alice", org.PersonalOwner)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v0 = 'u-alice' AND v1 = $1 AND v2 = $2`,
		OrganizationOwnerRole, OrganizationDomain(org.ID)); n != 1 {
		t.Errorf("%d Organization Owner bindings for the owner, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v2 = $1`, OrganizationDomain(org.ID)); n != 1 {
		t.Errorf("%d rows in the organization's domain, want only the owner binding", n)
	}
	var id pgtype.UUID
	var slug, name, createdBy string
	var restrict bool
	var defProvider pgtype.UUID
	var defModel pgtype.Text
	if err := pool.QueryRow(ctx, `SELECT id, slug, name, created_by, restrict_providers, default_provider_id, default_model FROM projects WHERE organization_id = $1`, org.ID).
		Scan(&id, &slug, &name, &createdBy, &restrict, &defProvider, &defModel); err != nil {
		t.Fatalf("read General: %v", err)
	}
	if id != res.GeneralID || slug != "general" || name != "General" || createdBy != "u-alice" || restrict || defProvider.Valid || defModel.Valid {
		t.Errorf("General = %v %q %q by %q restrict=%v provider=%v model=%v", id, slug, name, createdBy, restrict, defProvider, defModel)
	}
	// General is a real project made the way CreateProject makes one: it
	// allows the stock harness image as its default.
	if n := countWhere(t, pool, `SELECT count(*) FROM project_images WHERE project_id = $1 AND is_default`, id); n != 1 {
		t.Errorf("General has %d default images, want 1", n)
	}
}

// TestEnsurePersonalOrganizationIdempotent: later calls return the same row
// and write nothing.
func TestEnsurePersonalOrganizationIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	store := personalStore(pool)
	first, err := store.EnsurePersonalOrganization(ctx, "u-alice", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		again, err := store.EnsurePersonalOrganization(ctx, "u-alice", PersonalProvisioner{})
		if err != nil {
			t.Fatal(err)
		}
		if again.Created || again.GeneralID.Valid {
			t.Errorf("call %d Created=%v GeneralID.Valid=%v, want neither", i+2, again.Created, again.GeneralID.Valid)
		}
		if a, f := again.Organization, first.Organization; a.ID != f.ID || a.Slug != f.Slug || a.Name != f.Name || a.CreatedBy != f.CreatedBy || a.PersonalOwner != f.PersonalOwner {
			t.Errorf("call %d returned %+v, want %+v", i+2, a, f)
		}
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM organizations WHERE personal_owner = 'u-alice'`); n != 1 {
		t.Errorf("%d personal organizations, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects WHERE organization_id = $1`, first.Organization.ID); n != 1 {
		t.Errorf("%d projects, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v0 = 'u-alice'`); n != 1 {
		t.Errorf("%d bindings, want 1", n)
	}
	// Another subject gets its own.
	bob, err := store.EnsurePersonalOrganization(ctx, "u-bob", PersonalProvisioner{})
	if err != nil || bob.Organization.ID == first.Organization.ID || !bob.Created {
		t.Errorf("second owner = %+v, %v; want a different, created organization", bob, err)
	}
}

// ensureConcurrently runs n calls for owner at once, after all have started,
// and returns the results.
func ensureConcurrently(t *testing.T, store OrganizationStore, owner string, n int) []EnsuredPersonalOrganization {
	t.Helper()
	var wg sync.WaitGroup
	start := make(chan struct{})
	out := make([]EnsuredPersonalOrganization, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			out[i], errs[i] = store.EnsurePersonalOrganization(context.Background(), owner, PersonalProvisioner{})
		}()
	}
	close(start)
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("concurrent call %d: %v", i, err)
		}
	}
	return out
}

// TestEnsurePersonalOrganizationConcurrent: racing first calls make one
// organization, one binding and one General, report one Created, and every
// caller gets the same row.
func TestEnsurePersonalOrganizationConcurrent(t *testing.T) {
	t.Parallel()
	pool := conversationPool(t)
	out := ensureConcurrently(t, personalStore(pool), "u-race", 12)
	created, generals := 0, 0
	for _, r := range out {
		if r.Organization.ID != out[0].Organization.ID {
			t.Errorf("callers got different organizations %v and %v", r.Organization.ID, out[0].Organization.ID)
		}
		if r.Created {
			created++
		}
		if r.GeneralID.Valid {
			generals++
		}
	}
	if created != 1 || generals != 1 {
		t.Errorf("%d callers created the organization and %d created General, want 1 and 1", created, generals)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM organizations WHERE personal_owner = 'u-race'`); n != 1 {
		t.Errorf("%d personal organizations, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects WHERE organization_id = $1`, out[0].Organization.ID); n != 1 {
		t.Errorf("%d projects, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v0 = 'u-race'`); n != 1 {
		t.Errorf("%d bindings, want 1", n)
	}
}

// TestEnsurePersonalOrganizationSlugCollision: another organization already
// holds the 12-character slug, so the call retries with a longer prefix, and
// the aborted attempt leaves no organization, binding or project behind.
func TestEnsurePersonalOrganizationSlugCollision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	for i, n := range []int{12, 16} {
		id := testUUID(t, "c1000000-0000-4000-8000-00000000000"+string(rune('1'+i)))
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: "u-" + strings.Repeat("a", n), Name: "Squatter", CreatedBy: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	store := personalStore(pool)
	calls := 0
	store.RandomHex = func(n int) (string, error) {
		calls++
		return strings.Repeat("a", n), nil
	}
	res, err := store.EnsurePersonalOrganization(ctx, "u-carol", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	if want := "u-" + strings.Repeat("a", 20); res.Organization.Slug != want || calls != 3 {
		t.Errorf("slug = %q after %d draws, want %q after 3 (the third try)", res.Organization.Slug, calls, want)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM organizations WHERE personal_owner = 'u-carol'`); n != 1 {
		t.Errorf("%d personal organizations, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v0 = 'u-carol'`); n != 1 {
		t.Errorf("%d bindings, want 1 (a failed attempt kept its binding)", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects p JOIN organizations o ON o.id = p.organization_id WHERE o.personal_owner IS NOT NULL`); n != 1 {
		t.Errorf("%d personal projects, want 1", n)
	}
}

// TestEnsurePersonalOrganizationSlugExhausted: with every slug taken the
// call fails instead of looping, and writes nothing.
func TestEnsurePersonalOrganizationSlugExhausted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	for i, n := range personalSlugHexLengths {
		id := testUUID(t, "c2000000-0000-4000-8000-00000000000"+string(rune('1'+i)))
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: id, Slug: "u-" + strings.Repeat("d", n), Name: "Squatter", CreatedBy: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	store := personalStore(pool)
	store.RandomHex = fixedHex("d")
	if _, err := store.EnsurePersonalOrganization(ctx, "u-dave", PersonalProvisioner{}); err == nil {
		t.Fatal("ensure with every slug taken succeeded")
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v0 = 'u-dave'`); n != 0 {
		t.Errorf("%d bindings left behind", n)
	}
	store.RandomHex = func(int) (string, error) { return "", errors.New("no entropy") }
	if _, err := store.EnsurePersonalOrganization(ctx, "u-dave", PersonalProvisioner{}); err == nil || !strings.Contains(err.Error(), "no entropy") {
		t.Errorf("ensure with a failing source = %v, want its error", err)
	}
}

// TestEnsurePersonalOrganizationWaitsForTheRowLock pins the FOR UPDATE: while
// another transaction holds the organization's row lock, Ensure does not
// return, and once the holder commits it returns the existing organization
// and General without error. The wait is a negative assertion (nothing
// happens), so it is a fixed window, not a poll.
func TestEnsurePersonalOrganizationWaitsForTheRowLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	store := personalStore(pool)
	first, err := store.EnsurePersonalOrganization(ctx, "u-frank", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `SELECT 1 FROM organizations WHERE id = $1 FOR UPDATE`, first.Organization.ID); err != nil {
		t.Fatal(err)
	}
	type result struct {
		res EnsuredPersonalOrganization
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := store.EnsurePersonalOrganization(ctx, "u-frank", PersonalProvisioner{})
		done <- result{res, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("Ensure returned (%+v, %v) while another transaction held the organization's row lock", r.res, r.err)
	case <-time.After(750 * time.Millisecond):
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("Ensure after the lock was released: %v", r.err)
		}
		if r.res.Created || r.res.GeneralID.Valid || r.res.Organization.ID != first.Organization.ID {
			t.Errorf("Ensure = %+v, want the existing organization with no new General", r.res)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("Ensure still blocked 30s after the lock was released")
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects WHERE organization_id = $1`, first.Organization.ID); n != 1 {
		t.Errorf("%d projects, want the one General", n)
	}
}

// TestEnsurePersonalOrganizationGeneral: General is recreated only when the
// organization has no project at all, and racing recreators make one.
func TestEnsurePersonalOrganizationGeneral(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	store := personalStore(pool)
	q := sqlc.New(pool)
	first, err := store.EnsurePersonalOrganization(ctx, "u-erin", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	org := first.Organization.ID

	// A user who made another project and deleted General keeps their choice.
	other := testUUID(t, "e1000000-0000-4000-8000-0000000000e1")
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: other, Slug: "notes", Name: "Notes", CreatedBy: "u-erin", OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	if n, err := q.DeleteProject(ctx, first.GeneralID); err != nil || n != 1 {
		t.Fatalf("delete General = %d, %v", n, err)
	}
	res, err := store.EnsurePersonalOrganization(ctx, "u-erin", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created || res.GeneralID.Valid {
		t.Errorf("with another project, Created=%v GeneralID.Valid=%v, want General left deleted", res.Created, res.GeneralID.Valid)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects WHERE organization_id = $1`, org); n != 1 {
		t.Errorf("%d projects, want only Notes", n)
	}

	// A user who deleted everything gets General back, once, however many race.
	if n, err := q.DeleteProject(ctx, other); err != nil || n != 1 {
		t.Fatalf("delete Notes = %d, %v", n, err)
	}
	out := ensureConcurrently(t, store, "u-erin", 10)
	generals := 0
	for _, r := range out {
		if r.Created {
			t.Error("a call reported creating the organization again")
		}
		if r.GeneralID.Valid {
			generals++
		}
	}
	if generals != 1 {
		t.Errorf("%d callers recreated General, want 1", generals)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects WHERE organization_id = $1 AND slug = 'general'`, org); n != 1 {
		t.Errorf("%d General projects, want 1", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v0 = 'u-erin'`); n != 1 {
		t.Errorf("%d bindings, want the original 1", n)
	}
}

// TestEnsurePersonalOrganizationBadSubject: a subject CheckGrantee refuses
// creates nothing.
func TestEnsurePersonalOrganizationBadSubject(t *testing.T) {
	t.Parallel()
	pool := conversationPool(t)
	for _, sub := range []string{"", "  ", " u-x", "org:abc", "token:abc"} {
		if _, err := personalStore(pool).EnsurePersonalOrganization(context.Background(), sub, PersonalProvisioner{}); err == nil {
			t.Errorf("ensure for %q succeeded", sub)
		}
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM organizations WHERE personal_owner IS NOT NULL`); n != 0 {
		t.Errorf("%d personal organizations after refused subjects", n)
	}
	if _, err := personalStore(pool).EnsurePersonalOrganization(context.Background(), "", PersonalProvisioner{}); !errors.Is(err, ErrEmptySubject) {
		t.Errorf("empty subject = %v, want ErrEmptySubject", err)
	}
}

// TestPersonalOwnerConstraints: the schema, not only the store, holds the
// rules: one personal organization per owner, the owner is the creator, the
// install organization is never personal, and team organizations (NULL) do
// not collide.
func TestPersonalOwnerConstraints(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	insert := func(id, slug, createdBy string, owner any, install bool) error {
		_, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, personal_owner, is_install) VALUES ($1, $2, 'N', $3, $4, $5)`,
			id, slug, createdBy, owner, install)
		return err
	}
	constraint := func(err error) string {
		code, name := pgCode(err)
		return code + " " + name
	}
	if err := insert("d1000000-0000-4000-8000-0000000000a1", "pa", "u1", "u1", false); err != nil {
		t.Fatalf("a personal organization: %v", err)
	}
	if got := constraint(insert("d1000000-0000-4000-8000-0000000000a2", "pb", "u1", "u1", false)); got != "23505 organizations_personal_owner_key" {
		t.Errorf("a second personal organization for one owner = %q", got)
	}
	if got := constraint(insert("d1000000-0000-4000-8000-0000000000a3", "pc", "u1", "u2", false)); got != "23514 organizations_personal_owner_created_by" {
		t.Errorf("personal_owner other than created_by = %q", got)
	}
	if got := constraint(insert(InstallOrganizationID, "install", "u3", "u3", true)); got != "23514 organizations_personal_not_install" {
		t.Errorf("a personal install organization = %q", got)
	}
	for i, slug := range []string{"team-a", "team-b"} {
		id := "d1000000-0000-4000-8000-0000000000b" + string(rune('1'+i))
		if err := insert(id, slug, "u1", nil, false); err != nil {
			t.Errorf("team organization %s with NULL personal_owner: %v", slug, err)
		}
	}
}

// TestEnsurePersonalOrganizationProvisionRollsBack (IMM-2734): Provision runs
// inside the transaction. A failure leaves no organization, binding or project
// behind, wraps ErrProvision, and the retry (which provisions again) succeeds;
// a successful Provision runs exactly once, for General's id, and never on a
// later call.
func TestEnsurePersonalOrganizationProvisionRollsBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	store := personalStore(pool)
	const owner = "u-gina"
	var provisioned []pgtype.UUID
	var removed int
	fail := errors.New("cluster down")
	prov := PersonalProvisioner{
		Provision: func(_ context.Context, p pgtype.UUID) error {
			provisioned = append(provisioned, p)
			if len(provisioned) == 1 {
				return fail
			}
			return nil
		},
		Remove: func(context.Context, pgtype.UUID) { removed++ },
	}
	if _, err := store.EnsurePersonalOrganization(ctx, owner, prov); !errors.Is(err, ErrProvision) || !errors.Is(err, fail) {
		t.Fatalf("first call error = %v, want ErrProvision wrapping the cause", err)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM organizations WHERE personal_owner = $1`, owner); n != 0 {
		t.Errorf("organizations after a failed provision = %d, want 0", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE v0 = $1`, owner); n != 0 {
		t.Errorf("bindings after a failed provision = %d, want 0", n)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM projects WHERE id = $1`, provisioned[0]); n != 0 {
		t.Errorf("General rows after a failed provision = %d, want 0", n)
	}
	if removed != 1 {
		t.Errorf("Remove ran %d times after a failed provision, want 1", removed)
	}
	res, err := store.EnsurePersonalOrganization(ctx, owner, prov)
	if err != nil || !res.Created || len(provisioned) != 2 || provisioned[1] != res.GeneralID {
		t.Fatalf("retry = %+v, %v, provisioned %d; want Created, General provisioned once more", res, err, len(provisioned))
	}
	if _, err := store.EnsurePersonalOrganization(ctx, owner, prov); err != nil || len(provisioned) != 2 {
		t.Errorf("a later call: %v, provisioned %d, want no error and still 2", err, len(provisioned))
	}
}

// TestEnsurePersonalOrganizationRemovesAfterAFailedCommit (IMM-2734): when the
// commit itself fails, after Provision succeeded, the volumes Provision made
// are removed once and nothing is left in the database. Provision cancels the
// caller's context after doing its work, so the commit cannot run.
func TestEnsurePersonalOrganizationRemovesAfterAFailedCommit(t *testing.T) {
	t.Parallel()
	pool := conversationPool(t)
	store := personalStore(pool)
	const owner = "u-hana"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var provisioned []pgtype.UUID
	var removed []pgtype.UUID
	prov := PersonalProvisioner{
		Provision: func(_ context.Context, p pgtype.UUID) error {
			provisioned = append(provisioned, p)
			cancel()
			return nil
		},
		Remove: func(_ context.Context, p pgtype.UUID) { removed = append(removed, p) },
	}
	_, err := store.EnsurePersonalOrganization(ctx, owner, prov)
	if err == nil || !strings.Contains(err.Error(), "commit") {
		t.Fatalf("error = %v, want a commit failure", err)
	}
	if len(provisioned) != 1 || len(removed) != 1 || removed[0] != provisioned[0] {
		t.Errorf("provisioned %v, removed %v; want the one General removed once", provisioned, removed)
	}
	if n := countWhere(t, pool, `SELECT count(*) FROM organizations WHERE personal_owner = $1`, owner); n != 0 {
		t.Errorf("organizations after a failed commit = %d, want 0", n)
	}
}

// TestEnsurePersonalOrganizationRestoresTheOwnerBinding (IMM-2734): blocking a
// user strips their bindings and unblocking does not restore them, so the next
// ensure finds the organization but not the Owner binding. It writes the
// binding back once (BindingRestored) and a further call leaves it alone.
func TestEnsurePersonalOrganizationRestoresTheOwnerBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	store := personalStore(pool)
	const owner = "u-hana"
	first, err := store.EnsurePersonalOrganization(ctx, owner, PersonalProvisioner{})
	if err != nil || !first.Created || first.BindingRestored {
		t.Fatalf("first = %+v, %v; want Created and no restore", first, err)
	}
	domain := OrganizationDomain(first.Organization.ID)
	owned := func() int {
		return countWhere(t, pool, `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v0 = $1 AND v1 = $2 AND v2 = $3`, owner, OrganizationOwnerRole, domain)
	}
	// Block: every binding of the user goes.
	if _, err := pool.Exec(ctx, `DELETE FROM casbin_rule WHERE v0 = $1`, owner); err != nil {
		t.Fatal(err)
	}
	if n := owned(); n != 0 {
		t.Fatalf("bindings after the strip = %d, want 0", n)
	}
	again, err := store.EnsurePersonalOrganization(ctx, owner, PersonalProvisioner{})
	if err != nil || again.Created || !again.BindingRestored || again.Organization.ID != first.Organization.ID {
		t.Fatalf("after unblock = %+v, %v; want the same organization with BindingRestored", again, err)
	}
	if n := owned(); n != 1 {
		t.Errorf("Owner bindings after the restore = %d, want 1", n)
	}
	third, err := store.EnsurePersonalOrganization(ctx, owner, PersonalProvisioner{})
	if err != nil || third.BindingRestored || owned() != 1 {
		t.Errorf("a further call = %+v, %v, bindings %d; want no restore and still 1", third, err, owned())
	}
}

// TestPersonalDomains (IMM-2735): the invite-only gate's question, in SQL. Of
// a mixed set, only a personal organization's own domain and the id of a
// project inside it come back; the install default organization, one of its
// projects, the global domain, an unknown id and an empty string do not.
func TestPersonalDomains(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	store := personalStore(pool)
	res, err := store.EnsurePersonalOrganization(ctx, "u-gate", PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	team := pgtype.UUID{Bytes: [16]byte{0xee, 1}, Valid: true}
	newProject(t, pool, team, "gate-team")
	personalOrg := OrganizationDomain(res.Organization.ID)
	general, _ := res.GeneralID.Value()
	teamID, _ := team.Value()
	in := []string{
		personalOrg, general.(string), // personal
		OrganizationDomain(DefaultOrganization()), teamID.(string), Global,
		"ee000000-0000-4000-8000-0000000000ff", "org:ee000000-0000-4000-8000-0000000000fe", "",
	}
	got, err := store.PersonalDomains(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{personalOrg: true, general.(string): true}
	if len(got) != len(want) {
		t.Fatalf("PersonalDomains = %v, want exactly %v", got, want)
	}
	for _, d := range got {
		if !want[d] {
			t.Errorf("PersonalDomains returned %q, which is not personal", d)
		}
	}
	if none, err := store.PersonalDomains(ctx, nil); err != nil || len(none) != 0 {
		t.Errorf("PersonalDomains(nil) = %v, %v; want none", none, err)
	}
}
