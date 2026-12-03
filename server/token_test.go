package server

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// memTokens is an in-memory TokenStore, keyed by the secret's SHA-256 as
// project_tokens is. It also takes db.MintProjectToken's writes, so the
// tests mint tokens the way the IMM-2150 API will. fail makes lookups fail.
type memTokens struct {
	mu      sync.Mutex
	rows    map[string]sqlc.ProjectToken
	touches int
	lookups int
	fail    bool
}

func newMemTokens() *memTokens { return &memTokens{rows: map[string]sqlc.ProjectToken{}} }

func (m *memTokens) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	row := sqlc.ProjectToken{
		ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID, Name: a.Name, SecretSha256: a.SecretSha256, Role: a.Role,
		CreatedBy: a.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, ExpiresAt: a.ExpiresAt, Permissions: a.Permissions,
	}
	m.rows[hex.EncodeToString(a.SecretSha256)] = row
	return row, nil
}

func (m *memTokens) GetProjectTokenBySecret(_ context.Context, sum []byte) (sqlc.ProjectToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lookups++
	if m.fail {
		return sqlc.ProjectToken{}, errStoreDown
	}
	row, ok := m.rows[hex.EncodeToString(sum)]
	if !ok {
		return sqlc.ProjectToken{}, pgx.ErrNoRows
	}
	return row, nil
}

// TouchProjectToken records the use unconditionally: the once-a-minute
// rule under test is the middleware's, which decides whether to call it.
func (m *memTokens) TouchProjectToken(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, row := range m.rows {
		if row.ID == id {
			row.LastUsedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			m.rows[k] = row
			m.touches++
			return 1, nil
		}
	}
	return 0, nil
}

// edit changes the stored row of secret.
func (m *memTokens) edit(secret string, fn func(*sqlc.ProjectToken)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := hex.EncodeToString(db.HashProjectToken(secret))
	row := m.rows[k]
	fn(&row)
	m.rows[k] = row
}

func (m *memTokens) lookupCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lookups
}

func (m *memTokens) touchCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.touches
}

// everything is every stored row, for the plaintext check.
func (m *memTokens) everything() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return fmt.Sprintf("%+v", m.rows)
}

// roleTable is the RoleAuthorizer over the real role table (db/rbac.go),
// as the enforcer's p rules hold it.
type roleTable struct{}

func (roleTable) AuthorizeRole(role, object, action string) (bool, error) {
	perms, ok := db.RolePermissions()[role]
	if !ok {
		return false, fmt.Errorf("%q is not a role", role)
	}
	for _, p := range perms {
		if p == object+": "+action {
			return true, nil
		}
	}
	return false, nil
}

// mint mints a token for project through db.MintProjectToken, with the
// default role (Agent Client).
func (rig *convAPIRig) mint(t *testing.T, project, name string) string {
	t.Helper()
	return rig.mintRole(t, project, name, "")
}

// mintRole mints a token holding role.
func (rig *convAPIRig) mintRole(t *testing.T, project, name, role string) string {
	t.Helper()
	var id pgtype.UUID
	if err := id.Scan(project); err != nil {
		t.Fatal(err)
	}
	secret, _, err := db.MintProjectToken(context.Background(), rig.tokens, id, name, role, testSub, time.Time{}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

// doBearer sends a request with the given Authorization header value and,
// when cookie is set, the test session's cookie too.
func (rig *convAPIRig) doBearer(t *testing.T, auth string, cookie bool, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", auth)
	if cookie {
		req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
	}
	rig.h.ServeHTTP(rec, req)
	rig.bodiesMu.Lock()
	rig.bodies = append(rig.bodies, rec.Body.String())
	rig.bodiesMu.Unlock()
	return rec
}

// assertNoPlaintext fails if secret was served, stored or logged.
func (rig *convAPIRig) assertNoPlaintext(t *testing.T, secret string) {
	t.Helper()
	rig.bodiesMu.Lock()
	all := strings.Join(rig.bodies, "\n")
	rig.bodiesMu.Unlock()
	for what, s := range map[string]string{"served": all, "stored": rig.tokens.everything() + rig.db.everything(), "logged": rig.logs.String()} {
		if strings.Contains(s, secret) || strings.Contains(s, strings.TrimPrefix(secret, db.ProjectTokenPrefix)) {
			t.Errorf("the token secret was %s", what)
		}
	}
}

// TestProjectTokenCreatesAndReadsSession: a token for the rig's
// project starts a session there (201, created_by token:<name>), reads
// it, lists it, sends a follow-up and pages its events, and both messages
// record the token as their sender. Its secret is never served, stored or
// logged, and the access and rbac lines name the token by id.
func TestProjectTokenCreatesAndReadsSession(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	secret := rig.mint(t, rig.project, "acme-app")
	auth := "Bearer " + secret
	const actor = "token:acme-app"

	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hello"))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with token = %d: %s", rec.Code, rec.Body)
	}
	var created ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &created.Body); err != nil {
		t.Fatal(err)
	}
	c := created.Body.Conversation
	if c.CreatedBy != actor || c.ProjectID != rig.project {
		t.Errorf("created = %+v, want created_by %q in %s", c, actor, rig.project)
	}
	rig.waitTurns(t, c.ID, 1)

	rec = rig.doBearer(t, auth, false, http.MethodGet, convPath(ConversationPath, rig.project, c.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get with token = %d: %s", rec.Code, rec.Body)
	}
	rec = rig.doBearer(t, auth, false, http.MethodGet, convPath(ConversationsPath, rig.project, ""), "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), c.ID) {
		t.Fatalf("list with token = %d: %s", rec.Code, rec.Body)
	}
	b, _ := json.Marshal(map[string]string{"message": "again"})
	rec = rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationMessagesPath, rig.project, c.ID), string(b))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send with token = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if sent.Body.Message.CreatedBy != actor {
		t.Errorf("sent message created_by = %q, want %q", sent.Body.Message.CreatedBy, actor)
	}
	rec = rig.doBearer(t, auth, false, http.MethodGet, convPath(ConversationEventsPath, rig.project, c.ID), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("events with token = %d: %s", rec.Code, rec.Body)
	}

	out := rig.waitTurns(t, c.ID, 2)
	if len(out.Body.Messages) != 2 {
		t.Fatalf("messages = %+v", out.Body.Messages)
	}
	for _, m := range out.Body.Messages {
		if m.CreatedBy != actor {
			t.Errorf("message %d created_by = %q, want %q", m.N, m.CreatedBy, actor)
		}
	}
	// Stored, not only live: the rows the runner wrote carry the sender.
	waitUntil(t, "both messages stored with their sender", func() bool {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		var id pgtype.UUID
		_ = id.Scan(c.ID)
		ms := rig.db.messages[id]
		return len(ms) == 2 && ms[0].CreatedBy == actor && ms[1].CreatedBy == actor
	})

	logs := rig.logs.String()
	var tokenID string
	rig.tokens.mu.Lock()
	for _, row := range rig.tokens.rows {
		tokenID = uuidString(row.ID)
	}
	rig.tokens.mu.Unlock()
	if !strings.Contains(logs, `"user_sub":"token:`+tokenID+`"`) || !strings.Contains(logs, `"subject":"token:`+tokenID+`"`) {
		t.Errorf("no access or rbac line names the token by id %s", tokenID)
	}
	rig.assertNoPlaintext(t, secret)
}

// TestUserMessagesRecordTheUser: a signed-in user's session and both
// its messages record the user's OIDC subject, so the token path did not
// change the cookie path's created_by.
func TestUserMessagesRecordTheUser(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	if rec := rig.send(t, c.ID, "again"); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	out := rig.waitTurns(t, c.ID, 2)
	if c.CreatedBy != testSub || len(out.Body.Messages) != 2 {
		t.Fatalf("session %+v, messages %+v", c, out.Body.Messages)
	}
	for _, m := range out.Body.Messages {
		if m.CreatedBy != testSub {
			t.Errorf("message %d created_by = %q, want %q", m.N, m.CreatedBy, testSub)
		}
	}
}

// TestProjectTokenRefusedOutsideItsProject: the same valid token is
// refused with 403 on every session route of another project (where
// its role would grant the permission, so only the project check refuses),
// on its own project's non-session route (where only the role refuses),
// on a global admin route and on /api/v1/me. Each refusal is an rbac deny.
func TestProjectTokenRefusedOutsideItsProject(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	// The user's grants in the other project too, so a 403 there is the
	// token's own refusal and not the fake authorizer's.
	all := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead)
	for k, v := range grantsIn(rig.other, convCreate, convRead, msgCreate, msgRead) {
		all[k] = v
	}
	rig.authz.set(all)
	// A session in the other project, started by the user.
	other := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.other, ""), createBody(rig.provider, "claude-test", "hi"))
	if other.Code != http.StatusCreated {
		t.Fatalf("user create in other project = %d: %s", other.Code, other.Body)
	}
	var oc ConversationCreatedOutput
	if err := json.Unmarshal(other.Body.Bytes(), &oc.Body); err != nil {
		t.Fatal(err)
	}
	cid := oc.Body.Conversation.ID
	msg, _ := json.Marshal(map[string]string{"message": "x"})

	cases := []struct {
		name, method, path, body string
	}{
		{"create in another project", http.MethodPost, convPath(ConversationsPath, rig.other, ""), createBody(rig.provider, "claude-test", "hi")},
		{"list in another project", http.MethodGet, convPath(ConversationsPath, rig.other, ""), ""},
		{"get in another project", http.MethodGet, convPath(ConversationPath, rig.other, cid), ""},
		{"send in another project", http.MethodPost, convPath(ConversationMessagesPath, rig.other, cid), string(msg)},
		{"events in another project", http.MethodGet, convPath(ConversationEventsPath, rig.other, cid), ""},
		{"stop in another project", http.MethodPost, convPath(ConversationStopPath, rig.other, cid), ""},
		{"resume in another project", http.MethodPost, convPath(ConversationResumePath, rig.other, cid), ""},
		{"its own project's settings", http.MethodGet, convPath(ProjectPath, rig.project, ""), ""},
		{"providers (global admin)", http.MethodGet, ProvidersPath, ""},
		{"me (authenticated)", http.MethodGet, MePath, ""},
		{"a path that names no project", http.MethodGet, convPath(ConversationsPath, "global", ""), ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := rig.doBearer(t, auth, false, tc.method, tc.path, tc.body)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s with token = %d, want 403: %s", tc.method, tc.path, rec.Code, rec.Body)
			}
		})
	}
	// The user's cookie still reaches the other project's sessions and
	// /api/v1/me, so the 403s above are the token's and not the routes'.
	if rec := rig.do(t, http.MethodGet, convPath(ConversationsPath, rig.other, ""), ""); rec.Code != http.StatusOK {
		t.Errorf("user GET other project's sessions = %d, want 200", rec.Code)
	}
	if rec := rig.do(t, http.MethodGet, MePath, ""); rec.Code != http.StatusOK {
		t.Errorf("user GET me = %d, want 200", rec.Code)
	}
}

// TestProjectTokenUnusable: revoked, expired, unknown and malformed tokens,
// another scheme and two Authorization headers all answer 401 on a
// session route, and the session cookie sent alongside does not rescue
// them: a request with an Authorization header is never resolved by its
// cookie. A token expiring in the future still works.
func TestProjectTokenUnusable(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	list := convPath(ConversationsPath, rig.project, "")

	revoked := rig.mint(t, rig.project, "revoked")
	rig.tokens.edit(revoked, func(r *sqlc.ProjectToken) {
		r.RevokedAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Second), Valid: true}
	})
	expired := rig.mint(t, rig.project, "expired")
	rig.tokens.edit(expired, func(r *sqlc.ProjectToken) {
		r.ExpiresAt = pgtype.Timestamptz{Time: time.Now().Add(-time.Second), Valid: true}
	})
	live := rig.mint(t, rig.project, "live")
	rig.tokens.edit(live, func(r *sqlc.ProjectToken) {
		r.ExpiresAt = pgtype.Timestamptz{Time: time.Now().Add(time.Hour), Valid: true}
	})
	unknown, err := db.NewProjectTokenSecret()
	if err != nil {
		t.Fatal(err)
	}

	// looked says whether the token is well formed, so the store is asked;
	// anything else is refused without a lookup.
	cases := []struct {
		name, auth string
		looked     bool
	}{
		{"revoked", "Bearer " + revoked, true},
		{"expired", "Bearer " + expired, true},
		{"unknown", "Bearer " + unknown, true},
		{"malformed", "Bearer hgo_short", false},
		{"no prefix", "Bearer " + strings.TrimPrefix(live, db.ProjectTokenPrefix), false},
		{"another scheme", "Basic " + live, false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		for _, cookie := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s cookie=%v", tc.name, cookie), func(t *testing.T) {
				before := rig.tokens.lookupCount()
				rec := rig.doBearer(t, tc.auth, cookie, http.MethodGet, list, "")
				if rec.Code != http.StatusUnauthorized {
					t.Errorf("GET with %s token (cookie %v) = %d, want 401: %s", tc.name, cookie, rec.Code, rec.Body)
				}
				if looked := rig.tokens.lookupCount() > before; looked != tc.looked {
					t.Errorf("%s token: store asked %v, want %v", tc.name, looked, tc.looked)
				}
			})
		}
	}
	t.Run("two headers", func(t *testing.T) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, list, nil)
		req.Header.Add("Authorization", "Bearer "+live)
		req.Header.Add("Authorization", "Bearer "+live)
		rig.h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("two Authorization headers = %d, want 401", rec.Code)
		}
	})
	if rec := rig.doBearer(t, "bearer "+live, false, http.MethodGet, list, ""); rec.Code != http.StatusOK {
		t.Errorf("live token, lowercase scheme = %d, want 200: %s", rec.Code, rec.Body)
	}
	for _, s := range []string{revoked, expired, live, unknown} {
		rig.assertNoPlaintext(t, s)
	}
}

// TestProjectTokenResumeRecordsToken: a wide token's message to a user's
// idle session no longer in flight resumes it, and the resuming
// message records the token as its sender, live and stored.
func TestProjectTokenResumeRecordsToken(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mintRole(t, rig.project, "acme-app", db.ProjectAgentClientRole)
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	rig.endIdle(t, c.ID, 0)

	b, _ := json.Marshal(map[string]string{"message": "resume"})
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationMessagesPath, rig.project, c.ID), string(b))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("resume with token = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if sent.Body.Message.CreatedBy != "token:acme-app" {
		t.Errorf("resuming message created_by = %q", sent.Body.Message.CreatedBy)
	}
	out := rig.waitTurns(t, c.ID, 2)
	if len(out.Body.Messages) != 2 || out.Body.Messages[0].CreatedBy != testSub || out.Body.Messages[1].CreatedBy != "token:acme-app" {
		t.Errorf("messages after the resume = %+v", out.Body.Messages)
	}
	rig.endIdle(t, c.ID, 1)
	// Ended, so these are the stored rows.
	out = rig.get(t, c.ID)
	if out.Body.View != nil || len(out.Body.Messages) != 2 || out.Body.Messages[1].CreatedBy != "token:acme-app" {
		t.Errorf("stored messages = %+v (view %v)", out.Body.Messages, out.Body.View)
	}
}

// TestProjectTokenStoreDown: a failing token store is 503, not 401, so an
// outage never reads as a revoked token.
func TestProjectTokenStoreDown(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	rig.tokens.mu.Lock()
	rig.tokens.fail = true
	rig.tokens.mu.Unlock()
	if rec := rig.doBearer(t, auth, false, http.MethodGet, convPath(ConversationsPath, rig.project, ""), ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("store down = %d, want 503", rec.Code)
	}
}

// TestBearerWinsOverACookie (IMM-2286): core's session middleware runs before
// the bearer middleware and has no bearer skip, so a request carrying both
// has its cookie resolved first. The guard must still treat the token as the
// only principal: a cookie user who holds more than the token (here, the
// other project, /api/v1/me) gains nothing from the cookie, and a session
// store outage, which core records for the cookie it read, is not the
// bearer request's outage.
func TestBearerWinsOverACookie(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	auth := "Bearer " + rig.mint(t, rig.project, "acme-app")
	all := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead)
	for k, v := range grantsIn(rig.other, convCreate, convRead, msgCreate, msgRead) {
		all[k] = v
	}
	rig.authz.set(all)
	other := convPath(ConversationsPath, rig.other, "")
	own := convPath(ConversationsPath, rig.project, "")

	// The cookie alone reaches the other project and /api/v1/me.
	for _, path := range []string{other, MePath} {
		if rec := rig.do(t, http.MethodGet, path, ""); rec.Code != http.StatusOK {
			t.Fatalf("cookie user GET %s = %d, want 200: %s", path, rec.Code, rec.Body)
		}
	}
	// With a token as well the token is the principal: its own project
	// only, and no /api/v1/me.
	for _, path := range []string{other, MePath} {
		if rec := rig.doBearer(t, auth, true, http.MethodGet, path, ""); rec.Code != http.StatusForbidden {
			t.Errorf("token + cookie GET %s = %d, want 403: %s", path, rec.Code, rec.Body)
		}
	}
	if rec := rig.doBearer(t, auth, true, http.MethodGet, own, ""); rec.Code != http.StatusOK {
		t.Errorf("token + cookie GET its own project = %d, want 200: %s", rec.Code, rec.Body)
	}
	// A refused token is 401 whatever the cookie holds.
	if rec := rig.doBearer(t, "Bearer hgo_notatoken", true, http.MethodGet, own, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("bad token + good cookie = %d, want 401", rec.Code)
	}
	// The session store down: the token still works (its cookie is not what
	// it is authenticated by), the cookie alone is 503.
	rig.sessions.mu.Lock()
	rig.sessions.fail = true
	rig.sessions.mu.Unlock()
	if rec := rig.doBearer(t, auth, true, http.MethodGet, own, ""); rec.Code != http.StatusOK {
		t.Errorf("token + cookie with the session store down = %d, want 200: %s", rec.Code, rec.Body)
	}
	if rec := rig.do(t, http.MethodGet, own, ""); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("cookie alone with the session store down = %d, want 503", rec.Code)
	}
}

// TestProjectTokenLastUsedOncePerMinute: the first use records
// last_used_at, a second within the minute does not, and a use once the
// recorded one is a minute old records it again.
func TestProjectTokenLastUsedOncePerMinute(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	secret := rig.mint(t, rig.project, "acme-app")
	list := convPath(ConversationsPath, rig.project, "")
	use := func() {
		t.Helper()
		if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, list, ""); rec.Code != http.StatusOK {
			t.Fatalf("use = %d: %s", rec.Code, rec.Body)
		}
	}
	use()
	if n := rig.tokens.touchCount(); n != 1 {
		t.Fatalf("after first use, touches = %d, want 1", n)
	}
	use()
	if n := rig.tokens.touchCount(); n != 1 {
		t.Fatalf("after a second use within the minute, touches = %d, want 1", n)
	}
	rig.tokens.edit(secret, func(r *sqlc.ProjectToken) {
		r.LastUsedAt = pgtype.Timestamptz{Time: time.Now().Add(-projectTokenTouchEvery - time.Second), Valid: true}
	})
	use()
	if n := rig.tokens.touchCount(); n != 2 {
		t.Fatalf("after a use a minute later, touches = %d, want 2", n)
	}
}

// TestRouterTokensNeedRoles: a token store with no role authorizer is
// refused at startup (Router.Validate), rather than serving tokens nobody
// can check.
func TestRouterTokensNeedRoles(t *testing.T) {
	t.Parallel()
	r := NewRouter("t", "0").WithAuth(newMemStore(), allowAll{}).WithTokens(newMemTokens(), nil)
	if err := r.Validate(); !errors.Is(err, ErrNoAuth) {
		t.Fatalf("Validate with tokens and no roles = %v, want ErrNoAuth", err)
	}
	if err := r.WithTokens(newMemTokens(), roleTable{}).Validate(); err != nil {
		t.Fatalf("Validate with tokens and roles = %v", err)
	}
	if err := NewRouter("t", "0").WithAuth(newMemStore(), nil).Validate(); err != nil {
		t.Fatalf("Validate with no tokens = %v", err)
	}
}

// tokenCreate starts a session in the rig's project as auth and
// returns it once its first turn has completed.
func (rig *convAPIRig) tokenCreate(t *testing.T, auth, message string) Conversation {
	t.Helper()
	rec := rig.doBearer(t, auth, false, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", message))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	rig.waitTurns(t, out.Body.Conversation.ID, 1)
	return out.Body.Conversation
}

// listIDs lists the rig project's sessions as auth (a cookie request
// when auth is empty), with query appended.
func (rig *convAPIRig) listIDs(t *testing.T, auth, query string) []string {
	t.Helper()
	path := convPath(ConversationsPath, rig.project, "") + query
	var rec *httptest.ResponseRecorder
	if auth == "" {
		rec = rig.do(t, http.MethodGet, path, "")
	} else {
		rec = rig.doBearer(t, auth, false, http.MethodGet, path, "")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body)
	}
	var out ListConversationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, c := range out.Body.Sessions {
		ids = append(ids, c.ID)
	}
	return ids
}

// TestTokenScopeOwnAndProject: an Agent Client token (the default) reaches
// only the sessions it started. On its own one every session and
// message route succeeds; on a user's and on another Agent Client token's,
// in the same project, every one answers 404, as an unknown id does. Its
// list holds only its own, filtered before the page is cut: the first page
// of one is its session though two newer ones exist. A Project Agent
// Client token reaches all of them.
func TestTokenScopeOwnAndProject(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	narrow := "Bearer " + rig.mint(t, rig.project, "narrow")
	other := "Bearer " + rig.mint(t, rig.project, "other-client")
	wide := "Bearer " + rig.mintRole(t, rig.project, "wide", db.ProjectAgentClientRole)

	mine := rig.tokenCreate(t, narrow, "mine")
	theirs := rig.tokenCreate(t, other, "theirs")
	human := rig.create(t, "human")
	rig.waitTurns(t, human.ID, 1)
	if mine.CreatedBy != "token:narrow" || theirs.CreatedBy != "token:other-client" || human.CreatedBy != testSub {
		t.Fatalf("creators: %q %q %q", mine.CreatedBy, theirs.CreatedBy, human.CreatedBy)
	}

	msg, _ := json.Marshal(map[string]string{"message": "follow-up"})
	type route struct{ name, method, tmpl, body string }
	reads := []route{
		{"get", http.MethodGet, ConversationPath, ""},
		{"events", http.MethodGet, ConversationEventsPath, ""},
	}
	send := route{"send", http.MethodPost, ConversationMessagesPath, string(msg)}
	stop := route{"stop", http.MethodPost, ConversationStopPath, ""}
	call := func(auth string, r route, id string) *httptest.ResponseRecorder {
		return rig.doBearer(t, auth, false, r.method, convPath(r.tmpl, rig.project, id), r.body)
	}

	// Others' sessions: 404 on every route, for the narrow token.
	for _, c := range []Conversation{theirs, human} {
		for _, r := range append(append([]route{}, reads...), send, stop) {
			if rec := call(narrow, r, c.ID); rec.Code != http.StatusNotFound {
				t.Errorf("narrow %s on %s's session = %d, want 404: %s", r.name, c.CreatedBy, rec.Code, rec.Body)
			}
		}
	}
	// Its own: every route succeeds.
	for _, r := range reads {
		if rec := call(narrow, r, mine.ID); rec.Code != http.StatusOK {
			t.Errorf("narrow %s on its own = %d, want 200: %s", r.name, rec.Code, rec.Body)
		}
	}
	if rec := call(narrow, send, mine.ID); rec.Code != http.StatusAccepted {
		t.Fatalf("narrow send on its own = %d, want 202: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, mine.ID, 2)

	// Listing: only its own, and the filter comes before the page.
	if ids := rig.listIDs(t, narrow, ""); len(ids) != 1 || ids[0] != mine.ID {
		t.Errorf("narrow list = %v, want only %s", ids, mine.ID)
	}
	if ids := rig.listIDs(t, narrow, "?limit=1"); len(ids) != 1 || ids[0] != mine.ID {
		t.Errorf("narrow list limit=1 = %v, want %s", ids, mine.ID)
	}
	if ids := rig.listIDs(t, other, ""); len(ids) != 1 || ids[0] != theirs.ID {
		t.Errorf("other narrow list = %v, want only %s", ids, theirs.ID)
	}
	// A user sees all three, so the narrow lists above were filtered.
	if ids := rig.listIDs(t, "", ""); len(ids) != 3 {
		t.Errorf("user list = %v, want 3", ids)
	}

	// The wide token reaches every session.
	if ids := rig.listIDs(t, wide, ""); len(ids) != 3 {
		t.Errorf("wide list = %v, want 3", ids)
	}
	for _, c := range []Conversation{mine, theirs, human} {
		for _, r := range reads {
			if rec := call(wide, r, c.ID); rec.Code != http.StatusOK {
				t.Errorf("wide %s on %s's session = %d, want 200", r.name, c.CreatedBy, rec.Code)
			}
		}
	}
	if rec := call(wide, send, human.ID); rec.Code != http.StatusAccepted {
		t.Errorf("wide send on the user's = %d, want 202: %s", rec.Code, rec.Body)
	}
	rig.waitTurns(t, human.ID, 2)
	if rec := call(wide, stop, theirs.ID); rec.Code != http.StatusOK {
		t.Errorf("wide stop on another token's = %d, want 200: %s", rec.Code, rec.Body)
	}
	// Stop last for the narrow token, on its own.
	if rec := call(narrow, stop, mine.ID); rec.Code != http.StatusOK {
		t.Errorf("narrow stop on its own = %d, want 200: %s", rec.Code, rec.Body)
	}
	// Every refused id is still there for its owner, so the 404s were the
	// scope's and not a missing row.
	for _, c := range []Conversation{human} {
		if rec := rig.do(t, http.MethodGet, convPath(ConversationPath, rig.project, c.ID), ""); rec.Code != http.StatusOK {
			t.Errorf("user get of its own = %d", rec.Code)
		}
	}
	if rec := call(other, reads[0], theirs.ID); rec.Code != http.StatusOK {
		t.Errorf("other token get of its own = %d", rec.Code)
	}
}

// TestOwnVariant: only the three project-scoped session permissions
// (and Requests Read and Patch, IMM-2024) fall back to an Own verb; the same permission checked globally, and
// AgentConversations Create, do not.
func TestOwnVariant(t *testing.T) {
	t.Parallel()
	cases := []struct {
		p    Permission
		want Verb
	}{
		{InProject(convRead), ReadOwn},
		{InProject(msgRead), ReadOwn},
		{InProject(msgCreate), CreateOwn},
		{InProject(Permission{Resource: Requests, Verb: Read}), ReadOwn},
		{InProject(Permission{Resource: Requests, Verb: Patch}), PatchOwn},
		{InProject(Permission{Resource: Requests, Verb: Create}), ""},
		{Permission{Resource: Requests, Verb: Read}, ""},
		{InProject(convCreate), ""},
		{convRead, ""},
		{InProject(Permission{Resource: Projects, Verb: Read}), ""},
	}
	for _, c := range cases {
		if got, _ := ownVariant(c.p); got != c.want {
			t.Errorf("ownVariant(%s, project %v) = %q, want %q", c.p, IsProjectScoped(c.p), got, c.want)
		}
	}
}

// TestRefusedBearerIsNotLoggedUnderTheCookieUser: core's session middleware
// logs the cookie's user as the request's user_sub before the bearer
// middleware runs. A request that carries an Authorization header is
// authenticated by it alone, so when the token is refused the access log
// must not name the cookie's user (#186 security review). A control
// request without the header does log the cookie's user, so the assertion
// can fail.
func TestRefusedBearerIsNotLoggedUnderTheCookieUser(t *testing.T) {
	t.Parallel()
	for name, header := range map[string]string{
		"no header (control)":   "",
		"malformed bearer":      "Bearer not-a-project-token",
		"another scheme":        "Basic x",
		"well formed, unknown":  "Bearer hgo_" + strings.Repeat("a", 43),
		"empty header present":  "-",
		"bearer, no secret":     "Bearer ",
		"two spaces then token": "Bearer  hgo_x",
	} {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			router := NewRouter("test", "0.0.0").WithAuth(newMemStore(), allowAll{}).WithLog(bufferLogger(&buf))
			if err := Register(router, op(http.MethodGet, "/x", projectsRead), okHandler); err != nil {
				t.Fatalf("Register: %v", err)
			}
			h := mustBuild(t, router, bufferLogger(&buf))
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			req.AddCookie(&http.Cookie{Name: SessionCookie, Value: testSessionID})
			switch header {
			case "":
			case "-":
				req.Header["Authorization"] = []string{""}
			default:
				req.Header.Set("Authorization", header)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			entries := logEntries(t, &buf)
			request := entries[len(entries)-1]
			if request["msg"] != "request" {
				t.Fatalf("last log entry = %v, want the access line", request)
			}
			if header == "" {
				if request["user_sub"] != testSub {
					t.Fatalf("control: user_sub = %v, want the cookie's %q", request["user_sub"], testSub)
				}
				return
			}
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("refused bearer = %d, want 401", rec.Code)
			}
			if request["user_sub"] == testSub {
				t.Fatalf("access line names the cookie user %q for a request authenticated by its Authorization header: %v", testSub, request)
			}
		})
	}
}
