package server

import (
	"context"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The MCP store's queries over the real test Postgres (IMM-2675): enabled
// names for a launch, a server by name scoped to its project, and a status
// write that skips a no-op. Runs only where HUDDLE_TEST_DATABASE_URL is set
// (CI).
func TestMCPStoreOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	project, _ := newUUID()
	other, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "mcpstore", Name: "s", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: other, Slug: "mcpstore-o", Name: "o", CreatedBy: testSub, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	a := NewProjectMCPServerAPI(pool, nil)
	a.urls = mcpURLPolicy{resolve: mcpResolve}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	mk := func(proj, name string, enabled bool) {
		in := &CreateProjectMCPServerInput{ProjectID: proj}
		in.Body.Name, in.Body.URL = name, "https://api.example.com/mcp"
		out, err := a.Create(sctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if !enabled {
			off := false
			p := &PatchProjectMCPServerInput{ProjectID: proj, ServerID: out.Body.Server.ID}
			p.Body.Enabled = &off
			if _, err := a.Patch(sctx, p); err != nil {
				t.Fatal(err)
			}
		}
	}
	pid, oid := uuidString(project), uuidString(other)
	mk(pid, "bravo", true)
	mk(pid, "alpha", true)
	mk(pid, "off", false)
	mk(oid, "foreign", true)

	s := NewMCPStore(q, nil, nil)
	names, err := s.EnabledNames(ctx, project)
	if err != nil || len(names) != 2 || names[0] != "alpha" || names[1] != "bravo" {
		t.Fatalf("names = %v, %v", names, err)
	}
	if _, ok, err := s.MCPServer(ctx, pid, "foreign"); ok || err != nil {
		t.Fatalf("another project's server = %v, %v", ok, err)
	}
	cfg, ok, err := s.MCPServer(ctx, pid, "off")
	if err != nil || !ok || cfg.Enabled || cfg.AuthKind != "oauth" || cfg.Status != MCPStatusNeedsAuth || cfg.Credentials == nil {
		t.Fatalf("off = %+v, %v, %v", cfg, ok, err)
	}
	alpha, _, _ := s.MCPServer(ctx, pid, "alpha")
	change := MCPStatusChange{Tier: MCPTierProject, ProjectID: pid, Name: "alpha", ServerID: alpha.ID, SeenStatus: alpha.Status, SeenDetail: alpha.StatusDetail, Status: MCPStatusError, Kind: MCPDetailUnreachable}
	// A call that saw another status (a PATCH reset it since) writes nothing.
	stale := change
	stale.SeenStatus = MCPStatusConnected
	if err := s.SetMCPServerStatus(ctx, stale); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := s.MCPServer(ctx, pid, "alpha"); g.Status != alpha.Status {
		t.Fatalf("a stale write applied: %q", g.Status)
	}
	// Nor does one aimed at another server id (deleted and re-registered).
	other2 := change
	other2.ServerID = uuidString(project)
	if err := s.SetMCPServerStatus(ctx, other2); err != nil {
		t.Fatal(err)
	}
	if g, _, _ := s.MCPServer(ctx, pid, "alpha"); g.Status != alpha.Status {
		t.Fatalf("a write for another id applied: %q", g.Status)
	}
	if err := s.SetMCPServerStatus(ctx, change); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.MCPServer(ctx, pid, "alpha")
	if got.Status != MCPStatusError {
		t.Fatalf("status = %q", got.Status)
	}
	row, _ := q.GetProjectMCPServerByName(ctx, sqlc.GetProjectMCPServerByNameParams{ProjectID: project, Name: "alpha"})
	if row.StatusDetail != MCPDetailUnreachable.Text() {
		t.Fatalf("detail = %q", row.StatusDetail)
	}
	// The same write again changes nothing.
	n, _ := q.SetProjectMCPServerStatus(ctx, sqlc.SetProjectMCPServerStatusParams{ProjectID: project, ID: row.ID, Status: MCPStatusError, StatusDetail: MCPDetailUnreachable.Text(), SeenStatus: MCPStatusError, SeenDetail: MCPDetailUnreachable.Text()})
	if n != 0 {
		t.Fatalf("a no-op write touched %d rows", n)
	}
}
