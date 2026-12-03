package server

import (
	"context"
	"encoding/hex"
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
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The install token management API (IMM-2840), over the real router, the real
// role definitions in a memory enforcer, and a store that returns what was
// written. No Postgres: the SQL of the three new queries is exercised by CI's
// database shards (server/installtokens_db_test.go).

const (
	itAdmin     = "7000000000000000001"
	itOwner     = "7000000000000000002"
	itOrgAdmin  = "7000000000000000003"
	itContrib   = "7000000000000000004"
	itPlain     = "7000000000000000005"
	itOrg       = "a0000000-0000-4000-8000-0000000000a0"
	itProject   = "a1000000-0000-4000-8000-0000000000a1"
	itProbeOrgs = "/api/v1/probe/it-orgs-read"
	itProbeDel  = "/api/v1/probe/it-users-delete"
)

// memInstallTokens is the install token store over memTokens: it lists, reads
// and revokes install rows only, and refuses a second install token of a name
// as the unique index does.
type memInstallTokens struct {
	*memTokens
	failList bool
	// shortenNone makes EndRotatedToken touch no row.
	shortenNone bool
	// hideNames: see memOrgTokenStore.
	hideNames bool
}

func (m *memInstallTokens) CreateProjectToken(ctx context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	m.mu.Lock()
	for _, r := range m.rows {
		if a.Scope == "install" && r.Scope == "install" && r.Name == a.Name {
			m.mu.Unlock()
			return sqlc.ProjectToken{}, &pgconn.PgError{Code: "23505", ConstraintName: "project_tokens_install_name_key"}
		}
	}
	m.mu.Unlock()
	return m.memTokens.CreateProjectToken(ctx, a)
}

// installRows are the install rows, newest first.
func (m *memInstallTokens) installRows() []sqlc.ProjectToken {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ProjectToken
	for _, r := range m.rows {
		if r.Scope == "install" {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Time.After(out[j].CreatedAt.Time) })
	return out
}

func (m *memInstallTokens) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.rows)
}

func (m *memInstallTokens) ListInstallTokens(context.Context) ([]sqlc.ListInstallTokensRow, error) {
	if m.failList {
		return nil, errStoreDown
	}
	var out []sqlc.ListInstallTokensRow
	for _, r := range m.installRows() {
		out = append(out, sqlc.ListInstallTokensRow{ID: r.ID, Name: r.Name, Role: r.Role, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
			LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, RotatedAt: r.RotatedAt, Permissions: r.Permissions})
	}
	return out, nil
}

func (m *memInstallTokens) GetInstallToken(_ context.Context, id pgtype.UUID) (sqlc.GetInstallTokenRow, error) {
	for _, r := range m.installRows() {
		if r.ID == id {
			return sqlc.GetInstallTokenRow{ID: r.ID, Name: r.Name, Role: r.Role, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
				LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, Permissions: r.Permissions}, nil
		}
	}
	return sqlc.GetInstallTokenRow{}, pgx.ErrNoRows
}

func (m *memInstallTokens) RevokeInstallToken(_ context.Context, id pgtype.UUID) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, r := range m.rows {
		if r.ID == id && r.Scope == "install" && !r.RevokedAt.Valid {
			r.RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			m.rows[k] = r
			return 1, nil
		}
	}
	return 0, nil
}

// recAudit is an InstallTokenAuditor that keeps what it is given.
type recAudit struct {
	mu     sync.Mutex
	events []InstallTokenAuditEvent
	err    error
}

func (r *recAudit) RecordInstallToken(_ context.Context, e InstallTokenAuditEvent) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return r.err
}

type itRig struct {
	h      http.Handler
	api    *InstallTokenAPI
	store  *memInstallTokens
	audit  *recAudit
	authz  CasbinAuthorizer
	now    time.Time
	secret string // the admin's last minted secret, for tests that use one
}

func newItRig(t *testing.T) *itRig {
	t.Helper()
	e, err := db.NewMemoryEnforcer()
	if err != nil {
		t.Fatal(err)
	}
	org := db.OrganizationDomain(mustUUID(t, itOrg))
	for _, g := range [][3]string{
		{itAdmin, db.AdminRole, db.Global},
		{itOwner, db.OrganizationOwnerRole, org},
		{itOrgAdmin, db.OrganizationAdminRole, org},
		{itContrib, "Contributor", itProject},
	} {
		if _, err := e.AddGroupingPolicy(g[0], g[1], g[2]); err != nil {
			t.Fatal(err)
		}
	}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	sessions := newMemStore()
	for _, s := range []string{itAdmin, itOwner, itOrgAdmin, itContrib, itPlain} {
		sessions.data[sessionFor(s)] = map[string]string{sessionSub: s, sessionName: "n", sessionEmail: "e@example.com", sessionAvatar: ""}
	}
	store := &memInstallTokens{memTokens: newMemTokens()}
	audit := &recAudit{}
	api := NewInstallTokenAPI(store, zap.NewNop()).WithAuthorizer(authz).WithAudit(audit)
	now := time.Now().Truncate(time.Second)
	api.now = func() time.Time { return now }

	r := NewRouter("t", "0").WithAuth(sessions, authz).WithTokens(store, authz).WithLog(zap.NewNop())
	for _, x := range []struct {
		method, path string
		perm         Permission
		h            func() error
	}{
		{http.MethodGet, AdminTokensPath, Permission{Resource: InstallTokens, Verb: Read}, nil},
		{http.MethodPost, AdminTokensPath, Permission{Resource: InstallTokens, Verb: Create}, nil},
		{http.MethodDelete, AdminTokenPath, Permission{Resource: InstallTokens, Verb: Delete}, nil},
		{http.MethodPost, AdminTokenRotatePath, Permission{Resource: InstallTokens, Verb: Create}, nil},
	} {
		o := op(x.method, x.path, x.perm)
		var err error
		switch x.method {
		case http.MethodGet:
			err = Register(r, o, api.List)
		case http.MethodPost:
			o.DefaultStatus = http.StatusCreated
			if x.path == AdminTokenRotatePath {
				err = Register(r, o, api.Rotate)
			} else {
				err = Register(r, o, api.Create)
			}
		default:
			err = Register(r, o, api.Revoke)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	// Two operator routes an install token may reach, to prove a minted
	// secret is a working credential and is refused what it was not given.
	if err := Register(r, op(http.MethodGet, itProbeOrgs, Permission{Resource: Organizations, Verb: Read}), okHandler); err != nil {
		t.Fatal(err)
	}
	if err := Register(r, op(http.MethodDelete, itProbeDel, Permission{Resource: Users, Verb: Delete}), okHandler); err != nil {
		t.Fatal(err)
	}
	return &itRig{h: mustBuild(t, r, zap.NewNop()), api: api, store: store, audit: audit, authz: authz, now: now}
}

// as sends a request as a signed-in user ("" for anonymous).
func (rig *itRig) as(sub, method, path, body string) *httptest.ResponseRecorder {
	return serveJSON(rig.h, method, path, body, func(r *http.Request) {
		if sub != "" {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(sub)})
		}
	})
}

// bearer sends a request with a token secret.
func (rig *itRig) bearer(secret, method, path, body string) *httptest.ResponseRecorder {
	return serveJSON(rig.h, method, path, body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) })
}

func (rig *itRig) body(name string, perms []string, expires time.Time) string {
	m := map[string]any{"name": name, "permissions": perms, "expires_at": expires.UTC().Format(time.RFC3339)}
	b, _ := json.Marshal(m)
	return string(b)
}

type createdInstall struct {
	Token  InstallToken `json:"token"`
	Secret string       `json:"secret"`
}

// mint creates a token as the Admin and fails the test unless it is 201.
func (rig *itRig) mint(t *testing.T, name string, perms []string) createdInstall {
	t.Helper()
	rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body(name, perms, rig.now.Add(24*time.Hour)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("mint %s = %d %s", name, rec.Code, rec.Body)
	}
	var out createdInstall
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var (
	itRead     = []string{"Organizations: Read"}
	itAllReads = []string{"Organizations: Read", "ActivityCounts: Read", "Users: Read", "InstallProviders: Read", "InstallMCPServers: Read", "HarnessImages: Read"}
)

// Only an InstallTokens holder, the global Admin, manages install tokens: an
// Organization Owner and Admin of an organization, a Contributor and a user
// with no binding get 403 on all three routes, anonymous gets 401, and a
// refused request creates and changes nothing. The Admin is let through each.
func TestInstallTokenRoutesAreAdminOnly(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	seed := rig.mint(t, "seed", itRead)
	before := rig.store.count()
	body := rig.body("intruder", itRead, rig.now.Add(time.Hour))
	routes := []struct{ method, path, body string }{
		{http.MethodGet, AdminTokensPath, ""},
		{http.MethodPost, AdminTokensPath, body},
		{http.MethodDelete, AdminTokensPath + "/" + seed.Token.ID, ""},
	}
	for _, r := range routes {
		if rec := rig.as("", r.method, r.path, r.body); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s %s anonymous = %d, want 401", r.method, r.path, rec.Code)
		}
		for _, who := range []string{itOwner, itOrgAdmin, itContrib, itPlain} {
			if rec := rig.as(who, r.method, r.path, r.body); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s as %s = %d, want 403: %s", r.method, r.path, who, rec.Code, rec.Body)
			}
		}
	}
	if got := rig.store.count(); got != before {
		t.Errorf("refused callers left %d rows, want %d", got, before)
	}
	if rig.store.installRows()[0].RevokedAt.Valid {
		t.Error("a refused caller revoked the token")
	}
	if len(rig.audit.events) != 1 {
		t.Errorf("%d audit events, want only the seed's create", len(rig.audit.events))
	}
	if rec := rig.as(itAdmin, http.MethodGet, AdminTokensPath, ""); rec.Code != http.StatusOK {
		t.Errorf("Admin list = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, body); rec.Code != http.StatusCreated {
		t.Errorf("Admin create = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.as(itAdmin, http.MethodDelete, AdminTokensPath+"/"+seed.Token.ID, ""); rec.Code != http.StatusNoContent {
		t.Errorf("Admin revoke = %d %s", rec.Code, rec.Body)
	}
}

// No token manages tokens: a project token, an organization token, an install
// token holding every read it may, and even a revoked-then-valid-looking one
// get 403 on all three routes, and nothing is written. A token cannot be given
// an InstallTokens permission in the first place.
func TestNoTokenManagesInstallTokens(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	seed := rig.mint(t, "seed", itRead)
	now := rig.now
	mintVia := func(target db.TokenTarget, name, role string, perms []string, expires time.Time) string {
		s, _, err := db.MintTokenWith(t.Context(), rig.store, target, name, role, perms, itAdmin, expires, now)
		if err != nil {
			t.Fatalf("mint %s: %v", name, err)
		}
		return s
	}
	secrets := map[string]string{
		"project token":      mintVia(db.ProjectTokenTarget(mustUUID(t, itProject)), "pt", db.ProjectAgentClientRole, nil, time.Time{}),
		"organization token": mintVia(db.OrganizationTokenTarget(mustUUID(t, itOrg)), "ot", "", []string{"Projects: Read", "Projects: Create"}, time.Time{}),
		"install token":      mintVia(db.InstallTokenTarget(), "it", "", itAllReads, now.Add(time.Hour)),
	}
	before := rig.store.count()
	body := rig.body("by-token", itRead, now.Add(time.Hour))
	for name, secret := range secrets {
		for _, r := range []struct{ method, path, body string }{
			{http.MethodGet, AdminTokensPath, ""},
			{http.MethodPost, AdminTokensPath, body},
			{http.MethodDelete, AdminTokensPath + "/" + seed.Token.ID, ""},
		} {
			if rec := rig.bearer(secret, r.method, r.path, r.body); rec.Code != http.StatusForbidden {
				t.Errorf("%s: %s %s = %d, want 403: %s", name, r.method, r.path, rec.Code, rec.Body)
			}
		}
	}
	if got := rig.store.count(); got != before {
		t.Errorf("tokens left %d rows, want %d", got, before)
	}
	if rig.store.installRows()[len(rig.store.installRows())-1].RevokedAt.Valid {
		t.Error("a token revoked an install token")
	}
	// The control: the install token is a working credential, so its 403
	// above is about these routes and not a dead secret.
	if rec := rig.bearer(secrets["install token"], http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusOK {
		t.Errorf("the install token's own read = %d, want 200", rec.Code)
	}
	// And none can be given the permission that would manage them.
	for _, p := range []string{"InstallTokens: Read", "InstallTokens: Create", "InstallTokens: Patch", "InstallTokens: Delete"} {
		if _, _, err := db.MintTokenWith(t.Context(), rig.store, db.InstallTokenTarget(), "x", "", []string{p}, itAdmin, now.Add(time.Hour), now); !errors.Is(err, db.ErrProjectTokenPermission) {
			t.Errorf("install token with %s: err = %v, want ErrProjectTokenPermission", p, err)
		}
	}
}

// The handlers refuse a caller with no session themselves, so a route whose
// permission was loosened would still not let a token manage tokens.
func TestInstallTokenHandlersRequireASession(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	seed := rig.mint(t, "seed", itRead)
	var in CreateInstallTokenInput
	in.Body.Name, in.Body.Permissions, in.Body.ExpiresAt = "x", itRead, rig.now.Add(time.Hour)
	tokenCtx := noteRequestToken(context.Background(), &Token{ID: seed.Token.ID, Scope: db.TokenScopeInstall, Name: "seed", Role: db.CustomTokenRole})
	for who, ctx := range map[string]context.Context{"no caller": context.Background(), "a token": tokenCtx} {
		for what, err := range map[string]error{
			"create": func() error { _, err := rig.api.Create(ctx, &in); return err }(),
			"list":   func() error { _, err := rig.api.List(ctx, nil); return err }(),
			"revoke": func() error {
				_, err := rig.api.Revoke(ctx, &RevokeInstallTokenInput{TokenID: seed.Token.ID})
				return err
			}(),
		} {
			if se := itStatus(err); se != http.StatusForbidden {
				t.Errorf("%s as %s = %v, want 403", what, who, err)
			}
		}
	}
	if rig.store.count() != 1 || rig.store.installRows()[0].RevokedAt.Valid {
		t.Error("a handler without a session wrote")
	}
}

// itStatus is the HTTP status a handler error carries, 0 for none.
func itStatus(err error) int {
	var se interface{ GetStatus() int }
	if errors.As(err, &se) {
		return se.GetStatus()
	}
	return 0
}

// Expiry through the API: required, in the future, at most 365 days. The
// boundary is exact: 365 days passes, a second more does not, and the
// messages name which bound was broken.
func TestInstallTokenExpiryBounds(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	now := rig.now
	cases := []struct {
		name    string
		body    string
		want    int
		message string
	}{
		{"missing", `{"name":"a","permissions":["Organizations: Read"]}`, http.StatusUnprocessableEntity, ""},
		{"zero time", `{"name":"b","permissions":["Organizations: Read"],"expires_at":"0001-01-01T00:00:00Z"}`, http.StatusUnprocessableEntity, "must expire"},
		{"now", rig.body("c", itRead, now), http.StatusUnprocessableEntity, "not in the future"},
		{"past", rig.body("d", itRead, now.Add(-time.Hour)), http.StatusUnprocessableEntity, "not in the future"},
		{"one second past 365 days", rig.body("e", itRead, now.Add(db.InstallTokenMaxLifetime+time.Second)), http.StatusUnprocessableEntity, "at most 365 days"},
		{"ten years", rig.body("f", itRead, now.AddDate(10, 0, 0)), http.StatusUnprocessableEntity, "at most 365 days"},
		{"365 days", rig.body("g", itRead, now.Add(db.InstallTokenMaxLifetime)), http.StatusCreated, ""},
		{"one second", rig.body("h", itRead, now.Add(time.Second)), http.StatusCreated, ""},
	}
	for _, c := range cases {
		rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, c.body)
		if rec.Code != c.want {
			t.Errorf("%s = %d, want %d: %s", c.name, rec.Code, c.want, rec.Body)
			continue
		}
		if c.message != "" && !strings.Contains(rec.Body.String(), c.message) {
			t.Errorf("%s answered %s, want it to say %q", c.name, rec.Body, c.message)
		}
	}
	if got := len(rig.store.installRows()); got != 2 {
		t.Errorf("%d tokens stored, want only the two that passed", got)
	}
	// An accepted token carries the expiry it asked for.
	for _, r := range rig.store.installRows() {
		if !r.ExpiresAt.Valid {
			t.Errorf("%s was stored with no expiry", r.Name)
		}
	}
}

// No content permission, no write, nothing that manages tokens and no role can
// be given to an install token: each is 422 over the API and nothing is
// stored. The handler is also called directly, past the request schema, so
// the allow-list is checked where it is enforced and not only by the enum.
func TestInstallTokenCannotHoldContentOrManagement(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	refused := []string{
		"AgentConversations: Read", "AgentConversations: ReadOwn", "AgentMessages: Read", "AgentMessages: Create",
		"Requests: Read", "ProjectFiles: Read", "ProjectFiles: Create", "Secrets: Read", "Projects: Read", "Projects: Create",
		"RoleBindings: Read", "RoleBindings: Create", "Users: Delete", "Organizations: Delete", "Organizations: Patch",
		"InstallProviders: Create", "InstallMCPServers: Delete", "HarnessImages: Create", "AccessReviews: Create",
		"InstallTokens: Read", "InstallTokens: Create", "InstallTokens: Delete", "Providers: Read", "Nonsense: Read", "Organizations",
	}
	for _, p := range refused {
		rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body("n", []string{p}, rig.now.Add(time.Hour)))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%q over the API = %d, want 422: %s", p, rec.Code, rec.Body)
		}
		var in CreateInstallTokenInput
		in.Body.Name, in.Body.Permissions, in.Body.ExpiresAt = "n", []string{"Organizations: Read", p}, rig.now.Add(time.Hour)
		if _, err := rig.api.create(context.Background(), itAdmin, &in); itStatus(err) != http.StatusUnprocessableEntity {
			t.Errorf("%q past the schema = %v, want 422", p, err)
		}
	}
	// A role, with or without a set, and an empty set.
	for name, body := range map[string]string{
		"a role alone":        `{"name":"n","role":"Agent Client","expires_at":"` + rig.now.Add(time.Hour).UTC().Format(time.RFC3339) + `"}`,
		"a role and a set":    `{"name":"n","role":"Agent Client","permissions":["Organizations: Read"],"expires_at":"` + rig.now.Add(time.Hour).UTC().Format(time.RFC3339) + `"}`,
		"an empty set":        `{"name":"n","permissions":[],"expires_at":"` + rig.now.Add(time.Hour).UTC().Format(time.RFC3339) + `"}`,
		"no set":              `{"name":"n","expires_at":"` + rig.now.Add(time.Hour).UTC().Format(time.RFC3339) + `"}`,
		"a bad name":          rig.body("Not A Slug", itRead, rig.now.Add(time.Hour)),
		"an empty name":       rig.body("", itRead, rig.now.Add(time.Hour)),
		"a name that is long": rig.body(strings.Repeat("a", 65), itRead, rig.now.Add(time.Hour)),
	} {
		if rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, body); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
	}
	if rig.store.count() != 0 {
		t.Errorf("%d rows stored by refused requests", rig.store.count())
	}
	// The control: the same body with a legal set is accepted, so the 422s
	// above are about the set and not the body's shape.
	if rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body("n", itAllReads, rig.now.Add(time.Hour))); rec.Code != http.StatusCreated {
		t.Errorf("all six reads = %d, want 201: %s", rec.Code, rec.Body)
	}
}

// The ceiling: a creator can give a token only what they hold globally. The
// handler is called with an authorizer that holds some reads, so the answer
// names the first it lacks; with none, it fails closed.
func TestInstallTokenCeiling(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	in := func(perms ...string) *CreateInstallTokenInput {
		var i CreateInstallTokenInput
		i.Body.Name, i.Body.Permissions, i.Body.ExpiresAt = "ceil", perms, rig.now.Add(time.Hour)
		return &i
	}
	ctx := context.Background()
	// A creator with no binding holds nothing, so any read is above its
	// ceiling: 403, naming the permission.
	_, err := rig.api.create(ctx, itPlain, in("Organizations: Read"))
	if itStatus(err) != http.StatusForbidden || !strings.Contains(err.Error(), "Organizations: Read") {
		t.Errorf("creator holding nothing = %v, want 403 naming Organizations: Read", err)
	}
	// An Organization Owner holds Organizations: Read in its own domain only,
	// never globally, so the install ceiling refuses it.
	if _, err := rig.api.create(ctx, itOwner, in("Organizations: Read")); itStatus(err) != http.StatusForbidden {
		t.Errorf("Organization Owner = %v, want 403", err)
	}
	// No authorizer: fail closed.
	closed := NewInstallTokenAPI(rig.store, nil)
	if _, err := closed.create(ctx, itAdmin, in("Organizations: Read")); itStatus(err) != http.StatusForbidden {
		t.Errorf("no authorizer = %v, want 403", err)
	}
	if rig.store.count() != 0 {
		t.Errorf("%d rows stored by a refused ceiling", rig.store.count())
	}
	// The Admin holds every one of the six.
	if _, err := rig.api.create(ctx, itAdmin, in(itAllReads...)); err != nil {
		t.Errorf("Admin with all six reads: %v", err)
	}
}

// A created token answers 201 once with its secret, is stored as Custom with
// the sorted set and the creator, and the secret works as a bearer for
// exactly its set and nothing else.
func TestInstallTokenCreateAnswerAndCredential(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body("ops", []string{"Users: Read", "Organizations: Read", "Users: Read"}, rig.now.Add(48*time.Hour)))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var out createdInstall
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if !db.ValidProjectTokenShape(out.Secret) {
		t.Errorf("secret %q is not an hgo_ secret", out.Secret)
	}
	tok := out.Token
	if tok.Name != "ops" || tok.Role != db.CustomTokenRole || tok.Status != ProjectTokenActive || tok.CreatedBy != itAdmin {
		t.Errorf("token = %+v", tok)
	}
	if !slices.Equal(tok.Permissions, []string{"Organizations: Read", "Users: Read"}) {
		t.Errorf("permissions = %v, want the sorted, de-duplicated set", tok.Permissions)
	}
	if !tok.ExpiresAt.Equal(rig.now.Add(48 * time.Hour)) {
		t.Errorf("expires_at = %v", tok.ExpiresAt)
	}
	rows := rig.store.installRows()
	if len(rows) != 1 || rows[0].Scope != "install" || rows[0].CreatedBy != itAdmin || hex.EncodeToString(rows[0].SecretSha256) != hex.EncodeToString(db.HashProjectToken(out.Secret)) {
		t.Fatalf("stored rows = %+v", rows)
	}
	if rec := rig.bearer(out.Secret, http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusOK {
		t.Errorf("the token's own read = %d, want 200: %s", rec.Code, rec.Body)
	}
	if rec := rig.bearer(out.Secret, http.MethodDelete, itProbeDel, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a delete the token was not given = %d, want 403", rec.Code)
	}
}

// A name the install already has is 409, a revoked token's included, and the
// refused create stores nothing and writes no audit event.
func TestInstallTokenNameConflict(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	first := rig.mint(t, "dup", itRead)
	body := rig.body("dup", itRead, rig.now.Add(time.Hour))
	if rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, body); rec.Code != http.StatusConflict {
		t.Errorf("duplicate = %d, want 409: %s", rec.Code, rec.Body)
	}
	if rec := rig.as(itAdmin, http.MethodDelete, AdminTokensPath+"/"+first.Token.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d", rec.Code)
	}
	if rec := rig.as(itAdmin, http.MethodPost, AdminTokensPath, body); rec.Code != http.StatusConflict {
		t.Errorf("duplicate of a revoked token = %d, want 409", rec.Code)
	}
	if len(rig.store.installRows()) != 1 || len(rig.audit.events) != 2 {
		t.Errorf("%d rows and %d audit events, want 1 and 2 (create, revoke)", len(rig.store.installRows()), len(rig.audit.events))
	}
}

// The list shows install tokens only, newest first, revoked and expired ones
// with their status, and never a secret or its hash.
func TestInstallTokenList(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	// A project token and an organization token exist and are not listed.
	for _, target := range []db.TokenTarget{db.ProjectTokenTarget(mustUUID(t, itProject)), db.OrganizationTokenTarget(mustUUID(t, itOrg))} {
		if _, _, err := db.MintTokenWith(t.Context(), rig.store, target, "other-"+string(target.Scope), db.AgentClientRole, nil, itAdmin, time.Time{}, rig.now); err != nil {
			t.Fatal(err)
		}
	}
	a := rig.mint(t, "alpha", itRead)
	b := rig.mint(t, "bravo", itAllReads)
	c := rig.mint(t, "charlie", itRead)
	// Spread created_at so "newest first" is a fact of the data, revoke bravo
	// and age charlie past its expiry.
	rig.store.edit(a.Secret, func(r *sqlc.ProjectToken) { r.CreatedAt.Time = rig.now.Add(-3 * time.Hour) })
	rig.store.edit(b.Secret, func(r *sqlc.ProjectToken) { r.CreatedAt.Time = rig.now.Add(-2 * time.Hour) })
	rig.store.edit(c.Secret, func(r *sqlc.ProjectToken) {
		r.CreatedAt.Time = rig.now.Add(-time.Hour)
		r.ExpiresAt = pgtype.Timestamptz{Time: rig.now.Add(-time.Minute), Valid: true}
	})
	if rec := rig.as(itAdmin, http.MethodDelete, AdminTokensPath+"/"+b.Token.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d", rec.Code)
	}
	rec := rig.as(itAdmin, http.MethodGet, AdminTokensPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var out struct {
		Tokens []InstallToken `json:"tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	var names, statuses []string
	for _, tk := range out.Tokens {
		names = append(names, tk.Name)
		statuses = append(statuses, tk.Status)
	}
	if !slices.Equal(names, []string{"charlie", "bravo", "alpha"}) || !slices.Equal(statuses, []string{"expired", "revoked", "active"}) {
		t.Errorf("list = %v %v, want charlie, bravo, alpha as expired, revoked, active", names, statuses)
	}
	if got := out.Tokens[1].Permissions; len(got) != 6 {
		t.Errorf("bravo's permissions = %v, want its six", got)
	}
	for _, leak := range []string{a.Secret, b.Secret, c.Secret, hex.EncodeToString(db.HashProjectToken(a.Secret)), "secret", "sha256"} {
		if strings.Contains(strings.ToLower(rec.Body.String()), strings.ToLower(leak)) {
			t.Errorf("the list leaks %q: %s", leak, rec.Body)
		}
	}
	if !out.Tokens[1].RevokedAt.After(time.Time{}) && out.Tokens[1].RevokedAt == nil {
		t.Error("revoked token has no revoked_at")
	}
}

// A store failure on the list is 500 and says nothing about the store.
func TestInstallTokenListStoreFailure(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	rig.store.failList = true
	rec := rig.as(itAdmin, http.MethodGet, AdminTokensPath, "")
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), errStoreDown.Error()) {
		t.Errorf("list on a failing store = %d %s", rec.Code, rec.Body)
	}
}

// Revoking refuses the token from then on, is idempotent and keeps the first
// revoked_at, and touches only an install token: a project token's or an
// organization token's id is 404 and the token stays valid.
func TestInstallTokenRevoke(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	tok := rig.mint(t, "ops", itRead)
	if rec := rig.bearer(tok.Secret, http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusOK {
		t.Fatalf("before revoke = %d", rec.Code)
	}
	path := AdminTokensPath + "/" + tok.Token.ID
	if rec := rig.as(itAdmin, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", rec.Code, rec.Body)
	}
	if rec := rig.bearer(tok.Secret, http.MethodGet, itProbeOrgs, ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("a revoked token = %d, want 401", rec.Code)
	}
	first := rig.store.installRows()[0].RevokedAt
	if !first.Valid {
		t.Fatal("revoked_at not set")
	}
	time.Sleep(5 * time.Millisecond)
	if rec := rig.as(itAdmin, http.MethodDelete, path, ""); rec.Code != http.StatusNoContent {
		t.Errorf("second revoke = %d, want 204", rec.Code)
	}
	if got := rig.store.installRows()[0].RevokedAt; got != first {
		t.Errorf("revoked_at moved from %v to %v", first, got)
	}
	// Tokens of the other scopes are not install tokens.
	for _, target := range []db.TokenTarget{db.ProjectTokenTarget(mustUUID(t, itProject)), db.OrganizationTokenTarget(mustUUID(t, itOrg))} {
		secret, row, err := db.MintTokenWith(t.Context(), rig.store, target, "keep", db.AgentClientRole, nil, itAdmin, time.Time{}, rig.now)
		if err != nil {
			t.Fatal(err)
		}
		if rec := rig.as(itAdmin, http.MethodDelete, AdminTokensPath+"/"+uuidString(row.ID), ""); rec.Code != http.StatusNotFound {
			t.Errorf("revoking a %s token = %d, want 404", target.Scope, rec.Code)
		}
		if row, ok := rig.store.rows[hex.EncodeToString(db.HashProjectToken(secret))]; !ok || row.RevokedAt.Valid {
			t.Errorf("the %s token was revoked or lost", target.Scope)
		}
	}
	// An id nobody has, and one that is not an id.
	for _, id := range []string{"ee000000-0000-4000-8000-0000000000ee", "not-a-uuid"} {
		if rec := rig.as(itAdmin, http.MethodDelete, AdminTokensPath+"/"+id, ""); rec.Code != http.StatusNotFound && rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("revoking %q = %d, want 404 or 422", id, rec.Code)
		}
	}
}

// The audit seam: a create and a revoke each hand the auditor the actor, the
// token's name and its role, once; a repeated revoke and a refused create
// hand it nothing; an auditor that fails does not undo the change.
func TestInstallTokenAuditEvents(t *testing.T) {
	t.Parallel()
	rig := newItRig(t)
	tok := rig.mint(t, "ops", itAllReads)
	path := AdminTokensPath + "/" + tok.Token.ID
	rig.as(itAdmin, http.MethodDelete, path, "")
	rig.as(itAdmin, http.MethodDelete, path, "")
	rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body("ops", itRead, rig.now.Add(time.Hour))) // 409
	rig.as(itAdmin, http.MethodPost, AdminTokensPath, rig.body("far", itRead, rig.now.AddDate(5, 0, 0)))
	want := []InstallTokenAuditEvent{
		{Action: "create", Actor: itAdmin, Name: "ops", Role: db.CustomTokenRole},
		{Action: "revoke", Actor: itAdmin, Name: "ops", Role: db.CustomTokenRole},
	}
	if len(rig.audit.events) != 2 || rig.audit.events[0] != want[0] || rig.audit.events[1] != want[1] {
		t.Errorf("audit events = %+v, want %+v", rig.audit.events, want)
	}

	failing := newItRig(t)
	failing.audit.err = errors.New("audit store down")
	rec := failing.as(itAdmin, http.MethodPost, AdminTokensPath, failing.body("ops", itRead, failing.now.Add(time.Hour)))
	var out createdInstall
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &out) != nil || out.Secret == "" {
		t.Fatalf("create with a failing auditor = %d %s, want 201 with the secret", rec.Code, rec.Body)
	}
	if rec := failing.as(itAdmin, http.MethodDelete, AdminTokensPath+"/"+out.Token.ID, ""); rec.Code != http.StatusNoContent {
		t.Errorf("revoke with a failing auditor = %d, want 204", rec.Code)
	}
	if !failing.store.installRows()[0].RevokedAt.Valid {
		t.Error("the revoke was undone by the auditor's failure")
	}
}
