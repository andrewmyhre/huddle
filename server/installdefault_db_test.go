package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Install providers in a project's writes and the install default's routes
// (IMM-2728), over the test Postgres and the project rig.

func (rig *projectRig) installProvider(t *testing.T, name string, models ...string) string {
	t.Helper()
	in := &InstallCreateProviderInput{}
	in.Body.Name, in.Body.Kind = name, KindDeepSeek
	in.Body.AllowedModels = &models
	out, err := rig.providers.InstallCreate(context.Background(), in)
	if err != nil {
		t.Fatalf("create install provider %s: %v", name, err)
	}
	return out.Body.ID
}

// providerOrgs reads the provider_organization_id of the project's default
// and of each of its project_providers rows.
func (rig *projectRig) providerOrgs(t *testing.T, project string) (def string, entries []string) {
	t.Helper()
	ctx := context.Background()
	if err := rig.pool.QueryRow(ctx, `SELECT provider_organization_id::text FROM projects WHERE id = $1`, project).Scan(&def); err != nil {
		t.Fatal(err)
	}
	rows, err := rig.pool.Query(ctx, `SELECT provider_organization_id::text FROM project_providers WHERE project_id = $1 ORDER BY provider_id`, project)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, s)
	}
	return def, entries
}

// TestProjectChoosesInstallProviders: a project's default and
// allowed_providers may name an install provider (by id or by name), and
// provider_organization_id follows the provider on every write, so switching
// a default between an install provider and an own-organization one, in
// either direction, and clearing it, is accepted and never stale. Each is
// the carry-forward of IMM-2725's review (#434).
func TestProjectChoosesInstallProviders(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	inst := rig.installProvider(t, "inst", "m1", "m2")
	own := rig.provider(t, "own", "x1")
	p := rig.create(t, `{"slug":"mix","name":"Mix"}`)
	path := ProjectsPath + "/" + p.ID
	patch := func(body string) {
		t.Helper()
		if rec := rig.do(t, subAdmin, http.MethodPatch, path, body); rec.Code != http.StatusOK {
			t.Fatalf("PATCH %s = %d %s, want 200", body, rec.Code, rec.Body)
		}
	}
	wantDefaultOrg := func(step, want string) {
		t.Helper()
		if def, _ := rig.providerOrgs(t, p.ID); def != want {
			t.Errorf("%s: projects.provider_organization_id = %s, want %s", step, def, want)
		}
	}
	org := db.DefaultOrganizationID

	patch(fmt.Sprintf(`{"default":{"provider_id":%q,"model":"m1"}}`, inst))
	wantDefaultOrg("install default", db.InstallOrganizationID)
	patch(fmt.Sprintf(`{"default":{"provider_id":%q,"model":"x1"}}`, own))
	wantDefaultOrg("install to own", org)
	patch(`{"default":{"provider_id":"inst","model":"m2"}}`)
	wantDefaultOrg("own to install, by name", db.InstallOrganizationID)
	patch(`{"default":null}`)
	wantDefaultOrg("cleared", org)
	patch(fmt.Sprintf(`{"default":{"provider_id":%q,"model":"x1"}}`, own))
	wantDefaultOrg("own again", org)

	// A deleted install default leaves the stale id, and the next own
	// default is still accepted.
	patch(fmt.Sprintf(`{"default":{"provider_id":%q,"model":"m1"}}`, inst))
	if _, err := rig.providers.InstallDelete(context.Background(), &InstallProviderRef{ProviderID: inst}); err != nil {
		t.Fatal(err)
	}
	patch(fmt.Sprintf(`{"default":{"provider_id":%q,"model":"x1"}}`, own))
	wantDefaultOrg("own after the install default was deleted", org)

	// allowed_providers: an install provider and an own one, then back to
	// the own one alone.
	inst2 := rig.installProvider(t, "inst2", "m1")
	patch(fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q},{"provider_id":%q,"models":["m1"]}]}`, own, inst2))
	if _, entries := rig.providerOrgs(t, p.ID); len(entries) != 2 {
		t.Fatalf("entries = %v, want two", entries)
	} else if n := strings.Count(strings.Join(entries, " "), db.InstallOrganizationID); n != 1 {
		t.Errorf("entries %v hold the install organization %d times, want once (the install provider's)", entries, n)
	}
	patch(fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q}]}`, own))
	if _, entries := rig.providerOrgs(t, p.ID); len(entries) != 1 || entries[0] != org {
		t.Errorf("entries = %v, want only the project's organization", entries)
	}
}

// TestProjectStillRefusesAnotherOrganizationsProvider: letting a project use
// an install provider does not let it use another organization's.
func TestProjectStillRefusesAnotherOrganizationsProvider(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	_, foreign := otherOrgProvider(t, rig.pool, "foreign")
	p := rig.create(t, `{"slug":"strict","name":"S"}`)
	for _, body := range []string{
		fmt.Sprintf(`{"allowed_providers":[{"provider_id":%q}]}`, foreign),
		fmt.Sprintf(`{"default":{"provider_id":%q,"model":"m"}}`, foreign),
	} {
		rec := rig.do(t, subAdmin, http.MethodPatch, ProjectsPath+"/"+p.ID, body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("PATCH %s = %d %s, want 422", body, rec.Code, rec.Body)
		}
	}
	if def, entries := rig.providerOrgs(t, p.ID); def != db.DefaultOrganizationID || len(entries) != 0 {
		t.Errorf("after refusals: default org %s, entries %v, want the project's own and none", def, entries)
	}
}

// TestPlanReadsInstallProviders: a launch plan for a project's organization
// resolves an install provider, and still not another organization's.
func TestPlanReadsInstallProviders(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	inst := rig.installProvider(t, "inst", "claude-test")
	_, foreign := otherOrgProvider(t, rig.pool, "foreign")
	planner := NewHarnessPlanner(rig.pool, rig.providers, map[string]LabHarness{
		LabHarnessClaude: {Image: "registry.invalid/harness:1"},
	}, nil)
	for _, tc := range []struct {
		name, provider string
		ok             bool
	}{{"install provider", inst, true}, {"another organization's", foreign, false}} {
		_, err := planner.plan(context.Background(), db.DefaultOrganization(), LabConfig{Harness: LabHarnessClaude, ProviderID: tc.provider, Model: "claude-test"})
		if tc.ok && err != nil && isRefusedChoice(err) {
			t.Errorf("%s: plan refused: %v", tc.name, err)
		}
		if !tc.ok && (err == nil || !isRefusedChoice(err)) {
			t.Errorf("%s: plan = %v, want the refused \"no such provider\"", tc.name, err)
		}
	}
}

// TestSessionProviderNamesReachTheInstall: provider_id by name finds the
// project's organization's provider first, then the install's.
func TestSessionProviderNamesReachTheInstall(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	inst := rig.installProvider(t, "shared-name", "m")
	own := rig.provider(t, "own-name", "m")
	q := sqlc.New(rig.pool)
	org := db.DefaultOrganization()
	for name, want := range map[string]string{"shared-name": inst, "own-name": own} {
		got, err := providerIDByName(context.Background(), q, org, name)
		if err != nil || uuidString(got) != want {
			t.Errorf("providerIDByName(%q) = %s, %v, want %s", name, uuidString(got), err, want)
		}
	}
	// The same name in both: the organization's wins.
	dup := rig.provider(t, "dup")
	rig.installProvider(t, "dup", "m")
	if got, err := providerIDByName(context.Background(), q, org, "dup"); err != nil || uuidString(got) != dup {
		t.Errorf("a name both hold = %s, %v, want the organization's %s", uuidString(got), err, dup)
	}
	if _, err := providerIDByName(context.Background(), q, org, "nobody"); err == nil {
		t.Error("providerIDByName of an unknown name found a provider")
	}
}

// TestInstallDefaultRoutes: the Admin sets a pair, reads it back, clears it,
// is refused a half pair, an organization's provider, a model the provider
// does not allow and no provider at all; a deleted provider leaves the model
// (the deleted-default signal createChoice reads).
func TestInstallDefaultRoutes(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	api := rig.providers
	set := func(provider, model *string) (*InstallDefaultOutput, error) {
		in := &SetInstallDefaultInput{}
		in.Body.ProviderID, in.Body.Model = provider, model
		return api.InstallSetDefault(ctx, in)
	}
	str := func(s string) *string { return &s }

	if out, err := api.InstallGetDefault(ctx, nil); err != nil || out.Body.ProviderID != nil || out.Body.Model != nil {
		t.Fatalf("default before any = %+v, %v, want both null", out, err)
	}
	if _, err := set(str("11111111-1111-4111-8111-111111111111"), str("m1")); !isStatus(err, 422) {
		t.Errorf("set before the install row exists = %v, want 422", err)
	}
	inst := rig.installProvider(t, "inst", "m1", "m2")
	_, foreign := otherOrgProvider(t, rig.pool, "foreign")
	own := rig.provider(t, "own", "m1")
	for name, c := range map[string]struct{ p, m *string }{
		"provider only":        {str(inst), nil},
		"blank model":          {str(inst), str("  ")},
		"model only":           {nil, str("m1")},
		"not a uuid":           {str("inst"), str("m1")},
		"an organization's":    {str(own), str("m1")},
		"another organization": {str(foreign), str("m1")},
		"unknown provider":     {str("11111111-1111-4111-8111-111111111111"), str("m1")},
		"model not allowed":    {str(inst), str("nope")},
	} {
		if _, err := set(c.p, c.m); !isStatus(err, 422) {
			t.Errorf("%s: set = %v, want 422", name, err)
		}
	}
	if out, _ := api.InstallGetDefault(ctx, nil); out.Body.Model != nil {
		t.Errorf("refused sets left a default: %+v", out.Body)
	}

	out, err := set(str(inst), str(" m2 "))
	if err != nil || out.Body.ProviderID == nil || *out.Body.ProviderID != inst || out.Body.Model == nil || *out.Body.Model != "m2" {
		t.Fatalf("set = %+v, %v, want %s m2", out, err, inst)
	}
	if out, err = api.InstallGetDefault(ctx, nil); err != nil || out.Body.ProviderID == nil || *out.Body.ProviderID != inst || *out.Body.Model != "m2" {
		t.Errorf("read back = %+v, %v", out, err)
	}

	// The provider's deletion nulls the provider and keeps the model.
	if _, err := api.InstallDelete(ctx, &InstallProviderRef{ProviderID: inst}); err != nil {
		t.Fatal(err)
	}
	if out, err = api.InstallGetDefault(ctx, nil); err != nil || out.Body.ProviderID != nil || out.Body.Model == nil || *out.Body.Model != "m2" {
		t.Errorf("after the provider is deleted = %+v, %v, want provider null and model m2", out, err)
	}
	// Both null clears it.
	if out, err = set(nil, nil); err != nil || out.Body.ProviderID != nil || out.Body.Model != nil {
		t.Errorf("clear = %+v, %v", out, err)
	}
	if out, _ = api.InstallGetDefault(ctx, nil); out.Body.Model != nil {
		t.Errorf("after clear = %+v", out.Body)
	}
}

// TestProviderListCapabilitiesIncludeInstallProviders: the capabilities the
// providers list stores for a model of an install provider are shown, as an
// organization's own provider's are.
func TestProviderListCapabilitiesIncludeInstallProviders(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	inst := rig.installProvider(t, "inst", "m1")
	own := rig.provider(t, "own", "m1")
	q := sqlc.New(rig.pool)
	for _, id := range []string{inst, own} {
		if err := q.UpsertModelCapability(ctx, sqlc.UpsertModelCapabilityParams{ProviderID: mustUUID(t, id), Model: "m1", Images: "yes", Pdfs: "no", Source: "detected"}); err != nil {
			t.Fatal(err)
		}
	}
	a := &SessionAPI{caps: rig.providers}
	choices := []pendingChoice{{id: mustUUID(t, inst), kind: KindOllama}, {id: mustUUID(t, own), kind: KindOllama}}
	out := []ProjectProviderChoice{{Models: []string{"m1"}}, {Models: []string{"m1"}}}
	a.fillCapabilities(ctx, db.DefaultOrganization(), choices, out)
	for i, name := range []string{"install", "own"} {
		if got := out[i].ModelCapabilities; len(got) != 1 || got[0].Images != "yes" || got[0].PDFs != "no" || got[0].Source != "detected" {
			t.Errorf("%s provider capabilities = %+v, want the stored images yes, pdfs no", name, got)
		}
	}
}

// TestDefaultPrefetchListsAnInstallProvider: setting a default that names an
// open install provider (no allowed_models) asks its upstream model list, as
// for an organization's own, and the default is accepted on a model it lists.
func TestDefaultPrefetchListsAnInstallProvider(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	in := &InstallCreateProviderInput{}
	in.Body.Name, in.Body.Kind = "open-inst", KindDeepSeek
	created, err := rig.providers.InstallCreate(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	project := rig.create(t, `{"slug":"prefetch","name":"P"}`)
	var asked []string
	api := NewProjectAPI(rig.pool, nil, nil, nil).WithListedModels(func(_ context.Context, id pgtype.UUID) []string {
		asked = append(asked, uuidString(id))
		return []string{"m1"}
	})
	patch := &PatchProjectInput{ProjectID: project.ID}
	patch.Body.Default.Sent = true
	patch.Body.Default.Value.ProviderID, patch.Body.Default.Value.Model = created.Body.ID, "m1"
	if _, err := api.Patch(ctx, patch); err != nil {
		t.Fatalf("default naming an open install provider: %v", err)
	}
	if len(asked) == 0 || asked[0] != created.Body.ID {
		t.Errorf("the upstream list was asked for %v, want the install provider %s", asked, created.Body.ID)
	}
}
