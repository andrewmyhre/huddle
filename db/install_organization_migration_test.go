package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// Migration 000037 (IMM-2725, plan item 1a of docs/personal-organization.md):
// organizations.is_install, and provider_organization_id on project_providers
// and projects, backfilled from the existing rows, with the provider keys
// moved onto it. Runs only where HUDDLE_TEST_DATABASE_URL is set (CI).

const installOrgMigration = "000037_install_organization.sql"

const (
	ioProvA     = "66666666-6666-4666-8666-6666666666a1" // default organization's
	ioProvB     = "66666666-6666-4666-8666-6666666666b1" // other organization's
	ioProvI     = "66666666-6666-4666-8666-6666666666f1" // the install's
	ioProjA     = "44444444-4444-4444-8444-4444444444c1" // default org, default ioProvA, restricted to it
	ioProjPlain = "44444444-4444-4444-8444-4444444444c2" // default org, no default
	ioProjB     = "44444444-4444-4444-8444-4444444444c3" // other org, default ioProvB
	ioSession   = "55555555-5555-4555-8555-5555555555c1"
)

// TestInstallOrganizationIDIsTheMigrationLiteral: the migration writes the
// install id as a literal in its CHECKs; the Go constant must be that literal.
func TestInstallOrganizationIDIsTheMigrationLiteral(t *testing.T) {
	t.Parallel()
	up := migrationSection(t, installOrgMigration, true)
	if n := strings.Count(up, "'"+InstallOrganizationID+"'"); n != 3 {
		t.Errorf("the up migration names InstallOrganizationID %d times, want 3 (organizations, project_providers and projects CHECKs)", n)
	}
	if InstallOrganizationID == DefaultOrganizationID {
		t.Error("the install organization reuses the default organization's id")
	}
}

// pgCode is the SQLSTATE and constraint of err, or "" when it is not a
// Postgres error.
func pgCode(err error) (string, string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code, pgErr.ConstraintName
	}
	return "", ""
}

// TestInstallOrganizationMigration: on a schema holding providers, projects
// (with defaults and allowed providers) and a session, 000037 backfills every
// row's provider organization from its project's, moves both provider keys
// onto it, still refuses another organization's provider, accepts the
// install's, keeps default_model when a default provider is deleted, and its
// down migration refuses while a project uses an install provider and
// otherwise returns the schema to what came before (and the up repeats).
func TestInstallOrganizationMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, installOrgMigration[:6])
	if n < 36 {
		t.Fatalf("%d migrations before %s, want at least 36; the control is broken", n, installOrgMigration)
	}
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

	// The fixture, written in the pre-000037 shape.
	seedDefaultOrganization(t, pool)
	must("other org", `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'other', 'Other', 'u1')`, otherOrg)
	must("provider A", `INSERT INTO providers (id, name, kind, base_url, organization_id) VALUES ($1, 'a', 'litellm', 'http://a', $2)`, ioProvA, defaultOrg)
	must("provider B", `INSERT INTO providers (id, name, kind, base_url, organization_id) VALUES ($1, 'b', 'litellm', 'http://b', $2)`, ioProvB, otherOrg)
	must("project A", `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id, default_provider_id, default_model)
		VALUES ($1, 'pa', 'PA', 'u1', true, $2, $3, 'm1')`, ioProjA, defaultOrg, ioProvA)
	must("project plain", `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ($1, 'pplain', 'PP', 'u1', false, $2)`, ioProjPlain, defaultOrg)
	must("project B", `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id, default_provider_id, default_model)
		VALUES ($1, 'pb', 'PB', 'u1', false, $2, $3, 'm2')`, ioProjB, otherOrg, ioProvB)
	must("project A provider", `INSERT INTO project_providers (project_id, provider_id, models, organization_id) VALUES ($1, $2, '["m1"]', $3)`, ioProjA, ioProvA, defaultOrg)
	must("project B provider", `INSERT INTO project_providers (project_id, provider_id, organization_id) VALUES ($1, $2, $3)`, ioProjB, ioProvB, otherOrg)
	must("session", `INSERT INTO sessions (id, project_id, created_by, harness_kind, provider_id, provider_name, model, status)
		VALUES ($1, $2, 'u1', 'claude-agent-sdk', $3, 'a', 'm1', 'idle')`, ioSession, ioProjA, ioProvA)
	sigBefore := schemaSignature(t, pool)

	if err := exec(migrationSection(t, installOrgMigration, true)); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)

	// The backfill: every row names its project's organization.
	for _, q := range []struct{ table, key string }{{"project_providers", "project_id::text || '/' || provider_id::text"}, {"projects", "id::text"}} {
		rows, err := pool.Query(ctx, `SELECT `+q.key+`, organization_id::text, provider_organization_id::text FROM `+q.table)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for rows.Next() {
			var key, org, provOrg string
			if err := rows.Scan(&key, &org, &provOrg); err != nil {
				t.Fatal(err)
			}
			seen++
			if provOrg != org {
				t.Errorf("%s %s: provider_organization_id %s, want its organization %s", q.table, key, provOrg, org)
			}
		}
		rows.Close()
		want := map[string]int{"project_providers": 2, "projects": 3}[q.table]
		if seen != want {
			t.Errorf("%s holds %d rows after the up, want %d", q.table, seen, want)
		}
	}
	var sessionProvider string
	if err := pool.QueryRow(ctx, `SELECT provider_id::text FROM sessions WHERE id = $1`, ioSession).Scan(&sessionProvider); err != nil || sessionProvider != ioProvA {
		t.Errorf("the session's provider = %q (%v), want %s", sessionProvider, err, ioProvA)
	}

	// The keys, as Postgres reports them.
	for name, want := range map[string]string{
		"project_providers_provider_org_fkey": "FOREIGN KEY (provider_id, provider_organization_id) REFERENCES providers(id, organization_id) ON DELETE CASCADE",
		"projects_default_provider_org_fkey":  "FOREIGN KEY (default_provider_id, provider_organization_id) REFERENCES providers(id, organization_id) ON DELETE SET NULL (default_provider_id)",
	} {
		var def string
		if err := pool.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conname = $1 AND connamespace = current_schema()::regnamespace`, name).Scan(&def); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if def != want {
			t.Errorf("%s = %q, want %q", name, def, want)
		}
	}

	// A writer naming no provider organization gets the project's own.
	must("project, no provider organization", `INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		VALUES ('44444444-4444-4444-8444-4444444444c4', 'pnew', 'PN', 'u1', false, $1)`, otherOrg)
	var newOrg string
	if err := pool.QueryRow(ctx, `SELECT provider_organization_id::text FROM projects WHERE slug = 'pnew'`).Scan(&newOrg); err != nil || newOrg != otherOrg {
		t.Errorf("a new project's provider organization = %q (%v), want its own %s", newOrg, err, otherOrg)
	}

	// Another organization's provider is refused, whichever column names it.
	for _, c := range []struct {
		name, sql, code, constraint string
		args                        []any
	}{
		{"allowed provider of another org", `INSERT INTO project_providers (project_id, provider_id, organization_id) VALUES ($1, $2, $3)`,
			"23503", "project_providers_provider_org_fkey", []any{ioProjPlain, ioProvB, defaultOrg}},
		{"allowed provider naming another org", `INSERT INTO project_providers (project_id, provider_id, organization_id, provider_organization_id) VALUES ($1, $2, $3, $4)`,
			"23514", "project_providers_provider_organization", []any{ioProjPlain, ioProvB, defaultOrg, otherOrg}},
		{"default provider of another org", `UPDATE projects SET default_provider_id = $2, default_model = 'm' WHERE id = $1`,
			"23503", "projects_default_provider_org_fkey", []any{ioProjPlain, ioProvB}},
		{"default provider naming another org", `UPDATE projects SET default_provider_id = $2, default_model = 'm', provider_organization_id = $3 WHERE id = $1`,
			"23514", "projects_provider_organization", []any{ioProjPlain, ioProvB, otherOrg}},
		{"install flag on another id", `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ('aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaab', 'fake', 'Fake', 'u1', true)`,
			"23514", "organizations_install_id", nil},
	} {
		code, constraint := pgCode(exec(c.sql, c.args...))
		if code != c.code || constraint != c.constraint {
			t.Errorf("%s: got %s on %q, want %s on %s", c.name, code, constraint, c.code, c.constraint)
		}
	}

	// An install provider is accepted on either column. The migration creates
	// no install row; the test makes one, as plan item 1b will.
	var installRows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organizations WHERE is_install OR id = $1`, InstallOrganizationID).Scan(&installRows); err != nil || installRows != 0 {
		t.Errorf("the up migration left %d install rows (%v), want 0: nothing hides one from the organization readers yet", installRows, err)
	}
	must("install org", `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, 'install', 'Install', 'system', true)`, InstallOrganizationID)
	must("install provider", `INSERT INTO providers (id, name, kind, base_url, organization_id) VALUES ($1, 'i', 'litellm', 'http://i', $2)`, ioProvI, InstallOrganizationID)
	must("allowed install provider", `INSERT INTO project_providers (project_id, provider_id, organization_id, provider_organization_id) VALUES ($1, $2, $3, $4)`,
		ioProjPlain, ioProvI, defaultOrg, InstallOrganizationID)
	must("default install provider", `UPDATE projects SET default_provider_id = $2, default_model = 'mi', provider_organization_id = $3 WHERE id = $1`,
		ioProjB, ioProvI, InstallOrganizationID)

	// Deleting a default provider nulls the provider alone: default_model is
	// the "default deleted" signal createChoice reads.
	must("delete provider A", `DELETE FROM providers WHERE id = $1`, ioProvA)
	var defProv *string
	var defModel *string
	if err := pool.QueryRow(ctx, `SELECT default_provider_id::text, default_model FROM projects WHERE id = $1`, ioProjA).Scan(&defProv, &defModel); err != nil {
		t.Fatal(err)
	}
	if defProv != nil || defModel == nil || *defModel != "m1" {
		t.Errorf("after deleting its default provider, project A has default %v / model %v, want NULL / m1", defProv, defModel)
	}
	var left int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_providers WHERE provider_id = $1`, ioProvA).Scan(&left); err != nil || left != 0 {
		t.Errorf("project_providers keeps %d rows of a deleted provider (%v), want 0 (the cascade)", left, err)
	}

	// The down migration refuses while either column names an install
	// provider, and leaves the schema as the up left it.
	down := migrationSection(t, installOrgMigration, false)
	refused := func(what string) {
		t.Helper()
		err := exec(down)
		if err == nil || !strings.Contains(err.Error(), "install provider") {
			t.Fatalf("down with %s = %v, want the install provider refusal", what, err)
		}
		if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
			t.Fatalf("a refused down with %s changed the schema:\n%s", what, diff)
		}
	}
	refused("an allowed and a default install provider")
	must("drop the allowed install provider", `DELETE FROM project_providers WHERE provider_id = $1`, ioProvI)
	refused("a default install provider")
	must("drop the default install provider", `UPDATE projects SET default_provider_id = NULL, default_model = NULL, provider_organization_id = organization_id WHERE id = $1`, ioProjB)
	must("allow the install provider again", `INSERT INTO project_providers (project_id, provider_id, organization_id, provider_organization_id) VALUES ($1, $2, $3, $4)`,
		ioProjPlain, ioProvI, defaultOrg, InstallOrganizationID)
	refused("an allowed install provider")
	must("drop it again", `DELETE FROM project_providers WHERE provider_id = $1`, ioProvI)

	if err := exec(down); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than before %s:\n%s", installOrgMigration, diff)
	}
	if err := exec(migrationSection(t, installOrgMigration, true)); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}
