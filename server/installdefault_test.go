package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Install default resolution (IMM-2728, plan item 1c of
// docs/personal-organization.md), without a database: createChoice's tier
// order and the create and list paths that read the install default. The
// queries, the writes and the install providers' reach are in
// installdefault_db_test.go and db/install_settings_test.go.

const (
	idProject = "11111111-1111-4111-8111-1111111111a1"
	idInstall = "11111111-1111-4111-8111-1111111111a2"
)

func installTier(provider, model string) tierDefault {
	t := tierDefault{tier: tierInstall}
	if provider != "" {
		t.provider = mustUUIDNoT(provider)
	}
	if model != "" {
		t.model = pgtype.Text{String: model, Valid: true}
	}
	return t
}

func projectWith(provider, model string) sqlc.Project {
	var p sqlc.Project
	t := installTier(provider, model)
	p.DefaultProviderID, p.DefaultModel = t.provider, t.model
	return p
}

// TestCreateChoiceTiers: explicit wins; then the project's default; then
// the install's; a tier with a model and no provider is a refusal at that
// tier and never falls through to the next; a tier with no model is skipped.
func TestCreateChoiceTiers(t *testing.T) {
	t.Parallel()
	const (
		noDefault      = "the project has no default provider and model: pass provider_id and model, or set a project default"
		projectDeleted = "the project's default provider has been deleted: pass provider_id and model, or set a new project default"
		installDeleted = "the install's default provider has been deleted: pass provider_id and model, or ask the Admin to set a new install default"
	)
	for _, tc := range []struct {
		name            string
		project         sqlc.Project
		org, install    tierDefault
		provider, model string
		want            sessionChoice
		wantErr         string
	}{
		{name: "explicit wins over both", project: projectWith(idProject, "pm"), install: installTier(idInstall, "im"),
			provider: "P", model: "m", want: sessionChoice{provider: "P", model: "m"}},
		{name: "explicit wins with no defaults", provider: "P", model: "m", want: sessionChoice{provider: "P", model: "m"}},
		{name: "project default over install", project: projectWith(idProject, "pm"), install: installTier(idInstall, "im"),
			want: sessionChoice{provider: idProject, model: "pm", defaultProvider: true, defaultModel: true, tier: tierProject}},
		{name: "install default when project unset", install: installTier(idInstall, "im"),
			want: sessionChoice{provider: idInstall, model: "im", defaultProvider: true, defaultModel: true, tier: tierInstall}},
		{name: "model alone on the project's provider", project: projectWith(idProject, "pm"), install: installTier(idInstall, "im"), model: " x ",
			want: sessionChoice{provider: idProject, model: "x", defaultProvider: true, tier: tierProject}},
		{name: "model alone on the install's provider", install: installTier(idInstall, "im"), model: "x",
			want: sessionChoice{provider: idInstall, model: "x", defaultProvider: true, tier: tierInstall}},
		{name: "project provider deleted, install set", project: projectWith("", "pm"), install: installTier(idInstall, "im"), wantErr: projectDeleted},
		{name: "project provider deleted, model alone", project: projectWith("", "pm"), install: installTier(idInstall, "im"), model: "x", wantErr: projectDeleted},
		{name: "install provider deleted", install: installTier("", "im"), wantErr: installDeleted},
		{name: "install provider deleted, project unset, model alone", install: installTier("", "im"), model: "x", wantErr: installDeleted},
		{name: "neither tier", wantErr: noDefault},
		{name: "neither tier, model alone", model: "x", wantErr: noDefault},
		{name: "install row with no model is no default", install: installTier(idInstall, ""), wantErr: noDefault},
		{name: "provider without model", install: installTier(idInstall, "im"), provider: "P", wantErr: "model is required when provider_id is given"},
	} {
		got, err := createChoice(tc.project, tc.org, tc.install, tc.provider, tc.model)
		switch {
		case tc.wantErr != "" && (err == nil || err.Error() != tc.wantErr):
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.wantErr)
		case tc.wantErr == "" && (err != nil || got != tc.want):
			t.Errorf("%s: = %+v, %v, want %+v", tc.name, got, err, tc.want)
		}
	}
}

// TestChoiceExplainNamesTheInstallTier: a refused install default says it
// is the install's, a project's keeps saying the project's.
func TestChoiceExplainNamesTheInstallTier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		c    sessionChoice
		want string
	}{
		{sessionChoice{tier: tierInstall, defaultProvider: true, defaultModel: true}, "the install's default provider and model are no longer allowed: no such provider"},
		{sessionChoice{tier: tierInstall, defaultProvider: true}, "using the install's default provider: no such provider"},
		{sessionChoice{tier: tierProject, defaultProvider: true, defaultModel: true}, "the project's default provider and model are no longer allowed: no such provider"},
		{sessionChoice{tier: tierProject, defaultProvider: true}, "using the project's default provider: no such provider"},
		{sessionChoice{}, "no such provider"},
	} {
		if got := tc.c.explain(errNoSuchProvider()).Error(); got != tc.want {
			t.Errorf("explain(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

func (rig *convAPIRig) setInstall(provider, model string) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	row := sqlc.GetInstallSettingsRow{}
	if provider != "" {
		_ = row.DefaultProviderID.Scan(provider)
	}
	if model != "" {
		row.DefaultModel = pgtype.Text{String: model, Valid: true}
	}
	rig.db.install = &row
}

func (rig *convAPIRig) installReads() int {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return rig.db.installReads
}

// TestCreateUsesTheInstallDefault: a project with no default of its own
// starts a session on the install default, and the install default is read
// only when nothing nearer decides.
func TestCreateUsesTheInstallDefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	rig.setInstall(rig.provider, "claude-other")
	create := func(fields map[string]string) *ConversationCreatedOutput {
		t.Helper()
		rec := rig.do(t, http.MethodPost, path, createJSON(fields))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %v = %d: %s", fields, rec.Code, rec.Body)
		}
		var out ConversationCreatedOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return &out
	}
	for _, tc := range []struct {
		name   string
		fields map[string]string
		model  string
	}{
		{"neither", map[string]string{}, "claude-other"},
		{"model alone", map[string]string{"model": "claude-test"}, "claude-test"},
	} {
		c := create(tc.fields).Body.Conversation
		if c.ProviderID == nil || *c.ProviderID != rig.provider || c.Model != tc.model || c.ProviderName != "Claude" {
			t.Errorf("%s: provider %v model %q, want %s %q", tc.name, c.ProviderID, c.Model, rig.provider, tc.model)
		}
	}
	if n := rig.installReads(); n != 2 {
		t.Errorf("%d install default reads for two creates that needed it, want 2", n)
	}

	// Nearer tiers never read it.
	before := rig.installReads()
	create(map[string]string{"provider_id": "Claude", "model": "claude-test"})
	rig.setDefault(t, rig.provider, "claude-test")
	if c := create(map[string]string{}).Body.Conversation; c.Model != "claude-test" {
		t.Errorf("project default model = %q, want claude-test over the install's claude-other", c.Model)
	}
	if n := rig.installReads() - before; n != 0 {
		t.Errorf("%d install default reads for an explicit and a project-default create, want 0", n)
	}
}

// TestCreateRefusesWhereATierIsDeleted: a deleted default at either tier is
// the refusal of that tier, and a deleted project default does not fall
// through to a working install default.
func TestCreateRefusesWhereATierIsDeleted(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	refused := func(name, want string) {
		t.Helper()
		rec := rig.do(t, http.MethodPost, path, createJSON(map[string]string{}))
		if rec.Code != http.StatusUnprocessableEntity || problemDetail(t, rec.Body.Bytes()) != want {
			t.Errorf("%s: create = %d %s, want 422 %q", name, rec.Code, rec.Body, want)
		}
	}
	rig.setInstall(rig.provider, "claude-test")
	rig.setDefault(t, "", "claude-test")
	refused("project deleted, install usable", "the project's default provider has been deleted: pass provider_id and model, or set a new project default")

	rig.setDefault(t, "", "")
	rig.setInstall("", "claude-test")
	refused("install deleted", "the install's default provider has been deleted: pass provider_id and model, or ask the Admin to set a new install default")

	rig.setInstall("", "")
	refused("install row with nothing", "the project has no default provider and model: pass provider_id and model, or set a project default")
	rig.db.mu.Lock()
	rig.db.install = nil
	rig.db.mu.Unlock()
	refused("no install row", "the project has no default provider and model: pass provider_id and model, or set a project default")

	rig.db.mu.Lock()
	rig.db.failInstall = true
	rig.db.mu.Unlock()
	rec := rig.do(t, http.MethodPost, path, createJSON(map[string]string{}))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("install default unreadable: create = %d %s, want 500, never a fall through", rec.Code, rec.Body)
	}
	rec = rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "")
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("install default unreadable: providers list = %d %s, want 500", rec.Code, rec.Body)
	}
}

// TestProvidersListShowsTheInstallDefault: the list's default is the
// project's, else the install's, and a project whose own default was
// deleted shows none rather than the install's.
func TestProvidersListShowsTheInstallDefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	pid := rig.mustProviderID(t)
	rig.db.mu.Lock()
	rig.db.choices = []sqlc.ListProviderChoicesRow{{ID: pid, Name: "Claude", AllowedModels: []byte(`["claude-test","claude-other"]`)}}
	rig.db.mu.Unlock()

	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("default with no tier = %+v, want null", d)
	}
	rig.setInstall(rig.provider, "claude-other")
	if d := rig.listChoices(t).Body.Default; d == nil || d.ProviderID != rig.provider || d.Model != "claude-other" {
		t.Errorf("install default = %+v, want %s claude-other", d, rig.provider)
	}
	rig.setDefault(t, rig.provider, "claude-test")
	if d := rig.listChoices(t).Body.Default; d == nil || d.Model != "claude-test" {
		t.Errorf("project over install = %+v, want claude-test", d)
	}
	rig.setDefault(t, "", "claude-test")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("project default deleted = %+v, want null, not the install's", d)
	}
	rig.setDefault(t, "", "")
	rig.setInstall(rig.provider, "retired-model")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("install default whose model the provider no longer lists = %+v, want null", d)
	}
}
