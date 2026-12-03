package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// These cover a project's default provider and model, and its providers
// list (IMM-2180), over the in-memory session rig. The PATCH that sets
// a default runs against Postgres (projects_test.go).

// editProject changes the rig's project row in place.
func (rig *convAPIRig) editProject(t *testing.T, fn func(*sqlc.Project, *[]sqlc.ProjectProvider)) {
	t.Helper()
	var pid pgtype.UUID
	if err := pid.Scan(rig.project); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	p := rig.db.projects[pid]
	rows := rig.db.providers[pid]
	fn(&p, &rows)
	rig.db.projects[pid] = p
	rig.db.providers[pid] = rows
}

// setDefault gives the rig's project a default: provider "" leaves the
// provider id null (a deleted default provider), model "" no default.
func (rig *convAPIRig) setDefault(t *testing.T, provider, model string) {
	t.Helper()
	rig.editProject(t, func(p *sqlc.Project, _ *[]sqlc.ProjectProvider) {
		p.DefaultProviderID, p.DefaultModel = pgtype.UUID{}, pgtype.Text{}
		if provider != "" {
			if err := p.DefaultProviderID.Scan(provider); err != nil {
				t.Fatal(err)
			}
		}
		if model != "" {
			p.DefaultModel = pgtype.Text{String: model, Valid: true}
		}
	})
}

func createJSON(fields map[string]string) string {
	fields["message"] = "hi"
	b, _ := json.Marshal(fields)
	return string(b)
}

func problemDetail(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(body, &e); err != nil {
		t.Fatalf("decode problem %s: %v", body, err)
	}
	return e.Detail
}

// TestCreateUsesTheProjectDefault: with neither provider_id nor model the
// default provider and model are used; with model alone, that model on
// the default provider.
func TestCreateUsesTheProjectDefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	rig.setDefault(t, rig.provider, "claude-other")
	path := convPath(ConversationsPath, rig.project, "")
	for _, tc := range []struct {
		name   string
		fields map[string]string
		model  string
	}{
		{"neither", map[string]string{}, "claude-other"},
		{"both empty", map[string]string{"provider_id": "", "model": " "}, "claude-other"},
		{"model alone", map[string]string{"model": "claude-test"}, "claude-test"},
	} {
		rec := rig.do(t, http.MethodPost, path, createJSON(tc.fields))
		if rec.Code != http.StatusCreated {
			t.Fatalf("%s: create = %d: %s", tc.name, rec.Code, rec.Body)
		}
		var out ConversationCreatedOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		c := out.Body.Conversation
		if c.ProviderID == nil || *c.ProviderID != rig.provider || c.Model != tc.model || c.ProviderName != "Claude" {
			t.Errorf("%s: session provider %v model %q, want %s %q", tc.name, c.ProviderID, c.Model, rig.provider, tc.model)
		}
	}
}

// TestCreateWithoutADefault: no default, a deleted default provider, and
// provider_id without model are each refused with their own 422.
func TestCreateWithoutADefault(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	for _, tc := range []struct {
		name            string
		provider, model string
		fields          map[string]string
		want            string
	}{
		{name: "no default", fields: map[string]string{}, want: "the project has no default provider and model: pass provider_id and model, or set a project default"},
		{name: "no default, model alone", fields: map[string]string{"model": "claude-test"}, want: "the project has no default provider and model: pass provider_id and model, or set a project default"},
		{name: "default provider deleted", model: "claude-test", fields: map[string]string{}, want: "the project's default provider has been deleted: pass provider_id and model, or set a new project default"},
		{name: "provider without model", provider: "Claude", model: "claude-test", fields: map[string]string{"provider_id": "Claude"}, want: "model is required when provider_id is given"},
	} {
		provider := ""
		if tc.provider != "" {
			provider = rig.provider
		}
		rig.setDefault(t, provider, tc.model)
		rec := rig.do(t, http.MethodPost, path, createJSON(tc.fields))
		if rec.Code != http.StatusUnprocessableEntity || problemDetail(t, rec.Body.Bytes()) != tc.want {
			t.Errorf("%s: create = %d %s, want 422 %q", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
	rig.db.mu.Lock()
	n := len(rig.db.convs)
	rig.db.mu.Unlock()
	if n != 0 {
		t.Errorf("%d sessions stored, want none", n)
	}
}

// TestCreateWithADefaultNoLongerAllowed: a default the project may no
// longer use is refused, saying it is the default, and the cause is the
// one a named provider and model would get.
func TestCreateWithADefaultNoLongerAllowed(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	pid := rig.mustProviderID(t)
	const gone = "the project's default provider and model are no longer allowed: "
	for _, tc := range []struct {
		name     string
		model    string
		restrict []sqlc.ProjectProvider
		fields   map[string]string
		want     string
	}{
		// The provider's own allowed_models no longer has it.
		{name: "model off the provider", model: "claude-retired", fields: map[string]string{},
			want: gone + `model not allowed for the provider: "claude-retired" on "Claude"`},
		// allowed_providers no longer lists the provider: the no-oracle
		// answer, as for a provider named outright.
		{name: "provider off the project", model: "claude-test", restrict: []sqlc.ProjectProvider{}, fields: map[string]string{},
			want: gone + "no such provider"},
		// The project narrows the provider's models past the default.
		{name: "model off the project", model: "claude-other", restrict: []sqlc.ProjectProvider{{ProviderID: pid, Models: []byte(`["claude-test"]`)}}, fields: map[string]string{},
			want: gone + "the project may not use model claude-other on this provider"},
		// Model alone, on the default provider: says the provider is the
		// default, and that the model (the caller's) is not allowed.
		{name: "caller's model on the default provider", model: "claude-test", fields: map[string]string{"model": "nope"},
			want: `using the project's default provider: model not allowed for the provider: "nope" on "Claude"`},
		{name: "default provider off the project, caller's model", model: "claude-test", restrict: []sqlc.ProjectProvider{}, fields: map[string]string{"model": "claude-test"},
			want: "using the project's default provider: no such provider"},
	} {
		rig.setDefault(t, rig.provider, tc.model)
		rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
			p.RestrictProviders = tc.restrict != nil
			*rows = nil
			for _, r := range tc.restrict {
				r.ProjectID = p.ID
				*rows = append(*rows, r)
			}
		})
		rec := rig.do(t, http.MethodPost, path, createJSON(tc.fields))
		if rec.Code != http.StatusUnprocessableEntity || problemDetail(t, rec.Body.Bytes()) != tc.want {
			t.Errorf("%s: create = %d %s, want 422 %q", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
	// A named provider and model are not prefixed.
	rec := rig.do(t, http.MethodPost, path, createJSON(map[string]string{"provider_id": "Nope", "model": "m"}))
	if got := problemDetail(t, rec.Body.Bytes()); rec.Code != http.StatusUnprocessableEntity || got != "no such provider" {
		t.Errorf("named unknown provider = %d %q, want 422 \"no such provider\"", rec.Code, got)
	}
}

// TestChoiceExplainKeepsServerErrors: explain prefixes only a refused
// provider or model, never a server error or a client error about how the
// server or provider is set up.
func TestChoiceExplainKeepsServerErrors(t *testing.T) {
	t.Parallel()
	c := sessionChoice{defaultProvider: true, defaultModel: true}
	for _, err := range []error{
		huma.Error500InternalServerError("conversations failed; try again"),
		labEnvError(fmt.Errorf("%w: %q", ErrLabNoCredential, "Claude")),
		labEnvError(fmt.Errorf("%w: %q", ErrLabNoBaseURL, "Claude")),
		huma.Error422UnprocessableEntity("harness x is not set up on this server"),
	} {
		want := err.Error()
		if got := c.explain(err).Error(); got != want {
			t.Errorf("explain(%q) = %q, want it unchanged", want, got)
		}
	}
	model := labEnvError(fmt.Errorf("%w: %q on %q", ErrLabModelNotAllowed, "m", "Claude"))
	if got := c.explain(model).Error(); got != "the project's default provider and model are no longer allowed: "+`model not allowed for the provider: "m" on "Claude"` {
		t.Errorf("explain(model not allowed) = %q", got)
	}
}

// listChoices reads the rig project's providers list as the user.
func (rig *convAPIRig) listChoices(t *testing.T) ListProjectProvidersOutput {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list providers = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectProvidersOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

func choiceSummary(cs []ProjectProviderChoice) string {
	var parts []string
	for _, c := range cs {
		parts = append(parts, c.Name+"="+strings.Join(c.Models, ","))
	}
	return strings.Join(parts, " ")
}

// TestListProjectProviders: the effective providers and models for an
// unrestricted and a restricted project, the default marked only while it
// is allowed, and nothing but id, name and models served.
func TestListProjectProviders(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	pid := rig.mustProviderID(t)
	openID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	closedID, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	rig.db.choices = []sqlc.ListProviderChoicesRow{
		{ID: pid, Name: "Claude", Kind: "anthropic_api_key", AllowedModels: []byte(`["claude-test","claude-other"]`)},
		{ID: closedID, Name: "Corrupt", AllowedModels: []byte(`{"not":"a list"}`)},
		{ID: openID, Name: "Open", Kind: "ollama"},
	}
	rig.db.mu.Unlock()

	// Unrestricted: every provider with a usable model. Open limits no
	// model and this rig lists no upstream, so its list is empty (nothing
	// can be used on it now); Corrupt allows none and is left out.
	out := rig.listChoices(t)
	if got, want := choiceSummary(out.Body.Providers), "Claude=claude-test,claude-other Open="; got != want {
		t.Errorf("unrestricted = %s, want %s", got, want)
	}
	if out.Body.Default != nil {
		t.Errorf("default with none set = %+v, want null", out.Body.Default)
	}
	raw := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "").Body.String()
	for _, leak := range []string{"base_url", "api.anthropic.com", "credential", "kind", "concurrency"} {
		if strings.Contains(raw, leak) {
			t.Errorf("providers list holds %q: %s", leak, raw)
		}
	}
	if !strings.Contains(raw, `"default":null`) || strings.Contains(raw, `"models":null`) || !strings.Contains(raw, `"name":"Open","accepts_temperature":true,"anthropic":false,"tier":"install","models":[]`) {
		t.Errorf("providers list %s: want default null, Open with models [], and no models null", raw)
	}

	// Whether a provider takes a temperature is served, its kind is not (IMM-2403).
	if !strings.Contains(raw, `"name":"Claude","accepts_temperature":false,"anthropic":true`) {
		t.Errorf("providers list %s: want Claude with accepts_temperature false and anthropic true (IMM-2968)", raw)
	}

	rig.setDefault(t, rig.provider, "claude-other")
	out = rig.listChoices(t)
	if d := out.Body.Default; d == nil || d.ProviderID != rig.provider || d.Model != "claude-other" {
		t.Errorf("default = %+v, want %s claude-other", d, rig.provider)
	}

	// Restricted: Claude narrowed to one of its models plus one it does
	// not allow, Open with every model, Corrupt listed but allowing none.
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		p.RestrictProviders = true
		*rows = []sqlc.ProjectProvider{
			{ProjectID: p.ID, ProviderID: pid, Models: []byte(`["claude-test","unknown-model"]`)},
			{ProjectID: p.ID, ProviderID: openID, Models: []byte(`["o1"]`)},
			{ProjectID: p.ID, ProviderID: closedID},
		}
	})
	out = rig.listChoices(t)
	if got, want := choiceSummary(out.Body.Providers), "Claude=claude-test Open=o1"; got != want {
		t.Errorf("restricted = %s, want %s", got, want)
	}
	if out.Body.Default != nil {
		t.Errorf("default narrowed off the project = %+v, want null", out.Body.Default)
	}

	// The default's provider off the project: still null, and Claude gone.
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		*rows = []sqlc.ProjectProvider{{ProjectID: p.ID, ProviderID: openID}}
	})
	out = rig.listChoices(t)
	if got, want := choiceSummary(out.Body.Providers), "Open="; got != want || out.Body.Default != nil {
		t.Errorf("restricted to Open = %s default %+v, want %s and null", got, out.Body.Default, want)
	}
	// Open as the default: it limits no model, so its upstream list
	// decides, and this rig lists none, so the default is not usable now
	// (TestListProjectProvidersDefaultOnAnOpenProvider covers a listed one).
	rig.setDefault(t, uuidString(openID), "anything")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("default on a provider whose models cannot be listed = %+v, want null", d)
	}
	// A provider with no model (a row the CHECK refuses) is not a default.
	rig.setDefault(t, uuidString(openID), "")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("default provider with no model = %+v, want null", d)
	}
	// A deleted default provider (no id) is not marked.
	rig.setDefault(t, "", "anything")
	if d := rig.listChoices(t).Body.Default; d != nil {
		t.Errorf("default with its provider deleted = %+v, want null", d)
	}

	// Open narrowed by the project to o9: listed with just that. Listed
	// providers the project may use no model of (an entry that does not
	// decode, a model the provider does not allow) are left out entirely,
	// so an empty list never means none.
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		*rows = []sqlc.ProjectProvider{{ProjectID: p.ID, ProviderID: openID, Models: []byte(`["o9"]`)}}
	})
	if got := choiceSummary(rig.listChoices(t).Body.Providers); got != "Open=o9" {
		t.Errorf("Open narrowed to o9 = %q, want Open=o9", got)
	}
	rig.editProject(t, func(p *sqlc.Project, rows *[]sqlc.ProjectProvider) {
		*rows = []sqlc.ProjectProvider{{ProjectID: p.ID, ProviderID: openID, Models: []byte(`"bad"`)}, {ProjectID: p.ID, ProviderID: pid, Models: []byte(`["nope"]`)}}
	})
	if raw := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "").Body.String(); !strings.Contains(raw, `"providers":[]`) {
		t.Errorf("listed providers with no usable model = %s, want them left out", raw)
	}

	// Restricted to none: an empty list, not null.
	rig.editProject(t, func(_ *sqlc.Project, rows *[]sqlc.ProjectProvider) { *rows = nil })
	if raw := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), "").Body.String(); !strings.Contains(raw, `"providers":[]`) {
		t.Errorf("restricted to none = %s, want providers []", raw)
	}

	for _, fail := range []func(){
		func() { rig.db.failChoices = true },
		func() { rig.db.failChoices, rig.db.failProjectProviders = false, true },
	} {
		rig.db.mu.Lock()
		fail()
		rig.db.mu.Unlock()
		if rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), ""); rec.Code != http.StatusInternalServerError {
			t.Errorf("list with a store down = %d %s, want 500", rec.Code, rec.Body)
		}
	}
}

// TestProjectTokenListsItsProjectProviders: a project token lists its own
// project's providers, by id or slug, and is refused on another project's
// exactly as on one that does not exist.
func TestProjectTokenListsItsProjectProviders(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "lister")
	for _, ref := range []string{rig.project, "p0"} {
		rec := rig.doBearer(t, auth, false, http.MethodGet, convPath(ProjectProvidersPath, ref, ""), "")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"name":"Claude"`) {
			t.Errorf("token lists its own project's providers via %q = %d %s, want 200 with Claude", ref, rec.Code, rec.Body)
		}
	}
	other := rig.doBearer(t, auth, false, http.MethodGet, convPath(ProjectProvidersPath, rig.other, ""), "")
	missing := rig.doBearer(t, auth, false, http.MethodGet, convPath(ProjectProvidersPath, "11111111-1111-4111-8111-111111111111", ""), "")
	if other.Code != http.StatusForbidden || other.Body.String() != missing.Body.String() {
		t.Errorf("token on another project = %d %s, want the 403 a missing project gets: %d %s", other.Code, other.Body, missing.Code, missing.Body)
	}
	// A user without AgentConversations: Create in the project is refused.
	rig.authz.set(grantsIn(rig.project, convRead))
	if rec := rig.do(t, http.MethodGet, convPath(ProjectProvidersPath, rig.project, ""), ""); rec.Code != http.StatusForbidden {
		t.Errorf("user without create = %d %s, want 403", rec.Code, rec.Body)
	}
}

// TestProjectChoicesAgreeWithTheGate: a model is listed for a provider
// exactly when db.ProjectModelAllowed lets the project use it, over every
// combination of provider list and project entry here.
func TestProjectChoicesAgreeWithTheGate(t *testing.T) {
	t.Parallel()
	ids := make([]pgtype.UUID, 2)
	for i := range ids {
		u, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = u
	}
	ownLists := [][]byte{nil, []byte(`[]`), []byte(`["a","b"]`), []byte(`["b"]`), []byte(`[""]`), []byte(`"bad"`)}
	entries := []*[]byte{nil, ptr([]byte(nil)), ptr([]byte(`["a"]`)), ptr([]byte(`["a","c"]`)), ptr([]byte(`[]`)), ptr([]byte(`["c"]`)), ptr([]byte(`7`))}
	candidates := []string{"a", "b", "c", "", "zz"}
	cases := 0
	for _, own := range ownLists {
		for _, restrict := range []bool{false, true} {
			for _, entry := range entries {
				project := sqlc.Project{ID: ids[1], RestrictProviders: restrict}
				var rows []sqlc.ProjectProvider
				if entry != nil {
					rows = append(rows, sqlc.ProjectProvider{ProjectID: ids[1], ProviderID: ids[0], Models: *entry})
				}
				access := db.ProjectAccessFromRows(project, rows)
				provider := sqlc.Provider{ID: ids[0], Name: "P", AllowedModels: own}
				choices := projectChoices(access, []sqlc.ListProviderChoicesRow{{ID: ids[0], Name: "P", AllowedModels: own}})
				for _, m := range candidates {
					cases++
					// An open provider has no stored list (its upstream's
					// decides, checkListedModel), so open must mean the
					// stored gate allows every model.
					listed := len(choices) == 1 && (choices[0].open && m != "" || slices.Contains(choices[0].models, m))
					if want := db.ProjectModelAllowed(access, provider, m); listed != want {
						t.Errorf("own %s restrict %v entry %s model %q: listed %v, gate %v", own, restrict, fmtEntry(entry), m, listed, want)
					}
				}
				// A provider that is not open always lists at least one
				// model, so an empty list means open and nothing else.
				if len(choices) == 1 && (choices[0].open == (len(choices[0].models) > 0)) {
					t.Errorf("own %s restrict %v entry %s: open %v with models %v", own, restrict, fmtEntry(entry), choices[0].open, choices[0].models)
				}
			}
		}
	}
	if cases != len(ownLists)*2*len(entries)*len(candidates) {
		t.Fatalf("checked %d cases", cases)
	}
}

func ptr[T any](v T) *T { return &v }

func fmtEntry(e *[]byte) string {
	if e == nil {
		return "unlisted"
	}
	if *e == nil {
		return "null"
	}
	return string(*e)
}

// TestDefaultUsable: a provider that does not exist and one outside the
// project's allowed_providers get the same answer; a model is checked only
// on a provider the project may use.
func TestDefaultUsable(t *testing.T) {
	t.Parallel()
	provider, all, none, onlyA := defaultFixture(t)
	missing := detail(defaultUsable(all, nil, "a"))
	if missing != "default.provider_id names no provider this project may use" {
		t.Errorf("missing provider = %q", missing)
	}
	for _, tc := range []struct {
		name     string
		access   db.ProjectAccess
		provider *sqlc.Provider
		model    string
		want     string
	}{
		{"unlisted", none, provider, "a", missing},
		{"unlisted and model refused", none, provider, "zz", missing},
		{"model off the project", onlyA, provider, "b", "default.model b is not allowed on that provider for this project"},
		{"model off the provider", all, provider, "c", "default.model c is not allowed on that provider for this project"},
		{"allowed, every provider", all, provider, "b", ""},
		{"allowed, listed", onlyA, provider, "a", ""},
	} {
		if got := detail(defaultUsable(tc.access, tc.provider, tc.model)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// TestDefaultStranded: a change of access is refused only when the
// default was usable before it and is not after it.
func TestDefaultStranded(t *testing.T) {
	t.Parallel()
	provider, all, none, onlyA := defaultFixture(t)
	left := errDefaultLeftOut().Error()
	for _, tc := range []struct {
		name          string
		before, after db.ProjectAccess
		provider      *sqlc.Provider
		model         string
		want          string
	}{
		{"narrowed off the project", all, none, provider, "a", left},
		{"narrowed past the model", all, onlyA, provider, "b", left},
		{"kept", onlyA, all, provider, "a", ""},
		{"widened", onlyA, all, provider, "b", ""},
		{"already off the provider, narrowed", all, none, provider, "c", ""},
		{"already off the project, unchanged", none, none, provider, "a", ""},
		{"provider missing", all, none, nil, "a", ""},
	} {
		if got := detail(defaultStranded(tc.before, tc.after, tc.provider, tc.model)); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// defaultFixture is a provider allowing a and b, and access to every
// provider, to none, and to that provider with model a only.
func defaultFixture(t *testing.T) (*sqlc.Provider, db.ProjectAccess, db.ProjectAccess, db.ProjectAccess) {
	t.Helper()
	pid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	provider := &sqlc.Provider{ID: pid, AllowedModels: []byte(`["a","b"]`)}
	onlyA := db.ProjectAccess{Providers: []db.ProjectProviderAccess{{ProviderID: uuidString(pid), Models: []string{"a"}}}}
	return provider, db.ProjectAccess{AllProviders: true}, db.ProjectAccess{}, onlyA
}

func detail(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// TestUsableDefaultNeedsAModel: a provider id with no model (a state the
// migration's CHECK refuses) is no default; a model is one only when the
// provider's list names it, and an empty list (an upstream that could not
// be listed) names none.
func TestUsableDefaultNeedsAModel(t *testing.T) {
	t.Parallel()
	pid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	listed := []ProjectProviderChoice{{ID: uuidString(pid), Name: "P", Models: []string{"m"}}}
	empty := []ProjectProviderChoice{{ID: uuidString(pid), Name: "P", Models: []string{}}}
	project := sqlc.Project{DefaultProviderID: pid}
	if got := usableDefault(project, listed); got != nil {
		t.Errorf("no model = %+v, want nil", got)
	}
	project.DefaultModel = pgtype.Text{String: "m", Valid: true}
	if got := usableDefault(project, listed); got == nil || got.Model != "m" || got.ProviderID != uuidString(pid) {
		t.Errorf("listed model m = %+v, want it", got)
	}
	if got := usableDefault(project, empty); got != nil {
		t.Errorf("model m on an empty list = %+v, want nil", got)
	}
}

// TestProjectFromRowsDefault: the stored default is shown, a deleted
// provider as a null provider_id beside its model, and no default as null.
func TestProjectFromRowsDefault(t *testing.T) {
	t.Parallel()
	pid, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		row   sqlc.Project
		wantJ string
	}{
		{"none", sqlc.Project{}, `null`},
		{"set", sqlc.Project{DefaultProviderID: pid, DefaultModel: pgtype.Text{String: "m", Valid: true}}, fmt.Sprintf(`{"provider_id":%q,"model":"m"}`, uuidString(pid))},
		{"provider deleted", sqlc.Project{DefaultModel: pgtype.Text{String: "m", Valid: true}}, `{"provider_id":null,"model":"m"}`},
	} {
		b, err := json.Marshal(projectFromRows(tc.row, nil).Default)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != tc.wantJ {
			t.Errorf("%s: default = %s, want %s", tc.name, b, tc.wantJ)
		}
	}
}

// TestSessionProviderOfAnotherOrganization (IMM-2239): a project's
// session can name only providers of the project's own organization.
// A provider of another organization, named by id or by name, is 422 "no
// such provider", the answer for one that does not exist, and the project's
// provider choices list none of them.
func TestSessionProviderOfAnotherOrganization(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	path := convPath(ConversationsPath, rig.project, "")
	orgA, orgB := mustUUID(t, "a0000000-0000-4000-8000-0000000000a0"), mustUUID(t, "b0000000-0000-4000-8000-0000000000b0")
	rig.db.providerOrg = orgA
	rig.editProject(t, func(p *sqlc.Project, _ *[]sqlc.ProjectProvider) { p.OrganizationID = orgA })
	if rec := rig.do(t, http.MethodPost, path, `{"message":"go","provider_id":"Claude","model":"claude-test"}`); rec.Code != http.StatusCreated {
		t.Fatalf("a provider of the project's organization, by name = %d %s, want 201", rec.Code, rec.Body)
	}
	if got := rig.listChoices(t); len(got.Body.Providers) != 1 {
		t.Errorf("choices in the provider's organization = %d, want 1", len(got.Body.Providers))
	}

	rig.editProject(t, func(p *sqlc.Project, _ *[]sqlc.ProjectProvider) { p.OrganizationID = orgB })
	for name, ref := range map[string]string{"by name": "Claude", "by id": rig.provider} {
		rec := rig.do(t, http.MethodPost, path, `{"message":"go","provider_id":"`+ref+`","model":"claude-test"}`)
		if got := problemDetail(t, rec.Body.Bytes()); rec.Code != http.StatusUnprocessableEntity || got != "no such provider" {
			t.Errorf("another organization's provider %s = %d %q, want 422 \"no such provider\"", name, rec.Code, got)
		}
	}
	if got := rig.listChoices(t); len(got.Body.Providers) != 0 {
		t.Errorf("choices for a project of another organization = %d providers, want none", len(got.Body.Providers))
	}
}
