package db

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db/testdb"
)

// testSchema creates a uniquely named, empty schema in the test Postgres
// and returns a pool config whose connections use it as their only
// search_path entry, so migrations, goose's version table and every query
// stay inside it. The schema is dropped CASCADE when the test ends.
//
// A schema per test is what keeps concurrent runs (two CI pipelines, CI and
// a local check, parallel packages) from seeing or wiping each other's
// rows: the test services are shared and have no persistent volumes.
//
// HUDDLE_TEST_DATABASE_URL must be set; unset fails the test rather than
// skipping it (deploy/test-services/README.md).
func testSchema(t *testing.T) *pgxpool.Config {
	t.Helper()
	ctx := context.Background()

	dsn := os.Getenv("HUDDLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Fatal("HUDDLE_TEST_DATABASE_URL is not set; db tests need the test Postgres (see deploy/test-services/README.md)")
	}
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		t.Fatalf("random schema name: %v", err)
	}
	schema := "t_" + hex.EncodeToString(buf)

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to test database: %v", err)
	}
	defer func() { _ = admin.Close(ctx) }()
	ident := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+ident); err != nil {
		t.Fatalf("create schema %s: %v", schema, err)
	}
	t.Cleanup(func() {
		conn, err := pgx.Connect(context.Background(), dsn)
		if err != nil {
			t.Errorf("connect to drop schema %s: %v", schema, err)
			return
		}
		defer func() { _ = conn.Close(context.Background()) }()
		if _, err := conn.Exec(context.Background(), "DROP SCHEMA "+ident+" CASCADE"); err != nil {
			t.Errorf("drop schema %s: %v", schema, err)
		}
	})

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse HUDDLE_TEST_DATABASE_URL: %v", err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	return cfg
}

// testPool opens a pool on cfg and closes it when the test ends. Cleanups
// run last-in first-out, so a pool opened after testSchema closes before
// its schema is dropped.
func testPool(t *testing.T, cfg *pgxpool.Config) *pgxpool.Pool {
	t.Helper()
	pool, err := NewWithConfig(context.Background(), cfg.Copy())
	if err != nil {
		t.Fatalf("open test database: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// seedDefaultOrganization recreates the default organization (same id,
// slug, name and creator as migration 000015). Migration 000031 deletes it
// from a database with nothing in it, which is every freshly migrated test
// schema, while most fixtures here put their projects in it. A test about
// the migrated state itself does not call this.
func seedDefaultOrganization(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO organizations (id, slug, name, created_by) VALUES ($1, 'default', 'Default', 'system') ON CONFLICT DO NOTHING`,
		DefaultOrganizationID); err != nil {
		t.Fatalf("seed the default organization: %v", err)
	}
}

// schemaName is the schema cfg's connections use.
func schemaName(cfg *pgxpool.Config) string {
	return cfg.ConnConfig.RuntimeParams["search_path"]
}

// tableExists reports whether schema.table exists.
func tableExists(t *testing.T, pool *pgxpool.Pool, schema, table string) bool {
	t.Helper()
	var ok bool
	if err := pool.QueryRow(context.Background(),
		"SELECT to_regclass($1) IS NOT NULL", pgx.Identifier{schema, table}.Sanitize()).Scan(&ok); err != nil {
		t.Fatalf("look up %s.%s: %v", schema, table, err)
	}
	return ok
}

func TestMigrateEmptySchema(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cfg := testSchema(t)
	schema := schemaName(cfg)
	pool := testPool(t, cfg)

	var relations int
	if err := pool.QueryRow(ctx,
		"SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = $1",
		schema).Scan(&relations); err != nil {
		t.Fatalf("count relations: %v", err)
	}
	if relations != 0 {
		t.Fatalf("schema %s has %d relations before migrating, want an empty schema", schema, relations)
	}

	if err := MigrateWithConfig(ctx, cfg.ConnConfig); err != nil {
		t.Fatalf("migrate empty schema: %v", err)
	}
	for _, table := range []string{"casbin_rule", "goose_db_version", "goose_app_version", "providers", "projects", "project_providers", "sessions", "session_messages", "session_events", "project_tokens", "organizations", "instance_bootstrap"} {
		if !tableExists(t, pool, schema, table) {
			t.Errorf("%s.%s missing after Migrate", schema, table)
		}
	}
	// Idempotent: a second run applies nothing and does not fail.
	if err := MigrateWithConfig(ctx, cfg.ConnConfig); err != nil {
		t.Fatalf("second migrate: %v", err)
	}

}

// migrateUp migrates cfg's schema to head.
func migrateUp(t *testing.T, cfg *pgxpool.Config) {
	t.Helper()
	if err := MigrateWithConfig(context.Background(), cfg.ConnConfig); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

// migratedTemplate is the database every testMigrated copy starts from. It
// is migrated once per test process, on first use, and dropped by TestMain.
var migratedTemplate = testdb.New(MigrateWithConfig)

// TestMain drops the migrated template database once the package's tests
// are done, so a CI run leaves nothing on the shared Postgres.
func TestMain(m *testing.M) {
	code := m.Run()
	fmt.Fprintln(os.Stderr, migratedTemplate.Stats())
	migratedTemplate.Close()
	os.Exit(code)
}

// testMigrated returns a pool config for a database of its own, copied from
// the template database that was migrated once for this process (IMM-2524).
// It replaces testSchema plus migrateUp, which ran every migration per test.
// The database is dropped when the test ends, and no other test can see it.
//
// A test about the migrations themselves, or one that needs the database
// part-migrated first, keeps using testSchema and migrateUp.
func testMigrated(t *testing.T) *pgxpool.Config {
	t.Helper()
	return migratedTemplate.Clone(t)
}

// Two tests that ask for a migrated database get separate ones: a row
// written through one is invisible through the other, and both start with
// the migrated tables and nothing in them.
func TestMigratedDatabasesAreIsolated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a := testPool(t, testMigrated(t))
	b := testPool(t, testMigrated(t))
	var dbA, dbB string
	if err := a.QueryRow(ctx, "SELECT current_database()").Scan(&dbA); err != nil {
		t.Fatal(err)
	}
	if err := b.QueryRow(ctx, "SELECT current_database()").Scan(&dbB); err != nil {
		t.Fatal(err)
	}
	if dbA == dbB {
		t.Fatalf("both pools use database %s", dbA)
	}
	for name, pool := range map[string]*pgxpool.Pool{"a": a, "b": b} {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM providers").Scan(&n); err != nil || n != 0 {
			t.Fatalf("pool %s: providers count = %d, err = %v; want a migrated, empty table", name, n, err)
		}
	}
	seedDefaultOrganization(t, a)
	var n int
	if err := b.QueryRow(ctx, "SELECT count(*) FROM organizations").Scan(&n); err != nil || n != 0 {
		t.Fatalf("database b sees %d organizations written through a (err %v)", n, err)
	}
}
