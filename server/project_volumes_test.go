package server

import (
	"context"
	"net/http"
	"reflect"
	"sort"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/andrewmyhre/huddle/db"
	kv "github.com/andrewmyhre/huddle/volumes"
)

// projectRows counts the stored projects with slug.
func (rig *projectRig) projectRows(t *testing.T, slug string) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM projects WHERE slug = $1`, slug).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// insertSlugQuickly inserts a project with slug in a transaction it then
// rolls back, failing if the insert waits more than 500ms for a lock.
func (rig *projectRig) insertSlugQuickly(slug string) error {
	ctx := context.Background()
	tx, err := rig.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES (gen_random_uuid(), $1, 'probe', 'probe', false, $2)`, slug, db.DefaultOrganization())
	return err
}

// TestProjectCreateAndDeleteManageItsVolumes: creating a project provisions
// both claims, named from its canonical id; deleting it removes both and
// only its own.
func TestProjectCreateAndDeleteManageItsVolumes(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	b := rig.create(t, `{"slug":"b","name":"B"}`)
	want := []string{"project-" + a.ID + "-files", "project-" + a.ID + "-sessions"}
	if got := rig.volumes.of(a.ID); !reflect.DeepEqual(got, want) {
		t.Fatalf("claims after create = %v, want %v", got, want)
	}
	// The path may spell the id in upper case; the claims are named from
	// the canonical lower case.
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+strings.ToUpper(a.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if got := rig.volumes.of(a.ID); len(got) != 0 {
		t.Fatalf("claims after delete = %v, want none", got)
	}
	if got := rig.volumes.of(b.ID); len(got) != 2 {
		t.Fatalf("the other project's claims after delete = %v, want both", got)
	}
	// A missing project is refused (403, since no global role reads projects,
	// IMM-2254) and never reaches the cluster.
	before := len(rig.volumes.removes)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("second DELETE = %d %s, want 403", rec.Code, rec.Body)
	}
	if n := len(rig.volumes.removes); n != before {
		t.Errorf("DELETE of a missing project called Remove %d times", n-before)
	}
}

// TestProjectCreateRollsBackOnAFailedProvision: when provisioning fails
// after making one claim, the claim is removed, the row is not stored, and
// the answer is 503. The slug is then free, so a retry succeeds.
func TestProjectCreateRollsBackOnAFailedProvision(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	rig.volumes.set(true, false)
	// While the cleanup runs, the create's transaction must already be
	// rolled back: inserting the same slug would otherwise wait on its
	// unique-index entry until lock_timeout.
	var slugErr error
	rig.volumes.onRemove = func() { slugErr = rig.insertSlugQuickly("a") }
	rec := rig.do(t, subAdmin, http.MethodPost, defaultOrgProjectsPath, `{"slug":"a","name":"A"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST with provisioning down = %d %s, want 503", rec.Code, rec.Body)
	}
	if len(rig.volumes.provisions) != 1 {
		t.Fatalf("Provision called %d times, want 1", len(rig.volumes.provisions))
	}
	id := rig.volumes.provisions[0]
	if got := rig.volumes.of(id); len(got) != 0 {
		t.Errorf("claims left after a failed create = %v, want none", got)
	}
	if !reflect.DeepEqual(rig.volumes.removes, []string{id}) {
		t.Errorf("Remove calls = %v, want [%s]", rig.volumes.removes, id)
	}
	if n := rig.projectRows(t, "a"); n != 0 {
		t.Errorf("project rows after a failed create = %d, want 0", n)
	}
	if slugErr != nil {
		t.Errorf("the slug was still locked during cleanup: %v", slugErr)
	}
	rig.volumes.onRemove = nil
	if rec := rig.do(t, subAdmin, http.MethodGet, ProjectsPath+"/"+id, ""); rec.Code != http.StatusForbidden {
		t.Errorf("GET the failed project = %d %s, want 403", rec.Code, rec.Body)
	}

	rig.volumes.set(false, false)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if got := rig.volumes.of(a.ID); len(got) != 2 {
		t.Errorf("claims after the retry = %v, want both", got)
	}
}

// TestProjectDeleteKeepsTheRowOnAFailedRemove: when removing the claims
// fails, the row and its role bindings are kept and the answer is 503; a
// retry once the cluster is back removes both claims and the row.
func TestProjectDeleteKeepsTheRowOnAFailedRemove(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	if _, err := rig.enforcer.AddGroupingPolicy(subReaderA, "Contributor", a.ID); err != nil {
		t.Fatal(err)
	}
	path := ProjectsPath + "/" + a.ID

	rig.volumes.set(false, true)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE with removal down = %d %s, want 503", rec.Code, rec.Body)
	}
	if n := rig.projectRows(t, "a"); n != 1 {
		t.Fatalf("project rows after a failed delete = %d, want 1", n)
	}
	if rec := rig.do(t, subReaderA, http.MethodGet, path, ""); rec.Code != http.StatusOK {
		t.Fatalf("GET after a failed delete, as the project's Contributor = %d %s, want 200 (row and binding kept)", rec.Code, rec.Body)
	}
	if got := rig.volumes.of(a.ID); len(got) != 2 {
		t.Fatalf("claims after a failed delete = %v, want both (the fake removes nothing)", got)
	}

	rig.volumes.set(false, false)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("retried DELETE = %d %s, want 204", rec.Code, rec.Body)
	}
	if n := rig.projectRows(t, "a"); n != 0 {
		t.Errorf("project rows after the retry = %d, want 0", n)
	}
	if got := rig.volumes.of(a.ID); len(got) != 0 {
		t.Errorf("claims after the retry = %v, want none", got)
	}
	if rig.volumes.total() != 0 {
		t.Errorf("%d claims left in total, want 0", rig.volumes.total())
	}
}

// TestProjectCreateRemovesClaimsWhenTheCommitFails: provisioning succeeds
// but the commit then fails (here the request is cancelled while the claims
// are made). The claims are removed anyway, with a context the cancellation
// does not reach, and no row is kept.
func TestProjectCreateRemovesClaimsWhenTheCommitFails(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	authz := CasbinAuthorizer{Enforcer: rig.enforcer, Personal: db.NoPersonalDomains{}}
	vols := newFakeVolumes()
	projects := NewProjectAPI(rig.pool, authz, authz, nil).WithVolumes(vols)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vols.onProvision = cancel
	in := &CreateOrganizationProjectInput{OrgID: db.DefaultOrganizationID}
	in.Body.Slug, in.Body.Name = "a", "A"
	if _, err := projects.CreateInOrganization(noteRequestSession(ctx, &Session{UserID: subAdmin}), in); err == nil {
		t.Fatal("Create succeeded although its commit could not")
	}
	if len(vols.provisions) != 1 {
		t.Fatalf("Provision called %d times, want 1", len(vols.provisions))
	}
	if got := vols.of(vols.provisions[0]); len(got) != 0 {
		t.Errorf("claims left after a failed commit = %v, want none", got)
	}
	if n := rig.projectRows(t, "a"); n != 0 {
		t.Errorf("project rows after a failed commit = %d, want 0", n)
	}
}

// seedExtras makes the extra claims named for project, as the volumes kind's
// save does.
func (rig *projectRig) seedExtras(t *testing.T, project string, names ...string) {
	t.Helper()
	var vs []kv.ExtraVolume
	for _, n := range names {
		vs = append(vs, kv.ExtraVolume{Name: n, Size: "1Gi", Class: "longhorn"})
	}
	if err := rig.extras.ProvisionExtra(context.Background(), project, vs); err != nil {
		t.Fatal(err)
	}
}

// extraClaims lists every claim name in the fake cluster that belongs to
// project's extras.
func (rig *projectRig) extraClaims(t *testing.T, project string) []string {
	t.Helper()
	l, err := rig.extraClient.CoreV1().PersistentVolumeClaims("agents").List(context.Background(), metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range l.Items {
		if strings.HasPrefix(p.Name, kv.ExtraClaim(project, "")) {
			out = append(out, p.Name)
		}
	}
	sort.Strings(out)
	return out
}

// IMM-3030: deleting a project removes its extra claims, the kept ones
// included, and no other project's.
// Kills: removeExtraClaims not called after the delete (assertion on the
// claims left).
func TestProjectDeleteRemovesItsExtraClaims(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	b := rig.create(t, `{"slug":"b","name":"B"}`)
	rig.seedExtras(t, a.ID, "data", "kept")
	rig.seedExtras(t, b.ID, "data")
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, ProjectsPath+"/"+a.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE = %d %s", rec.Code, rec.Body)
	}
	if got := rig.extraClaims(t, a.ID); len(got) != 0 {
		t.Errorf("extra claims after delete = %v, want none", got)
	}
	if got := rig.extraClaims(t, b.ID); !reflect.DeepEqual(got, []string{kv.ExtraClaim(b.ID, "data")}) {
		t.Errorf("the other project's extra claims = %v, want its one", got)
	}
}

// IMM-3030: a delete that fails keeps the data. Both failures are covered:
// the cluster refusing the files and sessions claims, and the database
// refusing the row.
// Kills: removeExtraClaims moved before the row's delete (assertion on the
// claims left after the database refused it).
func TestProjectDeleteFailureKeepsExtraClaims(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	a := rig.create(t, `{"slug":"a","name":"A"}`)
	rig.seedExtras(t, a.ID, "data")
	path := ProjectsPath + "/" + a.ID
	want := []string{kv.ExtraClaim(a.ID, "data")}

	rig.volumes.set(false, true)
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("DELETE with claim removal down = %d %s, want 503", rec.Code, rec.Body)
	}
	if got := rig.extraClaims(t, a.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("extra claims after a refused claim removal = %v, want %v", got, want)
	}
	rig.volumes.set(false, false)

	// The database refuses the row: a trigger raises on its delete.
	ctx := context.Background()
	for _, stmt := range []string{
		`CREATE FUNCTION imm3030_refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'imm3030 refuses'; END $$`,
		`CREATE TRIGGER imm3030_refuse BEFORE DELETE ON projects FOR EACH ROW EXECUTE FUNCTION imm3030_refuse()`,
	} {
		if _, err := rig.pool.Exec(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code == http.StatusNoContent {
		t.Fatalf("DELETE succeeded although the database refused the row: %s", rec.Body)
	}
	if n := rig.projectRows(t, "a"); n != 1 {
		t.Fatalf("project rows after a refused delete = %d, want 1", n)
	}
	if got := rig.extraClaims(t, a.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("extra claims after the database refused the row = %v, want %v (data kept while the project survives)", got, want)
	}

	// Once the database allows it, a retry removes the row and the claim.
	if _, err := rig.pool.Exec(ctx, `DROP TRIGGER imm3030_refuse ON projects`); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, subGlobalManager, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("retried DELETE = %d %s", rec.Code, rec.Body)
	}
	if got := rig.extraClaims(t, a.ID); len(got) != 0 {
		t.Errorf("extra claims after the retry = %v, want none", got)
	}
}

// IMM-3030: a create rolled back removes extra claims too.
// Kills: removeVolumes not calling removeExtraClaims (assertion).
func TestProjectCreateRollbackRemovesExtraClaims(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	rig.volumes.set(true, false)
	// An extra claim exists by the time the cleanup runs.
	rig.volumes.onRemove = func() { rig.seedExtras(t, rig.volumes.provisions[0], "data") }
	rec := rig.do(t, subAdmin, http.MethodPost, defaultOrgProjectsPath, `{"slug":"a","name":"A"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST = %d %s, want 503", rec.Code, rec.Body)
	}
	id := rig.volumes.provisions[0]
	if got := rig.extraClaims(t, id); len(got) != 0 {
		t.Errorf("extra claims after a rolled-back create = %v, want none", got)
	}
}
