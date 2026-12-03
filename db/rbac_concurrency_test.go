package db

import (
	"context"
	"errors"
	"fmt"
	coredb "github.com/andrewmyhre/go-web-base/core/db"
	"sync"
	"testing"
	"time"

	"github.com/casbin/casbin/v2/model"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TestEnforcerConcurrentUse (review B1): request goroutines authorize,
// bind, unbind, list and sweep on one Enforcer at once. Over a plain
// casbin.Enforcer this dies with "concurrent map writes", or fails under
// -race; every call must hold the enforcer's lock.
func TestEnforcerConcurrentUse(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	// The operator: Admin, and Owner of the organization it works in (000030).
	for _, g := range [][3]string{{subAdmin, AdminRole, Global}, {subAdmin, OrganizationOwnerRole, f.orgA}} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	const workers, rounds = 8, 100
	var wg sync.WaitGroup
	errs := make(chan error, workers*rounds*5)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < rounds; i++ {
				sub := fmt.Sprintf("4%020d", w*rounds+i)
				if _, err := Bind(e, subAdmin, f.onlyA, sub, "Contributor"); err != nil {
					errs <- fmt.Errorf("Bind %s: %w", sub, err)
				}
				if _, err := AuthorizeIn(e, sub, f.inA1, "Projects", "Read"); err != nil {
					errs <- fmt.Errorf("AuthorizeIn %s: %w", sub, err)
				}
				if _, err := BindingsIn(e, []string{f.orgA}); err != nil {
					errs <- fmt.Errorf("BindingsIn: %w", err)
				}
				if _, err := Unbind(e, subAdmin, f.onlyA, sub, "Contributor"); err != nil {
					errs <- fmt.Errorf("Unbind %s: %w", sub, err)
				}
				if i%10 == 0 {
					if err := RemoveOrganizationBindings(e, f.orgB); err != nil {
						errs <- fmt.Errorf("RemoveOrganizationBindings: %w", err)
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	left, err := BindingsIn(e, []string{f.orgA})
	if err != nil || len(left) != 1 || left[0].Subject != subAdmin {
		t.Errorf("bindings left in A = %v, %v; want only the operator's own Owner binding", left, err)
	}
}

// TestUnbindPeersAtOnce (review S4, IMM-2241): an organization's two
// Organization Owners are removed at the same moment, a few rounds each (the lock itself is pinned by TestUnbindHoldsTheBindingLock),
// by each other (the survivor of the pair keeps its permission only until
// the other's removal lands). Exactly one removal wins and the other is
// refused: the organization never ends up with no Owner. (A global Admin
// removing both was a second case until IMM-2254: the Admin no longer holds
// RoleBindings: Delete outside organizations it is bound in, so it cannot
// remove a last Owner it is not one of.)
func TestUnbindPeersAtOnce(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	const a, b = subOrgAdminA, subOrgAdminB
	for _, c := range []struct {
		name    string
		removal [2][2]string // {remover, grantee} for each of the two racers
		refused error        // what the loser gets
	}{
		{"owners remove each other", [2][2]string{{a, b}, {b, a}}, ErrNotPermitted},
	} {
		for i := 0; i < 5; i++ {
			e := memEnforcer(t)
			for _, g := range [][3]string{{a, OrganizationOwnerRole, f.orgA}, {b, OrganizationOwnerRole, f.orgA}} {
				if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
					t.Fatal(err)
				}
			}
			start := make(chan struct{})
			var wg sync.WaitGroup
			results := make([]error, 2)
			for k, pair := range c.removal {
				wg.Add(1)
				go func(k int, remover, grantee string) {
					defer wg.Done()
					<-start
					_, results[k] = Unbind(e, remover, f.onlyA, grantee, OrganizationOwnerRole)
				}(k, pair[0], pair[1])
			}
			close(start)
			wg.Wait()
			left, err := e.GetFilteredGroupingPolicy(1, OrganizationOwnerRole, f.orgA)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 1 {
				t.Fatalf("%s, round %d: %d Owners left (errors %v), want exactly 1", c.name, i, len(left), results)
			}
			nils := 0
			for _, r := range results {
				if r == nil {
					nils++
				} else if !errors.Is(r, c.refused) {
					t.Fatalf("%s, round %d: loser got %v, want %v", c.name, i, r, c.refused)
				}
			}
			if nils != 1 {
				t.Fatalf("%s, round %d: %d removals succeeded (%v), want exactly 1", c.name, i, nils, results)
			}
		}
	}
}

// TestUnbindHoldsTheBindingLock (IMM-2241): Unbind takes the binding lock.
// With the lock held by the test, Unbind must not return; once released it
// completes. Deterministic, unlike the race above.
func TestUnbindHoldsTheBindingLock(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, g := range [][3]string{{subOrgAdminA, OrganizationOwnerRole, f.orgA}, {subOrgAdminB, OrganizationOwnerRole, f.orgA}} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_ = e.Atomically(func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held
	go func() {
		_, err := Unbind(e, subOrgAdminA, f.onlyA, subOrgAdminB, OrganizationOwnerRole)
		done <- err
	}()
	select {
	case err := <-done:
		close(release)
		t.Fatalf("Unbind returned (%v) while the binding lock was held", err)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Unbind after the lock was released = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Unbind did not complete after the lock was released")
	}
}

// failingAdapter is a policy store whose writes fail while fail is set.
type failingAdapter struct{ fail bool }

func (a *failingAdapter) err() error {
	if a.fail {
		return errors.New("store down")
	}
	return nil
}
func (a *failingAdapter) LoadPolicy(model.Model) error             { return nil }
func (a *failingAdapter) SavePolicy(model.Model) error             { return a.err() }
func (a *failingAdapter) AddPolicy(string, string, []string) error { return a.err() }
func (a *failingAdapter) RemovePolicy(string, string, []string) error {
	return a.err()
}
func (a *failingAdapter) RemoveFilteredPolicy(string, string, int, ...string) error {
	return a.err()
}

// TestPolicyWriteFailure (review S4): a binding change the store refuses
// is ErrPolicyWrite, a fault the API answers 500, never a refusal (403),
// and Unbind's refused removal leaves the binding.
func TestPolicyWriteFailure(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	ad := &failingAdapter{}
	e := memEnforcer(t)
	e.Core().SetAdapter(ad)
	for _, b := range [][3]string{
		{subAdmin, AdminRole, Global},
		{subAdmin, OrganizationOwnerRole, f.orgA},
		{subUser, "Contributor", f.orgA},
	} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	ad.fail = true
	if _, err := Bind(e, subAdmin, f.onlyA, subOrgAdminA, "Contributor"); !errors.Is(err, ErrPolicyWrite) {
		t.Errorf("Bind with the store down = %v, want ErrPolicyWrite", err)
	}
	if removed, err := Unbind(e, subAdmin, f.onlyA, subUser, "Contributor"); removed || !errors.Is(err, ErrPolicyWrite) {
		t.Errorf("Unbind with the store down = %v, %v; want false, ErrPolicyWrite", removed, err)
	}
	if !bound(t, e, subUser, "Contributor", f.orgA) {
		t.Error("a removal the store refused removed the binding")
	}
	if err := Revoke(e, subUser, "Contributor", f.orgA); !errors.Is(err, ErrPolicyWrite) {
		t.Errorf("Revoke with the store down = %v, want ErrPolicyWrite", err)
	}
	if err := RemoveOrganizationBindings(e, f.orgA); !errors.Is(err, ErrPolicyWrite) {
		t.Errorf("RemoveOrganizationBindings with the store down = %v, want ErrPolicyWrite", err)
	}
	if err := RemoveProjectBindings(e, projA1); !errors.Is(err, ErrPolicyWrite) {
		t.Errorf("RemoveProjectBindings with the store down = %v, want ErrPolicyWrite", err)
	}
}

// hangingDB is a database that never answers: every call waits for its
// context to end and fails with the context's error.
type hangingDB struct{}

func (hangingDB) Exec(ctx context.Context, _ string, _ ...interface{}) (pgconn.CommandTag, error) {
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}
func (hangingDB) Query(ctx context.Context, _ string, _ ...interface{}) (pgx.Rows, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (hangingDB) QueryRow(context.Context, string, ...interface{}) pgx.Row { return nil }
func (hangingDB) CopyFrom(ctx context.Context, _ pgx.Identifier, _ []string, _ pgx.CopyFromSource) (int64, error) {
	<-ctx.Done()
	return 0, ctx.Err()
}
func (hangingDB) Begin(ctx context.Context) (pgx.Tx, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestPolicyWriteTimeout (review SMELL 2): the enforcer holds its write
// lock while the adapter writes, so a write to a database that never
// answers must fail within the adapter's bound (ErrPolicyWrite), not hold
// every authorization decision forever. Each kind of write is checked: an
// insert (a transaction), a single delete, and a filtered delete.
func TestPolicyWriteTimeout(t *testing.T) {
	t.Parallel()
	f := newOrgFixture(t)
	e := memEnforcer(t)
	for _, b := range [][3]string{{subAdmin, AdminRole, Global}, {subAdmin, OrganizationOwnerRole, f.orgA}, {subUser, "Contributor", f.orgA}} {
		if _, err := e.AddGroupingPolicy(b[0], b[1], b[2]); err != nil {
			t.Fatal(err)
		}
	}
	e.Core().SetAdapter(coredb.NewCasbinAdapter(hangingDB{}).WithWriteTimeout(50 * time.Millisecond))
	for name, write := range map[string]func() error{
		"Bind": func() error {
			_, err := Bind(e, subAdmin, f.onlyA, subOrgAdminA, "Contributor")
			return err
		},
		"Unbind": func() error {
			_, err := Unbind(e, subAdmin, f.onlyA, subUser, "Contributor")
			return err
		},
		"RemoveOrganizationBindings": func() error { return RemoveOrganizationBindings(e, f.orgA) },
	} {
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- write() }()
		select {
		case err := <-done:
			if !errors.Is(err, ErrPolicyWrite) {
				t.Errorf("%s with the database hung = %v, want ErrPolicyWrite", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s with the database hung did not return within 3s", name)
		}
		// The enforcer's lock is free again: a decision is answered.
		if _, err := AuthorizeIn(e, subUser, f.inA1, "Projects", "Read"); err != nil {
			t.Errorf("AuthorizeIn after %s: %v", name, err)
		}
		t.Logf("%s returned after %v", name, time.Since(start))
	}
}
