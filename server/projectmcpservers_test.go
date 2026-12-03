package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/roles"
)

// The project MCP server registry (IMM-2673) over an in-memory store,
// through a router with the permissions cmd/huddle-go registers the routes
// with (cmd/huddle-go/projectmcpservers_test.go pins them). The Postgres
// half (the SQL, the cascade, the CHECKs) is projectmcpservers_db_test.go,
// which runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

var (
	mcpRead   = Permission{Resource: ProjectMCPServers, Verb: Read}
	mcpCreate = Permission{Resource: ProjectMCPServers, Verb: Create}
	mcpPatch  = Permission{Resource: ProjectMCPServers, Verb: Patch}
	mcpDelete = Permission{Resource: ProjectMCPServers, Verb: Delete}
)

// Sentinels stored in the fake OAuth rows: none may reach any answer, log
// line or audit row.
const (
	mcpAccessSentinel  = "ACCESS-TOKEN-SENTINEL-7f3a9c41"
	mcpRefreshSentinel = "REFRESH-TOKEN-SENTINEL-2b8d6e10"
	mcpClientSentinel  = "CLIENT-SECRET-SENTINEL-91c0aa57"
)

type memMCPOAuth struct{ access, refresh, client []byte }

type memMCPStore struct {
	mu       sync.Mutex
	projects map[pgtype.UUID]sqlc.Project
	rows     []sqlc.ProjectMcpServer
	oauth    map[pgtype.UUID]memMCPOAuth
	audit    []sqlc.ProjectAuditEvent
	// rules are the project's always-allow tool names (IMM-2678).
	rules []sqlc.ProjectPermissionRule
	// overrides are the project's override of an inherited server, by server id.
	overrides map[pgtype.UUID]bool
	// selections are the project's tool selections by server id (IMM-2870).
	selections map[pgtype.UUID][]string
	// failAudit makes InsertProjectAuditEvent fail.
	failAudit bool
	// secrets are the names of the project's secrets.
	secrets map[string]bool
	// afterRead, when set, runs once after the next GetProjectMCPServer
	// (the read made outside a write's transaction).
	afterRead func()
}

func (m *memMCPStore) GetProject(_ context.Context, id pgtype.UUID) (sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.projects[id]
	if !ok {
		return p, pgx.ErrNoRows
	}
	return p, nil
}

func (m *memMCPStore) view(r sqlc.ProjectMcpServer) sqlc.ListProjectMCPServersRow {
	o := m.oauth[r.ID]
	return sqlc.ListProjectMCPServersRow{ProjectMcpServer: r, OauthConnected: o.access != nil, ClientSecretSet: o.client != nil}
}

// ListEffectiveProjectMCPServers is the project's effective list over the fake: its
// own servers, then its organization's, then the install tier's, the nearest
// tier winning a name, with the overrides in m.overrides.
func (m *memMCPStore) ListEffectiveProjectMCPServers(_ context.Context, project pgtype.UUID) ([]sqlc.ListEffectiveProjectMCPServersRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	org := m.projects[project].OrganizationID
	best := map[string]sqlc.ListEffectiveProjectMCPServersRow{}
	rank := map[string]int{}
	for _, r := range m.rows {
		var tier string
		var n int
		switch {
		case r.ProjectID == project:
			tier, n = "project", 0
		case r.OrganizationID.Valid && r.OrganizationID == org && !r.ProjectID.Valid:
			tier, n = "organization", 1
		case !r.ProjectID.Valid && !r.OrganizationID.Valid && !r.OwnerUserID.Valid:
			tier, n = "install", 2
		default:
			continue
		}
		if have, ok := rank[r.Name]; ok && have <= n {
			continue
		}
		rank[r.Name] = n
		v := m.view(r)
		row := sqlc.ListEffectiveProjectMCPServersRow{ProjectMcpServer: r, Tier: tier, OauthConnected: v.OauthConnected,
			ClientSecretSet: v.ClientSecretSet, EffectiveEnabled: r.Enabled}
		if ov, ok := m.overrides[r.ID]; ok && tier != "project" {
			row.OverrideEnabled = pgtype.Bool{Bool: ov, Valid: true}
			row.EffectiveEnabled = r.Enabled && ov
		}
		best[r.Name] = row
	}
	var out []sqlc.ListEffectiveProjectMCPServersRow
	for _, r := range best {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ProjectMcpServer.Name < out[j].ProjectMcpServer.Name })
	return out, nil
}

func (m *memMCPStore) GetProjectMCPServer(_ context.Context, arg sqlc.GetProjectMCPServerParams) (sqlc.GetProjectMCPServerRow, error) {
	m.mu.Lock()
	hook := m.afterRead
	m.afterRead = nil
	defer func() {
		m.mu.Unlock()
		if hook != nil {
			hook()
		}
	}()
	for _, r := range m.rows {
		if r.ProjectID == arg.ProjectID && r.ID == arg.ID {
			v := m.view(r)
			return sqlc.GetProjectMCPServerRow{ProjectMcpServer: v.ProjectMcpServer, OauthConnected: v.OauthConnected, ClientSecretSet: v.ClientSecretSet}, nil
		}
	}
	return sqlc.GetProjectMCPServerRow{}, pgx.ErrNoRows
}

func (m *memMCPStore) inTx(_ context.Context, fn func(projectMCPTx) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	tx := &memMCPTx{m: m, rules: append([]sqlc.ProjectPermissionRule(nil), m.rules...), rows: append([]sqlc.ProjectMcpServer(nil), m.rows...), audit: append([]sqlc.ProjectAuditEvent(nil), m.audit...), oauth: map[pgtype.UUID]memMCPOAuth{}}
	for k, v := range m.oauth {
		tx.oauth[k] = v
	}
	if err := fn(tx); err != nil {
		return err
	}
	m.rows, m.audit, m.oauth, m.rules = tx.rows, tx.audit, tx.oauth, tx.rules
	return nil
}

type memMCPTx struct {
	m     *memMCPStore
	rules []sqlc.ProjectPermissionRule
	rows  []sqlc.ProjectMcpServer
	oauth map[pgtype.UUID]memMCPOAuth
	audit []sqlc.ProjectAuditEvent
}

func (t *memMCPTx) LockProjectForSecrets(_ context.Context, id pgtype.UUID) (pgtype.UUID, error) {
	p, ok := t.m.projects[id]
	if !ok {
		return pgtype.UUID{}, pgx.ErrNoRows
	}
	return p.OrganizationID, nil
}

func (t *memMCPTx) GetProjectSecretID(_ context.Context, a sqlc.GetProjectSecretIDParams) (pgtype.UUID, error) {
	if t.m.secrets[a.Name] {
		return pgtype.UUID{Valid: true}, nil
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (t *memMCPTx) HasInheritedMCPServerNamed(_ context.Context, a sqlc.HasInheritedMCPServerNamedParams) (bool, error) {
	org := t.m.projects[a.ProjectID].OrganizationID
	for _, r := range t.rows {
		if r.Name == a.Name && !r.ProjectID.Valid && !r.OwnerUserID.Valid && (!r.OrganizationID.Valid || r.OrganizationID == org) {
			return true, nil
		}
	}
	return false, nil
}

func (t *memMCPTx) LockProjectMCPServer(_ context.Context, arg sqlc.LockProjectMCPServerParams) (sqlc.ProjectMcpServer, error) {
	for _, r := range t.rows {
		if r.ProjectID == arg.ProjectID && r.ID == arg.ID {
			return r, nil
		}
	}
	return sqlc.ProjectMcpServer{}, pgx.ErrNoRows
}

func (t *memMCPTx) GetProjectMCPServerIDByName(_ context.Context, arg sqlc.GetProjectMCPServerIDByNameParams) (pgtype.UUID, error) {
	for _, r := range t.rows {
		if r.ProjectID == arg.ProjectID && r.Name == arg.Name {
			return r.ID, nil
		}
	}
	return pgtype.UUID{}, pgx.ErrNoRows
}

func (t *memMCPTx) InsertProjectMCPServer(_ context.Context, a sqlc.InsertProjectMCPServerParams) (sqlc.ProjectMcpServer, error) {
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	r := sqlc.ProjectMcpServer{ID: a.ID, ProjectID: a.ProjectID, Name: a.Name, Url: a.Url, Transport: a.Transport, AuthKind: a.AuthKind,
		OauthCallback: a.OauthCallback, HeaderName: a.HeaderName, HeaderSecretName: a.HeaderSecretName, Enabled: a.Enabled, Status: a.Status,
		CreatedBy: a.CreatedBy, UpdatedBy: a.CreatedBy, CreatedAt: now, UpdatedAt: now}
	t.rows = append(t.rows, r)
	return r, nil
}

func (t *memMCPTx) UpdateProjectMCPServer(_ context.Context, a sqlc.UpdateProjectMCPServerParams) (int64, error) {
	for i := range t.rows {
		r := &t.rows[i]
		if r.ID == a.ID && r.ProjectID == a.ProjectID {
			r.Url, r.Transport, r.AuthKind, r.HeaderName, r.HeaderSecretName = a.Url, a.Transport, a.AuthKind, a.HeaderName, a.HeaderSecretName
			r.OauthCallback = a.OauthCallback
			r.Enabled, r.Status, r.StatusDetail, r.UpdatedBy = a.Enabled, a.Status, a.StatusDetail, a.UpdatedBy
			r.UpdatedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memMCPTx) DeleteProjectMCPServer(_ context.Context, a sqlc.DeleteProjectMCPServerParams) (int64, error) {
	for i, r := range t.rows {
		if r.ID == a.ID && r.ProjectID == a.ProjectID {
			t.rows = append(t.rows[:i:i], t.rows[i+1:]...)
			delete(t.oauth, a.ID) // the foreign key's cascade
			return 1, nil
		}
	}
	return 0, nil
}

func (t *memMCPTx) DeleteProjectMCPOAuth(_ context.Context, id pgtype.UUID) (int64, error) {
	if _, ok := t.oauth[id]; !ok {
		return 0, nil
	}
	delete(t.oauth, id)
	return 1, nil
}

func (t *memMCPTx) DeleteProjectPermissionRulesByToolPrefix(_ context.Context, a sqlc.DeleteProjectPermissionRulesByToolPrefixParams) (int64, error) {
	var kept []sqlc.ProjectPermissionRule
	var n int64
	for _, r := range t.rules {
		if r.ProjectID == a.ProjectID && strings.HasPrefix(r.ToolName, a.Prefix) {
			n++
			continue
		}
		kept = append(kept, r)
	}
	t.rules = kept
	return n, nil
}

func (t *memMCPTx) UpsertProjectMCPOverride(_ context.Context, a sqlc.UpsertProjectMCPOverrideParams) error {
	if t.m.overrides == nil {
		t.m.overrides = map[pgtype.UUID]bool{}
	}
	t.m.overrides[a.ServerID] = a.Enabled
	return nil
}

func (t *memMCPTx) DeleteProjectMCPOverride(_ context.Context, a sqlc.DeleteProjectMCPOverrideParams) (int64, error) {
	if _, ok := t.m.overrides[a.ServerID]; !ok {
		return 0, nil
	}
	delete(t.m.overrides, a.ServerID)
	return 1, nil
}

func (t *memMCPTx) UpsertProjectMCPToolSelection(_ context.Context, a sqlc.UpsertProjectMCPToolSelectionParams) error {
	if t.m.selections == nil {
		t.m.selections = map[pgtype.UUID][]string{}
	}
	t.m.selections[a.ServerID] = a.Tools
	return nil
}

func (t *memMCPTx) DeleteProjectMCPToolSelection(_ context.Context, a sqlc.DeleteProjectMCPToolSelectionParams) (int64, error) {
	if _, ok := t.m.selections[a.ServerID]; !ok {
		return 0, nil
	}
	delete(t.m.selections, a.ServerID)
	return 1, nil
}

func (m *memMCPStore) ListProjectMCPToolSelections(_ context.Context, project pgtype.UUID) ([]sqlc.ProjectMcpToolSelection, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ProjectMcpToolSelection
	for id, tools := range m.selections {
		out = append(out, sqlc.ProjectMcpToolSelection{ProjectID: project, ServerID: id, Tools: tools})
	}
	return out, nil
}

func (t *memMCPTx) InsertProjectAuditEvent(_ context.Context, a sqlc.InsertProjectAuditEventParams) error {
	if t.m.failAudit {
		return errors.New("audit write failed")
	}
	t.audit = append(t.audit, sqlc.ProjectAuditEvent{ID: a.ID, ProjectID: a.ProjectID, Actor: a.Actor, Kind: a.Kind,
		Action: a.Action, Subject: a.Subject, At: pgtype.Timestamptz{Time: time.Now(), Valid: true}})
	return nil
}

// everything is every byte the store holds apart from the sealed columns.
func (m *memMCPStore) everything() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var b strings.Builder
	for _, r := range m.rows {
		b.WriteString(r.Name + " " + r.Url + " " + r.Status + " " + r.StatusDetail + " " + r.CreatedBy + "\n")
	}
	for _, e := range m.audit {
		b.WriteString(e.Actor + " " + e.Kind + " " + e.Action + " " + e.Subject + "\n")
	}
	return b.String()
}

// mcpPublicHosts is what the rig's resolver knows.
var mcpPublicHosts = map[string][]string{
	"api.example.com":    {"93.184.216.34"},
	"mcp.example.org":    {"93.184.216.35", "2606:2800:220:1:248:1893:25c8:1946"},
	"rebind.example.com": {"10.0.0.5"},
	"mixed.example.com":  {"93.184.216.34", "192.168.77.10"},
	"v6.example.com":     {"fd00::1"},
	"empty.example.com":  {},
	// Spellings of 127.0.0.1 a system resolver may accept: here they answer
	// publicly, so only the name rule can refuse them.
	"2130706433": {"93.184.216.34"}, "0x7f000001": {"93.184.216.34"}, "0177.0.0.1": {"93.184.216.34"},
	"redis": {"93.184.216.34"}, "app.svc": {"93.184.216.34"}, "x.cluster.local": {"93.184.216.34"},
	"printer.local": {"93.184.216.34"}, "metadata.google.internal": {"93.184.216.34"}, "a.localhost": {"93.184.216.34"},
	"nas.lan": {"93.184.216.34"}, "router.home.arpa": {"93.184.216.34"},
}

func mcpResolve(_ context.Context, host string) ([]netip.Addr, error) {
	if !strings.HasSuffix(host, ".") {
		return nil, errors.New("the lookup was not for an absolute name: search domains would apply")
	}
	ips, ok := mcpPublicHosts[strings.TrimSuffix(host, ".")]
	if !ok {
		return nil, errors.New("no such host")
	}
	var out []netip.Addr
	for _, s := range ips {
		out = append(out, netip.MustParseAddr(s))
	}
	return out, nil
}

type mcpRegistryRig struct {
	store    *memMCPStore
	api      *ProjectMCPServerAPI
	authz    *domainGrants
	h        http.Handler
	logs     *lockedLog
	project  string
	other    string
	bodies   []string
	revoked  []pgtype.UUID
	revokeMu sync.Mutex
}

func newMCPRegistryRig(t *testing.T) *mcpRegistryRig {
	t.Helper()
	rig := &mcpRegistryRig{store: &memMCPStore{projects: map[pgtype.UUID]sqlc.Project{}, oauth: map[pgtype.UUID]memMCPOAuth{}, secrets: map[string]bool{"MCP_KEY": true, "K": true}}, authz: &domainGrants{}, logs: &lockedLog{}}
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*string{&rig.project, &rig.other} {
		id, err := newUUID()
		if err != nil {
			t.Fatal(err)
		}
		rig.store.projects[id] = sqlc.Project{ID: id, OrganizationID: org}
		*p = uuidString(id)
	}
	log := zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(rig.logs), zapcore.DebugLevel))
	rig.api = &ProjectMCPServerAPI{store: rig.store, log: log, urls: mcpURLPolicy{resolve: mcpResolve}}
	rig.api.revoker = func(ctx context.Context, _, srv pgtype.UUID, revoke func(context.Context) (bool, error)) (func(), error) {
		drop, err := revoke(ctx)
		if err != nil {
			return nil, err
		}
		if drop {
			rig.revokeMu.Lock()
			rig.revoked = append(rig.revoked, srv)
			rig.revokeMu.Unlock()
		}
		return func() {}, nil
	}
	rig.grant(mcpRead, mcpCreate, mcpPatch, mcpDelete, projectsRead)
	r := NewRouter("t", "0").WithAuth(newMemStore(), rig.authz).WithLog(log)
	for _, err := range []error{
		Register(r, op(http.MethodGet, ProjectMCPServersPath, InProject(mcpRead)), rig.api.List),
		Register(r, Operation{OperationID: "create-mcp", Method: http.MethodPost, Path: ProjectMCPServersPath, Permission: InProject(mcpCreate), DefaultStatus: http.StatusCreated}, rig.api.Create),
		Register(r, op(http.MethodGet, ProjectMCPServerPath, InProject(mcpRead)), rig.api.Get),
		Register(r, op(http.MethodPatch, ProjectMCPServerPath, InProject(mcpPatch)), rig.api.Patch),
		Register(r, op(http.MethodDelete, ProjectMCPServerPath, InProject(mcpDelete)), rig.api.Delete),
		Register(r, op(http.MethodPut, ProjectMCPOverridePath, InProject(mcpPatch)), rig.api.PutOverride),
		Register(r, op(http.MethodDelete, ProjectMCPOverridePath, InProject(mcpPatch)), rig.api.DeleteOverride),
		Register(r, op(http.MethodGet, ProjectMCPToolsPath, InProject(mcpRead)), rig.api.GetTools),
		Register(r, op(http.MethodPut, ProjectMCPToolsPath, InProject(mcpPatch)), rig.api.PutTools),
		Register(r, op(http.MethodGet, ProjectAuditEventsPath, InProject(projectsRead)), (&ProjectSecretAPI{store: &mcpAuditReader{rig.store}, log: log}).AuditEvents),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, log)
	t.Cleanup(func() {
		all := strings.Join(rig.bodies, "\n") + rig.logs.String() + rig.store.everything()
		for _, s := range []string{mcpAccessSentinel, mcpRefreshSentinel, mcpClientSentinel} {
			if strings.Contains(all, s) {
				t.Errorf("a secret (%s) was served, logged or audited", s)
			}
		}
	})
	return rig
}

// mcpAuditReader serves the audit route from the MCP store.
type mcpAuditReader struct{ m *memMCPStore }

func (r *mcpAuditReader) GetProject(ctx context.Context, id pgtype.UUID) (sqlc.Project, error) {
	return r.m.GetProject(ctx, id)
}
func (r *mcpAuditReader) ListProjectSecretNames(context.Context, pgtype.UUID) ([]sqlc.ListProjectSecretNamesRow, error) {
	return nil, nil
}
func (r *mcpAuditReader) ListProjectSecretValues(context.Context, pgtype.UUID) ([]sqlc.ListProjectSecretValuesRow, error) {
	return nil, nil
}
func (r *mcpAuditReader) ListProjectAuditEvents(_ context.Context, a sqlc.ListProjectAuditEventsParams) ([]sqlc.ProjectAuditEvent, error) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	var out []sqlc.ProjectAuditEvent
	for i := len(r.m.audit) - 1; i >= 0; i-- {
		if e := r.m.audit[i]; e.ProjectID == a.ProjectID && e.Kind == a.Kind {
			out = append(out, e)
		}
	}
	return out, nil
}
func (r *mcpAuditReader) inTx(context.Context, func(projectSecretTx) error) error {
	return errors.New("not used")
}

func (rig *mcpRegistryRig) grant(perms ...Permission) { rig.authz.set(grantsIn(rig.project, perms...)) }

func (rig *mcpRegistryRig) do(method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	rig.h.ServeHTTP(rec, req)
	rig.bodies = append(rig.bodies, rec.Body.String())
	return rec
}

func mcpListPath(project string) string {
	return strings.Replace(ProjectMCPServersPath, "{"+ProjectIDParam+"}", project, 1)
}

func mcpPath(project, id string) string {
	return strings.NewReplacer("{"+ProjectIDParam+"}", project, "{serverID}", id).Replace(ProjectMCPServerPath)
}

func (rig *mcpRegistryRig) create(body string) *httptest.ResponseRecorder {
	return rig.do(http.MethodPost, mcpListPath(rig.project), body)
}

func mcpBody(name, url string, extra ...string) string {
	b := `{"name":"` + name + `","url":"` + url + `"`
	for _, e := range extra {
		b += "," + e
	}
	return b + "}"
}

func (rig *mcpRegistryRig) created(t *testing.T, name string) ProjectMCPServer {
	t.Helper()
	rec := rig.create(mcpBody(name, "https://api.example.com/mcp"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %s = %d: %s", name, rec.Code, rec.Body)
	}
	return decodeMCP(t, rec)
}

func decodeMCP(t *testing.T, rec *httptest.ResponseRecorder) ProjectMCPServer {
	t.Helper()
	var out struct {
		Server ProjectMCPServer `json:"server"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Server
}

func (rig *mcpRegistryRig) list(t *testing.T) []ProjectMCPServer {
	t.Helper()
	rec := rig.do(http.MethodGet, mcpListPath(rig.project), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectMCPServersOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Servers
}

func (rig *mcpRegistryRig) audits(t *testing.T) []string {
	t.Helper()
	rec := rig.do(http.MethodGet, strings.Replace(ProjectAuditEventsPath, "{"+ProjectIDParam+"}", rig.project, 1)+"?kind=mcp_server", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("audit = %d: %s", rec.Code, rec.Body)
	}
	var out ListProjectAuditEventsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range out.Body.Events {
		got = append(got, e.Kind+" "+e.Action+" "+e.Subject)
	}
	return got
}

func (rig *mcpRegistryRig) serverID(t *testing.T, id string) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	if err := u.Scan(id); err != nil {
		t.Fatal(err)
	}
	return u
}

// connect stores a fake OAuth connection for the server.
func (rig *mcpRegistryRig) connect(t *testing.T, id string) {
	t.Helper()
	rig.store.mu.Lock()
	rig.store.oauth[rig.serverID(t, id)] = memMCPOAuth{access: []byte(mcpAccessSentinel), refresh: []byte(mcpRefreshSentinel), client: []byte(mcpClientSentinel)}
	rig.store.mu.Unlock()
}

// TestMCPServerFlagsAreNotSwapped: a stored access token without a client
// secret is connected with no client secret set, and the reverse.
func TestMCPServerFlagsAreNotSwapped(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	id := rig.serverID(t, s.ID)
	rig.store.mu.Lock()
	rig.store.oauth[id] = memMCPOAuth{access: []byte(mcpAccessSentinel)}
	rig.store.mu.Unlock()
	if g := rig.list(t)[0]; !g.OAuthConnected || g.ClientSecretSet {
		t.Errorf("access token only = connected %v, client secret set %v", g.OAuthConnected, g.ClientSecretSet)
	}
	rig.store.mu.Lock()
	rig.store.oauth[id] = memMCPOAuth{client: []byte(mcpClientSentinel)}
	rig.store.mu.Unlock()
	if g := rig.list(t)[0]; g.OAuthConnected || !g.ClientSecretSet {
		t.Errorf("client secret only = connected %v, client secret set %v", g.OAuthConnected, g.ClientSecretSet)
	}
}

// TestMCPServerEnabledDefaultsToTrue: a create that leaves enabled out
// stores an enabled server (called directly: on the wire the schema's own
// default fills it in first).
func TestMCPServerEnabledDefaultsToTrue(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	ctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	in := &CreateProjectMCPServerInput{ProjectID: rig.project}
	in.Body.Name, in.Body.URL = "direct", "https://api.example.com/mcp"
	out, err := rig.api.Create(ctx, in)
	if err != nil || !out.Body.Server.Enabled || out.Body.Server.Transport != "http" || out.Body.Server.AuthKind != "oauth" {
		t.Fatalf("create with the optional fields left out = %+v, %v", out, err)
	}
	off := false
	in.Body.Name, in.Body.Enabled = "disabled", &off
	if out, err := rig.api.Create(ctx, in); err != nil || out.Body.Server.Enabled {
		t.Errorf("create with enabled false = %+v, %v", out, err)
	}
}

// TestMCPServerCRUD: create, read, list, edit and delete, each audited in
// the project's log as kind mcp_server.
func TestMCPServerCRUD(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	rec := rig.create(mcpBody("monarch", "https://api.example.com/mcp"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	s := decodeMCP(t, rec)
	if s.Name != "monarch" || s.URL != "https://api.example.com/mcp" || s.Transport != "http" || s.AuthKind != "oauth" ||
		!s.Enabled || s.Status != MCPStatusNeedsAuth || s.OAuthConnected || s.ClientSecretSet || s.CreatedBy != testSub || s.ID == "" {
		t.Errorf("created = %+v, want an enabled oauth http server needing auth", s)
	}
	if got := rig.list(t); len(got) != 1 || got[0].ID != s.ID {
		t.Errorf("list = %+v", got)
	}
	if rec := rig.do(http.MethodGet, mcpPath(rig.project, s.ID), ""); rec.Code != http.StatusOK || decodeMCP(t, rec).ID != s.ID {
		t.Errorf("get = %d: %s", rec.Code, rec.Body)
	}
	rec = rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"enabled":false,"transport":"sse"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("patch = %d: %s", rec.Code, rec.Body)
	}
	if p := decodeMCP(t, rec); p.Enabled || p.Transport != "sse" || p.Name != "monarch" || p.UpdatedBy != testSub {
		t.Errorf("patched = %+v", p)
	}
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, s.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	if got := rig.list(t); len(got) != 0 {
		t.Errorf("list after delete = %+v", got)
	}
	want := []string{"mcp_server delete monarch", "mcp_server replace monarch", "mcp_server set monarch"}
	if got := rig.audits(t); !reflect.DeepEqual(got, want) {
		t.Errorf("audit = %q, want %q", got, want)
	}
}

// TestMCPServerAnswersCarryNoSecret: with a connection stored (access and
// refresh token, client secret), no answer, log line or audit row holds any
// of them, the flags say they exist, and the response type has no field that
// could carry one.
func TestMCPServerAnswersCarryNoSecret(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	rig.connect(t, s.ID)
	got := rig.list(t)
	if len(got) != 1 || !got[0].OAuthConnected || !got[0].ClientSecretSet {
		t.Fatalf("list = %+v, want the connection flags true", got)
	}
	for _, rec := range []*httptest.ResponseRecorder{
		rig.do(http.MethodGet, mcpPath(rig.project, s.ID), ""),
		rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"enabled":false}`),
		rig.do(http.MethodGet, mcpListPath(rig.project), ""),
	} {
		if rec.Code != http.StatusOK {
			t.Fatalf("read = %d: %s", rec.Code, rec.Body)
		}
	}
	rig.audits(t)
	// Structure: no field of the answer is named for a token, secret,
	// password or ciphertext, apart from the three that are flags or names.
	allowed := map[string]bool{"client_secret_set": true, "header_secret_name": true, "oauth_connected": true}
	typ := reflect.TypeOf(ProjectMCPServer{})
	for i := 0; i < typ.NumField(); i++ {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		for _, bad := range []string{"token", "secret", "cipher", "password", "credential"} {
			if strings.Contains(name, bad) && !allowed[name] {
				t.Errorf("field %s (%s) could carry a secret", typ.Field(i).Name, name)
			}
		}
	}
	if typ.Field(0).Name == "" || typ.NumField() < 10 {
		t.Fatal("the structure check saw no fields")
	}
	// The cleanup asserts the sentinels are in no body, log or audit.
}

// TestMCPServerRolePermissions: the real role table, through the routes'
// permissions. A Contributor reads and cannot register, edit or delete; a
// Project Manager can do all four; someone with no role in the project is
// refused everything.
func TestMCPServerRolePermissions(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	flat := coredb.RolePermissions(roles.Roles())
	grantRole := func(role string) {
		var ps []Permission
		for _, s := range flat[role] {
			res, verb, _ := strings.Cut(s, ": ")
			ps = append(ps, Permission{Resource: Resource(res), Verb: Verb(verb)})
		}
		rig.grant(ps...)
	}
	// A Project Manager registers one; the others act on it.
	grantRole(roles.ProjectManager)
	s := rig.created(t, "monarch")

	attempts := func() map[string]int {
		return map[string]int{
			"list":   rig.do(http.MethodGet, mcpListPath(rig.project), "").Code,
			"get":    rig.do(http.MethodGet, mcpPath(rig.project, s.ID), "").Code,
			"create": rig.create(mcpBody("second", "https://api.example.com/x")).Code,
			"patch":  rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"enabled":false}`).Code,
			"delete": rig.do(http.MethodDelete, mcpPath(rig.project, s.ID), "").Code,
		}
	}
	grantRole(roles.Contributor)
	if got := attempts(); got["list"] != 200 || got["get"] != 200 || got["create"] != 403 || got["patch"] != 403 || got["delete"] != 403 {
		t.Errorf("Contributor = %v, want read 200 and write 403", got)
	}
	grantRole(roles.SecretsManager) // holds no ProjectMCPServers at all
	if got := attempts(); got["list"] != 403 || got["create"] != 403 || got["patch"] != 403 || got["delete"] != 403 {
		t.Errorf("Secrets Manager = %v, want everything refused", got)
	}
	rig.grant() // a non-member
	for op, code := range attempts() {
		if code != 403 {
			t.Errorf("a non-member's %s = %d, want 403", op, code)
		}
	}
	// Permission in another project does not reach this one.
	rig.authz.set(grantsIn(rig.other, mcpRead, mcpCreate, mcpPatch, mcpDelete))
	if rec := rig.create(mcpBody("third", "https://api.example.com/x")); rec.Code != http.StatusForbidden {
		t.Errorf("create with another project's grant = %d", rec.Code)
	}
	grantRole(roles.ProjectManager)
	got := attempts()
	if got["list"] != 200 || got["get"] != 200 || got["create"] != 201 || got["patch"] != 200 || got["delete"] != 204 {
		t.Errorf("Project Manager = %v, want 200 200 201 200 204", got)
	}
	// A caller with no session (a project token) is refused by the handler
	// even if a route's permission ever let one through.
	ctx := context.Background()
	if _, err := rig.api.Create(ctx, &CreateProjectMCPServerInput{ProjectID: rig.project}); err == nil || !strings.Contains(err.Error(), "signed-in user") {
		t.Errorf("Create without a session = %v", err)
	}
	if _, err := rig.api.Patch(ctx, &PatchProjectMCPServerInput{ProjectID: rig.project, ServerID: s.ID}); err == nil || !strings.Contains(err.Error(), "signed-in user") {
		t.Errorf("Patch without a session = %v", err)
	}
	if _, err := rig.api.Delete(ctx, &ProjectMCPServerInput{ProjectID: rig.project, ServerID: s.ID}); err == nil || !strings.Contains(err.Error(), "signed-in user") {
		t.Errorf("Delete without a session = %v", err)
	}
}

// TestMCPServerNameRules: the name is the tool prefix.
func TestMCPServerNameRules(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	for _, name := range []string{"", "Monarch", "1abc", "_a", "a-b", "a b", "huddle", strings.Repeat("a", 21), "é", "a__b", "a_", "a___b", "mcp__x", "ab_", "my_monarch", "my_a", "my_"} {
		// The last three: the my_ prefix is reserved for personal servers (IMM-2746).
		if rec := rig.create(mcpBody(name, "https://api.example.com/mcp")); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("name %q = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	for _, name := range []string{"a", "monarch", "my", "myx", "a_b_c", "a1_2b", strings.Repeat("a", 20)} {
		if rec := rig.create(mcpBody(name, "https://api.example.com/mcp")); rec.Code != http.StatusCreated {
			t.Errorf("name %q = %d, want 201: %s", name, rec.Code, rec.Body)
		}
	}
	if rec := rig.create(mcpBody("monarch", "https://api.example.com/other")); rec.Code != http.StatusConflict {
		t.Errorf("a second monarch = %d, want 409: %s", rec.Code, rec.Body)
	}
	rig.authz.set(grantsIn(rig.other, mcpCreate))
	if rec := rig.do(http.MethodPost, mcpListPath(rig.other), mcpBody("monarch", "https://api.example.com/mcp")); rec.Code != http.StatusCreated {
		t.Errorf("monarch in another project = %d: %s", rec.Code, rec.Body)
	}
	rig.grant(mcpRead, mcpCreate, mcpPatch, mcpDelete, projectsRead)
	rig.do(http.MethodPatch, mcpPath(rig.project, rig.list(t)[0].ID), `{"name":"renamed"}`)
	for _, g := range rig.list(t) {
		if g.Name == "renamed" {
			t.Error("a patch renamed a server")
		}
	}
}

// A header server must name a secret the project has, at create and at the
// patch that sets it; a toggle later still works if the secret was deleted.
func TestMCPHeaderSecretMustExist(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	h := `"auth_kind":"header","header_name":"X-Api-Key","header_secret_name":"NO_SUCH"`
	if rec := rig.create(mcpBody("hdr", "https://api.example.com/mcp", h)); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "NO_SUCH") {
		t.Fatalf("create with a missing secret = %d: %s", rec.Code, rec.Body)
	}
	ok := `"auth_kind":"header","header_name":"X-Api-Key","header_secret_name":"MCP_KEY"`
	rec := rig.create(mcpBody("hdr", "https://api.example.com/mcp", ok))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	s := decodeMCP(t, rec)
	p := "/api/v1/projects/" + rig.project + "/mcp-servers/" + s.ID
	if rec := rig.do(http.MethodPatch, p, `{"header_secret_name":"GONE"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("patch to a missing secret = %d: %s", rec.Code, rec.Body)
	}
	delete(rig.store.secrets, "MCP_KEY")
	if rec := rig.do(http.MethodPatch, p, `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Errorf("a toggle after the secret was deleted = %d: %s", rec.Code, rec.Body)
	}
	// Moving an existing server to header auth checks the secret too.
	oa := decodeMCP(t, rig.create(mcpBody("oa", "https://api.example.com/mcp", `"auth_kind":"oauth"`)))
	po := "/api/v1/projects/" + rig.project + "/mcp-servers/" + oa.ID
	if rec := rig.do(http.MethodPatch, po, `{"auth_kind":"header","header_name":"X-Key","header_secret_name":"MCP_KEY"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("to header with a missing secret = %d: %s", rec.Code, rec.Body)
	}
}

// TestMCPServerAuthKinds: header fields go with auth_kind header and nothing
// else; header and none servers need no connecting step.
func TestMCPServerAuthKinds(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	h := `"auth_kind":"header","header_name":"X-Api-Key","header_secret_name":"MCP_KEY"`
	if rec := rig.create(mcpBody("hdr", "https://api.example.com/mcp", h)); rec.Code != http.StatusCreated {
		t.Fatalf("header server = %d: %s", rec.Code, rec.Body)
	} else if s := decodeMCP(t, rec); s.Status != MCPStatusConnected || s.HeaderName != "X-Api-Key" || s.HeaderSecretName != "MCP_KEY" {
		t.Errorf("header server = %+v", s)
	}
	if rec := rig.create(mcpBody("plain", "https://api.example.com/mcp", `"auth_kind":"none"`)); rec.Code != http.StatusCreated || decodeMCP(t, rec).Status != MCPStatusConnected {
		t.Errorf("none server = %d: %s", rec.Code, rec.Body)
	}
	for name, body := range map[string]string{
		"header without fields":    mcpBody("a1", "https://api.example.com/mcp", `"auth_kind":"header"`),
		"header without secret":    mcpBody("a2", "https://api.example.com/mcp", `"auth_kind":"header","header_name":"X-Key"`),
		"oauth with header fields": mcpBody("a3", "https://api.example.com/mcp", `"header_name":"X-Key","header_secret_name":"K"`),
		"none with header fields":  mcpBody("a4", "https://api.example.com/mcp", `"auth_kind":"none","header_name":"X-Key"`),
		"reserved header":          mcpBody("a5", "https://api.example.com/mcp", `"auth_kind":"header","header_name":"Host","header_secret_name":"K"`),
		"malformed header":         mcpBody("a6", "https://api.example.com/mcp", `"auth_kind":"header","header_name":"X Key","header_secret_name":"K"`),
		"reserved secret name":     mcpBody("a7", "https://api.example.com/mcp", `"auth_kind":"header","header_name":"X-Key","header_secret_name":"HUDDLE_TOKEN"`),
		"lower-case secret name":   mcpBody("a8", "https://api.example.com/mcp", `"auth_kind":"header","header_name":"X-Key","header_secret_name":"key"`),
		"unknown auth kind":        mcpBody("a9", "https://api.example.com/mcp", `"auth_kind":"basic"`),
		"unknown transport":        mcpBody("b1", "https://api.example.com/mcp", `"transport":"ws"`),
	} {
		if rec := rig.create(body); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	if got := rig.list(t); len(got) != 2 {
		t.Errorf("a refused create stored a row: %d servers", len(got))
	}
}

// TestMCPServerPatchDropsTheConnection: a new url or auth kind drops the
// OAuth connection and resets the status (a token is never sent to another
// endpoint), the revoker hook runs first; an edit that changes neither
// leaves both alone, and a refused url leaves the connection in place.
func TestMCPServerPatchDropsTheConnection(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	rig.connect(t, s.ID)
	p := mcpPath(rig.project, s.ID)

	if rec := rig.do(http.MethodPatch, p, `{"enabled":false,"transport":"sse"}`); rec.Code != http.StatusOK || !decodeMCP(t, rec).OAuthConnected {
		t.Errorf("a patch that changes neither url nor auth kind = %d: %s", rec.Code, rec.Body)
	}
	if len(rig.revoked) != 0 {
		t.Errorf("revoker ran %d times for an edit that keeps the connection", len(rig.revoked))
	}
	if rec := rig.do(http.MethodPatch, p, `{"url":"https://api.example.com/mcp"}`); rec.Code != http.StatusOK || !decodeMCP(t, rec).OAuthConnected {
		t.Errorf("a patch that repeats the url = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodPatch, p, `{"url":"https://127.0.0.1/mcp"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a loopback url = %d: %s", rec.Code, rec.Body)
	}
	if g := rig.list(t)[0]; !g.OAuthConnected || g.URL != "https://api.example.com/mcp" {
		t.Errorf("a refused url changed the server: %+v", g)
	}
	if len(rig.revoked) != 0 {
		t.Errorf("revoker ran for a refused url")
	}

	rec := rig.do(http.MethodPatch, p, `{"url":"https://mcp.example.org/v2"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("new url = %d: %s", rec.Code, rec.Body)
	}
	if g := decodeMCP(t, rec); g.OAuthConnected || g.ClientSecretSet || g.Status != MCPStatusNeedsAuth || g.URL != "https://mcp.example.org/v2" {
		t.Errorf("after a new url = %+v, want the connection dropped and needs_auth", g)
	}
	if len(rig.revoked) != 1 {
		t.Errorf("revoker ran %d times for a new url, want 1", len(rig.revoked))
	}

	// Moving to header auth drops it as well, and header fields are required.
	rig.connect(t, s.ID)
	if rec := rig.do(http.MethodPatch, p, `{"auth_kind":"header"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("header without its fields = %d: %s", rec.Code, rec.Body)
	}
	rec = rig.do(http.MethodPatch, p, `{"auth_kind":"header","header_name":"X-Key","header_secret_name":"MCP_KEY"}`)
	if g := decodeMCP(t, rec); rec.Code != http.StatusOK || g.OAuthConnected || g.Status != MCPStatusConnected || g.HeaderName != "X-Key" {
		t.Errorf("to header auth = %d %+v", rec.Code, g)
	}
	// And back: the header fields go with it.
	rec = rig.do(http.MethodPatch, p, `{"auth_kind":"oauth"}`)
	if g := decodeMCP(t, rec); rec.Code != http.StatusOK || g.HeaderName != "" || g.HeaderSecretName != "" || g.Status != MCPStatusNeedsAuth {
		t.Errorf("back to oauth = %d %+v", rec.Code, g)
	}
}

// TestMCPServerDelete: the OAuth row goes with the server, the revoker hook
// runs for a connected one, and another project's server is out of reach.
func TestMCPServerDelete(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	plain := rig.created(t, "plain")
	rig.connect(t, s.ID)
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, plain.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	if len(rig.revoked) != 1 {
		t.Error("a delete asks for a revoke whether or not a token is stored (a sign-in may be finishing)")
	}
	// Another project's grant reaches only its own servers.
	rig.authz.set(grantsIn(rig.other, mcpRead, mcpPatch, mcpDelete))
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"get":    rig.do(http.MethodGet, mcpPath(rig.other, s.ID), ""),
		"patch":  rig.do(http.MethodPatch, mcpPath(rig.other, s.ID), `{"enabled":false}`),
		"delete": rig.do(http.MethodDelete, mcpPath(rig.other, s.ID), ""),
	} {
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s of another project's server = %d, want 404", name, rec.Code)
		}
	}
	rig.grant(mcpDelete, mcpRead)
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, s.ID), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body)
	}
	if len(rig.revoked) != 2 || rig.revoked[1] != rig.serverID(t, s.ID) {
		t.Errorf("revoker calls = %v, want one for the deleted server", rig.revoked)
	}
	if n := len(rig.store.oauth); n != 0 {
		t.Errorf("%d OAuth rows survive their server", n)
	}
	for _, id := range []string{s.ID, "not-a-uuid"} {
		if rec := rig.do(http.MethodDelete, mcpPath(rig.project, id), ""); rec.Code != http.StatusNotFound && rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("delete of %q again = %d", id, rec.Code)
		}
	}
	ghost, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	rig.authz.set(grantsIn(uuidString(ghost), mcpRead))
	if rec := rig.do(http.MethodGet, mcpListPath(uuidString(ghost)), ""); rec.Code != http.StatusNotFound {
		t.Errorf("list of an unknown project = %d, want 404: %s", rec.Code, rec.Body)
	}
}

// TestMCPServerUnchangedURLIsNotResolvedAgain: a server whose stored host
// now answers privately can still be disabled, and a patch that repeats its
// url is not refused for it; only a url that changes is resolved.
func TestMCPServerUnchangedURLIsNotResolvedAgain(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	rig.store.mu.Lock()
	for i := range rig.store.rows {
		rig.store.rows[i].Url = "https://rebind.example.com/mcp" // moved since it was saved
	}
	rig.store.mu.Unlock()
	p := mcpPath(rig.project, s.ID)
	if rec := rig.do(http.MethodPatch, p, `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Errorf("disabling = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodPatch, p, `{"url":"https://rebind.example.com/mcp","enabled":true}`); rec.Code != http.StatusOK {
		t.Errorf("repeating the stored url = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodPatch, p, `{"url":"https://rebind.example.com/other"}`); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a new url on the same private host = %d: %s", rec.Code, rec.Body)
	}
}

// TestMCPServerAuditIsTheSameTransaction: a write whose audit row fails
// leaves nothing behind.
func TestMCPServerAuditIsTheSameTransaction(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	rig.store.failAudit = true
	if rec := rig.create(mcpBody("second", "https://api.example.com/mcp")); rec.Code != http.StatusInternalServerError {
		t.Errorf("create with a failing audit = %d", rec.Code)
	}
	if rec := rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"enabled":false}`); rec.Code != http.StatusInternalServerError {
		t.Errorf("patch with a failing audit = %d", rec.Code)
	}
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, s.ID), ""); rec.Code != http.StatusInternalServerError {
		t.Errorf("delete with a failing audit = %d", rec.Code)
	}
	rig.store.failAudit = false
	if got := rig.list(t); len(got) != 1 || !got[0].Enabled {
		t.Errorf("servers after three failed writes = %+v, want the original untouched", got)
	}
}

// TestMCPServerCreateRefusesSSRF: the create route refuses a url the
// policy refuses, with a 422 that names no address and stores nothing; the
// shape of every class is tested in TestMCPURLPolicy.
func TestMCPServerCreateRefusesSSRF(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	for _, u := range []string{"https://127.0.0.1/mcp", "https://rebind.example.com/mcp", "http://api.example.com/mcp", "https://user:pw@api.example.com/mcp"} {
		rec := rig.create(mcpBody("x", u))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422: %s", u, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "10.0.0.5") || strings.Contains(rec.Body.String(), "pw") {
			t.Errorf("%s: the refusal quotes an address or credential: %s", u, rec.Body)
		}
	}
	if got := rig.list(t); len(got) != 0 {
		t.Errorf("a refused url stored %d rows", len(got))
	}
}

// TestMCPServerFieldRulesBeneathTheSchema: the handler's own rules for the
// enums and the header pair, called directly because the schema's enum
// refuses an unknown value (400) before they run on the wire.
func TestMCPServerFieldRulesBeneathTheSchema(t *testing.T) {
	t.Parallel()
	good := mcpFields{url: "https://api.example.com/mcp", transport: "http", authKind: "oauth"}
	if err := good.validateShape(); err != nil {
		t.Fatalf("a valid shape = %v", err)
	}
	for _, c := range []struct {
		name string
		f    mcpFields
		want string
	}{
		{"unknown transport", mcpFields{transport: "ws", authKind: "oauth"}, "transport"},
		{"unknown auth kind", mcpFields{transport: "http", authKind: "basic"}, "auth_kind"},
		{"header with no fields", mcpFields{transport: "http", authKind: "header"}, "needs header_name and header_secret_name"},
		{"header with a name only", mcpFields{transport: "http", authKind: "header", headerName: "X-Key"}, "needs header_name and header_secret_name"},
		{"header with a secret only", mcpFields{transport: "http", authKind: "header", headerSecret: "K"}, "needs header_name and header_secret_name"},
		{"none with a header", mcpFields{transport: "http", authKind: "none", headerSecret: "K"}, "for auth_kind header only"},
		{"reserved header", mcpFields{transport: "http", authKind: "header", headerName: "Content-Length", headerSecret: "K"}, "reserved"},
		{"bad header", mcpFields{transport: "http", authKind: "header", headerName: "X Key", headerSecret: "K"}, "valid HTTP header"},
		{"long header", mcpFields{transport: "http", authKind: "header", headerName: strings.Repeat("a", 65), headerSecret: "K"}, "valid HTTP header"},
		{"bad secret", mcpFields{transport: "http", authKind: "header", headerName: "X-Key", headerSecret: "lower"}, "header_secret_name"},
	} {
		if err := c.f.validateShape(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s = %v, want a refusal mentioning %q", c.name, err, c.want)
		}
	}
	if err := (mcpFields{transport: "sse", authKind: "header", headerName: "Authorization", headerSecret: "TOKEN"}).validateShape(); err != nil {
		t.Errorf("a valid header pair = %v", err)
	}
}

// TestMCPNamesSplitOneWay: mcp__<name>__<tool> must parse one way, so a
// name has no "__" and no trailing "_", and is at most 20 bytes.
func TestMCPNamesSplitOneWay(t *testing.T) {
	t.Parallel()
	for _, n := range []string{"a__b", "a_", "ab__", strings.Repeat("a", 21), "_a"} {
		if err := validateMCPName(n); err == nil {
			t.Errorf("name %q was admitted", n)
		}
	}
	for _, n := range []string{"a", "a_b", "a_b_c1", strings.Repeat("a", 20), strings.Repeat("a_", 9) + "a"[:1]} {
		if err := validateMCPName(n); err != nil {
			t.Errorf("name %q refused: %v", n, err)
		}
	}
}

// TestMCPServerNameRulesPerTier (IMM-2741): a personal server's name starts
// my_ and is at most 20 characters; no other tier may take a my_ name; the
// shape rule and the reserved huddle apply everywhere; and a name that is
// only read (validateMCPName) accepts a personal one.
func TestMCPServerNameRulesPerTier(t *testing.T) {
	t.Parallel()
	shared := []string{MCPTierInstall, MCPTierOrganization, MCPTierProject}
	for _, tier := range shared {
		for _, n := range []string{"my_monarch", "my_a", "my_"} {
			if err := validateMCPServerName(n, tier); err == nil {
				t.Errorf("%s tier took the reserved name %q", tier, n)
			}
		}
		for _, n := range []string{"monarch", "my", "myx", "mymonarch", "a_my_b", "huddle_my"} {
			if err := validateMCPServerName(n, tier); err != nil {
				t.Errorf("%s tier refused %q: %v", tier, n, err)
			}
		}
	}
	for _, n := range []string{"my_monarch", "my_a", "my_" + strings.Repeat("a", 17)} {
		if err := validateMCPServerName(n, MCPTierPersonal); err != nil {
			t.Errorf("personal tier refused %q: %v", n, err)
		}
	}
	for _, n := range []string{"monarch", "my", "myx", "my_", "my_" + strings.Repeat("a", 18), "my__a", "my_a_", "My_a", "a_my_b"} {
		if err := validateMCPServerName(n, MCPTierPersonal); err == nil {
			t.Errorf("personal tier took %q", n)
		}
	}
	for _, tier := range append(shared, MCPTierPersonal) {
		if err := validateMCPServerName("huddle", tier); err == nil {
			t.Errorf("%s tier took huddle", tier)
		}
	}
	if err := validateMCPServerName("monarch", "galaxy"); err == nil {
		t.Error("an unknown tier took a name")
	}
	// Read-only checks (rules, the proxy) accept a personal name.
	if err := validateMCPName("my_monarch"); err != nil {
		t.Errorf("validateMCPName refused a personal name: %v", err)
	}
}

// TestMCPStatusDetailIsFixedText: a detail is the fixed text of a known
// kind; an unknown kind yields nothing, so no upstream text gets in.
func TestMCPStatusDetailIsFixedText(t *testing.T) {
	t.Parallel()
	for _, k := range []MCPDetailKind{MCPDetailNotConnected, MCPDetailRefreshFailed, MCPDetailUnreachable, MCPDetailRejected, MCPDetailSecretMissing} {
		if k.Text() == "" || len(k.Text()) > 500 {
			t.Errorf("kind %q has text %q", k, k.Text())
		}
	}
	for _, k := range []MCPDetailKind{MCPDetailNone, "Bearer abc123", "error: token=abc"} {
		if k.Text() != "" {
			t.Errorf("kind %q has text %q, want none", k, k.Text())
		}
	}
}

// TestMCPPatchChecksTheURLAgainstTheLockedRow: a url equal to the one the
// pre-transaction read saw, but not to the locked row's (another edit moved
// it in between), is resolved inside the transaction.
func TestMCPPatchChecksTheURLAgainstTheLockedRow(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	old := "https://api.example.com/mcp"
	// The first read (before the transaction) sees the old url; by the time
	// the row is locked it holds a private-resolving one.
	rig.store.afterRead = func() {
		rig.store.mu.Lock()
		for i := range rig.store.rows {
			rig.store.rows[i].Url = "https://rebind.example.com/mcp"
		}
		rig.store.mu.Unlock()
	}
	rec := rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"url":"`+old+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("restoring a public url = %d: %s", rec.Code, rec.Body)
	}
	rig.store.afterRead = func() {
		rig.store.mu.Lock()
		for i := range rig.store.rows {
			rig.store.rows[i].Url = "https://mcp.example.org/x"
		}
		rig.store.mu.Unlock()
	}
	// The body repeats what the first read saw, which a stale check would
	// skip; against the locked row it is a change to a private host.
	rig.store.mu.Lock()
	rig.store.rows[0].Url = "https://rebind.example.com/mcp"
	rig.store.mu.Unlock()
	rig.store.afterRead = func() {
		rig.store.mu.Lock()
		rig.store.rows[0].Url = "https://mcp.example.org/x"
		rig.store.mu.Unlock()
	}
	rec = rig.do(http.MethodPatch, mcpPath(rig.project, s.ID), `{"url":"https://rebind.example.com/mcp"}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a url equal to the stale read but not the locked row = %d, want 422: %s", rec.Code, rec.Body)
	}
}

// seedRules stores always-allow rules for tool names, in project.
func (m *memMCPStore) seedRules(project pgtype.UUID, tools ...string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, tl := range tools {
		m.rules = append(m.rules, sqlc.ProjectPermissionRule{ProjectID: project, ToolName: tl})
	}
}

func (m *memMCPStore) ruleTools() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, r := range m.rules {
		out = append(out, r.ToolName)
	}
	return out
}

// TestMCPServerRulesDoNotOutliveTheServer (IMM-2678): a server's always-allow
// rules go with it when it is deleted or re-pointed (url or auth_kind), in the
// same transaction, noted in the audit row; another server's rules, a Bash
// rule and a name that merely starts alike are left; an edit that keeps the
// server (enabled, transport) keeps them.
func TestMCPServerRulesDoNotOutliveTheServer(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	s := rig.created(t, "monarch")
	other := rig.created(t, "other")
	p := mcpPath(rig.project, s.ID)
	seed := func() {
		rig.store.mu.Lock()
		rig.store.rules = nil
		rig.store.mu.Unlock()
		rig.store.seedRules(rig.serverID(t, rig.project), "mcp__monarch__list", "mcp__monarch__get_x", "mcp__monarch2__list", "mcp__other__list", "Bash")
	}
	left := "mcp__monarch2__list,mcp__other__list,Bash"

	seed()
	if rec := rig.do(http.MethodPatch, p, `{"enabled":false,"transport":"sse"}`); rec.Code != http.StatusOK {
		t.Fatalf("patch = %d: %s", rec.Code, rec.Body)
	}
	if got := len(rig.store.ruleTools()); got != 5 {
		t.Fatalf("an edit that keeps the server dropped rules: %v", rig.store.ruleTools())
	}

	// A new url drops them, with the count in the audit row.
	if rec := rig.do(http.MethodPatch, p, `{"url":"https://mcp.example.org/v2"}`); rec.Code != http.StatusOK {
		t.Fatalf("new url = %d: %s", rec.Code, rec.Body)
	}
	if got := strings.Join(rig.store.ruleTools(), ","); got != left {
		t.Fatalf("rules after a re-point = %s, want %s", got, left)
	}
	if ev := rig.store.audit[len(rig.store.audit)-1]; ev.Action != "replace" || !strings.Contains(ev.Subject, "dropped 2 always-allow rules") {
		t.Fatalf("audit = %+v, want the replace to record 2 dropped rules", ev)
	}

	// A new auth kind drops them too.
	seed()
	if rec := rig.do(http.MethodPatch, p, `{"auth_kind":"none"}`); rec.Code != http.StatusOK {
		t.Fatalf("auth kind = %d: %s", rec.Code, rec.Body)
	}
	if got := strings.Join(rig.store.ruleTools(), ","); got != left {
		t.Fatalf("rules after an auth change = %s, want %s", got, left)
	}

	// Delete drops them, in the same write as the audit row.
	seed()
	if rec := rig.do(http.MethodDelete, p, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d", rec.Code)
	}
	if got := strings.Join(rig.store.ruleTools(), ","); got != left {
		t.Fatalf("rules after a delete = %s, want %s", got, left)
	}
	if ev := rig.store.audit[len(rig.store.audit)-1]; ev.Action != "delete" || !strings.Contains(ev.Subject, "dropped 2 always-allow rules") {
		t.Fatalf("audit = %+v, want the delete to record 2 dropped rules", ev)
	}
	_ = other

	// A failed audit write rolls the rule deletion back with the rest.
	again := rig.created(t, "monarch")
	rig.store.seedRules(rig.serverID(t, rig.project), "mcp__monarch__list")
	rig.store.mu.Lock()
	rig.store.failAudit = true
	rig.store.mu.Unlock()
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, again.ID), ""); rec.Code == http.StatusNoContent {
		t.Fatal("delete succeeded with a failing audit write")
	}
	if got := strings.Join(rig.store.ruleTools(), ","); !strings.Contains(got, "mcp__monarch__list") {
		t.Fatalf("rules = %s, want the rule kept when the transaction rolled back", got)
	}
}

// The project's list is its effective list (IMM-2742): its own servers and
// those it inherits, each with its tier, the nearest tier winning a name,
// another organization's and personal servers never shown.
func TestProjectListShowsInheritedServersWithTheirTier(t *testing.T) {
	rig := newMCPRegistryRig(t)
	pid := mustUUID(t, rig.project)
	org := rig.store.projects[pid].OrganizationID
	otherOrg, _ := newUUID()
	add := func(r sqlc.ProjectMcpServer) pgtype.UUID {
		id, _ := newUUID()
		r.ID, r.Url, r.Transport, r.AuthKind, r.Enabled = id, "https://api.example.com/mcp", "http", "none", true
		rig.store.rows = append(rig.store.rows, r)
		return id
	}
	add(sqlc.ProjectMcpServer{ProjectID: pid, Name: "own"})
	add(sqlc.ProjectMcpServer{ProjectID: pid, Name: "shadow"})
	add(sqlc.ProjectMcpServer{OrganizationID: org, Name: "shadow"})
	add(sqlc.ProjectMcpServer{OrganizationID: org, Name: "fromorg"})
	inst := add(sqlc.ProjectMcpServer{Name: "frominstall"})
	add(sqlc.ProjectMcpServer{Name: "fromorg"}) // the organization's shadows the install's
	add(sqlc.ProjectMcpServer{OrganizationID: otherOrg, Name: "elsewhere"})
	add(sqlc.ProjectMcpServer{OwnerUserID: pgtype.Text{String: testSub, Valid: true}, Name: "my_own"})
	rig.store.overrides = map[pgtype.UUID]bool{inst: false}
	rec := rig.do(http.MethodGet, mcpListPath(rig.project), "")
	if rec.Code != 200 {
		t.Fatalf("list %d %s", rec.Code, rec.Body)
	}
	var out struct{ Servers []ProjectMCPServer }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]ProjectMCPServer{}
	for _, s := range out.Servers {
		got[s.Name] = s
	}
	want := map[string]string{"own": "project", "shadow": "project", "fromorg": "organization", "frominstall": "install"}
	if len(got) != len(want) || len(out.Servers) != len(want) {
		t.Fatalf("list %s", rec.Body)
	}
	for name, tier := range want {
		if got[name].Tier != tier {
			t.Errorf("%s tier %q, want %q", name, got[name].Tier, tier)
		}
	}
	fi := got["frominstall"]
	if fi.OverrideEnabled == nil || *fi.OverrideEnabled || fi.EffectiveEnabled == nil || *fi.EffectiveEnabled {
		t.Errorf("override not shown: %+v", fi)
	}
	if o := got["own"]; o.OverrideEnabled != nil || o.EffectiveEnabled == nil || !*o.EffectiveEnabled {
		t.Errorf("own %+v", o)
	}
	// An inherited server is not the project's to read, change or remove.
	for _, m := range []string{http.MethodGet, http.MethodPatch, http.MethodDelete} {
		if rec := rig.do(m, mcpListPath(rig.project)+"/"+fi.ID, `{"enabled":false}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s of an inherited server: %d, want 404", m, rec.Code)
		}
	}
}

// A project's server that shadows an inherited one takes over its name: the
// project's always-allow rules for the inherited server are dropped and the
// project told (IMM-2742). With nothing inherited under the name, none are.
func TestProjectCreateThatShadowsDropsTheInheritedServersRules(t *testing.T) {
	rig := newMCPRegistryRig(t)
	var told []pgtype.UUID
	rig.api.rulesChanged = func(_ context.Context, p pgtype.UUID) { told = append(told, p) }
	pid := mustUUID(t, rig.project)
	org := rig.store.projects[pid].OrganizationID
	inh, _ := newUUID()
	rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: inh, OrganizationID: org, Name: "wiki", Enabled: true})
	rule := func(tool string) sqlc.ProjectPermissionRule {
		return sqlc.ProjectPermissionRule{ProjectID: pid, ToolName: tool}
	}
	rig.store.rules = []sqlc.ProjectPermissionRule{rule("mcp__wiki__read"), rule("mcp__notes__read")}
	rec := rig.do(http.MethodPost, mcpListPath(rig.project), `{"name":"wiki","url":"https://api.example.com/mcp","auth_kind":"none"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create %d %s", rec.Code, rec.Body)
	}
	if len(rig.store.rules) != 1 || rig.store.rules[0].ToolName != "mcp__notes__read" || len(told) != 1 || told[0] != pid {
		t.Errorf("rules %v told %v", rig.store.rules, told)
	}
	// Nothing inherited under the name: its rules (none can belong to a
	// server) are left alone, and nobody is told.
	told = nil
	rig.store.rules = []sqlc.ProjectPermissionRule{rule("mcp__fresh__read")}
	if rec := rig.do(http.MethodPost, mcpListPath(rig.project), `{"name":"fresh","url":"https://api.example.com/mcp","auth_kind":"none"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create %d", rec.Code)
	}
	if len(rig.store.rules) != 1 || len(told) != 0 {
		t.Errorf("rules %v told %v", rig.store.rules, told)
	}
}

// TestMCPServerProjectCreateRefusesMyNames (IMM-2746): the my_ prefix is
// reserved for personal servers, so the project create route refuses it with
// a 422 that says why, while the same name without the prefix is admitted.
// A row that already holds such a name is grandfathered: nothing re-validates
// a stored name, so patch, delete and the list still work on it.
func TestMCPServerProjectCreateRefusesMyNames(t *testing.T) {
	t.Parallel()
	rig := newMCPRegistryRig(t)
	rec := rig.create(mcpBody("my_x", "https://api.example.com/mcp"))
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "reserved for a user's own servers") {
		t.Fatalf("project create my_x = %d, want 422 naming the reservation: %s", rec.Code, rec.Body)
	}
	if got := rig.list(t); len(got) != 0 {
		t.Fatalf("a refused create left %d rows", len(got))
	}
	if rec := rig.create(mcpBody("x", "https://api.example.com/mcp")); rec.Code != http.StatusCreated {
		t.Fatalf("project create x = %d: %s", rec.Code, rec.Body)
	}
	// A pre-existing my_ row (made before the reservation) keeps working.
	id, _ := newUUID()
	rig.store.mu.Lock()
	var proj pgtype.UUID
	for k := range rig.store.projects {
		if uuidString(k) == rig.project {
			proj = k
		}
	}
	rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: id, ProjectID: proj, Name: "my_old", Url: "https://api.example.com/mcp", Transport: "http", AuthKind: "oauth", OauthCallback: MCPCallbackWeb, Enabled: true, Status: MCPStatusNeedsAuth})
	rig.store.mu.Unlock()
	if rec := rig.do(http.MethodPatch, mcpPath(rig.project, uuidString(id)), `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("patch of a grandfathered my_old = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodDelete, mcpPath(rig.project, uuidString(id)), ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete of a grandfathered my_old = %d: %s", rec.Code, rec.Body)
	}
}

// The override routes (IMM-2745): a project turns an inherited server off and
// on again; nothing else is the project's to change about it.
func TestProjectOverrideTurnsAnInheritedServerOffAndOn(t *testing.T) {
	rig := newMCPRegistryRig(t)
	pid := mustUUID(t, rig.project)
	org := rig.store.projects[pid].OrganizationID
	otherOrg, _ := newUUID()
	add := func(r sqlc.ProjectMcpServer) string {
		id, _ := newUUID()
		r.ID, r.Url, r.Transport, r.AuthKind, r.Enabled = id, "https://api.example.com/mcp", "http", "none", true
		rig.store.rows = append(rig.store.rows, r)
		return uuidString(id)
	}
	inst := add(sqlc.ProjectMcpServer{Name: "wiki"})
	orgSrv := add(sqlc.ProjectMcpServer{OrganizationID: org, Name: "tracker"})
	own := add(sqlc.ProjectMcpServer{ProjectID: pid, Name: "own"})
	elsewhere := add(sqlc.ProjectMcpServer{OrganizationID: otherOrg, Name: "elsewhere"})
	personal := add(sqlc.ProjectMcpServer{OwnerUserID: pgtype.Text{String: testSub, Valid: true}, Name: "my_x"})
	path := func(id string) string { return mcpPath(rig.project, id) + "/override" }

	for _, id := range []string{inst, orgSrv} {
		rec := rig.do(http.MethodPut, path(id), `{"enabled":false}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("PUT off %s = %d: %s", id, rec.Code, rec.Body)
		}
		got := decodeMCP(t, rec)
		if got.OverrideEnabled == nil || *got.OverrideEnabled || got.EffectiveEnabled == nil || *got.EffectiveEnabled {
			t.Errorf("after PUT off: %+v", got)
		}
	}
	if a := rig.audits(t); len(a) != 2 || !strings.Contains(strings.Join(a, "|"), "mcp_server disable wiki") {
		t.Errorf("audit after two switch-offs = %v", a)
	}
	rec := rig.do(http.MethodPut, path(inst), `{"enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT on = %d: %s", rec.Code, rec.Body)
	}
	if got := decodeMCP(t, rec); got.OverrideEnabled != nil || got.EffectiveEnabled == nil || !*got.EffectiveEnabled {
		t.Errorf("after PUT on the override must be gone and the server on: %+v", got)
	}
	// DELETE is idempotent and audits only a change.
	before := len(rig.audits(t))
	if rec := rig.do(http.MethodDelete, path(orgSrv), ""); rec.Code != http.StatusOK {
		t.Fatalf("DELETE = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(http.MethodDelete, path(orgSrv), ""); rec.Code != http.StatusOK {
		t.Fatalf("DELETE again = %d: %s", rec.Code, rec.Body)
	}
	if got := len(rig.audits(t)); got != before+1 {
		t.Errorf("audit rows %d, want %d (one change, one no-op)", got, before+1)
	}
	if a := strings.Join(rig.audits(t), "|"); !strings.Contains(a, "mcp_server enable tracker") {
		t.Errorf("the change back is audited as enable: %s", a)
	}
	// A project's own server of the same name shadows the organization's: the
	// shadowed one is not what the project sees, so it has no override here.
	shadowed := add(sqlc.ProjectMcpServer{OrganizationID: org, Name: "shadowed"})
	add(sqlc.ProjectMcpServer{ProjectID: pid, Name: "shadowed"})
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if rec := rig.do(m, path(shadowed), `{"enabled":false}`); rec.Code != http.StatusNotFound {
			t.Errorf("%s of a shadowed organization server = %d, want 404", m, rec.Code)
		}
	}
	// Only an inherited server has an override: the project's own, another
	// organization's, a personal one and an unknown id are all 404.
	unknown, _ := newUUID()
	for name, id := range map[string]string{"own": own, "other org": elsewhere, "personal": personal, "unknown": uuidString(unknown)} {
		for _, m := range []string{http.MethodPut, http.MethodDelete} {
			if rec := rig.do(m, path(id), `{"enabled":false}`); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d, want 404", m, name, rec.Code)
			}
		}
	}
	if len(rig.store.overrides) != 0 {
		t.Errorf("a refused write stored an override: %v", rig.store.overrides)
	}
}

func TestProjectOverrideNeedsPatchAndAuditsInTheSameWrite(t *testing.T) {
	rig := newMCPRegistryRig(t)
	id, _ := newUUID()
	rig.store.rows = append(rig.store.rows, sqlc.ProjectMcpServer{ID: id, Name: "wiki", Url: "https://api.example.com/mcp", Transport: "http", AuthKind: "none", Enabled: true})
	path := mcpPath(rig.project, uuidString(id)) + "/override"
	rig.grant(mcpRead, mcpCreate, mcpDelete, projectsRead)
	if rec := rig.do(http.MethodPut, path, `{"enabled":false}`); rec.Code != http.StatusForbidden {
		t.Errorf("PUT without Patch = %d, want 403", rec.Code)
	}
	if rec := rig.do(http.MethodDelete, path, ""); rec.Code != http.StatusForbidden {
		t.Errorf("DELETE without Patch = %d, want 403", rec.Code)
	}
	rig.grant(mcpRead, mcpPatch, projectsRead)
	rig.store.mu.Lock()
	rig.store.failAudit = true
	rig.store.mu.Unlock()
	if rec := rig.do(http.MethodPut, path, `{"enabled":false}`); rec.Code < 500 {
		t.Errorf("PUT with a failing audit write = %d, want a 5xx", rec.Code)
	}
}
