package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// The personal organization ensure route and the list changes (IMM-2734),
// over the in-memory rig. The SQL is tested in db/personal_organization_test.go.

// fakeEnsurer stands for db.OrganizationStore.EnsurePersonalOrganization: the
// first call per owner inserts a personal organization with a General project,
// later calls return it with Created false.
type fakeEnsurer struct {
	mu    sync.Mutex
	store *memOrgs
	calls int
	err   error
	n     int
	// restored makes an existing organization report BindingRestored.
	restored bool
}

func (f *fakeEnsurer) EnsurePersonalOrganization(ctx context.Context, owner string, prov db.PersonalProvisioner) (db.EnsuredPersonalOrganization, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return db.EnsuredPersonalOrganization{}, f.err
	}
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	for _, o := range f.store.orgs {
		if o.PersonalOwner.Valid && o.PersonalOwner.String == owner {
			return db.EnsuredPersonalOrganization{Organization: o, BindingRestored: f.restored}, nil
		}
	}
	f.n++
	id := pgtype.UUID{Valid: true}
	id.Bytes[0], id.Bytes[15] = 0xee, byte(f.n)
	org := sqlc.Organization{ID: id, Slug: "u-" + owner, Name: "Personal", CreatedBy: owner, PersonalOwner: pgtype.Text{String: owner, Valid: true}}
	gen := pgtype.UUID{Valid: true}
	gen.Bytes[0], gen.Bytes[15] = 0xfe, byte(f.n)
	// As the real store: Provision runs before the commit, and its failure
	// rolls the insert back (here: never stores it).
	if prov.Provision != nil {
		if err := prov.Provision(ctx, gen); err != nil {
			if prov.Remove != nil {
				prov.Remove(ctx, gen)
			}
			f.n--
			return db.EnsuredPersonalOrganization{}, fmt.Errorf("%w: %w", db.ErrProvision, err)
		}
	}
	f.store.orgs[id] = org
	return db.EnsuredPersonalOrganization{Organization: org, Created: true, GeneralID: gen}, nil
}

type fakePersonalVolumes struct {
	mu       sync.Mutex
	provided []string
	removed  []string
	err      error
}

func (v *fakePersonalVolumes) Provision(_ context.Context, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.err != nil {
		return v.err
	}
	v.provided = append(v.provided, id)
	return nil
}
func (v *fakePersonalVolumes) Remove(_ context.Context, id string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.removed = append(v.removed, id)
	return nil
}

func personalRig(t *testing.T, mode string) (*orgRig, *fakeEnsurer, *fakePersonalVolumes) {
	t.Helper()
	rig := newOrgRig(t)
	rig.api.WithSignup(mode)
	ens := &fakeEnsurer{store: rig.store}
	vols := &fakePersonalVolumes{}
	rig.api.WithPersonalOrganizations(ens).WithVolumes(vols)
	return rig, ens, vols
}

func decodeOrg(t *testing.T, body []byte) Organization {
	t.Helper()
	var o Organization
	if err := json.Unmarshal(body, &o); err != nil {
		t.Fatalf("not an organization: %v: %s", err, body)
	}
	return o
}

// TestEnsurePersonalIdempotent: the first call creates (reloading the
// enforcer and provisioning General once), later calls return the same
// organization and do neither.
func TestEnsurePersonalIdempotent(t *testing.T) {
	t.Parallel()
	rig, ens, vols := personalRig(t, settings.SignupOpen)
	first := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, "")
	if first.Code != http.StatusOK {
		t.Fatalf("first = %d %s, want 200", first.Code, first.Body)
	}
	a := decodeOrg(t, first.Body.Bytes())
	if !a.Personal || a.Name != "Personal" {
		t.Errorf("first = %+v, want personal true", a)
	}
	if rig.bindings.reloads != 1 || len(vols.provided) != 1 {
		t.Errorf("after create: reloads %d, provisioned %v, want 1 and 1", rig.bindings.reloads, vols.provided)
	}
	second := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, "")
	if b := decodeOrg(t, second.Body.Bytes()); second.Code != http.StatusOK || b.ID != a.ID {
		t.Errorf("second = %d %+v, want the same organization %s", second.Code, b, a.ID)
	}
	if rig.bindings.reloads != 1 || len(vols.provided) != 1 || ens.calls != 2 {
		t.Errorf("after the repeat: reloads %d, provisioned %v, ensure calls %d, want 1, 1 and 2", rig.bindings.reloads, vols.provided, ens.calls)
	}
	if want := uuidString(pgtype.UUID{Valid: true, Bytes: [16]byte{0: 0xfe, 15: 1}}); vols.provided[0] != want {
		t.Errorf("provisioned %s, want the General project %s", vols.provided[0], want)
	}
}

// TestEnsurePersonalInviteOnly: in invite-only mode (and any unknown mode) an
// unbound caller is refused before Ensure runs; a bound one, or any one in
// open mode, passes; an error reading bindings is a refusal.
func TestEnsurePersonalInviteOnly(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"", settings.SignupInviteOnly, "garbage"} {
		rig, ens, _ := personalRig(t, mode)
		rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, "")
		if rec.Code != http.StatusForbidden || ens.calls != 0 {
			t.Errorf("mode %q unbound: %d, ensure calls %d, want 403 and 0", mode, rec.Code, ens.calls)
		}
		rig.bindings.hasErr = errors.New("bindings down")
		if rec := rig.do(t, orgSubReaderA, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusForbidden || ens.calls != 0 {
			t.Errorf("mode %q bindings error: %d, ensure calls %d, want 403 and 0", mode, rec.Code, ens.calls)
		}
		rig.bindings.hasErr = nil
		if rec := rig.do(t, orgSubReaderA, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusOK || ens.calls != 1 {
			t.Errorf("mode %q bound: %d, ensure calls %d, want 200 and 1", mode, rec.Code, ens.calls)
		}
	}
}

// TestEnsurePersonalFailures: no store is a 503, a store error a 500 that
// reloads nothing, a volume failure a 503 that rolls the whole ensure back (the retry then succeeds).
func TestEnsurePersonalFailures(t *testing.T) {
	t.Parallel()
	rig, ens, vols := personalRig(t, settings.SignupOpen)
	ens.err = errOrgStoreDown
	if rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusInternalServerError || rig.bindings.reloads != 0 {
		t.Errorf("store error: %d reloads %d, want 500 and 0", rec.Code, rig.bindings.reloads)
	}
	ens.err = nil
	vols.err = errors.New("cluster down")
	if rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("volume failure: %d %s, want 503", rec.Code, rec.Body)
	}
	if rig.bindings.reloads != 0 || len(vols.removed) != 1 {
		t.Errorf("after a failed provision: reloads %d, removed %v, want 0 and 1 (the ensure rolled back)", rig.bindings.reloads, vols.removed)
	}
	// The retry starts clean and succeeds: one organization, provisioned once.
	vols.err = nil
	if rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusOK || len(vols.provided) != 1 || rig.bindings.reloads != 1 {
		t.Errorf("retry: %d provisioned %v reloads %d, want 200, 1 and 1", rec.Code, vols.provided, rig.bindings.reloads)
	}

	bare := newOrgRig(t) // no store, no volumes
	bare.api.WithSignup(settings.SignupOpen)
	if rec := bare.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("no store: %d, want 503", rec.Code)
	}
	if _, err := bare.api.EnsurePersonal(context.Background(), nil); err == nil || err.Error() != "not signed in" {
		t.Errorf("no session: %v, want 401", err)
	}
	// Without a volume driver General is made and nothing is provisioned.
	novol := newOrgRig(t)
	novol.api.WithSignup(settings.SignupOpen).WithPersonalOrganizations(&fakeEnsurer{store: novol.store})
	if rec := novol.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusOK {
		t.Errorf("no volumes: %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestEnsurePersonalReloadFallback: a failed reload is retried once, then the
// owner's binding is added in memory, so the owner is never left unbound.
func TestEnsurePersonalReloadFallback(t *testing.T) {
	t.Parallel()
	rig, _, _ := personalRig(t, settings.SignupOpen)
	rig.bindings.reloadFailures = 1
	rig.bindings.noMemoryAdd = true
	if rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusOK || rig.bindings.reloads != 2 {
		t.Errorf("one failed reload: %d reloads %d, want 200 and 2 (no fallback)", rec.Code, rig.bindings.reloads)
	}

	rig, _, _ = personalRig(t, settings.SignupOpen)
	rig.bindings.reloadFailures = 2
	rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, "")
	org := decodeOrg(t, rec.Body.Bytes())
	if rec.Code != http.StatusOK || !rig.bound(t, orgSubStranger, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, org.ID))) {
		t.Errorf("two failed reloads: %d, owner bound in memory = false, want 200 and true", rec.Code)
	}

	rig, _, _ = personalRig(t, settings.SignupOpen)
	rig.bindings.reloadFailures = 2
	rig.bindings.noMemoryAdd = true
	if rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("fallback fails: %d, want 500", rec.Code)
	}
}

// TestListOrganizationsPersonal: personal is true on a personal organization
// and false elsewhere, and the caller's own personal organization is listed
// first, ahead of slugs that sort before it; another user's personal
// organization, which the Admin lists, keeps its slug position.
func TestListOrganizationsPersonal(t *testing.T) {
	t.Parallel()
	rig, _, _ := personalRig(t, settings.SignupOpen)
	// u-<sub> sorts after acme, bravo and charlie.
	for _, sub := range []string{orgSubAdmin, orgSubStranger} {
		if rec := rig.do(t, sub, http.MethodPost, PersonalOrganizationPath, ""); rec.Code != http.StatusOK {
			t.Fatalf("ensure for %s: %d %s", sub, rec.Code, rec.Body)
		}
	}
	list := func(as string) []Organization {
		rec := rig.do(t, as, http.MethodGet, OrganizationsPath, "")
		var out ListOrganizationsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("list as %s: %d %v %s", as, rec.Code, err, rec.Body)
		}
		return out.Body.Organizations
	}
	slugs := func(os []Organization) (s []string, personal []bool) {
		for _, o := range os {
			s, personal = append(s, o.Slug), append(personal, o.Personal)
		}
		return
	}
	// The Admin lists everything: its own first, then the rest by slug.
	gotSlugs, gotPersonal := slugs(list(orgSubAdmin))
	if want := []string{"u-" + orgSubAdmin, "acme", "bravo", "charlie", "u-" + orgSubStranger}; !slices.Equal(gotSlugs, want) {
		t.Errorf("admin list = %v, want %v", gotSlugs, want)
	}
	if want := []bool{true, false, false, false, true}; !slices.Equal(gotPersonal, want) {
		t.Errorf("admin personal flags = %v, want %v", gotPersonal, want)
	}
	// Without a personal organization of its own the order is by slug.
	rig2 := newOrgRig(t)
	if got, _ := slugs(func() []Organization {
		rec := rig2.do(t, orgSubAdmin, http.MethodGet, OrganizationsPath, "")
		var out ListOrganizationsOutput
		_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
		return out.Body.Organizations
	}()); !slices.Equal(got, []string{"acme", "bravo", "charlie"}) {
		t.Errorf("no personal: %v, want slug order", got)
	}
}

// TestDeletePersonalOrganization: an Owner's delete of its personal
// organization is 409 and keeps it; the global Admin's cascade delete is
// allowed; a team organization's Owner still deletes an empty one; a store
// failure reading the organization is a 500.
func TestDeletePersonalOrganization(t *testing.T) {
	t.Parallel()
	rig, _, _ := personalRig(t, settings.SignupOpen)
	for _, sub := range []string{orgSubStranger, orgSubNobody} {
		rec := rig.do(t, sub, http.MethodPost, PersonalOrganizationPath, "")
		org := decodeOrg(t, rec.Body.Bytes())
		// The Owner row the real store writes to casbin_rule.
		if _, err := rig.e.AddGroupingPolicy(sub, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, org.ID))); err != nil {
			t.Fatal(err)
		}
	}
	mine := orgPath("u-" + orgSubStranger)
	if rec := rig.do(t, orgSubStranger, http.MethodDelete, mine, ""); rec.Code != http.StatusConflict {
		t.Errorf("an Owner's delete of its personal organization = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(t, orgSubStranger, http.MethodDelete, mine+"?cascade=true", ""); rec.Code != http.StatusConflict {
		t.Errorf("an Owner's cascade delete of its personal organization = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(t, orgSubStranger, http.MethodGet, mine, ""); rec.Code != http.StatusOK {
		t.Errorf("the organization after the refused deletes = %d, want 200 (kept)", rec.Code)
	}
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath("u-"+orgSubNobody)+"?cascade=true", ""); rec.Code != http.StatusNoContent {
		t.Errorf("the Admin's cascade delete of a personal organization = %d %s, want 204", rec.Code, rec.Body)
	}
	if _, err := rig.e.AddGroupingPolicy(orgSubStranger, db.OrganizationOwnerRole, orgDomain(t, rigOrgC)); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(t, orgSubStranger, http.MethodDelete, orgPath("charlie"), ""); rec.Code != http.StatusNoContent {
		t.Errorf("an Owner's delete of an empty team organization = %d %s, want 204", rec.Code, rec.Body)
	}
	rig.store.failGet = true
	if rec := rig.do(t, orgSubAdmin, http.MethodDelete, orgPath(rigOrgA), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("a failing organization read = %d, want 500", rec.Code)
	}
}

// TestEnsurePersonalReloadsARestoredBinding: BindingRestored alone, with
// Created false, reloads the enforcer.
func TestEnsurePersonalReloadsARestoredBinding(t *testing.T) {
	t.Parallel()
	rig, ens, _ := personalRig(t, settings.SignupOpen)
	ens.restored = true
	rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, "")
	before := rig.bindings.reloads
	rec := rig.do(t, orgSubStranger, http.MethodPost, PersonalOrganizationPath, "")
	if rec.Code != http.StatusOK || rig.bindings.reloads != before+1 {
		t.Errorf("restored: %d reloads %d -> %d, want 200 and one more", rec.Code, before, rig.bindings.reloads)
	}
}

type recordingExtras struct {
	mu      sync.Mutex
	removed []string
}

func (r *recordingExtras) RemoveExtras(_ context.Context, id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.removed = append(r.removed, id)
	return nil
}

// IMM-3030: the ensure route's rollback of General removes its extra claims
// beside the files and sessions claims.
// Kills: the Remove closure not calling removeExtraClaims (assertion).
func TestGeneralRollbackRemovesExtraClaims(t *testing.T) {
	t.Parallel()
	rig, _, vols := personalRig(t, "open")
	ex := &recordingExtras{}
	rig.api.WithExtraVolumes(ex)
	id := pgtype.UUID{Bytes: [16]byte{1, 2, 3}, Valid: true}
	rig.api.generalProvisioner(context.Background()).Remove(context.Background(), id)
	want := []string{uuidString(id)}
	if !reflect.DeepEqual(vols.removed, want) || !reflect.DeepEqual(ex.removed, want) {
		t.Errorf("removed files/sessions %v, extras %v; want %v for both", vols.removed, ex.removed, want)
	}
}
