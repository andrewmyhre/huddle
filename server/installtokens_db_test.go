package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

// The install token routes over the real test Postgres (IMM-2840): the three
// queries (list, read, revoke) only ever see scope = 'install', the unique
// name index answers 409, and the table's own CHECKs agree with the API. The
// rules themselves are pinned in installtokens_test.go on an in-memory store.

const (
	itdbAdmin = "810000000000000000001"
	itdbOrg   = "a9000000-0000-4000-8000-0000000000a1"
	itdbProj  = "a9000000-0000-4000-8000-0000000000a2"
)

func TestInstallTokensOverPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(ctx, pool, itdbAdmin)
	if err != nil {
		t.Fatal(err)
	}
	q := sqlc.New(pool)
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: mustUUID(t, itdbOrg), Slug: "itdb", Name: "itdb", CreatedBy: itdbAdmin}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: mustUUID(t, itdbProj), Slug: "itdb-p", Name: "p", CreatedBy: itdbAdmin, OrganizationID: mustUUID(t, itdbOrg)}); err != nil {
		t.Fatal(err)
	}
	sessions := newMemStore()
	sessions.data[sessionFor(itdbAdmin)] = map[string]string{sessionSub: itdbAdmin}
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	api := NewInstallTokenAPI(q, zap.NewNop()).WithAuthorizer(authz)
	r := NewRouter("t", "0").WithAuth(sessions, authz).WithTokens(q, authz)
	post := op(http.MethodPost, AdminTokensPath, Permission{Resource: InstallTokens, Verb: Create})
	post.DefaultStatus = http.StatusCreated
	for _, err := range []error{
		Register(r, op(http.MethodGet, AdminTokensPath, Permission{Resource: InstallTokens, Verb: Read}), api.List),
		Register(r, post, api.Create),
		Register(r, op(http.MethodDelete, AdminTokenPath, Permission{Resource: InstallTokens, Verb: Delete}), api.Revoke),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	h := mustBuild(t, r, zap.NewNop())
	do := func(method, path, body string) (int, string) {
		rec := serveJSON(h, method, path, body, func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: SessionCookie, Value: sessionFor(itdbAdmin)})
		})
		return rec.Code, rec.Body.String()
	}
	now := time.Now()
	body := func(name string) string {
		b, _ := json.Marshal(map[string]any{"name": name, "permissions": []string{"Users: Read", "Organizations: Read"}, "expires_at": now.Add(48 * time.Hour).UTC().Format(time.RFC3339)})
		return string(b)
	}
	// Tokens of the other two scopes, which no install route may list or touch.
	_, projTok, err := db.MintTokenWith(ctx, q, db.ProjectTokenTarget(mustUUID(t, itdbProj)), "shared-name", "", nil, itdbAdmin, time.Time{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.MintTokenWith(ctx, q, db.OrganizationTokenTarget(mustUUID(t, itdbOrg)), "shared-name", "", nil, itdbAdmin, time.Time{}, now); err != nil {
		t.Fatal(err)
	}

	code, out := do(http.MethodPost, AdminTokensPath, body("shared-name"))
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s (a project and an organization token of the same name must not collide)", code, out)
	}
	var created createdInstall
	if err := json.Unmarshal([]byte(out), &created); err != nil {
		t.Fatal(err)
	}
	if code, out := do(http.MethodPost, AdminTokensPath, body("shared-name")); code != http.StatusConflict {
		t.Errorf("duplicate install name = %d %s, want 409", code, out)
	}

	code, out = do(http.MethodGet, AdminTokensPath, "")
	var list struct {
		Tokens []InstallToken `json:"tokens"`
	}
	if code != http.StatusOK || json.Unmarshal([]byte(out), &list) != nil || len(list.Tokens) != 1 || list.Tokens[0].ID != created.Token.ID {
		t.Fatalf("list = %d %s, want only the install token", code, out)
	}
	if list.Tokens[0].Role != db.CustomTokenRole || strings.Join(list.Tokens[0].Permissions, ",") != "Organizations: Read,Users: Read" {
		t.Errorf("listed token = %+v", list.Tokens[0])
	}

	// Another scope's id is not an install token.
	if code, out := do(http.MethodDelete, AdminTokensPath+"/"+uuidString(projTok.ID), ""); code != http.StatusNotFound {
		t.Errorf("revoking a project token through the install route = %d %s, want 404", code, out)
	}
	if got, err := q.GetProjectTokenBySecret(ctx, projTok.SecretSha256); err != nil || got.RevokedAt.Valid {
		t.Errorf("the project token was revoked or lost: %+v %v", got, err)
	}

	if code, out := do(http.MethodDelete, AdminTokensPath+"/"+created.Token.ID, ""); code != http.StatusNoContent {
		t.Fatalf("revoke = %d %s", code, out)
	}
	first, err := q.GetInstallToken(ctx, mustUUID(t, created.Token.ID))
	if err != nil || !first.RevokedAt.Valid {
		t.Fatalf("revoked row = %+v %v", first, err)
	}
	if code, _ := do(http.MethodDelete, AdminTokensPath+"/"+created.Token.ID, ""); code != http.StatusNoContent {
		t.Errorf("second revoke = %d, want 204", code)
	}
	again, _ := q.GetInstallToken(ctx, mustUUID(t, created.Token.ID))
	if !again.RevokedAt.Time.Equal(first.RevokedAt.Time) {
		t.Errorf("revoked_at moved from %v to %v", first.RevokedAt.Time, again.RevokedAt.Time)
	}
	// A revoked token keeps its name.
	if code, out := do(http.MethodPost, AdminTokensPath, body("shared-name")); code != http.StatusConflict {
		t.Errorf("name of a revoked token = %d %s, want 409", code, out)
	}
}
