package db

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// The one-time first-sign-in Admin (IMM-2246, migration 000029).

// bootstrapMigration is the version of 000029_instance_bootstrap.sql. If a
// merge renumbers the migration, change it here and nowhere else.
const bootstrapMigration = 29

func bootstrapRow(t *testing.T, pool *pgxpool.Pool) (subject string, rows int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM instance_bootstrap`).Scan(&rows); err != nil {
		t.Fatalf("count instance_bootstrap: %v", err)
	}
	if rows > 0 {
		if err := pool.QueryRow(context.Background(), `SELECT admin_subject FROM instance_bootstrap`).Scan(&subject); err != nil {
			t.Fatalf("read instance_bootstrap: %v", err)
		}
	}
	return subject, rows
}

func globalAdmins(t *testing.T, e *Enforcer) []string {
	t.Helper()
	rules, err := e.GetFilteredGroupingPolicy(1, AdminRole, Global)
	if err != nil {
		t.Fatal(err)
	}
	var subs []string
	for _, r := range rules {
		subs = append(subs, r[0])
	}
	return subs
}

// TestNewEnforcerMarksBootstrapped: binding HUDDLE_ADMIN_SUB at startup
// records the instance as bootstrapped, so deleting that Admin later does
// not open the first sign-in.
func TestNewEnforcerMarksBootstrapped(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "admin-sub")
	if sub, rows := bootstrapRow(t, pool); rows != 1 || sub != "admin-sub" {
		t.Fatalf("instance_bootstrap = %d rows, %q; want 1, admin-sub", rows, sub)
	}
	// Losing every Admin binding, then a restart with no admin configured.
	if _, err := e.RemoveGroupingPolicy("admin-sub", AdminRole, Global); err != nil {
		t.Fatal(err)
	}
	e2 := mustEnforcer(t, pool, "")
	won, err := Bootstrap{Pool: pool, Enforcer: e2}.ClaimFirstAdmin(context.Background(), "newcomer")
	if err != nil || won {
		t.Fatalf("ClaimFirstAdmin after the Admin was deleted = %v, %v; want false, nil", won, err)
	}
	if got := globalAdmins(t, e2); len(got) != 0 {
		t.Fatalf("global admins = %v, want none", got)
	}
	// A restart with a different HUDDLE_ADMIN_SUB keeps the first record.
	mustEnforcer(t, pool, "second-admin")
	if sub, _ := bootstrapRow(t, pool); sub != "admin-sub" {
		t.Fatalf("admin_subject = %q after a second startup bind, want admin-sub (written once)", sub)
	}
}

// TestClaimFirstAdmin: on a fresh instance the first claim is Admin and a
// second is not, and deleting every Admin binding afterwards never makes a
// later claim win.
func TestClaimFirstAdmin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	b := Bootstrap{Pool: pool, Enforcer: e}

	won, err := b.ClaimFirstAdmin(ctx, "first")
	if err != nil || !won {
		t.Fatalf("first claim = %v, %v; want true, nil", won, err)
	}
	if got := globalAdmins(t, e); len(got) != 1 || got[0] != "first" {
		t.Fatalf("global admins = %v, want [first]", got)
	}
	// The binding is durable: a fresh enforcer over the same database sees it.
	if got := globalAdmins(t, mustEnforcer(t, pool, "")); len(got) != 1 || got[0] != "first" {
		t.Fatalf("global admins after a restart = %v, want [first]", got)
	}
	if won, err := b.ClaimFirstAdmin(ctx, "second"); err != nil || won {
		t.Fatalf("second claim = %v, %v; want false, nil", won, err)
	}
	// The same subject claiming again is not a second win either.
	if won, err := b.ClaimFirstAdmin(ctx, "first"); err != nil || won {
		t.Fatalf("repeat claim by the Admin = %v, %v; want false, nil", won, err)
	}

	if _, err := e.RemoveGroupingPolicy("first", AdminRole, Global); err != nil {
		t.Fatal(err)
	}
	if won, err := b.ClaimFirstAdmin(ctx, "third"); err != nil || won {
		t.Fatalf("claim after every Admin binding was deleted = %v, %v; want false, nil", won, err)
	}
	if got := globalAdmins(t, e); len(got) != 0 {
		t.Fatalf("global admins = %v, want none", got)
	}
}

// TestClaimFirstAdminRefusesBadSubjects: a role name or an empty subject
// is an error, and records nothing.
func TestClaimFirstAdminRefusesBadSubjects(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	b := Bootstrap{Pool: pool, Enforcer: e}
	for sub, want := range map[string]error{"": ErrEmptySubject, "Admin": ErrSubjectIsRole, "a@b.c": ErrAdminSubIsEmail} {
		if won, err := b.ClaimFirstAdmin(context.Background(), sub); won || !errors.Is(err, want) {
			t.Errorf("ClaimFirstAdmin(%q) = %v, %v; want false, %v", sub, won, err, want)
		}
	}
	if _, rows := bootstrapRow(t, pool); rows != 0 {
		t.Fatalf("instance_bootstrap has %d rows after refused claims, want 0", rows)
	}
}

// TestClaimFirstAdminRace: many first sign-ins at once yield exactly one
// Admin. Run both through one enforcer (the binding lock decides) and
// through several enforcers over one database, which share no lock, as
// two replicas would: there the primary key decides.
func TestClaimFirstAdminRace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		enforcers int
	}{{"one enforcer", 1}, {"one enforcer per claimer", 12}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool, _ := testAdapter(t)
			var es []*Enforcer
			for i := 0; i < tc.enforcers; i++ {
				es = append(es, mustEnforcer(t, pool, ""))
			}
			const claimers = 12
			var (
				wg      sync.WaitGroup
				mu      sync.Mutex
				winners []string
				errs    []error
				start   = make(chan struct{})
			)
			for i := 0; i < claimers; i++ {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					<-start
					sub := fmt.Sprintf("user-%02d", i)
					won, err := Bootstrap{Pool: pool, Enforcer: es[i%len(es)]}.ClaimFirstAdmin(ctx, sub)
					mu.Lock()
					defer mu.Unlock()
					if err != nil {
						errs = append(errs, err)
					}
					if won {
						winners = append(winners, sub)
					}
				}(i)
			}
			close(start)
			wg.Wait()
			if len(errs) != 0 {
				t.Fatalf("claims failed: %v", errs)
			}
			if len(winners) != 1 {
				t.Fatalf("%d claims won (%v), want exactly 1", len(winners), winners)
			}
			var inDB int
			if err := pool.QueryRow(ctx, `SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v1 = 'Admin' AND v2 = 'global'`).Scan(&inDB); err != nil {
				t.Fatal(err)
			}
			if inDB != 1 {
				t.Fatalf("%d Admin bindings stored, want 1", inDB)
			}
			if sub, rows := bootstrapRow(t, pool); rows != 1 || sub != winners[0] {
				t.Fatalf("instance_bootstrap = %d rows, %q; want 1, %q", rows, sub, winners[0])
			}
		})
	}
}

// TestUnclaimDeletesOnlyItsOwnRow: undoing a failed claim must not erase a
// row another process wrote (a HUDDLE_ADMIN_SUB bind) under a different
// subject.
func TestUnclaimDeletesOnlyItsOwnRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, _ := testAdapter(t)
	if err := markBootstrapped(ctx, pool, "env-admin"); err != nil {
		t.Fatal(err)
	}
	if err := unclaim(ctx, pool, "claimer"); err != nil {
		t.Fatal(err)
	}
	if sub, rows := bootstrapRow(t, pool); rows != 1 || sub != "env-admin" {
		t.Fatalf("instance_bootstrap = %d rows, %q after unclaiming someone else; want the env-admin row kept", rows, sub)
	}
	if err := unclaim(ctx, pool, "env-admin"); err != nil {
		t.Fatal(err)
	}
	if _, rows := bootstrapRow(t, pool); rows != 0 {
		t.Fatalf("instance_bootstrap has %d rows after unclaiming its own, want 0", rows)
	}
}
