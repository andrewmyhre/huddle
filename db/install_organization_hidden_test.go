package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

const (
	hiddenInstallSlug = "install-hidden"
	hiddenOrgID       = "a2600000-0000-4000-8000-0000000000a1"
	hiddenOrgSlug     = "hidden-visible"
)

// seedInstallOrganization inserts the reserved install organization, as plan
// item 1b will, next to an ordinary one. Each test has its own schema, so
// the row is seen by no other test.
func seedInstallOrganization(t *testing.T) *sqlc.Queries {
	t.Helper()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, $2, 'Install', 'system', true)`, InstallOrganizationID, hiddenInstallSlug); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: testUUID(t, hiddenOrgID), Slug: hiddenOrgSlug, Name: "Visible", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	return q
}

// TestInstallOrganizationHiddenFromReaders (IMM-2726): with the install row
// present, no organization query returns it, by list, id or slug, and the
// writers by id touch nothing. Each case names the query it pins; the
// install row is reachable only through GetInstallOrganizationInternal.
func TestInstallOrganizationHiddenFromReaders(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q := seedInstallOrganization(t)
	install := testUUID(t, InstallOrganizationID)

	t.Run("ListOrganizations", func(t *testing.T) {
		rows, err := q.ListOrganizations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("ListOrganizations = %d rows, want 2 (default and %s)", len(rows), hiddenOrgSlug)
		}
		for _, r := range rows {
			if r.IsInstall || r.ID == install {
				t.Errorf("ListOrganizations returned the install row %+v", r)
			}
		}
	})
	t.Run("GetOrganization", func(t *testing.T) {
		if _, err := q.GetOrganization(ctx, install); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetOrganization(install id) err = %v, want ErrNoRows", err)
		}
		if _, err := q.GetOrganization(ctx, testUUID(t, hiddenOrgID)); err != nil {
			t.Errorf("GetOrganization(ordinary) = %v", err)
		}
	})
	t.Run("GetOrganizationBySlug", func(t *testing.T) {
		if _, err := q.GetOrganizationBySlug(ctx, hiddenInstallSlug); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetOrganizationBySlug(install slug) err = %v, want ErrNoRows", err)
		}
		if _, err := q.GetOrganizationBySlug(ctx, hiddenOrgSlug); err != nil {
			t.Errorf("GetOrganizationBySlug(ordinary) = %v", err)
		}
	})
	t.Run("UpdateOrganization", func(t *testing.T) {
		if _, err := q.UpdateOrganization(ctx, sqlc.UpdateOrganizationParams{ID: install, Name: "Renamed"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("UpdateOrganization(install) err = %v, want ErrNoRows", err)
		}
		got, err := q.GetInstallOrganizationInternal(ctx)
		if err != nil || got.Name != "Install" {
			t.Errorf("install row after a refused rename = %+v, %v; want name Install", got, err)
		}
	})
	t.Run("DeleteOrganization", func(t *testing.T) {
		n, err := q.DeleteOrganization(ctx, install)
		if err != nil || n != 0 {
			t.Errorf("DeleteOrganization(install) = %d, %v; want 0 rows", n, err)
		}
		if _, err := q.GetInstallOrganizationInternal(ctx); err != nil {
			t.Errorf("install row after a refused delete: %v", err)
		}
	})
	t.Run("ListOrganizationCounts", func(t *testing.T) {
		rows, err := q.ListOrganizationCounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("ListOrganizationCounts = %d rows, want 2", len(rows))
		}
		for _, r := range rows {
			if r.ID == install {
				t.Errorf("ListOrganizationCounts returned the install row")
			}
		}
	})
	t.Run("CountActivityByOrganization", func(t *testing.T) {
		rows, err := q.CountActivityByOrganization(ctx, sqlc.CountActivityByOrganizationParams{ReadableProjectIds: []pgtype.UUID{}, ReadableOrganizationIds: []pgtype.UUID{}})
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 {
			t.Fatalf("CountActivityByOrganization = %d rows, want 2", len(rows))
		}
		for _, r := range rows {
			if r.OrganizationID == install {
				t.Errorf("CountActivityByOrganization returned the install row")
			}
		}
		// Named by id, the install row is still not counted.
		rows, err = q.CountActivityByOrganization(ctx, sqlc.CountActivityByOrganizationParams{ReadableProjectIds: []pgtype.UUID{}, ReadableOrganizationIds: []pgtype.UUID{}, OrganizationID: install})
		if err != nil || len(rows) != 0 {
			t.Errorf("CountActivityByOrganization(organization_id = install) = %d rows, %v; want 0", len(rows), err)
		}
	})
	t.Run("LockOrganizationForInstructions", func(t *testing.T) {
		if _, err := q.LockOrganizationForInstructions(ctx, install); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("LockOrganizationForInstructions(install) err = %v, want ErrNoRows", err)
		}
		if _, err := q.LockOrganizationForInstructions(ctx, testUUID(t, hiddenOrgID)); err != nil {
			t.Errorf("LockOrganizationForInstructions(ordinary) = %v", err)
		}
	})
	t.Run("GetInstallOrganizationInternal", func(t *testing.T) {
		got, err := q.GetInstallOrganizationInternal(ctx)
		if err != nil || got.ID != install || got.Slug != hiddenInstallSlug || !got.IsInstall {
			t.Errorf("GetInstallOrganizationInternal = %+v, %v", got, err)
		}
	})
}

// TestInstallOrganizationEmailLockHidden: LockOrganizationForEmail (the
// email backend's write path) finds no install row, so a PUT for it is "no
// such organization", and does find an ordinary one.
func TestInstallOrganizationEmailLockHidden(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	q := seedInstallOrganization(t)
	if _, err := q.LockOrganizationForEmail(ctx, testUUID(t, InstallOrganizationID)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("LockOrganizationForEmail(install) err = %v, want ErrNoRows", err)
	}
	if _, err := q.LockOrganizationForEmail(ctx, testUUID(t, hiddenOrgID)); err != nil {
		t.Errorf("LockOrganizationForEmail(ordinary) = %v", err)
	}
}
