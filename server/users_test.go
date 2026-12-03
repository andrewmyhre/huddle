package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The user directory (IMM-2202): sign-in records the claims, and GET
// /api/v1/users resolves subjects to names, with emails only for an admin
// in scope. The rig is the real router and guard over the real role
// definitions (an in-memory enforcer) and in-memory stores, so who is let
// through and who sees which email are decided exactly as in production.
// Every name and address here is made up.

// memUsers is UserStore in memory.
type memUsers struct {
	mu       sync.Mutex
	rows     map[string]sqlc.User
	projects []sqlc.Project
	upserts  int
	// err, listErr and upsertErr fail the matching call.
	err, listErr, upsertErr error
	// stall makes UpsertUser wait for its context, as a hung database does;
	// deadline is the time the last UpsertUser had left.
	stall    bool
	deadline time.Duration
}

func newMemUsers() *memUsers { return &memUsers{rows: map[string]sqlc.User{}} }

// UpsertUser is the SQL's ON CONFLICT as written in db/query/users.sql:
// replace name, email and picture, keep first_seen, move last_seen. The
// SQL itself is pinned against Postgres in db/users_test.go.
func (m *memUsers) UpsertUser(ctx context.Context, a sqlc.UpsertUserParams) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.upserts++
	m.deadline = 0
	if d, ok := ctx.Deadline(); ok {
		m.deadline = time.Until(d)
	}
	if m.stall {
		// Bounded, so a missing deadline fails the test rather than hanging it.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(4 * time.Second):
			return errors.New("stalled write was never cancelled")
		}
	}
	if m.upsertErr != nil {
		return m.upsertErr
	}
	now := pgtype.Timestamptz{Time: time.Now(), Valid: true}
	row, ok := m.rows[a.Subject]
	if !ok {
		row = sqlc.User{Subject: a.Subject, FirstSeen: now}
	}
	row.Name, row.Email, row.Picture, row.LastSeen = a.Name, a.Email, a.Picture, now
	m.rows[a.Subject] = row
	return nil
}

func (m *memUsers) GetUsersBySubject(_ context.Context, subjects []string) ([]sqlc.User, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return nil, m.err
	}
	var out []sqlc.User
	for _, s := range subjects {
		if r, ok := m.rows[s]; ok {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memUsers) ListProjects(context.Context) ([]sqlc.Project, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.listErr != nil {
		return nil, m.listErr
	}
	return m.projects, nil
}

// The cast. Subjects look like Google's (digits); a token's created_by is
// token:<name>.
const (
	usrAdmin       = "500000000000000000001" // Admin, global
	usrOrgAdminA   = "500000000000000000002" // Organization Admin in A
	usrOrgAdminB   = "500000000000000000003" // Organization Admin in B
	usrOrgMgrA     = "500000000000000000004" // Organization Manager in A
	usrContribA    = "500000000000000000005" // Contributor in project PA (org A)
	usrContribB    = "500000000000000000006" // Contributor in project PB (org B)
	usrGlobalMgr   = "500000000000000000007" // a stray global Manager binding: grants nothing (IMM-2254)
	usrOrgAdminAll = "500000000000000000008" // a stray global Organization Admin binding: grants nothing (IMM-2254)
	usrNeverSigned = "500000000000000000009" // Contributor in PA, never signed in
	usrGone        = "500000000000000000010" // Contributor in a project since deleted
	usrToken       = "token:ci-agent"

	usrOrgA = "a5000000-0000-4000-8000-0000000000a1"
	usrOrgB = "a5000000-0000-4000-8000-0000000000b1"
	usrPA   = "b5000000-0000-4000-8000-0000000000a2"
	usrPB   = "b5000000-0000-4000-8000-0000000000b2"
	usrPDel = "b5000000-0000-4000-8000-0000000000d0"
)

// usrEmail is the made-up address of a cast member.
func usrEmail(sub string) string { return "u" + sub[len(sub)-2:] + "@example.com" }

// usrSigned is every cast member with a directory row.
var usrSigned = []string{usrAdmin, usrOrgAdminA, usrOrgAdminB, usrOrgMgrA, usrContribA, usrContribB, usrGlobalMgr, usrOrgAdminAll, usrGone}

type usersRig struct {
	h      http.Handler
	store  *memUsers
	tokens *memTokens
	e      *db.Enforcer
}

func newUsersRig(t *testing.T) *usersRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	a, b := db.OrganizationDomain(mustUUID(t, usrOrgA)), db.OrganizationDomain(mustUUID(t, usrOrgB))
	for _, g := range [][3]string{
		{usrAdmin, db.AdminRole, db.Global},
		{usrOrgAdminA, db.OrganizationAdminRole, a},
		{usrOrgAdminB, db.OrganizationAdminRole, b},
		{usrOrgMgrA, db.OrganizationManagerRole, a},
		{usrContribA, "Contributor", usrPA},
		{usrContribB, "Contributor", usrPB},
		{usrGlobalMgr, "Manager", db.Global},
		{usrOrgAdminAll, db.OrganizationAdminRole, db.Global},
		{usrNeverSigned, "Contributor", usrPA},
		{usrGone, "Contributor", usrPDel},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	store := newMemUsers()
	store.projects = []sqlc.Project{
		{ID: mustUUID(t, usrPA), OrganizationID: mustUUID(t, usrOrgA), Slug: "web"},
		{ID: mustUUID(t, usrPB), OrganizationID: mustUUID(t, usrOrgB), Slug: "web"},
	}
	for _, sub := range usrSigned {
		store.rows[sub] = sqlc.User{Subject: sub, Name: "Name " + sub[len(sub)-2:], Email: usrEmail(sub)}
	}
	sessions := newMemStore()
	for _, sub := range append(slices.Clone(usrSigned), usrNeverSigned) {
		sessions.data[sessionFor(sub)] = map[string]string{sessionSub: sub, sessionName: "n", sessionEmail: usrEmail(sub), sessionAvatar: ""}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	rig := &usersRig{store: store, tokens: newMemTokens(), e: e}
	r := NewRouter("t", "0").WithAuth(sessions, authz).WithTokens(rig.tokens, roleTable{})
	if err := Register(r, op(http.MethodGet, UsersPath, Authenticated), NewUserAPI(store, authz, authz, zap.NewNop()).List); err != nil {
		t.Fatal(err)
	}
	rig.h = mustBuild(t, r, zap.NewNop())
	return rig
}

func usersPath(subjects ...string) string {
	return UsersPath + "?" + url.Values{"subject": {strings.Join(subjects, ",")}}.Encode()
}

func (rig *usersRig) get(t *testing.T, as string, subjects ...string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, usersPath(subjects...), nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(as)})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func decodeUsers(t *testing.T, rec *httptest.ResponseRecorder) []User {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /users = %d %s", rec.Code, rec.Body)
	}
	var body struct {
		Users []User `json:"users"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Users
}

// everyone is every subject a page could ask about: the cast, one never
// signed in, and a token.
var everyone = append(append(slices.Clone(usrSigned), usrNeverSigned), usrToken)

// TestUsersEmailVisibility is the owner's rule, caller by caller: whose
// emails each one gets when asking about everyone. Everyone gets every
// signed-in name.
func TestUsersEmailVisibility(t *testing.T) {
	t.Parallel()
	rig := newUsersRig(t)
	for caller, want := range map[string][]string{
		usrAdmin:     usrSigned,
		usrOrgAdminA: {usrOrgAdminA, usrOrgMgrA, usrContribA},
		usrOrgAdminB: {usrOrgAdminB, usrContribB},
		// An Organization Admin bound globally is a stray binding, ignored
		// since IMM-2254: it sees its own email only.
		usrOrgAdminAll: {usrOrgAdminAll},
		// Not admins: their own only.
		usrOrgMgrA:   {usrOrgMgrA},
		usrContribA:  {usrContribA},
		usrContribB:  {usrContribB},
		usrGlobalMgr: {usrGlobalMgr},
	} {
		users := decodeUsers(t, rig.get(t, caller, everyone...))
		var subs, withEmail []string
		for _, u := range users {
			subs = append(subs, u.Subject)
			if u.Name != "Name "+u.Subject[len(u.Subject)-2:] {
				t.Errorf("as %s: %s named %q", caller, u.Subject, u.Name)
			}
			if u.Email != "" {
				if u.Email != usrEmail(u.Subject) {
					t.Errorf("as %s: %s email %q", caller, u.Subject, u.Email)
				}
				withEmail = append(withEmail, u.Subject)
			}
		}
		// Every signed-in subject, in the order asked; never the token or
		// the one who never signed in.
		if !slices.Equal(subs, usrSigned) {
			t.Errorf("as %s: subjects %v, want %v", caller, subs, usrSigned)
		}
		sort.Strings(withEmail)
		w := slices.Clone(want)
		sort.Strings(w)
		if !slices.Equal(withEmail, w) {
			t.Errorf("as %s: emails for %v, want %v", caller, withEmail, w)
		}
	}
}

// TestUsersNeverLeakAnEmailToANonAdmin is the negative test: for each
// caller who is not an admin, the raw answer about everyone holds no
// address but the caller's own, under any field name. It searches the body
// text rather than the decoded field, so a leak through a field the test
// does not know about is caught too.
func TestUsersNeverLeakAnEmailToANonAdmin(t *testing.T) {
	t.Parallel()
	rig := newUsersRig(t)
	for _, caller := range []string{usrOrgMgrA, usrContribA, usrContribB, usrGlobalMgr} {
		body := rig.get(t, caller, everyone...).Body.String()
		if n := strings.Count(body, "@example.com"); n != 1 {
			t.Errorf("as %s: %d addresses in %s, want only the caller's own", caller, n, body)
		}
		if !strings.Contains(body, usrEmail(caller)) {
			t.Errorf("as %s: own address missing: %s", caller, body)
		}
	}
	// An Organization Admin of A asking only about B's people: none.
	body := rig.get(t, usrOrgAdminA, usrOrgAdminB, usrContribB, usrAdmin, usrGlobalMgr).Body.String()
	if strings.Contains(body, "@example.com") {
		t.Errorf("Organization Admin of A got an address outside A: %s", body)
	}
}

// TestUsersTokenSubjectsStayRaw: a token:<name> is never looked up, even
// when a directory row somehow carried that subject (the table's CHECK
// refuses one), and a project token cannot call the route at all.
func TestUsersTokenSubjectsStayRaw(t *testing.T) {
	t.Parallel()
	rig := newUsersRig(t)
	rig.store.rows[usrToken] = sqlc.User{Subject: usrToken, Name: "Not a person", Email: "token@example.com"}
	if users := decodeUsers(t, rig.get(t, usrAdmin, usrToken)); len(users) != 0 {
		t.Errorf("token subject resolved: %+v", users)
	}
	secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, mustUUID(t, usrPA), "ci-agent", "", usrAdmin, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, usersPath(usrAdmin), nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "@") {
		t.Errorf("token GET /users = %d %s, want 403 with no address", rec.Code, rec.Body)
	}
	// No credentials: 401.
	rec = httptest.NewRecorder()
	rig.h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, usersPath(usrAdmin), nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous GET /users = %d, want 401", rec.Code)
	}
}

// TestUsersRequestShape: duplicates answered once in the order first asked,
// blanks ignored, nothing asked is an empty list, and more than 200
// subjects is 422.
func TestUsersRequestShape(t *testing.T) {
	t.Parallel()
	rig := newUsersRig(t)
	users := decodeUsers(t, rig.get(t, usrContribA, usrContribB, usrContribA, " ", usrContribB, usrAdmin, usrContribA))
	var subs []string
	for _, u := range users {
		subs = append(subs, u.Subject)
	}
	if !slices.Equal(subs, []string{usrContribB, usrContribA, usrAdmin}) {
		t.Errorf("subjects %v", subs)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, UsersPath, nil)
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(usrContribA)})
	rig.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"users":[]`) {
		t.Errorf("no subjects = %d %s, want 200 and an empty list", rec.Code, rec.Body)
	}
	many := make([]string, MaxUserLookup+1)
	for i := range many {
		many[i] = "6" + strings.Repeat("0", 10) + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	if rec := rig.get(t, usrAdmin, many...); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("%d subjects = %d, want 422", len(many), rec.Code)
	}
	if rec := rig.get(t, usrAdmin, many[:MaxUserLookup]...); rec.Code != http.StatusOK {
		t.Errorf("%d subjects = %d %s, want 200", MaxUserLookup, rec.Code, rec.Body)
	}
	// A subject is bounded as a binding's is.
	longest := strings.Repeat("7", MaxSubjectLength)
	if rec := rig.get(t, usrAdmin, longest); rec.Code != http.StatusOK {
		t.Errorf("a %d-character subject = %d %s, want 200", MaxSubjectLength, rec.Code, rec.Body)
	}
	if rec := rig.get(t, usrAdmin, usrContribA, longest+"7"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a %d-character subject = %d, want 422", MaxSubjectLength+1, rec.Code)
	}
	// Counted in characters, as a binding's maxLength is, not bytes: a
	// subject a binding accepts must not fail the whole lookup.
	wide := strings.Repeat("\u00e9", MaxSubjectLength)
	if rec := rig.get(t, usrAdmin, usrContribA, wide); rec.Code != http.StatusOK {
		t.Errorf("a %d-rune multibyte subject = %d %s, want 200", MaxSubjectLength, rec.Code, rec.Body)
	}
	if rec := rig.get(t, usrAdmin, wide+"\u00e9"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a %d-rune multibyte subject = %d, want 422", MaxSubjectLength+1, rec.Code)
	}
}

// TestUsersFailClosed: a failure to read what an email check needs hides
// the email rather than showing it; a failure to read the directory is 500.
func TestUsersFailClosed(t *testing.T) {
	t.Parallel()
	rig := newUsersRig(t)
	rig.store.listErr = errors.New("db down")
	// The Organization Admin of A sees A's project people through the
	// project list, so without it only the org-bound ones.
	got := map[string]string{}
	for _, u := range decodeUsers(t, rig.get(t, usrOrgAdminA, usrContribA, usrOrgMgrA)) {
		got[u.Subject] = u.Email
	}
	if got[usrContribA] != "" || got[usrOrgMgrA] == "" {
		t.Errorf("with the project list failing: %v, want no email for the project-bound one only", got)
	}
	rig.store.listErr = nil

	// The role bindings unreadable: no email but the caller's own, even to
	// an Organization Admin asking about their own organization's people.
	api := NewUserAPI(rig.store, CasbinAuthorizer{Enforcer: rig.e, Personal: db.NoPersonalDomains{}}, failingRoles{}, zap.NewNop())
	ctx := noteRequestSession(context.Background(), &Session{UserID: usrOrgAdminA})
	out, err := api.List(ctx, &ListUsersInput{Subject: []string{usrOrgAdminA, usrOrgMgrA, usrContribA}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range out.Body.Users {
		if (u.Email != "") != (u.Subject == usrOrgAdminA) {
			t.Errorf("with the bindings failing: %s email %q", u.Subject, u.Email)
		}
	}

	rig.store.err = errors.New("db down")
	if rec := rig.get(t, usrAdmin, usrContribA); rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "@") {
		t.Errorf("directory failing = %d %s, want 500 with no address", rec.Code, rec.Body)
	}
}

// failingRoles is a RoleReader that cannot read.
type failingRoles struct{}

func (failingRoles) RoleBindingsOf(string) ([]db.Binding, error) {
	return nil, errors.New("casbin down")
}

// TestUsersBindingInADeletedProject: a binding in a project that no longer
// exists puts its holder in no organization.
func TestUsersBindingInADeletedProject(t *testing.T) {
	t.Parallel()
	rig := newUsersRig(t)
	for _, caller := range []string{usrOrgAdminA, usrOrgAdminAll} {
		for _, u := range decodeUsers(t, rig.get(t, caller, usrGone)) {
			if u.Email != "" {
				t.Errorf("as %s: email for a deleted project's member", caller)
			}
		}
	}
}

// TestSignInRecordsTheUser: a sign-in upserts the directory row from the
// ID token's claims, and the next replaces them, an unverified email
// clearing the stored one. A refused sign-in records nothing, and a
// directory failure does not stop the sign-in.
func TestSignInRecordsTheUser(t *testing.T) {
	t.Parallel()
	rig := newSignInRig(t)
	callback, stateCookie := rig.start(t)
	if rec := rig.do(http.MethodGet, callback, stateCookie); rec.Code != http.StatusFound {
		t.Fatalf("callback = %d %s", rec.Code, rec.Body)
	}
	row, ok := rig.users.rows[fakeSub]
	if !ok {
		t.Fatal("sign-in recorded no user")
	}
	if row.Name != "Robin Vale" || row.Email != "robin@example.com" || row.Picture != "https://example.com/robin.png" {
		t.Errorf("recorded %+v, want the ID token's claims", row)
	}
	first := row.FirstSeen

	rig.override("name", "Ada Example")
	rig.override("email_verified", false)
	rig.override("picture", "https://example.com/ada.png")
	callback, stateCookie = rig.start(t)
	rig.do(http.MethodGet, callback, stateCookie)
	row = rig.users.rows[fakeSub]
	if row.Name != "Ada Example" || row.Email != "" || row.Picture != "https://example.com/ada.png" || row.FirstSeen != first {
		t.Errorf("second sign-in recorded %+v, want the new claims, no unverified email, first_seen kept", row)
	}

	// A name is cut at MaxNameLength runes, not bytes.
	rig.override("name", strings.Repeat("é", MaxNameLength+5))
	callback, stateCookie = rig.start(t)
	rig.do(http.MethodGet, callback, stateCookie)
	if got := rig.users.rows[fakeSub].Name; got != strings.Repeat("é", MaxNameLength) {
		t.Errorf("a long name was recorded as %d runes, want %d", utf8.RuneCountInString(got), MaxNameLength)
	}
	rig.override("name", strings.Repeat("e", MaxNameLength))
	callback, stateCookie = rig.start(t)
	rig.do(http.MethodGet, callback, stateCookie)
	if got := rig.users.rows[fakeSub].Name; len(got) != MaxNameLength {
		t.Errorf("a %d-rune name was recorded as %d", MaxNameLength, len(got))
	}
	if d := rig.users.deadline; d <= 0 || d > recordTimeout {
		t.Errorf("the directory write had %v left, want a deadline within %v", d, recordTimeout)
	}

	// A stalled database holds sign-in for recordTimeout at most.
	rig.users.stall = true
	callback, stateCookie = rig.start(t)
	began := time.Now()
	if rec := rig.do(http.MethodGet, callback, stateCookie); rec.Code != http.StatusFound || cookieNamed(rec, SessionCookie) == nil {
		t.Errorf("sign-in with the directory stalled = %d, want it to succeed", rec.Code)
	}
	if took := time.Since(began); took > recordTimeout+time.Second {
		t.Errorf("a stalled directory held sign-in for %v", took)
	}
	rig.users.stall = false

	rig.users.upsertErr = errors.New("db down")
	callback, stateCookie = rig.start(t)
	if rec := rig.do(http.MethodGet, callback, stateCookie); rec.Code != http.StatusFound || cookieNamed(rec, SessionCookie) == nil {
		t.Errorf("sign-in with the directory down = %d, want it to succeed", rec.Code)
	}
	if !strings.Contains(rig.logs.String(), "record user in the directory") {
		t.Error("the directory failure was not logged")
	}

	refused := newSignInRigWith(t, &bindings{bound: map[string]bool{}})
	callback, stateCookie = refused.start(t)
	refused.do(http.MethodGet, callback, stateCookie)
	if refused.users.upserts != 0 {
		t.Errorf("a refused sign-in recorded %d users", refused.users.upserts)
	}
}
