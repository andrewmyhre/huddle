package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/mcpauth"
	"github.com/andrewmyhre/huddle/mcpclient"
)

// fakeMCPQueries stands for the effective list (ListEffectiveProjectMCPServers
// itself is covered over Postgres): rows are the servers the project
// inherits, by name, tiers its tier (project when absent) and off the names
// an override or the server's own flag turns off.
type fakeMCPQueries struct {
	mu      sync.Mutex
	rows    map[string]sqlc.ProjectMcpServer
	tiers   map[string]string
	off     map[string]bool
	listErr error
	asked   []pgtype.UUID
	sets    []sqlc.SetProjectMCPServerStatusParams
	shared  []sqlc.SetSharedMCPServerStatusParams
	// personal are the personal rows by owner (IMM-2747); users the directory.
	personal    map[string][]sqlc.ProjectMcpServer
	users       map[string]sqlc.User
	personalErr error
	// owners are the owners ListEnabledPersonalMCPServers was asked for.
	owners []string
	// selections are the project's tool selections by server id (IMM-2870).
	selections map[pgtype.UUID][]string
	selErr     error
	// builtinSelections are the project's built-in tool selections by name (IMM-3001).
	builtinSelections map[string][]string
}

func (f *fakeMCPQueries) ListProjectBuiltinToolSelections(_ context.Context, project pgtype.UUID) ([]sqlc.ProjectBuiltinToolSelection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.selErr != nil {
		return nil, f.selErr
	}
	var out []sqlc.ProjectBuiltinToolSelection
	for name, tools := range f.builtinSelections {
		out = append(out, sqlc.ProjectBuiltinToolSelection{ProjectID: project, BuiltinName: name, Tools: tools})
	}
	return out, nil
}

func (f *fakeMCPQueries) ListProjectMCPToolSelections(_ context.Context, project pgtype.UUID) ([]sqlc.ProjectMcpToolSelection, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.selErr != nil {
		return nil, f.selErr
	}
	var out []sqlc.ProjectMcpToolSelection
	for id, tools := range f.selections {
		out = append(out, sqlc.ProjectMcpToolSelection{ProjectID: project, ServerID: id, Tools: tools})
	}
	return out, nil
}

func (f *fakeMCPQueries) ListEnabledPersonalMCPServers(_ context.Context, owner pgtype.Text) ([]sqlc.ProjectMcpServer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owners = append(f.owners, owner.String)
	if f.personalErr != nil {
		return nil, f.personalErr
	}
	// As the SQL: the owner's enabled rows, by name.
	var out []sqlc.ProjectMcpServer
	for _, r := range f.personal[owner.String] {
		if r.Enabled {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func (f *fakeMCPQueries) GetUsersBySubject(_ context.Context, subjects []string) ([]sqlc.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sqlc.User
	for _, s := range subjects {
		if u, ok := f.users[s]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}

func (f *fakeMCPQueries) ListEffectiveProjectMCPServers(_ context.Context, project pgtype.UUID) ([]sqlc.ListEffectiveProjectMCPServersRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, project)
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []sqlc.ListEffectiveProjectMCPServersRow
	for _, r := range f.rows {
		tier := f.tiers[r.Name]
		if tier == "" {
			tier = MCPTierProject
		}
		out = append(out, sqlc.ListEffectiveProjectMCPServersRow{ProjectMcpServer: r, Tier: tier, EffectiveEnabled: r.Enabled && !f.off[r.Name]})
	}
	return out, nil
}

func (f *fakeMCPQueries) SetProjectMCPServerStatus(_ context.Context, a sqlc.SetProjectMCPServerStatusParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sets = append(f.sets, a)
	return 1, nil
}

func (f *fakeMCPQueries) SetSharedMCPServerStatus(_ context.Context, a sqlc.SetSharedMCPServerStatusParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.shared = append(f.shared, a)
	return 1, nil
}

type fakeSecretOpener struct {
	values map[string]string
	err    error
}

func (f fakeSecretOpener) OpenSecret(_ context.Context, _ pgtype.UUID, name string) (string, bool, error) {
	v, ok := f.values[name]
	return v, ok, f.err
}

type fakeOAuthTokens struct {
	mu        sync.Mutex
	current   string
	refreshed []string
	err       error
}

func (f *fakeOAuthTokens) AccessToken(context.Context, string) (string, error) {
	return f.current, f.err
}

func (f *fakeOAuthTokens) Refresh(_ context.Context, _, rejected string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refreshed = append(f.refreshed, rejected)
	return "fresh", f.err
}

const testProject = "11111111-1111-1111-1111-111111111111"

func newTestMCPStore(t *testing.T) (*MCPStore, *fakeMCPQueries) {
	t.Helper()
	id, _ := newUUID()
	q := &fakeMCPQueries{rows: map[string]sqlc.ProjectMcpServer{
		"plain": {ID: id, Name: "plain", Url: "https://p.example/mcp", Transport: "http", AuthKind: "none", Enabled: true, Status: "connected"},
		"hdr": {ID: id, Name: "hdr", Url: "https://h.example/mcp", Transport: "sse", AuthKind: "header", Enabled: true, Status: "connected",
			HeaderName: pgtype.Text{String: "X-Api-Key", Valid: true}, HeaderSecretName: pgtype.Text{String: "MONARCH_KEY", Valid: true}},
		"oa": {ID: id, Name: "oa", Url: "https://o.example/mcp", Transport: "http", AuthKind: "oauth", Enabled: false, Status: "needs_auth"},
	}}
	s := NewMCPStore(q, fakeSecretOpener{values: map[string]string{"MONARCH_KEY": "s3cret"}}, zap.NewNop())
	return s, q
}

func TestMCPStoreServers(t *testing.T) {
	s, _ := newTestMCPStore(t)
	ctx := context.Background()
	if _, ok, err := s.MCPServer(ctx, testProject, "missing"); ok || err != nil {
		t.Fatalf("missing = %v %v", ok, err)
	}
	if _, _, err := s.MCPServer(ctx, "not-a-uuid", "plain"); err == nil {
		t.Fatal("a bad project id was accepted")
	}
	plain, ok, _ := s.MCPServer(ctx, testProject, "plain")
	if !ok || plain.Credentials != nil || plain.URL != "https://p.example/mcp" || plain.Transport != mcpclient.TransportHTTP || !plain.Enabled {
		t.Fatalf("plain = %+v", plain)
	}
	oa, _, _ := s.MCPServer(ctx, testProject, "oa")
	if oa.Enabled {
		t.Fatal("a disabled server reads as enabled")
	}
}

func TestMCPFingerprintCoversTheCredentialInputs(t *testing.T) {
	s, q := newTestMCPStore(t)
	ctx := context.Background()
	fp := func() string {
		c, _, _ := s.MCPServer(ctx, testProject, "hdr")
		return c.Fingerprint
	}
	base := fp()
	if strings.Contains(base, "s3cret") {
		t.Fatal("a secret value is in the fingerprint")
	}
	if fp() != base {
		t.Fatal("the fingerprint is not stable")
	}
	row := q.rows["hdr"]
	for name, mod := range map[string]func(*sqlc.ProjectMcpServer){
		"id":          func(r *sqlc.ProjectMcpServer) { r.ID, _ = newUUID() },
		"auth kind":   func(r *sqlc.ProjectMcpServer) { r.AuthKind = "none" },
		"header name": func(r *sqlc.ProjectMcpServer) { r.HeaderName.String = "X-Other" },
		"secret name": func(r *sqlc.ProjectMcpServer) { r.HeaderSecretName.String = "OTHER" },
	} {
		r := row
		mod(&r)
		q.rows["hdr"] = r
		if fp() == base {
			t.Errorf("changing the %s did not change the fingerprint", name)
		}
	}
}

func TestMCPHeaderValueWithALineBreak(t *testing.T) {
	s, _ := newTestMCPStore(t)
	ctx := context.Background()
	for _, v := range []string{"a\nb", "a\r\nX-Evil: 1", "a\x00b", "a\x7fb"} {
		s.secrets = fakeSecretOpener{values: map[string]string{"MONARCH_KEY": v}}
		cfg, _, _ := s.MCPServer(ctx, testProject, "hdr")
		_, err := cfg.Credentials.Headers(ctx, false)
		if !errors.Is(err, mcpclient.ErrCredentialInvalid) || errors.Is(err, mcpclient.ErrCredentialMissing) || strings.Contains(err.Error(), "Evil") {
			t.Errorf("%q: %v", v, err)
		}
	}
	s.secrets = fakeSecretOpener{values: map[string]string{"MONARCH_KEY": "tab\tok ~"}}
	cfg, _, _ := s.MCPServer(ctx, testProject, "hdr")
	if _, err := cfg.Credentials.Headers(ctx, false); err != nil {
		t.Fatalf("a plain value was refused: %v", err)
	}
}

func TestMCPHeaderCredentials(t *testing.T) {
	s, _ := newTestMCPStore(t)
	ctx := context.Background()
	cfg, _, _ := s.MCPServer(ctx, testProject, "hdr")
	if cfg.Transport != mcpclient.TransportSSE {
		t.Fatalf("transport = %v", cfg.Transport)
	}
	h, err := cfg.Credentials.Headers(ctx, false)
	if err != nil || h.Get("X-Api-Key") != "s3cret" || len(h) != 1 {
		t.Fatalf("headers = %v, %v", h, err)
	}
	// Not set: ErrCredentialMissing, and its text carries neither name nor value.
	s.secrets = fakeSecretOpener{values: map[string]string{}}
	cfg, _, _ = s.MCPServer(ctx, testProject, "hdr")
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrCredentialMissing) || strings.Contains(err.Error(), "MONARCH") {
		t.Fatalf("missing: %v", err)
	}
	// Set but empty counts as not set.
	s.secrets = fakeSecretOpener{values: map[string]string{"MONARCH_KEY": ""}}
	cfg, _, _ = s.MCPServer(ctx, testProject, "hdr")
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrCredentialMissing) {
		t.Fatalf("empty: %v", err)
	}
	// Cannot be opened: ErrNeedsAuth with no detail of the cause.
	s.secrets = fakeSecretOpener{err: errors.New("box: bad s3cret")}
	cfg, _, _ = s.MCPServer(ctx, testProject, "hdr")
	_, err = cfg.Credentials.Headers(ctx, false)
	if !errors.Is(err, mcpclient.ErrNeedsAuth) || errors.Is(err, mcpclient.ErrCredentialMissing) || strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("unopenable: %v", err)
	}
	s.secrets = nil
	cfg, _, _ = s.MCPServer(ctx, testProject, "hdr")
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrCredentialMissing) {
		t.Fatalf("no opener: %v", err)
	}
}

func TestMCPOAuthCredentials(t *testing.T) {
	s, q := newTestMCPStore(t)
	ctx := context.Background()
	row := q.rows["oa"]
	row.Enabled = true
	q.rows["oa"] = row
	// No token client yet: the stub answers ErrNeedsAuth.
	cfg, _, _ := s.MCPServer(ctx, testProject, "oa")
	if _, err := cfg.Credentials.Headers(ctx, false); !errors.Is(err, mcpclient.ErrNeedsAuth) {
		t.Fatalf("stub: %v", err)
	}
	tok := &fakeOAuthTokens{current: "t1"}
	s.SetOAuth(tok)
	cfg, _, _ = s.MCPServer(ctx, testProject, "oa")
	h, err := cfg.Credentials.Headers(ctx, false)
	if err != nil || h.Get("Authorization") != "Bearer t1" {
		t.Fatalf("headers = %v, %v", h, err)
	}
	// A forced call refreshes, naming the token the server rejected.
	h, err = cfg.Credentials.Headers(ctx, true)
	if err != nil || h.Get("Authorization") != "Bearer fresh" || len(tok.refreshed) != 1 || tok.refreshed[0] != "t1" {
		t.Fatalf("refresh = %v, %v, %v", h, err, tok.refreshed)
	}
	// Only a dead grant is needs_auth (IMM-2674). Anything else, a lock or
	// database failure, a cancelled context, a stored secret that does not
	// open, a passing authorization-server failure, is "try again": it writes
	// no status and does not tell the user to connect again.
	for _, e := range []error{errors.New("boom t1"), context.Canceled, mcpauth.ErrRefreshUnavailable} {
		tok.err = e
		_, err = cfg.Credentials.Headers(ctx, false)
		if !errors.Is(err, mcpclient.ErrCredentialBusy) || errors.Is(err, mcpclient.ErrNeedsAuth) || strings.Contains(err.Error(), "boom") {
			t.Fatalf("failing tokens (%v): %v", e, err)
		}
	}
	tok.err = fmt.Errorf("%w: wrapped boom t1", mcpauth.ErrNeedsAuth)
	_, err = cfg.Credentials.Headers(ctx, false)
	if !errors.Is(err, mcpclient.ErrNeedsAuth) || strings.Contains(err.Error(), "boom") {
		t.Fatalf("a dead grant: %v", err)
	}
}

func TestMCPStoreStatusIsFixedText(t *testing.T) {
	s, q := newTestMCPStore(t)
	id := uuidString(q.rows["plain"].ID)
	ch := MCPStatusChange{Tier: MCPTierProject, ProjectID: testProject, Name: "plain", ServerID: id, SeenStatus: "connected", SeenDetail: "", Status: MCPStatusError}
	ch.Kind = MCPDetailKind("token=abc")
	if err := s.SetMCPServerStatus(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	ch.Kind = MCPDetailUnreachable
	if err := s.SetMCPServerStatus(context.Background(), ch); err != nil {
		t.Fatal(err)
	}
	if got := q.sets[1]; uuidString(got.ID) != id || got.SeenStatus != "connected" || got.SeenDetail != "" {
		t.Fatalf("the write is not compared against what the call saw: %+v", got)
	}
	if q.sets[0].StatusDetail != "" {
		t.Fatalf("a smuggled detail was stored: %q", q.sets[0].StatusDetail)
	}
	if q.sets[1].StatusDetail != MCPDetailUnreachable.Text() || q.sets[1].Status != MCPStatusError {
		t.Fatalf("set = %+v", q.sets[1])
	}
}

func TestWithMCPServers(t *testing.T) {
	var project pgtype.UUID
	_ = project.Scan(testProject)
	a := &SessionAPI{log: zap.NewNop()}
	if p := a.withMCPServers(context.Background(), project, mcpLaunch{}, labPlan{}); p.mcpServers != nil {
		t.Fatal("servers listed with none wired")
	}
	a.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return []string{"a", "b"}, nil })
	if p := a.withMCPServers(context.Background(), project, mcpLaunch{}, labPlan{}); strings.Join(p.mcpServers, ",") != "a,b" {
		t.Fatalf("servers = %v", p.mcpServers)
	}
	a.WithMCPServers(func(context.Context, pgtype.UUID) ([]string, error) { return []string{"a"}, errors.New("db down") })
	if p := a.withMCPServers(context.Background(), project, mcpLaunch{}, labPlan{}); len(p.mcpServers) != 0 {
		t.Fatalf("a failed read still listed %v: it must launch with none", p.mcpServers)
	}
}

// What a failed call says about the server, written as fixed text.
func TestMCPStatusFromFailures(t *testing.T) {
	cases := []struct {
		name   string
		auth   string
		status string
		err    error
		want   string // "" for no write
	}{
		{"oauth 401", "oauth", "connected", mcpclient.ErrNeedsAuth, "needs_auth|" + MCPDetailRefreshFailed.Text()},
		{"oauth already waiting", "oauth", "needs_auth", mcpclient.ErrNeedsAuth, ""},
		{"header rejected", "header", "connected", mcpclient.ErrNeedsAuth, "error|" + MCPDetailRejected.Text()},
		{"none rejected", "none", "connected", mcpclient.ErrNeedsAuth, "error|" + MCPDetailRejected.Text()},
		{"secret missing", "header", "connected", mcpclient.ErrCredentialMissing, "error|" + MCPDetailSecretMissing.Text()},
		{"secret invalid", "header", "connected", mcpclient.ErrCredentialInvalid, "error|" + MCPDetailSecretInvalid.Text()},
		{"unreachable", "none", "connected", fmt.Errorf("%w: x", mcpclient.ErrUnreachable), "error|" + MCPDetailUnreachable.Text()},
		{"forbidden address", "none", "connected", fmt.Errorf("%w: x", mcpclient.ErrForbiddenAddr), "error|" + MCPDetailUnreachable.Text()},
		{"unreachable keeps needs_auth", "oauth", "needs_auth", mcpclient.ErrUnreachable, ""},
		{"timeout says nothing", "none", "connected", mcpclient.ErrTimeout, ""},
		{"too large says nothing", "none", "connected", mcpclient.ErrTooLarge, ""},
		{"rpc error says nothing", "none", "connected", &mcpclient.RPCError{Code: 1, Message: "m"}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newMCPRig(t)
			rig.servers.servers["monarch"] = MCPServerConfig{URL: "https://x.example", Enabled: true, AuthKind: c.auth, Status: c.status, ID: "srv-1", StatusDetail: "d1"}
			rig.client.listFn = func(context.Context) (json.RawMessage, error) { return nil, c.err }
			_, s := rig.run(t, false, "monarch")
			s.send(mcpListMsg("st", "monarch"))
			s.waitMCPList(t, "st")
			got := rig.servers.statusList()
			switch {
			case c.want == "" && len(got) != 0:
				t.Fatalf("wrote %v, want nothing", got)
			case c.want != "" && (len(got) != 1 || got[0] != "monarch|"+c.want):
				t.Fatalf("wrote %v, want monarch|%s", got, c.want)
			}
			// Every write is compared against the server and the status the
			// call saw.
			for _, ch := range rig.servers.changes {
				if ch.ServerID != "srv-1" || ch.SeenStatus != c.status || ch.SeenDetail != "d1" {
					t.Fatalf("change = %+v", ch)
				}
			}
		})
	}
}

func TestMCPStatusRecoversOnSuccess(t *testing.T) {
	rig := newMCPRig(t)
	rig.servers.servers["monarch"] = MCPServerConfig{URL: "https://x.example", Enabled: true, AuthKind: "none", Status: MCPStatusError}
	_, s := rig.run(t, false, "monarch")
	s.send(mcpListMsg("ok", "monarch"))
	s.waitMCPList(t, "ok")
	if got := rig.servers.statusList(); len(got) != 1 || got[0] != "monarch|connected|" {
		t.Fatalf("statuses = %v", got)
	}
	// Already connected: no write.
	rig2 := newMCPRig(t)
	_, s2 := rig2.run(t, false, "monarch")
	s2.send(mcpListMsg("ok", "monarch"))
	s2.waitMCPList(t, "ok")
	if got := rig2.servers.statusList(); len(got) != 0 {
		t.Fatalf("statuses = %v", got)
	}
}
