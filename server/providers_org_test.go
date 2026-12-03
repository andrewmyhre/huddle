package server

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// otherOrgProvider makes a second organization with one provider in it and
// returns the organization id and the provider's id.
func otherOrgProvider(t *testing.T, pool sqlc.DBTX, name string) (pgtype.UUID, string) {
	t.Helper()
	ctx := context.Background()
	q := sqlc.New(pool)
	org := mustUUID(t, "c0000000-0000-4000-8000-0000000000c0")
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "acme", Name: "Acme", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProvider(ctx, sqlc.CreateProviderParams{
		ID: id, Name: name, Kind: string(KindDeepSeek), BaseUrl: "https://api.deepseek.com", OrganizationID: org,
	}); err != nil {
		t.Fatal(err)
	}
	return org, uuidString(id)
}

// TestProjectProvidersOfAnotherOrganization (IMM-2239, from the review of
// IMM-2238): a project's allowed_providers and default can use only its own
// organization's providers. A provider of another organization is a 422 that
// says it belongs to another organization, distinct from the generic
// "does not exist", and the project is left unchanged.
func TestProjectProvidersOfAnotherOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	_, foreign := otherOrgProvider(t, rig.pool, "foreign")
	own := rig.provider(t, "own", "m1")
	project := rig.create(t, `{"slug":"a","name":"A"}`)
	path := ProjectsPath + "/" + project.ID
	const other = "belongs to another organization"
	const missing = "99999999-9999-4999-8999-999999999999"

	for _, c := range []struct {
		name, method, path, body, want string
	}{
		{"patch lists it", http.MethodPatch, path, `{"allowed_providers":[{"provider_id":"` + foreign + `"}]}`, other},
		{"create lists it", http.MethodPost, defaultOrgProjectsPath, `{"slug":"b","name":"B","allowed_providers":[{"provider_id":"` + foreign + `"}]}`, other},
		{"a provider that does not exist", http.MethodPatch, path, `{"allowed_providers":[{"provider_id":"` + missing + `"}]}`, "does not exist, or it does not allow"},
		{"default by id", http.MethodPatch, path, `{"default":{"provider_id":"` + foreign + `","model":"m1"}}`, "names no provider this project may use"},
		{"default by name", http.MethodPatch, path, `{"default":{"provider_id":"foreign","model":"m1"}}`, "names no provider this project may use"},
	} {
		rec := rig.do(t, subAdmin, c.method, c.path, c.body)
		if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), c.want) {
			t.Errorf("%s = %d %s, want 422 containing %q", c.name, rec.Code, rec.Body, c.want)
		}
	}
	// The distinct message is not the deleted-under-the-write one.
	rec := rig.do(t, subAdmin, http.MethodPatch, path, `{"allowed_providers":[{"provider_id":"`+foreign+`"}]}`)
	if strings.Contains(rec.Body.String(), providerMissingMessage) {
		t.Errorf("cross-organization answer %s reuses the deleted-provider message", rec.Body)
	}
	// A provider of the project's own organization still works, by id and name.
	if rec := rig.do(t, subAdmin, http.MethodPatch, path, `{"allowed_providers":[{"provider_id":"`+own+`"}],"default":{"provider_id":"own","model":"m1"}}`); rec.Code != http.StatusOK {
		t.Errorf("own organization's provider = %d %s, want 200", rec.Code, rec.Body)
	}
	// A create lists it too.
	if rec := rig.do(t, subAdmin, http.MethodPost, defaultOrgProjectsPath, `{"slug":"c","name":"C","allowed_providers":[{"provider_id":"`+own+`"}]}`); rec.Code != http.StatusCreated {
		t.Errorf("create with own organization's provider = %d %s, want 201", rec.Code, rec.Body)
	}
	if n := countProjectProviders(t, rig, project.ID); n != 1 {
		t.Errorf("project providers after the refused writes = %d, want only the one own provider", n)
	}
}

func countProjectProviders(t *testing.T, rig *projectRig, project string) int {
	t.Helper()
	rows, err := sqlc.New(rig.pool).ListProvidersOfProject(context.Background(), mustUUID(t, project))
	if err != nil {
		t.Fatal(err)
	}
	return len(rows)
}

// TestFlatProviderRoutesStayInTheDefaultOrganization: the flat routes list,
// read, change and delete only default's providers, and create into it; a
// provider of another organization is 404 on them, and unchanged.
func TestFlatProviderRoutesStayInTheDefaultOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	_, foreign := otherOrgProvider(t, rig.pool, "foreign")
	own := rig.provider(t, "own", "m1")

	list, err := rig.providers.List(ctx, &struct{}{})
	if err != nil || len(list.Body.Providers) != 1 || list.Body.Providers[0].ID != own {
		t.Errorf("List = %+v, %v; want only the default organization's provider", list, err)
	}
	if _, err := rig.providers.Models(ctx, &ListProviderModelsInput{ID: foreign}); statusOf(err) != http.StatusNotFound {
		t.Errorf("Models of another organization's provider = %v, want 404", err)
	}
	patch := &PatchProviderInput{ID: foreign}
	patch.Body.Name.Sent, patch.Body.Name.Value = true, "hijacked"
	if _, err := rig.providers.Patch(ctx, patch); statusOf(err) != http.StatusNotFound {
		t.Errorf("Patch of another organization's provider = %v, want 404", err)
	}
	if _, err := rig.providers.Delete(ctx, &DeleteProviderInput{ID: foreign}); statusOf(err) != http.StatusNotFound {
		t.Errorf("Delete of another organization's provider = %v, want 404", err)
	}
	created, err := sqlc.New(rig.pool).GetProvider(ctx, sqlc.GetProviderParams{ID: mustUUID(t, own), OrganizationID: db.DefaultOrganization()})
	if err != nil || created.OrganizationID != db.DefaultOrganization() {
		t.Errorf("a provider made through the flat route = %v, %v; want the default organization", created.OrganizationID, err)
	}
	// The default organization's own provider is changed and deleted as before.
	own2 := &PatchProviderInput{ID: own}
	own2.Body.Name.Sent, own2.Body.Name.Value = true, "renamed"
	if _, err := rig.providers.Patch(ctx, own2); err != nil {
		t.Errorf("Patch of the default organization's provider = %v", err)
	}
	if _, err := rig.providers.Delete(ctx, &DeleteProviderInput{ID: own}); err != nil {
		t.Errorf("Delete of the default organization's provider = %v", err)
	}
	got, err := sqlc.New(rig.pool).GetProviderByIDInternal(ctx, mustUUID(t, foreign))
	if err != nil || got.Name != "foreign" {
		t.Errorf("the other organization's provider after the flat routes = %q, %v; want unchanged", got.Name, err)
	}
}

// TestPlanReadsOnlyTheOrganizationsProviders: HarnessPlanner.plan, which
// sessions plan through, answers "no such provider" for another
// organization's provider.
func TestPlanReadsOnlyTheOrganizationsProviders(t *testing.T) {
	t.Parallel()
	pool, box := testDBPool(t), newTestBox(t)
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Seal([]byte(labSecret), id.Bytes[:])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sqlc.New(pool).CreateProvider(context.Background(), sqlc.CreateProviderParams{
		OrganizationID: db.DefaultOrganization(), ID: id, Name: "Claude", Kind: string(KindAnthropicAPIKey), BaseUrl: "https://api.anthropic.com", CredentialCiphertext: sealed,
	}); err != nil {
		t.Fatal(err)
	}
	planner := NewHarnessPlanner(pool, NewProviderAPI(pool, box, nil), map[string]LabHarness{
		LabHarnessClaude: {Image: "registry.invalid/harness:1"},
	}, nil)
	cfg := LabConfig{Harness: LabHarnessClaude, ProviderID: uuidString(id), Model: "claude-test"}
	if _, err := planner.plan(context.Background(), db.DefaultOrganization(), cfg); err != nil {
		t.Fatalf("plan in the provider's organization: %v", err)
	}
	other := mustUUID(t, "c0000000-0000-4000-8000-0000000000c0")
	_, err = planner.plan(context.Background(), other, cfg)
	if err == nil || !isRefusedChoice(err) || !strings.Contains(err.Error(), "no such provider") {
		t.Errorf("plan in another organization = %v, want the refused \"no such provider\"", err)
	}
}

// TestDefaultPrefetchListsOnlyTheProjectsOrganization: setting a default asks
// the upstream model list (prefetchListed) for a provider of the project's
// organization that has no allowed_models, and never for another
// organization's provider.
func TestDefaultPrefetchListsOnlyTheProjectsOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	_, foreign := otherOrgProvider(t, rig.pool, "foreign")
	own := rig.provider(t, "own")
	project := rig.create(t, `{"slug":"a","name":"A"}`)
	var asked []string
	api := NewProjectAPI(rig.pool, nil, nil, nil).WithListedModels(func(_ context.Context, id pgtype.UUID) []string {
		asked = append(asked, uuidString(id))
		return []string{"m1"}
	})
	patch := func(provider string) error {
		in := &PatchProjectInput{ProjectID: project.ID}
		in.Body.Default.Sent = true
		in.Body.Default.Value.ProviderID, in.Body.Default.Value.Model = provider, "m1"
		_, err := api.Patch(ctx, in)
		return err
	}
	if err := patch(foreign); statusOf(err) != http.StatusUnprocessableEntity {
		t.Errorf("default naming another organization's provider = %v, want 422", err)
	}
	if len(asked) != 0 {
		t.Errorf("the upstream list was asked for %v, want no call for another organization's provider", asked)
	}
	if err := patch(own); err != nil {
		t.Fatalf("default naming the project's own provider: %v", err)
	}
	if len(asked) == 0 || asked[0] != own {
		t.Errorf("the upstream list was asked for %v, want the own provider %s", asked, own)
	}
}

// TestFlatProviderRoutesWithoutADefaultOrganization (IMM-2258): a new
// install has no default organization (migration 000031), which the flat
// provider routes served. Those routes are gone (IMM-2245); the test-only
// wrappers in flatroutes_test.go still drive the same internals. Reads see an empty or absent set, and a create says
// there is no default organization (404), never a 500.
func TestFlatProviderRoutesWithoutADefaultOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	if _, err := rig.pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, db.DefaultOrganization()); err != nil {
		t.Fatalf("delete the empty default organization: %v", err)
	}
	list, err := rig.providers.List(ctx, &struct{}{})
	if err != nil || len(list.Body.Providers) != 0 {
		t.Errorf("List with no default organization = %+v, %v; want an empty list", list, err)
	}
	if _, err := rig.providers.Delete(ctx, &DeleteProviderInput{ID: "d0000000-0000-4000-8000-0000000000d0"}); statusOf(err) != http.StatusNotFound {
		t.Errorf("Delete with no default organization = %v, want 404", err)
	}
	in := &CreateProviderInput{}
	in.Body.Name, in.Body.Kind = "p", KindAnthropicAPIKey
	_, err = rig.providers.Create(ctx, in)
	if statusOf(err) != http.StatusNotFound || !strings.Contains(err.Error(), "no default organization") {
		t.Errorf("Create with no default organization = %v, want 404 saying there is no default organization", err)
	}
}
