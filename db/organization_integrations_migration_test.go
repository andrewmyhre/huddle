package db

import (
	"context"
	"testing"
)

// Migration 000086 (IMM-2994, epic IMM-2989): organization_integrations, its
// two partial unique indexes, project_integration_links and the integration
// audit kind. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

const (
	intOrgB  = "99999999-9999-4999-8999-999999999992"
	intProj  = "99999999-9999-4999-8999-999999999993"
	intRowA  = "99999999-9999-4999-8999-9999999999a1"
	intRowB  = "99999999-9999-4999-8999-9999999999a2"
	intRowC  = "99999999-9999-4999-8999-9999999999a3"
	intLinkA = "99999999-9999-4999-8999-9999999999b1"
)

func TestOrganizationIntegrationsMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000086")
	if n < 80 {
		t.Fatalf("%d migrations before 000086, want at least 80; the control is broken", n)
	}
	sigBefore := schemaSignature(t, pool)
	seedDefaultOrganization(t, pool)
	up := migrationSection(t, "000086_organization_integrations.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)
	org := uuidText(DefaultOrganization())
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	must := func(what, sql string, args ...any) {
		t.Helper()
		if err := exec(sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	must("second organization", `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'orgb', 'B', 'u1')`, intOrgB)
	const ins = `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES ($1, $2, $3, $4::jsonb, 'u1')`

	must("a github integration", ins, intRowA, org, "github", `{"installation_id":"42"}`)
	var enabled bool
	var version int
	if err := pool.QueryRow(ctx, `SELECT enabled, secrets_version FROM organization_integrations WHERE id = $1`, intRowA).Scan(&enabled, &version); err != nil || !enabled || version != 1 {
		t.Errorf("defaults = %v %d (%v), want enabled and version 1", enabled, version, err)
	}

	// One row per organization and kind.
	if err := exec(ins, intRowB, org, "github", `{"installation_id":"43"}`); err == nil {
		t.Error("a second github integration for one organization")
	}
	// The partial unique indexes: a bound installation or team cannot be claimed
	// by another organization, and each applies only to its own kind.
	if err := exec(ins, intRowB, intOrgB, "github", `{"installation_id":"42"}`); err == nil {
		t.Error("two organizations claimed one github installation")
	}
	must("a different installation", ins, intRowB, intOrgB, "github", `{"installation_id":"44"}`)
	must("a slack team", ins, intRowC, org, "slack", `{"team_id":"T1"}`)
	if err := exec(`UPDATE organization_integrations SET config = '{"team_id":"T1"}' WHERE id = $1`, intRowC); err != nil {
		t.Errorf("rewriting a team onto itself: %v", err)
	}
	if err := exec(`INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES (gen_random_uuid(), $1, 'slack', '{"team_id":"T1"}', 'u1')`, intOrgB); err == nil {
		t.Error("two organizations claimed one slack team")
	}
	// Other kinds carry no such index: email and google rows may share config.
	must("email in org", ins, "99999999-9999-4999-8999-9999999999c1", org, "email", `{"team_id":"T1","installation_id":"42"}`)
	must("email in org B", ins, "99999999-9999-4999-8999-9999999999c2", intOrgB, "email", `{"team_id":"T1","installation_id":"42"}`)
	// A github row without an installation id is allowed by the index (NULLs
	// are distinct), so a half-configured row does not block the others.
	must("google a", ins, "99999999-9999-4999-8999-9999999999c3", org, "google", `{}`)

	for name, sql := range map[string]string{
		"unknown kind":     `UPDATE organization_integrations SET kind = 'pigeon' WHERE id = '` + intRowB + `'`,
		"array config":     `UPDATE organization_integrations SET config = '[]' WHERE id = '` + intRowB + `'`,
		"version 0":        `UPDATE organization_integrations SET secrets_version = 0 WHERE id = '` + intRowB + `'`,
		"empty updated_by": `UPDATE organization_integrations SET updated_by = '' WHERE id = '` + intRowB + `'`,
		"null config":      `UPDATE organization_integrations SET config = NULL WHERE id = '` + intRowB + `'`,
	} {
		if err := exec(sql); err == nil {
			t.Errorf("the table took %s", name)
		}
	}

	// Links: the key, the checks, and both cascades.
	must("project", `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'p', 'P', 'u1', false, $2)`, intProj, org)
	const link = `INSERT INTO project_integration_links (id, project_id, integration_id, resource_kind, resource_id, resource_label, created_by) VALUES ($1, $2, $3, $4, $5, 'label', 'u1')`
	must("a link", link, intLinkA, intProj, intRowA, "repo", "acme/web")
	if err := exec(link, "99999999-9999-4999-8999-9999999999b2", intProj, intRowA, "repo", "acme/web"); err == nil {
		t.Error("the same resource linked twice")
	}
	must("another resource", link, "99999999-9999-4999-8999-9999999999b2", intProj, intRowA, "repo", "acme/api")
	if err := exec(link, "99999999-9999-4999-8999-9999999999b3", intProj, intRowA, "", "x"); err == nil {
		t.Error("a link with no resource kind")
	}
	if err := exec(link, "99999999-9999-4999-8999-9999999999b3", intProj, intRowA, "repo", ""); err == nil {
		t.Error("a link with no resource id")
	}
	if err := exec(link, "99999999-9999-4999-8999-9999999999b3", intProj, "99999999-9999-4999-8999-9999999999ff", "repo", "x"); err == nil {
		t.Error("a link to an integration that does not exist")
	}
	count := func(sql string, args ...any) int {
		t.Helper()
		var c int
		if err := pool.QueryRow(ctx, sql, args...).Scan(&c); err != nil {
			t.Fatal(err)
		}
		return c
	}
	must("remove integration", `DELETE FROM organization_integrations WHERE id = $1`, intRowA)
	if c := count(`SELECT count(*) FROM project_integration_links`); c != 0 {
		t.Errorf("%d links survive their integration", c)
	}
	must("relink", link, intLinkA, intProj, intRowC, "channel", "C1")
	must("remove project", `DELETE FROM projects WHERE id = $1`, intProj)
	if c := count(`SELECT count(*) FROM project_integration_links`); c != 0 {
		t.Errorf("%d links survive their project", c)
	}
	must("remove org B", `DELETE FROM organizations WHERE id = $1`, intOrgB)
	if c := count(`SELECT count(*) FROM organization_integrations WHERE organization_id = $1`, intOrgB); c != 0 {
		t.Errorf("%d integrations survive their organization", c)
	}

	// The audit kind, and a kind that is neither.
	const aud = `INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', $2, 'set', 'github')`
	if err := exec(aud, org, "integration"); err != nil {
		t.Errorf("audit integration: %v", err)
	}
	if err := exec(aud, org, "integrations"); err == nil {
		t.Error("the audit table took an unknown kind")
	}
	if err := exec(aud, org, "email"); err != nil {
		t.Errorf("the email kind was lost: %v", err)
	}

	// Down: the schema is what 000085 left, the integration audit rows go with
	// their kind and the others stay.
	if _, err := pool.Exec(ctx, migrationSection(t, "000086_organization_integrations.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than before 000086:\n%s", diff)
	}
	if c := count(`SELECT count(*) FROM organization_audit_events WHERE kind = 'email'`); c != 1 {
		t.Errorf("%d email audit rows after the down migration, want 1", c)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}
