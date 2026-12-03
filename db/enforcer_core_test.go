package db

import (
	"context"
	"testing"
	"time"

	coredb "github.com/andrewmyhre/go-web-base/core/db"
)

// Tests of the app's use of core's enforcer (IMM-2285): every policy access
// holds coredb.LockOf, the in-memory model is core's, the adapter's write
// timeout is the app's 5s, and the bootstrap claim yields to an existing
// Admin.

// blocked reports whether fn is still running after a short wait, and, if so,
// returns a finish that waits for it once its lock has been released.
func blocked(t *testing.T, name string, fn func()) (isBlocked bool, finish func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
		return false, func() {}
	case <-time.After(150 * time.Millisecond):
		return true, func() {
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Errorf("%s did not finish after its lock was released", name)
			}
		}
	}
}

// accessors is every way the app reaches the policy, each given an enforcer
// that holds an organization and its operator so the call gets as far as the
// policy. write says whether the call changes the policy.
func accessors(t *testing.T, e *Enforcer) []struct {
	name  string
	write bool
	fn    func()
} {
	f := newOrgFixture(t)
	type acc = struct {
		name  string
		write bool
		fn    func()
	}
	return []acc{
		{"Enforce", false, func() { _, _ = e.Enforce("u", Global, "Projects", "Read") }},
		{"HasPolicy", false, func() { _, _ = e.HasPolicy(AdminRole, "Projects", "Read", Global) }},
		{"HasGroupingPolicy", false, func() { _, _ = e.HasGroupingPolicy("u", AdminRole, Global) }},
		{"GetPolicy", false, func() { _, _ = e.GetPolicy() }},
		{"GetFilteredPolicy", false, func() { _, _ = e.GetFilteredPolicy(0, AdminRole) }},
		{"GetGroupingPolicy", false, func() { _, _ = e.GetGroupingPolicy() }},
		{"GetFilteredGroupingPolicy", false, func() { _, _ = e.GetFilteredGroupingPolicy(0, "u") }},
		{"AuthorizeIn", false, func() { _, _ = AuthorizeIn(e, subUser, f.inA1, "Projects", "Read") }},
		{"Authorize", false, func() { _, _ = Authorize(e, subUser, projA1, "Projects", "Read") }},
		{"authorizeGlobal", false, func() { _, _ = authorizeGlobal(e, subUser, "Projects", "Read") }},
		{"AuthorizeRole", false, func() { _, _ = AuthorizeRole(e, "Contributor", "Projects", "Read") }},
		{"CanGrant", false, func() { _, _ = CanGrant(e, subAdmin, f.onlyA, "Contributor") }},
		{"HasRoleBinding", false, func() { _, _ = HasRoleBinding(e, subUser) }},
		{"RoleBindingsOf", false, func() { _, _ = RoleBindingsOf(e, subUser) }},
		{"GlobalBindingsOfOtherRoles", false, func() { _, _ = GlobalBindingsOfOtherRoles(e) }},
		{"BindingsIn", false, func() { _, _ = BindingsIn(e, []string{f.orgA}) }},
		{"IsGlobalAdmin", false, func() { _, _ = IsGlobalAdmin(e, subUser) }},
		{"SoleOwnerOrganizations", false, func() { _, _ = SoleOwnerOrganizations(e, subAdmin, nil) }},
		{"AddPolicy", true, func() { _, _ = e.AddPolicy("Nobody", "Projects", "Read", Global) }},
		{"RemovePolicy", true, func() { _, _ = e.RemovePolicy("Nobody", "Projects", "Read", Global) }},
		{"AddGroupingPolicy", true, func() { _, _ = e.AddGroupingPolicy("x", "Contributor", f.orgA) }},
		{"RemoveGroupingPolicy", true, func() { _, _ = e.RemoveGroupingPolicy("x", "Contributor", f.orgA) }},
		{"RemoveFilteredGroupingPolicy", true, func() { _, _ = e.RemoveFilteredGroupingPolicy(0, "x") }},
		{"LoadPolicy", true, func() { _ = e.LoadPolicy() }},
		{"Bind", true, func() { _, _ = Bind(e, subAdmin, f.onlyA, "y", "Contributor") }},
		{"Unbind", true, func() { _, _ = Unbind(e, subAdmin, f.onlyA, "y", "Contributor") }},
		{"Revoke", true, func() { _ = Revoke(e, "y", "Contributor", f.orgA) }},
		{"RemoveOrganizationBindings", true, func() { _ = RemoveOrganizationBindings(e, f.orgB) }},
		{"RemoveProjectBindings", true, func() { _ = RemoveProjectBindings(e, projB1) }},
		{"RemoveBindingsOf", true, func() { _, _ = RemoveBindingsOf(e, "z") }},
		{"ReloadBindings", true, func() { _ = ReloadBindings(e) }},
		{"AddBindingInMemory", true, func() { _ = AddBindingInMemory(e, "w", "Contributor", f.orgA) }},
	}
}

// TestEveryPolicyAccessHoldsTheLock fails if a read skips its RLock or a
// write its Lock. With the write lock held by the test, every access must
// wait; with only a read lock held, reads must go through and writes must
// wait. A skipped lock is therefore a deterministic failure, with no data
// race needed (the race detector would only catch it by luck of timing).
func TestEveryPolicyAccessHoldsTheLock(t *testing.T) {
	t.Parallel()
	e := memEnforcer(t)
	// LoadPolicy and the removals need an adapter to write through.
	e.Core().SetAdapter(&failingAdapter{})
	lock := coredb.LockOf(e.Core())

	// Phase 1: the write lock is held, so every access must wait.
	lock.Lock()
	var parked []func()
	for _, a := range accessors(t, e) {
		isBlocked, finish := blocked(t, a.name, a.fn)
		if !isBlocked {
			t.Errorf("%s ran while the write lock was held: it skips the enforcer's lock", a.name)
		}
		parked = append(parked, finish)
	}
	lock.Unlock()
	for _, finish := range parked {
		finish()
	}

	// Phase 2: only a read lock is held. Reads go first and writes after,
	// because a waiting writer holds back every reader that arrives later.
	lock.RLock()
	parked = nil
	for _, write := range []bool{false, true} {
		for _, a := range accessors(t, e) {
			if a.write != write {
				continue
			}
			isBlocked, finish := blocked(t, a.name, a.fn)
			switch {
			case a.write && !isBlocked:
				t.Errorf("%s ran while a read lock was held: a write needs the write lock", a.name)
			case !a.write && isBlocked:
				t.Errorf("%s waited behind a read lock: a read must only take RLock", a.name)
			}
			parked = append(parked, finish)
		}
	}
	lock.RUnlock()
	for _, finish := range parked {
		finish()
	}
}

// TestMemoryModelMatchesCore: the in-memory enforcer's model is a copy of
// the one core builds, so a change in core's model fails here.
func TestMemoryModelMatchesCore(t *testing.T) {
	t.Parallel()
	pool, _ := testAdapter(t)
	real := mustEnforcer(t, pool, "").Core().GetModel().ToText()
	mem := memEnforcer(t).Core().GetModel().ToText()
	if real != mem {
		t.Fatalf("memory enforcer model differs from core's:\ncore:\n%s\nmemory:\n%s", real, mem)
	}
}

// TestNewEnforcerBoundsPolicyWrites: a policy write to a database that
// blocks fails after PolicyWriteTimeout (5s) instead of holding the
// enforcer's lock, and so every authorization decision, until the database
// answers. The block is a lock on casbin_rule held by another transaction.
func TestNewEnforcerBoundsPolicyWrites(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("waits out the 5s policy write timeout")
	}
	ctx := context.Background()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(ctx) })
	if _, err := holder.Exec(ctx, `LOCK TABLE casbin_rule IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		err     error
		elapsed time.Duration
	}
	out := make(chan result, 1)
	start := time.Now()
	go func() {
		_, err := e.AddGroupingPolicy("late", "Contributor", Global)
		out <- result{err, time.Since(start)}
	}()
	select {
	case r := <-out:
		if r.err == nil {
			t.Fatal("the write succeeded against a locked table")
		}
		// The literal 5s, not the constant, so changing the constant fails.
		if r.elapsed < 4*time.Second || r.elapsed > 8*time.Second {
			t.Fatalf("write failed after %v, want about 5s", r.elapsed)
		}
		// The lock is free again: a decision is answered.
		if _, err := AuthorizeIn(e, "late", Scope{}, "Projects", "Read"); err != nil {
			t.Errorf("AuthorizeIn after the failed write: %v", err)
		}
	case <-time.After(20 * time.Second):
		_ = holder.Rollback(ctx)
		t.Fatal("the write did not return within 20s: the adapter has no write timeout")
	}
}

// TestClaimRefusesWhileAnAdminIsBound: a global Admin binding written
// without a claim row (core's own HUDDLE_ADMIN_SUB bootstrap) means the
// instance has an Admin, so the claim loses and writes no row.
func TestClaimRefusesWhileAnAdminIsBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, _ := testAdapter(t)
	e := mustEnforcer(t, pool, "")
	if _, err := e.AddGroupingPolicy("core-admin", AdminRole, Global); err != nil {
		t.Fatal(err)
	}
	won, err := Bootstrap{Pool: pool, Enforcer: e}.ClaimFirstAdmin(ctx, "newcomer")
	if err != nil || won {
		t.Fatalf("claim beside an existing Admin = %v, %v; want false, nil", won, err)
	}
	if sub, rows := bootstrapRow(t, pool); rows != 0 {
		t.Fatalf("instance_bootstrap = %d rows, %q; want none written by a refused claim", rows, sub)
	}
	if got := globalAdmins(t, e); len(got) != 1 || got[0] != "core-admin" {
		t.Fatalf("global admins = %v, want [core-admin]", got)
	}
}
