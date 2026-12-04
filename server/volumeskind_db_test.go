package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	intvolumes "github.com/andrewmyhre/huddle/integrations/volumes"
	"github.com/andrewmyhre/huddle/secretbox"
	kv "github.com/andrewmyhre/huddle/volumes"

	"errors"

	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// The volumes kind through the real project config save (IMM-3029) over the
// test Postgres: the organization cap is per organization and race-safe, a
// provisioning failure stores nothing, and the kept list is server-set.

type volumesRig struct {
	pool    *pgxpool.Pool
	q       *sqlc.Queries
	projAPI *ProjectIntegrationsAPI
	orgAPI  *OrganizationIntegrationsAPI
	client  *fake.Clientset
	ctx     context.Context
}

func newVolumesRig(t *testing.T) *volumesRig {
	t.Helper()
	pool := testDBPool(t)
	c := fake.NewSimpleClientset()
	if _, err := c.StorageV1().StorageClasses().Create(context.Background(), &storagev1.StorageClass{
		ObjectMeta:  metav1.ObjectMeta{Name: "longhorn", Annotations: map[string]string{"storageclass.kubernetes.io/is-default-class": "true"}},
		Provisioner: "x"}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	k, err := kv.New(c, "agents", kv.Config{ExtraStorageClasses: []string{"longhorn"}})
	if err != nil {
		t.Fatal(err)
	}
	global := integrations.Config{Public: map[string]any{
		"enabled": true, "org_cap": "30Gi",
		"classes": []any{map[string]any{"name": "longhorn", "largest": "20Gi"}},
	}}
	reg := integrations.NewRegistry()
	if err := reg.Register(intvolumes.New(k, func() (integrations.Config, bool) { return global, true }, nil)); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	return &volumesRig{pool: pool, q: sqlc.New(pool), client: c,
		projAPI: NewProjectIntegrationsAPI(pool, box, reg, nil), orgAPI: NewOrganizationIntegrationsAPI(pool, box, reg, nil),
		ctx: noteRequestSession(context.Background(), &Session{UserID: testSub, Email: "me@example.com"})}
}

// org makes an organization with the kind installed and n projects.
func (r *volumesRig) org(t *testing.T, slug string, n int) (context.Context, []pgtype.UUID) {
	t.Helper()
	org, _ := newUUID()
	if _, err := r.q.CreateOrganization(r.ctx, sqlc.CreateOrganizationParams{ID: org, Slug: slug, Name: slug, CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	var projects []pgtype.UUID
	for i := 0; i < n; i++ {
		p, _ := newUUID()
		if _, err := r.q.CreateProject(r.ctx, sqlc.CreateProjectParams{ID: p, Slug: slug + "-p" + string(rune('a'+i)), Name: "p", CreatedBy: testSub, OrganizationID: org}); err != nil {
			t.Fatal(err)
		}
		projects = append(projects, p)
	}
	sctx := noteAuthScope(r.ctx, db.Scope{Organization: db.OrganizationDomain(org)})
	if _, err := r.orgAPI.Set(sctx, &SetOrganizationIntegrationInput{OrgID: uuidString(org), Kind: integrations.KindVolumes}); err != nil {
		t.Fatalf("install the volumes kind: %v", err)
	}
	return sctx, projects
}

func (r *volumesRig) set(ctx context.Context, p pgtype.UUID, vols ...map[string]any) (*ProjectIntegrationConfigOutput, error) {
	list := make([]any, 0, len(vols))
	for _, v := range vols {
		list = append(list, v)
	}
	in := &SetProjectIntegrationConfigInput{ProjectID: uuidString(p), Kind: integrations.KindVolumes}
	in.Body.Config = map[string]any{"volumes": list}
	return r.projAPI.SetConfig(ctx, in)
}

func gi(name string, size string) map[string]any {
	return map[string]any{"name": name, "size": size, "class": "default"}
}

func (r *volumesRig) stored(t *testing.T, p pgtype.UUID, org pgtype.UUID) map[string]any {
	t.Helper()
	integ, err := r.q.GetOrganizationIntegration(r.ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindVolumes})
	if err != nil {
		t.Fatal(err)
	}
	row, err := r.q.GetProjectIntegrationConfig(r.ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: p, IntegrationID: integ.ID})
	if err != nil {
		return nil
	}
	var m map[string]any
	_ = json.Unmarshal(row.Config, &m)
	return m
}

func TestVolumesCapIsPerOrganizationNotGlobal(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctxA, a := r.org(t, "vol-cap-a", 2)
	ctxB, b := r.org(t, "vol-cap-b", 1)
	if _, err := r.set(ctxA, a[0], gi("data", "20Gi")); err != nil {
		t.Fatal(err)
	}
	// Org B has its own 30Gi although org A already holds 20Gi: summed over
	// every organization 40Gi would be over the cap.
	if _, err := r.set(ctxB, b[0], gi("data", "20Gi")); err != nil {
		t.Errorf("another organization's volumes counted toward the cap: %v", err)
	}
	// Within org A, a second project counts: 20 + 11 = 31 > 30, 20 + 10 = 30 fits.
	if _, err := r.set(ctxA, a[1], gi("more", "11Gi")); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("31Gi in one organization = %v, want 422", err)
	}
	if _, err := r.set(ctxA, a[1], gi("more", "10Gi")); err != nil {
		t.Errorf("exactly the cap: %v", err)
	}
}

func TestVolumesCapIsRaceSafe(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-race", 2)
	// Each save pauses inside provisioning, after its cap check and before its
	// commit, until the other arrives or 400ms pass. Without the organization
	// lock both would be in that window together, both having read a total
	// that fits; with it the second cannot start until the first has
	// committed, so the first just waits out the timeout.
	var arrived sync.WaitGroup
	arrived.Add(2)
	both := make(chan struct{})
	go func() { arrived.Wait(); close(both) }()
	r.client.PrependReactor("create", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		arrived.Done()
		select {
		case <-both:
		case <-time.After(400 * time.Millisecond):
		}
		return false, nil, nil
	})
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, p := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = r.set(ctx, p, gi("data", "20Gi")) // two of these exceed 30Gi
		}()
	}
	wg.Wait()
	ok := 0
	for _, e := range errs {
		if e == nil {
			ok++
		} else if levelErrStatus(e) != http.StatusUnprocessableEntity {
			t.Errorf("loser = %v, want 422", e)
		}
	}
	if ok != 1 {
		t.Errorf("%d of two concurrent 20Gi saves succeeded, want exactly 1 (cap 30Gi)", ok)
	}
}

func TestVolumesProvisioningFailureStoresNothing(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-fail", 1)
	r.client.PrependReactor("create", "persistentvolumeclaims", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("the cluster is down")
	})
	_, err := r.set(ctx, ps[0], gi("data", "1Gi"))
	if levelErrStatus(err) != http.StatusBadGateway {
		t.Fatalf("a cluster failure = %v, want 502", err)
	}
	var org pgtype.UUID
	if p, perr := r.q.GetProject(r.ctx, ps[0]); perr == nil {
		org = p.OrganizationID
	}
	if got := r.stored(t, ps[0], org); got != nil {
		t.Errorf("a failed provisioning left a stored config: %v", got)
	}
}

func TestVolumesRetainedIsServerSetAndKeptAcrossSaves(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-kept", 1)
	proj, _ := r.q.GetProject(r.ctx, ps[0])
	if _, err := r.set(ctx, ps[0], gi("a", "5Gi"), gi("b", "5Gi")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.set(ctx, ps[0], gi("a", "5Gi")); err != nil {
		t.Fatal(err)
	}
	got := r.stored(t, ps[0], proj.OrganizationID)
	if kept, _ := got["retained"].([]any); len(kept) != 1 {
		t.Fatalf("stored = %v, want b retained", got)
	}
	// A request cannot write the kept list.
	in := &SetProjectIntegrationConfigInput{ProjectID: uuidString(ps[0]), Kind: integrations.KindVolumes}
	in.Body.Config = map[string]any{"volumes": []any{}, "retained": []any{}}
	if _, err := r.projAPI.SetConfig(ctx, in); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a request naming retained = %v, want 422", err)
	}
	// Removing the config would drop the record of kept data: refused.
	if _, err := r.projAPI.DeleteConfig(ctx, &ProjectIntegrationConfigInput{ProjectID: uuidString(ps[0]), Kind: integrations.KindVolumes}); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("deleting a config that holds volumes = %v, want 422", err)
	}
	if r.stored(t, ps[0], proj.OrganizationID) == nil {
		t.Error("the refused delete removed the config")
	}
}

func TestVolumesResizeRefusedOverPostgres(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-resize", 1)
	proj, _ := r.q.GetProject(r.ctx, ps[0])
	if _, err := r.set(ctx, ps[0], gi("a", "5Gi")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.set(ctx, ps[0], gi("a", "6Gi")); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a resize = %v, want 422", err)
	}
	got := r.stored(t, ps[0], proj.OrganizationID)
	vols, _ := got["volumes"].([]any)
	if len(vols) != 1 || vols[0].(map[string]any)["size"] != "5Gi" {
		t.Errorf("stored after a refused resize = %v", got)
	}
}

func TestVolumesTinySizesAndCountOverPostgres(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-tiny", 1)
	if _, err := r.set(ctx, ps[0], gi("a", "1n")); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("1n = %v, want 422", err)
	}
	// Above the smallest but not a whole number of bytes.
	if _, err := r.set(ctx, ps[0], gi("a", "1073741825500m")); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a fractional byte size = %v, want 422", err)
	}
	var many []map[string]any
	for i := 0; i < 11; i++ {
		many = append(many, gi("v"+string(rune('a'+i)), "1Gi"))
	}
	if _, err := r.set(ctx, ps[0], many...); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("11 volumes = %v, want 422 (default limit 10)", err)
	}
	if _, err := r.set(ctx, ps[0], many[:10]...); err != nil {
		t.Errorf("10 volumes: %v", err)
	}
}

func TestVolumesOrganizationRemoveIsGuarded(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-orgdel", 1)
	proj, _ := r.q.GetProject(r.ctx, ps[0])
	org := proj.OrganizationID
	del := func() error {
		_, err := r.orgAPI.Delete(ctx, &OrganizationIntegrationInput{OrgID: uuidString(org), Kind: integrations.KindVolumes})
		return err
	}
	if _, err := r.set(ctx, ps[0], gi("a", "5Gi")); err != nil {
		t.Fatal(err)
	}
	if err := del(); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("removing with an active volume = %v, want 422", err)
	}
	if _, err := r.set(ctx, ps[0]); err != nil { // all taken out: kept
		t.Fatal(err)
	}
	if err := del(); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("removing with only a kept volume = %v, want 422", err)
	}
	if r.stored(t, ps[0], org) == nil {
		t.Error("a refused removal dropped the project config")
	}
	// Turning it off is allowed and keeps the config.
	in := &SetOrganizationIntegrationInput{OrgID: uuidString(org), Kind: integrations.KindVolumes}
	disabled := false
	in.Body.Enabled = &disabled
	if _, err := r.orgAPI.Set(ctx, in); err != nil {
		t.Errorf("disable: %v", err)
	}
	if r.stored(t, ps[0], org) == nil {
		t.Error("disabling dropped the project config")
	}
}

func TestVolumesSaveForADeletedProjectIsRefused(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-gone", 1)
	if _, err := r.pool.Exec(r.ctx, `DELETE FROM projects WHERE id = $1`, ps[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := r.set(ctx, ps[0], gi("a", "5Gi")); levelErrStatus(err) != http.StatusNotFound {
		t.Errorf("a save for a deleted project = %v, want 404", err)
	}
	if got := len(r.client.Actions()); got > 0 {
		for _, a := range r.client.Actions() {
			if a.GetVerb() == "create" && a.GetResource().Resource == "persistentvolumeclaims" {
				t.Errorf("a claim was created for a deleted project: %v", a)
			}
		}
	}
}

// A save that races a project delete: the delete is open (uncommitted) when
// the save starts, and commits while the save waits. The save's FOR SHARE on
// the project row makes it wait for the delete and then see the project gone,
// before the guard creates a claim for it.
func TestVolumesSaveRacingAProjectDeleteCreatesNoClaim(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-race-del", 1)
	tx, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(r.ctx) }()
	if _, err := tx.Exec(r.ctx, `DELETE FROM projects WHERE id = $1`, ps[0]); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.set(ctx, ps[0], gi("a", "5Gi"))
		done <- err
	}()
	time.Sleep(600 * time.Millisecond)
	if err := tx.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; levelErrStatus(err) != http.StatusNotFound {
		t.Errorf("a save that raced a project delete = %v, want 404", err)
	}
	for _, a := range r.client.Actions() {
		if a.GetVerb() == "create" && a.GetResource().Resource == "persistentvolumeclaims" {
			t.Errorf("a claim was created for a deleted project: %v", a)
		}
	}
}

// TestProjectConfigSaveIsOptimisticOverPostgres: a save that names the
// updated_at it read is written only while that is still the stored one
// (IMM-3031). A stale tab gets a 409 and nothing is written; a save naming
// no version keeps the old replace behaviour; the zero time says "none saved".
func TestProjectConfigSaveIsOptimisticOverPostgres(t *testing.T) {
	t.Parallel()
	r := newVolumesRig(t)
	ctx, ps := r.org(t, "vol-occ", 1)
	proj, _ := r.q.GetProject(r.ctx, ps[0])
	save := func(expect *time.Time, vols ...map[string]any) (*ProjectIntegrationConfigOutput, error) {
		list := make([]any, 0, len(vols))
		for _, v := range vols {
			list = append(list, v)
		}
		in := &SetProjectIntegrationConfigInput{ProjectID: uuidString(ps[0]), Kind: integrations.KindVolumes}
		in.Body.Config = map[string]any{"volumes": list}
		in.Body.ExpectedUpdatedAt = expect
		return r.projAPI.SetConfig(ctx, in)
	}
	zero := time.Time{}
	// Nothing saved yet: the zero time matches.
	first, err := save(&zero, gi("a", "5Gi"), gi("b", "5Gi"))
	if err != nil {
		t.Fatalf("first save with the zero time: %v", err)
	}
	// Matching version: written, and the answer carries a newer one.
	second, err := save(first.Body.UpdatedAt, gi("a", "5Gi"))
	if err != nil {
		t.Fatalf("matching save: %v", err)
	}
	if !second.Body.UpdatedAt.After(*first.Body.UpdatedAt) {
		t.Errorf("updated_at did not move: %v then %v", first.Body.UpdatedAt, second.Body.UpdatedAt)
	}
	// A stale tab still holds the first version and would undo the remove.
	_, err = save(first.Body.UpdatedAt, gi("a", "5Gi"), gi("b", "5Gi"))
	if levelErrStatus(err) != http.StatusConflict || !strings.Contains(err.Error(), errConfigChanged) {
		t.Fatalf("stale save = %v, want 409 %q", err, errConfigChanged)
	}
	got := r.stored(t, ps[0], proj.OrganizationID)
	if vols, _ := got["volumes"].([]any); len(vols) != 1 {
		t.Errorf("the refused save wrote: %v", got)
	}
	if kept, _ := got["retained"].([]any); len(kept) != 1 {
		t.Errorf("the refused save changed retained: %v", got)
	}
	// The zero time against an existing row is a conflict too.
	if _, err := save(&zero, gi("a", "5Gi")); levelErrStatus(err) != http.StatusConflict {
		t.Errorf("zero time against a stored row = %v, want 409", err)
	}
	// No version: replaces as before.
	if _, err := save(nil, gi("a", "5Gi"), gi("b", "5Gi")); err != nil {
		t.Errorf("a save naming no version = %v", err)
	}
}
