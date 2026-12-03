package server

import (
	"context"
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

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The tier rule API (IMM-2906) over an in-memory store that mirrors the SQL
// the way memTieredStore does: the SQL itself is db/tier_permission_rules_*
// tests, which run only where HUDDLE_TEST_DATABASE_URL is set.

type memRuleStore struct {
	mu        sync.Mutex
	orgs      map[pgtype.UUID]bool
	projects  map[pgtype.UUID]pgtype.UUID // project -> organization
	servers   []sqlc.ProjectMcpServer
	projRules []sqlc.ProjectPermissionRule
	orgRules  []sqlc.OrgPermissionRule
	instRules []sqlc.InstallPermissionRule
	orgOff    map[[2]pgtype.UUID]bool // project, rule
	instOff   map[[2]pgtype.UUID]bool
	audit     []string
	tick      int
}

func (m *memRuleStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	if _, ok := m.projects[id]; !ok {
		return sqlc.Project{}, pgx.ErrNoRows
	}
	return sqlc.Project{ID: id}, nil
}
func (m *memRuleStore) GetOrganization(_ context.Context, id pgtype.UUID) (sqlc.Organization, error) {
	if !m.orgs[id] {
		return sqlc.Organization{}, pgx.ErrNoRows
	}
	return sqlc.Organization{ID: id}, nil
}
func (m *memRuleStore) ListOrgPermissionRules(_ context.Context, org pgtype.UUID) ([]sqlc.OrgPermissionRule, error) {
	var out []sqlc.OrgPermissionRule
	for _, r := range m.orgRules {
		if r.OrganizationID == org {
			out = append(out, r)
		}
	}
	return out, nil
}
func (m *memRuleStore) ListInstallPermissionRules(context.Context) ([]sqlc.InstallPermissionRule, error) {
	return append([]sqlc.InstallPermissionRule(nil), m.instRules...), nil
}

// ListProjectPermissionRuleView mirrors the query: one row per tool and
// content at the narrowest tier, flagged when the project switched it off.
func (m *memRuleStore) ListProjectPermissionRuleView(_ context.Context, project pgtype.UUID) ([]sqlc.ListProjectPermissionRuleViewRow, error) {
	org, ok := m.projects[project]
	if !ok {
		return nil, nil
	}
	seen := map[string]bool{}
	var out []sqlc.ListProjectPermissionRuleViewRow
	add := func(id pgtype.UUID, tier, tool, content, by string, at pgtype.Timestamptz, off bool) {
		k := tool + "\x00" + content
		if seen[k] {
			return
		}
		seen[k] = true
		out = append(out, sqlc.ListProjectPermissionRuleViewRow{ID: id, Tier: tier, ToolName: tool, RuleContent: content, CreatedBy: by, CreatedAt: at, SwitchedOff: off})
	}
	for _, r := range m.projRules {
		if r.ProjectID == project {
			add(r.ID, MCPTierProject, r.ToolName, r.RuleContent, r.CreatedBy, r.CreatedAt, false)
		}
	}
	for _, r := range m.orgRules {
		if r.OrganizationID == org {
			add(r.ID, MCPTierOrganization, r.ToolName, r.RuleContent, r.CreatedBy, r.CreatedAt, m.orgOff[[2]pgtype.UUID{project, r.ID}])
		}
	}
	for _, r := range m.instRules {
		add(r.ID, MCPTierInstall, r.ToolName, r.RuleContent, r.CreatedBy, r.CreatedAt, m.instOff[[2]pgtype.UUID{project, r.ID}])
	}
	return out, nil
}

func (m *memRuleStore) inTx(_ context.Context, fn func(tierRuleTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memRuleTx{m: m, orgRules: append([]sqlc.OrgPermissionRule(nil), m.orgRules...), instRules: append([]sqlc.InstallPermissionRule(nil), m.instRules...),
		audit: append([]string(nil), m.audit...), orgOff: map[[2]pgtype.UUID]bool{}, instOff: map[[2]pgtype.UUID]bool{}}
	for k, v := range m.orgOff {
		tx.orgOff[k] = v
	}
	for k, v := range m.instOff {
		tx.instOff[k] = v
	}
	if err := fn(tx); err != nil {
		return err
	}
	m.orgRules, m.instRules, m.audit, m.orgOff, m.instOff = tx.orgRules, tx.instRules, tx.audit, tx.orgOff, tx.instOff
	return nil
}

type memRuleTx struct {
	m               *memRuleStore
	orgRules        []sqlc.OrgPermissionRule
	instRules       []sqlc.InstallPermissionRule
	audit           []string
	orgOff, instOff map[[2]pgtype.UUID]bool
}

func (t *memRuleTx) now() pgtype.Timestamptz {
	t.m.tick++
	return pgtype.Timestamptz{Time: time.Unix(1700000000+int64(t.m.tick), 0), Valid: true}
}
func (t *memRuleTx) LockOrganizationForMCPServers(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	if !t.m.orgs[id] {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return id, nil
}
func (t *memRuleTx) LockInstallMCPServers(context.Context) error { return nil }
func (t *memRuleTx) GetMCPServerIDByNameInRealm(_ context.Context, a sqlc.GetMCPServerIDByNameInRealmParams) (pgtype.UUID, error) {
	for _, s := range t.m.servers {
		if s.Name == a.Name && s.ProjectID == a.ProjectID && s.OrganizationID == a.OrganizationID {
			return s.ID, nil
		}
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}
func (t *memRuleTx) AddOrgPermissionRule(_ context.Context, a sqlc.AddOrgPermissionRuleParams) (sqlc.OrgPermissionRule, error) {
	for _, r := range t.orgRules {
		if r.OrganizationID == a.OrganizationID && r.ToolName == a.ToolName && r.RuleContent == a.RuleContent {
			return r, nil
		}
	}
	r := sqlc.OrgPermissionRule{ID: a.ID, OrganizationID: a.OrganizationID, ToolName: a.ToolName, RuleContent: a.RuleContent, CreatedBy: a.CreatedBy, CreatedAt: t.now()}
	t.orgRules = append(t.orgRules, r)
	return r, nil
}
func (t *memRuleTx) GetOrgPermissionRule(_ context.Context, a sqlc.GetOrgPermissionRuleParams) (sqlc.OrgPermissionRule, error) {
	for _, r := range t.orgRules {
		if r.ID == a.ID && r.OrganizationID == a.OrganizationID {
			return r, nil
		}
	}
	return sqlc.OrgPermissionRule{}, pgx.ErrNoRows
}
func (t *memRuleTx) DeleteOrgPermissionRule(_ context.Context, a sqlc.DeleteOrgPermissionRuleParams) (int64, error) {
	for i, r := range t.orgRules {
		if r.ID == a.ID && r.OrganizationID == a.OrganizationID {
			t.orgRules = append(t.orgRules[:i:i], t.orgRules[i+1:]...)
			for k := range t.orgOff {
				if k[1] == a.ID {
					delete(t.orgOff, k)
				}
			}
			return 1, nil
		}
	}
	return 0, nil
}
func (t *memRuleTx) AddInstallPermissionRule(_ context.Context, a sqlc.AddInstallPermissionRuleParams) (sqlc.InstallPermissionRule, error) {
	for _, r := range t.instRules {
		if r.ToolName == a.ToolName && r.RuleContent == a.RuleContent {
			return r, nil
		}
	}
	r := sqlc.InstallPermissionRule{ID: a.ID, ToolName: a.ToolName, RuleContent: a.RuleContent, CreatedBy: a.CreatedBy, CreatedAt: t.now()}
	t.instRules = append(t.instRules, r)
	return r, nil
}
func (t *memRuleTx) GetInstallPermissionRule(_ context.Context, id pgtype.UUID) (sqlc.InstallPermissionRule, error) {
	for _, r := range t.instRules {
		if r.ID == id {
			return r, nil
		}
	}
	return sqlc.InstallPermissionRule{}, pgx.ErrNoRows
}
func (t *memRuleTx) DeleteInstallPermissionRule(_ context.Context, id pgtype.UUID) (int64, error) {
	for i, r := range t.instRules {
		if r.ID == id {
			t.instRules = append(t.instRules[:i:i], t.instRules[i+1:]...)
			return 1, nil
		}
	}
	return 0, nil
}

// put and clear mirror the override queries; a cross-organization switch-off
// is the trigger's refusal.
func (t *memRuleTx) put(set map[[2]pgtype.UUID]bool, p, r pgtype.UUID) (int64, error) {
	k := [2]pgtype.UUID{p, r}
	if set[k] {
		return 0, nil
	}
	set[k] = true
	return 1, nil
}
func (t *memRuleTx) clear(set map[[2]pgtype.UUID]bool, p, r pgtype.UUID) (int64, error) {
	k := [2]pgtype.UUID{p, r}
	if !set[k] {
		return 0, nil
	}
	delete(set, k)
	return 1, nil
}
func (t *memRuleTx) PutOrgPermissionRuleOverride(_ context.Context, a sqlc.PutOrgPermissionRuleOverrideParams) (int64, error) {
	for _, r := range t.orgRules {
		if r.ID == a.RuleID && r.OrganizationID != t.m.projects[a.ProjectID] {
			return 0, pgx.ErrTxClosed // stands for the trigger's check_violation
		}
	}
	return t.put(t.orgOff, a.ProjectID, a.RuleID)
}
func (t *memRuleTx) DeleteOrgPermissionRuleOverride(_ context.Context, a sqlc.DeleteOrgPermissionRuleOverrideParams) (int64, error) {
	return t.clear(t.orgOff, a.ProjectID, a.RuleID)
}
func (t *memRuleTx) PutInstallPermissionRuleOverride(_ context.Context, a sqlc.PutInstallPermissionRuleOverrideParams) (int64, error) {
	return t.put(t.instOff, a.ProjectID, a.RuleID)
}
func (t *memRuleTx) DeleteInstallPermissionRuleOverride(_ context.Context, a sqlc.DeleteInstallPermissionRuleOverrideParams) (int64, error) {
	return t.clear(t.instOff, a.ProjectID, a.RuleID)
}
func (t *memRuleTx) InsertProjectAuditEvent(_ context.Context, p sqlc.InsertProjectAuditEventParams) error {
	t.audit = append(t.audit, "project "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor+" "+uuidString(p.ProjectID))
	return nil
}
func (t *memRuleTx) InsertOrganizationAuditEvent(_ context.Context, p sqlc.InsertOrganizationAuditEventParams) error {
	t.audit = append(t.audit, "organization "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor+" "+uuidString(p.OrganizationID))
	return nil
}
func (t *memRuleTx) InsertInstanceAuditEvent(_ context.Context, p sqlc.InsertInstanceAuditEventParams) error {
	t.audit = append(t.audit, "instance "+p.Kind+" "+p.Action+" "+p.Subject+" "+p.Actor)
	return nil
}

type ruleRig struct {
	t                   *testing.T
	store               *memRuleStore
	api                 *TierPermissionRuleAPI
	authz               *domainGrants
	h                   http.Handler
	orgA, orgB          pgtype.UUID
	projA, projB, projC pgtype.UUID // A and B in orgA, C in orgB
}

var (
	orgRulePerm = func(v Verb) Permission {
		return InOrganization(Permission{Resource: OrganizationPermissionRules, Verb: v})
	}
	instRulePerm = func(v Verb) Permission { return Permission{Resource: InstallPermissionRules, Verb: v} }
	projRulePerm = func(v Verb) Permission { return InProject(Permission{Resource: PermissionRules, Verb: v}) }
)

func newRuleRig(t *testing.T) *ruleRig {
	t.Helper()
	rig := &ruleRig{t: t, authz: &domainGrants{}, store: &memRuleStore{orgs: map[pgtype.UUID]bool{}, projects: map[pgtype.UUID]pgtype.UUID{},
		orgOff: map[[2]pgtype.UUID]bool{}, instOff: map[[2]pgtype.UUID]bool{}}}
	for _, p := range []*pgtype.UUID{&rig.orgA, &rig.orgB, &rig.projA, &rig.projB, &rig.projC} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		*p = id
	}
	rig.store.orgs[rig.orgA], rig.store.orgs[rig.orgB] = true, true
	rig.store.projects[rig.projA], rig.store.projects[rig.projB], rig.store.projects[rig.projC] = rig.orgA, rig.orgA, rig.orgB
	log := zap.NewNop()
	rig.api = &TierPermissionRuleAPI{store: rig.store, log: log}
	rig.grantAll()
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	a := rig.api
	for _, err := range []error{
		Register(r, Operation{OperationID: "lo", Method: http.MethodGet, Path: OrganizationPermissionRulesPath, Permission: orgRulePerm(Read)}, a.ListOrganization),
		Register(r, Operation{OperationID: "co", Method: http.MethodPost, Path: OrganizationPermissionRulesPath, Permission: orgRulePerm(Create), DefaultStatus: http.StatusCreated}, a.CreateOrganization),
		Register(r, Operation{OperationID: "xo", Method: http.MethodDelete, Path: OrganizationPermissionRulePath, Permission: orgRulePerm(Delete)}, a.DeleteOrganization),
		Register(r, Operation{OperationID: "li", Method: http.MethodGet, Path: AdminPermissionRulesPath, Permission: instRulePerm(Read)}, a.ListInstall),
		Register(r, Operation{OperationID: "ci", Method: http.MethodPost, Path: AdminPermissionRulesPath, Permission: instRulePerm(Create), DefaultStatus: http.StatusCreated}, a.CreateInstall),
		Register(r, Operation{OperationID: "xi", Method: http.MethodDelete, Path: AdminPermissionRulePath, Permission: instRulePerm(Delete)}, a.DeleteInstall),
		Register(r, Operation{OperationID: "po", Method: http.MethodPut, Path: ProjectPermissionRuleOverridePath, Permission: projRulePerm(Delete)}, a.PutOverride),
		Register(r, Operation{OperationID: "do", Method: http.MethodDelete, Path: ProjectPermissionRuleOverridePath, Permission: projRulePerm(Delete)}, a.DeleteOverride),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	return rig
}

func (rig *ruleRig) allPerms() []Permission {
	var out []Permission
	for _, v := range []Verb{Read, Create, Delete} {
		out = append(out, Permission{Resource: OrganizationPermissionRules, Verb: v}, Permission{Resource: InstallPermissionRules, Verb: v})
	}
	return append(out, Permission{Resource: PermissionRules, Verb: Delete})
}

func (rig *ruleRig) grants(perms ...Permission) map[string]bool {
	out := map[string]bool{}
	for _, p := range perms {
		pr, o := "", ""
		switch p.Resource {
		case PermissionRules:
			pr = uuidString(rig.projA)
		case OrganizationPermissionRules:
			o = organizationDomainOf(uuidString(rig.orgA))
		}
		out[pr+"|"+o+"|"+string(p.Resource)+"|"+string(p.Verb)] = true
	}
	return out
}

func (rig *ruleRig) grantAll() { rig.authz.setScoped(rig.grants(rig.allPerms()...)) }

func (rig *ruleRig) send(method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *ruleRig) orgPath() string {
	return "/api/v1/orgs/" + uuidString(rig.orgA) + "/permission-rules"
}
func (rig *ruleRig) overridePath(proj, rule pgtype.UUID) string {
	return "/api/v1/projects/" + uuidString(proj) + "/permission-rules/" + uuidString(rule) + "/override"
}

func sortedAudit(a []string) []string {
	out := append([]string(nil), a...)
	sort.Strings(out)
	return out
}
