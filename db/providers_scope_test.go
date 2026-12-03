package db

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// TestProviderQueriesAreScopedByOrganization (IMM-2239): a provider query
// run for one organization never returns or changes another organization's
// provider. Every WHERE organization_id in db/query/providers.sql and
// db/query/projects.sql has an assertion here that fails without it.
func TestProviderQueriesAreScopedByOrganization(t *testing.T) {
	t.Parallel()
	pool := seededPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgA := DefaultOrganization()
	orgB := testUUID(t, "b0000000-0000-4000-8000-0000000000b0")
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgB, Slug: "bee", Name: "Bee", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	mk := func(org pgtype.UUID, id, name string) sqlc.Provider {
		t.Helper()
		p, err := q.CreateProvider(ctx, sqlc.CreateProviderParams{
			ID: testUUID(t, id), Name: name, Kind: "deepseek", BaseUrl: "https://api.example.com", OrganizationID: org,
		})
		if err != nil {
			t.Fatalf("CreateProvider %s: %v", name, err)
		}
		if p.OrganizationID != org {
			t.Fatalf("CreateProvider %s landed in %v, want %v", name, p.OrganizationID, org)
		}
		return p
	}
	provA := mk(orgA, "a1111111-1111-4111-8111-111111111111", "shared")
	provB := mk(orgB, "b2222222-2222-4222-8222-222222222222", "shared")
	onlyB := mk(orgB, "b3333333-3333-4333-8333-333333333333", "only-b")

	t.Run("ListProviders", func(t *testing.T) {
		rows, err := q.ListProviders(ctx, orgA)
		if err != nil || len(rows) != 1 || rows[0].ID != provA.ID {
			t.Errorf("ListProviders(A) = %v, %v; want only A's provider", idsOfProviders(rows), err)
		}
	})
	t.Run("ListProviderChoices", func(t *testing.T) {
		rows, err := q.ListProviderChoices(ctx, orgA)
		if err != nil || len(rows) != 1 || rows[0].ID != provA.ID {
			t.Errorf("ListProviderChoices(A) has %d rows, %v; want only A's provider", len(rows), err)
		}
	})
	t.Run("GetProviderIDByName", func(t *testing.T) {
		if id, err := q.GetProviderIDByName(ctx, sqlc.GetProviderIDByNameParams{OrganizationID: orgA, Name: "shared"}); err != nil || id != provA.ID {
			t.Errorf("a name both organizations hold, asked in A = %v, %v; want A's", id, err)
		}
		if _, err := q.GetProviderIDByName(ctx, sqlc.GetProviderIDByNameParams{OrganizationID: orgA, Name: "only-b"}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("B's name asked in A = %v, want no rows", err)
		}
	})
	t.Run("GetProvider", func(t *testing.T) {
		if _, err := q.GetProvider(ctx, sqlc.GetProviderParams{ID: onlyB.ID, OrganizationID: orgA}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetProvider(B's id, A) = %v, want no rows", err)
		}
		if p, err := q.GetProvider(ctx, sqlc.GetProviderParams{ID: onlyB.ID, OrganizationID: orgB}); err != nil || p.ID != onlyB.ID {
			t.Errorf("GetProvider(B's id, B) = %v, %v", p.ID, err)
		}
	})
	t.Run("GetProviderByIDInternal is unscoped", func(t *testing.T) {
		if p, err := q.GetProviderByIDInternal(ctx, onlyB.ID); err != nil || p.ID != onlyB.ID {
			t.Errorf("GetProviderByIDInternal(B's id) = %v, %v", p.ID, err)
		}
	})
	t.Run("GetProviderForUpdate", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := sqlc.New(tx).GetProviderForUpdate(ctx, sqlc.GetProviderForUpdateParams{ID: onlyB.ID, OrganizationID: orgA}); !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("GetProviderForUpdate(B's id, A) = %v, want no rows", err)
		}
	})
	t.Run("GetProvidersForShare", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		rows, err := sqlc.New(tx).GetProvidersForShare(ctx, sqlc.GetProvidersForShareParams{
			Ids: []pgtype.UUID{provA.ID, provB.ID, onlyB.ID}, OrganizationID: orgA,
		})
		if err != nil || len(rows) != 1 || rows[0].ID != provA.ID {
			t.Errorf("GetProvidersForShare(all three ids, A) = %v, %v; want only A's", idsOfProviders(rows), err)
		}
	})
	t.Run("UpdateProvider", func(t *testing.T) {
		_, err := q.UpdateProvider(ctx, sqlc.UpdateProviderParams{
			ID: onlyB.ID, OrganizationID: orgA, Name: "hijacked", BaseUrl: "https://evil.example.com",
		})
		if !errors.Is(err, pgx.ErrNoRows) {
			t.Errorf("UpdateProvider(B's id, A) = %v, want no rows", err)
		}
		got, err := q.GetProviderByIDInternal(ctx, onlyB.ID)
		if err != nil || got.Name != "only-b" || got.BaseUrl != "https://api.example.com" {
			t.Errorf("B's provider after A's update = %q %q, %v; want unchanged", got.Name, got.BaseUrl, err)
		}
	})
	t.Run("DeleteProvider", func(t *testing.T) {
		if n, err := q.DeleteProvider(ctx, sqlc.DeleteProviderParams{ID: onlyB.ID, OrganizationID: orgA}); err != nil || n != 0 {
			t.Errorf("DeleteProvider(B's id, A) = %d, %v; want 0 rows", n, err)
		}
		if _, err := q.GetProviderByIDInternal(ctx, onlyB.ID); err != nil {
			t.Errorf("B's provider after A's delete: %v", err)
		}
	})
	t.Run("AddProjectProvider", func(t *testing.T) {
		projA := testUUID(t, "a4444444-4444-4444-8444-444444444444")
		if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: projA, Slug: "pa", Name: "PA", CreatedBy: "u1", OrganizationID: orgA}); err != nil {
			t.Fatal(err)
		}
		if err := q.AddProjectProvider(ctx, sqlc.AddProjectProviderParams{ProjectID: projA, ProviderID: provA.ID, OrganizationID: orgA}); err != nil {
			t.Errorf("a project and a provider of one organization: %v", err)
		}
		if err := q.AddProjectProvider(ctx, sqlc.AddProjectProviderParams{ProjectID: projA, ProviderID: provB.ID, OrganizationID: orgA}); sqlState(err) != "23503" {
			t.Errorf("A's project with B's provider = %v, want 23503", err)
		}
		if err := q.AddProjectProvider(ctx, sqlc.AddProjectProviderParams{ProjectID: projA, ProviderID: provB.ID, OrganizationID: orgB}); sqlState(err) != "23503" {
			t.Errorf("A's project under B's organization = %v, want 23503", err)
		}
	})
}

func idsOfProviders(rows []sqlc.Provider) []pgtype.UUID {
	ids := make([]pgtype.UUID, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	return ids
}

// TestListProviderChoicesCarriesInstallProviders (IMM-2958): an install-level
// provider appears in an organization's choices with its kind and own=false, so
// a restricted project that lists an install Anthropic provider is seen to
// admit a Claude subscription (server.subscriptionAllowed reads kinds here).
func TestListProviderChoicesCarriesInstallProviders(t *testing.T) {
	t.Parallel()
	pool := seededPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org := testUUID(t, "b0000000-0000-4000-8000-0000000000b1")
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "cee", Name: "Cee", CreatedBy: "u1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO organizations (id, slug, name, created_by, is_install) VALUES ($1, 'install-choices', 'Install', 'system', true)`, InstallOrganizationID); err != nil {
		t.Fatal(err)
	}
	inst, err := q.CreateProvider(ctx, sqlc.CreateProviderParams{
		ID: testUUID(t, "c1111111-1111-4111-8111-111111111111"), Name: "install-claude", Kind: "anthropic_api_key",
		BaseUrl: "https://api.anthropic.com", OrganizationID: testUUID(t, InstallOrganizationID),
	})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := q.ListProviderChoices(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ID == inst.ID {
			if r.Kind != "anthropic_api_key" || r.Own {
				t.Errorf("install provider row = kind %q own %v, want anthropic_api_key and not own", r.Kind, r.Own)
			}
			return
		}
	}
	t.Errorf("an install provider is not among an organization's choices (%d rows)", len(rows))
}
