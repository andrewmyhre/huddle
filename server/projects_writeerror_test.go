package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgconn"
)

const providerMissingMessage = "allowed_providers names a provider that does not exist"

// TestProjectWriteErrorForeignKeys: of the foreign key violations a project
// write can raise, only the two that reference providers answer the
// provider message. The organization reference (IMM-2182) is a different
// failure and is internal. Each violation is raised for real against the
// migrated schema, so the constraint names writeError matches are the ones
// Postgres actually reports.
func TestProjectWriteErrorForeignKeys(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	api := NewProjectAPI(rig.pool, nil, nil, nil)
	project := rig.create(t, `{"slug":"fk","name":"FK"}`)
	const missing = "99999999-9999-4999-8999-999999999999"

	for _, c := range []struct {
		name, constraint, sql string
		args                  []any
		provider              bool
	}{
		{"project_providers.provider_id", "project_providers_provider_org_fkey",
			`INSERT INTO project_providers (project_id, provider_id, organization_id) VALUES ($1, $2, (SELECT organization_id FROM projects WHERE id = $1))`, []any{project.ID, missing}, true},
		{"projects.default_provider_id", "projects_default_provider_org_fkey",
			`UPDATE projects SET default_provider_id = $2, default_model = 'm' WHERE id = $1`, []any{project.ID, missing}, true},
		{"projects.organization_id", "projects_organization_id_fkey",
			`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
			 VALUES (gen_random_uuid(), 'orphan', 'O', 'u1', false, $1)`, []any{missing}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := rig.pool.Exec(ctx, c.sql, c.args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != c.constraint {
				t.Fatalf("raising the violation = %v, want 23503 on %s", err, c.constraint)
			}
			got := api.writeError(ctx, "test", err)
			var se huma.StatusError
			if !errors.As(got, &se) {
				t.Fatalf("writeError = %v, want a huma status error", got)
			}
			isProvider := se.GetStatus() == http.StatusUnprocessableEntity && strings.Contains(se.Error(), providerMissingMessage)
			if isProvider != c.provider {
				t.Errorf("writeError for %s = %d %q, want the provider message: %v", c.constraint, se.GetStatus(), se.Error(), c.provider)
			}
			if !c.provider && se.GetStatus() != http.StatusInternalServerError {
				t.Errorf("writeError for %s = %d, want 500", c.constraint, se.GetStatus())
			}
		})
	}
}

// TestProjectWriteErrorProviderOrganization (IMM-2725): since migration
// 000037 the provider keys name the provider's organization, and Postgres
// still refuses a project the provider of another organization, through the
// key (the provider message, as for a deleted provider) or, when a writer
// names the other organization outright, through the CHECK. That CHECK is
// internal: no project write sets the column yet, so it is never a bad slug
// or name.
func TestProjectWriteErrorProviderOrganization(t *testing.T) {
	t.Parallel()
	rig := newProjectRig(t)
	ctx := context.Background()
	api := NewProjectAPI(rig.pool, nil, nil, nil)
	project := rig.create(t, `{"slug":"fkorg","name":"FK org"}`)
	const otherOrg = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa7"
	const otherProvider = "66666666-6666-4666-8666-6666666666a7"
	if _, err := rig.pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'fk-other', 'Other', 'u1')`, otherOrg); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `INSERT INTO providers (id, name, kind, base_url, organization_id) VALUES ($1, 'other', 'litellm', 'http://other', $2)`, otherProvider, otherOrg); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		name, code, constraint, sql string
		args                        []any
		status                      int
		message                     string
	}{
		{"allowed provider of another organization", "23503", "project_providers_provider_org_fkey",
			`INSERT INTO project_providers (project_id, provider_id, organization_id) VALUES ($1, $2, (SELECT organization_id FROM projects WHERE id = $1))`,
			[]any{project.ID, otherProvider}, http.StatusUnprocessableEntity, providerMissingMessage},
		{"default provider of another organization", "23503", "projects_default_provider_org_fkey",
			`UPDATE projects SET default_provider_id = $2, default_model = 'm' WHERE id = $1`,
			[]any{project.ID, otherProvider}, http.StatusUnprocessableEntity, providerMissingMessage},
		{"allowed provider naming another organization", "23514", "project_providers_provider_organization",
			`INSERT INTO project_providers (project_id, provider_id, organization_id, provider_organization_id) VALUES ($1, $2, (SELECT organization_id FROM projects WHERE id = $1), $3)`,
			[]any{project.ID, otherProvider, otherOrg}, http.StatusInternalServerError, ""},
		{"default provider naming another organization", "23514", "projects_provider_organization",
			`UPDATE projects SET default_provider_id = $2, default_model = 'm', provider_organization_id = $3 WHERE id = $1`,
			[]any{project.ID, otherProvider, otherOrg}, http.StatusInternalServerError, ""},
		{"a bad name, for contrast", "23514", "projects_name_check",
			`UPDATE projects SET name = '' WHERE id = $1`,
			[]any{project.ID}, http.StatusUnprocessableEntity, "slug or name is not valid"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := rig.pool.Exec(ctx, c.sql, c.args...)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != c.code || pgErr.ConstraintName != c.constraint {
				t.Fatalf("raising the violation = %v, want %s on %s", err, c.code, c.constraint)
			}
			got := api.writeError(ctx, "test", err)
			var se huma.StatusError
			if !errors.As(got, &se) {
				t.Fatalf("writeError = %v, want a huma status error", got)
			}
			if se.GetStatus() != c.status || !strings.Contains(se.Error(), c.message) {
				t.Errorf("writeError for %s = %d %q, want %d %q", c.constraint, se.GetStatus(), se.Error(), c.status, c.message)
			}
		})
	}
}
