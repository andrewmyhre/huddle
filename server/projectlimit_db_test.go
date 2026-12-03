package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The per-organization project limit (IMM-2849), against the real test
// Postgres and the real enforcer, through the project rig.

// setLimit writes organization_settings.project_limit directly, as the
// Admin's route does, so a test that is not about the route needs no
// request.
func (rig *projectRig) setLimit(t *testing.T, org string, limit int) {
	t.Helper()
	if _, err := rig.pool.Exec(context.Background(),
		`INSERT INTO organization_settings (organization_id, provider_organization_id, project_limit) VALUES ($1, $1, $2)
		 ON CONFLICT (organization_id) DO UPDATE SET project_limit = excluded.project_limit`, org, limit); err != nil {
		t.Fatal(err)
	}
}

func (rig *projectRig) orgProjectCount(t *testing.T, org string) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM projects WHERE organization_id = $1`, org).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (rig *projectRig) postProject(t *testing.T, as, org, slug string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, as, http.MethodPost, OrganizationsPath+"/"+org+"/projects", `{"slug":"`+slug+`","name":"`+slug+`"}`)
}

func (rig *projectRig) readLimit(t *testing.T, as, org string) (ProjectLimit, int) {
	t.Helper()
	rec := rig.do(t, as, http.MethodGet, OrganizationsPath+"/"+org+"/project-limit", "")
	var got ProjectLimit
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
	}
	return got, rec.Code
}

// A create at the limit is 409 for a person and for a token, names the limit,
// and provisions nothing, stores nothing and audits nothing; one under it
// succeeds, and the project that reaches the limit is the last.
func TestProjectCreateRefusedAtTheLimit(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	rig.setLimit(t, acme, 2)
	tok := rig.mintOrgTokenFor(t, acme, "maker", "", []string{"Projects: Create"}, subAdmin)

	if rec := rig.postProject(t, subAdmin, "acme", "one"); rec.Code != http.StatusCreated {
		t.Fatalf("first create under the limit = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"two","name":"two"}`); rec.Code != http.StatusCreated {
		t.Fatalf("second create (to the limit, by a token) = %d %s", rec.Code, rec.Body)
	}
	provisioned := len(rig.volumes.provisions)
	auditRows := len(rig.projectAuditRows(t, acme))

	person := rig.postProject(t, subAdmin, "acme", "three")
	viaToken := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/"+acme+"/projects", `{"slug":"four","name":"four"}`)
	for who, rec := range map[string]*httptest.ResponseRecorder{"a person": person, "a token": viaToken} {
		if rec.Code != http.StatusConflict {
			t.Errorf("create at the limit by %s = %d %s, want 409", who, rec.Code, rec.Body)
		}
		if !strings.Contains(rec.Body.String(), "limit of 2 projects") || !strings.Contains(rec.Body.String(), "acme") {
			t.Errorf("409 for %s does not name the organization and the limit: %s", who, rec.Body)
		}
	}
	if got := len(rig.volumes.provisions); got != provisioned {
		t.Errorf("a refused create provisioned %d more volume sets, want none", got-provisioned)
	}
	if got := len(rig.volumes.removes); got != 0 {
		t.Errorf("a refused create called Remove %d times, want 0 (nothing was made)", got)
	}
	if rig.projectRows(t, "three") != 0 || rig.projectRows(t, "four") != 0 {
		t.Error("a refused create stored a row")
	}
	if got := len(rig.projectAuditRows(t, acme)); got != auditRows {
		t.Errorf("a refused token create wrote %d audit rows, want none", got-auditRows)
	}
	// Another organization is not counted against this one.
	other := rig.createOrg(t, "other")
	if rec := rig.postProject(t, subAdmin, other, "elsewhere"); rec.Code != http.StatusCreated {
		t.Errorf("create in another organization = %d %s, want 201", rec.Code, rec.Body)
	}
}

// With no override an organization has the default limit, 50, which the
// read shows as not custom.
func TestProjectLimitDefaultsToFifty(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	got, code := rig.readLimit(t, subAdmin, "acme")
	if code != http.StatusOK || got.ProjectLimit != 50 || got.Custom || got.ProjectCount != 0 {
		t.Errorf("default limit = %d %+v, want 50, not custom, 0 projects", code, got)
	}
	if db.DefaultProjectLimit != 50 {
		t.Errorf("DefaultProjectLimit = %d, want 50", db.DefaultProjectLimit)
	}
	// Fill to 49 straight in SQL, then one more create passes and the next is refused.
	if _, err := rig.pool.Exec(context.Background(),
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		 SELECT gen_random_uuid(), 'p' || g, 'p', 'x', false, $1 FROM generate_series(1, 49) g`, acme); err != nil {
		t.Fatal(err)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "fiftieth"); rec.Code != http.StatusCreated {
		t.Fatalf("the 50th project = %d %s, want 201", rec.Code, rec.Body)
	}
	rec := rig.postProject(t, subAdmin, "acme", "fiftyfirst")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "limit of 50 projects") {
		t.Errorf("the 51st project = %d %s, want 409 naming 50", rec.Code, rec.Body)
	}
	if got, _ := rig.readLimit(t, subAdmin, "acme"); got.ProjectCount != 50 || got.ProjectLimit != 50 {
		t.Errorf("read after = %+v", got)
	}
}

// The Admin sets and clears the limit; an Organization Owner, who holds
// Organizations: Patch in its own organization, may not, and neither may an
// Organization Manager, a token or an anonymous caller. A new limit takes
// effect on the next create.
func TestOnlyTheAdminSetsTheProjectLimit(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	if _, err := rig.enforcer.AddGroupingPolicy(subReaderA, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, acme))); err != nil {
		t.Fatal(err)
	}
	path := AdminOrganizationsPath + "/" + acme + "/project-limit"
	tok := rig.mintOrgTokenFor(t, acme, "maker", "", []string{"Projects: Create"}, subAdmin)

	for _, who := range []string{subReaderA, subGlobalManager, subNobody} {
		if rec := rig.do(t, who, http.MethodPut, path, `{"project_limit":1000}`); rec.Code != http.StatusForbidden {
			t.Errorf("PUT project-limit as %s = %d %s, want 403", who, rec.Code, rec.Body)
		}
	}
	if rec := rig.doTokenBody(t, tok, http.MethodPut, path, `{"project_limit":1000}`); rec.Code != http.StatusForbidden {
		t.Errorf("PUT project-limit with an organization token = %d %s, want 403", rec.Code, rec.Body)
	}
	if got, _ := rig.readLimit(t, subAdmin, "acme"); got.Custom || got.ProjectLimit != 50 {
		t.Fatalf("a refused PUT changed the limit: %+v", got)
	}

	if rec := rig.do(t, subAdmin, http.MethodPut, path, `{"project_limit":1}`); rec.Code != http.StatusOK {
		t.Fatalf("Admin PUT = %d %s", rec.Code, rec.Body)
	}
	if got, _ := rig.readLimit(t, subReaderA, "acme"); !got.Custom || got.ProjectLimit != 1 {
		t.Errorf("limit after the Admin set 1 = %+v, an Owner reads it", got)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "one"); rec.Code != http.StatusCreated {
		t.Fatalf("create under the new limit = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "two"); rec.Code != http.StatusConflict {
		t.Errorf("create past the new limit = %d %s, want 409", rec.Code, rec.Body)
	}
	// Raising it is the override: the Admin's only way past a full organization.
	if rec := rig.do(t, subAdmin, http.MethodPut, path, `{"project_limit":2}`); rec.Code != http.StatusOK {
		t.Fatalf("Admin raises = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "two"); rec.Code != http.StatusCreated {
		t.Errorf("create after the Admin raised the limit = %d %s", rec.Code, rec.Body)
	}
	// Null goes back to the default.
	rec := rig.do(t, subAdmin, http.MethodPut, path, `{"project_limit":null}`)
	var got ProjectLimit
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK || got.Custom || got.ProjectLimit != 50 {
		t.Errorf("PUT null = %d %s, want the default 50, not custom", rec.Code, rec.Body)
	}
	for _, body := range []string{`{"project_limit":-1}`, `{"project_limit":100001}`, `{}`} {
		if rec := rig.do(t, subAdmin, http.MethodPut, path, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PUT %s = %d %s, want 422", body, rec.Code, rec.Body)
		}
	}
	if rec := rig.do(t, subAdmin, http.MethodPut, AdminOrganizationsPath+"/11111111-1111-4111-8111-111111111111/project-limit", `{"project_limit":3}`); rec.Code != http.StatusNotFound {
		t.Errorf("PUT for an organization that does not exist = %d %s, want 404", rec.Code, rec.Body)
	}
}

// An organization already over its limit (the Admin lowered it below the
// count) keeps every project: creates are refused until it is under, and
// deleting one project does not make room until the count is below the limit.
func TestProjectLimitBelowTheCountDeletesNothing(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	var ids []string
	for _, slug := range []string{"a", "b", "c"} {
		rec := rig.postProject(t, subAdmin, "acme", slug)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", slug, rec.Code, rec.Body)
		}
		ids = append(ids, decodeProject(t, rec).ID)
	}
	path := AdminOrganizationsPath + "/" + acme + "/project-limit"
	if rec := rig.do(t, subAdmin, http.MethodPut, path, `{"project_limit":2}`); rec.Code != http.StatusOK {
		t.Fatalf("lower the limit = %d %s", rec.Code, rec.Body)
	}
	if n := rig.orgProjectCount(t, acme); n != 3 {
		t.Fatalf("lowering the limit left %d projects, want 3 kept", n)
	}
	if got, _ := rig.readLimit(t, subAdmin, "acme"); got.ProjectCount != 3 || got.ProjectLimit != 2 {
		t.Errorf("read = %+v, want 3 projects against a limit of 2", got)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "d"); rec.Code != http.StatusConflict {
		t.Errorf("create while over the limit = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+ids[0], ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "d"); rec.Code != http.StatusConflict {
		t.Errorf("create at the limit after one delete = %d %s, want 409 (2 of 2)", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+ids[1], ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.postProject(t, subAdmin, "acme", "d"); rec.Code != http.StatusCreated {
		t.Errorf("create under the limit after two deletes = %d %s, want 201", rec.Code, rec.Body)
	}
}

// Two creates racing at limit-1 cannot both succeed: one is 201 and the
// other 409, and the organization ends at exactly its limit. The second
// waits on the organization's advisory lock until the first commits (provisioning is
// slowed so the first holds it long enough for both to be past the count
// without the lock).
func TestProjectCreateRaceAtTheLimit(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	rig.setLimit(t, acme, 3)
	for _, slug := range []string{"a", "b"} {
		if rec := rig.postProject(t, subAdmin, "acme", slug); rec.Code != http.StatusCreated {
			t.Fatalf("seed %s = %d %s", slug, rec.Code, rec.Body)
		}
	}
	rig.volumes.onProvision = func() { time.Sleep(300 * time.Millisecond) }

	start := make(chan struct{})
	var wg sync.WaitGroup
	codes := make([]int, 2)
	for i, slug := range []string{"x", "y"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = rig.postProject(t, subAdmin, "acme", slug).Code
		}()
	}
	close(start)
	wg.Wait()

	created, refused := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			refused++
		}
	}
	if created != 1 || refused != 1 {
		t.Errorf("racing creates at limit-1 answered %v, want one 201 and one 409", codes)
	}
	if n := rig.orgProjectCount(t, acme); n != 3 {
		t.Errorf("organization holds %d projects after the race, want exactly its limit of 3", n)
	}
	if got := len(rig.volumes.provisions); got != 3 {
		t.Errorf("%d volume sets provisioned in all, want 3 (the loser provisioned nothing)", got)
	}
}

// The limit shares organization_settings with the organization's default
// provider; each write keeps the other's column, and the table refuses a
// limit outside 0 to 100000.
func TestProjectLimitSharesTheSettingsRowWithTheDefault(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	acme := rig.createOrg(t, "acme")
	org := mustUUID(t, acme)
	q := sqlc.New(rig.pool)

	// Limit first, then a default: the default's upsert keeps the limit.
	if _, err := q.SetOrganizationProjectLimit(ctx, sqlc.SetOrganizationProjectLimitParams{OrganizationID: org, ProjectLimit: pgtype.Int4{Int32: 7, Valid: true}}); err != nil {
		t.Fatal(err)
	}
	provider := mustUUID(t, "a1111111-1111-4111-8111-1111111111a1")
	if _, err := rig.pool.Exec(ctx, `INSERT INTO providers (id, name, kind, base_url, credential_ciphertext, organization_id) VALUES ($1, 'p', 'anthropic_api_key', 'https://example.test', 'x', $2)`, provider, org); err != nil {
		t.Fatal(err)
	}
	if _, err := q.SetOrganizationDefault(ctx, sqlc.SetOrganizationDefaultParams{OrganizationID: org, DefaultProviderID: provider, DefaultModel: pgtype.Text{String: "m", Valid: true}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := rig.readLimit(t, subAdmin, "acme"); got.ProjectLimit != 7 || !got.Custom {
		t.Errorf("the limit after a default was set = %+v, want 7 kept", got)
	}
	// Then the limit cleared: the default stays.
	if _, err := q.SetOrganizationProjectLimit(ctx, sqlc.SetOrganizationProjectLimitParams{OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	st, err := q.GetOrganizationSettings(ctx, org)
	if err != nil || st.DefaultProviderID != provider || st.DefaultModel.String != "m" {
		t.Errorf("the default after the limit was cleared = %+v, %v, want it kept", st, err)
	}
	for _, bad := range []int{-1, 100001} {
		if _, err := rig.pool.Exec(ctx, `UPDATE organization_settings SET project_limit = $1 WHERE organization_id = $2`, bad, org); err == nil {
			t.Errorf("organization_settings accepted project_limit %d", bad)
		}
	}
}

// The limit's lock is not a row lock: an organization write (a rename, which
// takes the row lock itself) completes while a create is stuck in volume
// provisioning, instead of stalling behind it for up to the provision
// timeout. Kills: the check taking FOR NO KEY UPDATE on the organization row
// (the rename then waits until the create finishes and the test times out
// waiting, an assertion on the rename's completion).
func TestOrganizationWriteIsNotHeldUpByASlowCreate(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	rig.createOrg(t, "acme")
	started, release := make(chan struct{}), make(chan struct{})
	rig.volumes.onProvision = func() {
		close(started)
		<-release
	}
	created := make(chan int, 1)
	go func() { created <- rig.postProject(t, subAdmin, "acme", "slow").Code }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("the create never reached provisioning")
	}
	renamed := make(chan int, 1)
	go func() {
		renamed <- rig.do(t, subAdmin, http.MethodPatch, OrganizationsPath+"/acme", `{"name":"Renamed"}`).Code
	}()
	select {
	case code := <-renamed:
		if code != http.StatusOK {
			t.Errorf("rename during a slow create = %d, want 200", code)
		}
	case <-time.After(3 * time.Second):
		t.Error("the rename was still waiting 3s into a slow create: the create holds a lock on the organization row")
	}
	close(release)
	if code := <-created; code != http.StatusCreated {
		t.Errorf("the slow create = %d, want 201", code)
	}
}
