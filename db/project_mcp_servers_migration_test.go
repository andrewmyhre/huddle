package db

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 000033 (IMM-2673, epic IMM-2672): project_mcp_servers and
// project_mcp_oauth, and the mcp_server audit kind. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).

const (
	mcpTestProject = "44444444-4444-4444-8444-4444444444a1"
	mcpTestServer  = "77777777-7777-4777-8777-777777777771"
)

// migrateBefore migrates a fresh schema up to, not including, the migration
// whose name starts with next, and returns its pool.
func migrateBefore(t *testing.T, next string) (*pgxpool.Pool, int) {
	t.Helper()
	cfg := testSchema(t)
	pool := testPool(t, cfg)
	full := AppMigration()
	part := fstest.MapFS{}
	entries, err := fs.ReadDir(full.FS, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() >= next {
			continue
		}
		b, err := fs.ReadFile(full.FS, e.Name())
		if err != nil {
			t.Fatal(err)
		}
		part[e.Name()] = &fstest.MapFile{Data: b}
	}
	if err := coredb.MigrateWithConfig(context.Background(), cfg.ConnConfig, coredb.Migration{Name: full.Name, Table: full.Table, FS: part}); err != nil {
		t.Fatalf("migrate before %s: %v", next, err)
	}
	return pool, len(part)
}

// TestProjectMCPServersMigration: 000033 creates both tables with their
// checks, keys and cascades, accepts the mcp_server audit kind, and its down
// migration returns the schema to exactly what 000032 left (and the up
// migration then repeats).
func TestProjectMCPServersMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000033")
	if n != 32 {
		t.Fatalf("%d migrations before 000033, want 32; the control is broken", n)
	}
	sigBefore := schemaSignature(t, pool)
	for _, l := range sigBefore {
		if strings.Contains(l, "mcp") {
			t.Fatalf("the schema before 000033 already names mcp: %s", l)
		}
	}
	seedDefaultOrganization(t, pool)

	up := migrationSection(t, "000033_project_mcp_servers.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)

	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'mcp', 'Mcp', 'u1', false, $2)`, mcpTestProject, uuidText(DefaultOrganization())); err != nil {
		t.Fatal(err)
	}
	insert := func(id, name, url, transport, authKind, hdr, hdrSecret, status string) error {
		return exec(`INSERT INTO project_mcp_servers (id, project_id, name, url, transport, auth_kind, header_name, header_secret_name, status, created_by, updated_by)
			VALUES ($1, $2, $3, $4, $5, $6, NULLIF($7, ''), NULLIF($8, ''), $9, 'u1', 'u1')`,
			id, mcpTestProject, name, url, transport, authKind, hdr, hdrSecret, status)
	}
	if err := insert(mcpTestServer, "monarch", "https://api.monarch.com/mcp", "http", "oauth", "", "", "needs_auth"); err != nil {
		t.Fatalf("a valid server: %v", err)
	}
	// Column defaults: a row with only the required columns is an enabled
	// oauth http server needing auth.
	if err := exec(`INSERT INTO project_mcp_servers (id, project_id, name, url, created_by, updated_by)
		VALUES ('77777777-7777-4777-8777-777777777772', $1, 'defaults', 'https://x.example.com/mcp', 'u1', 'u1')`, mcpTestProject); err != nil {
		t.Fatal(err)
	}
	var transport, authKind, status string
	var enabled bool
	if err := pool.QueryRow(ctx, `SELECT transport, auth_kind, status, enabled FROM project_mcp_servers WHERE name = 'defaults'`).Scan(&transport, &authKind, &status, &enabled); err != nil ||
		transport != "http" || authKind != "oauth" || status != "needs_auth" || !enabled {
		t.Errorf("defaults = %s %s %s %v (%v), want http oauth needs_auth true", transport, authKind, status, enabled, err)
	}

	for name, err := range map[string]error{
		"upper-case name":      insert("77777777-7777-4777-8777-777777777773", "Monarch", "https://x.example.com", "http", "oauth", "", "", "needs_auth"),
		"leading digit":        insert("77777777-7777-4777-8777-777777777774", "1abc", "https://x.example.com", "http", "oauth", "", "", "needs_auth"),
		"hyphen":               insert("77777777-7777-4777-8777-777777777775", "a-b", "https://x.example.com", "http", "oauth", "", "", "needs_auth"),
		"33 characters":        insert("77777777-7777-4777-8777-777777777776", strings.Repeat("a", 33), "https://x.example.com", "http", "oauth", "", "", "needs_auth"),
		"reserved huddle":      insert("77777777-7777-4777-8777-777777777777", "huddle", "https://x.example.com", "http", "oauth", "", "", "needs_auth"),
		"duplicate name":       insert("77777777-7777-4777-8777-777777777778", "monarch", "https://y.example.com", "http", "oauth", "", "", "needs_auth"),
		"transport":            insert("77777777-7777-4777-8777-777777777779", "t1", "https://x.example.com", "ws", "oauth", "", "", "needs_auth"),
		"auth kind":            insert("77777777-7777-4777-8777-77777777777a", "t2", "https://x.example.com", "http", "basic", "", "", "needs_auth"),
		"status":               insert("77777777-7777-4777-8777-77777777777b", "t3", "https://x.example.com", "http", "oauth", "", "", "broken"),
		"header kind, no name": insert("77777777-7777-4777-8777-77777777777c", "t4", "https://x.example.com", "http", "header", "", "", "connected"),
		"oauth with a header":  insert("77777777-7777-4777-8777-77777777777d", "t5", "https://x.example.com", "http", "oauth", "X-Key", "KEY", "needs_auth"),
		"empty url":            insert("77777777-7777-4777-8777-77777777777e", "t6", "", "http", "oauth", "", "", "needs_auth"),
	} {
		if err == nil {
			t.Errorf("the table took a server with %s", name)
		}
	}
	if err := insert("77777777-7777-4777-8777-77777777777f", "hdr", "https://x.example.com", "sse", "header", "X-Key", "MCP_KEY", "connected"); err != nil {
		t.Errorf("a valid header server: %v", err)
	}
	// The same name in another project is fine.
	if err := exec(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ('44444444-4444-4444-8444-4444444444a2', 'mcp2', 'Mcp2', 'u1', false, $1)`, uuidText(DefaultOrganization())); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO project_mcp_servers (id, project_id, name, url, created_by, updated_by)
		VALUES ('77777777-7777-4777-8777-777777777780', '44444444-4444-4444-8444-4444444444a2', 'monarch', 'https://x.example.com', 'u1', 'u1')`); err != nil {
		t.Errorf("the same name in another project: %v", err)
	}

	// The OAuth row: one per server, a known registration kind, and gone
	// with its server.
	if err := exec(`INSERT INTO project_mcp_oauth (server_id) VALUES ($1)`, mcpTestServer); err != nil {
		t.Fatalf("an empty oauth row: %v", err)
	}
	if err := exec(`INSERT INTO project_mcp_oauth (server_id) VALUES ($1)`, mcpTestServer); err == nil {
		t.Error("a second oauth row for one server")
	}
	if err := exec(`INSERT INTO project_mcp_oauth (server_id) VALUES ('77777777-7777-4777-8777-7777777777ff')`); err == nil {
		t.Error("an oauth row for no server")
	}
	if err := exec(`UPDATE project_mcp_oauth SET registration_kind = 'magic' WHERE server_id = $1`, mcpTestServer); err == nil {
		t.Error("the oauth table took an unknown registration kind")
	}
	if err := exec(`UPDATE project_mcp_oauth SET registration_kind = 'dynamic', client_id = 'c', access_ciphertext = '\x01', scopes = ARRAY['mcp:read'] WHERE server_id = $1`, mcpTestServer); err != nil {
		t.Errorf("a connected oauth row: %v", err)
	}

	// The audit kind.
	for _, a := range []string{"set", "replace", "delete"} {
		if err := exec(`INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', 'mcp_server', $2, 'monarch')`, mcpTestProject, a); err != nil {
			t.Errorf("audit mcp_server %s: %v", a, err)
		}
	}
	if err := exec(`INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', 'mcp', 'set', 'monarch')`, mcpTestProject); err == nil {
		t.Error("the audit table took an unknown kind")
	}

	// Deleting a server deletes its oauth row; deleting a project, both.
	if err := exec(`DELETE FROM project_mcp_servers WHERE id = $1`, mcpTestServer); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_oauth`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d oauth rows survive their server (%v)", rows, err)
	}
	if err := exec(`INSERT INTO project_mcp_oauth (server_id) VALUES ('77777777-7777-4777-8777-77777777777f')`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM projects WHERE id = $1`, mcpTestProject); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_servers WHERE project_id = $1`, mcpTestProject).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("project_mcp_servers keeps %d rows of a deleted project (%v)", rows, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_oauth`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("project_mcp_oauth keeps %d rows of a deleted project (%v)", rows, err)
	}

	// Down: the schema is what 000032 left, line for line, and the mcp_server
	// audit rows are gone with their kind.
	if err := exec(`INSERT INTO project_audit_events (id, project_id, actor, kind, action, subject)
		VALUES (gen_random_uuid(), '44444444-4444-4444-8444-4444444444a2', 'u1', 'mcp_server', 'set', 'monarch')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, migrationSection(t, "000033_project_mcp_servers.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than 000032:\n%s", diff)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_audit_events WHERE kind = 'mcp_server'`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d mcp_server audit rows survive the down migration (%v)", rows, err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}
