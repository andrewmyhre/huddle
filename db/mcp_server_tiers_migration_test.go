package db

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// Migration 000041 (IMM-2741, plan item 4a of docs/personal-organization.md):
// the tier columns of project_mcp_servers, the tier check, names unique per
// tier, and project_mcp_overrides. Runs only where HUDDLE_TEST_DATABASE_URL
// is set (CI).

const (
	tierOrgA     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
	tierOrgB     = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2"
	tierProjA    = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb1" // in org A
	tierProjA2   = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb2" // in org A
	tierProjB    = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbb3" // in org B
	tierLegacy   = "cccccccc-cccc-4ccc-8ccc-ccccccccccc0"
	tierServerID = "cccccccc-cccc-4ccc-8ccc-cccccccccc%02d"
)

func TestMCPServerTiersMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000041")
	if n != 40 {
		t.Fatalf("%d migrations before 000041, want 40; the control is broken", n)
	}
	sigBefore := schemaSignature(t, pool)
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	seedDefaultOrganization(t, pool)
	must(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-a', 'A', 'u1'), ($2, 'org-b', 'B', 'u1')`, tierOrgA, tierOrgB)
	for _, p := range [][2]string{{tierProjA, tierOrgA}, {tierProjA2, tierOrgA}, {tierProjB, tierOrgB}} {
		must(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, $2, 'P', 'u1', false, $3)`, p[0], "p"+p[0][len(p[0])-1:], p[1])
	}
	// A project server as it exists before the migration, with an OAuth row.
	must(`INSERT INTO project_mcp_servers (id, project_id, name, url, created_by, updated_by) VALUES ($1, $2, 'legacy', 'https://x.example.com/mcp', 'u1', 'u1')`, tierLegacy, tierProjA)
	must(`INSERT INTO project_mcp_oauth (server_id) VALUES ($1)`, tierLegacy)
	var legacyBefore string
	if err := pool.QueryRow(ctx, `SELECT row(s.*)::text FROM project_mcp_servers s WHERE id = $1`, tierLegacy).Scan(&legacyBefore); err != nil {
		t.Fatal(err)
	}

	up := migrationSection(t, "000041_mcp_server_tiers.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)

	// Existing project rows are unchanged: the same values, no tier columns
	// set, and their OAuth row still there.
	var legacyAfter string
	if err := pool.QueryRow(ctx, `SELECT row(s.id, s.project_id, s.name, s.url, s.transport, s.auth_kind, s.header_name, s.header_secret_name, s.enabled, s.status, s.status_detail, s.created_by, s.updated_by, s.created_at, s.updated_at, s.oauth_callback)::text FROM project_mcp_servers s WHERE id = $1`, tierLegacy).Scan(&legacyAfter); err != nil {
		t.Fatal(err)
	}
	if legacyBefore != legacyAfter {
		t.Errorf("a project row changed:\n before %s\n after  %s", legacyBefore, legacyAfter)
	}
	var orgSet, ownerSet bool
	var oauthRows int
	if err := pool.QueryRow(ctx, `SELECT organization_id IS NOT NULL, owner_user_id IS NOT NULL, (SELECT count(*) FROM project_mcp_oauth WHERE server_id = s.id) FROM project_mcp_servers s WHERE id = $1`, tierLegacy).Scan(&orgSet, &ownerSet, &oauthRows); err != nil {
		t.Fatal(err)
	}
	if orgSet || ownerSet || oauthRows != 1 {
		t.Errorf("a project row got organization %v, owner %v, %d oauth rows; want false, false, 1", orgSet, ownerSet, oauthRows)
	}
	// The old per-project key still holds.
	if err := exec(`INSERT INTO project_mcp_servers (id, project_id, name, url, created_by, updated_by) VALUES ($1, $2, 'legacy', 'https://y.example.com', 'u1', 'u1')`, "cccccccc-cccc-4ccc-8ccc-ccccccccccc9", tierProjA); err == nil {
		t.Error("two project servers of one name in one project")
	}

	must(`INSERT INTO users (subject) VALUES ('alice'), ('bob')`)
	seq := 0
	insert := func(project, org, owner, name string) error {
		seq++
		return exec(`INSERT INTO project_mcp_servers (id, project_id, organization_id, owner_user_id, name, url, created_by, updated_by)
			VALUES ($1, NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, NULLIF($4, ''), $5, 'https://x.example.com', 'u1', 'u1')`,
			strings.Replace(tierServerID, "%02d", string(rune('0'+seq/10))+string(rune('0'+seq%10)), 1), project, org, owner, name)
	}

	// Each tier shape is accepted; two tiers on one row are not.
	for name, err := range map[string]error{
		"project":      insert(tierProjB, "", "", "proj"),
		"organization": insert("", tierOrgA, "", "orgsrv"),
		"personal":     insert("", "", "alice", "my_monarch"),
		"install":      insert("", "", "", "instsrv"),
	} {
		if err != nil {
			t.Errorf("a valid %s server: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"project and organization":    insert(tierProjA, tierOrgA, "", "bad1"),
		"project and owner":           insert(tierProjA, "", "alice", "my_bad2"),
		"organization and owner":      insert("", tierOrgA, "alice", "my_bad3"),
		"all three":                   insert(tierProjA, tierOrgA, "alice", "my_bad4"),
		"an unknown organization":     insert("", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaff", "", "bad5"),
		"an unknown owner":            insert("", "", "nobody", "my_bad6"),
		"a personal name without my_": insert("", "", "alice", "monarch"),
	} {
		if err == nil {
			t.Errorf("the table took a server with %s", name)
		}
	}

	// Names are unique per tier and may repeat across tiers.
	for name, err := range map[string]error{
		"organization twice": insert("", tierOrgA, "", "orgsrv"),
		"personal twice":     insert("", "", "alice", "my_monarch"),
		"install twice":      insert("", "", "", "instsrv"),
	} {
		if err == nil {
			t.Errorf("the table took %s", name)
		}
	}
	for name, err := range map[string]error{
		"an organization name in another organization": insert("", tierOrgB, "", "orgsrv"),
		"the same personal name for another owner":     insert("", "", "bob", "my_monarch"),
		"an organization name as a project's":          insert(tierProjA2, "", "", "orgsrv"),
		"an install name as an organization's":         insert("", tierOrgA, "", "instsrv"),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	// A connection is one row per server at every tier.
	var orgServer string
	if err := pool.QueryRow(ctx, `SELECT id::text FROM project_mcp_servers WHERE name = 'orgsrv' AND organization_id = $1`, tierOrgA).Scan(&orgServer); err != nil {
		t.Fatal(err)
	}
	must(`INSERT INTO project_mcp_oauth (server_id) VALUES ($1)`, orgServer)
	if err := exec(`INSERT INTO project_mcp_oauth (server_id) VALUES ($1)`, orgServer); err == nil {
		t.Error("a second oauth row for one organization server")
	}

	// Overrides: only for a server the project inherits.
	var instServer, personal, ownProject string
	for name, dst := range map[string]*string{"instsrv": &instServer, "proj": &ownProject} {
		if err := pool.QueryRow(ctx, `SELECT id::text FROM project_mcp_servers WHERE name = $1 AND ($1 = 'proj' OR organization_id IS NULL)`, name).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.QueryRow(ctx, `SELECT id::text FROM project_mcp_servers WHERE name = 'my_monarch' AND owner_user_id = 'alice'`).Scan(&personal); err != nil {
		t.Fatal(err)
	}
	override := func(project, server string, enabled bool) error {
		return exec(`INSERT INTO project_mcp_overrides (project_id, server_id, enabled, created_by) VALUES ($1, $2, $3, 'u1')`, project, server, enabled)
	}
	for name, err := range map[string]error{
		"an organization server of its organization": override(tierProjA, orgServer, false),
		"an install server":                          override(tierProjA, instServer, false),
	} {
		if err != nil {
			t.Errorf("an override of %s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"an organization server of another organization": override(tierProjB, orgServer, false),
		"a project's own server":                         override(tierProjB, ownProject, false),
		"a personal server":                              override(tierProjA, personal, false),
		"an unknown server":                              override(tierProjA, "cccccccc-cccc-4ccc-8ccc-cccccccccfff", false),
		"an unknown project":                             override("bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbfff", instServer, false),
		"a second override of one pair":                  override(tierProjA, orgServer, true),
	} {
		if err == nil {
			t.Errorf("the table took an override of %s", name)
		}
	}
	// Moving an override onto a server the project does not inherit is also
	// refused: the trigger covers updates of its key columns.
	if err := exec(`UPDATE project_mcp_overrides SET server_id = $1 WHERE project_id = $2 AND server_id = $3`, personal, tierProjA, orgServer); err == nil {
		t.Error("an override moved onto a personal server")
	}

	// Overrides go with their project and with their server.
	var n2 int
	must(`DELETE FROM project_mcp_servers WHERE id = $1`, instServer)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_overrides WHERE server_id = $1`, instServer).Scan(&n2); err != nil || n2 != 0 {
		t.Errorf("%d overrides survive their server (%v)", n2, err)
	}
	must(`DELETE FROM projects WHERE id = $1`, tierProjA)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_overrides WHERE project_id = $1`, tierProjA).Scan(&n2); err != nil || n2 != 0 {
		t.Errorf("%d overrides survive their project (%v)", n2, err)
	}
	// Deleting an organization or a user deletes their servers.
	must(`DELETE FROM users WHERE subject = 'bob'`)
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_servers WHERE owner_user_id = 'bob'`).Scan(&n2); err != nil || n2 != 0 {
		t.Errorf("%d servers survive their owner (%v)", n2, err)
	}

	// Down: the project rows go back into the old shape, the other tiers
	// are dropped, and the schema is what 000039 left.
	must(`DELETE FROM project_mcp_overrides`)
	if _, err := pool.Exec(ctx, migrationSection(t, "000041_mcp_server_tiers.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than 000040:\n%s", diff)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_servers`).Scan(&n2); err != nil || n2 < 1 {
		t.Errorf("down left %d project servers, want the legacy one at least (%v)", n2, err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}

// TestEffectiveProjectMCPServers: the effective list of a project is its own
// servers, its organization's and the install's, one per name, the nearest
// tier winning a name, with the project's override applied and personal
// servers never inherited.
func TestEffectiveProjectMCPServers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	pool := testPool(t, cfg)
	migrateUp(t, cfg)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-a', 'A', 'u1'), ($2, 'org-b', 'B', 'u1')`, tierOrgA, tierOrgB)
	exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $2), ($3, 'pb', 'P', 'u1', false, $4)`, tierProjA, tierOrgA, tierProjB, tierOrgB)
	exec(`INSERT INTO users (subject) VALUES ('alice')`)
	add := func(id, project, org, owner, name string, enabled bool) {
		t.Helper()
		exec(`INSERT INTO project_mcp_servers (id, project_id, organization_id, owner_user_id, name, url, enabled, created_by, updated_by)
			VALUES ($1, NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, NULLIF($4, ''), $5, 'https://x.example.com', $6, 'u1', 'u1')`, id, project, org, owner, name, enabled)
	}
	const i1, i2, o1, o2, p1, m1, ob = "dddddddd-dddd-4ddd-8ddd-ddddddddddd1", "dddddddd-dddd-4ddd-8ddd-ddddddddddd2", "dddddddd-dddd-4ddd-8ddd-ddddddddddd3",
		"dddddddd-dddd-4ddd-8ddd-ddddddddddd4", "dddddddd-dddd-4ddd-8ddd-ddddddddddd5", "dddddddd-dddd-4ddd-8ddd-ddddddddddd6", "dddddddd-dddd-4ddd-8ddd-ddddddddddd7"
	add(i1, "", "", "", "shared", true)       // install, shadowed by org
	add(i2, "", "", "", "wiki", true)         // install, overridden off by the project
	add(o1, "", tierOrgA, "", "shared", true) // org, shadowed by project
	add(o2, "", tierOrgA, "", "tracker", true)
	add(p1, tierProjA, "", "", "shared", true)
	add(m1, "", "", "alice", "my_mail", true)
	add(ob, "", tierOrgB, "", "other", true) // another organization's
	const ip, op, pt, ot = "dddddddd-dddd-4ddd-8ddd-ddddddddddd8", "dddddddd-dddd-4ddd-8ddd-ddddddddddd9", "dddddddd-dddd-4ddd-8ddd-dddddddddde1", "dddddddd-dddd-4ddd-8ddd-dddddddddde2"
	add(ip, "", "", "", "pick", true) // install and organization only: the organization wins
	add(op, "", tierOrgA, "", "pick", true)
	add(pt, tierProjA, "", "", "twice", true) // project and organization only: the project wins
	add(ot, "", tierOrgA, "", "twice", true)
	exec(`INSERT INTO project_mcp_overrides (project_id, server_id, enabled, created_by) VALUES ($1, $2, false, 'u1')`, tierProjA, i2)

	type want struct {
		id, tier  string
		override  string // "", "false" or "true"
		effective bool
	}
	check := func(project string, wants map[string]want) {
		t.Helper()
		var pid pgtype.UUID
		if err := pid.Scan(project); err != nil {
			t.Fatal(err)
		}
		rows, err := sqlc.New(pool).ListEffectiveProjectMCPServers(ctx, pid)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]want{}
		for _, r := range rows {
			w := want{id: uuidString(r.ProjectMcpServer.ID), tier: r.Tier, effective: r.EffectiveEnabled}
			if r.OverrideEnabled.Valid {
				w.override = fmt.Sprint(r.OverrideEnabled.Bool)
			}
			if _, dup := got[r.ProjectMcpServer.Name]; dup {
				t.Errorf("name %s listed twice", r.ProjectMcpServer.Name)
			}
			got[r.ProjectMcpServer.Name] = w
		}
		if fmt.Sprint(got) != fmt.Sprint(wants) {
			t.Errorf("effective list of %s =\n %v\nwant\n %v", project, got, wants)
		}
	}
	// Project A: its own shared shadows the org's and the install's; the
	// org's tracker and the install's wiki come through, the wiki switched
	// off by the override; nothing of org B's or alice's.
	check(tierProjA, map[string]want{
		"shared":  {p1, "project", "", true},
		"tracker": {o2, "organization", "", true},
		"wiki":    {i2, "install", "false", false},
		"pick":    {op, "organization", "", true},
		"twice":   {pt, "project", "", true},
	})
	// Project B (another organization): the install's two, org B's one.
	check(tierProjB, map[string]want{
		"shared": {i1, "install", "", true},
		"wiki":   {i2, "install", "", true},
		"other":  {ob, "organization", "", true},
		"pick":   {ip, "install", "", true},
	})
	// An override back to true, and a server disabled at its own tier.
	exec(`UPDATE project_mcp_overrides SET enabled = true WHERE project_id = $1`, tierProjA)
	exec(`UPDATE project_mcp_servers SET enabled = false WHERE id = $1`, o2)
	check(tierProjA, map[string]want{
		"shared":  {p1, "project", "", true},
		"tracker": {o2, "organization", "", false},
		"wiki":    {i2, "install", "true", true},
		"pick":    {op, "organization", "", true},
		"twice":   {pt, "project", "", true},
	})
	// An override of true cannot turn on a server disabled at its own tier.
	exec(`INSERT INTO project_mcp_overrides (project_id, server_id, enabled, created_by) VALUES ($1, $2, true, 'u1')`, tierProjA, o2)
	check(tierProjA, map[string]want{
		"shared":  {p1, "project", "", true},
		"tracker": {o2, "organization", "true", false},
		"wiki":    {i2, "install", "true", true},
		"pick":    {op, "organization", "", true},
		"twice":   {pt, "project", "", true},
	})
	// A project's own disabled server still shadows the inherited one.
	exec(`UPDATE project_mcp_servers SET enabled = false WHERE id = $1`, pt)
	check(tierProjA, map[string]want{
		"shared":  {p1, "project", "", true},
		"tracker": {o2, "organization", "true", false},
		"wiki":    {i2, "install", "true", true},
		"pick":    {op, "organization", "", true},
		"twice":   {pt, "project", "", false},
	})
}

func uuidString(u pgtype.UUID) string {
	b := u.Bytes
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
