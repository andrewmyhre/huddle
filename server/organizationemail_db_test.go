package server

import (
	"context"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/secretbox"
)

// An organization's email backend over the real test Postgres (IMM-2753): the
// table and its checks behind the handler, the sealed columns, the secret kept
// across a save that leaves it out, the audit row, and the cascade. Runs only
// where HUDDLE_TEST_DATABASE_URL is set (CI).
func TestOrganizationEmailOverPostgres(t *testing.T) {
	t.Parallel()
	pool := testDBPool(t)
	ctx := context.Background()
	q := sqlc.New(pool)
	org, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.CreateOrganization(ctx, sqlc.CreateOrganizationParams{ID: org, Slug: "email-org", Name: "Email Org", CreatedBy: testSub}); err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.New(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	a := NewOrganizationEmailAPI(pool, box, nil)
	sctx := noteRequestSession(ctx, &Session{UserID: testSub, Email: "me@example.com"})
	sctx = noteAuthScope(sctx, db.Scope{Organization: db.OrganizationDomain(org)})
	in := &SetOrganizationEmailInput{OrgID: uuidString(org)}
	in.Body.Kind, in.Body.SenderAddress = "ses", "agents@acme.example"
	in.Body.SES = &OrganizationEmailSESInput{Region: "us-east-1", AccessKeyID: sesKey, SecretAccessKey: sesSecret}
	if _, err := a.Set(sctx, in); err != nil {
		t.Fatalf("set: %v", err)
	}
	row, err := q.GetOrganizationEmailBackend(ctx, org)
	if err != nil || len(row.SesSecretCiphertext) == 0 || strings.Contains(string(row.SesSecretCiphertext), sesSecret) {
		t.Fatalf("stored row = %+v, %v", row, err)
	}
	first := string(row.SesSecretCiphertext)
	// A save that leaves the secret out keeps the stored one.
	in.Body.SES = &OrganizationEmailSESInput{Region: "eu-west-1", AccessKeyID: sesKey}
	in.Body.SenderAddress = "other@acme.example"
	if _, err := a.Set(sctx, in); err != nil {
		t.Fatalf("set without the secret: %v", err)
	}
	row, _ = q.GetOrganizationEmailBackend(ctx, org)
	if string(row.SesSecretCiphertext) != first || row.SesRegion.String != "eu-west-1" || row.SenderAddress != "other@acme.example" {
		t.Errorf("row after a keep = %+v", row)
	}
	if got, err := a.open(org, emailColSESSecret, row.SesSecretCiphertext); err != nil || got != sesSecret {
		t.Errorf("open = %q, %v", got, err)
	}
	out, err := a.Get(sctx, &OrganizationEmailInput{OrgID: uuidString(org)})
	if err != nil || !out.Body.Configured || out.Body.SES == nil || !out.Body.SES.HasSecret {
		t.Errorf("get = %+v, %v", out, err)
	}
	var n int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE organization_id = $1 AND kind = 'email' AND action = 'set' AND subject = 'ses' AND actor = $2`, org, testSub).Scan(&n); err != nil || n != 2 {
		t.Errorf("%d audit rows, want 2 (%v)", n, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM organizations WHERE id = $1`, org); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_email_backends WHERE organization_id = $1`, org).Scan(&n); err != nil || n != 0 {
		t.Errorf("%d backend rows survive their organization (%v)", n, err)
	}
}
