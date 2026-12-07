package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/harness/runtime"
)

// IMM-3094: the install's ceiling on the pod resources a profile or a step
// may ask for, held at save (422) and at every launch (clamp).

func fixedBounds(image, ceiling runtime.Resources) ResourceBounds {
	return func(context.Context) (runtime.Resources, runtime.Resources, error) { return image, ceiling, nil }
}

func txt(s string) pgtype.Text { return pgtype.Text{String: s, Valid: s != ""} }

// A Project Manager's profile above the ceiling is 422, and one at or under it
// is saved; the message tells them the Admin can raise it.
func TestProfileResourcesAboveTheCeilingAre422(t *testing.T) {
	rig := newProfileRig(t)
	rig.api.WithResourceBounds(fixedBounds(runtime.Resources{MemoryLimit: "2Gi"},
		runtime.Resources{MemoryLimit: "4Gi", MemoryRequest: "1Gi", CPULimit: "3"}))
	list := rig.tiers()[0].list
	for name, body := range map[string]map[string]any{
		"memory limit":   {"name": "a", "memory_limit": "5Gi"},
		"memory request": {"name": "a", "memory_request": "2Gi"},
		"cpu limit":      {"name": "a", "cpu_limit": "4"},
	} {
		rec := rig.send(http.MethodPost, list, body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "global Admin can raise") {
			t.Errorf("%s: %d %s, want 422 naming the Admin", name, rec.Code, rec.Body)
		}
	}
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "ok", "memory_limit": "4Gi", "memory_request": "1Gi", "cpu_limit": "3"}), http.StatusCreated)
	// A replace is held to it too.
	rec := rig.send(http.MethodPost, list, map[string]any{"name": "b"})
	rig.want(rec, http.StatusCreated)
	id := decodeProfile(t, rec.Body.String()).ID
	rig.want(rig.send(http.MethodPut, list+"/"+id, map[string]any{"name": "b", "memory_limit": "6Gi"}), http.StatusUnprocessableEntity)
}

// With no ceiling a profile or step may lower a field but not go above the
// image's value: the stock image's own, or the driver's default.
func TestResourcesWithNoCeilingStayWithinTheImage(t *testing.T) {
	rig := newProfileRig(t)
	list := rig.tiers()[0].list
	rig.api.WithResourceBounds(fixedBounds(runtime.Resources{MemoryLimit: "6Gi"}, runtime.Resources{}))
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "a", "memory_limit": "7Gi"}), http.StatusUnprocessableEntity)
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "a", "memory_limit": "6Gi"}), http.StatusCreated)
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "b", "memory_limit": "1Gi"}), http.StatusCreated)
	// The image sets nothing: the driver's 2Gi, 512Mi and 2 cpu.
	rig.api.WithResourceBounds(fixedBounds(runtime.Resources{}, runtime.Resources{}))
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "c", "memory_limit": "3Gi"}), http.StatusUnprocessableEntity)
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "c", "cpu_limit": "3"}), http.StatusUnprocessableEntity)
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "c", "memory_request": "1Gi"}), http.StatusUnprocessableEntity)
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "c", "memory_limit": "1Gi", "cpu_limit": "1"}), http.StatusCreated)

	// A step is held to the same.
	srig := newStepRig(t)
	srig.api.WithResourceBounds(fixedBounds(runtime.Resources{}, runtime.Resources{}))
	srig.want(srig.send(http.MethodPost, srig.path(srig.orgA, srig.flowA, ""), map[string]any{"name": "big", "memory_limit": "3Gi"}), http.StatusUnprocessableEntity)
	st := srig.add(srig.flowA, map[string]any{"name": "ok", "memory_limit": "1Gi"})
	srig.want(srig.send(http.MethodPatch, srig.path(srig.orgA, srig.flowA, st.ID), map[string]any{"cpu_limit": "4"}), http.StatusUnprocessableEntity)
	srig.want(srig.send(http.MethodPatch, srig.path(srig.orgA, srig.flowA, st.ID), map[string]any{"name": "renamed"}), http.StatusOK)
}

// A request is held to the layer's own limit, not to the 2Gi default: a step
// request of 3Gi is saved when the ceiling allows it and the image's limit is
// 6Gi, and a request over the step's own limit is refused.
func TestResourceRequestIsCheckedAgainstTheLayersLimit(t *testing.T) {
	rig := newStepRig(t)
	rig.api.WithResourceBounds(fixedBounds(runtime.Resources{MemoryLimit: "6Gi"}, runtime.Resources{MemoryLimit: "8Gi", MemoryRequest: "4Gi"}))
	rig.add(rig.flowA, map[string]any{"name": "one", "memory_request": "3Gi"})
	rec := rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "two", "memory_limit": "2Gi", "memory_request": "3Gi"})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "over the memory limit") {
		t.Errorf("request over the step's limit = %d %s", rec.Code, rec.Body)
	}
	// Fails closed when the bounds cannot be read.
	rig.api.WithResourceBounds(func(context.Context) (runtime.Resources, runtime.Resources, error) {
		return runtime.Resources{}, runtime.Resources{}, errors.New("down")
	})
	rig.want(rig.send(http.MethodPost, rig.path(rig.orgA, rig.flowA, ""), map[string]any{"name": "three", "memory_limit": "1Gi"}), http.StatusServiceUnavailable)
}

// The launch is authoritative: each profile and step field is clamped to the
// larger of the image's and the ceiling's, and the merge is made valid.
func TestResolveLaunchResources(t *testing.T) {
	type rs = runtime.Resources
	for name, c := range map[string]struct {
		image, profile, step, ceiling, want rs
		clamped                             int
	}{
		"clamped to the ceiling": {image: rs{MemoryLimit: "2Gi"}, profile: rs{MemoryLimit: "8Gi", CPULimit: "4"}, ceiling: rs{MemoryLimit: "4Gi", CPULimit: "3"},
			want: rs{MemoryLimit: "4Gi", CPULimit: "3"}, clamped: 2},
		"no ceiling: held to the image": {image: rs{MemoryLimit: "6Gi", MemoryRequest: "1Gi", CPULimit: "3"}, step: rs{MemoryLimit: "8Gi", MemoryRequest: "2Gi", CPULimit: "4"},
			want: rs{MemoryLimit: "6Gi", MemoryRequest: "1Gi", CPULimit: "3"}, clamped: 3},
		"no ceiling, no image values: the driver's defaults": {profile: rs{MemoryLimit: "8Gi"}, want: rs{MemoryLimit: "2Gi"}, clamped: 1},
		"lowering is allowed":                                {image: rs{MemoryLimit: "6Gi"}, step: rs{MemoryLimit: "1Gi", CPULimit: "1"}, want: rs{MemoryLimit: "1Gi", CPULimit: "1"}},
		// The image is larger than the ceiling: the image's value is the bound.
		"the image above the ceiling": {image: rs{MemoryLimit: "6Gi"}, profile: rs{MemoryLimit: "7Gi"}, ceiling: rs{MemoryLimit: "4Gi"}, want: rs{MemoryLimit: "6Gi"}, clamped: 1},
		// Profile request 2Gi, step limit 1Gi: a pod Kubernetes would refuse
		// unless the request is lowered to the limit.
		"profile request over the step's limit": {profile: rs{MemoryRequest: "2Gi"}, step: rs{MemoryLimit: "1Gi"}, ceiling: rs{MemoryRequest: "2Gi"},
			want: rs{MemoryLimit: "1Gi", MemoryRequest: "1Gi"}, clamped: 1},
		// Step request 3Gi under the image's limit 6Gi is fine.
		"step request under the image's limit": {image: rs{MemoryLimit: "6Gi"}, step: rs{MemoryRequest: "3Gi"}, ceiling: rs{MemoryRequest: "4Gi"},
			want: rs{MemoryLimit: "6Gi", MemoryRequest: "3Gi"}},
	} {
		got, clamped, err := resolveLaunchResources(c.image, c.profile, c.step, c.ceiling)
		if err != nil || got != c.want || len(clamped) != c.clamped {
			t.Errorf("%s: got %+v %v (err %v), want %+v with %d changes", name, got, clamped, err, c.want, c.clamped)
		}
	}
	// A merge that is still invalid (a malformed stored value) is an error.
	if _, _, err := resolveLaunchResources(runtime.Resources{}, runtime.Resources{MemoryLimit: "lots"}, runtime.Resources{}, runtime.Resources{}); err == nil {
		t.Error("a malformed limit launched")
	}
}

// A save's two examples at the API: profile request 2Gi and a step limit of
// 1Gi are each saved (each is valid on its own layer), and the launch merges
// them into a pod that is valid.
func TestSavedLayersMergeToAValidPod(t *testing.T) {
	bounds := fixedBounds(runtime.Resources{}, runtime.Resources{MemoryRequest: "2Gi"})
	prof, err := checkResources(context.Background(), bounds, "the profile's", "", "2Gi", "")
	if err != nil {
		t.Fatalf("profile request 2Gi: %v", err)
	}
	step, err := checkResources(context.Background(), bounds, "the step's", "1Gi", "", "")
	if err != nil {
		t.Fatalf("step limit 1Gi: %v", err)
	}
	got, _, err := resolveLaunchResources(runtime.Resources{}, prof, step, runtime.Resources{MemoryRequest: "2Gi"})
	if err != nil || got != (runtime.Resources{MemoryLimit: "1Gi", MemoryRequest: "1Gi"}) {
		t.Errorf("merged %+v, %v", got, err)
	}
}

// --- the ceiling's own routes and the launch wiring ---

type fakeCeilingStore struct {
	row sqlc.GetInstallResourceCeilingRow
	set bool
	err error
}

func (f *fakeCeilingStore) GetInstallResourceCeiling(context.Context) (sqlc.GetInstallResourceCeilingRow, error) {
	if !f.set {
		return sqlc.GetInstallResourceCeilingRow{}, pgx.ErrNoRows
	}
	return f.row, f.err
}

func (f *fakeCeilingStore) SetInstallResourceCeiling(_ context.Context, a sqlc.SetInstallResourceCeilingParams) error {
	f.row, f.set = sqlc.GetInstallResourceCeilingRow(a), true
	return f.err
}

func newCeilingRig(t *testing.T, grants ...Permission) (*ResourceCeilingAPI, *fakeCeilingStore, func(method, body string) (int, string)) {
	t.Helper()
	store := &fakeCeilingStore{}
	api := &ResourceCeilingAPI{store: store, log: zap.NewNop()}
	authz := &domainGrants{}
	authz.set(grantsIn("global", grants...))
	r := NewRouter("t", "0").WithAuth(newMemStore(), authz).WithLog(zap.NewNop())
	for _, err := range []error{
		Register(r, op(http.MethodGet, AdminResourceCeilingPath, imagesRead), api.Get),
		Register(r, op(http.MethodPut, AdminResourceCeilingPath, imagesPatch), api.Set),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	h := mustBuild(t, r, zap.NewNop())
	return api, store, func(method, body string) (int, string) {
		rec := serveJSON(h, method, AdminResourceCeilingPath, body, func(req *http.Request) {
			req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
		})
		return rec.Code, rec.Body.String()
	}
}

func TestResourceCeilingIsTheAdminsAlone(t *testing.T) {
	t.Parallel()
	// A non-admin (no HarnessImages grant, or read only) cannot set it.
	_, store, send := newCeilingRig(t)
	if code, body := send(http.MethodPut, `{"memory_limit":"6Gi"}`); code != http.StatusForbidden || store.set {
		t.Errorf("no grant: %d %s (stored %v)", code, body, store.set)
	}
	_, store, send = newCeilingRig(t, imagesRead)
	if code, body := send(http.MethodPut, `{"memory_limit":"6Gi"}`); code != http.StatusForbidden || store.set {
		t.Errorf("read only: %d %s (stored %v)", code, body, store.set)
	}
	if code, _ := send(http.MethodGet, ""); code != http.StatusOK {
		t.Errorf("read: %d", code)
	}
	// The Admin sets, reads and clears it; a bad quantity is 422.
	api, store, send := newCeilingRig(t, imagesRead, imagesPatch)
	if code, body := send(http.MethodPut, `{"memory_limit":"6Gi","cpu_limit":"3"}`); code != http.StatusOK || !strings.Contains(body, `"6Gi"`) {
		t.Fatalf("set: %d %s", code, body)
	}
	if got, err := api.Ceiling(context.Background()); err != nil || got != (runtime.Resources{MemoryLimit: "6Gi", CPULimit: "3"}) {
		t.Errorf("ceiling = %+v, %v", got, err)
	}
	for _, body := range []string{`{"memory_limit":"9Gi"}`, `{"cpu_limit":"5"}`, `{"memory_limit":"lots"}`, `{"memory_limit":"1Gi","memory_request":"2Gi"}`} {
		if code, _ := send(http.MethodPut, body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d, want 422", body, code)
		}
	}
	if code, _ := send(http.MethodPut, `{}`); code != http.StatusOK || store.row.MemoryLimit.Valid {
		t.Errorf("clear: %d %+v", code, store.row)
	}
	// Bounds: the stock image's resources and the ceiling.
	api.WithImageResources(func(_ context.Context, id string) (runtime.Resources, error) {
		if id != StockImageID {
			t.Errorf("bounds read image %s, want the stock image", id)
		}
		return runtime.Resources{MemoryLimit: "3Gi"}, nil
	})
	if img, ceil, err := api.Bounds(context.Background()); err != nil || img.MemoryLimit != "3Gi" || !ceil.IsZero() {
		t.Errorf("bounds = %+v %+v %v", img, ceil, err)
	}
}

// A dispatched profiled child launches with its profile's limits clamped to
// the ceiling, and with the image's alone when the profile sets none.
func TestDispatchLaunchesWithTheClampedLimits(t *testing.T) {
	t.Parallel()
	run := func(ceiling runtime.Resources, profile func(*sqlc.ListEffectiveProfilesRow)) runtime.Resources {
		rig := newDispatchAPIRig(t, nil)
		rig.api.WithImageResources(func(context.Context, string) (runtime.Resources, error) {
			return runtime.Resources{MemoryLimit: "2Gi"}, nil
		})
		rig.api.WithResourceCeiling(func(context.Context) (runtime.Resources, error) { return ceiling, nil })
		row := effProfile(t, "coder", "organization", "", "", nil, "")
		profile(&row)
		rig.db.mu.Lock()
		rig.db.effProfiles = []sqlc.ListEffectiveProfilesRow{row}
		rig.db.mu.Unlock()
		sendDispatchProfile(rig.ps, "d1", "work", "coder")
		if res := rig.ps.waitResult(t, "d1"); res.GetError() != "" {
			t.Fatalf("result = %+v, want the child's reply", res)
		}
		return rig.launcher.all()[1].spec.Resources
	}
	big := func(r *sqlc.ListEffectiveProfilesRow) {
		r.MemoryLimit, r.MemoryRequest, r.CpuLimit = txt("8Gi"), txt("1Gi"), txt("4")
	}
	// Ceiling 4Gi and 3 cpu; no request ceiling, so the request falls to the
	// driver's 512Mi it was asked to exceed.
	if got := run(runtime.Resources{MemoryLimit: "4Gi", CPULimit: "3"}, big); got != (runtime.Resources{MemoryLimit: "4Gi", MemoryRequest: "512Mi", CPULimit: "3"}) {
		t.Errorf("with a ceiling: launched with %+v", got)
	}
	// No ceiling: the image's 2Gi and the driver's defaults.
	if got := run(runtime.Resources{}, big); got != (runtime.Resources{MemoryLimit: "2Gi", MemoryRequest: "512Mi", CPULimit: "2"}) {
		t.Errorf("no ceiling: launched with %+v", got)
	}
	// A profile with no limits leaves the image's alone, ceiling or not.
	if got := run(runtime.Resources{MemoryLimit: "4Gi"}, func(*sqlc.ListEffectiveProfilesRow) {}); got != (runtime.Resources{MemoryLimit: "2Gi"}) {
		t.Errorf("no limits: launched with %+v", got)
	}
}

// A step session's launch (SessionStepRunner.StartStep) resolves through the
// same launchResources: the step's over the profile's, clamped, and an
// unreadable ceiling refuses the launch.
func TestLaunchResourcesStepOverProfile(t *testing.T) {
	t.Parallel()
	a := &SessionAPI{log: zap.NewNop()}
	a.WithResourceCeiling(func(context.Context) (runtime.Resources, error) {
		return runtime.Resources{MemoryLimit: "6Gi", CPULimit: "3"}, nil
	})
	got, err := a.launchResources(context.Background(), pgtype.UUID{}, runtime.Resources{MemoryLimit: "2Gi"},
		runtime.Resources{MemoryLimit: "4Gi", CPULimit: "4"}, runtime.Resources{MemoryLimit: "8Gi"})
	if err != nil || got != (runtime.Resources{MemoryLimit: "6Gi", CPULimit: "3"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if got, err := a.launchResources(context.Background(), pgtype.UUID{}, runtime.Resources{MemoryLimit: "2Gi"}, runtime.Resources{}, runtime.Resources{}); err != nil || got.MemoryLimit != "2Gi" {
		t.Errorf("nothing to clamp: %+v, %v", got, err)
	}
	a.WithResourceCeiling(func(context.Context) (runtime.Resources, error) { return runtime.Resources{}, errors.New("down") })
	if _, err := a.launchResources(context.Background(), pgtype.UUID{}, runtime.Resources{}, runtime.Resources{MemoryLimit: "1Gi"}, runtime.Resources{}); err == nil {
		t.Error("an unreadable ceiling launched")
	}
}
