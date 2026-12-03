package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The organization and install registries over the real test Postgres
// (IMM-2742): the realm predicates, the audit CHECKs 000047 widened, the
// rule drop and the project's effective list. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestTieredMCPServersOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgB, _ := newUUID()
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'tiermcp-b', 'tiermcp-b', 'u1')`, orgB); err != nil {
		t.Fatal(err)
	}
	orgA := db.DefaultOrganization()
	projA, _ := newUUID()
	projB, _ := newUUID()
	for p, o := range map[pgtype.UUID]pgtype.UUID{projA: orgA, projB: orgB} {
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: p, Slug: "tm-" + uuidString(p)[:8], Name: "tm", CreatedBy: testSub, OrganizationID: o}); err != nil {
			t.Fatal(err)
		}
	}
	api := NewTieredMCPServerAPI(pool, nil)
	api.urls = mcpURLPolicy{resolve: mcpResolve}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	name := "wiki" + strings.ToLower(uuidString(projA)[:4])
	in := func() CreateOrganizationMCPServerInput {
		c := CreateOrganizationMCPServerInput{OrgID: uuidString(orgA)}
		c.Body.Name, c.Body.URL = name, "https://api.example.com/mcp"
		return c
	}
	ci := in()
	orgOut, err := api.CreateOrganization(sctx, &ci)
	if err != nil {
		t.Fatal(err)
	}
	inst := CreateInstallMCPServerInput{}
	inst.Body.Name, inst.Body.URL = name, "https://api.example.com/mcp"
	instOut, err := api.CreateInstall(sctx, &inst)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM project_mcp_servers WHERE name = $1`, name)
	})
	if orgOut.Body.Server.Tier != "organization" || instOut.Body.Server.Tier != "install" {
		t.Fatalf("tiers %s %s", orgOut.Body.Server.Tier, instOut.Body.Server.Tier)
	}
	if _, err := api.CreateInstall(sctx, &inst); err == nil {
		t.Error("a second install server of the same name was stored")
	}
	// Realm isolation in SQL.
	orgSrv, instSrv := mustUUID(t, orgOut.Body.Server.ID), mustUUID(t, instOut.Body.Server.ID)
	if _, err := api.GetInstall(sctx, &InstallMCPServerInput{ServerID: orgOut.Body.Server.ID}); err == nil {
		t.Error("the install route found an organization server")
	}
	if _, err := api.GetOrganization(sctx, &OrganizationMCPServerInput{OrgID: uuidString(orgB), ServerID: orgOut.Body.Server.ID}); err == nil {
		t.Error("another organization found the server")
	}
	if n, _ := q.DeleteMCPServerInRealm(ctx, sqlc.DeleteMCPServerInRealmParams{ID: orgSrv, OrganizationID: orgB}); n != 0 {
		t.Error("another organization deleted the server")
	}
	if n, _ := q.DeleteMCPServerInRealm(ctx, sqlc.DeleteMCPServerInRealmParams{ID: orgSrv, ProjectID: projA}); n != 0 {
		t.Error("a project realm deleted the server")
	}
	if n, _ := q.DeleteMCPServerInRealm(ctx, sqlc.DeleteMCPServerInRealmParams{ID: orgSrv}); n != 0 {
		t.Error("the install realm deleted an organization's server")
	}
	// The effective list: the organization's shadows the install's in A,
	// the install's shows in B.
	view := func(p pgtype.UUID) map[string]string {
		rows, err := q.ListEffectiveProjectMCPServers(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, r := range rows {
			got[r.ProjectMcpServer.Name] = r.Tier
		}
		return got
	}
	if got := view(projA)[name]; got != "organization" {
		t.Errorf("project A sees %q", got)
	}
	if got := view(projB)[name]; got != "install" {
		t.Errorf("project B sees %q", got)
	}
	// A project that creates a server of the name shadows an inherited one,
	// in A the organization's and in B the install's; nothing of an unused name.
	for _, p := range []pgtype.UUID{projA, projB} {
		if ok, err := q.HasInheritedMCPServerNamed(ctx, sqlc.HasInheritedMCPServerNamedParams{ProjectID: p, Name: name}); err != nil || !ok {
			t.Errorf("inherited %v: %v %v", p, ok, err)
		}
	}
	if ok, err := q.HasInheritedMCPServerNamed(ctx, sqlc.HasInheritedMCPServerNamedParams{ProjectID: projB, Name: "nothing" + name}); err != nil || ok {
		t.Errorf("inherited unused name: %v %v", ok, err)
	}
	// Rules: an organization server's removal drops projA's rules only.
	for _, p := range []pgtype.UUID{projA, projB} {
		id, _ := newUUID()
		if _, err := pool.Exec(ctx, `INSERT INTO project_permission_rules (id, project_id, tool_name, created_by) VALUES ($1, $2, $3, 'u1')`, id, p, "mcp__"+name+"__read"); err != nil {
			t.Fatal(err)
		}
	}
	// The install tier's removal drops projB's, and projA keeps its own: it
	// has the organization's server of the name, which it used instead.
	ids, err := q.DeleteInheritedPermissionRulesByToolPrefix(ctx, sqlc.DeleteInheritedPermissionRulesByToolPrefixParams{Prefix: "mcp__" + name + "__", Name: name})
	if err != nil || len(ids) != 1 || ids[0] != projB {
		t.Errorf("install rule drop %v %v", ids, err)
	}
	ids, err = q.DeleteInheritedPermissionRulesByToolPrefix(ctx, sqlc.DeleteInheritedPermissionRulesByToolPrefixParams{OrganizationID: orgA, Prefix: "mcp__" + name + "__", Name: name})
	if err != nil || len(ids) != 1 || ids[0] != projA {
		t.Errorf("organization rule drop %v %v", ids, err)
	}
	// Deletes write the audit rows the widened CHECKs allow.
	if _, err := api.DeleteOrganization(sctx, &OrganizationMCPServerInput{OrgID: uuidString(orgA), ServerID: orgOut.Body.Server.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := api.DeleteInstall(sctx, &InstallMCPServerInput{ServerID: uuidString(instSrv)}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE kind = 'mcp_server' AND subject LIKE $1`, name+"%").Scan(&n); err != nil || n != 2 {
		t.Errorf("organization audit rows %d %v, want 2 (create, delete)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM instance_audit_events WHERE kind = 'mcp_server' AND subject LIKE $1`, name+"%").Scan(&n); err != nil || n != 2 {
		t.Errorf("instance audit rows %d %v, want 2", n, err)
	}
}

// Sealed header credentials over the real tables (IMM-2744): the write, the
// proxy's read through the effective list, the drop on a re-point and on a
// delete, and that no read returns the value.
func TestTieredMCPHeaderSecretsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	orgA := db.DefaultOrganization()
	proj, _ := newUUID()
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: proj, Slug: "th-" + uuidString(proj)[:8], Name: "th", CreatedBy: testSub, OrganizationID: orgA}); err != nil {
		t.Fatal(err)
	}
	api := NewTieredMCPServerAPI(pool, nil).WithSecretBox(box)
	api.urls = mcpURLPolicy{resolve: mcpResolve}
	sctx := noteRequestSession(ctx, &Session{UserID: testSub})
	suffix := strings.ToLower(uuidString(proj)[:4])
	orgName, instName := "orgh"+suffix, "insth"+suffix
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM project_mcp_servers WHERE name = ANY($1)`, []string{orgName, instName})
	})
	const secret = "Bearer db-s3cr3t-0123456789"
	oc := CreateOrganizationMCPServerInput{OrgID: uuidString(orgA)}
	oc.Body = TieredMCPServerFields{Name: orgName, URL: "https://api.example.com/mcp", AuthKind: "header", HeaderName: "X-Org-Key", HeaderValue: secret}
	orgOut, err := api.CreateOrganization(sctx, &oc)
	if err != nil {
		t.Fatal(err)
	}
	ic := CreateInstallMCPServerInput{}
	ic.Body = TieredMCPServerFields{Name: instName, URL: "https://api.example.com/mcp", AuthKind: "header", HeaderName: "X-Inst-Key", HeaderValue: secret + "-inst"}
	instOut, err := api.CreateInstall(sctx, &ic)
	if err != nil {
		t.Fatal(err)
	}
	orgSrv, instSrv := mustUUID(t, orgOut.Body.Server.ID), mustUUID(t, instOut.Body.Server.ID)
	if !orgOut.Body.Server.HeaderValueSet || !instOut.Body.Server.HeaderValueSet || orgOut.Body.Server.HeaderSecretName != "" {
		t.Errorf("servers = %+v / %+v", orgOut.Body.Server, instOut.Body.Server)
	}
	// Sealed at rest, bound to its server.
	ct, err := q.GetMCPServerHeaderSecret(ctx, orgSrv)
	if err != nil || strings.Contains(string(ct), "s3cr3t") {
		t.Fatalf("stored credential: %v", err)
	}
	if _, err := box.Open(ct, mcpTierHeaderAAD(instSrv)); err == nil {
		t.Error("a ciphertext opened as another server's")
	}
	// The proxy reads both through the project's effective list.
	store := NewMCPStore(q, nil, nil).WithTierHeaderSecrets(NewMCPTierHeaderSecrets(q, box))
	for name, want := range map[string][2]string{orgName: {"X-Org-Key", secret}, instName: {"X-Inst-Key", secret + "-inst"}} {
		cfg, ok, err := store.MCPServer(ctx, uuidString(proj), name)
		if err != nil || !ok {
			t.Fatalf("%s: %v %v", name, ok, err)
		}
		h, err := cfg.Credentials.Headers(ctx, false)
		if err != nil || h.Get(want[0]) != want[1] {
			t.Errorf("%s: %v, %v", name, h, err)
		}
	}
	// The reads show the flag, never the value.
	list, err := api.ListInstall(sctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range list.Body.Servers {
		if s.ID == instOut.Body.Server.ID && !s.HeaderValueSet {
			t.Error("the list does not show the credential as set")
		}
	}
	// A re-point without a new value is refused; with one it replaces it.
	pi := &PatchInstallMCPServerInput{ServerID: instOut.Body.Server.ID, Body: TieredMCPServerPatch{URL: ptr("https://mcp.example.org/mcp")}}
	_, err = api.PatchInstall(sctx, pi)
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "header_value is required") {
		t.Errorf("a re-point without a value: %v, want 422 naming header_value", err)
	}
	pi.Body.HeaderValue = ptr("new-value")
	if _, err := api.PatchInstall(sctx, pi); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ := store.MCPServer(ctx, uuidString(proj), instName)
	if h, err := cfg.Credentials.Headers(ctx, false); err != nil || h.Get("X-Inst-Key") != "new-value" {
		t.Errorf("after the re-point: %v, %v", h, err)
	}
	// Leaving header drops it.
	if _, err := api.PatchInstall(sctx, &PatchInstallMCPServerInput{ServerID: instOut.Body.Server.ID, Body: TieredMCPServerPatch{AuthKind: ptr("none")}}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetMCPServerHeaderSecret(ctx, instSrv); err == nil {
		t.Error("leaving header kept the credential")
	}
	// Becoming a header server again stores the header name and the value
	// through the real update query.
	pi2 := &PatchInstallMCPServerInput{ServerID: instOut.Body.Server.ID, Body: TieredMCPServerPatch{AuthKind: ptr("header"), HeaderName: ptr("X-Back"), HeaderValue: ptr("back-value")}}
	if _, err := api.PatchInstall(sctx, pi2); err != nil {
		t.Fatal(err)
	}
	cfg, _, _ = store.MCPServer(ctx, uuidString(proj), instName)
	if h, err := cfg.Credentials.Headers(ctx, false); err != nil || h.Get("X-Back") != "back-value" {
		t.Errorf("after becoming a header server again: %v, %v", h, err)
	}
	// Deleting the server drops it.
	if _, err := api.DeleteOrganization(sctx, &OrganizationMCPServerInput{OrgID: uuidString(orgA), ServerID: orgOut.Body.Server.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetMCPServerHeaderSecret(ctx, orgSrv); err == nil {
		t.Error("a deleted server kept its credential")
	}
	if _, err := api.DeleteInstall(sctx, &InstallMCPServerInput{ServerID: instOut.Body.Server.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetMCPServerHeaderSecret(ctx, instSrv); err == nil {
		t.Error("a deleted install server kept its credential")
	}
	// Nothing is left behind.
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcp_server_header_secrets WHERE server_id IN ($1, $2)`, orgSrv, instSrv).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d credentials left (%v)", n, err)
	}
}
