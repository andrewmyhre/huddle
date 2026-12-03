package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's organization routes (IMM-2255): the list with counts, and the
// cascade delete. Authorization runs through the real guard and the real
// role definitions; the SQL (counts, and what a delete removes) is tested
// against Postgres in db/admin_organizations_test.go and
// server/admin_db_test.go.

// fakeAdminStore is the Admin list's store over fixed rows.
type fakeAdminStore struct {
	rows []sqlc.ListOrganizationCountsRow
	err  error
}

func (f *fakeAdminStore) ListOrganizationCounts(context.Context) ([]sqlc.ListOrganizationCountsRow, error) {
	return f.rows, f.err
}

// fakeProjectDeleter stands for ProjectAPI.Delete over memOrgs: it records
// the order, fails for the ids in failID, and otherwise removes the project
// and its bindings as the real path does. A project already gone is 404.
type fakeProjectDeleter struct {
	store  *memOrgs
	e      *db.Enforcer
	failID map[string]error
	// vanish names projects someone else deleted between the list and this
	// call: gone from the store, and 404 here.
	vanish map[string]bool
	order  []string
}

func (f *fakeProjectDeleter) Delete(_ context.Context, in *DeleteProjectInput) (*struct{}, error) {
	f.order = append(f.order, in.ProjectID)
	if err := f.failID[in.ProjectID]; err != nil {
		return nil, err
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	if f.vanish[in.ProjectID] {
		f.store.projects = slices.DeleteFunc(f.store.projects, func(p sqlc.Project) bool { return uuidString(p.ID) == in.ProjectID })
		return nil, errNoSuchProject()
	}
	n := len(f.store.projects)
	f.store.projects = slices.DeleteFunc(f.store.projects, func(p sqlc.Project) bool { return uuidString(p.ID) == in.ProjectID })
	if len(f.store.projects) == n {
		return nil, errNoSuchProject()
	}
	if err := db.RemoveProjectBindings(f.e, in.ProjectID); err != nil {
		return nil, err
	}
	return nil, nil
}

// orgOwnerSub is bound Organization Owner of acme (rigOrgA) by the tests
// that need one; it has a session in every org rig.
const orgOwnerSub = orgSubUser

func ownerOfA(t *testing.T, rig *orgRig) {
	t.Helper()
	if _, err := rig.e.AddGroupingPolicy(orgOwnerSub, db.OrganizationOwnerRole, orgDomain(t, rigOrgA)); err != nil {
		t.Fatal(err)
	}
}

func tokenDo(t *testing.T, rig *orgRig, method, path string) int {
	t.Helper()
	secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, mustUUID(t, rigProjA), "ci", "", orgSubAdmin, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rig.h.ServeHTTP(rec, req)
	return rec.Code
}

// TestAdminOrganizationsAuthorization: GET /api/v1/admin/organizations is
// for the global Admin only. An Owner and an Organization Admin hold
// Organizations: Read in their own organization, never globally, so each
// gets 403, as a plain member, a global Manager (whose stored binding
// grants nothing once narrowed, and nothing here before) and a project
// token do.
func TestAdminOrganizationsAuthorization(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	ownerOfA(t, rig)
	for _, c := range []struct {
		as   string
		want int
	}{
		{orgSubAdmin, http.StatusOK},
		{orgOwnerSub, http.StatusForbidden},
		{orgSubAdminA, http.StatusForbidden},
		{orgSubManagerA, http.StatusForbidden},
		{orgSubReaderA, http.StatusForbidden},
		{orgSubStranger, http.StatusForbidden},
	} {
		if rec := rig.do(t, c.as, http.MethodGet, AdminOrganizationsPath, ""); rec.Code != c.want {
			t.Errorf("GET admin/organizations as %s = %d %s, want %d", c.as, rec.Code, rec.Body, c.want)
		}
	}
	if got := tokenDo(t, rig, http.MethodGet, AdminOrganizationsPath); got != http.StatusForbidden {
		t.Errorf("a project token GET admin/organizations = %d, want 403", got)
	}
	if rec := httptest.NewRecorder(); true {
		req := httptest.NewRequest(http.MethodGet, AdminOrganizationsPath, nil)
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous GET admin/organizations = %d, want 401", rec.Code)
		}
	}
}

// TestAdminOrganizationsList: every organization, in the store's order, with
// its counts, and a store failure is a 500 that says nothing of the cause.
func TestAdminOrganizationsList(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.counts.rows = []sqlc.ListOrganizationCountsRow{
		{ID: mustUUID(t, rigOrgA), Slug: "acme", Name: "Acme", CreatedBy: "u1", ProjectCount: 2, ProviderCount: 3, MemberCount: 4},
		{ID: mustUUID(t, rigOrgC), Slug: "charlie", Name: "Charlie", CreatedBy: "u2", ProjectLimit: pgtype.Int4{Int32: 5, Valid: true}},
	}
	rec := rig.do(t, orgSubAdmin, http.MethodGet, AdminOrganizationsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var got struct {
		Organizations []AdminOrganization `json:"organizations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Organizations) != 2 || got.Organizations[0].Slug != "acme" || got.Organizations[0].ProjectCount != 2 ||
		got.Organizations[0].ProviderCount != 3 || got.Organizations[0].MemberCount != 4 || got.Organizations[0].CreatedBy != "u1" ||
		got.Organizations[0].ID != rigOrgA || got.Organizations[1].Slug != "charlie" || got.Organizations[1].MemberCount != 0 {
		t.Errorf("list = %+v", got.Organizations)
	}
	// The project limit (IMM-2849): the install default for a null override, the override when set.
	if got.Organizations[0].ProjectLimit != 50 || got.Organizations[0].LimitCustom || got.Organizations[1].ProjectLimit != 5 || !got.Organizations[1].LimitCustom {
		t.Errorf("limits = %+v, want acme 50 (default) and charlie 5 (custom)", got.Organizations)
	}
	rig.counts.rows = nil
	if rec := rig.do(t, orgSubAdmin, http.MethodGet, AdminOrganizationsPath, ""); !strings.Contains(rec.Body.String(), `"organizations":[]`) {
		t.Errorf("an empty list = %s, want an empty array, not null", rec.Body)
	}
	rig.counts.err = errors.New("pg: password=hunter2")
	rec = rig.do(t, orgSubAdmin, http.MethodGet, AdminOrganizationsPath, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "hunter2") {
		t.Errorf("a failing store = %d %s, want a 500 that leaks nothing", rec.Code, rec.Body)
	}
}

// TestAdminOrganizationSchemaHasNoContent pins the response: the only
// fields an organization carries are metadata and counts. Adding one (a
// provider name, a project slug, an activity detail) is a decision, so it
// fails here and is made on purpose.
func TestAdminOrganizationSchemaHasNoContent(t *testing.T) {
	t.Parallel()
	got := jsonFields(reflect.TypeOf(AdminOrganization{}))
	want := []string{"created_at", "created_by", "id", "member_count", "name", "project_count", "project_limit", "project_limit_custom", "provider_count", "slug"}
	if !slices.Equal(got, want) {
		t.Errorf("AdminOrganization fields = %v, want %v", got, want)
	}
	// The same through the served JSON, so a tag change cannot hide.
	rig := newOrgRig(t)
	rig.counts.rows = []sqlc.ListOrganizationCountsRow{{ID: mustUUID(t, rigOrgA), Slug: "acme"}}
	rec := rig.do(t, orgSubAdmin, http.MethodGet, AdminOrganizationsPath, "")
	var body struct {
		Organizations []map[string]any `json:"organizations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || len(body.Organizations) != 1 {
		t.Fatalf("body = %s, %v", rec.Body, err)
	}
	var keys []string
	for k := range body.Organizations[0] {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if !slices.Equal(keys, want) {
		t.Errorf("served keys = %v, want %v", keys, want)
	}
}

func jsonFields(t reflect.Type) []string {
	var out []string
	for i := 0; i < t.NumField(); i++ {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// TestCascadeDeleteAuthorization: ?cascade=true is the global Admin's alone.
// An Owner may delete its organization, but gets 403 for cascade, with
// projects or without, and nothing is deleted; so do the others, a project
// token included. The Owner's plain delete of the same organization is 409.
func TestCascadeDeleteAuthorization(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	ownerOfA(t, rig)
	path := orgPath("acme") + "?cascade=true"
	for _, as := range []string{orgOwnerSub, orgSubAdminA, orgSubManagerA, orgSubReaderA, orgSubStranger, orgSubGlobMgr} {
		if rec := rig.do(t, as, http.MethodDelete, path, ""); rec.Code != http.StatusForbidden {
			t.Errorf("DELETE ?cascade=true as %s = %d %s, want 403", as, rec.Code, rec.Body)
		}
	}
	if got := tokenDo(t, rig, http.MethodDelete, path); got != http.StatusForbidden {
		t.Errorf("a project token DELETE ?cascade=true = %d, want 403", got)
	}
	if len(rig.projDel.order) != 0 || len(rig.store.projects) != 3 {
		t.Errorf("a refused cascade deleted projects: %v, %d left", rig.projDel.order, len(rig.store.projects))
	}
	// An Owner of an empty organization may not cascade either.
	if _, err := rig.e.AddGroupingPolicy(orgOwnerSub, db.OrganizationOwnerRole, orgDomain(t, rigOrgC)); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, orgOwnerSub, http.MethodDelete, orgPath("charlie")+"?cascade=true", ""); rec.Code != http.StatusForbidden {
		t.Errorf("an Owner's cascade of an empty organization = %d, want 403", rec.Code)
	}
	if rec := rig.do(t, orgOwnerSub, http.MethodDelete, orgPath("acme"), ""); rec.Code != http.StatusConflict {
		t.Errorf("an Owner's plain delete of acme with projects = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(t, orgOwnerSub, http.MethodDelete, orgPath("charlie"), ""); rec.Code != http.StatusNoContent {
		t.Errorf("an Owner's plain delete of empty charlie = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestCascadeDelete: the Admin's ?cascade=true deletes each project of the
// organization through the project delete path, then the organization and
// its bindings, and touches no other organization. Without cascade the
// Admin gets 409 and nothing changes. false is not cascade.
func TestCascadeDelete(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme"), ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE acme without cascade = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme")+"?cascade=false", ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE acme ?cascade=false = %d %s, want 409", rec.Code, rec.Body)
	}
	if len(rig.projDel.order) != 0 {
		t.Fatalf("a non-cascade delete deleted projects: %v", rig.projDel.order)
	}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme")+"?cascade=true", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE acme ?cascade=true = %d %s, want 204", rec.Code, rec.Body)
	}
	wantOrder := []string{rigProjA, rigProjC}
	if !slices.Equal(rig.projDel.order, wantOrder) {
		t.Errorf("projects deleted = %v, want %v (acme's two, in store order, and not bravo's)", rig.projDel.order, wantOrder)
	}
	if len(rig.store.projects) != 1 || uuidString(rig.store.projects[0].ID) != rigProjB {
		t.Errorf("projects left = %v, want bravo's alone", rig.store.projects)
	}
	if _, ok := rig.store.orgs[mustUUID(t, rigOrgA)]; ok {
		t.Error("acme is still stored")
	}
	for _, g := range [][3]string{
		{orgSubAdminA, db.OrganizationAdminRole, orgDomain(t, rigOrgA)},
		{orgSubManagerA, db.OrganizationManagerRole, orgDomain(t, rigOrgA)},
		{orgSubReaderA, "Contributor", rigProjA},
	} {
		if rig.bound(t, g[0], g[1], g[2]) {
			t.Errorf("binding %v survived the cascade", g)
		}
	}
	if !rig.bound(t, orgSubAdminB, db.OrganizationAdminRole, orgDomain(t, rigOrgB)) {
		t.Error("the cascade removed another organization's binding")
	}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme")+"?cascade=true", ""); rec.Code != http.StatusNotFound {
		t.Errorf("cascade of a deleted organization = %d, want 404", rec.Code)
	}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("00000000-0000-4000-8000-000000000f0f")+"?cascade=true", ""); rec.Code != http.StatusNotFound {
		t.Errorf("cascade of an unknown organization = %d, want 404", rec.Code)
	}
}

// TestCascadeDeleteStopsOnAFailedProject: a project whose delete fails (a
// volume failure is 503) stops the cascade with that error, leaves the
// organization, its bindings and the projects not yet reached, and a retry
// finishes. A project that vanished meanwhile (404) is skipped.
func TestCascadeDeleteStopsOnAFailedProject(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.projDel.failID[rigProjA] = huma.Error503ServiceUnavailable("volumes")
	rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme")+"?cascade=true", "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("cascade with a failing project = %d %s, want 503", rec.Code, rec.Body)
	}
	if !slices.Equal(rig.projDel.order, []string{rigProjA}) {
		t.Errorf("deleted after the failure: %v, want the first project only", rig.projDel.order)
	}
	if _, ok := rig.store.orgs[mustUUID(t, rigOrgA)]; !ok {
		t.Error("the organization was deleted although a project failed")
	}
	if !rig.bound(t, orgSubAdminA, db.OrganizationAdminRole, orgDomain(t, rigOrgA)) {
		t.Error("the organization's bindings were removed although a project failed")
	}
	delete(rig.projDel.failID, rigProjA)
	rig.projDel.vanish = map[string]bool{rigProjC: true}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme")+"?cascade=true", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("retry with a project that vanished meanwhile = %d %s, want 204", rec.Code, rec.Body)
	}
}

// TestCascadeDeleteWithoutADeleter: an API with no project delete path
// refuses cascade (501) rather than deleting the organization alone.
func TestCascadeDeleteWithoutADeleter(t *testing.T) {
	t.Parallel()
	rig := newOrgRig(t)
	rig.api.WithProjectDeleter(nil)
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("acme")+"?cascade=true", ""); rec.Code != http.StatusNotImplemented {
		t.Errorf("cascade with no deleter = %d %s, want 501", rec.Code, rec.Body)
	}
}

var _ = pgtype.UUID{}
