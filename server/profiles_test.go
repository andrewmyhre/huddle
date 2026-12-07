package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/skills"
)

// The profiles API (IMM-2891) over an in-memory store. The SQL itself (the
// realm predicates, the resolution, the trigger) is db/profiles_test.go's,
// which runs only where HUDDLE_TEST_DATABASE_URL is set.

type memProfileStore struct {
	mu        sync.Mutex
	projects  map[pgtype.UUID]sqlc.Project
	orgs      map[pgtype.UUID]bool
	providers map[pgtype.UUID]sqlc.Provider
	access    map[pgtype.UUID][]sqlc.ProjectProvider
	rows      []sqlc.Profile
	off       map[[2]pgtype.UUID]bool
	audit     []string // "<table> <kind> <action> <subject> <actor>"
}

func (m *memProfileStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	p, ok := m.projects[id]
	if !ok {
		return sqlc.Project{}, pgx.ErrNoRows
	}
	return p, nil
}
func (m *memProfileStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}
func (m *memProfileStore) ListProvidersOfProject(_ context.Context, id pgtype.UUID) ([]sqlc.ProjectProvider, error) {
	return m.access[id], nil
}
func (m *memProfileStore) GetProviderForProject(_ context.Context, a sqlc.GetProviderForProjectParams) (sqlc.Provider, error) {
	p, ok := m.providers[a.ID]
	if !ok || !(p.OrganizationID == a.OrganizationID || uuidString(p.OrganizationID) == db.InstallOrganizationID) {
		return sqlc.Provider{}, pgx.ErrNoRows
	}
	return p, nil
}

func inProfileRealm(p sqlc.Profile, project, org pgtype.UUID) bool {
	return p.ProjectID == project && p.OrganizationID == org
}

func (m *memProfileStore) List(_ context.Context, project, org pgtype.UUID) ([]sqlc.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.Profile
	for _, p := range m.rows {
		if inProfileRealm(p, project, org) {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
func (m *memProfileStore) Get(_ context.Context, project, org, id pgtype.UUID) (sqlc.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, p := range m.rows {
		if p.ID == id && inProfileRealm(p, project, org) {
			return p, nil
		}
	}
	return sqlc.Profile{}, errProfileNotFound
}

type memProfileAudit struct{ m *memProfileStore }

func (a memProfileAudit) InsertProjectAuditEvent(_ context.Context, p sqlc.InsertProjectAuditEventParams) error {
	a.m.audit = append(a.m.audit, "project "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor)
	return nil
}
func (a memProfileAudit) InsertOrganizationAuditEvent(_ context.Context, p sqlc.InsertOrganizationAuditEventParams) error {
	a.m.audit = append(a.m.audit, "organization "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor)
	return nil
}
func (a memProfileAudit) InsertInstanceAuditEvent(_ context.Context, p sqlc.InsertInstanceAuditEventParams) error {
	a.m.audit = append(a.m.audit, "instance "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor)
	return nil
}

var _ skills.AuditTx = memProfileAudit{}

func (m *memProfileStore) taken(project, org pgtype.UUID, name string, except pgtype.UUID) bool {
	for _, p := range m.rows {
		if inProfileRealm(p, project, org) && p.Name == name && p.ID != except {
			return true
		}
	}
	return false
}

func (m *memProfileStore) Create(ctx context.Context, a sqlc.InsertProfileParams, after profileAuditFunc) (sqlc.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.taken(a.ProjectID, a.OrganizationID, a.Name, pgtype.UUID{}) {
		return sqlc.Profile{}, errProfileNameTaken
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	p := sqlc.Profile{ID: a.ID, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID, Name: a.Name, Description: a.Description,
		ProviderID: a.ProviderID, Model: a.Model, AllowedTools: a.AllowedTools, SystemPrompt: a.SystemPrompt,
		MemoryLimit: a.MemoryLimit, MemoryRequest: a.MemoryRequest, CpuLimit: a.CpuLimit,
		CreatedBy: a.CreatedBy, UpdatedBy: a.CreatedBy, CreatedAt: now, UpdatedAt: now}
	if err := after(ctx, memProfileAudit{m}, p, sqlc.Profile{}); err != nil {
		return sqlc.Profile{}, err
	}
	m.rows = append(m.rows, p)
	return p, nil
}

func (m *memProfileStore) Update(ctx context.Context, a sqlc.UpdateProfileInRealmParams, after profileAuditFunc) (sqlc.Profile, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, p := range m.rows {
		if p.ID != a.ID || !inProfileRealm(p, a.ProjectID, a.OrganizationID) {
			continue
		}
		if m.taken(a.ProjectID, a.OrganizationID, a.Name, a.ID) {
			return sqlc.Profile{}, errProfileNameTaken
		}
		prev := p
		p.Name, p.Description, p.ProviderID, p.Model, p.AllowedTools, p.SystemPrompt, p.UpdatedBy = a.Name, a.Description, a.ProviderID, a.Model, a.AllowedTools, a.SystemPrompt, a.UpdatedBy
		p.MemoryLimit, p.MemoryRequest, p.CpuLimit = a.MemoryLimit, a.MemoryRequest, a.CpuLimit
		if err := after(ctx, memProfileAudit{m}, p, prev); err != nil {
			return sqlc.Profile{}, err
		}
		m.rows[i] = p
		return p, nil
	}
	return sqlc.Profile{}, errProfileNotFound
}

func (m *memProfileStore) Delete(ctx context.Context, project, org, id pgtype.UUID, after profileAuditFunc) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, p := range m.rows {
		if p.ID == id && inProfileRealm(p, project, org) {
			if err := after(ctx, memProfileAudit{m}, p, p); err != nil {
				return err
			}
			m.rows = append(m.rows[:i:i], m.rows[i+1:]...)
			return nil
		}
	}
	return errProfileNotFound
}

// Effective is the resolution db's ListEffectiveProfiles does in SQL: the
// narrowest tier wins a name, then the project's switch-offs flag the winner.
func (m *memProfileStore) Effective(_ context.Context, project pgtype.UUID) ([]sqlc.ListEffectiveProfilesRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pr, ok := m.projects[project]
	if !ok {
		return nil, nil
	}
	rank := func(p sqlc.Profile) int {
		switch {
		case p.ProjectID.Valid:
			return 0
		case p.OrganizationID.Valid:
			return 1
		}
		return 2
	}
	best := map[string]sqlc.Profile{}
	for _, p := range m.rows {
		if !(p.ProjectID == project || (p.OrganizationID.Valid && p.OrganizationID == pr.OrganizationID) || (!p.ProjectID.Valid && !p.OrganizationID.Valid)) {
			continue
		}
		if b, ok := best[p.Name]; !ok || rank(p) < rank(b) {
			best[p.Name] = p
		}
	}
	var out []sqlc.ListEffectiveProfilesRow
	for _, p := range best {
		out = append(out, sqlc.ListEffectiveProfilesRow{ID: p.ID, Name: p.Name, Description: p.Description, ProviderID: p.ProviderID, Model: p.Model,
			AllowedTools: p.AllowedTools, SystemPrompt: p.SystemPrompt, ProjectID: p.ProjectID, OrganizationID: p.OrganizationID,
			CreatedBy: p.CreatedBy, UpdatedBy: p.UpdatedBy, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
			Tier: [...]string{MCPTierProject, MCPTierOrganization, MCPTierInstall}[rank(p)], SwitchedOff: m.off[[2]pgtype.UUID{project, p.ID}]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (m *memProfileStore) inherited(ctx context.Context, project, profile pgtype.UUID) (sqlc.ListEffectiveProfilesRow, error) {
	eff, _ := m.Effective(ctx, project)
	for _, e := range eff {
		if e.ID == profile && e.Tier != MCPTierProject {
			return e, nil
		}
	}
	return sqlc.ListEffectiveProfilesRow{}, errProfileNotInherited
}

func (m *memProfileStore) SwitchOff(ctx context.Context, project, profile pgtype.UUID, by string) error {
	e, err := m.inherited(ctx, project, profile)
	if err != nil {
		return err
	}
	if !m.off[[2]pgtype.UUID{project, profile}] {
		m.off[[2]pgtype.UUID{project, profile}] = true
		m.audit = append(m.audit, "project profile disable "+e.Name+" "+by)
	}
	return nil
}

func (m *memProfileStore) SwitchOn(ctx context.Context, project, profile pgtype.UUID, by string) error {
	e, err := m.inherited(ctx, project, profile)
	if err != nil {
		return err
	}
	if m.off[[2]pgtype.UUID{project, profile}] {
		delete(m.off, [2]pgtype.UUID{project, profile})
		m.audit = append(m.audit, "project profile enable "+e.Name+" "+by)
	}
	return nil
}

type profileRig struct {
	t      *testing.T
	store  *memProfileStore
	api    *ProfileAPI
	authz  *domainGrants
	h      http.Handler
	orgA   pgtype.UUID
	orgB   pgtype.UUID
	projA  pgtype.UUID // in orgA, every provider
	projB  pgtype.UUID // in orgB
	projR  pgtype.UUID // in orgA, restricted to provR's "ok-model"
	instP  pgtype.UUID // an install provider (allowed_models: m1, m2)
	orgPA  pgtype.UUID // orgA's own provider
	orgPB  pgtype.UUID // orgB's own provider
	provR  pgtype.UUID // = instP, the restricted project's
	instID pgtype.UUID
}

func profPerm(res Resource, v Verb) Permission {
	switch res {
	case ProjectProfiles:
		return InProject(Permission{Resource: res, Verb: v})
	case OrganizationProfiles:
		return InOrganization(Permission{Resource: res, Verb: v})
	}
	return Permission{Resource: res, Verb: v}
}

func newProfileRig(t *testing.T) *profileRig {
	t.Helper()
	rig := &profileRig{t: t, authz: &domainGrants{}, store: &memProfileStore{
		projects: map[pgtype.UUID]sqlc.Project{}, orgs: map[pgtype.UUID]bool{}, providers: map[pgtype.UUID]sqlc.Provider{},
		access: map[pgtype.UUID][]sqlc.ProjectProvider{}, off: map[[2]pgtype.UUID]bool{}}}
	for _, p := range []*pgtype.UUID{&rig.orgA, &rig.orgB, &rig.projA, &rig.projB, &rig.projR, &rig.instP, &rig.orgPA, &rig.orgPB} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		*p = id
	}
	rig.instID = mustUUID(t, db.InstallOrganizationID)
	rig.provR = rig.instP
	s := rig.store
	s.orgs[rig.orgA], s.orgs[rig.orgB] = true, true
	s.projects[rig.projA] = sqlc.Project{ID: rig.projA, OrganizationID: rig.orgA}
	s.projects[rig.projB] = sqlc.Project{ID: rig.projB, OrganizationID: rig.orgB}
	s.projects[rig.projR] = sqlc.Project{ID: rig.projR, OrganizationID: rig.orgA, RestrictProviders: true}
	s.providers[rig.instP] = sqlc.Provider{ID: rig.instP, OrganizationID: rig.instID, AllowedModels: []byte(`["m1","m2"]`)}
	s.providers[rig.orgPA] = sqlc.Provider{ID: rig.orgPA, OrganizationID: rig.orgA}
	s.providers[rig.orgPB] = sqlc.Provider{ID: rig.orgPB, OrganizationID: rig.orgB}
	s.access[rig.projR] = []sqlc.ProjectProvider{{ProjectID: rig.projR, ProviderID: rig.instP, Models: []byte(`["m1"]`)}}
	log := zap.NewNop()
	rig.api = &ProfileAPI{store: s, log: log}
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	a := rig.api
	reg := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	op := func(id, method, path string, p Permission, status int) Operation {
		return Operation{OperationID: id, Method: method, Path: path, Permission: p, DefaultStatus: status}
	}
	pp, op2, ip := ProjectProfiles, OrganizationProfiles, InstallProfiles
	reg(Register(r, op("lp", http.MethodGet, ProjectProfilesPath, profPerm(pp, Read), 0), a.ListProject))
	reg(Register(r, op("cp", http.MethodPost, ProjectProfilesPath, profPerm(pp, Create), http.StatusCreated), a.CreateProject))
	reg(Register(r, op("gp", http.MethodGet, ProjectProfilePath, profPerm(pp, Read), 0), a.GetProject))
	reg(Register(r, op("rp", http.MethodPut, ProjectProfilePath, profPerm(pp, Patch), 0), a.ReplaceProject))
	reg(Register(r, op("xp", http.MethodDelete, ProjectProfilePath, profPerm(pp, Delete), 0), a.DeleteProject))
	reg(Register(r, op("lo", http.MethodGet, OrganizationProfilesPath, profPerm(op2, Read), 0), a.ListOrganization))
	reg(Register(r, op("co", http.MethodPost, OrganizationProfilesPath, profPerm(op2, Create), http.StatusCreated), a.CreateOrganization))
	reg(Register(r, op("go", http.MethodGet, OrganizationProfilePath, profPerm(op2, Read), 0), a.GetOrganization))
	reg(Register(r, op("ro", http.MethodPut, OrganizationProfilePath, profPerm(op2, Patch), 0), a.ReplaceOrganization))
	reg(Register(r, op("xo", http.MethodDelete, OrganizationProfilePath, profPerm(op2, Delete), 0), a.DeleteOrganization))
	reg(Register(r, op("li", http.MethodGet, AdminProfilesPath, profPerm(ip, Read), 0), a.ListInstall))
	reg(Register(r, op("ci", http.MethodPost, AdminProfilesPath, profPerm(ip, Create), http.StatusCreated), a.CreateInstall))
	reg(Register(r, op("gi", http.MethodGet, AdminProfilePath, profPerm(ip, Read), 0), a.GetInstall))
	reg(Register(r, op("ri", http.MethodPut, AdminProfilePath, profPerm(ip, Patch), 0), a.ReplaceInstall))
	reg(Register(r, op("xi", http.MethodDelete, AdminProfilePath, profPerm(ip, Delete), 0), a.DeleteInstall))
	reg(Register(r, op("le", http.MethodGet, ProjectEffectiveProfilesPath, profPerm(pp, Read), 0), a.ListEffective))
	reg(Register(r, op("po", http.MethodPut, ProjectProfileOverridePath, profPerm(pp, Patch), 0), a.PutOverride))
	reg(Register(r, op("do", http.MethodDelete, ProjectProfileOverridePath, profPerm(pp, Patch), 0), a.DeleteOverride))
	rig.grantAll()
	rig.h = mustBuild(t, r, log)
	return rig
}

func allProfilePerms() []Permission {
	var out []Permission
	for _, v := range []Verb{Read, Create, Patch, Delete} {
		out = append(out, Permission{Resource: ProjectProfiles, Verb: v}, Permission{Resource: OrganizationProfiles, Verb: v}, Permission{Resource: InstallProfiles, Verb: v})
	}
	return out
}

func (rig *profileRig) grants(proj, org pgtype.UUID, perms ...Permission) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		pr, o := "", ""
		switch {
		case strings.HasPrefix(string(p.Resource), "Project"):
			pr = uuidString(proj)
		case strings.HasPrefix(string(p.Resource), "Organization"):
			o = organizationDomainOf(uuidString(org))
		}
		out[pr+"|"+o+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	return out
}

func (rig *profileRig) grantAll() {
	rig.authz.setScoped(rig.grants(rig.projA, rig.orgA, allProfilePerms()...))
}

func (rig *profileRig) send(method, path string, body any) *httptest.ResponseRecorder {
	var rd *bytes.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			rig.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *profileRig) want(rec *httptest.ResponseRecorder, code int) {
	rig.t.Helper()
	if rec.Code != code {
		rig.t.Fatalf("status %d, want %d: %s", rec.Code, code, rec.Body)
	}
}

func decodeProfile(t *testing.T, body string) Profile {
	t.Helper()
	var out struct {
		Profile Profile `json:"profile"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out.Profile
}

func (rig *profileRig) projectPath(p pgtype.UUID) string {
	return "/api/v1/projects/" + uuidString(p) + "/profiles"
}

type profileTierRoute struct{ name, tier, list string }

func (rig *profileRig) tiers() []profileTierRoute {
	return []profileTierRoute{
		{"project", MCPTierProject, rig.projectPath(rig.projA)},
		{"organization", MCPTierOrganization, "/api/v1/orgs/" + uuidString(rig.orgA) + "/profiles"},
		{"install", MCPTierInstall, AdminProfilesPath},
	}
}

func sp(s string) *string { return &s }

func TestProfilesCRUDAtEveryTier(t *testing.T) {
	for _, tc := range []string{"project", "organization", "install"} {
		t.Run(tc, func(t *testing.T) {
			rig := newProfileRig(t)
			var tr profileTierRoute
			for _, x := range rig.tiers() {
				if x.name == tc {
					tr = x
				}
			}
			body := map[string]any{"name": "coder", "description": "writes code", "provider_id": uuidString(rig.instP), "model": " m1 ",
				"allowed_tools": []string{"Read", "Edit"}, "system_prompt": "be brief"}
			rec := rig.send(http.MethodPost, tr.list, body)
			rig.want(rec, http.StatusCreated)
			p := decodeProfile(t, rec.Body.String())
			if p.Tier != tr.tier || p.Name != "coder" || p.Model == nil || *p.Model != "m1" || p.ProviderID == nil || *p.ProviderID != uuidString(rig.instP) ||
				p.AllowedTools == nil || len(*p.AllowedTools) != 2 || p.SystemPrompt != "be brief" || p.CreatedBy != testSub {
				t.Fatalf("created = %+v", p)
			}
			// A second of the same name in the tier is 409.
			rig.want(rig.send(http.MethodPost, tr.list, body), http.StatusConflict)
			path := tr.list + "/" + p.ID
			rig.want(rig.send(http.MethodGet, path, nil), http.StatusOK)
			var list struct {
				Profiles []Profile `json:"profiles"`
			}
			rec = rig.send(http.MethodGet, tr.list, nil)
			rig.want(rec, http.StatusOK)
			if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Profiles) != 1 {
				t.Fatalf("list = %s (%v)", rec.Body, err)
			}
			// PUT replaces every field: the omitted ones are cleared, and a rename is audited old -> new.
			rec = rig.send(http.MethodPut, path, map[string]any{"name": "builder"})
			rig.want(rec, http.StatusOK)
			p = decodeProfile(t, rec.Body.String())
			if p.Name != "builder" || p.Model != nil || p.ProviderID != nil || p.AllowedTools != nil || p.SystemPrompt != "" {
				t.Errorf("replaced = %+v, want every omitted field cleared", p)
			}
			// An empty tool list is kept distinct from none.
			rec = rig.send(http.MethodPut, path, map[string]any{"name": "builder", "allowed_tools": []string{}})
			rig.want(rec, http.StatusOK)
			if p = decodeProfile(t, rec.Body.String()); p.AllowedTools == nil || len(*p.AllowedTools) != 0 {
				t.Errorf("allowed_tools = %v, want an empty list", p.AllowedTools)
			}
			rig.want(rig.send(http.MethodDelete, path, nil), http.StatusNoContent)
			rig.want(rig.send(http.MethodGet, path, nil), http.StatusNotFound)
			rig.want(rig.send(http.MethodDelete, path, nil), http.StatusNotFound)
			table := map[string][3]string{"project": {"project", "replace", ""}, "organization": {"organization", "set", ""}, "install": {"instance", "patch", ""}}[tc]
			want := []string{
				table[0] + " profile create coder " + testSub,
				table[0] + " profile " + table[1] + " coder -> builder " + testSub,
				table[0] + " profile " + table[1] + " builder " + testSub,
				table[0] + " profile delete builder " + testSub,
			}
			if got := rig.store.audit; strings.Join(got, "|") != strings.Join(want, "|") {
				t.Errorf("audit = %q\nwant %q", got, want)
			}
		})
	}
}

func TestProfileRenameClashIs409(t *testing.T) {
	rig := newProfileRig(t)
	list := rig.tiers()[0].list
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "a"}), http.StatusCreated)
	rec := rig.send(http.MethodPost, list, map[string]any{"name": "b"})
	rig.want(rec, http.StatusCreated)
	b := decodeProfile(t, rec.Body.String())
	rig.want(rig.send(http.MethodPut, list+"/"+b.ID, map[string]any{"name": "a"}), http.StatusConflict)
}

func TestProfileBodyValidation(t *testing.T) {
	rig := newProfileRig(t)
	list := rig.tiers()[0].list
	for name, body := range map[string]map[string]any{
		"bad name":               {"name": "Coder"},
		"model without provider": {"name": "x", "model": "m1"},
		"provider without model": {"name": "x", "provider_id": uuidString(rig.instP)},
		"blank model alone":      {"name": "x", "model": "  "},
		"blank model":            {"name": "x", "provider_id": uuidString(rig.instP), "model": "  "},
		"tool with a pattern":    {"name": "x", "allowed_tools": []string{"Bash(rm)"}},
		"tool nobody may name":   {"name": "x", "allowed_tools": []string{"Agent"}},
		"mcp whole server":       {"name": "x", "allowed_tools": []string{"mcp__srv"}},
		"duplicate tool":         {"name": "x", "allowed_tools": []string{"Read", "Read"}},
		"empty tool":             {"name": "x", "allowed_tools": []string{""}},
	} {
		rec := rig.send(http.MethodPost, list, body)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d %s, want 422", name, rec.Code, rec.Body)
		}
		// The two pairing rules answer with their own message, not the model check's.
		if strings.HasSuffix(name, "without provider") && !strings.Contains(rec.Body.String(), "needs a provider_id") ||
			strings.HasSuffix(name, "without model") && !strings.Contains(rec.Body.String(), "needs a model") {
			t.Errorf("%s: %s, want the pairing message", name, rec.Body)
		}
	}
	// Control: valid tools, built in and an exact MCP tool, pass.
	rig.want(rig.send(http.MethodPost, list, map[string]any{"name": "ok", "allowed_tools": []string{"Read", "Grep", "mcp__srv__tool"}}), http.StatusCreated)
}

// The model must be one the tier may use: the provider's own allowed_models
// everywhere, and a project's allowed_providers for a project profile.
func TestProfileModelAllowance(t *testing.T) {
	rig := newProfileRig(t)
	tiers := rig.tiers()
	restricted := rig.projectPath(rig.projR)
	rig.authz.setScoped(rig.grants(rig.projR, rig.orgA, allProfilePerms()...))
	save := func(list string, prov pgtype.UUID, model string) *httptest.ResponseRecorder {
		return rig.send(http.MethodPost, list, map[string]any{"name": "p" + strings.ReplaceAll(model, "-", ""), "provider_id": uuidString(prov), "model": model})
	}
	type c struct {
		what string
		list string
		prov pgtype.UUID
		mod  string
		code int
		msg  string
	}
	rig.authz.setScoped(func() map[string]bool {
		g := rig.grants(rig.projR, rig.orgA, allProfilePerms()...)
		for k, v := range rig.grants(rig.projA, rig.orgA, allProfilePerms()...) {
			g[k] = v
		}
		return g
	}())
	for _, tc := range []c{
		{"project: provider allows it", tiers[0].list, rig.instP, "m2", 201, ""},
		{"project: provider refuses it", tiers[0].list, rig.instP, "other", 422, "not allowed on that provider for this project"},
		{"project: its own org's provider", tiers[0].list, rig.orgPA, "anything", 201, ""},
		{"project: another org's provider", tiers[0].list, rig.orgPB, "anything", 422, "not a provider this tier may use"},
		{"project: unknown provider", tiers[0].list, mustUUID(t, "00000000-0000-4000-8000-0000000000aa"), "m1", 422, "not a provider this tier may use"},
		{"restricted project: the listed model", restricted, rig.instP, "m1", 201, ""},
		{"restricted project: provider allows, project does not", restricted, rig.instP, "m2", 422, "not allowed on that provider for this project"},
		{"restricted project: a provider it does not list", restricted, rig.orgPA, "x", 422, "not a provider this tier may use"},
		{"organization: provider allows it", tiers[1].list, rig.instP, "m1", 201, ""},
		{"organization: provider refuses it", tiers[1].list, rig.instP, "other", 422, "not allowed on that provider"},
		{"organization: its own provider", tiers[1].list, rig.orgPA, "x", 201, ""},
		{"organization: another org's provider", tiers[1].list, rig.orgPB, "x", 422, "not a provider this tier may use"},
		{"install: install provider", tiers[2].list, rig.instP, "m1", 201, ""},
		{"install: provider refuses it", tiers[2].list, rig.instP, "other", 422, "not allowed on that provider"},
		{"install: an organization's provider", tiers[2].list, rig.orgPA, "x", 422, "not a provider this tier may use"},
	} {
		rec := save(tc.list, tc.prov, tc.mod)
		if rec.Code != tc.code || (tc.msg != "" && !strings.Contains(rec.Body.String(), tc.msg)) {
			t.Errorf("%s: %d %s, want %d %q", tc.what, rec.Code, rec.Body, tc.code, tc.msg)
		}
	}
	// A replace is checked the same way: it cannot slip a refused model in.
	rec := rig.send(http.MethodPost, tiers[0].list, map[string]any{"name": "keep"})
	rig.want(rec, http.StatusCreated)
	id := decodeProfile(t, rec.Body.String()).ID
	if rec := rig.send(http.MethodPut, tiers[0].list+"/"+id, map[string]any{"name": "keep", "provider_id": uuidString(rig.instP), "model": "other"}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("replace with a refused model: %d %s, want 422", rec.Code, rec.Body)
	}
	if got, _ := rig.store.Get(context.Background(), rig.projA, pgtype.UUID{}, mustUUID(t, id)); got.Model.Valid {
		t.Errorf("a refused replace changed the profile: %+v", got)
	}
}

func TestProfileRealmsAreIsolated(t *testing.T) {
	rig := newProfileRig(t)
	tiers := rig.tiers()
	ids := map[string]string{}
	for _, tr := range tiers {
		rec := rig.send(http.MethodPost, tr.list, map[string]any{"name": "iso"})
		rig.want(rec, http.StatusCreated)
		ids[tr.name] = decodeProfile(t, rec.Body.String()).ID
	}
	for _, a := range tiers {
		for _, b := range tiers {
			if a.name == b.name {
				continue
			}
			for _, m := range []string{http.MethodGet, http.MethodDelete} {
				if rec := rig.send(m, b.list+"/"+ids[a.name], nil); rec.Code != http.StatusNotFound {
					t.Errorf("%s of a %s profile through the %s routes: %d, want 404", m, a.name, b.name, rec.Code)
				}
			}
			if rec := rig.send(http.MethodPut, b.list+"/"+ids[a.name], map[string]any{"name": "iso"}); rec.Code != http.StatusNotFound {
				t.Errorf("PUT of a %s profile through the %s routes: %d, want 404", a.name, b.name, rec.Code)
			}
		}
	}
	// Another project's route is 404 when the project does not exist, and the
	// install organization is no organization.
	rig.want(rig.send(http.MethodGet, "/api/v1/projects/"+uuidString(mustUUID(t, "00000000-0000-4000-8000-0000000000bb"))+"/profiles", nil), http.StatusForbidden)
	rig.store.orgs[rig.instID] = true
	if _, err := rig.api.orgRealm(context.Background(), db.InstallOrganizationID); err == nil || !strings.Contains(err.Error(), "no such organization") {
		t.Fatalf("orgRealm(install) = %v, want no such organization", err)
	}
	rig.want(rig.send(http.MethodGet, tiers[0].list+"/not-a-uuid", nil), http.StatusUnprocessableEntity)
}

func TestProfileRoutesNeedTheirPermission(t *testing.T) {
	rig := newProfileRig(t)
	ids := map[string]string{}
	for _, tr := range rig.tiers() {
		rec := rig.send(http.MethodPost, tr.list, map[string]any{"name": "needs-perm"})
		ids[tr.name] = decodeProfile(t, rec.Body.String()).ID
	}
	type route struct {
		method, suffix string
		verb           Verb
		body           any
	}
	routes := []route{
		{http.MethodGet, "", Read, nil}, {http.MethodGet, "/{id}", Read, nil}, {http.MethodPost, "", Create, map[string]any{"name": "other"}},
		{http.MethodPut, "/{id}", Patch, map[string]any{"name": "needs-perm"}}, {http.MethodDelete, "/{id}", Delete, nil},
	}
	res := map[string]Resource{"project": ProjectProfiles, "organization": OrganizationProfiles, "install": InstallProfiles}
	for _, tr := range rig.tiers() {
		for _, rt := range routes {
			var rest []Permission
			for _, p := range allProfilePerms() {
				if !(p.Resource == res[tr.name] && p.Verb == rt.verb) {
					rest = append(rest, p)
				}
			}
			rig.authz.setScoped(rig.grants(rig.projA, rig.orgA, rest...))
			path := tr.list + strings.ReplaceAll(rt.suffix, "{id}", ids[tr.name])
			if rec := rig.send(rt.method, path, rt.body); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s without %s: %d %s, want 403", rt.method, path, rt.verb, rec.Code, rec.Body)
			}
			// Control: with only that verb, the same request is not refused.
			rig.authz.setScoped(rig.grants(rig.projA, rig.orgA, Permission{Resource: res[tr.name], Verb: rt.verb}))
			if rec := rig.send(rt.method, path, rt.body); rec.Code == http.StatusForbidden {
				t.Errorf("%s %s with %s: 403", rt.method, path, rt.verb)
			}
		}
	}
	// Grants for another project and organization do not reach this one.
	rig.authz.setScoped(rig.grants(rig.projB, rig.orgB, allProfilePerms()...))
	for _, tr := range rig.tiers()[:2] {
		rig.want(rig.send(http.MethodGet, tr.list, nil), http.StatusForbidden)
	}
	// A project grant does not open the effective routes' writes without Patch.
	rig.authz.setScoped(rig.grants(rig.projA, rig.orgA, Permission{Resource: ProjectProfiles, Verb: Read}))
	eff := "/api/v1/projects/" + uuidString(rig.projA) + "/effective-profiles"
	rig.want(rig.send(http.MethodGet, eff, nil), http.StatusOK)
	rig.want(rig.send(http.MethodPut, eff+"/"+ids["install"]+"/override", nil), http.StatusForbidden)
	rig.want(rig.send(http.MethodDelete, eff+"/"+ids["install"]+"/override", nil), http.StatusForbidden)
}

func (rig *profileRig) effective(proj pgtype.UUID) map[string]EffectiveProfile {
	rig.t.Helper()
	g := rig.grants(proj, rig.orgA, allProfilePerms()...)
	for k, v := range rig.grants(rig.projA, rig.orgA, allProfilePerms()...) {
		g[k] = v
	}
	rig.authz.setScoped(g)
	rec := rig.send(http.MethodGet, "/api/v1/projects/"+uuidString(proj)+"/effective-profiles", nil)
	rig.want(rec, http.StatusOK)
	var out struct {
		Profiles []EffectiveProfile `json:"profiles"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		rig.t.Fatal(err)
	}
	got := map[string]EffectiveProfile{}
	for _, p := range out.Profiles {
		got[p.Name] = p
	}
	if len(got) != len(out.Profiles) {
		rig.t.Fatalf("a name twice in %s", rec.Body)
	}
	return got
}

func TestEffectiveProfilesResolutionAndSwitchOff(t *testing.T) {
	rig := newProfileRig(t)
	tiers := rig.tiers()
	create := func(list, name, desc string) string {
		rec := rig.send(http.MethodPost, list, map[string]any{"name": name, "description": desc})
		rig.want(rec, http.StatusCreated)
		return decodeProfile(t, rec.Body.String()).ID
	}
	instCoder := create(tiers[2].list, "coder", "install")
	instOnly := create(tiers[2].list, "install-only", "install")
	orgCoder := create(tiers[1].list, "coder", "org")
	projCoder := create(tiers[0].list, "coder", "project")
	orgReviewer := create(tiers[1].list, "reviewer", "org")
	instReviewer := create(tiers[2].list, "reviewer", "install")

	got := rig.effective(rig.projA)
	want := map[string][2]string{"coder": {"project", projCoder}, "reviewer": {"organization", orgReviewer}, "install-only": {"install", instOnly}}
	if len(got) != len(want) {
		t.Fatalf("effective = %+v", got)
	}
	for name, w := range want {
		if g := got[name]; g.Tier != w[0] || g.ID != w[1] || g.SwitchedOff {
			t.Errorf("%s resolves to %s %s (off %v), want %s %s", name, g.Tier, g.ID, g.SwitchedOff, w[0], w[1])
		}
	}
	// Another organization's project sees the install's, never orgA's.
	other := rig.effective(rig.projB)
	if other["reviewer"].ID != instReviewer || other["coder"].ID != instCoder || other["install-only"].ID != instOnly || len(other) != 3 {
		t.Errorf("projB effective = %+v, want only the install's three", other)
	}

	ov := "/api/v1/projects/" + uuidString(rig.projA) + "/effective-profiles/%s/override"
	put := func(id string) *httptest.ResponseRecorder {
		return rig.send(http.MethodPut, strings.Replace(ov, "%s", id, 1), nil)
	}
	del := func(id string) *httptest.ResponseRecorder {
		return rig.send(http.MethodDelete, strings.Replace(ov, "%s", id, 1), nil)
	}

	// Switch off the organization's reviewer: flagged on the winner, and the
	// install's reviewer does not take its place.
	rec := put(orgReviewer)
	rig.want(rec, http.StatusOK)
	var one struct {
		Profile EffectiveProfile `json:"profile"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil || !one.Profile.SwitchedOff || one.Profile.ID != orgReviewer {
		t.Fatalf("switch-off answered %s (%v)", rec.Body, err)
	}
	got = rig.effective(rig.projA)
	if g := got["reviewer"]; g.ID != orgReviewer || !g.SwitchedOff {
		t.Errorf("reviewer = %+v, want the org's, switched off, not the install's", g)
	}
	// Idempotent, and one audit event for the one change.
	rig.want(put(orgReviewer), http.StatusOK)
	// The switch is the project's: projB is unaffected.
	if rig.effective(rig.projB)["reviewer"].SwitchedOff {
		t.Error("projA's switch-off reached projB")
	}
	rig.want(del(orgReviewer), http.StatusOK)
	rig.want(del(orgReviewer), http.StatusOK)
	if got = rig.effective(rig.projA); got["reviewer"].SwitchedOff {
		t.Error("reviewer still switched off after DELETE")
	}
	audit := strings.Join(rig.store.audit, "|")
	if strings.Count(audit, "project profile disable reviewer "+testSub) != 1 || strings.Count(audit, "project profile enable reviewer "+testSub) != 1 {
		t.Errorf("audit = %q, want one disable and one enable", rig.store.audit)
	}
	// 404: the project's own profile, one hidden by a nearer tier, an unknown
	// id, another organization's, and a non-uuid.
	for what, id := range map[string]string{"own": projCoder, "hidden org": orgCoder, "hidden install": instCoder, "unknown": uuidString(mustUUID(t, "00000000-0000-4000-8000-0000000000cc")), "bad": "nope"} {
		for _, f := range []func(string) *httptest.ResponseRecorder{put, del} {
			if rec := f(id); rec.Code != http.StatusNotFound && !(what == "bad" && rec.Code == http.StatusUnprocessableEntity) {
				t.Errorf("override of %s: %d %s, want 404", what, rec.Code, rec.Body)
			}
		}
	}
	// A project that does not exist inherits nothing.
	rig.authz.setScoped(rig.grants(mustUUID(t, "00000000-0000-4000-8000-0000000000dd"), rig.orgA, Permission{Resource: ProjectProfiles, Verb: Patch}))
	if rec := rig.send(http.MethodPut, "/api/v1/projects/00000000-0000-4000-8000-0000000000dd/effective-profiles/"+instOnly+"/override", nil); rec.Code != http.StatusNotFound {
		t.Errorf("override in an unknown project: %d, want 404", rec.Code)
	}
}

// A token never changes a profile, even where a guard would let it through:
// every write and the switch-off refuse it before touching the store.
func TestProfileWritesRefuseATokenCaller(t *testing.T) {
	rig := newProfileRig(t)
	ctx := context.WithValue(context.Background(), tokenKey{}, &Token{})
	a := rig.api
	id := uuidString(mustUUID(t, "00000000-0000-4000-8000-0000000000ee"))
	checks := map[string]func() error{
		"create": func() error {
			_, err := a.CreateInstall(ctx, &SaveInstallProfileInput{Body: ProfileBody{Name: "x"}})
			return err
		},
		"replace": func() error {
			_, err := a.ReplaceInstall(ctx, &ReplaceInstallProfileInput{ProfileID: id, Body: ProfileBody{Name: "x"}})
			return err
		},
		"delete": func() error { _, err := a.DeleteInstall(ctx, &InstallProfileInput{ProfileID: id}); return err },
		"override": func() error {
			_, err := a.PutOverride(ctx, &ProjectProfileInput{ProjectID: uuidString(rig.projA), ProfileID: id})
			return err
		},
	}
	for what, f := range checks {
		if err := f(); err == nil || !strings.Contains(err.Error(), "cannot") {
			t.Errorf("%s as a token = %v, want the refusal", what, err)
		}
	}
	if len(rig.store.rows) != 0 {
		t.Error("a token's create stored a profile")
	}
}
