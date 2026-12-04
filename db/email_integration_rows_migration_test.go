package db

import (
	"context"
	"strings"
	"testing"
)

// Migration 000104 (IMM-3006, epic IMM-2991): the email backend table goes
// (the backend is an organization_integrations row now), and the built-in MCP
// server names are reserved by the database. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestEmailIntegrationRowsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000104")
	if n < 95 {
		t.Fatalf("%d migrations before 000104, want at least 95; the control is broken", n)
	}
	seedDefaultOrganization(t, pool)
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	const webProject = "88888888-8888-4888-8888-888888888881"
	const otherOrg = "88888888-8888-4888-8888-888888888882"
	org := uuidText(DefaultOrganization())
	for _, sql := range []string{
		`INSERT INTO organizations (id, slug, name, created_by) VALUES ('` + otherOrg + `', 'beta', 'Beta Works', 'u1')`,
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ('` + webProject + `', 'web', 'Web Frontend', 'u1', false, '` + org + `')`,
	} {
		if err := exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	server := func(id, name, scope string) error {
		col := map[string]string{"project": "project_id", "organization": "organization_id", "install": ""}[scope]
		val := map[string]string{"project": webProject, "organization": otherOrg}[scope]
		if col == "" {
			return exec(`INSERT INTO project_mcp_servers (id, name, url, created_by, updated_by) VALUES ($1, $2, 'https://x.example.com/mcp', 'u1', 'u1')`, id, name)
		}
		return exec(`INSERT INTO project_mcp_servers (id, `+col+`, name, url, created_by, updated_by) VALUES ($1, $2, $3, 'https://x.example.com/mcp', 'u1', 'u1')`, id, val, name)
	}
	// The old table holds a backend before the migration.
	if err := exec(`INSERT INTO organization_email_backends (organization_id, kind, sender_address, ses_region, ses_access_key_id, ses_secret_ciphertext, updated_by)
		VALUES ($1, 'ses', 'agents@acme.test', 'us-east-1', 'AKIAFAKE', '\x01', 'u1')`, org); err != nil {
		t.Fatalf("seed backend: %v", err)
	}
	sigBefore := schemaSignature(t, pool)
	up := migrationSection(t, "000104_email_integration_rows.sql", true)

	// A project, an organization and an install server each hold a reserved
	// name: the migration refuses, names them, renames nothing and changes
	// nothing.
	if err := server("88888888-8888-4888-8888-8888888888a1", "huddle_mail", "project"); err != nil {
		t.Fatal(err)
	}
	if err := server("88888888-8888-4888-8888-8888888888a2", "huddle_github", "organization"); err != nil {
		t.Fatal(err)
	}
	if err := server("88888888-8888-4888-8888-8888888888a3", "huddle_goal", "install"); err != nil {
		t.Fatal(err)
	}
	if err := server("88888888-8888-4888-8888-8888888888a4", "huddle_mails", "project"); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Exec(ctx, up)
	if err == nil {
		t.Fatal("the migration ran with reserved server names in use")
	}
	for _, want := range []string{"Web Frontend", "huddle_mail", "Beta Works", "huddle_github", "install tier", "huddle_goal"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not mention %q: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "huddle_mails") {
		t.Errorf("the refusal names a server that is not reserved: %v", err)
	}
	var names string
	if err := pool.QueryRow(ctx, `SELECT string_agg(name, ',' ORDER BY name) FROM project_mcp_servers`).Scan(&names); err != nil || names != "huddle_github,huddle_goal,huddle_mail,huddle_mails" {
		t.Errorf("server names after a refusal = %q (%v), want them untouched", names, err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("a refused migration changed the schema:\n%s", diff)
	}
	var backends int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_email_backends`).Scan(&backends); err != nil || backends != 1 {
		t.Errorf("%d backend rows after a refusal, want 1 (%v)", backends, err)
	}

	// With the clashes gone it runs, drops the table and reserves the names.
	if err := exec(`DELETE FROM project_mcp_servers WHERE name IN ('huddle_mail', 'huddle_github', 'huddle_goal')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)
	for _, l := range sigAfter {
		if strings.Contains(l, "organization_email_backends") {
			t.Errorf("the table survives: %s", l)
		}
	}
	for i, name := range []string{"huddle", "huddle_mail", "huddle_goal", "huddle_github", "huddle_slack", "huddle_google"} {
		id := "88888888-8888-4888-8888-8888888888b" + string(rune('0'+i))
		if err := server(id, name, "project"); err == nil {
			t.Errorf("the table took the reserved name %s", name)
		}
	}
	if err := server("88888888-8888-4888-8888-8888888888c1", "huddle_gizmo", "project"); err != nil {
		t.Errorf("an unreserved huddle_ name was refused: %v", err)
	}

	// Idempotent: running it again changes nothing.
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("a second run changed the schema:\n%s", diff)
	}

	// Down: the empty old table is back, the name check is the old one, and
	// the schema is what it was before.
	if _, err := pool.Exec(ctx, migrationSection(t, "000104_email_integration_rows.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("down left a different schema than before 000104:\n%s", diff)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_email_backends`).Scan(&backends); err != nil || backends != 0 {
		t.Errorf("%d backend rows after down, want an empty table (%v)", backends, err)
	}
	if err := server("88888888-8888-4888-8888-8888888888d1", "huddle_mail", "project"); err != nil {
		t.Errorf("the old check refused huddle_mail: %v", err)
	}
	if err := server("88888888-8888-4888-8888-8888888888d2", "huddle", "project"); err == nil {
		t.Error("the old check took huddle")
	}
}
