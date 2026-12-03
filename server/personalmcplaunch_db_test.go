package server

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The SQL of the personal launch rules (IMM-2747) over the real test
// Postgres: the owner's enabled servers, the store's owner-scoped lookup, and
// the creator of a project token. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestPersonalMCPLaunchQueriesOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	const ua, ub = "500000000000000000001", "500000000000000000002"
	for _, sub := range []string{ua, ub} {
		if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: sub, Name: "Name " + sub, Email: sub + "@example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	add := func(owner, name string, enabled bool) pgtype.UUID {
		t.Helper()
		id, _ := newUUID()
		if _, err := q.InsertPersonalMCPServer(ctx, sqlc.InsertPersonalMCPServerParams{
			ID: id, OwnerUserID: pgtype.Text{String: owner, Valid: true}, Name: name, Url: "https://" + name + ".example/mcp",
			Transport: "http", AuthKind: "none", OauthCallback: "web", Enabled: enabled, Status: MCPStatusConnected,
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	add(ua, "my_c", true)
	aid := add(ua, "my_a", true)
	add(ua, "my_off", false)
	add(ub, "my_b", true)
	names := func(owner string) []string {
		rows, err := q.ListEnabledPersonalMCPServers(ctx, pgtype.Text{String: owner, Valid: true})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Name)
		}
		return out
	}
	if got := names(ua); !slices.Equal(got, []string{"my_a", "my_c"}) {
		t.Errorf("alice's enabled servers = %v, want my_a, my_c by name and not the disabled one", got)
	}
	if got := names(ub); !slices.Equal(got, []string{"my_b"}) {
		t.Errorf("bob's enabled servers = %v", got)
	}
	if got := names("nobody"); len(got) != 0 {
		t.Errorf("a stranger's servers = %v, want none", got)
	}

	project, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: project, Slug: "personal-launch", Name: "p", CreatedBy: ua, OrganizationID: db.DefaultOrganization()}); err != nil {
		t.Fatal(err)
	}
	s := NewMCPStore(q, nil, nil)
	pid := uuidString(project)
	if cfg, ok, err := s.MCPServer(withMCPOwner(ctx, ua), pid, "my_a"); err != nil || !ok || cfg.Tier != MCPTierPersonal || cfg.ID != uuidString(aid) {
		t.Errorf("alice's lookup = %+v %v %v, want her personal server", cfg, ok, err)
	}
	if _, ok, err := s.MCPServer(withMCPOwner(ctx, ub), pid, "my_a"); ok || err != nil {
		t.Errorf("bob found alice's server: %v %v", ok, err)
	}
	if _, ok, err := s.MCPServer(ctx, pid, "my_a"); ok || err != nil {
		t.Errorf("a lookup with no owner found a personal server: %v %v", ok, err)
	}
	if n, who, err := s.PersonalLaunch(ctx, ua); err != nil || !slices.Equal(n, []string{"my_a", "my_c"}) || who != "Name "+ua {
		t.Errorf("PersonalLaunch = %v %q %v", n, who, err)
	}

	// The creator of a project token, which a personal MCP call made for the
	// token's message acts for (IMM-2782): the project's token by name, and no
	// row for another project's or an unknown name.
	tid, _ := newUUID()
	if _, err := q.CreateProjectToken(ctx, sqlc.CreateProjectTokenParams{
		ID: tid, Scope: "project", ProjectID: project, Name: "ci", SecretSha256: make([]byte, 32), Role: "Agent Client", CreatedBy: ua,
	}); err != nil {
		t.Fatal(err)
	}
	if by, ok, err := s.ProjectTokenCreator(ctx, pid, "ci"); err != nil || !ok || by != ua {
		t.Errorf("ProjectTokenCreator = %q %v %v, want alice", by, ok, err)
	}
	if _, ok, err := s.ProjectTokenCreator(ctx, pid, "nope"); ok || err != nil {
		t.Errorf("an unknown token: %v %v, want none", ok, err)
	}
	other, _ := newUUID()
	if _, ok, err := s.ProjectTokenCreator(ctx, uuidString(other), "ci"); ok || err != nil {
		t.Errorf("another project's token: %v %v, want none", ok, err)
	}
}
