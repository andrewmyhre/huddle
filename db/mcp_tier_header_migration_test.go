package db

import (
	"context"
	"testing"
)

// Migration 000051 (IMM-2744, plan item 4d of docs/personal-organization.md):
// the sealed header credential table and the header check that lets an
// organization or install header server leave header_secret_name empty. Runs
// only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestMCPTierHeaderSecretsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000051")
	if n < 40 {
		t.Fatalf("%d migrations before 000051, want at least 40; the control is broken", n)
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
	must(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-a', 'A', 'u1')`, tierOrgA)
	must(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'P', 'u1', false, $2)`, tierProjA, tierOrgA)
	const (
		projHdr = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeee01"
		orgHdr  = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeee02"
		instHdr = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeee03"
	)
	must(`INSERT INTO project_mcp_servers (id, project_id, name, url, auth_kind, header_name, header_secret_name, created_by, updated_by)
		VALUES ($1, $2, 'projhdr', 'https://x.example.com/mcp', 'header', 'X-Key', 'K', 'u1', 'u1')`, projHdr, tierProjA)
	up := migrationSection(t, "000051_mcp_tier_header_secrets.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)
	ins := func(id, project, org, kind, header, secret string) error {
		return exec(`INSERT INTO project_mcp_servers (id, project_id, organization_id, name, url, auth_kind, header_name, header_secret_name, created_by, updated_by)
			VALUES ($1::uuid, NULLIF($2, '')::uuid, NULLIF($3, '')::uuid, 'n' || substr($1::text, 35), 'https://x.example.com/mcp', $4, NULLIF($5, ''), NULLIF($6, ''), 'u1', 'u1')`,
			id, project, org, kind, header, secret)
	}
	// The header check: a header server names its header; only a project
	// server names a project secret.
	for name, err := range map[string]error{
		"an organization header server, no project secret": ins(orgHdr, "", tierOrgA, "header", "X-Key", ""),
		"an install header server, no project secret":      ins(instHdr, "", "", "header", "X-Key", ""),
	} {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"an organization header server naming a project secret": ins("eeeeeeee-eeee-4eee-8eee-eeeeeeeeee04", "", tierOrgA, "header", "X-Key", "K"),
		"an install header server naming a project secret":      ins("eeeeeeee-eeee-4eee-8eee-eeeeeeeeee05", "", "", "header", "X-Key", "K"),
		"a header server with no header name":                   ins("eeeeeeee-eeee-4eee-8eee-eeeeeeeeee06", "", "", "header", "", ""),
		"a project header server with no project secret":        ins("eeeeeeee-eeee-4eee-8eee-eeeeeeeeee07", tierProjA, "", "header", "X-Key", ""),
		"an oauth server with a header name":                    ins("eeeeeeee-eeee-4eee-8eee-eeeeeeeeee08", "", "", "oauth", "X-Key", ""),
		"an oauth server naming a project secret":               ins("eeeeeeee-eeee-4eee-8eee-eeeeeeeeee09", "", "", "oauth", "", "K"),
	} {
		if err == nil {
			t.Errorf("the table took %s", name)
		}
	}
	// A sealed credential: one per server, only for a server that exists, gone
	// with it.
	seal := func(id string) error {
		return exec(`INSERT INTO mcp_server_header_secrets (server_id, value_ciphertext, updated_by) VALUES ($1, '\x01', 'u1')`, id)
	}
	must(`INSERT INTO mcp_server_header_secrets (server_id, value_ciphertext, updated_by) VALUES ($1, '\x01', 'u1')`, orgHdr)
	if err := seal(orgHdr); err == nil {
		t.Error("a second credential for one server")
	}
	if err := seal("eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeff"); err == nil {
		t.Error("a credential for a server that does not exist")
	}
	if err := exec(`INSERT INTO mcp_server_header_secrets (server_id, value_ciphertext, updated_by) VALUES ($1, '\x01', '')`, instHdr); err == nil {
		t.Error("a credential with no writer")
	}
	must(`DELETE FROM project_mcp_servers WHERE id = $1`, orgHdr)
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcp_server_header_secrets`).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d credentials survive their server (%v)", left, err)
	}
	// Down: the organization and install header servers cannot exist under the
	// old check, so they go; the project's stays; the schema is 000050's.
	must(`INSERT INTO mcp_server_header_secrets (server_id, value_ciphertext, updated_by) VALUES ($1, '\x01', 'u1')`, instHdr)
	if _, err := pool.Exec(ctx, migrationSection(t, "000051_mcp_tier_header_secrets.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than before:\n%s", diff)
	}
	var servers int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_mcp_servers WHERE auth_kind = 'header'`).Scan(&servers); err != nil || servers != 1 {
		t.Errorf("down left %d header servers, want the project's only (%v)", servers, err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}
