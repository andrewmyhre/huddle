package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// The per-level config over the real test Postgres (IMM-3025): a fake kind
// that lists all four levels, the project and user rows, their sealing under
// their own domain strings, the cascades, and the migration's columns. Runs
// only where HUDDLE_TEST_DATABASE_URL is set (CI).

const userPat = "fake-user-pat-do-not-leak-0005"

func levelErrStatus(err error) int {
	if se, ok := err.(huma.StatusError); ok {
		return se.GetStatus()
	}
	return 0
}

func TestIntegrationLevelsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, _ := newUUID()
	proj, _ := newUUID()
	proj2, _ := newUUID()
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "levels-a", Name: "A", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: proj, Slug: "levels-p", Name: "p", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateProject(ctx, sqlc.CreateProjectParams{ID: proj2, Slug: "levels-p2", Name: "p2", CreatedBy: testSub, OrganizationID: org}); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := integrations.NewRegistry()
	for _, i := range []integrations.Integration{
		&fakeIntegration{kind: integrations.KindSlack, schemas: allLevelSchemas()},
		&fakeIntegration{kind: integrations.KindEmail}, // org level only
	} {
		if err := reg.Register(i); err != nil {
			t.Fatal(err)
		}
	}
	orgAPI := NewOrganizationIntegrationsAPI(pool, box, reg, nil)
	projAPI := NewProjectIntegrationsAPI(pool, box, reg, nil)
	userAPI := NewUserIntegrationsAPI(pool, box, reg, nil)
	sctx := noteAuthScope(noteRequestSession(ctx, &Session{UserID: testSub, Email: "me@example.com"}), db.Scope{Organization: db.OrganizationDomain(org)})

	install := func(kind string) {
		t.Helper()
		in := &SetOrganizationIntegrationInput{OrgID: uuidString(org), Kind: kind}
		in.Body.Config = map[string]any{"workspace": "acme"}
		in.Body.Secrets = map[string]string{"bot_token": fakeToken}
		if _, err := orgAPI.Set(sctx, in); err != nil {
			t.Fatalf("install %s: %v", kind, err)
		}
	}
	install(integrations.KindSlack)
	install(integrations.KindEmail)
	integ, err := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: org, Kind: integrations.KindSlack})
	if err != nil {
		t.Fatal(err)
	}

	// Project level.
	setProjOf := func(p pgtype.UUID, c map[string]any, s map[string]string) (*ProjectIntegrationConfigOutput, error) {
		in := &SetProjectIntegrationConfigInput{ProjectID: uuidString(p), Kind: integrations.KindSlack}
		in.Body.Config, in.Body.Secrets = c, s
		return projAPI.SetConfig(sctx, in)
	}
	setProj := func(c map[string]any, s map[string]string) (*ProjectIntegrationConfigOutput, error) {
		return setProjOf(proj, c, s)
	}
	if _, err := setProj(map[string]any{"channel_prefix": "way-too-long-for-it"}, map[string]string{"api_key": projectKey}); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("an invalid project config = %v, want 422", err)
	}
	out, err := setProj(map[string]any{"channel_prefix": "eng-", "retries": 2}, map[string]string{"api_key": projectKey})
	if err != nil {
		t.Fatalf("project config: %v", err)
	}
	if raw, _ := json.Marshal(out.Body); strings.Contains(string(raw), projectKey) || strings.Join(out.Body.SecretsSet, ",") != "api_key" {
		t.Errorf("project answer = %s", raw)
	}
	prow, err := q.GetProjectIntegrationConfig(ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: proj, IntegrationID: integ.ID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(prow.SecretsCiphertext), projectKey) || strings.Contains(string(prow.Config), projectKey) {
		t.Error("the project secret is stored in the clear")
	}
	if m, err := openMap(box, projectIntegrationAAD(prow.ID, projectIntegrationColSecrets), prow.SecretsCiphertext); err != nil || m["api_key"] != projectKey {
		t.Errorf("project box = %v %v", m, err)
	}
	// Kept across a save that leaves it out.
	if _, err := setProj(map[string]any{"channel_prefix": "ops-"}, nil); err != nil {
		t.Fatal(err)
	}
	prow, _ = q.GetProjectIntegrationConfig(ctx, sqlc.GetProjectIntegrationConfigParams{ProjectID: proj, IntegrationID: integ.ID})
	if m, _ := openMap(box, projectIntegrationAAD(prow.ID, projectIntegrationColSecrets), prow.SecretsCiphertext); m["api_key"] != projectKey {
		t.Errorf("the project secret was not kept: %v", m)
	}
	list, err := projAPI.List(sctx, &ProjectIntegrationsInput{ProjectID: uuidString(proj)})
	if err != nil || len(list.Body.Configurable) != 1 || list.Body.Configurable[0].Kind != "slack" || !list.Body.Configurable[0].Configured {
		t.Fatalf("list configurable = %+v %v", list, err)
	}
	if _, err := setProjOf(proj2, map[string]any{"channel_prefix": "p2-"}, map[string]string{"api_key": projectKey}); err != nil {
		t.Fatalf("second project: %v", err)
	}
	// email lists no project level.
	in := &SetProjectIntegrationConfigInput{ProjectID: uuidString(proj), Kind: integrations.KindEmail}
	if _, err := projAPI.SetConfig(sctx, in); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a kind without a project level = %v, want 422", err)
	}

	// User level.
	const other = "100000000000000000099"
	for _, u := range []string{testSub, other} {
		if _, err := pool.Exec(ctx, `INSERT INTO casbin_rule (ptype, v0, v1, v2) VALUES ('g', $1, 'organization_member', $2)`, u, db.OrganizationDomain(org)); err != nil {
			t.Fatal(err)
		}
	}
	connect := func(user, kind string) UserIntegrationConnection {
		t.Helper()
		c, err := userAPI.ConnectUser(ctx, UserConnectionInput{UserID: user, OrganizationID: org, Kind: kind, ExternalID: "x-" + user,
			Label: user + "@example.com", Tokens: ConnectionTokens{Access: "access-token-xyz"}})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	mine, theirs, mineEmail := connect(testSub, integrations.KindSlack), connect(other, integrations.KindSlack), connect(testSub, integrations.KindEmail)
	as := func(user string) context.Context {
		return noteRequestSession(ctx, &Session{UserID: user, Email: user + "@example.com"})
	}
	setUser := func(user, id string, c map[string]any, s map[string]string) (*UserIntegrationConfigOutput, error) {
		in := &SetUserIntegrationConfigInput{ConnectionID: id}
		in.Body.Config, in.Body.Secrets = c, s
		return userAPI.SetConfig(as(user), in)
	}
	if _, err := setUser(testSub, mine.ID, map[string]any{"display": "way-too-long-name"}, nil); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("an invalid user config = %v, want 422", err)
	}
	if _, err := setUser(testSub, mine.ID, map[string]any{"pat": "x"}, nil); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a secret in config = %v, want 422", err)
	}
	uout, err := setUser(testSub, mine.ID, map[string]any{"display": "me"}, map[string]string{"pat": userPat})
	if err != nil {
		t.Fatal(err)
	}
	if raw, _ := json.Marshal(uout.Body); strings.Contains(string(raw), userPat) || strings.Join(uout.Body.SecretsSet, ",") != "pat" {
		t.Errorf("user answer = %s", raw)
	}
	// Another person's connection id is the same 404 as one that does not exist.
	if _, err := setUser(other, mine.ID, map[string]any{"display": "x"}, nil); levelErrStatus(err) != http.StatusNotFound {
		t.Errorf("another person's connection = %v, want 404", err)
	}
	if _, err := setUser(testSub, "00000000-0000-4000-8000-000000000000", nil, nil); levelErrStatus(err) != http.StatusNotFound {
		t.Errorf("a missing connection = %v, want 404", err)
	}
	// A kind that does not list the user level.
	if _, err := setUser(testSub, mineEmail.ID, nil, nil); levelErrStatus(err) != http.StatusUnprocessableEntity {
		t.Errorf("a kind without a user level = %v, want 422", err)
	}
	row, err := q.GetUserIntegrationConnection(ctx, sqlc.GetUserIntegrationConnectionParams{UserID: testSub, IntegrationID: integ.ID})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(row.ConfigSecretsCiphertext), userPat) || strings.Contains(string(row.Config), userPat) {
		t.Error("the user secret is stored in the clear")
	}
	if m, err := openMap(box, userIntegrationAAD(row.ID, userIntegrationColConfigSecrets), row.ConfigSecretsCiphertext); err != nil || m["pat"] != userPat {
		t.Errorf("user box = %v %v", m, err)
	}
	for name, aad := range map[string][]byte{
		"the tokens column":     userIntegrationAAD(row.ID, userIntegrationColTokens),
		"the org domain":        integrationAAD(row.ID, integrationColSecrets),
		"the project domain":    projectIntegrationAAD(row.ID, projectIntegrationColSecrets),
		"another connection id": userIntegrationAAD(uuidOf(t, theirs.ID), userIntegrationColConfigSecrets),
	} {
		if _, err := box.Open(row.ConfigSecretsCiphertext, aad); err == nil {
			t.Errorf("the user config box opened under %s", name)
		}
	}
	// A save leaving the secret out keeps it; a reconnect keeps config and box.
	if _, err := setUser(testSub, mine.ID, map[string]any{"display": "me2"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := userAPI.ConnectUser(ctx, UserConnectionInput{UserID: testSub, OrganizationID: org, Kind: integrations.KindSlack, ExternalID: "again",
		Label: "again", Tokens: ConnectionTokens{Access: "second-access-token"}}); err != nil {
		t.Fatal(err)
	}
	row, _ = q.GetUserIntegrationConnection(ctx, sqlc.GetUserIntegrationConnectionParams{UserID: testSub, IntegrationID: integ.ID})
	if m, _ := openMap(box, userIntegrationAAD(row.ID, userIntegrationColConfigSecrets), row.ConfigSecretsCiphertext); m["pat"] != userPat || !strings.Contains(string(row.Config), "me2") {
		t.Errorf("after a keep and a reconnect: %v %s", m, row.Config)
	}
	if tok, err := userAPI.OpenTokens(ctx, testSub, integ.ID); err != nil || tok.Access != "second-access-token" {
		t.Errorf("tokens = %+v %v", tok, err)
	}
	// A person no longer bound in the organization cannot save config (their row
	// stays so they can revoke it), as OpenTokens refuses their tokens.
	if _, err := pool.Exec(ctx, `DELETE FROM casbin_rule WHERE ptype = 'g' AND v0 = $1`, other); err != nil {
		t.Fatal(err)
	}
	if _, err := setUser(other, theirs.ID, map[string]any{"display": "x"}, nil); levelErrStatus(err) != http.StatusForbidden {
		t.Errorf("a removed member's save = %v, want 403", err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO casbin_rule (ptype, v0, v1, v2) VALUES ('g', $1, 'organization_member', $2)`, other, db.OrganizationDomain(org)); err != nil {
		t.Fatal(err)
	}
	// A box that does not open is reported on its row; the list still answers.
	if _, err := pool.Exec(ctx, `UPDATE user_integration_connections SET config_secrets_ciphertext = '\x00' WHERE id = $1`, uuidOf(t, theirs.ID)); err != nil {
		t.Fatal(err)
	}
	if l2, err := userAPI.List(as(other), nil); err != nil || len(l2.Body.Connections) != 1 || !l2.Body.Connections[0].SecretsError || len(l2.Body.Connections[0].SecretsSet) != 0 {
		t.Errorf("the list with one unreadable box = %+v, %v", l2, err)
	}
	// The list shows the schema, the public values and which secrets are set,
	// to the owner only.
	l, err := userAPI.List(as(testSub), nil)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(l.Body)
	if strings.Contains(string(raw), userPat) {
		t.Errorf("the list carries the secret: %s", raw)
	}
	for _, c := range l.Body.Connections {
		switch c.Kind {
		case "slack":
			if c.Config["display"] != "me2" || strings.Join(c.SecretsSet, ",") != "pat" || c.ConfigSchema == nil {
				t.Errorf("slack connection = %+v", c)
			}
		case "email":
			if c.ConfigSchema != nil || len(c.SecretsSet) != 0 {
				t.Errorf("email connection = %+v", c)
			}
		}
	}
	if l2, _ := userAPI.List(as(other), nil); len(l2.Body.Connections) != 1 || l2.Body.Connections[0].Config["display"] != nil || len(l2.Body.Connections[0].SecretsSet) != 0 {
		t.Errorf("the other person sees %+v", l2)
	}

	// A project's removal takes its config with it, and no other project's.
	if _, err := pool.Exec(ctx, `DELETE FROM projects WHERE id = $1`, proj2); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_integration_configs WHERE project_id = $1`, proj2).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d project configs survive the project (%v)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_integration_configs WHERE project_id = $1`, proj).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d configs of the other project, want 1 (%v)", n, err)
	}

	// Removing the integration takes the project config and the connections.
	if _, err := orgAPI.Delete(sctx, &OrganizationIntegrationInput{OrgID: uuidString(org), Kind: integrations.KindSlack}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM project_integration_configs WHERE project_id = $1`, proj).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d project configs survive the integration (%v)", n, err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM user_integration_connections WHERE integration_id = $1`, integ.ID).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d connections survive the integration (%v)", n, err)
	}
}

func uuidOf(t *testing.T, s string) pgtype.UUID {
	t.Helper()
	u, err := parseUUID(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}
