package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
)

// The routes IMM-2841 opens to organization tokens, against the real test
// Postgres and the real enforcer, through the project rig.

func (rig *projectRig) mintOrgTokenFor(t *testing.T, org, name, role string, perms []string, by string) string {
	t.Helper()
	secret, _, err := db.MintTokenWith(context.Background(), rig.tokens, db.OrganizationTokenTarget(mustUUID(t, org)), name, role, perms, by, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func (rig *projectRig) mintInstallFor(t *testing.T, name string, perms []string) string {
	t.Helper()
	now := time.Now()
	secret, _, err := db.MintTokenWith(context.Background(), rig.tokens, db.InstallTokenTarget(), name, "", perms, subAdmin, now.Add(time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// doTokenBody is doToken with a JSON body.
func (rig *projectRig) doTokenBody(t *testing.T, secret, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+secret)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *projectRig) createdBy(t *testing.T, slug string) string {
	t.Helper()
	var by string
	if err := rig.pool.QueryRow(context.Background(), `SELECT created_by FROM projects WHERE slug = $1`, slug).Scan(&by); err != nil {
		t.Fatalf("read created_by of %s: %v", slug, err)
	}
	return by
}

// A Custom organization token holding Projects: Create makes a project in its
// own organization: the row's created_by is the token's actor (never a
// person), the volumes are provisioned as for a person, and the answer shows
// no created_by. The token then lists the project and sees its organization.
func TestOrganizationTokenCreatesAProject(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	other := rig.createOrg(t, "other")
	tok := rig.mintOrgTokenFor(t, acme, "maker", "", []string{"Projects: Create", "Projects: Read"}, subAdmin)

	rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"web","name":"Web"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "created_by") {
		t.Errorf("answer shows created_by to a token: %s", rec.Body)
	}
	var p Project
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	if want := "token:org:" + acme + ":maker"; rig.createdBy(t, "web") != want {
		t.Errorf("created_by = %q, want the token's actor %q", rig.createdBy(t, "web"), want)
	}
	if p.OrganizationSlug != "acme" {
		t.Errorf("organization slug = %q, want acme", p.OrganizationSlug)
	}
	if got := rig.volumes.provisions; len(got) != 1 || got[0] != p.ID {
		t.Errorf("volumes provisioned for %v, want the new project %s", got, p.ID)
	}
	// Exactly one organization audit row records it, actor the token's
	// actor (owner decision 2026-11-27); the 409 below adds none.
	if got := rig.projectAuditRows(t, acme); !reflect.DeepEqual(got, []string{"token:org:" + acme + ":maker|project|create|web (by token maker)"}) {
		t.Errorf("audit rows after the token's create = %v", got)
	}
	// By id as well, and a duplicate slug is the person's 409.
	if rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/"+acme+"/projects", `{"slug":"web","name":"Again"}`); rec.Code != http.StatusConflict {
		t.Errorf("duplicate slug = %d, want 409: %s", rec.Code, rec.Body)
	}
	if got := rig.projectAuditRows(t, acme); len(got) != 1 {
		t.Errorf("a refused duplicate left %d audit rows, want 1", len(got))
	}
	// It lists its project and its organization, and not another's.
	list := rig.doToken(t, tok, http.MethodGet, ProjectsPath)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"slug":"web"`) {
		t.Errorf("token list = %d %s, want the new project", list.Code, list.Body)
	}
	orgs := rig.doToken(t, tok, http.MethodGet, OrganizationsPath)
	var got ListOrganizationsOutput
	if err := json.Unmarshal(orgs.Body.Bytes(), &got.Body); err != nil || orgs.Code != http.StatusOK {
		t.Fatalf("GET /orgs = %d %s (%v)", orgs.Code, orgs.Body, err)
	}
	if len(got.Body.Organizations) != 1 || got.Body.Organizations[0].ID != acme || got.Body.Organizations[0].CreatedBy != "" {
		t.Errorf("GET /orgs = %+v, want only acme without created_by (other is %s)", got.Body.Organizations, other)
	}
	if user := rig.do(t, subAdmin, http.MethodGet, OrganizationsPath, ""); !strings.Contains(user.Body.String(), `"slug":"other"`) {
		t.Errorf("control: a user lists %s, want other too", user.Body)
	}
}

// A failed volume provision keeps nothing and answers 503 for a token as for
// a person; allowed_providers, even null, is refused for a token (it can
// never hold Providers: Read), and creates nothing.
func TestOrganizationTokenCreateKeepsTheProjectLimits(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	tok := rig.mintOrgTokenFor(t, acme, "maker", "", []string{"Projects: Create"}, subAdmin)

	rig.volumes.failProvision = true
	if rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"nope","name":"Nope"}`); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("failed provision = %d, want 503: %s", rec.Code, rec.Body)
	}
	if n := rig.projectRows(t, "nope"); n != 0 {
		t.Errorf("%d rows kept after a failed provision, want none", n)
	}
	rig.volumes.failProvision = false
	for _, body := range []string{`{"slug":"narrow","name":"N","allowed_providers":[]}`, `{"slug":"narrow","name":"N","allowed_providers":null}`} {
		rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/acme/projects", body)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), providersReadNeeded) {
			t.Errorf("%s = %d %s, want 403 %q", body, rec.Code, rec.Body, providersReadNeeded)
		}
		if n := rig.projectRows(t, "narrow"); n != 0 {
			t.Errorf("%d rows kept after a refused allowed_providers, want none", n)
		}
	}
}

// Every token that must not create a project is refused with 403 and nothing
// is made: a preset (no preset holds Projects: Create), a Custom set without
// it, another organization's token with it (the same refusal as for an
// organization that does not exist), a project token and an install token.
func TestTokensThatMayNotCreateAProject(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	other := rig.createOrg(t, "other")
	foreign := rig.mintOrgTokenFor(t, other, "foreign", "", []string{"Projects: Create"}, subAdmin)
	target := rig.create(t, `{"slug":"existing","name":"E"}`)
	tokens := map[string]string{
		"preset project agent client": rig.mintOrgTokenFor(t, acme, "pac", db.ProjectAgentClientRole, nil, subAdmin),
		"custom without create":       rig.mintOrgTokenFor(t, acme, "ro", "", []string{"Projects: Read"}, subAdmin),
		"another organization's":      foreign,
		"project token":               rig.mintFor(t, target.ID, "proj"),
		"install token":               rig.mintInstallFor(t, "ops", []string{"Organizations: Read"}),
	}
	for name, tok := range tokens {
		rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"sneak","name":"S"}`)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403: %s", name, rec.Code, rec.Body)
		}
		if n := rig.projectRows(t, "sneak"); n != 0 {
			t.Errorf("%s made a project", name)
		}
	}
	// Another organization's token cannot tell a real organization from a missing one.
	real := rig.doTokenBody(t, foreign, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"sneak","name":"S"}`)
	missing := rig.doTokenBody(t, foreign, http.MethodPost, OrganizationsPath+"/no-such-org/projects", `{"slug":"sneak","name":"S"}`)
	if real.Code != missing.Code || real.Body.String() != missing.Body.String() {
		t.Errorf("existing org refusal %d %s differs from missing org refusal %d %s", real.Code, real.Body, missing.Code, missing.Body)
	}
}

// The creator ceiling is checked at mint: a creator who does not hold
// Projects: Create in the organization cannot mint a token that does, and one
// who does can. A token keeps its set afterwards, so the create at use time
// repeats no check on its creator.
func TestProjectsCreateCeilingAtMint(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	authz := CasbinAuthorizer{Enforcer: rig.enforcer, Personal: db.NoPersonalDomains{}}
	if _, err := rig.enforcer.AddGroupingPolicy(subOrgManager, db.OrganizationManagerRole, orgDomain(t, acme)); err != nil {
		t.Fatal(err)
	}
	target := db.OrganizationTokenTarget(mustUUID(t, acme))
	missing, err := TokenCeilingMissing(authz, subOrgManager, target, mustUUID(t, acme), []string{"Projects: Create"})
	if err != nil || missing != "" {
		t.Errorf("an organization manager minting Projects: Create = %q, %v, want none missing", missing, err)
	}
	missing, err = TokenCeilingMissing(authz, subReaderA, target, mustUUID(t, acme), []string{"Projects: Create"})
	if err != nil || missing != "Projects: Create" {
		t.Errorf("a user with no organization role minting Projects: Create = %q, %v, want Projects: Create missing", missing, err)
	}
}

// projectAuditRows is the organization's kind-project audit rows as
// actor|kind|action|subject, oldest first.
func (rig *projectRig) projectAuditRows(t *testing.T, org string) []string {
	t.Helper()
	rows, err := rig.pool.Query(context.Background(), `SELECT actor || '|' || kind || '|' || action || '|' || subject FROM organization_audit_events WHERE organization_id = $1 AND kind = 'project' ORDER BY at, id`, mustUUID(t, org))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// A person's create of a project writes no organization audit row (only a
// token's is recorded), and a failed audit write rolls a token's project
// back: no project, no row, 500.
func TestTokenProjectCreateAuditRollsBackAndPersonIsNotAudited(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"mine","name":"Mine"}`); rec.Code != http.StatusCreated {
		t.Fatalf("person create = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.projectAuditRows(t, acme); len(got) != 0 {
		t.Errorf("a person's create wrote audit rows %v", got)
	}
	tok := rig.mintOrgTokenFor(t, acme, "maker", "", []string{"Projects: Create"}, subAdmin)
	if _, err := rig.pool.Exec(context.Background(), `CREATE FUNCTION fail_project_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit refused'; END $$;
		CREATE TRIGGER fail_project_audit BEFORE INSERT ON organization_audit_events FOR EACH ROW WHEN (NEW.kind = 'project') EXECUTE FUNCTION fail_project_audit()`); err != nil {
		t.Fatal(err)
	}
	if rec := rig.doTokenBody(t, tok, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"lost","name":"Lost"}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("create with a failing audit = %d, want 500: %s", rec.Code, rec.Body)
	}
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM projects WHERE slug = 'lost'`).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d projects named lost survive a failed audit (%v)", n, err)
	}
}
