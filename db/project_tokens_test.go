package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

func tokenUUID(t *testing.T, b byte) pgtype.UUID {
	t.Helper()
	var u pgtype.UUID
	u.Bytes[0], u.Bytes[6], u.Bytes[8], u.Valid = b, 0x40, 0x80, true
	return u
}

// TestProjectTokenSecretShape: a minted secret is hgo_ and 43 base64url
// characters (32 bytes), every one differs, and the shape check refuses a
// secret one character short, one with padding, one with a standard-base64
// character and one without the prefix.
func TestProjectTokenSecretShape(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for i := 0; i < 50; i++ {
		s, err := NewProjectTokenSecret()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(s, "hgo_") || len(s) != 4+43 || !ValidProjectTokenShape(s) {
			t.Fatalf("minted %d chars, prefix %q, valid %v", len(s), s[:4], ValidProjectTokenShape(s))
		}
		if seen[s] {
			t.Fatal("two minted secrets are equal")
		}
		seen[s] = true
	}
	s, _ := NewProjectTokenSecret()
	body := s[4:]
	for name, bad := range map[string]string{
		"short":      s[:len(s)-1],
		"padded":     s[:len(s)-1] + "=",
		"std base64": "hgo_+" + body[1:],
		"no prefix":  "xyz_" + body,
		"empty":      "",
	} {
		if ValidProjectTokenShape(bad) {
			t.Errorf("%s secret passes the shape check", name)
		}
	}
	if got, want := HashProjectToken(s), sha256.Sum256([]byte(s)); !bytes.Equal(got, want[:]) {
		t.Error("HashProjectToken is not the SHA-256 of the whole secret")
	}
}

// TestProjectTokenUsable pins each refusal: revoked, expired, and an expiry
// of exactly now (passed), while a future or absent expiry is usable.
func TestProjectTokenUsable(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ts := func(d time.Duration) pgtype.Timestamptz { return pgtype.Timestamptz{Time: now.Add(d), Valid: true} }
	cases := []struct {
		name string
		row  sqlc.ProjectToken
		want bool
		why  string
	}{
		{"fresh", sqlc.ProjectToken{}, true, ""},
		{"future expiry", sqlc.ProjectToken{ExpiresAt: ts(time.Minute)}, true, ""},
		{"revoked", sqlc.ProjectToken{RevokedAt: ts(-time.Minute)}, false, "revoked"},
		{"expired", sqlc.ProjectToken{ExpiresAt: ts(-time.Minute)}, false, "expired"},
		{"expires now", sqlc.ProjectToken{ExpiresAt: ts(0)}, false, "expired"},
	}
	for _, c := range cases {
		if ok, why := ProjectTokenUsable(c.row, now); ok != c.want || why != c.why {
			t.Errorf("%s: usable %v (%q), want %v (%q)", c.name, ok, why, c.want, c.why)
		}
	}
}

// TestMintProjectTokenStorage mints a token into Postgres and proves: the
// secret is found by its hash, only the hash is stored (no column of the
// row holds the secret or its random part), the row holds the Agent Client
// role and the creator, the name is unique in its project but not across
// projects, a bad name, an empty creator and a past expiry are refused
// before writing, last_used_at is written at most once a minute, and a
// revoke touches only its own project's live token.
func TestMintProjectTokenStorage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	p1, p2 := tokenUUID(t, 1), tokenUUID(t, 2)
	newProject(t, pool, p1, "p1")
	newProject(t, pool, p2, "p2")
	now := time.Now()

	secret, row, err := MintProjectToken(ctx, q, p1, "acme-app", "", "u1", now.Add(time.Hour), now)
	if err != nil {
		t.Fatalf("mint: %v", err)
	}
	if row.Role != AgentClientRole || row.CreatedBy != "u1" || row.Name != "acme-app" || row.ProjectID != p1 ||
		!row.ExpiresAt.Valid || row.LastUsedAt.Valid || row.RevokedAt.Valid {
		t.Errorf("row = %+v", row)
	}
	got, err := q.GetProjectTokenBySecret(ctx, HashProjectToken(secret))
	if err != nil || got.ID != row.ID {
		t.Fatalf("lookup by hash = %+v, %v", got, err)
	}
	if _, err := q.GetProjectTokenBySecret(ctx, HashProjectToken(secret+"x")); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("lookup of another secret = %v, want no rows", err)
	}
	var stored string
	if err := pool.QueryRow(ctx, `SELECT row_to_json(t)::text FROM project_tokens t WHERE id = $1`, row.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(stored, secret) || strings.Contains(stored, secret[4:]) || strings.Contains(stored, secret[4:20]) {
		t.Error("the secret is stored in plaintext")
	}

	if _, _, err := MintProjectToken(ctx, q, p1, "acme-app", "", "u1", time.Time{}, now); err == nil {
		t.Error("a second acme-app in the same project was minted")
	}
	if _, _, err := MintProjectToken(ctx, q, p2, "acme-app", "", "u1", time.Time{}, now); err != nil {
		t.Errorf("acme-app in another project: %v", err)
	}
	if _, wide, err := MintProjectToken(ctx, q, p2, "wide", ProjectAgentClientRole, "u1", time.Time{}, now); err != nil || wide.Role != ProjectAgentClientRole {
		t.Errorf("wide token = %q, %v; want role %q", wide.Role, err, ProjectAgentClientRole)
	}
	// The table's role check accepts the import role (migration 000011).
	if _, fw, err := MintProjectToken(ctx, q, p2, "importer", ProjectFilesWriterRole, "u1", time.Time{}, now); err != nil || fw.Role != ProjectFilesWriterRole {
		t.Errorf("files writer token = %q, %v; want role %q", fw.Role, err, ProjectFilesWriterRole)
	}
	for name, try := range map[string]func() error{
		"bad name": func() error {
			_, _, err := MintProjectToken(ctx, q, p1, "Role Up", "", "u1", time.Time{}, now)
			return err
		},
		"empty creator": func() error { _, _, err := MintProjectToken(ctx, q, p1, "x", "", "", time.Time{}, now); return err },
		"past expiry": func() error {
			_, _, err := MintProjectToken(ctx, q, p1, "y", "", "u1", now.Add(-time.Second), now)
			return err
		},
	} {
		if try() == nil {
			t.Errorf("%s was minted", name)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_tokens`).Scan(&n); err != nil || n != 4 {
		t.Errorf("tokens stored = %d (%v), want 4", n, err)
	}

	// The table refuses a role other than Agent Client even past the Go code.
	if _, err := q.CreateProjectToken(ctx, sqlc.CreateProjectTokenParams{
		ID: tokenUUID(t, 9), Scope: string(TokenScopeProject), ProjectID: p1, Name: "admin", SecretSha256: HashProjectToken("z"),
		Role: AdminRole, CreatedBy: "u1",
	}); err == nil {
		t.Error("a token with the Admin role was stored")
	}

	touch := func(want int64) {
		t.Helper()
		if got, err := q.TouchProjectToken(ctx, row.ID); err != nil || got != want {
			t.Errorf("touch = %d (%v), want %d", got, err, want)
		}
	}
	touch(1)
	touch(0)
	if _, err := pool.Exec(ctx, `UPDATE project_tokens SET last_used_at = now() - interval '61 seconds' WHERE id = $1`, row.ID); err != nil {
		t.Fatal(err)
	}
	touch(1)

	if got, err := q.RevokeProjectToken(ctx, sqlc.RevokeProjectTokenParams{ID: row.ID, ProjectID: p2}); err != nil || got != 0 {
		t.Errorf("revoke through another project = %d (%v), want 0", got, err)
	}
	if got, err := q.RevokeProjectToken(ctx, sqlc.RevokeProjectTokenParams{ID: row.ID, ProjectID: p1}); err != nil || got != 1 {
		t.Errorf("revoke = %d (%v), want 1", got, err)
	}
	if got, err := q.RevokeProjectToken(ctx, sqlc.RevokeProjectTokenParams{ID: row.ID, ProjectID: p1}); err != nil || got != 0 {
		t.Errorf("second revoke = %d (%v), want 0", got, err)
	}
	got, err = q.GetProjectTokenBySecret(ctx, HashProjectToken(secret))
	if err != nil || !got.RevokedAt.Valid {
		t.Errorf("after revoke = %+v, %v", got, err)
	}
	if ok, _ := ProjectTokenUsable(got, time.Now()); ok {
		t.Error("a revoked token is usable")
	}

	// Deleting the project takes its tokens.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, p1); err != nil {
		t.Fatal(err)
	}
	if _, err := q.GetProjectTokenBySecret(ctx, HashProjectToken(secret)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("token of a deleted project = %v, want no rows", err)
	}
}

// TestConversationMessageCreatedBy: a message stores and lists who sent it.
func TestConversationMessageCreatedBy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	p, c := tokenUUID(t, 1), tokenUUID(t, 3)
	newProject(t, pool, p, "p1")
	createConversation(t, q, pool, c, p, "running")
	for i, by := range []string{"token:acme-app", "u1"} {
		// Through #72's generation fence: a new conversation is generation 1.
		if n, err := q.InsertSessionMessage(ctx, sqlc.InsertSessionMessageParams{
			SessionID: c, Generation: 1, N: int32(i + 1), PromptID: "x", Prompt: "y",
			SentAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}, CreatedBy: by,
		}); err != nil || n != 1 {
			t.Fatalf("insert message %d = %d rows, %v; want 1", i+1, n, err)
		}
	}
	ms, err := q.ListSessionMessages(ctx, c)
	if err != nil || len(ms) != 2 || ms[0].CreatedBy != "token:acme-app" || ms[1].CreatedBy != "u1" {
		t.Errorf("messages = %+v, %v", ms, err)
	}
}

// TestTokenRolesGrantOnlyConversations: through the enforcer's own policy,
// out of every permission any role grants, Agent Client grants exactly
// AgentConversations Create and ReadOwn and AgentMessages CreateOwn and
// ReadOwn and Requests ReadOwn and PatchOwn (IMM-2024), and Project Agent Client exactly AgentConversations Create and
// Read and AgentMessages Create and Read. AuthorizeRole refuses a name that
// is not a role, and the mint refuses a role a token may not hold.
func TestTokenRolesGrantOnlyConversations(t *testing.T) {
	t.Parallel()
	pool := conversationPool(t)
	e := mustEnforcer(t, pool, "")
	universe := map[string]bool{}
	for _, perms := range RolePermissions() {
		for _, p := range perms {
			universe[p] = true
		}
	}
	for role, want := range map[string]map[string]bool{
		AgentClientRole: {
			"AgentConversations: Create": true, "AgentConversations: ReadOwn": true,
			"AgentMessages: CreateOwn": true, "AgentMessages: ReadOwn": true,
			"Requests: ReadOwn": true, "Requests: PatchOwn": true,
		},
		ProjectAgentClientRole: {
			"AgentConversations: Create": true, "AgentConversations: Read": true,
			"AgentMessages: Create": true, "AgentMessages: Read": true,
		},
		ProjectFilesWriterRole: {
			"ProjectFiles: Read": true, "ProjectFiles: Create": true, "ProjectFiles: Patch": true,
		},
	} {
		granted := 0
		for p := range universe {
			res, act, _ := strings.Cut(p, ": ")
			ok, err := AuthorizeRole(e, role, res, act)
			if err != nil {
				t.Fatal(err)
			}
			if ok != want[p] {
				t.Errorf("%s %s = %v, want %v", role, p, ok, want[p])
			}
			if ok {
				granted++
			}
		}
		if granted != len(want) {
			t.Errorf("%s grants %d of %d permissions, want %d", role, granted, len(universe), len(want))
		}
	}
	if _, _, err := MintProjectToken(context.Background(), sqlc.New(pool), tokenUUID(t, 1), "x", "Contributor", "u1", time.Time{}, time.Now()); !errors.Is(err, ErrProjectTokenRole) {
		t.Errorf("mint with the Contributor role = %v, want ErrProjectTokenRole", err)
	}
	if ok, err := AuthorizeRole(e, "token:acme-app", "AgentConversations", "Read"); ok || err == nil {
		t.Errorf("AuthorizeRole of a non-role = %v, %v; want a refusal with an error", ok, err)
	}
	// A token holds no binding, so it can never sign in or list roles.
	if bound, _ := HasRoleBinding(e, "token:acme-app"); bound {
		t.Error("a token subject has a role binding")
	}
}

// TestListConversationsByCreator: with created_by set the list holds only
// that creator's conversations, filtered before LIMIT and OFFSET, so the
// first page of one is the creator's oldest-touched conversation even with
// newer ones from others; null lists everyone's.
func TestListConversationsByCreator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := conversationPool(t)
	q := sqlc.New(pool)
	p := tokenUUID(t, 1)
	newProject(t, pool, p, "p1")
	mine := tokenUUID(t, 10)
	for i, by := range []string{"token:narrow", "u1", "token:other"} {
		id := tokenUUID(t, byte(10+i))
		if _, err := q.CreateSession(ctx, sqlc.CreateSessionParams{
			ID: id, ProjectID: p, CreatedBy: by, HarnessKind: "h", ProviderName: "p", Model: "m", Status: "idle",
		}); err != nil {
			t.Fatal(err)
		}
		// Each later one is touched later, so it lists first.
		if _, err := pool.Exec(ctx, `UPDATE sessions SET updated_at = now() + make_interval(secs => $2) WHERE id = $1`, id, i); err != nil {
			t.Fatal(err)
		}
	}
	list := func(by pgtype.Text, limit int32) []pgtype.UUID {
		t.Helper()
		rows, err := q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{ProjectID: p, CreatedBy: by, RowLimit: limit})
		if err != nil {
			t.Fatal(err)
		}
		return idsFromConversations(rows)
	}
	if got := list(pgtype.Text{String: "token:narrow", Valid: true}, 1); len(got) != 1 || got[0] != mine {
		t.Errorf("first page of token:narrow = %v, want only its own", got)
	}
	if got := list(pgtype.Text{String: "token:narrow", Valid: true}, 10); len(got) != 1 {
		t.Errorf("token:narrow = %d conversations, want 1", len(got))
	}
	if got := list(pgtype.Text{}, 10); len(got) != 3 {
		t.Errorf("unfiltered = %d conversations, want 3", len(got))
	}
}
