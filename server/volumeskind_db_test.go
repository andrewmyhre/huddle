package server

import (
	"context"
	"encoding/json"
	"net/http"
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
