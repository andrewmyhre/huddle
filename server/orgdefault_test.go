package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The organization tier of the provider default (IMM-2730, plan item 2a of
// docs/personal-organization.md), without a database: createChoice's order
// project, organization, install, and the create and list paths that read
// it. The table, the routes and their permissions are in
// orgdefault_db_test.go and db/organization_settings_test.go.

const idOrg = "11111111-1111-4111-8111-1111111111a3"

func orgTier(provider, model string) tierDefault {
	t := installTier(provider, model)
	t.tier = tierOrganization
	return t
}

// TestCreateChoiceOrganizationTier: explicit, then project, then
// organization, then install. A tier with a model and no provider is a
// refusal at that tier, never a fall through to the next, and a tier with no
// model is skipped.
func TestCreateChoiceOrganizationTier(t *testing.T) {
	t.Parallel()
	const (
		orgDeleted     = "the organization's default provider has been deleted: pass provider_id and model, or set a new organization default"
		projectDeleted = "the project's default provider has been deleted: pass provider_id and model, or set a new project default"
	)
	for _, tc := range []struct {
		name            string
		project         sqlc.Project
		org, install    tierDefault
		provider, model string
		want            sessionChoice
		wantErr         string
	}{
		{name: "explicit wins over all three", project: projectWith(idProject, "pm"), org: orgTier(idOrg, "om"), install: installTier(idInstall, "im"),
			provider: "P", model: "m", want: sessionChoice{provider: "P", model: "m"}},
		{name: "project over organization and install", project: projectWith(idProject, "pm"), org: orgTier(idOrg, "om"), install: installTier(idInstall, "im"),
			want: sessionChoice{provider: idProject, model: "pm", defaultProvider: true, defaultModel: true, tier: tierProject}},
		{name: "organization over install", org: orgTier(idOrg, "om"), install: installTier(idInstall, "im"),
			want: sessionChoice{provider: idOrg, model: "om", defaultProvider: true, defaultModel: true, tier: tierOrganization}},
		{name: "install when organization unset", org: orgTier("", ""), install: installTier(idInstall, "im"),
			want: sessionChoice{provider: idInstall, model: "im", defaultProvider: true, defaultModel: true, tier: tierInstall}},
		{name: "model alone on the organization's provider", org: orgTier(idOrg, "om"), install: installTier(idInstall, "im"), model: "x",
			want: sessionChoice{provider: idOrg, model: "x", defaultProvider: true, tier: tierOrganization}},
		{name: "organization provider deleted, install usable", org: orgTier("", "om"), install: installTier(idInstall, "im"), wantErr: orgDeleted},
		{name: "organization provider deleted, model alone", org: orgTier("", "om"), install: installTier(idInstall, "im"), model: "x", wantErr: orgDeleted},
		{name: "project deleted, organization usable", project: projectWith("", "pm"), org: orgTier(idOrg, "om"), wantErr: projectDeleted},
		{name: "organization row with no model is no default", org: orgTier(idOrg, ""), wantErr: "the project has no default provider and model: pass provider_id and model, or set a project default"},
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

// TestChoiceExplainNamesTheOrganizationTier: a refused organization default
// says it is the organization's.
func TestChoiceExplainNamesTheOrganizationTier(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		c    sessionChoice
		want string
	}{
		{sessionChoice{tier: tierOrganization, defaultProvider: true, defaultModel: true}, "the organization's default provider and model are no longer allowed: no such provider"},
		{sessionChoice{tier: tierOrganization, defaultProvider: true}, "using the organization's default provider: no such provider"},
	} {
		if got := tc.c.explain(errNoSuchProvider()).Error(); got != tc.want {
			t.Errorf("explain(%+v) = %q, want %q", tc.c, got, tc.want)
		}
	}
}

func (rig *convAPIRig) setOrg(provider, model string) {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	row := sqlc.GetOrganizationSettingsRow{}
	if provider != "" {
		_ = row.DefaultProviderID.Scan(provider)
	}
	if model != "" {
		row.DefaultModel = pgtype.Text{String: model, Valid: true}
	}
	rig.db.orgDefault = &row
}

func (rig *convAPIRig) orgReads() int {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	return rig.db.orgReads
}

// TestCreateUsesTheOrganizationDefault: a project with no default of its own
// starts a session on its organization's, ahead of the install's, and the
// organization default is read (for the project's organization) only when
// nothing nearer decides, the install's only when it has none.
func TestCreateUsesTheOrganizationDefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	var projectOrg pgtype.UUID
	rig.editProject(t, func(p *sqlc.Project, _ *[]sqlc.ProjectProvider) { projectOrg = p.OrganizationID })
	rig.setInstall(rig.provider, "claude-test")
	rig.setOrg(rig.provider, "claude-other")
	model := func(fields map[string]string) string {
		t.Helper()
		rec := rig.do(t, http.MethodPost, path, createJSON(fields))
		if rec.Code != http.StatusCreated {
			t.Fatalf("create %v = %d: %s", fields, rec.Code, rec.Body)
		}
		var out ConversationCreatedOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return out.Body.Conversation.Model
	}
	if m := model(map[string]string{}); m != "claude-other" {
		t.Errorf("model = %q, want the organization's claude-other over the install's", m)
	}
	if rig.db.orgAsked != projectOrg {
		t.Errorf("organization default read for %v, want the project's organization %v", rig.db.orgAsked, projectOrg)
	}
	if n := rig.installReads(); n != 0 {
		t.Errorf("%d install reads when the organization decided, want 0", n)
	}
	if m := model(map[string]string{"model": "claude-test"}); m != "claude-test" {
		t.Errorf("model alone = %q, want claude-test on the organization's provider", m)
	}

	// Nearer tiers never read it.
	before := rig.orgReads()
	model(map[string]string{"provider_id": "Claude", "model": "claude-test"})
	rig.setDefault(t, rig.provider, "claude-test")
	if m := model(map[string]string{}); m != "claude-test" {
		t.Errorf("project default model = %q, want claude-test", m)
	}
	if n := rig.orgReads() - before; n != 0 {
		t.Errorf("%d organization reads for an explicit and a project-default create, want 0", n)
	}

	// An organization with no model falls to the install's.
	rig.setDefault(t, "", "")
	rig.setOrg("", "")
	if m := model(map[string]string{}); m != "claude-test" {
		t.Errorf("model = %q, want the install's claude-test", m)
	}
}

// TestCreateRefusesAnUnusableOrganizationDefault: a deleted organization
// default is its own refusal and does not fall through to a working install
// default; an unreadable one is a 500, never a fall through.
func TestCreateRefusesAnUnusableOrganizationDefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	rig.setInstall(rig.provider, "claude-test")
	rig.setOrg("", "claude-test")
	rec := rig.do(t, http.MethodPost, path, createJSON(map[string]string{}))
	want := "the organization's default provider has been deleted: pass provider_id and model, or set a new organization default"
	if rec.Code != http.StatusUnprocessableEntity || problemDetail(t, rec.Body.Bytes()) != want {
		t.Errorf("deleted organization default: create = %d %s, want 422 %q", rec.Code, rec.Body, want)
	}
	rec = rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("providers list = %d %s", rec.Code, rec.Body)
	}
	var list ListProjectProvidersOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &list.Body); err != nil {
		t.Fatal(err)
	}
	if list.Body.Default != nil {
		t.Errorf("list default with a deleted organization default = %+v, want null, not the install's", list.Body.Default)
	}

	rig.db.mu.Lock()
	rig.db.failOrg = true
	rig.db.mu.Unlock()
	if rec := rig.do(t, http.MethodPost, path, createJSON(map[string]string{})); rec.Code != http.StatusInternalServerError {
		t.Errorf("organization default unreadable: create = %d %s, want 500", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("organization default unreadable: providers list = %d %s, want 500", rec.Code, rec.Body)
	}
}

// TestProvidersListShowsTheOrganizationDefault: the list's default is the
// project's, else the organization's, else the install's.
func TestProvidersListShowsTheOrganizationDefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	pid := rig.mustProviderID(t)
	rig.db.mu.Lock()
	rig.db.choices = []sqlc.ListProviderChoicesRow{{ID: pid, Name: "Claude", AllowedModels: []byte(`["claude-test","claude-other","claude-third"]`)}}
	rig.db.mu.Unlock()
	rig.setInstall(rig.provider, "claude-third")
	if d := rig.listChoices(t).Body.Default; d == nil || d.Model != "claude-third" {
		t.Errorf("install only = %+v, want claude-third", d)
	}
	rig.setOrg(rig.provider, "claude-other")
	if d := rig.listChoices(t).Body.Default; d == nil || d.Model != "claude-other" {
		t.Errorf("organization over install = %+v, want claude-other", d)
	}
	rig.setDefault(t, rig.provider, "claude-test")
	if d := rig.listChoices(t).Body.Default; d == nil || d.Model != "claude-test" {
		t.Errorf("project over organization = %+v, want claude-test", d)
	}
	rig.setDefault(t, "", "")
	rig.setOrg("", "claude-other")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("organization default deleted = %+v, want null, not the install's", d)
	}
}

// TestProvidersListNamesTheDecidingTier (IMM-2731): default_source is the
// tier a create takes, from the same decidingTier, including when that
// tier's provider is deleted (default null, source still set); null when no
// tier has a default. Each provider carries its tier.
func TestProvidersListNamesTheDecidingTier(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	pid := rig.mustProviderID(t)
	rig.db.mu.Lock()
	rig.db.choices = []sqlc.ListProviderChoicesRow{{ID: pid, Name: "Claude", AllowedModels: []byte(`["claude-test","claude-other","claude-third"]`), Own: true}}
	rig.db.mu.Unlock()
	source := func() string {
		if s := rig.listChoices(t).Body.DefaultSource; s != nil {
			return *s
		}
		return "none"
	}
	if got := source(); got != "none" {
		t.Errorf("no tier: default_source = %q, want none", got)
	}
	rig.setInstall(rig.provider, "claude-third")
	if got := source(); got != tierInstall {
		t.Errorf("install only: %q", got)
	}
	rig.setOrg(rig.provider, "claude-other")
	if got := source(); got != tierOrganization {
		t.Errorf("organization over install: %q", got)
	}
	rig.setDefault(t, rig.provider, "claude-test")
	if got := source(); got != tierProject {
		t.Errorf("project over organization: %q", got)
	}
	rig.setDefault(t, "", "")
	rig.setOrg("", "claude-other")
	out := rig.listChoices(t)
	if got := source(); got != tierOrganization || out.Body.Default != nil {
		t.Errorf("deleted organization default: source %q default %+v, want organization and null", got, out.Body.Default)
	}
	if p := out.Body.Providers; len(p) != 1 || p[0].Tier != tierOrganization {
		t.Errorf("own provider tier = %+v, want organization", p)
	}
	rig.db.mu.Lock()
	rig.db.choices[0].Own = false
	rig.db.mu.Unlock()
	if p := rig.listChoices(t).Body.Providers; len(p) != 1 || p[0].Tier != tierInstall {
		t.Errorf("inherited provider tier = %+v, want install", p)
	}
}

// TestDecidingTierMatchesCreateChoice: over every combination of tiers
// holding a model, decidingTier names the first of project, organization,
// install (written out here, not read back from the code), and createChoice
// records that same tier.
func TestDecidingTierMatchesCreateChoice(t *testing.T) {
	t.Parallel()
	prov := func(has bool) pgtype.UUID { return pgtype.UUID{Bytes: [16]byte{1}, Valid: has} }
	model := func(has bool) pgtype.Text { return pgtype.Text{String: "m", Valid: has} }
	for mask := 0; mask < 8; mask++ {
		project := sqlc.Project{DefaultProviderID: prov(true), DefaultModel: model(mask&1 != 0)}
		org := tierDefault{tier: tierOrganization, provider: prov(true), model: model(mask&2 != 0)}
		install := tierDefault{tier: tierInstall, provider: prov(true), model: model(mask&4 != 0)}
		want := ""
		switch {
		case mask&1 != 0:
			want = tierProject
		case mask&2 != 0:
			want = tierOrganization
		case mask&4 != 0:
			want = tierInstall
		}
		got, ok := decidingTier(project, org, install)
		if ok != (want != "") || got.tier != want {
			t.Errorf("mask %d: decidingTier = %q %v, want %q", mask, got.tier, ok, want)
		}
		c, err := createChoice(project, org, install, "", "")
		if (err == nil) != ok || c.tier != want {
			t.Errorf("mask %d: createChoice tier %q err %v, want %q", mask, c.tier, err, want)
		}
	}
}
