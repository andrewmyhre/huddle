package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The floor grants over the real test Postgres (IMM-2914): migration 000069's
// column and checks, the unique key, the two audits written with the row, a
// grant that the project's own delete cannot touch, and the Admin's delete
// that touches nothing else. Runs only where HUDDLE_TEST_DATABASE_URL is set
// (CI).
func TestFloorGrantsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "floor-grants", Name: "floor", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewProjectEgressAPI(pool, &fakeTargets{}, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	pid := uuidString(project)
	grant := func(ns, svc string, port int32) (ProjectEgressEntry, error) {
		in := &AddEgressGrantInput{ProjectID: pid}
		in.Body.Namespace, in.Body.Service, in.Body.Port = ns, svc, port
		out, err := a.AddGrant(sctx, in)
		if err != nil {
			return ProjectEgressEntry{}, err
		}
		return out.Body.Entry, nil
	}
	ns, err := grant("kube-system", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	svc, err := grant("kube-system", "kube-dns", 53)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grant("kube-system", "", 0); err == nil {
		t.Error("a repeated grant was stored")
	}
	for _, core := range []string{"huddle-go-dev", "proj-x", "cilium-secrets"} {
		if _, err := grant(core, "", 0); err == nil {
			t.Errorf("a grant of the core %s was stored", core)
		}
	}
	// An ordinary entry of the same shape is a different row from the grant.
	in := &AddProjectEgressInput{ProjectID: pid}
	in.Body.Kind, in.Body.Namespace = "namespace", "media"
	if _, err := a.Add(sctx, in); err != nil {
		t.Fatal(err)
	}
	list, err := a.ListGrants(sctx, &EgressGrantsInput{ProjectID: pid})
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Body.Entries) != 2 || !list.Body.Entries[0].Floor || !list.Body.Entries[1].Floor {
		t.Errorf("grants = %+v, want the two grants, marked floor", list.Body.Entries)
	}
	all, err := a.List(sctx, &ProjectEgressInput{ProjectID: pid})
	if err != nil {
		t.Fatal(err)
	}
	if len(all.Body.Entries) != 3 {
		t.Errorf("the project's list = %+v, want 3 entries", all.Body.Entries)
	}
	// Both audits, written with the rows.
	prows, err := q.ListProjectAuditEvents(ctx, sqlc.ListProjectAuditEventsParams{ProjectID: project, Kind: "egress", RowLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	subjects := map[string]bool{}
	for _, r := range prows {
		subjects[r.Action+" "+r.Subject] = true
	}
	for _, want := range []string{"enable floor namespace kube-system", "enable floor service kube-system/kube-dns:53", "enable namespace media"} {
		if !subjects[want] {
			t.Errorf("project audit lacks %q: %v", want, subjects)
		}
	}
	irows, err := q.ListInstanceAuditEvents(ctx, sqlc.ListInstanceAuditEventsParams{Kind: "egress_grant", RowLimit: 50})
	if err != nil {
		t.Fatal(err)
	}
	var mine int
	for _, r := range irows {
		if r.Subject == "project "+pid+": floor namespace kube-system" && r.Action == "create" && r.Actor == testSub {
			mine++
		}
	}
	if mine != 1 {
		t.Errorf("instance audit holds %d rows for the namespace grant, want 1 (of %d egress_grant rows)", mine, len(irows))
	}
	// The project's own delete cannot touch a grant, in the API or in SQL.
	_, err = a.Delete(sctx, &ProjectEgressEntryInput{ProjectID: pid, EntryID: ns.ID})
	if !isStatus(err, http.StatusForbidden) {
		t.Errorf("the project's delete of a grant: %v, want 403", err)
	}
	id, err := parseProjectID(ns.ID) // a uuid like any other
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.DeleteProjectEgress(ctx, sqlc.DeleteProjectEgressParams{ID: id, ProjectID: project}); err == nil {
		t.Error("DeleteProjectEgress removed a floor grant")
	}
	// The Admin's delete touches grants only.
	var media string
	for _, e := range all.Body.Entries {
		if !e.Floor {
			media = e.ID
		}
	}
	if _, err := a.DeleteGrant(sctx, &EgressGrantInput{ProjectID: pid, EntryID: media}); !isStatus(err, http.StatusNotFound) {
		t.Errorf("the Admin's delete of an ordinary entry: %v, want 404", err)
	}
	other, _ := newUUID()
	if _, err := a.DeleteGrant(sctx, &EgressGrantInput{ProjectID: uuidString(other), EntryID: svc.ID}); !isStatus(err, http.StatusNotFound) {
		t.Errorf("the Admin's delete through another project: %v, want 404", err)
	}
	if _, err := a.DeleteGrant(sctx, &EgressGrantInput{ProjectID: pid, EntryID: svc.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DeleteGrant(sctx, &EgressGrantInput{ProjectID: pid, EntryID: svc.ID}); !isStatus(err, http.StatusNotFound) {
		t.Errorf("a repeated delete: %v, want 404", err)
	}
	irows, _ = q.ListInstanceAuditEvents(ctx, sqlc.ListInstanceAuditEventsParams{Kind: "egress_grant", RowLimit: 50})
	var deletes int
	for _, r := range irows {
		if r.Action == "delete" && r.Subject == "project "+pid+": floor service kube-system/kube-dns:53" {
			deletes++
		}
	}
	if deletes != 1 {
		t.Errorf("instance audit holds %d delete rows, want 1", deletes)
	}

	// The migration's own checks, beneath the API's: only a namespace or a
	// Service row can be a grant, and a grant is a different row from the same
	// target as an ordinary entry.
	const cols = "INSERT INTO project_egress (id, project_id, kind, namespace, service, port, floor_grant, created_by) VALUES (gen_random_uuid(), $1, "
	for name, sql := range map[string]string{
		"a cluster grant":      cols + "'cluster', '', '', 0, true, 'x')",
		"a grant of a cidr":    "INSERT INTO project_egress (id, project_id, kind, namespace, cidr, floor_grant, created_by) VALUES (gen_random_uuid(), $1, 'cidr', '', '1.2.3.4/32', true, 'x')",
		"the same grant twice": cols + "'namespace', 'kube-system', '', 0, true, 'x')",
	} {
		if _, err := pool.Exec(ctx, sql, project); err == nil {
			t.Errorf("the table took %s", name)
		}
	}
	if _, err := pool.Exec(ctx, cols+"'namespace', 'kube-system', '', 0, false, 'x')", project); err != nil {
		t.Errorf("the table refused the same target as an ordinary row: %v", err)
	}
}
