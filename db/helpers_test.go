package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// seededPool is a pool on a uniquely named, fully migrated test database.
func seededPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := testPool(t, testMigrated(t))
	seedDefaultOrganization(t, pool)
	return pool
}

// dbClock is the database's wall clock now.
func dbClock(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(context.Background(), `SELECT clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read database clock: %v", err)
	}
	return now
}

// sqlState is err's Postgres SQLSTATE, or "" when err is not a Postgres error.
func sqlState(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return ""
}
