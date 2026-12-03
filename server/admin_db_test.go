package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/jackc/pgx/v5/pgtype"
)

// The Admin's organization routes against the real test Postgres, through
// the project rig: the counts as SQL computes them, and the cascade delete
// through the real project delete path (IMM-2255).

// TestAdminCascadeDeleteOverSQL: the Admin lists an organization with its
// counts, is refused 409 without cascade, and with cascade removes both
// projects (their volume claims and bindings), the organization's bindings,
// providers and pending invitations, and nothing of a second organization.
func TestAdminCascadeDeleteOverSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newProjectRig(t)
	doomed, kept := rig.createOrg(t, "doomed"), rig.createOrg(t, "kept")
	var projects []Project
	for _, org := range []string{"doomed", "doomed", "kept"} {
		slug := []string{"a", "b", "c"}[len(projects)]
		rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/"+org+"/projects", `{"slug":"`+slug+`","name":"`+slug+`"}`)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create project %s in %s = %d %s", slug, org, rec.Code, rec.Body)
		}
		projects = append(projects, decodeProject(t, rec))
	}
	a, b, c := projects[0], projects[1], projects[2]
	for _, g := range [][4]string{
		{"doomed", subOrgManager, "Organization Manager", ""},
		{"doomed", subReaderA, "Contributor", a.ID},
		{"kept", subManagerA, "Contributor", c.ID},
	} {
		body := `{"subject":"` + g[1] + `","role":"` + g[2] + `"`
		if g[3] != "" {
			body += `,"project":"` + g[3] + `"`
		}
		if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/"+g[0]+"/bindings", body+`}`); rec.Code != http.StatusCreated {
			t.Fatalf("bind %v = %d %s", g, rec.Code, rec.Body)
		}
	}
	for _, in := range [][2]string{{"doomed", `{"email":"x@example.test","role":"Contributor"}`}, {"doomed", `{"email":"y@example.test","role":"Contributor","project":"` + b.ID + `"}`}, {"kept", `{"email":"z@example.test","role":"Contributor"}`}} {
		if rec := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/"+in[0]+"/invitations", in[1]); rec.Code != http.StatusCreated {
			t.Fatalf("invite %v = %d %s", in, rec.Code, rec.Body)
		}
	}
	for org, name := range map[string]string{doomed: "p-doomed", kept: "p-kept"} {
		if _, err := rig.pool.Exec(ctx, `INSERT INTO providers (id, name, kind, base_url, credential_ciphertext, organization_id) VALUES (gen_random_uuid(), $1, 'anthropic_api_key', 'https://example.test', 'x', $2)`, name, org); err != nil {
			t.Fatal(err)
		}
	}

	// The list: counts and metadata, for the Admin only.
	rec := rig.do(t, subAdmin, http.MethodGet, AdminOrganizationsPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Organizations []AdminOrganization `json:"organizations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	got := map[string]AdminOrganization{}
	for _, o := range list.Organizations {
		got[o.Slug] = o
	}
	if d := got["doomed"]; d.ID != doomed || d.ProjectCount != 2 || d.ProviderCount != 1 || d.MemberCount != 4 || d.CreatedBy != subAdmin {
		t.Errorf("doomed = %+v, want 2 projects, 1 provider and 4 members (the admin as Owner, the rig's global manager the create route also binds as Organization Manager, the manager, the project reader)", d)
	}
	if k := got["kept"]; k.ProjectCount != 1 || k.ProviderCount != 1 || k.MemberCount != 3 {
		t.Errorf("kept = %+v, want 1 project, 1 provider and 3 members (the admin, the global manager, the project contributor)", k)
	}
	if rec := rig.do(t, subOrgManager, http.MethodGet, AdminOrganizationsPath, ""); rec.Code != http.StatusForbidden {
		t.Errorf("list as an Organization Manager = %d, want 403", rec.Code)
	}

	// Refusals change nothing.
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/doomed", ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE without cascade = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subOrgManager, http.MethodDelete, OrganizationsPath+"/doomed?cascade=true", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("cascade as an Organization Manager = %d %s, want 403", rec.Code, rec.Body)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM projects WHERE organization_id = $1`, doomed); n != 2 {
		t.Fatalf("projects after the refusals = %d, want 2", n)
	}

	// The cascade.
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/doomed?cascade=true", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("cascade = %d %s, want 204", rec.Code, rec.Body)
	}
	for _, q := range []struct {
		what, sql string
		args      []any
		want      int
	}{
		{"projects of the deleted organization", `SELECT count(*) FROM projects WHERE organization_id = $1`, []any{doomed}, 0},
		{"the deleted organization", `SELECT count(*) FROM organizations WHERE id = $1`, []any{doomed}, 0},
		{"its providers", `SELECT count(*) FROM providers WHERE organization_id = $1`, []any{doomed}, 0},
		{"its invitations", `SELECT count(*) FROM organization_invitations WHERE organization_id = $1`, []any{doomed}, 0},
		{"its stored bindings", `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1`, []any{orgDomain(t, doomed)}, 0},
		{"its project bindings", `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 IN ($1, $2)`, []any{a.ID, b.ID}, 0},
		{"the other organization's projects", `SELECT count(*) FROM projects WHERE organization_id = $1`, []any{kept}, 1},
		{"the other organization's providers", `SELECT count(*) FROM providers WHERE organization_id = $1`, []any{kept}, 1},
		{"the other organization's invitations", `SELECT count(*) FROM organization_invitations WHERE organization_id = $1`, []any{kept}, 1},
		{"the other organization's bindings", `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 IN ($1, $2) AND v0 = $3`, []any{orgDomain(t, kept), c.ID, subManagerA}, 1},
	} {
		if n := count(q.sql, q.args...); n != q.want {
			t.Errorf("%s = %d, want %d", q.what, n, q.want)
		}
	}
	// Both projects went through the project delete path: their volume
	// claims were removed and the other organization's were not.
	for _, p := range []Project{a, b} {
		if rig.volumes.claims["project-"+p.ID+"-files"] || rig.volumes.claims["project-"+p.ID+"-sessions"] {
			t.Errorf("project %s still has volume claims", p.ID)
		}
	}
	if !rig.volumes.claims["project-"+c.ID+"-files"] {
		t.Error("the other organization's project lost its volume claim")
	}
	if ok, err := db.HasRoleBinding(rig.enforcer, subOrgManager); err != nil || ok {
		t.Errorf("the deleted organization's manager: HasRoleBinding = %v, %v; want false", ok, err)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/doomed?cascade=true", ""); rec.Code != http.StatusNotFound {
		t.Errorf("cascade again = %d, want 404", rec.Code)
	}
}

// TestAdminCascadeDeletesPersonalOrganizationOverSQL (IMM-2738): the Admin's
// ?cascade=true delete removes a personal organization with its General
// project and its Owner binding, and leaves
// another user's personal organization alone. Without cascade the organization
// still has its project, so the delete is 409.
func TestAdminCascadeDeletesPersonalOrganizationOverSQL(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newProjectRig(t)
	store := db.OrganizationStore{Queries: sqlc.New(rig.pool), Pool: rig.pool}
	ensure := func(owner string) db.EnsuredPersonalOrganization {
		t.Helper()
		var res db.EnsuredPersonalOrganization
		if err := rig.orgBindings.Atomically(func() error {
			var err error
			res, err = store.EnsurePersonalOrganization(ctx, owner, db.PersonalProvisioner{})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return res
	}
	mine, other := ensure(subReaderA), ensure(subManagerA)
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	slug := func(id pgtype.UUID) string {
		t.Helper()
		var s string
		if err := rig.pool.QueryRow(ctx, `SELECT slug FROM organizations WHERE id = $1`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	mineSlug := slug(mine.Organization.ID)
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/"+mineSlug, ""); rec.Code != http.StatusConflict {
		t.Fatalf("DELETE of a personal organization without cascade = %d %s, want 409 (it still has General)", rec.Code, rec.Body)
	}
	if rec := rig.do(t, subAdmin, http.MethodDelete, OrganizationsPath+"/"+mineSlug+"?cascade=true", ""); rec.Code != http.StatusNoContent {
		t.Fatalf("cascade delete of a personal organization = %d %s, want 204", rec.Code, rec.Body)
	}
	for _, q := range []struct {
		what, sql string
		args      []any
		want      int
	}{
		{"the deleted personal organization", `SELECT count(*) FROM organizations WHERE id = $1`, []any{mine.Organization.ID}, 0},
		{"its projects", `SELECT count(*) FROM projects WHERE organization_id = $1`, []any{mine.Organization.ID}, 0},
		{"its stored bindings", `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1`, []any{orgDomain(t, uuidString(mine.Organization.ID))}, 0},
		{"the other personal organization", `SELECT count(*) FROM organizations WHERE id = $1`, []any{other.Organization.ID}, 1},
		{"the other personal organization's projects", `SELECT count(*) FROM projects WHERE organization_id = $1`, []any{other.Organization.ID}, 1},
		{"the other personal organization's Owner binding", `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v2 = $1 AND v0 = $2`, []any{orgDomain(t, uuidString(other.Organization.ID)), subManagerA}, 1},
	} {
		if n := count(q.sql, q.args...); n != q.want {
			t.Errorf("%s = %d, want %d", q.what, n, q.want)
		}
	}
}
