package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// TestHarnessImagesOverRealRoles runs the image routes over the real role
// definitions (in memory), the owner's design (epic IMM-2481): only the
// global Admin manages the catalog; every project member reads the
// project's images; a Project Manager and every role above one allows,
// removes and sets the default; the Admin reads no project's images; and a
// project token is refused every route.
func TestHarnessImagesOverRealRoles(t *testing.T) {
	t.Parallel()
	type want struct{ catalog, catalogWrite, read, picker, allow, setDefault, remove int }
	const ok, created, gone, no = http.StatusOK, http.StatusCreated, http.StatusNoContent, http.StatusForbidden
	for _, c := range []struct {
		role   string
		domain string // project, org or global
		want   want
	}{
		{"Contributor", "project", want{no, no, ok, no, no, no, no}},
		{"Secrets Manager", "project", want{no, no, no, no, no, no, no}},
		{"Project Manager", "project", want{no, no, ok, ok, created, ok, gone}},
		{"Project Manager", "org", want{no, no, ok, ok, created, ok, gone}},
		{db.OrganizationManagerRole, "org", want{no, no, ok, ok, created, ok, gone}},
		{db.OrganizationAdminRole, "org", want{no, no, ok, ok, created, ok, gone}},
		{db.OrganizationOwnerRole, "org", want{no, no, ok, ok, created, ok, gone}},
		{"Provider Manager", "org", want{no, no, no, no, no, no, no}},
		{db.AdminRole, "global", want{ok, created, no, no, no, no, no}},
	} {
		t.Run(c.role+" in "+c.domain, func(t *testing.T) {
			rig, h, e, _ := realRolesImageRig(t)
			// The fixture: an image the rig's fully granted store holds, so
			// every role meets the same state.
			python := rig.seedImage(t, "python")
			rig.seedAllowed(t, rig.project, python)
			domain := map[string]string{"project": rig.project, "org": db.OrganizationDomain(rig.store.projects[mustUUID(t, rig.project)].OrganizationID), "global": db.Global}[c.domain]
			if _, err := e.AddGroupingPolicy(testSub, c.role, domain); err != nil {
				t.Fatal(err)
			}
			send := func(method, path, body string) int {
				return serveJSON(h, method, path, body, func(r *http.Request) {
					r.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
				}).Code
			}
			p := projectImagesPath(rig.project)
			for _, x := range []struct {
				name         string
				method, path string
				body         string
				want         int
			}{
				{"list catalog", http.MethodGet, AdminImagesPath, "", c.want.catalog},
				{"catalog audit", http.MethodGet, AdminImageAuditEventsPath, "", c.want.catalog},
				{"add to catalog", http.MethodPost, AdminImagesPath, jsonBody(map[string]any{"name": tag("go"), "reference": testImagePrefix + "go" + testDigest}), c.want.catalogWrite},
				{"read project images", http.MethodGet, p, "", c.want.read},
				{"read picker catalog", http.MethodGet, p + "/catalog", "", c.want.picker},
				{"allow python in the other project", http.MethodPost, projectImagesPath(rig.other), jsonBody(map[string]any{"image_id": python}), map[bool]int{true: c.want.allow, false: no}[c.domain == "org"]},
				{"set default", http.MethodPut, p + "/default", jsonBody(map[string]any{"image_id": python}), c.want.setDefault},
				{"remove stock", http.MethodDelete, p + "/" + StockImageID, "", c.want.remove},
			} {
				if got := send(x.method, x.path, x.body); got != x.want {
					t.Errorf("%s = %d, want %d", x.name, got, x.want)
				}
			}
			// A project role holds nothing in the other project.
			if c.domain == "project" {
				if got := send(http.MethodGet, projectImagesPath(rig.other), ""); got != no {
					t.Errorf("read another project's images = %d, want 403", got)
				}
			}
		})
	}

	t.Run("project token", func(t *testing.T) {
		rig, h, e, tokens := realRolesImageRig(t)
		org := rig.store.projects[mustUUID(t, rig.project)].OrganizationID
		// Its creator is the project's Organization Owner and the Admin, so
		// the token is refused for its own role, not for its creator's.
		for _, b := range [][2]string{{db.OrganizationOwnerRole, db.OrganizationDomain(org)}, {db.AdminRole, db.Global}} {
			if _, err := e.AddGroupingPolicy(testSub, b[0], b[1]); err != nil {
				t.Fatal(err)
			}
		}
		python := rig.seedImage(t, "python")
		p := projectImagesPath(rig.project)
		for i, role := range []string{"", db.ProjectAgentClientRole, db.ProjectFilesWriterRole} {
			secret, _, err := db.MintProjectToken(context.Background(), tokens, mustUUID(t, rig.project), []string{"ci", "client", "files"}[i], role, testSub, time.Time{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []struct{ method, path, body string }{
				{http.MethodGet, AdminImagesPath, ""},
				{http.MethodPost, AdminImagesPath, jsonBody(map[string]any{"name": tag("go"), "reference": testImagePrefix + "go" + testDigest})},
				{http.MethodGet, p, ""},
				{http.MethodGet, p + "/catalog", ""},
				{http.MethodPost, p, jsonBody(map[string]any{"image_id": python})},
				{http.MethodPut, p + "/default", jsonBody(map[string]any{"image_id": StockImageID})},
				{http.MethodDelete, p + "/" + StockImageID, ""},
			} {
				rec := serveJSON(h, r.method, r.path, r.body, func(req *http.Request) { req.Header.Set("Authorization", "Bearer "+secret) })
				if rec.Code != http.StatusForbidden {
					t.Errorf("token %q %s %s = %d, want 403", role, r.method, strings.TrimPrefix(r.path, APIPrefix), rec.Code)
				}
			}
		}
		if n := len(rig.store.state.images); n != 2 {
			t.Errorf("%d catalog rows after the token's requests, want the stock image and the seeded one", n)
		}
		if n := len(rig.store.state.allowed); n != 2 {
			t.Errorf("%d project image rows after the token's requests, want the 2 seeded", n)
		}
	})
}

// realRolesImageRig is newImageRig's API behind a router over the real role
// definitions, the projects' organization and project tokens.
func realRolesImageRig(t *testing.T) (*imageRig, http.Handler, *db.Enforcer, *memTokens) {
	t.Helper()
	rig := newImageRig(t, testImagePrefix)
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	orgs := &projectOrgs{orgOf: map[string]string{}}
	for id, p := range rig.store.projects {
		orgs.orgOf[uuidString(id)] = uuidString(p.OrganizationID)
	}
	tokens := newMemTokens()
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz).WithTokens(tokens, authz).WithProjectOrganizations(orgs).WithLog(zap.NewNop())
	registerImageRoutes(t, r, rig.api)
	return rig, mustBuild(t, r, zap.NewNop()), e, tokens
}

// seedImage adds a catalog image through the rig's fully granted router and
// is its id.
func (rig *imageRig) seedImage(t *testing.T, name string) string {
	t.Helper()
	return rig.create(t, tag(name), testImagePrefix+name+testDigest)
}

// seedAllowed allows image in project through the rig's own router.
func (rig *imageRig) seedAllowed(t *testing.T, project, image string) {
	t.Helper()
	g := grantsIn(project, projImgCreate)
	rig.authz.set(g)
	defer rig.grantAll()
	if rec := rig.do(t, http.MethodPost, projectImagesPath(project), jsonBody(map[string]any{"image_id": image})); rec.Code != http.StatusCreated {
		t.Fatalf("seed allow = %d: %s", rec.Code, rec.Body)
	}
}
