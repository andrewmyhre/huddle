package db

import (
	"context"
	"strings"
	"testing"
)

// Migration 000040 (IMM-2753, epic IMM-2752): organization_email_backends
// and the email audit kind. Runs only where HUDDLE_TEST_DATABASE_URL is set
// (CI).

func TestOrganizationEmailMigration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, n := migrateBefore(t, "000040")
	if n < 36 {
		t.Fatalf("%d migrations before 000040, want at least 36; the control is broken", n)
	}
	sigBefore := schemaSignature(t, pool)
	for _, l := range sigBefore {
		if strings.Contains(l, "organization_email") {
			t.Fatalf("the schema before 000040 already names organization_email: %s", l)
		}
	}
	seedDefaultOrganization(t, pool)
	up := migrationSection(t, "000040_organization_email.sql", true)
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up: %v", err)
	}
	sigAfter := schemaSignature(t, pool)
	org := uuidText(DefaultOrganization())
	exec := func(sql string, args ...any) error {
		_, err := pool.Exec(ctx, sql, args...)
		return err
	}
	// ses and smtp each build a row from the columns that kind uses.
	ses := func(region, akid string, secret []byte) error {
		return exec(`INSERT INTO organization_email_backends (organization_id, kind, sender_address, ses_region, ses_access_key_id, ses_secret_ciphertext, updated_by)
			VALUES ($1, 'ses', 'agents@acme.test', NULLIF($2, ''), NULLIF($3, ''), $4, 'u1')`, org, region, akid, secret)
	}
	if err := ses("us-east-1", "AKIAFAKE", []byte{1}); err != nil {
		t.Fatalf("a valid ses backend: %v", err)
	}
	var enabled bool
	var domain, tpl string
	if err := pool.QueryRow(ctx, `SELECT enabled, sender_domain, address_template FROM organization_email_backends`).Scan(&enabled, &domain, &tpl); err != nil || !enabled || domain != "" || tpl != "" {
		t.Errorf("defaults = %v %q %q (%v), want an enabled backend with no domain or template", enabled, domain, tpl, err)
	}
	if err := ses("us-east-1", "AKIAFAKE", []byte{1}); err == nil {
		t.Error("a second backend for one organization")
	}
	if err := exec(`DELETE FROM organization_email_backends`); err != nil {
		t.Fatal(err)
	}
	// The table is empty here, so these can only fail on their own checks.
	if err := ses("", "AKIAFAKE", []byte{1}); err == nil {
		t.Error("an ses backend with no region")
	}
	if err := ses("us-east-1", "AKIAFAKE", nil); err == nil {
		t.Error("an ses backend with no secret")
	}
	smtp := func(sets string) error {
		return exec(`INSERT INTO organization_email_backends (organization_id, kind, sender_address, updated_by, smtp_host, smtp_port, smtp_tls`+sets+`) VALUES ($1, 'smtp', 'a@acme.test', 'u1', 'smtp.acme.test', 587, 'starttls'`+valuesOf(sets)+`)`, org)
	}
	if err := smtp(""); err != nil {
		t.Fatalf("an smtp backend with no login: %v", err)
	}
	if err := exec(`DELETE FROM organization_email_backends`); err != nil {
		t.Fatal(err)
	}
	if err := smtp(", smtp_username, smtp_password_ciphertext"); err != nil {
		t.Fatalf("an smtp backend with a login: %v", err)
	}
	for name, sql := range map[string]string{
		"ses columns on smtp":     `UPDATE organization_email_backends SET ses_region = 'us-east-1'`,
		"unknown kind":            `UPDATE organization_email_backends SET kind = 'pigeon'`,
		"port 0":                  `UPDATE organization_email_backends SET smtp_port = 0`,
		"port 65536":              `UPDATE organization_email_backends SET smtp_port = 65536`,
		"plaintext tls":           `UPDATE organization_email_backends SET smtp_tls = 'none'`,
		"username without secret": `UPDATE organization_email_backends SET smtp_password_ciphertext = NULL`,
		"template without domain": `UPDATE organization_email_backends SET address_template = '{project}'`,
		"empty updated_by":        `UPDATE organization_email_backends SET updated_by = ''`,
		"short sender":            `UPDATE organization_email_backends SET sender_address = 'a@'`,
		"smtp without host":       `UPDATE organization_email_backends SET smtp_host = NULL`,
		"smtp password only":      `UPDATE organization_email_backends SET smtp_username = NULL`,
	} {
		if err := exec(sql); err == nil {
			t.Errorf("the table took %s", name)
		}
	}
	if err := exec(`UPDATE organization_email_backends SET sender_domain = 'mail.acme.test', address_template = '{project}.{org}'`); err != nil {
		t.Errorf("a domain with its template: %v", err)
	}
	// The audit kind, and a kind that is neither.
	if err := exec(`INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', 'email', 'set', 'smtp')`, org); err != nil {
		t.Errorf("audit email set: %v", err)
	}
	if err := exec(`INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', 'mail', 'set', 'smtp')`, org); err == nil {
		t.Error("the audit table took an unknown kind")
	}
	if err := exec(`INSERT INTO organization_audit_events (id, organization_id, actor, kind, action, subject) VALUES (gen_random_uuid(), $1, 'u1', 'instructions', 'set', 'agent instructions')`, org); err != nil {
		t.Errorf("the instructions kind was lost: %v", err)
	}
	// The backend goes with its organization.
	if err := exec(`INSERT INTO organizations (id, slug, name, created_by) VALUES ('99999999-9999-4999-8999-999999999991', 'gone', 'Gone', 'u1')`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`INSERT INTO organization_email_backends (organization_id, kind, sender_address, ses_region, ses_access_key_id, ses_secret_ciphertext, updated_by)
		VALUES ('99999999-9999-4999-8999-999999999991', 'ses', 'a@gone.test', 'us-east-1', 'AKIAFAKE', '\x01', 'u1')`); err != nil {
		t.Fatal(err)
	}
	if err := exec(`DELETE FROM organizations WHERE id = '99999999-9999-4999-8999-999999999991'`); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_email_backends WHERE organization_id = '99999999-9999-4999-8999-999999999991'`).Scan(&rows); err != nil || rows != 0 {
		t.Errorf("%d backend rows survive their organization (%v)", rows, err)
	}

	// Down: the schema is what 000036 left, the email audit rows go with their
	// kind, and the instructions ones stay.
	if _, err := pool.Exec(ctx, migrationSection(t, "000040_organization_email.sql", false)); err != nil {
		t.Fatalf("down: %v", err)
	}
	if diff := signatureDiff(sigBefore, schemaSignature(t, pool)); diff != "" {
		t.Errorf("the down migration left a different schema than before 000040:\n%s", diff)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM organization_audit_events WHERE kind = 'instructions'`).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d instructions audit rows after the down migration, want 1 (%v)", rows, err)
	}
	if _, err := pool.Exec(ctx, up); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if diff := signatureDiff(sigAfter, schemaSignature(t, pool)); diff != "" {
		t.Errorf("up after down left a different schema than the first up:\n%s", diff)
	}
}

// valuesOf is the values to follow an smtp insert's extra columns.
func valuesOf(sets string) string {
	if sets == "" {
		return ""
	}
	return ", 'mailer', '\\x01'"
}
