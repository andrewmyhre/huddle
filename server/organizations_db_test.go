package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db"
)

// The organizations API (IMM-2184) against the real test Postgres and the
// real enforcer over it, through the project rig, which also serves the
// organization routes. The permission matrix is in organizations_test.go,
// on the in-memory store; these pin the SQL and the project side.

// createOrg creates an organization as the admin and returns its id.
func (rig *projectRig) createOrg(t *testing.T, slug string) string {
	t.Helper()
	rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath, `{"slug":"`+slug+`","name":"`+strings.ToUpper(slug)+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /orgs %s = %d %s", slug, rec.Code, rec.Body)
	}
	var o Organization
	if err := json.Unmarshal(rec.Body.Bytes(), &o); err != nil {
		t.Fatal(err)
	}
	// subGlobalManager, once a global Manager, works in every organization.
	if _, err := rig.enforcer.AddGroupingPolicy(subGlobalManager, db.OrganizationManagerRole, db.OrganizationDomain(mustUUID(t, o.ID))); err != nil {
		t.Fatal(err)
	}
	return o.ID
}

// TestOrganizationProjectCreate: an Organization Manager creates a project
// in its own organization through /orgs/{orgID}/projects, by slug or id,
// and not in another; the row carries the organization's id and slug. A
// global create takes the organization in its body, the default when it
// names none, and 422 for one that does not exist.
func TestOrganizationProjectCreate(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	if _, err := rig.enforcer.AddGroupingPolicy(subOrgManager, db.OrganizationManagerRole, orgDomain(t, acme)); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path, body string
		want       int
	}{
		{OrganizationsPath + "/acme/projects", `{"slug":"web","name":"Web"}`, http.StatusCreated},
		{OrganizationsPath + "/" + acme + "/projects", `{"slug":"backend","name":"Backend"}`, http.StatusCreated},
		{OrganizationsPath + "/acme/projects", `{"slug":"web","name":"Again"}`, http.StatusConflict},
		{OrganizationsPath + "/default/projects", `{"slug":"x","name":"X"}`, http.StatusForbidden},
	} {
		rec := rig.do(t, subOrgManager, http.MethodPost, c.path, c.body)
		if rec.Code != c.want {
			t.Errorf("POST %s %s = %d %s, want %d", c.path, c.body, rec.Code, rec.Body, c.want)
			continue
		}
		if c.want == http.StatusCreated {
			p := decodeProject(t, rec)
			if p.OrganizationID != acme || p.OrganizationSlug != "acme" {
				t.Errorf("POST %s: organization %s/%s, want %s/acme", c.path, p.OrganizationID, p.OrganizationSlug, acme)
			}
		}
	}
	// A global caller creates in any organization, by slug or id, through the path.
	for _, c := range []struct{ path, slug, want string }{
		{OrganizationsPath + "/acme/projects", "g1", "acme"},
		{OrganizationsPath + "/" + acme + "/projects", "g2", "acme"},
		{defaultOrgProjectsPath, "g3", "default"},
	} {
		rec := rig.do(t, subGlobalManager, http.MethodPost, c.path, `{"slug":"`+c.slug+`","name":"G"}`)
		if rec.Code != http.StatusCreated {
			t.Errorf("global POST %s = %d %s", c.path, rec.Code, rec.Body)
			continue
		}
		if p := decodeProject(t, rec); p.OrganizationSlug != c.want {
			t.Errorf("global POST %s: organization %s, want %s", c.path, p.OrganizationSlug, c.want)
		}
	}
	// Nobody holds Projects: Create globally (IMM-2254), so an organization
	// that does not exist answers 403, as one the caller is not in does.
	if rec := rig.do(t, subGlobalManager, http.MethodPost, OrganizationsPath+"/c0000000-0000-4000-8000-0000000000c0/projects", `{"slug":"z","name":"Z"}`); rec.Code != http.StatusForbidden {
		t.Errorf("POST in a missing organization = %d %s, want 403", rec.Code, rec.Body)
	}
	// Get and patch answer the organization too.
	g := rig.do(t, subOrgManager, http.MethodGet, ProjectsPath+"/web", "")
	if g.Code != http.StatusOK || decodeProject(t, g).OrganizationSlug != "acme" {
		t.Errorf("GET web = %d %s, want acme's web", g.Code, g.Body)
	}
}

// TestProjectListFiltersByOrganization: ?organization= keeps one
// organization's projects, by slug or id, and an unknown one gives an
// empty list; a caller still sees only what it may read.
func TestProjectListFiltersByOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	rig.create(t, `{"slug":"a","name":"A"}`)
	acme := rig.createOrg(t, "acme")
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"b","name":"B"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create b = %d %s", rec.Code, rec.Body)
	}
	for q, want := range map[string][]string{
		"":                                       {"a", "b"},
		"?organization=acme":                     {"b"},
		"?organization=" + acme:                  {"b"},
		"?organization=" + strings.ToUpper(acme): {"b"},
		"?organization=default":                  {"a"},
		"?organization=" + db.DefaultOrganizationID: {"a"},
		"?organization=nosuch":                      {},
	} {
		rec := rig.do(t, subGlobalManager, http.MethodGet, ProjectsPath+q, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /projects%s = %d %s", q, rec.Code, rec.Body)
		}
		var out ListProjectsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, p := range out.Body.Projects {
			got = append(got, p.Slug)
			if p.OrganizationID == "" || p.OrganizationSlug == "" {
				t.Errorf("GET /projects%s: %s carries no organization", q, p.Slug)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("GET /projects%s = %v, want %v", q, got, want)
		}
	}
	if _, err := rig.enforcer.AddGroupingPolicy(subOrgManager, db.OrganizationManagerRole, orgDomain(t, acme)); err != nil {
		t.Fatal(err)
	}
	if got := rig.list(t, subOrgManager); !slices.Equal(got, []string{"b"}) {
		t.Errorf("acme's manager lists %v, want [b]", got)
	}
}

// TestSharedSlugResolvesPerOrganization: once two organizations each have
// a project "web", a bare slug is resolved in one organization only: the
// caller's only reachable one, or the one the request names (header or
// parameter, id or slug); a caller who can reach both and names neither is
// asked to (400). Each id works with no organization named.
func TestSharedSlugResolvesPerOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"web","name":"Web"}`)
	acme := rig.createOrg(t, "acme")
	rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"web","name":"Web 2"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("second web = %d %s", rec.Code, rec.Body)
	}
	b := decodeProject(t, rec)
	if _, err := rig.enforcer.AddGroupingPolicy(subReaderA, "Contributor", a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.enforcer.AddGroupingPolicy(subOrgManager, db.OrganizationManagerRole, orgDomain(t, acme)); err != nil {
		t.Fatal(err)
	}
	get := func(sub, path, header string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(sub)})
		if header != "" {
			req.Header.Set(OrganizationHeader, header)
		}
		w := httptest.NewRecorder()
		rig.h.ServeHTTP(w, req)
		return w
	}
	for _, c := range []struct{ sub, path, header, want string }{
		{subReaderA, ProjectsPath + "/web", "", a.ID},
		{subOrgManager, ProjectsPath + "/web", "", b.ID},
		{subGlobalManager, ProjectsPath + "/web", "acme", b.ID},
		{subGlobalManager, ProjectsPath + "/web", acme, b.ID},
		{subGlobalManager, ProjectsPath + "/web?organization=default", "", a.ID},
		{subGlobalManager, ProjectsPath + "/" + a.ID, "", a.ID},
		{subGlobalManager, ProjectsPath + "/" + b.ID, "", b.ID},
	} {
		w := get(c.sub, c.path, c.header)
		if w.Code != http.StatusOK || decodeProject(t, w).ID != c.want {
			t.Errorf("GET %s as %s (header %q) = %d %s, want %s", c.path, c.sub, c.header, w.Code, w.Body, c.want)
		}
	}
	if w := get(subGlobalManager, ProjectsPath+"/web", ""); w.Code != http.StatusBadRequest {
		t.Errorf("GET /projects/web as a global Manager naming no organization = %d %s, want 400", w.Code, w.Body)
	}
	// A project named in the wrong organization is hidden, and since
	// IMM-2254 no global role reads projects, so it is a 403 to everyone.
	if w := get(subGlobalManager, ProjectsPath+"/"+a.ID, "acme"); w.Code != http.StatusForbidden {
		t.Errorf("default's web by id naming acme = %d %s, want 403", w.Code, w.Body)
	}
}

// TestOrganizationLifecycleOverSQL: create, rename, refuse a delete while
// a project remains (23001 is 409), then delete once empty, which removes
// the organization's bindings; slugs that are taken, "global", or not a
// DNS label are refused by the real constraints.
func TestOrganizationLifecycleOverSQL(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	for body, want := range map[string]int{
		`{"slug":"acme","name":"Again"}`:  http.StatusConflict,
		`{"slug":"global","name":"G"}`:    http.StatusUnprocessableEntity,
		`{"slug":"default","name":"D"}`:   http.StatusConflict,
		`{"slug":"Not_Label","name":"N"}`: http.StatusUnprocessableEntity,
	} {
		if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath, body); rec.Code != want {
			t.Errorf("POST /orgs %s = %d %s, want %d", body, rec.Code, rec.Body, want)
		}
	}
	if rec := rig.do(t, subAdmin, http.MethodPatch, OrganizationsPath+"/acme", `{"name":"Acme Ltd"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Acme Ltd"`) {
		t.Errorf("PATCH acme = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodGet, OrganizationsPath+"/"+acme, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"slug":"acme"`) {
		t.Errorf("GET acme by id = %d %s", rec.Code, rec.Body)
	}
	rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"p","name":"P"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create p = %d %s", rec.Code, rec.Body)
	}
	p := decodeProject(t, rec)
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/bindings", `{"subject":"`+subOrgManager+`","role":"`+db.OrganizationManagerRole+`"}`); rec.Code != http.StatusCreated {
		t.Fatalf("bind = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/acme", ""); rec.Code != http.StatusConflict {
		t.Errorf("DELETE acme with a project = %d %s, want 409", rec.Code, rec.Body)
	}
	if ok, _ := db.HasRoleBinding(rig.enforcer, subOrgManager); !ok {
		t.Fatal("a refused delete removed the organization's binding")
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+p.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE p = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/acme", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE empty acme = %d %s", rec.Code, rec.Body)
	}
	if ok, err := db.HasRoleBinding(rig.enforcer, subOrgManager); err != nil || ok {
		t.Errorf("acme's manager after the delete: HasRoleBinding = %v, %v; want false", ok, err)
	}
	// The stored policy too, not only the enforcer's copy.
	var stored int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1`, orgDomain(t, acme)).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("stored bindings in deleted acme = %d, %v; want 0", stored, err)
	}
	if rec := rig.do(t, subAdmin, http.MethodGet, OrganizationsPath+"/"+acme, ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET deleted acme = %d, want 404", rec.Code)
	}
}

// TestDefaultOrganizationDeletable (IMM-2247): the default organization is
// ordinary: refused (409) while it has a project, deleted once it has none,
// by slug or by id.
func TestDefaultOrganizationDeletable(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	created := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/default/projects", `{"slug":"a","name":"A"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create a project in default = %d %s, want 201", created.Code, created.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/default", ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE default with a project = %d %s, want 409", rec.Code, rec.Body)
	}
	p := decodeProject(t, created)
	if rec := rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+p.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE the project = %d %s, want 204", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/"+db.DefaultOrganizationID, ""); rec.Code != http.StatusNoContent {
		t.Errorf("DELETE default, empty = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestBindAndProjectDeleteDoNotInterleave (review SMELL 1): a project
// Delete sent while a Bind into that project is between its write and its
// re-read waits for the Bind, which answers 201, and then removes the row
// and the binding together. Without the binding lock around the project
// delete, the row and the binding go in that gap and the Bind answers 404.
// The gap is held open for 100ms.
func TestBindAndProjectDeleteDoNotInterleave(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	acme := rig.createOrg(t, "acme")
	rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/"+acme+"/projects", `{"slug":"web","name":"Web"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create web = %d %s", rec.Code, rec.Body)
	}
	web := decodeProject(t, rec)
	deleted := make(chan int, 1)
	rig.orgBindings.afterBind = func() {
		rig.orgBindings.afterBind = nil
		go func() {
			deleted <- rig.do(t, subAdmin, http.MethodDelete, ProjectsPath+"/"+web.ID, "").Code
		}()
		time.Sleep(100 * time.Millisecond)
	}
	const sub = "400000000000000000098"
	body := `{"subject":"` + sub + `","role":"Contributor","project":"` + web.ID + `"}`
	if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/"+acme+"/bindings", body); rec.Code != http.StatusCreated {
		t.Errorf("bind into web with its delete waiting = %d %s, want 201", rec.Code, rec.Body)
	}
	if code := <-deleted; code != http.StatusNoContent {
		t.Errorf("the waiting project delete = %d, want 204", code)
	}
	if ok, err := rig.enforcer.HasGroupingPolicy(sub, "Contributor", web.ID); err != nil || ok {
		t.Errorf("binding in the deleted project = %v, %v; want none", ok, err)
	}
}
