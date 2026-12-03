package server

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/settings"
)

// Blocking (IMM-2256) over the real test Postgres and the real enforcer over
// it. The routes' rules are pinned on the in-memory store in
// adminusers_test.go; here the SQL, the persisted bindings and the invitations
// are real.

const (
	dbAdmin   = "800000000000000000001"
	dbInviter = "800000000000000000002" // Organization Admin in acme, invites
	dbPerson  = "800000000000000000003" // invited, never signed in until the test says so
	dbOwner   = "800000000000000000004" // sole Owner of beta
	dbOwner2  = "800000000000000000005"

	dbAcme = "a8000000-0000-4000-8000-0000000000a1"
	dbBeta = "a8000000-0000-4000-8000-0000000000b1"
)

type adminDBRig struct {
	pool    *pgxpool.Pool
	e       *db.Enforcer
	authz   CasbinAuthorizer
	q       *sqlc.Queries
	blocked *BlockedUsers
	h       http.Handler
	invites int
}

func newAdminDBRig(t *testing.T) *adminDBRig {
	t.Helper()
	ctx := context.Background()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(ctx, pool, dbAdmin)
	if err != nil {
		t.Fatal(err)
	}
	q := sqlc.New(pool)
	for slug, id := range map[string]string{"acme": dbAcme, "beta": dbBeta} {
		if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: mustUUID(t, id), Slug: slug, Name: slug, CreatedBy: dbAdmin}); err != nil {
			t.Fatal(err)
		}
	}
	acme, beta := db.OrganizationDomain(mustUUID(t, dbAcme)), db.OrganizationDomain(mustUUID(t, dbBeta))
	for _, g := range [][3]string{
		{dbInviter, db.OrganizationAdminRole, acme},
		{dbOwner, db.OrganizationOwnerRole, beta},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range []string{dbAdmin, dbInviter, dbOwner, dbOwner2} {
		if err := q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: s, Name: "N " + s[len(s)-1:], Email: s[len(s)-1:] + "@example.com"}); err != nil {
			t.Fatal(err)
		}
	}
	sessions := newMemStore()
	for _, s := range []string{dbAdmin, dbInviter, dbOwner, dbOwner2} {
		sessions.data[sessionFor(s)] = map[string]string{sessionSub: s}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	rig := &adminDBRig{pool: pool, e: e, authz: authz, q: q, blocked: NewBlockedUsers(q, zap.NewNop())}
	api := NewAdminUserAPI(q, authz, rig.blocked, zap.NewNop())
	r := NewRouter("t", "0").WithAuth(sessions, authz).WithBlocked(rig.blocked)
	del := Permission{Resource: Users, Verb: Delete}
	for _, err := range []error{
		Register(r, op(http.MethodGet, AdminUsersPath, Permission{Resource: Users, Verb: Read}), api.List),
		Register(r, op(http.MethodPost, AdminUserBlockPath, del), api.Block),
		Register(r, op(http.MethodDelete, AdminUserBlockPath, del), api.Unblock),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

func (rig *adminDBRig) do(as, method, path string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *adminDBRig) invite(t *testing.T, org, by, email string) {
	t.Helper()
	rig.invites++
	now := time.Now()
	if _, err := rig.q.CreateInvitation(context.Background(), sqlc.CreateInvitationParams{
		ID: mustUUID(t, fmt.Sprintf("e8000000-0000-4000-8000-%012d", rig.invites)), OrganizationID: mustUUID(t, org), Email: email, Role: "Contributor", InvitedBy: by,
		CreatedAt: pgtype.Timestamptz{Time: now, Valid: true}, ExpiresAt: pgtype.Timestamptz{Time: now.Add(InvitationTTL), Valid: true},
	}); err != nil {
		t.Fatal(err)
	}
}

func (rig *adminDBRig) pendingInvitations(t *testing.T) int {
	t.Helper()
	var n int
	if err := rig.pool.QueryRow(context.Background(), `SELECT count(*) FROM organization_invitations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// reloaded is a fresh enforcer over the same store: what a restart would
// see, so a binding removed only in memory shows up as still there.
func (rig *adminDBRig) reloaded(t *testing.T) *db.Enforcer {
	t.Helper()
	e, err := db.NewEnforcer(context.Background(), rig.pool, dbAdmin)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// TestBlockOverPostgres: the block is stored, the inviter's bindings are gone
// from the store (a fresh enforcer agrees), their invitations are deleted and
// another inviter's are not, the list shows it, and unblock clears the row and
// restores nothing.
func TestBlockOverPostgres(t *testing.T) {
	t.Parallel()
	rig := newAdminDBRig(t)
	acme := db.OrganizationDomain(mustUUID(t, dbAcme))
	rig.invite(t, dbAcme, dbInviter, "aaaa@example.com")
	rig.invite(t, dbAcme, dbInviter, "bbbb@example.com")
	rig.invite(t, dbAcme, dbOwner, "cccc@example.com")

	rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbInviter+"/block")
	if rec.Code != http.StatusOK {
		t.Fatalf("block = %d %s", rec.Code, rec.Body)
	}
	if blocked, err := rig.q.IsSubjectBlocked(context.Background(), dbInviter); err != nil || !blocked {
		t.Fatalf("stored blocked = %v, %v", blocked, err)
	}
	if ok, _ := db.HasRoleBinding(rig.reloaded(t), dbInviter); ok {
		t.Error("a fresh enforcer still finds the blocked user's binding: the removal never reached the store")
	}
	if n := rig.pendingInvitations(t); n != 1 {
		t.Errorf("%d invitations left, want only the other inviter's 1", n)
	}
	if !rig.blocked.IsBlocked(dbInviter) {
		t.Error("the guard's set does not hold the blocked user")
	}

	list := rig.do(dbAdmin, http.MethodGet, AdminUsersPath)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `"blocked_by":"`+dbAdmin+`"`) {
		t.Fatalf("list = %d %s, want the block with its blocker", list.Code, list.Body)
	}

	if rec := rig.do(dbAdmin, http.MethodDelete, AdminUsersPath+"/"+dbInviter+"/block"); rec.Code != http.StatusOK {
		t.Fatalf("unblock = %d %s", rec.Code, rec.Body)
	}
	if blocked, _ := rig.q.IsSubjectBlocked(context.Background(), dbInviter); blocked {
		t.Error("still blocked in the store after the unblock")
	}
	if ok, _ := rig.e.HasGroupingPolicy(dbInviter, db.OrganizationAdminRole, acme); ok {
		t.Error("unblock restored the binding")
	}
}

// TestBlockLastOwnerOverPostgres: the sole Owner of beta is refused, naming
// beta, and nothing changes in the store; with a second Owner the block goes
// through and the other Owner is then the last.
func TestBlockLastOwnerOverPostgres(t *testing.T) {
	t.Parallel()
	rig := newAdminDBRig(t)
	beta := db.OrganizationDomain(mustUUID(t, dbBeta))
	rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbOwner+"/block")
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "beta") {
		t.Fatalf("block of the sole Owner = %d %s, want 409 naming beta", rec.Code, rec.Body)
	}
	if blocked, _ := rig.q.IsSubjectBlocked(context.Background(), dbOwner); blocked {
		t.Fatal("a refused block was stored")
	}
	if ok, _ := db.HasRoleBinding(rig.reloaded(t), dbOwner); !ok {
		t.Fatal("a refused block removed the Owner's binding from the store")
	}
	if _, err := rig.e.AddGroupingPolicy(dbOwner2, db.OrganizationOwnerRole, beta); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbOwner+"/block"); rec.Code != http.StatusOK {
		t.Fatalf("block with a second Owner = %d %s, want 200", rec.Code, rec.Body)
	}
	if rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbOwner2+"/block"); rec.Code != http.StatusConflict {
		t.Fatalf("block of the remaining Owner = %d %s, want 409", rec.Code, rec.Body)
	}
	if rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbAdmin+"/block"); rec.Code != http.StatusConflict {
		t.Fatalf("block of the Admin by the Admin = %d, want 409", rec.Code)
	}
}

// TestBlockedUserCannotSignInThroughAnInvitation: with a valid invitation
// waiting for the person's verified email and a valid inviter, the real gate
// refuses a blocked person in both modes and leaves the invitation unused;
// after the unblock the same invitation converts and lets them in.
func TestBlockedUserCannotSignInThroughAnInvitation(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{settings.SignupInviteOnly, settings.SignupOpen} {
		t.Run(mode, func(t *testing.T) {
			rig := newAdminDBRig(t)
			ctx := context.Background()
			rig.invite(t, dbAcme, dbInviter, "person@example.com")
			if err := rig.q.UpsertUser(ctx, sqlc.UpsertUserParams{Subject: dbPerson, Name: "P", Email: "person@example.com"}); err != nil {
				t.Fatal(err)
			}
			if rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbPerson+"/block"); rec.Code != http.StatusOK {
				t.Fatalf("block = %d %s", rec.Code, rec.Body)
			}
			gate := func() int {
				g := NewSignInGate(rig.authz, nil).WithSignup(mode).
					WithInvitations(Invitations{Store: rig.q, Bindings: rig.authz}).WithBlocked(rig.q)
				return gateStatus(g, dbPerson, "person@example.com")
			}
			if got := gate(); got != http.StatusForbidden {
				t.Fatalf("gate for a blocked person with an invitation = %d, want 403", got)
			}
			if n := rig.pendingInvitations(t); n != 1 {
				t.Fatalf("%d invitations after the refused sign-in, want it still pending", n)
			}
			if ok, _ := db.HasRoleBinding(rig.e, dbPerson); ok {
				t.Fatal("a blocked person was bound through the invitation")
			}
			if rec := rig.do(dbAdmin, http.MethodDelete, AdminUsersPath+"/"+dbPerson+"/block"); rec.Code != http.StatusOK {
				t.Fatalf("unblock = %d %s", rec.Code, rec.Body)
			}
			if got := gate(); got != 0 {
				t.Fatalf("gate after the unblock = %d, want 0", got)
			}
			if ok, _ := db.HasRoleBinding(rig.e, dbPerson); !ok {
				t.Fatal("the invitation did not convert after the unblock")
			}
		})
	}
}

// TestBlockKeepsPersonalOrganizationOverPostgres (IMM-2738): blocking the
// owner of a real personal organization is allowed (the last-Owner rule skips
// it), strips the Owner binding, and leaves the organization and its General
// project in place for the Admin's cascade delete or a repair on unblock.
func TestBlockKeepsPersonalOrganizationOverPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newAdminDBRig(t)
	store := db.OrganizationStore{Queries: rig.q, Pool: rig.pool}
	res, err := store.EnsurePersonalOrganization(ctx, dbOwner2, db.PersonalProvisioner{})
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.e.LoadPolicy(); err != nil {
		t.Fatal(err)
	}
	if rec := rig.do(dbAdmin, http.MethodPost, AdminUsersPath+"/"+dbOwner2+"/block"); rec.Code != http.StatusOK {
		t.Fatalf("block of a personal organization's owner = %d %s, want 200", rec.Code, rec.Body)
	}
	count := func(q string, args ...any) int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM organizations WHERE id = $1`, res.Organization.ID); n != 1 {
		t.Errorf("personal organization rows after the block = %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM projects WHERE organization_id = $1 AND slug = 'general'`, res.Organization.ID); n != 1 {
		t.Errorf("General project rows after the block = %d, want 1", n)
	}
	if n := count(`SELECT count(*) FROM casbin_rule WHERE ptype = 'g' AND v0 = $1`, dbOwner2); n != 0 {
		t.Errorf("the blocked owner kept %d bindings in the store, want 0", n)
	}
}
