package server

import (
	"context"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/integrations"
	"github.com/andrewmyhre/huddle/secretbox"
)

// An organization's integrations over the real test Postgres (IMM-2995): the
// table behind the handlers, the box sealed under the row's id, the secret
// kept across a save that leaves it out, the audit rows, the unique indexes
// the 409 rests on, and the cascade. Runs only where HUDDLE_TEST_DATABASE_URL
// is set (CI).
func TestOrganizationIntegrationsOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	orgA, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	orgB, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgA, Slug: "integ-a", Name: "A", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: orgB, Slug: "integ-b", Name: "B", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	reg := integrations.NewRegistry()
	if err := reg.Register(&fakeIntegration{kind: integrations.KindSlack}); err != nil {
		t.Fatal(err)
	}
	a := NewOrganizationIntegrationsAPI(pool, box, reg, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub, Email: "me@example.com"})
	sctx = noteAuthScope(sctx, db.Scope{Organization: db.OrganizationDomain(orgA)})
	set := func(secrets map[string]string, ws string) error {
		in := &SetOrganizationIntegrationInput{OrgID: uuidString(orgA), Kind: integrations.KindSlack}
		in.Body.Config = map[string]any{"workspace": ws}
		in.Body.Secrets = secrets
		_, err := a.Set(sctx, in)
		return err
	}
	if err := set(map[string]string{"bot_token": fakeToken}, "acme"); err != nil {
		t.Fatalf("set: %v", err)
	}
	row, err := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: orgA, Kind: integrations.KindSlack})
	if err != nil || len(row.SecretsCiphertext) == 0 || strings.Contains(string(row.SecretsCiphertext), fakeToken) || row.SecretsVersion != 1 {
		t.Fatalf("stored row = %+v, %v", row, err)
	}
	// A save that leaves the secret out keeps the stored box, id and all.
	if err := set(nil, "acme2"); err != nil {
		t.Fatalf("set without the secret: %v", err)
	}
	row2, _ := q.GetOrganizationIntegration(ctx, sqlc.GetOrganizationIntegrationParams{OrganizationID: orgA, Kind: integrations.KindSlack})
	if row2.ID != row.ID {
		t.Error("the row id changed on update; the sealed box is bound to it")
	}
	if m, err := a.openSecrets(row2); err != nil || m["bot_token"] != fakeToken {
		t.Errorf("open after a keep = %v, %v", m, err)
	}
	out, err := a.Get(sctx, &OrganizationIntegrationInput{OrgID: uuidString(orgA), Kind: integrations.KindSlack})
	if err != nil || out.Body.Config["workspace"] != "acme2" || len(out.Body.SecretsSet) != 1 {
		t.Errorf("get = %+v, %v", out, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND action = 'set' AND subject = 'slack' AND actor = $2`, orgA, testSub).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d audit rows, want 2 (%v)", n, err)
	}

	// The unique indexes the 409 maps: a second organization claiming a Slack
	// team or GitHub installation already bound is a unique violation, and the
	// handler's check recognizes it.
	claim := func(org any, kind, cfg string) error {
		id, _ := newUUID()
		_, err := pool.Exec(ctx, `INSERT INTO organization_integrations (id, organization_id, kind, config, updated_by) VALUES ($1, $2, $3, $4::jsonb, 'u')`, id, org, kind, cfg)
		return err
	}
	if err := claim(orgA, "github", `{"installation_id":"42"}`); err != nil {
		t.Fatal(err)
	}
	if err := claim(orgB, "github", `{"installation_id":"42"}`); !isUniqueViolation(err) {
		t.Errorf("a second organization's installation 42 = %v, want a unique violation", err)
	}
	if err := claim(orgA, "slack", `{"team_id":"T1"}`); !isUniqueViolation(err) { // orgA already holds slack: one row per kind
		t.Errorf("a second slack row in one organization = %v, want a unique violation", err)
	}
	if err := claim(orgB, "slack", `{"team_id":"T1"}`); err != nil {
		t.Fatal(err)
	}
	if err := claim(orgB, "google", `{"team_id":"T1"}`); err != nil {
		t.Errorf("team_id on a non-slack kind is not indexed: %v", err)
	}
	// The same through the handler's own upsert: org B's slack row exists with
	// team T1, so org A's upsert of a config naming it conflicts.
	idA, _ := newUUID()
	_, err = q.UpsertOrganizationIntegration(ctx, sqlc.UpsertOrganizationIntegrationParams{ID: idA, OrganizationID: orgA, Kind: "slack",
		Enabled: true, Config: []byte(`{"workspace":"x","team_id":"T1"}`), SecretsVersion: 1, UpdatedBy: "u"})
	if !isUniqueViolation(err) {
		t.Errorf("upsert onto a held team = %v, want a unique violation", err)
	}

	// Delete removes the row and writes its audit row.
	if _, err := a.Delete(sctx, &OrganizationIntegrationInput{OrgID: uuidString(orgA), Kind: integrations.KindSlack}); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'integration' AND action = 'delete'`, orgA).Scan(&n); err != nil || n != 1 {
		t.Errorf("%d delete audit rows, want 1 (%v)", n, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, orgB); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_integrations WHERE organization_id = $1`, orgB).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d integration rows survive their organization (%v)", n, err)
	}
}
