package db

import (
	"context"
	"fmt"
	"testing"
)

// Migration 000057 (IMM-2837, epic IMM-2836): project_tokens gains a scope
// (project, organization, install), a nullable project_id and an
// organization_id. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).
//
// Each CHECK and key has its own refusal below, so a mutant that drops one
// leaves a row in the table that the test then names.
func TestTokenScopesMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000057")
	if n < 40 {
		t.Fatalf("%d migrations before 000057, want at least 40; the control is broken", n)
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
	const (
		orgA     = "ffffffff-0000-4000-8000-0000000000a1"
		orgB     = "ffffffff-0000-4000-8000-0000000000b1"
		orgGone  = "ffffffff-0000-4000-8000-0000000000c1"
		projA    = "ffffffff-0000-4000-8000-0000000000a2"
		projB    = "ffffffff-0000-4000-8000-0000000000b2"
		oldToken = "ffffffff-0000-4000-8000-000000000001"
	)
	seedDefaultOrganization(t, pool)
	must(`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'org-a', 'A', 'u1'), ($2, 'org-b', 'B', 'u1')`, orgA, orgB)
	must(`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id) VALUES ($1, 'pa', 'PA', 'u1', false, $3), ($2, 'pb', 'PB', 'u1', false, $3)`,
		projA, projB, DefaultOrganizationID)
	// A token that exists before the migration is a project token after it.
	must(`INSERT INTO project_tokens (id, project_id, name, secret_sha256, role, created_by)
		VALUES ($1, $2, 'old', sha256('old'::bytea), 'Agent Client', 'u1')`, oldToken, projA)

	up := migrationSection(t, "000057_token_scopes.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)
	var scope string
	var orgID *string
	if err := pool.QueryRow(ctx, `SELECT scope, organization_id::text FROM project_tokens WHERE id = $1`, oldToken).Scan(&scope, &orgID); err != nil || scope != "project" || orgID != nil {
		t.Fatalf("the old token is %q org %v (%v), want a project token", scope, orgID, err)
	}

	seq := 0
	ins := func(scope, project, org, name, role string, expires bool, perms []string) error {
		seq++
		exp := "NULL"
		if expires {
			exp = "now() + interval '1 day'"
		}
		return exec(fmt.Sprintf(`INSERT INTO project_tokens (id, scope, project_id, organization_id, name, secret_sha256, role, created_by, expires_at, permissions)
			VALUES ($1::uuid, $2, NULLIF($3, '')::uuid, NULLIF($4, '')::uuid, $5, sha256(convert_to(($1::uuid)::text, 'UTF8')), $6, 'u1', %s, $7)`, exp),
			fmt.Sprintf("ffffffff-0000-4000-8000-%012d", 100+seq), scope, project, org, name, role, perms)
	}
	read := []string{"Users: Read"}

	// Each scope takes exactly its own pair of ids, and a name may repeat
	// across scopes and across owners.
	for name, err := range map[string]error{
		"project token":                 ins("project", projA, "", "a", "Agent Client", false, nil),
		"project token, other project":  ins("project", projB, "", "a", "Agent Client", false, nil),
		"organization token":            ins("organization", "", orgA, "a", "Agent Client", false, nil),
		"organization token, other":     ins("organization", "", orgB, "a", "Project Agent Client", false, nil),
		"install token":                 ins("install", "", "", "a", "Custom", true, read),
		"organization Projects: Create": ins("organization", "", orgA, "creator", "Custom", false, []string{"Projects: Create"}),
		"project custom set":            ins("project", projA, "", "custom", "Custom", false, []string{"ProjectFiles: Read"}),
	} {
		if err != nil {
			t.Errorf("the table refused a %s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"scope_check: an unknown scope":                     ins("galaxy", projA, "", "x1", "Agent Client", false, nil),
		"scope_target: project scope, no project":           ins("project", "", "", "x2", "Agent Client", false, nil),
		"scope_target: project scope naming an org":         ins("project", projA, orgA, "x3", "Agent Client", false, nil),
		"scope_target: project scope with only an org":      ins("project", "", orgA, "x4", "Agent Client", false, nil),
		"scope_target: organization scope, no org":          ins("organization", "", "", "x5", "Agent Client", false, nil),
		"scope_target: organization scope naming a project": ins("organization", projA, orgA, "x6", "Agent Client", false, nil),
		"scope_target: organization scope with a project":   ins("organization", projA, "", "x7", "Agent Client", false, nil),
		"scope_target: install scope naming a project":      ins("install", projA, "", "x8", "Custom", true, read),
		"scope_target: install scope naming an org":         ins("install", "", orgA, "x9", "Custom", true, read),
		"install_check: an install token with a role":       ins("install", "", "", "x10", "Agent Client", true, nil),
		"install_check: an install token with no expiry":    ins("install", "", "", "x11", "Custom", false, read),
		"projects_create: a project token":                  ins("project", projA, "", "x12", "Custom", false, []string{"Projects: Create"}),
		"projects_create: an install token":                 ins("install", "", "", "x13", "Custom", true, []string{"Projects: Create"}),
		"projects_create: two perms on a project token":     ins("project", projB, "", "x14", "Custom", false, []string{"ProjectFiles: Read", "Projects: Create"}),
		"unique (project_id, name)":                         ins("project", projA, "", "a", "Agent Client", false, nil),
		"unique (organization_id, name)":                    ins("organization", "", orgA, "a", "Agent Client", false, nil),
		"unique install name":                               ins("install", "", "", "a", "Custom", true, read),
		"organization_id foreign key":                       ins("organization", "", orgGone, "x15", "Agent Client", false, nil),
	} {
		if err == nil {
			t.Errorf("the table took a row it must refuse: %s", name)
		}
	}
	// A revoked token keeps its name taken, in every scope.
	must(`UPDATE project_tokens SET revoked_at = now() WHERE scope <> 'project' AND name = 'a'`)
	if err := ins("organization", "", orgA, "a", "Agent Client", false, nil); err == nil {
		t.Error("a revoked organization token's name was reused")
	}
	if err := ins("install", "", "", "a", "Custom", true, read); err == nil {
		t.Error("a revoked install token's name was reused")
	}

	// An organization's tokens go with it; a project's and the install's stay.
	must(`DELETE FROM organizations WHERE id = $1`, orgB)
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_tokens WHERE organization_id = $1`, orgB).Scan(&left); err != nil || left != 0 {
		t.Errorf("%d organization tokens survive their organization (%v)", left, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_tokens WHERE scope = 'install'`).Scan(&left); err != nil || left != 1 {
		t.Errorf("%d install tokens after an organization was deleted, want 1 (%v)", left, err)
	}

	// Down: the organization and install tokens cannot exist under the old
	// table, so they go; the project tokens stay; the schema is 000056's.
	if _, err := pool.Exec(ctx, migrationSection(t, "000057_token_scopes.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than before:\n%s", diff)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_tokens`).Scan(&left); err != nil || left != 4 {
		t.Errorf("down left %d tokens, want the 4 project tokens (%v)", left, err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}
