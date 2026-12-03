// Package testdb gives each test its own Postgres database, copied from a
// template that is migrated once per test process (IMM-2524).
//
// Running every migration for every test cost minutes of CI time. Instead a
// package migrates one template database the first time a test asks for a
// database, and each test then gets CREATE DATABASE ... TEMPLATE, a file
// copy of the migrated state. A database per test isolates tests more
// strongly than the schema per test it replaces: nothing is shared but the
// server.
//
// The test Postgres is shared by several pipelines at once, so every name
// carries the process id and random bytes, and everything created is
// dropped: clones by the test's cleanup, the template by Template.Close,
// which a package calls from TestMain.
//
// The package imports nothing from huddle, so package db's own tests can
// use it without an import cycle; the caller passes its migrate function.
package testdb

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"os"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EnvDSN names the variable holding the test Postgres DSN.
const EnvDSN = "HUDDLE_TEST_DATABASE_URL"

// MigrateFunc brings an empty database to head.
type MigrateFunc func(ctx context.Context, cfg *pgx.ConnConfig) error

// Template is a lazily created, migrated template database.
type Template struct {
	migrate MigrateFunc

	mu       sync.Mutex // guards the fields below; held to create the template, not to clone it
	name     string
	err      error
	dsn      string
	made     bool
	migrated time.Duration

	// Clone statistics, for Stats.
	clones     atomic.Int64
	cloneNanos atomic.Int64
	maxNanos   atomic.Int64
	retries    atomic.Int64
	peakConns  atomic.Int64
}

// New returns a Template that migrates with migrate on first use.
func New(migrate MigrateFunc) *Template { return &Template{migrate: migrate} }

// Name returns a database name of the form prefix_<unix>_<pid>_<16 hex>.
// Postgres folds unquoted identifiers to lower case and caps them at 63
// bytes; the result is lower case and far under the cap. The creation time
// is in the name so a later run can tell a database a killed run leaked from
// one a live run is using (see sweepAfter).
func Name(prefix string, unix int64, pid int, random []byte) string {
	return fmt.Sprintf("%s_%d_%d_%s", prefix, unix, pid, hex.EncodeToString(random))
}

func newName(prefix string) (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return Name(prefix, time.Now().Unix(), os.Getpid(), buf), nil
}

// nameRE matches the databases this package creates and captures the unix
// time in the name.
//
// The sweep deliberately skips the names the first version made
// (huddle_t_<pid>_<hex>, with no time in them), IMM-2544. Without a time
// there is no age, so the sweep could not tell a leak from the database of a
// pipeline still running on a branch that predates the new names, and
// dropping that one would fail a live run. Postgres keeps no creation time to
// read instead. The population is bounded and will not grow: only a run of
// that one commit window could make one, so a human drops any that remain
// (datname LIKE 'huddle\_t\_%' with no time in it). TestLeakedSelectsOnlyOldDatabasesOfThisPackage pins that
// they are left alone.
var nameRE = regexp.MustCompile(`^huddle_t(?:pl)?_([0-9]+)_[0-9]+_[0-9a-f]{16}$`)

// createdAt returns the creation time in a name this package made, and false
// for any other database name (so the sweep never touches one).
func createdAt(name string) (time.Time, bool) {
	m := nameRE.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	unix, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return time.Time{}, false
	}
	return time.Unix(unix, 0), true
}

// sweepAfter is how old a database must be before the sweep drops it. A CI
// run is capped at well under an hour, so an older one was leaked by a run
// that was killed before its cleanup ran.
const sweepAfter = time.Hour

// leaked returns the names in all that this package made more than
// sweepAfter before now.
func leaked(all []string, now time.Time) []string {
	var out []string
	for _, n := range all {
		if at, ok := createdAt(n); ok && now.Sub(at) > sweepAfter {
			out = append(out, n)
		}
	}
	return out
}

// sweep drops the databases a killed run leaked. It is best effort: a
// failure is reported on stderr and never fails a test.
func sweep(ctx context.Context, dsn string) {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testdb: sweep: %v\n", err)
		return
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `SELECT datname FROM pg_database WHERE datname LIKE 'huddle\_t\_%' OR datname LIKE 'huddle\_tpl\_%'`)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testdb: sweep: %v\n", err)
		return
	}
	var all []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			fmt.Fprintf(os.Stderr, "testdb: sweep: %v\n", err)
			return
		}
		all = append(all, n)
	}
	rows.Close()
	for _, n := range leaked(all, time.Now()) {
		if _, err := conn.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{n}.Sanitize()+" WITH (FORCE)"); err != nil {
			fmt.Fprintf(os.Stderr, "testdb: sweep: drop %s: %v\n", n, err)
		}
	}
}

// WithDatabase returns cfg with the database name replaced.
// cloneMaxConns caps each cloned test database's pool, and createAttempts
// bounds the retries of CREATE DATABASE on 55006 (about 4s at most).
const (
	cloneMaxConns  = 4
	createAttempts = 60
)

// cloneConfig parses the test DSN for a cloned database's pool. The pool
// would otherwise grow to max(4, NumCPU) connections, and with t.Parallel
// tests in db and server across several pipelines the shared test Postgres
// runs out of clients; a test needs only a few.
func cloneConfig(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	cfg.MaxConns = cloneMaxConns
	return cfg, nil
}

func withDatabase(cfg *pgxpool.Config, name string) *pgxpool.Config {
	c := cfg.Copy()
	c.ConnConfig.Database = name
	return c
}

func adminExec(ctx context.Context, dsn, sql string) error {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, sql)
	return err
}

// ensure creates and migrates the template once. Callers hold tp.mu.
func (tp *Template) ensure(dsn string) {
	if tp.made {
		return
	}
	tp.made = true
	tp.dsn = dsn
	ctx := context.Background()
	sweep(ctx, dsn)
	name, err := newName("huddle_tpl")
	if err != nil {
		tp.err = err
		return
	}
	ident := pgx.Identifier{name}.Sanitize()
	if err := adminExec(ctx, dsn, "CREATE DATABASE "+ident); err != nil {
		tp.err = fmt.Errorf("create template database %s: %w", name, err)
		return
	}
	tp.name = name
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		tp.err = err
		return
	}
	start := time.Now()
	if err := tp.migrate(ctx, withDatabase(cfg, name).ConnConfig); err != nil {
		tp.err = fmt.Errorf("migrate template database %s: %w", name, err)
		return
	}
	tp.migrated = time.Since(start)
}

// MigrateDuration is how long the one template migration took (zero before
// the first clone).
func (tp *Template) MigrateDuration() time.Duration {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	return tp.migrated
}

// Clone creates a database copied from the migrated template and returns a
// pool config pointing at it. The database is dropped (FORCE, so a pool the
// test forgot to close cannot block it) when the test ends.
//
// HUDDLE_TEST_DATABASE_URL must be set; unset fails the test rather than
// skipping it (deploy/test-services/README.md).
func (tp *Template) Clone(t testing.TB) *pgxpool.Config {
	t.Helper()
	dsn := os.Getenv(EnvDSN)
	if dsn == "" {
		t.Fatalf("%s is not set; these tests need the test Postgres (see deploy/test-services/README.md)", EnvDSN)
	}
	cfg, err := cloneConfig(dsn)
	if err != nil {
		t.Fatalf("parse %s: %v", EnvDSN, err)
	}
	name, err := newName("huddle_t")
	if err != nil {
		t.Fatalf("random database name: %v", err)
	}
	ident := pgx.Identifier{name}.Sanitize()

	// CREATE DATABASE ... TEMPLATE needs the template to have no open
	// connections, and the migration closed its own. The lock covers only
	// making the template: clones of one template run side by side (they
	// connect to the server's maintenance database, not the template), so
	// tests that call t.Parallel do not queue behind each other here.
	tp.mu.Lock()
	tp.ensure(dsn)
	tmpl, err := tp.name, tp.err
	tp.mu.Unlock()
	if err == nil {
		err = tp.create(dsn, ident, pgx.Identifier{tmpl}.Sanitize())
	}
	if err != nil {
		t.Fatalf("clone the migrated template database: %v", err)
	}
	t.Cleanup(func() {
		if err := adminExec(context.Background(), dsn, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)"); err != nil {
			t.Errorf("drop database %s: %v", name, err)
		}
	})
	return withDatabase(cfg, name)
}

// create runs CREATE DATABASE ident TEMPLATE tmpl and records its cost. Postgres
// reports 55006 (object in use) when a statement races another that briefly
// holds the template; that is retried, since nothing is wrong.
func (tp *Template) create(dsn, ident, tmpl string) error {
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	start := time.Now()
	for attempt := 0; ; attempt++ {
		_, err = conn.Exec(ctx, "CREATE DATABASE "+ident+" TEMPLATE "+tmpl)
		var pgErr *pgconn.PgError
		if err == nil || attempt >= createAttempts || !errors.As(err, &pgErr) || pgErr.Code != "55006" {
			break
		}
		tp.retries.Add(1)
		// Jittered, so parallel clones racing for the template spread out
		// instead of retrying in lockstep.
		time.Sleep(25*time.Millisecond + mrand.N(100*time.Millisecond))
	}
	took := time.Since(start).Nanoseconds()
	tp.clones.Add(1)
	tp.cloneNanos.Add(took)
	for {
		cur := tp.maxNanos.Load()
		if took <= cur || tp.maxNanos.CompareAndSwap(cur, took) {
			break
		}
	}
	var conns int64
	if qerr := conn.QueryRow(ctx, "SELECT count(*) FROM pg_stat_activity").Scan(&conns); qerr == nil {
		for {
			cur := tp.peakConns.Load()
			if conns <= cur || tp.peakConns.CompareAndSwap(cur, conns) {
				break
			}
		}
	}
	return err
}

// Stats summarizes this process's clones: how many, the mean and slowest
// CREATE DATABASE, the retries on 55006, and the most server connections
// (from every pipeline) seen at a clone. A package prints it from TestMain so
// a CI log shows whether cloning is the bottleneck under t.Parallel.
func (tp *Template) Stats() string {
	n := tp.clones.Load()
	if n == 0 {
		return "testdb: no clones"
	}
	return fmt.Sprintf("testdb: %d clones, mean %s, max %s, %d retries, peak %d server connections, template migrated in %s",
		n, time.Duration(tp.cloneNanos.Load()/n).Round(time.Millisecond), time.Duration(tp.maxNanos.Load()).Round(time.Millisecond),
		tp.retries.Load(), tp.peakConns.Load(), tp.MigrateDuration().Round(time.Millisecond))
}

// Close drops the template database. Call it from TestMain after m.Run; it
// is a no-op when no test used the template.
func (tp *Template) Close() {
	tp.mu.Lock()
	defer tp.mu.Unlock()
	if tp.name == "" {
		return
	}
	err := adminExec(context.Background(), tp.dsn, "DROP DATABASE IF EXISTS "+pgx.Identifier{tp.name}.Sanitize()+" WITH (FORCE)")
	if err != nil {
		fmt.Fprintf(os.Stderr, "testdb: drop template database %s: %v\n", tp.name, err)
	}
	tp.name = ""
}
