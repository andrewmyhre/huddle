package server

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-2871: the personal token management API, called as handlers with a
// session on the context (the guard is covered in personal_test.go), over an
// in-memory store that mirrors the SQL (created_by narrows every read).

type memPersonalTokens struct {
	mu   sync.Mutex
	rows []sqlc.ProjectToken
	// now stamps created_at, so a lifetime (expires_at minus created_at) is
	// measured on the same clock the API mints with.
	now time.Time
}

func (m *memPersonalTokens) CreateProjectToken(_ context.Context, a sqlc.CreateProjectTokenParams) (sqlc.ProjectToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.Scope == a.Scope && r.CreatedBy == a.CreatedBy && r.Name == a.Name {
			return sqlc.ProjectToken{}, errors.New("duplicate")
		}
	}
	row := sqlc.ProjectToken{ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID, Name: a.Name, SecretSha256: a.SecretSha256,
		Role: a.Role, CreatedBy: a.CreatedBy, CreatedAt: pgtype.Timestamptz{Time: m.created(), Valid: true}, ExpiresAt: a.ExpiresAt, Permissions: a.Permissions}
	m.rows = append(m.rows, row)
	return row, nil
}

func (m *memPersonalTokens) created() time.Time {
	if m.now.IsZero() {
		return time.Now()
	}
	return m.now
}

func (m *memPersonalTokens) ListUserTokens(_ context.Context, by string) ([]sqlc.ListUserTokensRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []sqlc.ListUserTokensRow
	for _, r := range m.rows {
		if r.Scope == "user" && r.CreatedBy == by {
			out = append(out, sqlc.ListUserTokensRow{ID: r.ID, Name: r.Name, Role: r.Role, CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt,
				LastUsedAt: r.LastUsedAt, ExpiresAt: r.ExpiresAt, RevokedAt: r.RevokedAt, Permissions: r.Permissions, RotatedAt: r.RotatedAt})
		}
	}
	return out, nil
}

func (m *memPersonalTokens) GetUserToken(_ context.Context, a sqlc.GetUserTokenParams) (sqlc.GetUserTokenRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if r.ID == a.ID && r.Scope == "user" && r.CreatedBy == a.CreatedBy {
			return sqlc.GetUserTokenRow{ID: r.ID, Name: r.Name, Role: r.Role, CreatedBy: r.CreatedBy}, nil
		}
	}
	return sqlc.GetUserTokenRow{}, pgx.ErrNoRows
}

func (m *memPersonalTokens) RevokeUserToken(_ context.Context, a sqlc.RevokeUserTokenParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, r := range m.rows {
		if r.ID == a.ID && r.Scope == "user" && r.CreatedBy == a.CreatedBy && !r.RevokedAt.Valid {
			m.rows[i].RevokedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
			return 1, nil
		}
	}
	return 0, nil
}

func userMatch(r sqlc.ProjectToken, by pgtype.Text) bool {
	return !by.Valid || r.CreatedBy == by.String
}

func (m *memPersonalTokens) GetTokenForRotation(_ context.Context, a sqlc.GetTokenForRotationParams) (sqlc.GetTokenForRotationRow, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var matching []sqlc.ProjectToken
	for _, r := range m.rows {
		if userMatch(r, a.CreatedBy) {
			matching = append(matching, r)
		}
	}
	return rotGet(matching, sqlc.GetTokenForRotationParams{ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID})
}

func (m *memPersonalTokens) TokenNameTaken(_ context.Context, a sqlc.TokenNameTakenParams) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, r := range m.rows {
		if userMatch(r, a.CreatedBy) && r.Name == a.Name && rotMatch(r, a.Scope, a.ProjectID, a.OrganizationID) {
			return true, nil
		}
	}
	return false, nil
}

func (m *memPersonalTokens) EndRotatedToken(_ context.Context, a sqlc.EndRotatedTokenParams) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var mine []sqlc.ProjectToken
	var idx []int
	for i, r := range m.rows {
		if userMatch(r, a.CreatedBy) {
			mine, idx = append(mine, r), append(idx, i)
		}
	}
	n := rotShorten(mine, sqlc.EndRotatedTokenParams{ID: a.ID, Scope: a.Scope, ProjectID: a.ProjectID, OrganizationID: a.OrganizationID,
		Deadline: a.Deadline, RotatedAt: a.RotatedAt, ReplacedBy: a.ReplacedBy})
	for j, r := range mine {
		m.rows[idx[j]] = r
	}
	return n, nil
}

func persAPI() (*PersonalTokenAPI, *memPersonalTokens, time.Time) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	store := &memPersonalTokens{now: now}
	a := NewPersonalTokenAPI(store, zap.NewNop())
	a.now = func() time.Time { return now }
	return a, store, now
}

func asUser(user string) context.Context {
	return noteRequestSession(context.Background(), &Session{UserID: user})
}

func createIn(name string, scopes []string, exp *time.Time) *CreatePersonalTokenInput {
	in := &CreatePersonalTokenInput{}
	in.Body.Name, in.Body.Scopes, in.Body.ExpiresAt = name, scopes, exp
	return in
}

func persStatus(err error) int {
	var he huma.StatusError
	if errors.As(err, &he) {
		return he.GetStatus()
	}
	if err == nil {
		return 0
	}
	return -1
}

// Create answers the secret once, defaults the expiry to 30 days, stores only
// the hash, and records the caller as the token's user. List never shows it.
// Kills: a missing default (assertion: expiry zero), a stored secret (assertion
// on the rows), the wrong user (assertion on created_by).
func TestPersonalTokenCreateDefaultsAndHidesTheSecret(t *testing.T) {
	t.Parallel()
	a, store, now := persAPI()
	out, err := a.Create(asUser(persUser), createIn("assistant", []string{db.PersonalScopeReadSessions, db.PersonalScopeSendMessages}, nil))
	if err != nil {
		t.Fatal(err)
	}
	if !db.ValidProjectTokenShape(out.Body.Secret) {
		t.Errorf("secret %q is not a token secret", out.Body.Secret)
	}
	if want := now.Add(30 * 24 * time.Hour); !out.Body.Token.ExpiresAt.Equal(want) {
		t.Errorf("expires_at = %v, want %v (30 days)", out.Body.Token.ExpiresAt, want)
	}
	if !slices.Equal(out.Body.Token.Scopes, []string{db.PersonalScopeReadSessions, db.PersonalScopeSendMessages}) {
		t.Errorf("scopes = %v", out.Body.Token.Scopes)
	}
	if len(store.rows) != 1 || store.rows[0].CreatedBy != persUser || store.rows[0].Scope != "user" || store.rows[0].Role != db.CustomTokenRole {
		t.Errorf("stored rows = %+v, want one custom user-scope row made by the caller", store.rows)
	}
	if string(store.rows[0].SecretSha256) == out.Body.Secret || !slices.Equal(store.rows[0].SecretSha256, db.HashProjectToken(out.Body.Secret)) {
		t.Error("the stored value is not exactly the secret's hash")
	}
	list, err := a.List(asUser(persUser), nil)
	if err != nil || len(list.Body.Tokens) != 1 || list.Body.Tokens[0].Name != "assistant" {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if other, _ := a.List(asUser(persOther), nil); len(other.Body.Tokens) != 0 {
		t.Errorf("another user lists %d of this user's tokens", len(other.Body.Tokens))
	}
}

// The refusals: expiry in the past or beyond the 365 day cap, scopes empty,
// unknown or a role-graph permission, a bad name, and a name already used.
func TestPersonalTokenCreateRefusals(t *testing.T) {
	t.Parallel()
	a, _, now := persAPI()
	at := func(d time.Duration) *time.Time { x := now.Add(d); return &x }
	read := []string{db.PersonalScopeReadSessions}
	for name, c := range map[string]struct {
		in   *CreatePersonalTokenInput
		want int
	}{
		"past expiry":         {createIn("a", read, at(-time.Hour)), 422},
		"over a year":         {createIn("b", read, at(366*24*time.Hour)), 422},
		"no scopes":           {createIn("c", nil, nil), 422},
		"unknown scope":       {createIn("d", []string{"admin"}, nil), 422},
		"a role permission":   {createIn("e", []string{"AgentMessages: Create"}, nil), 422},
		"a bad name":          {createIn("Bad Name", read, nil), 422},
		"a year exactly":      {createIn("f", read, at(365*24*time.Hour)), 0},
		"a year and a second": {createIn("g", read, at(365*24*time.Hour+time.Second)), 422},
	} {
		if _, err := a.Create(asUser(persUser), c.in); persStatus(err) != c.want {
			t.Errorf("%s: status %d (%v), want %d", name, persStatus(err), err, c.want)
		}
	}
	if _, err := a.Create(asUser(persUser), createIn("f", read, nil)); persStatus(err) == 0 {
		t.Error("a name already used was accepted by the fake: the control is broken")
	}
}

// A token is never a caller of these routes, a personal one included, and
// nobody without a session is.
func TestPersonalTokenManagementRefusesEveryTokenCaller(t *testing.T) {
	t.Parallel()
	a, _, _ := persAPI()
	pt := notePersonalToken(asUser(persUser), &PersonalToken{ID: "x", Name: "n", User: persUser, Scopes: db.PersonalTokenScopes()})
	// A token on a context that also carries a session: the handler must still say no.
	pj := noteRequestToken(asUser(persUser), &Token{ID: "p", Scope: db.TokenScopeProject, Name: "p", Role: db.AgentClientRole})
	id := &PersonalTokenInput{TokenID: "00000000-0000-4000-8000-000000000001"}
	for name, ctx := range map[string]context.Context{"personal": pt, "project": pj, "anonymous": context.Background()} {
		calls := map[string]func() error{
			"list": func() error { _, err := a.List(ctx, nil); return err },
			"create": func() error {
				_, err := a.Create(ctx, createIn("x", []string{db.PersonalScopeReadSessions}, nil))
				return err
			},
			"revoke": func() error { _, err := a.Revoke(ctx, id); return err },
			"rotate": func() error { _, err := a.Rotate(ctx, id); return err },
		}
		for call, f := range calls {
			if got := persStatus(f()); got != http.StatusForbidden {
				t.Errorf("%s caller %s = %d, want 403", name, call, got)
			}
		}
	}
}

// Revoke is the owner's alone: another user's token is 404 and stays live, a
// revoke is idempotent, and the revoked token is refused as a credential.
func TestPersonalTokenRevoke(t *testing.T) {
	t.Parallel()
	a, store, _ := persAPI()
	out, err := a.Create(asUser(persUser), createIn("mine", []string{db.PersonalScopeReadSessions}, nil))
	if err != nil {
		t.Fatal(err)
	}
	in := &PersonalTokenInput{TokenID: out.Body.Token.ID}
	if _, err := a.Revoke(asUser(persOther), in); persStatus(err) != 404 {
		t.Errorf("another user revoking = %d, want 404", persStatus(err))
	}
	if store.rows[0].RevokedAt.Valid {
		t.Fatal("another user's revoke changed the row")
	}
	if _, err := a.Revoke(asUser(persUser), in); err != nil {
		t.Fatal(err)
	}
	first := store.rows[0].RevokedAt
	if !first.Valid {
		t.Fatal("the owner's revoke did not revoke")
	}
	if _, err := a.Revoke(asUser(persUser), in); err != nil {
		t.Errorf("revoking twice = %v, want 204 again", err)
	}
	if store.rows[0].RevokedAt != first {
		t.Error("the second revoke moved revoked_at")
	}
	if _, err := a.Revoke(asUser(persUser), &PersonalTokenInput{TokenID: "not-a-uuid"}); persStatus(err) != 404 {
		t.Errorf("a malformed id = %d, want 404", persStatus(err))
	}
	list, _ := a.List(asUser(persUser), nil)
	if list.Body.Tokens[0].Status != "revoked" {
		t.Errorf("status = %q, want revoked", list.Body.Tokens[0].Status)
	}
}

// Rotate replaces the token with the same scopes, starts the old token's 24
// hour grace, refuses a second rotation, and is the owner's alone.
// Kills: the replacement widening the scopes (assertion), a rotation of
// another user's token (assertion: 404), a grace that extends the expiry.
func TestPersonalTokenRotate(t *testing.T) {
	t.Parallel()
	a, store, now := persAPI()
	out, err := a.Create(asUser(persUser), createIn("assistant", []string{db.PersonalScopeReadSessions}, nil))
	if err != nil {
		t.Fatal(err)
	}
	in := &PersonalTokenInput{TokenID: out.Body.Token.ID}
	if _, err := a.Rotate(asUser(persOther), in); persStatus(err) != 404 {
		t.Fatalf("another user rotating = %d, want 404", persStatus(err))
	}
	r, err := a.Rotate(asUser(persUser), in)
	if err != nil {
		t.Fatal(err)
	}
	if r.Body.Token.Name != "assistant-2" || !slices.Equal(r.Body.Token.Scopes, []string{db.PersonalScopeReadSessions}) {
		t.Errorf("replacement = %q %v", r.Body.Token.Name, r.Body.Token.Scopes)
	}
	if want := now.Add(24 * time.Hour); !r.Body.Previous.ExpiresAt.Equal(want) || r.Body.Previous.RotatedAt == nil {
		t.Errorf("previous expires %v rotated %v, want the 24 hour grace", r.Body.Previous.ExpiresAt, r.Body.Previous.RotatedAt)
	}
	if want := now.Add(30 * 24 * time.Hour); !r.Body.Token.ExpiresAt.Equal(want) {
		t.Errorf("replacement expires %v, want the same 30 day lifetime from now", r.Body.Token.ExpiresAt)
	}
	for _, row := range store.rows {
		if row.CreatedBy != persUser || row.Scope != "user" {
			t.Errorf("a rotated row belongs to %q scope %q", row.CreatedBy, row.Scope)
		}
	}
	if _, err := a.Rotate(asUser(persUser), in); persStatus(err) != 409 {
		t.Errorf("rotating twice = %d, want 409", persStatus(err))
	}
	// The second user's own token of the same name does not collide with it.
	if _, err := a.Create(asUser(persOther), createIn("assistant", []string{db.PersonalScopeSendMessages}, nil)); err != nil {
		t.Errorf("another user's same name = %v, want accepted", err)
	}
}

// A rotation never carries a lifetime past the 365 day cap into the
// replacement, even when the old token's lifetime is longer (a clock skew
// between this server and the database, or a row from before the cap).
// Kills: no clamp (assertion: the rotation was refused 422 instead of made).
func TestPersonalTokenRotateClampsTheLifetime(t *testing.T) {
	t.Parallel()
	a, store, now := persAPI()
	secret, row := seedToken(db.TokenScopeUser, pgtype.UUID{}, pgtype.UUID{}, "long", db.CustomTokenRole,
		[]string{db.PersonalScopeReadSessions}, now, now.Add(400*24*time.Hour))
	_ = secret
	row.CreatedBy = persUser
	store.rows = append(store.rows, row)
	r, err := a.Rotate(asUser(persUser), &PersonalTokenInput{TokenID: uuidString(row.ID)})
	if err != nil {
		t.Fatalf("rotating a 400 day token = %v, want the replacement made with the capped lifetime", err)
	}
	if want := now.Add(db.PersonalTokenMaxLifetime); !r.Body.Token.ExpiresAt.Equal(want) {
		t.Errorf("replacement expires %v, want %v (365 days)", r.Body.Token.ExpiresAt, want)
	}
}

// The minting rules themselves, below the API: a personal token is made by its
// user, takes no role, and must expire.
func TestMintPersonalTokenRules(t *testing.T) {
	t.Parallel()
	store := &memPersonalTokens{}
	now := time.Now()
	read := []string{db.PersonalScopeReadSessions}
	mint := func(target db.TokenTarget, role string, perms []string, by string, exp time.Time) error {
		_, _, err := db.MintTokenWith(context.Background(), store, target, "tok", role, perms, by, exp, now)
		return err
	}
	for name, c := range map[string]struct {
		err  error
		want error
	}{
		"made by someone else": {mint(db.UserTokenTarget("u"), "", read, "v", now.Add(time.Hour)), db.ErrProjectTokenCreatedBy},
		"a role":               {mint(db.UserTokenTarget("u"), db.AgentClientRole, nil, "u", now.Add(time.Hour)), db.ErrProjectTokenPermission},
		"no expiry":            {mint(db.UserTokenTarget("u"), "", read, "u", time.Time{}), db.ErrPersonalTokenExpiryRequired},
		"too far":              {mint(db.UserTokenTarget("u"), "", read, "u", now.Add(db.PersonalTokenMaxLifetime+time.Hour)), db.ErrPersonalTokenExpiryTooFar},
		"no user":              {mint(db.TokenTarget{Scope: db.TokenScopeUser}, "", read, "u", now.Add(time.Hour)), db.ErrTokenTarget},
	} {
		if !errors.Is(c.err, c.want) {
			t.Errorf("%s: %v, want %v", name, c.err, c.want)
		}
	}
	if err := mint(db.UserTokenTarget("u"), "", read, "u", now.Add(time.Hour)); err != nil {
		t.Errorf("a valid personal token = %v", err)
	}
}
