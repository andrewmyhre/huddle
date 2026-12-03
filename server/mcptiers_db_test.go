package server

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// The launch union and the proxy over the real effective-list query
// (IMM-2743): the tiers a project inherits, an override that disables one,
// another organization's server, a personal server, and the status write of
// an inherited server. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestMCPTierUnionOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	const (
		orgA = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
		orgB = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2"
		pa   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1" // in org A
		pb   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2" // in org B
	)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'tier-a', 'A', 'u1'), ($2, 'tier-b', 'B', 'u1')`, orgA, orgB)
	exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $2), ($3, 'pb', 'P', 'u1', false, $4)`, pa, orgA, pb, orgB)
	exec(`INSERT INTO users (subject) VALUES ('alice')`)
	ids := map[string]string{}
	add := func(name, project, org, owner string, enabled bool) {
		t.Helper()
		id, _ := newUUID()
		ids[name] = uuidString(id)
		exec(`INSERT INTO project_mcp_servers (id, project_id, organization_id, owner_user_id, name, url, enabled, created_by, updated_by)
			VALUES ($1, NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, NULLIF($4, ''), $5, 'https://x.example.com', $6, 'u1', 'u1')`, ids[name], project, org, owner, name, enabled)
	}
	add("wiki", "", "", "", true)         // install
	add("muted", "", "", "", true)        // install, switched off by pa's override
	add("tracker", "", orgA, "", true)    // org A
	add("own", pa, "", "", true)          // pa's own
	add("shared", "", orgA, "", true)     // org A, shadowed by pa's own below
	add("shared", pa, "", "", true)       // pa's own
	add("theirs", "", orgB, "", true)     // org B: not pa's
	add("my_mail", "", "", "alice", true) // alice's personal: nobody inherits it
	exec(`INSERT INTO project_mcp_overrides (project_id, server_id, enabled, created_by) VALUES ($1, $2, false, 'u1')`, pa, ids["muted"])

	store := NewMCPStore(sqlc.New(pool), nil, zap.NewNop())
	var pid, bid = tierUUID(t, pa), tierUUID(t, pb)
	names, err := store.EnabledNames(ctx, pid)
	if err != nil || !reflect.DeepEqual(names, []string{"own", "shared", "tracker", "wiki"}) {
		t.Fatalf("pa launches %v, %v", names, err)
	}
	if names, err = store.EnabledNames(ctx, bid); err != nil || !reflect.DeepEqual(names, []string{"muted", "theirs", "wiki"}) {
		t.Fatalf("pb launches %v, %v", names, err)
	}

	// The proxy's check, called directly, with every name in the launch config.
	rig := newMCPRig(t)
	run := &sessionRun{c: rig.runner, projectID: pa, log: zap.NewNop(),
		mcpAllowed: mcpSet([]string{"wiki", "muted", "tracker", "own", "shared", "theirs", "my_mail"})}
	rig.runner.mcp = &mcpProxy{servers: store, client: rig.client}
	for _, name := range []string{"wiki", "tracker", "own", "shared"} {
		r, kind, _ := run.mcpCheck(ctx, name)
		if r == nil || kind != 0 {
			t.Errorf("%s refused: %v", name, kind)
		}
	}
	for _, name := range []string{"muted", "theirs", "my_mail", "missing"} {
		if r, kind, _ := run.mcpCheck(ctx, name); r != nil || kind != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
			t.Errorf("%s was reachable from pa: %+v, %v", name, r, kind)
		}
	}
	// "shared" is pa's own row, not the organization's.
	cfg, _, _ := store.MCPServer(ctx, pa, "shared")
	var projectOwn string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM project_mcp_servers WHERE name = 'shared' AND project_id IS NOT NULL`).Scan(&projectOwn); err != nil || cfg.ID != projectOwn {
		t.Fatalf("shared resolved to %s, want the project's %s, %v", cfg.ID, projectOwn, err)
	}

	// A status write reaches a project server only; the shared rows of the
	// organization and the install keep their status, from any project.
	tiers := map[string]string{"own": MCPTierProject, "tracker": MCPTierOrganization, "wiki": MCPTierInstall, "theirs": MCPTierOrganization, "my_mail": MCPTierPersonal}
	for _, c := range []struct {
		project, name string
		applies       bool
	}{
		{pa, "own", true},
		{pa, "tracker", false},
		{pa, "wiki", false},
		{pa, "theirs", false},
		{pa, "my_mail", false},
		{pb, "tracker", false},
	} {
		var before, after string
		id := ids[c.name]
		_ = pool.QueryRow(ctx, `SELECT status FROM project_mcp_servers WHERE id = $1`, id).Scan(&before)
		if err := store.SetMCPServerStatus(ctx, MCPStatusChange{Tier: tiers[c.name], ProjectID: c.project, Name: c.name, ServerID: id, SeenStatus: before, Status: MCPStatusError, Kind: MCPDetailUnreachable}); err != nil {
			t.Fatal(err)
		}
		_ = pool.QueryRow(ctx, `SELECT status FROM project_mcp_servers WHERE id = $1`, id).Scan(&after)
		if changed := after != before; changed != c.applies {
			t.Errorf("status write of %s from %s changed = %v, want %v", c.name, c.project, changed, c.applies)
		}
	}

	// A dead grant is a fact about the shared connection, so it is written to
	// the shared row (and shows to every project that inherits it); a
	// personal row is not touched.
	for _, c := range []struct {
		name    string
		applies bool
	}{{"tracker", true}, {"wiki", true}, {"my_mail", false}} {
		id := ids[c.name]
		var before, after string
		_ = pool.QueryRow(ctx, `SELECT status FROM project_mcp_servers WHERE id = $1`, id).Scan(&before)
		if err := store.SetMCPServerStatus(ctx, MCPStatusChange{Tier: tiers[c.name], ProjectID: pa, Name: c.name, ServerID: id, SeenStatus: before, Status: MCPStatusNeedsAuth, Kind: MCPDetailRefreshFailed}); err != nil {
			t.Fatal(err)
		}
		var detail string
		_ = pool.QueryRow(ctx, `SELECT status, status_detail FROM project_mcp_servers WHERE id = $1`, id).Scan(&after, &detail)
		if changed := after == MCPStatusNeedsAuth && detail == MCPDetailRefreshFailed.Text(); changed != c.applies {
			t.Errorf("dead grant on %s: status %q detail %q, applies want %v", c.name, after, detail, c.applies)
		}
	}
}

func tierUUID(t *testing.T, s string) (u pgtype.UUID) {
	t.Helper()
	if err := u.Scan(s); err != nil {
		t.Fatal(err)
	}
	return u
}
