package db

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Migration 000031 (IMM-2258) deletes the default organization when it holds
// no project, provider or lab run, with its bindings; a new install ends
// with no organization at all, while dev and prod, whose default holds
// projects, keep it.

// orgCount is how many organizations the database has.
func orgCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM organizations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// orgBindingDomains is every domain of an organization binding (a g rule
// whose domain is an org: one), sorted, one entry per row.
func orgBindingDomains(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT v2 FROM casbin_rule WHERE ptype = 'g' AND v2 LIKE 'org:%' ORDER BY v2, v0`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestNoDefaultOrganizationOnAFreshInstall: a database migrated from nothing
// has no organization and no organization binding, and a project cannot be
// created until an organization is.
func TestNoDefaultOrganizationOnAFreshInstall(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	if n := orgCount(t, pool); n != 0 {
		t.Errorf("%d organizations on a fresh install, want 0", n)
	}
	if got := orgBindingDomains(t, pool); len(got) != 0 {
		t.Errorf("organization bindings on a fresh install = %v, want none", got)
	}
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO projects (id, slug, name, created_by, restrict_providers, organization_id)
		 VALUES ($1, 'p', 'P', 'u1', false, $2)`, projDef, defaultOrg); sqlState(err) != "23503" {
		t.Errorf("a project in the missing default organization = %v, want a foreign key violation (23503)", err)
	}
}
