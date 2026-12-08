package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
)

// TestProjectEgressOverRealRoles runs the allow-list routes over the real
// role definitions (in memory): a Contributor and a Project Manager read
// the list and cannot change it, an Organization Admin and an Owner add
// and remove entries, and a project token of the project is refused all
// three (IMM-2464, ADR 0002 D6). The whole-network entry (kind cluster,
// an allow-all since IMM-3114) is held to the same rule: only an
// Organization Admin or Owner adds it.
func TestProjectEgressOverRealRoles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		role              string
		org               bool
		read, add, remove int
		// The internet toggle (IMM-2486): read, on, off.
		inRead, inOn, inOff int
	}{
		{"Contributor", false, http.StatusOK, http.StatusForbidden, http.StatusForbidden, http.StatusOK, http.StatusForbidden, http.StatusForbidden},
		{"Project Manager", false, http.StatusOK, http.StatusForbidden, http.StatusForbidden, http.StatusOK, http.StatusForbidden, http.StatusForbidden},
		{"Organization Manager", true, http.StatusOK, http.StatusForbidden, http.StatusForbidden, http.StatusOK, http.StatusForbidden, http.StatusForbidden},
		{db.OrganizationAdminRole, true, http.StatusOK, http.StatusCreated, http.StatusNoContent, http.StatusOK, http.StatusOK, http.StatusOK},
		{db.OrganizationOwnerRole, true, http.StatusOK, http.StatusCreated, http.StatusNoContent, http.StatusOK, http.StatusOK, http.StatusOK},
	} {
		t.Run(c.role, func(t *testing.T) {
			rig, h, e, _ := realRolesEgressRig(t)
			domain := rig.project
			if c.org {
				domain = db.OrganizationDomain(rig.store.projects[mustUUID(t, rig.project)].OrganizationID)
			}
			if _, err := e.AddGroupingPolicy(testSub, c.role, domain); err != nil {
				t.Fatal(err)
			}
			entry := rig.seed(t, "media")
			send := func(method, path, body string) int {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(method, path, strings.NewReader(body))
				if body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
				h.ServeHTTP(rec, req)
				return rec.Code
			}
			if got := send(http.MethodGet, egressPath(rig.project), ""); got != c.read {
				t.Errorf("list = %d, want %d", got, c.read)
			}
			if got := send(http.MethodPost, egressPath(rig.project), egressBody("namespace", "apps", "", 0)); got != c.add {
				t.Errorf("add = %d, want %d", got, c.add)
			}
			if got := send(http.MethodPost, egressPath(rig.project), egressBody("cluster", "", "", 0)); got != c.add {
				t.Errorf("add the whole network = %d, want %d", got, c.add)
			}
			if got := send(http.MethodDelete, egressEntryPath(rig.project, entry), ""); got != c.remove {
				t.Errorf("delete = %d, want %d", got, c.remove)
			}
			for _, x := range []struct {
				method string
				want   int
			}{{http.MethodGet, c.inRead}, {http.MethodPost, c.inOn}, {http.MethodDelete, c.inOff}} {
				if got := send(x.method, internetPath(rig.project), ""); got != x.want {
					t.Errorf("internet %s = %d, want %d", x.method, got, x.want)
				}
			}
			// A project role holds nothing in the other project (an
			// organization role covers both: they share the organization).
			if got := send(http.MethodGet, egressPath(rig.other), ""); !c.org && got != http.StatusForbidden {
				t.Errorf("list in another project = %d, want 403", got)
			}
		})
	}

	t.Run("project token", func(t *testing.T) {
		rig, h, e, tokens := realRolesEgressRig(t)
		// Its creator is the project's Organization Owner, so the token is
		// refused for its own role, not for its creator's.
		org := rig.store.projects[mustUUID(t, rig.project)].OrganizationID
		if _, err := e.AddGroupingPolicy(testSub, db.OrganizationOwnerRole, db.OrganizationDomain(org)); err != nil {
			t.Fatal(err)
		}
		entry := rig.seed(t, "media")
		for i, role := range []string{"", db.ProjectAgentClientRole} {
			secret, _, err := db.MintProjectToken(context.Background(), tokens, mustUUID(t, rig.project), []string{"ci", "client"}[i], role, testSub, time.Time{}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []struct{ method, path, body string }{
				{http.MethodGet, egressPath(rig.project), ""},
				{http.MethodPost, egressPath(rig.project), egressBody("namespace", "apps", "", 0)},
				{http.MethodPost, egressPath(rig.project), egressBody("cluster", "", "", 0)},
				{http.MethodDelete, egressEntryPath(rig.project, entry), ""},
				{http.MethodGet, internetPath(rig.project), ""},
				{http.MethodPost, internetPath(rig.project), ""},
				{http.MethodDelete, internetPath(rig.project), ""},
			} {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(r.method, r.path, strings.NewReader(r.body))
				if r.body != "" {
					req.Header.Set("Content-Type", "application/json")
				}
				req.Header.Set("Authorization", "Bearer "+secret)
				h.ServeHTTP(rec, req)
				if rec.Code != http.StatusForbidden {
					t.Errorf("token %q %s = %d, want 403", role, r.method, rec.Code)
				}
			}
		}
		if n := rig.rowCount(); n != 1 {
			t.Errorf("%d rows after the token's requests, want the seeded 1", n)
		}
	})
}

// realRolesEgressRig is newEgressRig's API behind a router over the real
// role definitions, the project's organization and project tokens.
func realRolesEgressRig(t *testing.T) (*egressRig, http.Handler, *db.Enforcer, *memTokens) {
	t.Helper()
	rig := newEgressRig(t)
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
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectEgressPath, InProject(egressRead)), rig.api.List),
		Register(r, Operation{Method: http.MethodPost, Path: ProjectEgressPath, Permission: InProject(egressCreate), DefaultStatus: http.StatusCreated}, rig.api.Add),
		Register(r, op(http.MethodDelete, ProjectEgressEntryPath, InProject(egressDelete)), rig.api.Delete),
		Register(r, op(http.MethodGet, ProjectInternetEgressPath, InProject(egressRead)), rig.api.GetInternet),
		Register(r, op(http.MethodPost, ProjectInternetEgressPath, InProject(egressCreate)), rig.api.EnableInternet),
		Register(r, op(http.MethodDelete, ProjectInternetEgressPath, InProject(egressDelete)), rig.api.DisableInternet),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return rig, mustBuild(t, r, zap.NewNop()), e, tokens
}

// seed adds a namespace entry through the API's own add, as the rig's
// fully granted caller, and is its id.
func (rig *egressRig) seed(t *testing.T, namespace string) string {
	t.Helper()
	rec := rig.do(t, http.MethodPost, egressPath(rig.project), egressBody("namespace", namespace, "", 0))
	if rec.Code != http.StatusCreated {
		t.Fatalf("seed = %d: %s", rec.Code, rec.Body)
	}
	var out struct {
		Entry struct {
			ID string `json:"id"`
		} `json:"entry"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Entry.ID
}
