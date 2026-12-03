package server

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// The personal-organization backfill (IMM-2740) over real Postgres, the real
// enforcer and the real ensure call. Runs only where HUDDLE_TEST_DATABASE_URL
// is set (CI). Each test has its own database, so the advisory lock is its own.

const (
	bfAlice   = "310000000000000000001" // bound in a team organization
	bfBob     = "310000000000000000002" // bound in a team organization
	bfCarol   = "310000000000000000003" // blocked
	bfDave    = "310000000000000000004" // no binding at all
	bfTeamOrg = "ee000000-0000-4000-8000-0000000000b1"
)

type backfillRig struct {
	pool  *pgxpool.Pool
	api   *OrganizationAPI
	jobs  db.Backfills
	store db.OrganizationStore
	e     *db.Enforcer
}

func newBackfillRig(t *testing.T, mode string, vols ProjectVolumes) *backfillRig {
	t.Helper()
	ctx := context.Background()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(ctx, pool, "")
	if err != nil {
		t.Fatal(err)
	}
	store := db.OrganizationStore{Queries: sqlc.New(pool), Pool: pool}
	authz := CasbinAuthorizer{Enforcer: e, Personal: store}
	api := NewOrganizationAPI(store, authz, authz, nil).WithSignup(mode).WithPersonalOrganizations(store)
	if vols != nil {
		api.WithVolumes(vols)
	}
	team, err := store.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: mustUUID(t, bfTeamOrg), Slug: "bf-team", Name: "Team", CreatedBy: "someone"})
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{bfAlice, bfBob, bfCarol} {
		if _, err := e.AddGroupingPolicy(sub, db.OrganizationManagerRole, db.OrganizationDomain(team.ID)); err != nil {
			t.Fatal(err)
		}
	}
	for _, sub := range []string{bfAlice, bfBob, bfCarol, bfDave} {
		if _, err := pool.Exec(ctx, `INSERT INTO users (subject) VALUES ($1)`, sub); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE users SET blocked_at = now(), blocked_by = 'admin' WHERE subject = $1`, bfCarol); err != nil {
		t.Fatal(err)
	}
	return &backfillRig{pool: pool, api: api, jobs: db.Backfills{Pool: pool}, store: store, e: e}
}

func (r *backfillRig) personalOrgs(t *testing.T) map[string]string {
	t.Helper()
	rows, err := r.pool.Query(context.Background(), `SELECT personal_owner, id::text FROM organizations WHERE personal_owner IS NOT NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var owner, id string
		if err := rows.Scan(&owner, &id); err != nil {
			t.Fatal(err)
		}
		out[owner] = id
	}
	return out
}

func (r *backfillRig) recorded(t *testing.T) bool {
	t.Helper()
	done, err := r.jobs.Done(context.Background(), db.PersonalOrganizationBackfill)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

func (r *backfillRig) generalProjects(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pool.QueryRow(context.Background(), `SELECT count(*) FROM projects p JOIN organizations o ON o.id = p.organization_id WHERE o.personal_owner IS NOT NULL AND p.slug = 'general'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// failingVolumes refuses the first failFirst provisions, then succeeds.
type failingVolumes struct {
	mu        sync.Mutex
	failFirst int
	calls     int
}

func (f *failingVolumes) Provision(context.Context, string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failFirst {
		return errors.New("claims refused")
	}
	return nil
}
func (f *failingVolumes) Remove(context.Context, string) error { return nil }

// TestPersonalBackfill runs its cases in order against one database each:
// they share nothing, and none is parallel, so a case never holds a lock
// another waits on.
func TestPersonalBackfill(t *testing.T) {
	ctx := context.Background()

	t.Run("covers every bound unblocked user, once, and a second run changes nothing", func(t *testing.T) {
		r := newBackfillRig(t, settings.SignupInviteOnly, nil)
		first, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if err != nil {
			t.Fatal(err)
		}
		if first.Skipped || first.Created != 2 || first.SkippedInviteOnly != 1 || first.Failed != 0 {
			t.Fatalf("first run = %+v, want 2 created, 1 skipped (invite-only), 0 failed", first)
		}
		orgs := r.personalOrgs(t)
		if len(orgs) != 2 || orgs[bfAlice] == "" || orgs[bfBob] == "" {
			t.Fatalf("personal organizations = %v, want alice and bob only (carol is blocked, dave is unbound)", orgs)
		}
		if n := r.generalProjects(t); n != 2 {
			t.Errorf("%d General projects, want 2", n)
		}
		if !r.recorded(t) {
			t.Fatal("no completion record after a full run")
		}
		// The owner's Owner binding is live in the enforcer's memory without a
		// restart: the ensure wrote it straight to casbin_rule.
		for _, sub := range []string{bfAlice, bfBob} {
			if ok, err := r.e.HasGroupingPolicy(sub, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, orgs[sub]))); err != nil || !ok {
				t.Errorf("in-memory Owner binding of %s = %v, %v; want loaded", sub, ok, err)
			}
		}

		second, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if err != nil {
			t.Fatal(err)
		}
		if !second.Skipped || second.Reason != "already done" || second.Created != 0 {
			t.Errorf("second run = %+v, want skipped as already done", second)
		}
		again := r.personalOrgs(t)
		if len(again) != 2 || again[bfAlice] != orgs[bfAlice] || again[bfBob] != orgs[bfBob] {
			t.Errorf("after the second run: %v, want the same two organizations %v", again, orgs)
		}
	})

	t.Run("a finished run never recreates an organization an Admin deleted", func(t *testing.T) {
		r := newBackfillRig(t, settings.SignupInviteOnly, nil)
		if _, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `DELETE FROM projects WHERE organization_id IN (SELECT id FROM organizations WHERE personal_owner = $1)`, bfAlice); err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(ctx, `DELETE FROM organizations WHERE personal_owner = $1`, bfAlice); err != nil {
			t.Fatal(err)
		}
		if _, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs); err != nil {
			t.Fatal(err)
		}
		if _, ok := r.personalOrgs(t)[bfAlice]; ok {
			t.Error("the rerun recreated alice's deleted personal organization")
		}
	})

	t.Run("a failed user leaves no record and the rerun finishes the rest", func(t *testing.T) {
		vols := &failingVolumes{failFirst: 1}
		r := newBackfillRig(t, settings.SignupInviteOnly, vols)
		first, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if !errors.Is(err, ErrBackfillIncomplete) || first.Failed != 1 || first.Created != 1 {
			t.Fatalf("first run = %+v, %v; want 1 failed, 1 created, ErrBackfillIncomplete", first, err)
		}
		if r.recorded(t) {
			t.Fatal("a run with a failure wrote the completion record")
		}
		if n := len(r.personalOrgs(t)); n != 1 {
			t.Fatalf("%d personal organizations after the failed run, want 1 (the failure rolled back)", n)
		}
		second, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if err != nil || second.Created != 1 || second.Existing != 1 || second.Failed != 0 {
			t.Fatalf("second run = %+v, %v; want 1 created, 1 existing", second, err)
		}
		if !r.recorded(t) || len(r.personalOrgs(t)) != 2 {
			t.Errorf("after the rerun: recorded %v, %d organizations; want true, 2", r.recorded(t), len(r.personalOrgs(t)))
		}
	})

	t.Run("open sign-up covers the unbound user too, but never a blocked one", func(t *testing.T) {
		r := newBackfillRig(t, settings.SignupOpen, nil)
		res, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if err != nil || res.Created != 3 || res.SkippedInviteOnly != 0 {
			t.Fatalf("run = %+v, %v; want 3 created", res, err)
		}
		orgs := r.personalOrgs(t)
		if _, ok := orgs[bfDave]; !ok {
			t.Error("dave, unbound, has no personal organization in open mode")
		}
		if _, ok := orgs[bfCarol]; ok {
			t.Error("carol, blocked, got a personal organization")
		}
	})

	t.Run("an existing organization with a stripped Owner binding is put back", func(t *testing.T) {
		r := newBackfillRig(t, settings.SignupInviteOnly, nil)
		ens, err := r.store.EnsurePersonalOrganization(ctx, bfAlice, db.PersonalProvisioner{})
		if err != nil || !ens.Created {
			t.Fatal(ens, err)
		}
		if _, err := r.pool.Exec(ctx, `DELETE FROM casbin_rule WHERE ptype = 'g' AND v0 = $1 AND v2 = $2`, bfAlice, db.OrganizationDomain(ens.Organization.ID)); err != nil {
			t.Fatal(err)
		}
		res, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if err != nil || res.Restored != 1 || res.Created != 1 {
			t.Fatalf("run = %+v, %v; want 1 restored (alice), 1 created (bob)", res, err)
		}
		var held bool
		if err := r.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM casbin_rule WHERE ptype = 'g' AND v0 = $1 AND v1 = $2 AND v2 = $3)`,
			bfAlice, db.OrganizationOwnerRole, db.OrganizationDomain(ens.Organization.ID)).Scan(&held); err != nil || !held {
			t.Errorf("alice's Owner binding held = %v, %v", held, err)
		}
	})

	t.Run("a pod that does not get the lock skips the run", func(t *testing.T) {
		r := newBackfillRig(t, settings.SignupInviteOnly, nil)
		ran, err := r.jobs.WithLock(ctx, func(ctx context.Context) error {
			res, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
			if err != nil || !res.Skipped || res.Reason != "another pod is running it" {
				t.Errorf("run under a held lock = %+v, %v; want skipped for the lock", res, err)
			}
			return nil
		})
		if err != nil || !ran {
			t.Fatalf("outer lock = %v, %v", ran, err)
		}
		if n := len(r.personalOrgs(t)); n != 0 || r.recorded(t) {
			t.Errorf("the skipped run wrote %d organizations, recorded %v; want 0, false", n, r.recorded(t))
		}
		// Released with the connection: the next run takes it.
		res, err := r.api.BackfillPersonalOrganizations(ctx, r.jobs)
		if err != nil || res.Skipped || res.Created != 2 {
			t.Errorf("run after the lock was released = %+v, %v; want 2 created", res, err)
		}
	})
}
