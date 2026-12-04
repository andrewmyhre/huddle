package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// A person's own integration connections over the real test Postgres
// (IMM-3002): own-only listing, a cross-user revoke that is a 404 and deletes
// nothing, tokens sealed under the row's own id and in no response, revoke
// deleting the row, and the cascade from the organization's integration. Runs
// only where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestUserIntegrationConnectionsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	const other = "100000000000000000099"
	const access, refresh = "ya29.fake-access-token-do-not-leak", "1//fake-refresh-token-do-not-leak"

	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "user-integ", Name: "U", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	orgAPI := NewOrganizationIntegrationsAPI(pool, box, func() *integrations.Registry {
		r := integrations.NewRegistry()
		if err := r.Register(&fakeIntegration{kind: integrations.KindSlack}); err != nil {
			t.Fatal(err)
		}
		return r
	}(), nil)
	octx := noteAuthScope(noteRequestSession(ctx, &Session{UserID: testSub, Email: "me@example.com"}), db.Scope{Organization: db.OrganizationDomain(org)})
	in := &SetOrganizationIntegrationInput{OrgID: uuidString(org), Kind: integrations.KindSlack}
	in.Body.Config = map[string]any{"workspace": "acme"}
	in.Body.Secrets = map[string]string{"bot_token": fakeToken}
	if _, err := orgAPI.Set(octx, in); err != nil {
		t.Fatal(err)
	}
	integ, err := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindSlack})
	if err != nil {
		t.Fatal(err)
	}

	bind := func(user string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO casbin_rule (ptype, v0, v1, v2) VALUES ('g', $1, 'organization_member', $2)`, user, db.OrganizationDomain(org)); err != nil {
			t.Fatal(err)
		}
	}
	bind(testSub)
	bind(other)
	a := NewUserIntegrationsAPI(pool, box, nil, nil)
	as := func(user string) context.Context {
		return noteRequestSession(ctx, &Session{UserID: user, Email: user + "@example.com"})
	}
	connect := func(user, ext string) UserIntegrationConnection {
		t.Helper()
		c, err := a.ConnectUser(ctx, UserConnectionInput{UserID: user, OrganizationID: org, Kind: integrations.KindSlack, ExternalID: ext,
			Label: ext + "@example.com", Scopes: []string{"chat:write"}, Tokens: ConnectionTokens{Access: access, Refresh: refresh}})
		if err != nil {
			t.Fatalf("connect %s: %v", user, err)
		}
		return c
	}
	mine, theirs := connect(testSub, "me"), connect(other, "them")

	// Each person lists only their own, and no token is in the answer.
	list, err := a.List(as(testSub), nil)
	if err != nil || len(list.Body.Connections) != 1 || list.Body.Connections[0].ID != mine.ID {
		t.Fatalf("list = %+v, %v; want only %s", list, err, mine.ID)
	}
	if c := list.Body.Connections[0]; c.Kind != integrations.KindSlack || c.Label != "me@example.com" || c.Status != ConnectionConnected || len(c.Scopes) != 1 {
		t.Errorf("connection = %+v", c)
	}
	raw, _ := json.Marshal(list.Body)
	rawMine, _ := json.Marshal(mine)
	for _, leak := range []string{access, refresh, "tokens"} {
		if strings.Contains(string(raw), leak) || strings.Contains(string(rawMine), leak) {
			t.Errorf("a response carries %q: %s", leak, raw)
		}
	}
	if l2, _ := a.List(as(other), nil); len(l2.Body.Connections) != 1 || l2.Body.Connections[0].ID != theirs.ID {
		t.Errorf("the other user's list = %+v", l2)
	}
	if l3, _ := a.List(as("nobody"), nil); len(l3.Body.Connections) != 0 {
		t.Errorf("a stranger's list = %+v", l3)
	}

	// The tokens are stored sealed, bound to their own row.
	row, err := q.GetUserIntegrationConnection(ctx, sqlc.GetUserIntegrationConnectionParams{UserID: testSub, IntegrationID: integ.ID})
	if err != nil || strings.Contains(string(row.TokensCiphertext), access) {
		t.Fatalf("stored row = %+v, %v", row, err)
	}
	if _, err := box.Open(row.TokensCiphertext, userIntegrationAAD(row.ID, userIntegrationColTokens)); err != nil {
		t.Errorf("the box does not open under its own row: %v", err)
	}
	otherRow, _ := q.GetUserIntegrationConnection(ctx, sqlc.GetUserIntegrationConnectionParams{UserID: other, IntegrationID: integ.ID})
	if _, err := box.Open(row.TokensCiphertext, userIntegrationAAD(otherRow.ID, userIntegrationColTokens)); err == nil {
		t.Error("a box copied to another row's id opened")
	}
	if _, err := box.Open(row.TokensCiphertext, userIntegrationAAD(row.ID, integrationColSecrets)); err == nil {
		t.Error("the tokens box opened under another column")
	}
	if tok, err := a.OpenTokens(ctx, testSub, integ.ID); err != nil || tok.Access != access || tok.Refresh != refresh {
		t.Errorf("open tokens = %+v, %v", tok, err)
	}

	// A second connect replaces the first, keeps the row id, and the new
	// tokens are the ones that open.
	again, err := a.ConnectUser(ctx, UserConnectionInput{UserID: testSub, OrganizationID: org, Kind: integrations.KindSlack, ExternalID: "me2",
		Label: "me2@example.com", Tokens: ConnectionTokens{Access: "second-access-token", Refresh: "second-refresh-token"}})
	if err != nil || again.ID != mine.ID || again.Label != "me2@example.com" {
		t.Errorf("reconnect = %+v, %v, want id %s", again, err, mine.ID)
	}
	if tok, err := a.OpenTokens(ctx, testSub, integ.ID); err != nil || tok.Access != "second-access-token" || tok.Refresh != "second-refresh-token" {
		t.Errorf("tokens after a reconnect = %+v, %v; want the second set", tok, err)
	}

	// Many connects at once for one person and integration all succeed, and the
	// stored box opens as one of the submitted sets.
	racer := "100000000000000000077"
	bind(racer)
	const racers = 24
	var wg sync.WaitGroup
	errs := make([]error, racers)
	for i := range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = a.ConnectUser(ctx, UserConnectionInput{UserID: racer, OrganizationID: org, Kind: integrations.KindSlack, ExternalID: "racer",
				Tokens: ConnectionTokens{Access: fmt.Sprintf("racer-access-%d", i)}})
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("concurrent connect %d: %v", i, err)
		}
	}
	if tok, err := a.OpenTokens(ctx, racer, integ.ID); err != nil || !strings.HasPrefix(tok.Access, "racer-access-") {
		t.Errorf("tokens after concurrent connects = %+v, %v; want one of the submitted sets", tok, err)
	}

	// A person who is not bound in the organization cannot connect.
	if _, err := a.ConnectUser(ctx, UserConnectionInput{UserID: "100000000000000000555", OrganizationID: org, Kind: integrations.KindSlack, ExternalID: "x",
		Tokens: ConnectionTokens{Access: access}}); !errors.Is(err, ErrNotOrganizationMember) {
		t.Errorf("connect by a non-member = %v, want ErrNotOrganizationMember", err)
	}
	// A removed member's tokens stop opening, and come back with the binding;
	// the row stays listed so it can be revoked.
	if _, err := pool.Exec(ctx, `DELETE FROM casbin_rule WHERE ptype = 'g' AND v0 = $1`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := a.OpenTokens(ctx, other, integ.ID); !errors.Is(err, ErrNoConnection) {
		t.Errorf("tokens of a removed member = %v, want ErrNoConnection", err)
	}
	if l, _ := a.List(as(other), nil); len(l.Body.Connections) != 1 {
		t.Errorf("a removed member's list = %+v, want the row still shown", l)
	}
	bind(other)
	if _, err := a.OpenTokens(ctx, other, integ.ID); err != nil {
		t.Errorf("tokens after the binding came back = %v", err)
	}
	// A disabled integration's connections do not open.
	if _, err := pool.Exec(ctx, `UPDATE organization_integrations SET enabled = false WHERE id = $1`, integ.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.OpenTokens(ctx, other, integ.ID); !errors.Is(err, ErrNoConnection) {
		t.Errorf("tokens of a disabled integration = %v, want ErrNoConnection", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE organization_integrations SET enabled = true WHERE id = $1`, integ.ID); err != nil {
		t.Fatal(err)
	}

	// Revoking another person's connection is a 404 and deletes nothing.
	_, err = a.Revoke(as(testSub), &RevokeUserIntegrationInput{ConnectionID: theirs.ID})
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
		t.Errorf("cross-user revoke = %v, want 404", err)
	}
	if _, err := q.GetUserIntegrationConnection(ctx, sqlc.GetUserIntegrationConnectionParams{UserID: other, IntegrationID: integ.ID}); err != nil {
		t.Errorf("the other user's connection did not survive: %v", err)
	}
	// So is an id that does not exist, and one that is not an id.
	for _, id := range []string{"00000000-0000-4000-8000-000000000001", "nope"} {
		if _, err := a.Revoke(as(testSub), &RevokeUserIntegrationInput{ConnectionID: id}); !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
			t.Errorf("revoke %q = %v, want 404", id, err)
		}
	}

	// Revoking one's own deletes the row and its sealed tokens.
	if _, err := a.Revoke(as(testSub), &RevokeUserIntegrationInput{ConnectionID: mine.ID}); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := q.GetUserIntegrationConnection(ctx, sqlc.GetUserIntegrationConnectionParams{UserID: testSub, IntegrationID: integ.ID}); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the row survived a revoke: %v", err)
	}
	if _, err := a.OpenTokens(ctx, testSub, integ.ID); !errors.Is(err, ErrNoConnection) {
		t.Errorf("tokens after a revoke = %v, want ErrNoConnection", err)
	}
	if _, err := a.Revoke(as(testSub), &RevokeUserIntegrationInput{ConnectionID: mine.ID}); !errors.As(err, &se) || se.GetStatus() != http.StatusNotFound {
		t.Errorf("a second revoke = %v, want 404", err)
	}

	// A connect for an integration the organization has not installed is refused.
	if _, err := a.ConnectUser(ctx, UserConnectionInput{UserID: testSub, OrganizationID: org, Kind: integrations.KindGoogle, ExternalID: "x",
		Tokens: ConnectionTokens{Access: access}}); !errors.Is(err, ErrNoUserIntegration) {
		t.Errorf("connect without an integration = %v", err)
	}

	// Removing the organization's integration removes everyone's connection.
	if _, err := orgAPI.Delete(octx, &OrganizationIntegrationInput{OrgID: uuidString(org), Kind: integrations.KindSlack}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM user_integration_connections WHERE integration_id = $1`, integ.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d connections after the integration was deleted, want 0 (%v)", n, err)
	}
}
