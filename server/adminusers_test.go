package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The Admin's user routes (IMM-2256) over the real guard, the real role
// definitions and an in-memory enforcer; the SQL behind the store is pinned
// against Postgres in db/users_test.go and the integration tests.

const (
	admAdmin   = "600000000000000000001" // global Admin
	admOwnerA  = "600000000000000000002" // Owner of A (sole)
	admOwnerB1 = "600000000000000000003" // Owner of B, with B2
	admOwnerB2 = "600000000000000000004"
	admContrib = "600000000000000000005" // Contributor in a project of A
	admPlain   = "600000000000000000006" // no binding
	admOrgAdm  = "600000000000000000007" // Organization Admin in A
	admGhost   = "600000000000000000008" // sole Owner of an organization that no longer exists
	admNoRow   = "600000000000000000099" // bound, never signed in: no users row

	admOrgA    = "a6000000-0000-4000-8000-0000000000a1"
	admOrgB    = "a6000000-0000-4000-8000-0000000000b1"
	admOrgGone = "a6000000-0000-4000-8000-0000000000d1"
	admPA      = "b6000000-0000-4000-8000-0000000000a2"
)

// memAdminStore is an AdminUserStore over maps.
type memAdminStore struct {
	mu       sync.Mutex
	rows     map[string]sqlc.User
	orgs     []sqlc.Organization
	projects []sqlc.Project
	// invited is the subjects DeleteInvitationsByInviter was called for.
	invited []string
	// failBlock, failInvites and failOrgs make that call fail.
	failBlock, failInvites, failOrgs error
	now                              time.Time
}

func (m *memAdminStore) ListUsersPage(_ context.Context, a sqlc.ListUsersPageParams) ([]sqlc.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var subs []string
	for s := range m.rows {
		if s > a.After {
			subs = append(subs, s)
		}
	}
	sort.Strings(subs)
	if len(subs) > int(a.PageSize) {
		subs = subs[:a.PageSize]
	}
	out := make([]sqlc.User, 0, len(subs))
	for _, s := range subs {
		out = append(out, m.rows[s])
	}
	return out, nil
}

func (m *memAdminStore) BlockUser(_ context.Context, a sqlc.BlockUserParams) (sqlc.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failBlock != nil {
		return sqlc.User{}, m.failBlock
	}
	r, ok := m.rows[a.Subject]
	if !ok {
		return sqlc.User{}, pgx.ErrNoRows
	}
	// The SQL's coalesce: a second block keeps the first one's time and blocker.
	if !r.BlockedAt.Valid {
		r.BlockedAt = pgtype.Timestamptz{Time: m.now, Valid: true}
		r.BlockedBy = a.BlockedBy
	}
	m.rows[a.Subject] = r
	return r, nil
}

func (m *memAdminStore) UnblockUser(_ context.Context, sub string) (sqlc.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.rows[sub]
	if !ok {
		return sqlc.User{}, pgx.ErrNoRows
	}
	r.BlockedAt, r.BlockedBy = pgtype.Timestamptz{}, pgtype.Text{}
	m.rows[sub] = r
	return r, nil
}

func (m *memAdminStore) DeleteInvitationsByInviter(_ context.Context, by string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failInvites != nil {
		return 0, m.failInvites
	}
	m.invited = append(m.invited, by)
	return 1, nil
}

func (m *memAdminStore) ListOrganizations(context.Context) ([]sqlc.Organization, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failOrgs != nil {
		return nil, m.failOrgs
	}
	return m.orgs, nil
}

func (m *memAdminStore) ListProjects(context.Context) ([]sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.projects, nil
}

func (m *memAdminStore) blockedBy(sub string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r := m.rows[sub]
	return r.BlockedBy.String, r.BlockedAt.Valid
}

type adminRig struct {
	h        http.Handler
	store    *memAdminStore
	e        *db.Enforcer
	blocked  *BlockedUsers
	sessions *memStore
	tokens   *memTokens
}

func newAdminRig(t *testing.T) *adminRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	a, b, gone := db.OrganizationDomain(mustUUID(t, admOrgA)), db.OrganizationDomain(mustUUID(t, admOrgB)), db.OrganizationDomain(mustUUID(t, admOrgGone))
	for _, g := range [][3]string{
		{admAdmin, db.AdminRole, db.Global},
		{admOwnerA, db.OrganizationOwnerRole, a},
		{admOwnerA, "Contributor", admPA},
		{admOwnerB1, db.OrganizationOwnerRole, b},
		{admOwnerB2, db.OrganizationOwnerRole, b},
		{admContrib, "Contributor", admPA},
		{admOrgAdm, db.OrganizationAdminRole, a},
		{admGhost, db.OrganizationOwnerRole, gone},
		{admNoRow, "Contributor", admPA},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	store := &memAdminStore{rows: map[string]sqlc.User{}, now: time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)}
	for _, s := range []string{admAdmin, admOwnerA, admOwnerB1, admOwnerB2, admContrib, admPlain, admOrgAdm, admGhost} {
		store.rows[s] = sqlc.User{
			Subject: s, Name: "Name " + s[len(s)-2:], Email: s[len(s)-2:] + "@example.com",
			FirstSeen: pgtype.Timestamptz{Time: store.now.Add(-48 * time.Hour), Valid: true},
			LastSeen:  pgtype.Timestamptz{Time: store.now.Add(-time.Hour), Valid: true},
		}
	}
	store.orgs = []sqlc.Organization{
		{ID: mustUUID(t, admOrgA), Slug: "acme"},
		{ID: mustUUID(t, admOrgB), Slug: "bravo"},
	}
	store.projects = []sqlc.Project{{ID: mustUUID(t, admPA), OrganizationID: mustUUID(t, admOrgA), Slug: "web"}}

	sessions := newMemStore()
	for _, s := range []string{admAdmin, admOwnerA, admOwnerB1, admOwnerB2, admContrib, admPlain, admOrgAdm, admGhost} {
		sessions.data[sessionFor(s)] = map[string]string{sessionSub: s, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	blocked := NewBlockedUsers(&fakeBlockedSource{}, zap.NewNop())
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	api := NewAdminUserAPI(store, authz, blocked, zap.NewNop())
	tokens := newMemTokens()
	r := NewRouter("t", "0").WithAuth(sessions, authz).WithTokens(tokens, roleTable{}).WithBlocked(blocked)
	if err := Register(r, op(http.MethodGet, ProjectsPath, Authenticated), okHandler); err != nil {
		t.Fatal(err)
	}
	read := Permission{Resource: Users, Verb: Read}
	del := Permission{Resource: Users, Verb: Delete}
	for _, x := range []struct {
		o Operation
		f func() error
	}{
		{op(http.MethodGet, AdminUsersPath, read), func() error { return Register(r, op(http.MethodGet, AdminUsersPath, read), api.List) }},
		{op(http.MethodPost, AdminUserBlockPath, del), func() error { return Register(r, op(http.MethodPost, AdminUserBlockPath, del), api.Block) }},
		{op(http.MethodDelete, AdminUserBlockPath, del), func() error { return Register(r, op(http.MethodDelete, AdminUserBlockPath, del), api.Unblock) }},
	} {
		if err := x.f(); err != nil {
			t.Fatal(err)
		}
	}
	if err := Register(r, op(http.MethodGet, MePath, Authenticated), NewMe(nil, nil, nil)); err != nil {
		t.Fatal(err)
	}
	return &adminRig{h: mustBuild(t, r, zap.NewNop()), store: store, e: e, blocked: blocked, sessions: sessions, tokens: tokens}
}

func (rig *adminRig) do(t *testing.T, as, method, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	if as != "" {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	}
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *adminRig) block(t *testing.T, as, sub string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, as, http.MethodPost, AdminUsersPath+"/"+sub+"/block")
}

func (rig *adminRig) unblock(t *testing.T, as, sub string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.do(t, as, http.MethodDelete, AdminUsersPath+"/"+sub+"/block")
}

func (rig *adminRig) holds(t *testing.T, sub string) bool {
	t.Helper()
	ok, err := db.HasRoleBinding(rig.e, sub)
	if err != nil {
		t.Fatal(err)
	}
	return ok
}

func decodeAdminUser(t *testing.T, rec *httptest.ResponseRecorder) AdminUser {
	t.Helper()
	var u AdminUser
	if err := json.Unmarshal(rec.Body.Bytes(), &u); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	return u
}

// TestAdminUserRoutesAreAdminOnly: every route is 401 without a session and
// 403 to everyone who is not the global Admin, an Organization Owner and
// Admin included, and a refused block changes nothing.
func TestAdminUserRoutesAreAdminOnly(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	routes := []struct{ method, path string }{
		{http.MethodGet, AdminUsersPath},
		{http.MethodPost, AdminUsersPath + "/" + admPlain + "/block"},
		{http.MethodDelete, AdminUsersPath + "/" + admPlain + "/block"},
	}
	for _, r := range routes {
		if rec := rig.do(t, "", r.method, r.path); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous = %d, want 401", r.method, r.path, rec.Code)
		}
		for _, who := range []string{admOwnerA, admOrgAdm, admContrib, admPlain} {
			if rec := rig.do(t, who, r.method, r.path); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s as %s = %d, want 403", r.method, r.path, who, rec.Code)
			}
		}
	}
	if _, blocked := rig.store.blockedBy(admPlain); blocked || rig.blocked.IsBlocked(admPlain) {
		t.Fatal("a refused caller blocked a user")
	}
	if rec := rig.do(t, admAdmin, http.MethodGet, AdminUsersPath); rec.Code != http.StatusOK {
		t.Fatalf("GET as the Admin = %d %s, want 200", rec.Code, rec.Body)
	}
}

// TestAdminUserList: every user with their organizations, the admin flag, the
// blocked state and the email; a binding in a deleted organization names no
// organization.
func TestAdminUserList(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	rec := rig.do(t, admAdmin, http.MethodGet, AdminUsersPath)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Users     []AdminUser `json:"users"`
		NextAfter string      `json:"next_after"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.NextAfter != "" || len(out.Users) != 8 {
		t.Fatalf("got %d users, next_after %q; want 8 and none", len(out.Users), out.NextAfter)
	}
	byS := map[string]AdminUser{}
	for _, u := range out.Users {
		byS[u.Subject] = u
	}
	for sub, want := range map[string][]string{
		admAdmin:   {},
		admOwnerA:  {"acme"}, // the org's own binding, and a project of it: once
		admOwnerB1: {"bravo"},
		admContrib: {"acme"}, // through a project binding
		admPlain:   {},
		admGhost:   {}, // the organization is gone
	} {
		if got := byS[sub].Organizations; !slices.Equal(got, want) {
			t.Errorf("%s organizations = %v, want %v", sub, got, want)
		}
	}
	if !byS[admAdmin].Admin || byS[admOwnerA].Admin {
		t.Errorf("admin flags: Admin %v, Owner %v; want true, false", byS[admAdmin].Admin, byS[admOwnerA].Admin)
	}
	if byS[admOwnerA].Email != "02@example.com" || byS[admOwnerA].Name != "Name 02" {
		t.Errorf("owner row = %+v, want its name and email", byS[admOwnerA])
	}
	if byS[admOwnerA].Blocked || byS[admOwnerA].BlockedAt != nil || byS[admOwnerA].BlockedBy != "" {
		t.Errorf("an unblocked user shows as blocked: %+v", byS[admOwnerA])
	}
	if !strings.Contains(rec.Body.String(), `"organizations":[]`) {
		t.Errorf("a user in no organization must show [] not null: %s", rec.Body)
	}

	// Blocked users carry who and when.
	if rec := rig.block(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatalf("block = %d %s", rec.Code, rec.Body)
	}
	rec = rig.do(t, admAdmin, http.MethodGet, AdminUsersPath)
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, u := range out.Users {
		if u.Subject != admContrib {
			continue
		}
		if !u.Blocked || u.BlockedBy != admAdmin || u.BlockedAt == nil || !u.BlockedAt.Equal(rig.store.now) || len(u.Organizations) != 0 {
			t.Errorf("blocked row = %+v, want blocked by the Admin at %v with no organizations", u, rig.store.now)
		}
	}
}

// TestAdminUserListPaging: limit and after walk the directory in subject
// order without repeats; next_after is absent on the last page.
func TestAdminUserListPaging(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	var seen []string
	after := ""
	for page := 0; page < 10; page++ {
		path := AdminUsersPath + "?limit=3"
		if after != "" {
			path += "&after=" + after
		}
		rec := rig.do(t, admAdmin, http.MethodGet, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("page %d = %d %s", page, rec.Code, rec.Body)
		}
		var out struct {
			Users     []AdminUser `json:"users"`
			NextAfter string      `json:"next_after"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if len(out.Users) > 3 {
			t.Fatalf("page %d holds %d users with limit 3", page, len(out.Users))
		}
		for _, u := range out.Users {
			seen = append(seen, u.Subject)
		}
		if out.NextAfter == "" {
			break
		}
		if len(out.Users) != 3 {
			t.Fatalf("page %d has a next_after but %d users", page, len(out.Users))
		}
		after = out.NextAfter
	}
	if len(seen) != 8 || !sort.StringsAreSorted(seen) {
		t.Fatalf("paging saw %v, want all 8 users once, in order", seen)
	}
	if rec := rig.do(t, admAdmin, http.MethodGet, AdminUsersPath+"?limit=0"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("limit=0 = %d, want 422", rec.Code)
	}
	if rec := rig.do(t, admAdmin, http.MethodGet, AdminUsersPath+"?limit=201"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("limit=201 = %d, want 422", rec.Code)
	}
}

// TestBlockRemovesBindingsAndEndsTheLiveSession: the blocked user's live
// session is refused by the guard on an Authenticated route (the session is
// still in the store), their bindings are gone, and the invitations they made
// are voided. Everybody else is untouched.
func TestBlockRemovesBindingsAndEndsTheLiveSession(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	if rec := rig.do(t, admOwnerB1, http.MethodGet, MePath); rec.Code != http.StatusOK {
		t.Fatalf("GET /me before the block = %d, want 200", rec.Code)
	}
	rec := rig.block(t, admAdmin, admOwnerB1)
	if rec.Code != http.StatusOK {
		t.Fatalf("block = %d %s", rec.Code, rec.Body)
	}
	u := decodeAdminUser(t, rec)
	if !u.Blocked || u.BlockedBy != admAdmin || len(u.Organizations) != 0 {
		t.Fatalf("answer = %+v, want blocked by the Admin with no organizations", u)
	}
	if rig.holds(t, admOwnerB1) {
		t.Error("the blocked user still holds a binding")
	}
	if !rig.holds(t, admOwnerB2) || !rig.holds(t, admOwnerA) {
		t.Error("blocking one user removed someone else's binding")
	}
	if !slices.Equal(rig.store.invited, []string{admOwnerB1}) {
		t.Errorf("invitations voided for %v, want [%s]", rig.store.invited, admOwnerB1)
	}
	if !rig.sessions.has(sessionFor(admOwnerB1)) {
		t.Fatal("test premise: the session record is still in the store")
	}
	rec = rig.do(t, admOwnerB1, http.MethodGet, MePath)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "blocked") {
		t.Fatalf("GET /me with the blocked user's live session = %d %s, want 403 saying blocked", rec.Code, rec.Body)
	}
	if rec := rig.do(t, admOwnerB2, http.MethodGet, MePath); rec.Code != http.StatusOK {
		t.Errorf("another user's session = %d, want 200", rec.Code)
	}
}

// TestBlockRefusals: 409 for oneself, the global Admin and a last Owner (the
// answer names the organizations), 404 for a subject with no row or one that
// cannot be a user. Each refusal changes nothing.
func TestBlockRefusals(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	cases := []struct {
		name, sub string
		want      int
		contains  string
	}{
		{"the Admin blocks themselves", admAdmin, http.StatusConflict, "yourself"},
		{"the last Owner of acme", admOwnerA, http.StatusConflict, "acme"},
		{"no row", admNoRow, http.StatusNotFound, ""},
		{"unknown", "999", http.StatusNotFound, ""},
		{"a token subject", "token:ci", http.StatusNotFound, ""},
	}
	for _, c := range cases {
		rec := rig.block(t, admAdmin, c.sub)
		if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.contains) {
			t.Errorf("%s: block = %d %s, want %d containing %q", c.name, rec.Code, rec.Body, c.want, c.contains)
		}
	}
	for _, s := range []string{admAdmin, admOwnerA, admNoRow} {
		if _, blocked := rig.store.blockedBy(s); blocked || rig.blocked.IsBlocked(s) {
			t.Errorf("a refused block marked %s blocked", s)
		}
		if !rig.holds(t, s) {
			t.Errorf("a refused block removed %s's bindings", s)
		}
	}
	if len(rig.store.invited) != 0 {
		t.Errorf("a refused block voided invitations of %v", rig.store.invited)
	}
}

// TestBlockRefusesAnotherAdmin: an Admin who is not the caller is refused
// too, with its own message (the self check is not what stops it).
func TestBlockRefusesAnotherAdmin(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	const second = "600000000000000000050"
	if _, err := rig.e.AddGroupingPolicy(second, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	rig.store.rows[second] = sqlc.User{Subject: second}
	rec := rig.block(t, admAdmin, second)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "global Admin") {
		t.Fatalf("block of a second Admin = %d %s, want 409 naming the global Admin", rec.Code, rec.Body)
	}
	if rig.blocked.IsBlocked(second) || !rig.holds(t, second) {
		t.Fatal("the refusal changed something")
	}
}

// TestBlockLastOwnerRules: one of two Owners may be blocked (the other then
// becomes the last and is refused); blocking releases an organization when
// another Owner is added; a blocked Owner does not count as remaining; a
// binding in a deleted organization does not hold a block back.
func TestBlockLastOwnerRules(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	if rec := rig.block(t, admAdmin, admOwnerB1); rec.Code != http.StatusOK {
		t.Fatalf("block of one of two Owners = %d %s, want 200", rec.Code, rec.Body)
	}
	rec := rig.block(t, admAdmin, admOwnerB2)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "bravo") {
		t.Fatalf("block of the remaining Owner = %d %s, want 409 naming bravo", rec.Code, rec.Body)
	}
	// Add another Owner to acme, and its sole Owner can then be blocked.
	if _, err := rig.e.AddGroupingPolicy(admContrib, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, admOrgA))); err != nil {
		t.Fatal(err)
	}
	if rec := rig.block(t, admAdmin, admOwnerA); rec.Code != http.StatusOK {
		t.Fatalf("block of an Owner with another Owner = %d %s, want 200", rec.Code, rec.Body)
	}
	// A binding in a deleted organization holds nothing back.
	if rec := rig.block(t, admAdmin, admGhost); rec.Code != http.StatusOK {
		t.Fatalf("block of the sole Owner of a deleted organization = %d %s, want 200", rec.Code, rec.Body)
	}
	// The remaining Owner of acme is now admContrib; a blocked Owner left in
	// the policy (a direct bind of a blocked user) does not count as one.
	rig.blocked.add(admOrgAdm)
	if _, err := rig.e.AddGroupingPolicy(admOrgAdm, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, admOrgA))); err != nil {
		t.Fatal(err)
	}
	rec = rig.block(t, admAdmin, admContrib)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "acme") {
		t.Fatalf("block with only a blocked Owner left = %d %s, want 409 naming acme", rec.Code, rec.Body)
	}
}

// TestBlockLastOwnerNamesEveryOrganization: the 409 lists each organization,
// sorted.
func TestBlockLastOwnerNamesEveryOrganization(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	if _, err := rig.e.AddGroupingPolicy(admOwnerA, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, admOrgB))); err != nil {
		t.Fatal(err)
	}
	// admOwnerA is now Owner of acme alone and of bravo with two others.
	rec := rig.block(t, admAdmin, admOwnerA)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "acme") || strings.Contains(rec.Body.String(), "bravo") {
		t.Fatalf("block = %d %s, want 409 naming acme only", rec.Code, rec.Body)
	}
	for _, s := range []string{admOwnerB1, admOwnerB2} {
		if rec := rig.block(t, admAdmin, s); rec.Code != http.StatusOK && rec.Code != http.StatusConflict {
			t.Fatalf("unexpected %d", rec.Code)
		}
	}
	rec = rig.block(t, admAdmin, admOwnerA)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "acme, bravo") {
		t.Fatalf("block = %d %s, want 409 naming \"acme, bravo\" in order", rec.Code, rec.Body)
	}
}

// TestBlockSkipsPersonalOrganizations (IMM-2738): the sole Owner of a
// personal organization is blocked, and the answer for a user who is also
// the sole Owner of a team organization names the team organization alone.
// The team rule is unchanged: a sole Owner of a team organization is refused.
func TestBlockSkipsPersonalOrganizations(t *testing.T) {
	t.Parallel()
	const (
		personalOrg = "a6000000-0000-4000-8000-0000000000e1"
		personalSub = "600000000000000000060"
		mixedSub    = "600000000000000000061"
		mixedOrg    = "a6000000-0000-4000-8000-0000000000e2"
		teamOrg     = "a6000000-0000-4000-8000-0000000000e3"

		personalGeneral = "b6000000-0000-4000-8000-0000000000e4"
	)
	rig := newAdminRig(t)
	rig.store.orgs = append(rig.store.orgs,
		sqlc.Organization{ID: mustUUID(t, personalOrg), Slug: "u-aaaa", PersonalOwner: pgtype.Text{String: personalSub, Valid: true}},
		sqlc.Organization{ID: mustUUID(t, mixedOrg), Slug: "u-bbbb", PersonalOwner: pgtype.Text{String: mixedSub, Valid: true}},
		sqlc.Organization{ID: mustUUID(t, teamOrg), Slug: "team"},
	)
	rig.store.projects = append(rig.store.projects, sqlc.Project{ID: mustUUID(t, personalGeneral), OrganizationID: mustUUID(t, personalOrg), Slug: "general"})
	for _, s := range []string{personalSub, mixedSub} {
		rig.store.rows[s] = sqlc.User{Subject: s}
	}
	for _, g := range [][3]string{
		{personalSub, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, personalOrg))},
		{mixedSub, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, mixedOrg))},
		{mixedSub, db.OrganizationOwnerRole, db.OrganizationDomain(mustUUID(t, teamOrg))},
	} {
		if _, err := rig.e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	// The sole Owner of a team organization alone is still refused.
	if rec := rig.block(t, admAdmin, admOwnerA); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "acme") {
		t.Fatalf("block of a sole team Owner = %d %s, want 409 naming acme", rec.Code, rec.Body)
	}
	// A user whose only Owner binding is personal is blocked, bindings gone.
	if rec := rig.block(t, admAdmin, personalSub); rec.Code != http.StatusOK {
		t.Fatalf("block of a personal organization's owner = %d %s, want 200", rec.Code, rec.Body)
	}
	if !rig.blocked.IsBlocked(personalSub) || rig.holds(t, personalSub) {
		t.Error("the blocked personal owner is not blocked or kept a binding")
	}
	// The block leaves the personal organization and its General project in
	// place: the Admin's cascade delete or an unblock plus ensure repairs it.
	orgs, err := rig.store.ListOrganizations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(orgs, func(o sqlc.Organization) bool { return o.ID == mustUUID(t, personalOrg) }) {
		t.Error("blocking the owner removed the personal organization")
	}
	if !slices.ContainsFunc(rig.store.projects, func(p sqlc.Project) bool { return p.ID == mustUUID(t, personalGeneral) }) {
		t.Error("blocking the owner removed the General project")
	}
	// A user with a personal and a team Owner binding: the refusal names the
	// team organization only.
	rec := rig.block(t, admAdmin, mixedSub)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "team") || strings.Contains(rec.Body.String(), "u-bbbb") {
		t.Fatalf("block of a personal and team Owner = %d %s, want 409 naming team only", rec.Code, rec.Body)
	}
}

// TestBlockTwiceKeepsTheFirstBlocker: blocking a blocked user is the same as
// once, and still removes bindings a failed first attempt left.
func TestBlockTwiceKeepsTheFirstBlocker(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	const second = "600000000000000000060"
	rig.store.rows[second] = sqlc.User{Subject: second}
	if rec := rig.block(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	// A second Admin session blocks again.
	if _, err := rig.e.AddGroupingPolicy(second, db.AdminRole, db.Global); err != nil {
		t.Fatal(err)
	}
	rig.sessions.data[sessionFor(second)] = map[string]string{sessionSub: second}
	// Bring a binding back, as a half-finished block would have left it.
	if _, err := rig.e.AddGroupingPolicy(admContrib, "Contributor", admPA); err != nil {
		t.Fatal(err)
	}
	rec := rig.block(t, second, admContrib)
	if rec.Code != http.StatusOK {
		t.Fatalf("second block = %d %s, want 200", rec.Code, rec.Body)
	}
	if by, _ := rig.store.blockedBy(admContrib); by != admAdmin {
		t.Errorf("blocked_by = %q after a second block, want the first blocker %q", by, admAdmin)
	}
	if rig.holds(t, admContrib) {
		t.Error("the second block left the binding in place")
	}
}

// TestBlockFailuresAreFaultsNotRefusals: a failed mark is 500 with the
// bindings intact; a failed binding removal after the mark is 500 with the
// user already refused everywhere, and blocking again finishes it.
func TestBlockFailuresAreFaultsNotRefusals(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	rig.store.failBlock = errors.New("postgres is down")
	rec := rig.block(t, admAdmin, admContrib)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "postgres") {
		t.Fatalf("block with the store down = %d %s, want 500 without the cause", rec.Code, rec.Body)
	}
	if rig.blocked.IsBlocked(admContrib) || !rig.holds(t, admContrib) {
		t.Fatal("a failed mark still blocked the user or removed their bindings")
	}
	rig.store.failBlock = nil

	rig.store.failInvites = errors.New("boom")
	if rec := rig.block(t, admAdmin, admContrib); rec.Code != http.StatusInternalServerError {
		t.Fatalf("block with invitations failing = %d, want 500", rec.Code)
	}
	if !rig.blocked.IsBlocked(admContrib) {
		t.Fatal("the user is marked blocked in the store but not in the guard's set")
	}
	if rec := rig.do(t, admContrib, http.MethodGet, MePath); rec.Code != http.StatusForbidden {
		t.Fatalf("the half-blocked user's session = %d, want 403", rec.Code)
	}
	rig.store.failInvites = nil
	if rec := rig.block(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatalf("retry = %d %s, want 200", rec.Code, rec.Body)
	}

	// The organizations the 409 names cannot be read: a fault, and nothing blocked.
	rig.store.failOrgs = errors.New("orgs down")
	if rec := rig.block(t, admAdmin, admOwnerA); rec.Code != http.StatusInternalServerError {
		t.Fatalf("block with the organizations unreadable = %d %s, want 500", rec.Code, rec.Body)
	}
	if rig.blocked.IsBlocked(admOwnerA) {
		t.Fatal("blocked a sole Owner because the organization list failed")
	}
}

// TestUnblock: sign-in is possible again (the guard lets the live session
// through), the bindings are not restored, the answer says so, and an
// unblock of an unblocked user or of a subject with no row behaves.
func TestUnblock(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	if rec := rig.block(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	if rec := rig.do(t, admContrib, http.MethodGet, MePath); rec.Code != http.StatusForbidden {
		t.Fatalf("blocked session = %d, want 403", rec.Code)
	}
	rec := rig.unblock(t, admAdmin, admContrib)
	if rec.Code != http.StatusOK {
		t.Fatalf("unblock = %d %s", rec.Code, rec.Body)
	}
	u := decodeAdminUser(t, rec)
	if u.Blocked || u.BlockedAt != nil || u.BlockedBy != "" {
		t.Fatalf("answer = %+v, want unblocked", u)
	}
	if rig.blocked.IsBlocked(admContrib) {
		t.Fatal("the guard's set still holds the user")
	}
	if rec := rig.do(t, admContrib, http.MethodGet, MePath); rec.Code != http.StatusOK {
		t.Fatalf("unblocked session = %d, want 200", rec.Code)
	}
	if rig.holds(t, admContrib) {
		t.Fatal("unblock restored the bindings; it must not")
	}
	if rec := rig.unblock(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatalf("second unblock = %d, want 200", rec.Code)
	}
	if rec := rig.unblock(t, admAdmin, admNoRow); rec.Code != http.StatusNotFound {
		t.Fatalf("unblock of a subject with no row = %d, want 404", rec.Code)
	}
}

// TestBlockedUsersSet: Refresh replaces the set (an unblock elsewhere
// takes effect), a failed refresh keeps the old one, Run refreshes on its
// timer and stops with its context, and a nil set blocks nobody.
func TestBlockedUsersSet(t *testing.T) {
	t.Parallel()
	var nilSet *BlockedUsers
	if nilSet.IsBlocked("x") {
		t.Fatal("a nil set blocks someone")
	}
	nilSet.add("x")
	nilSet.remove("x")

	src := &fakeBlockedSource{subs: []string{"a", "b"}}
	b := NewBlockedUsers(src, nil)
	if b.IsBlocked("a") {
		t.Fatal("blocked before the first refresh")
	}
	if err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !b.IsBlocked("a") || !b.IsBlocked("b") || b.IsBlocked("c") {
		t.Fatal("refresh did not load the set")
	}
	src.set([]string{"b", "c"}, nil)
	if err := b.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b.IsBlocked("a") || !b.IsBlocked("c") {
		t.Fatal("refresh did not replace the set")
	}
	src.set(nil, errors.New("down"))
	if err := b.Refresh(context.Background()); err == nil {
		t.Fatal("a failed refresh returned nil")
	}
	if !b.IsBlocked("b") || !b.IsBlocked("c") {
		t.Fatal("a failed refresh emptied the set")
	}

	// The timer.
	src.set([]string{"z"}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.Run(ctx, 5*time.Millisecond); close(done) }()
	deadline := time.Now().Add(loadFactor * 3 * time.Second)
	for !b.IsBlocked("z") {
		if time.Now().After(deadline) {
			t.Fatal("Run never refreshed the set")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if b.IsBlocked("b") {
		t.Error("Run's refresh kept a subject that is no longer blocked")
	}
	// A failing refresh in Run keeps the set and the loop alive.
	src.set(nil, errors.New("down"))
	time.Sleep(30 * time.Millisecond)
	if !b.IsBlocked("z") {
		t.Error("a failed refresh in Run emptied the set")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(loadFactor * 3 * time.Second):
		t.Fatal("Run did not stop with its context")
	}
}

type fakeBlockedSource struct {
	mu   sync.Mutex
	subs []string
	err  error
}

func (f *fakeBlockedSource) set(s []string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.subs, f.err = s, err
}

func (f *fakeBlockedSource) ListBlockedSubjects(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.subs, f.err
}

// TestBlockedCreatorsProjectTokenIsRefused: a project token made by a user
// who is then blocked gets 403 on a route it could reach, a token made by
// someone else keeps working, and unblocking the creator restores it.
func TestBlockedCreatorsProjectTokenIsRefused(t *testing.T) {
	t.Parallel()
	rig := newAdminRig(t)
	mint := func(name, by string) string {
		secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, mustUUID(t, admPA), name, "", by, time.Time{}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return secret
	}
	get := func(secret string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, ProjectsPath, nil)
		req.Header.Set("Authorization", "Bearer "+secret)
		rig.h.ServeHTTP(rec, req)
		return rec
	}
	theirs, others := mint("theirs", admContrib), mint("others", admPlain)
	for _, s := range []string{theirs, others} {
		if rec := get(s); rec.Code != http.StatusOK {
			t.Fatalf("token before the block = %d %s, want 200", rec.Code, rec.Body)
		}
	}
	if rec := rig.block(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	if rec := get(theirs); rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "blocked") {
		t.Fatalf("blocked creator's token = %d %s, want 403 saying blocked", rec.Code, rec.Body)
	}
	if rec := get(others); rec.Code != http.StatusOK {
		t.Fatalf("another creator's token = %d, want 200", rec.Code)
	}
	if rec := rig.unblock(t, admAdmin, admContrib); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	if rec := get(theirs); rec.Code != http.StatusOK {
		t.Fatalf("token after the unblock = %d %s, want 200", rec.Code, rec.Body)
	}
}

// slowBlockedSource is a BlockedStore whose read waits for release, so a test
// can change the set while a Refresh is between its read and its swap.
type slowBlockedSource struct {
	reading, release chan struct{}
	subs             []string
}

func (s *slowBlockedSource) ListBlockedSubjects(context.Context) ([]string, error) {
	s.reading <- struct{}{}
	<-s.release
	return s.subs, nil
}

// TestRefreshKeepsChangesMadeDuringTheRead: a block or an unblock applied
// while a Refresh is reading survives its swap.
func TestRefreshKeepsChangesMadeDuringTheRead(t *testing.T) {
	t.Parallel()
	src := &slowBlockedSource{reading: make(chan struct{}), release: make(chan struct{}), subs: []string{"old"}}
	b := NewBlockedUsers(src, nil)
	b.set["gone"] = struct{}{}
	done := make(chan error)
	go func() { done <- b.Refresh(context.Background()) }()
	<-src.reading
	b.add("fresh")
	b.remove("old") // unblocked after the read began: the stale list still has it
	b.remove("gone")
	close(src.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !b.IsBlocked("fresh") {
		t.Error("a block made during the read was lost at the swap")
	}
	if b.IsBlocked("old") {
		t.Error("an unblock made during the read was undone by the swap")
	}
	if b.IsBlocked("gone") {
		t.Error("gone is blocked")
	}
	if len(b.changes) != 0 {
		t.Errorf("%d changes kept after the last refresh finished", len(b.changes))
	}
}
