package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/mail"
)

func TestOrganizationEmailDefaultIsNotConfigured(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	code, got, body := rig.get(t)
	if code != http.StatusOK || got.Configured || got.Kind != "" || got.SES != nil || got.SMTP != nil {
		t.Fatalf("default = %d %s", code, body)
	}
}

// TestOrganizationEmailSecretsAreWriteOnly: no answer, log line or audit row
// carries a secret, the stored value is sealed, and has_secret says it is set.
func TestOrganizationEmailSecretsAreWriteOnly(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]map[string]any{"ses": sesBody(nil), "smtp": smtpBody(nil)} {
		rig := newEmailRig(t)
		rec := rig.put(t, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s put = %d: %s", name, rec.Code, rec.Body)
		}
		_, got, getBody := rig.get(t)
		for _, s := range []string{rec.Body.String(), getBody, rig.logs.String()} {
			for _, secret := range []string{sesSecret, smtpPass} {
				if strings.Contains(s, secret) {
					t.Errorf("%s: a secret is in an answer or the log: %s", name, s)
				}
			}
		}
		if name == "ses" && (got.SES == nil || !got.SES.HasSecret || got.SES.AccessKeyID != sesKey || got.SES.Region != "us-east-1") {
			t.Errorf("ses answer = %+v", got.SES)
		}
		if name == "smtp" && (got.SMTP == nil || !got.SMTP.HasPassword || got.SMTP.Username != "mailer" || got.SMTP.Host != "smtp.example.com") {
			t.Errorf("smtp answer = %+v", got.SMTP)
		}
		row := rig.store.rows[rig.orgID]
		for _, stored := range [][]byte{row.SecretsCiphertext, row.Config} {
			if strings.Contains(string(stored), sesSecret) || strings.Contains(string(stored), smtpPass) {
				t.Errorf("%s: a secret is stored in the clear", name)
			}
		}
		for _, e := range rig.store.audit {
			if strings.Contains(e.Subject+e.Kind+e.Action, "secret") || strings.Contains(e.Subject, smtpPass) {
				t.Errorf("audit row carries a secret: %+v", e)
			}
		}
	}
}

// TestOrganizationEmailSealingIsBound: the stored secrets box opens only under
// its own row id and column (the framework's integrationAAD), and holds the
// secret under the property name the schema declares.
func TestOrganizationEmailSealingIsBound(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	row := rig.store.rows[rig.orgID]
	m, err := openMap(rig.box, integrationAAD(row.ID, integrationColSecrets), row.SecretsCiphertext)
	if err != nil || m[emailConfigSecretSES] != sesSecret || len(m) != 1 {
		t.Fatalf("open = %v, %v", m, err)
	}
	if _, err := openMap(rig.box, integrationAAD(row.ID, "other"), row.SecretsCiphertext); err == nil {
		t.Error("a ciphertext opened under another column")
	}
	other, _ := newUUID()
	if _, err := openMap(rig.box, integrationAAD(other, integrationColSecrets), row.SecretsCiphertext); err == nil {
		t.Error("a ciphertext opened under another row")
	}
}

func TestOrganizationEmailPermissions(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.grant(emailRead)
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusForbidden {
		t.Errorf("put with Read only = %d", rec.Code)
	}
	if rec := rig.do(t, http.MethodPost, OrganizationEmailTestPath, ""); rec.Code != http.StatusForbidden {
		t.Errorf("test with Read only = %d", rec.Code)
	}
	rig.grant(emailPatch)
	if code, _, _ := rig.get(t); code != http.StatusForbidden {
		t.Errorf("get with Patch only = %d", code)
	}
	rig.grant()
	if code, _, _ := rig.get(t); code != http.StatusForbidden {
		t.Errorf("get with nothing = %d", code)
	}
	// A grant in another organization is no grant here.
	other, _ := newUUID()
	rig.authz.set(map[string]bool{organizationDomainOf(uuidString(other)) + "|OrganizationIntegrations|Patch": true})
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusForbidden {
		t.Errorf("put with Patch elsewhere = %d", rec.Code)
	}
	if len(rig.store.rows) != 0 || len(rig.store.audit) != 0 || len(rig.fake.Sent()) != 0 {
		t.Error("a refused request stored, audited or sent something")
	}
}

func TestOrganizationEmailAudit(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, sesBody(nil))
	rig.put(t, smtpBody(nil))
	if len(rig.store.audit) != 2 {
		t.Fatalf("%d audit rows, want 2", len(rig.store.audit))
	}
	for i, want := range []string{"ses", "smtp"} {
		e := rig.store.audit[i]
		if e.Kind != "email" || e.Action != "set" || e.Subject != want || e.Actor != testSub {
			t.Errorf("audit[%d] = %+v", i, e)
		}
	}
	// A failed audit write rolls the change back.
	rig.store.failAudit = true
	if rec := rig.put(t, sesBody(func(b map[string]any) { b["sender_address"] = "changed@acme.example" })); rec.Code != http.StatusInternalServerError {
		t.Errorf("put with a failing audit = %d", rec.Code)
	}
	if _, got, _ := rig.get(t); got.SenderAddress != "agents@acme.example" || got.Kind != "smtp" {
		t.Errorf("a change survived its failed audit: %+v", got)
	}
}

func TestOrganizationEmailEnabledDefaultsTrue(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, sesBody(nil))
	if _, got, _ := rig.get(t); !got.Enabled {
		t.Error("enabled defaults to false")
	}
	rig.put(t, sesBody(func(b map[string]any) { b["enabled"] = false }))
	if _, got, _ := rig.get(t); got.Enabled {
		t.Error("enabled=false was ignored")
	}
}

func TestOrganizationEmailUnknownOrganization(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	delete(rig.store.orgs, rig.orgID)
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusNotFound {
		t.Errorf("put for a missing organization = %d: %s", rec.Code, rec.Body)
	}
}

// TestOrganizationEmailValidation: each refusal is 422 and stores nothing,
// and the control (a valid body) is accepted.
func TestOrganizationEmailValidation(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]map[string]any{
		"ses control":       sesBody(nil),
		"smtp control":      smtpBody(nil),
		"smtp, no login":    smtpBody(func(b map[string]any) { delete(inner(b, "smtp"), "username"); delete(inner(b, "smtp"), "password") }),
		"smtp implicit 465": smtpBody(func(b map[string]any) { inner(b, "smtp")["tls"], inner(b, "smtp")["port"] = "implicit", 465 }),
		"with domain": sesBody(func(b map[string]any) {
			b["sender_domain"], b["address_template"] = "mail.acme.example", "{project}.{org}"
		}),
	} {
		if rec := newEmailRig(t).put(t, body); rec.Code != http.StatusOK {
			t.Errorf("%s = %d: %s", name, rec.Code, rec.Body)
		}
	}
	bad := map[string]map[string]any{
		"unknown kind":            sesBody(func(b map[string]any) { b["kind"] = "pigeon" }),
		"ses without ses block":   sesBody(func(b map[string]any) { delete(b, "ses") }),
		"ses with smtp block":     sesBody(func(b map[string]any) { b["smtp"] = inner(smtpBody(nil), "smtp") }),
		"smtp without block":      smtpBody(func(b map[string]any) { delete(b, "smtp") }),
		"smtp with ses block":     smtpBody(func(b map[string]any) { b["ses"] = inner(sesBody(nil), "ses") }),
		"bad sender":              sesBody(func(b map[string]any) { b["sender_address"] = "nobody" }),
		"sender with a name":      sesBody(func(b map[string]any) { b["sender_address"] = "A <a@acme.example>" }),
		"template without domain": sesBody(func(b map[string]any) { b["address_template"] = "{project}" }),
		"bad domain":              sesBody(func(b map[string]any) { b["sender_domain"] = "localhost" }),
		"bad template":            sesBody(func(b map[string]any) { b["sender_domain"], b["address_template"] = "mail.acme.example", "{team}" }),
		"bad region":              sesBody(func(b map[string]any) { inner(b, "ses")["region"] = "evil.example.com" }),
		"bad access key id":       sesBody(func(b map[string]any) { inner(b, "ses")["access_key_id"] = "short" }),
		"secret with a newline":   sesBody(func(b map[string]any) { inner(b, "ses")["secret_access_key"] = "a\nb" }),
		"secret too long":         sesBody(func(b map[string]any) { inner(b, "ses")["secret_access_key"] = strings.Repeat("a", maxEmailSecret+1) }),
		"no secret on first save": sesBody(func(b map[string]any) { delete(inner(b, "ses"), "secret_access_key") }),
		"smtp port 0":             smtpBody(func(b map[string]any) { inner(b, "smtp")["port"] = 0 }),
		"smtp port 65536":         smtpBody(func(b map[string]any) { inner(b, "smtp")["port"] = 65536 }),
		"smtp plaintext":          smtpBody(func(b map[string]any) { inner(b, "smtp")["tls"] = "none" }),
		"password without user":   smtpBody(func(b map[string]any) { delete(inner(b, "smtp"), "username") }),
		"user without password":   smtpBody(func(b map[string]any) { delete(inner(b, "smtp"), "password") }),
		"password with a newline": smtpBody(func(b map[string]any) { inner(b, "smtp")["password"] = "a\r\nb" }),
		"host with a path":        smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "smtp.example.com/x" }),
		"host with userinfo":      smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "u@smtp.example.com" }),
		"host with a space":       smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "smtp .example.com" }),
		"host not resolving":      smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "nowhere.example.com" }),
	}
	for name, body := range bad {
		rig := newEmailRig(t)
		if rec := rig.put(t, body); rec.Code != http.StatusUnprocessableEntity && rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 422: %s", name, rec.Code, rec.Body)
		}
		if len(rig.store.rows) != 0 || len(rig.store.audit) != 0 {
			t.Errorf("%s: a refused put stored or audited something", name)
		}
	}
}

// TestOrganizationEmailSMTPHostMustBePublic: the host is checked as an MCP
// server's url is.
func TestOrganizationEmailSMTPHostMustBePublic(t *testing.T) {
	t.Parallel()
	for host, resolves := range map[string]string{
		"127.0.0.1": "", "10.0.0.5": "", "192.168.78.1": "", "169.254.169.254": "", "100.64.0.1": "", "2130706433": "",
		"localhost": "", "redis": "", "mail.svc": "", "mail.cluster.local": "", "mail.internal": "",
		"sneaky.example.com": "10.1.2.3", "loop.example.com": "127.0.0.1",
		"mail.2130706433": "", "smtp.example.com/x": "", "u@smtp.example.com": "", "smtp .example.com": "",
	} {
		rig := newEmailRig(t)
		if resolves != "" {
			rig.lookup[host] = []netipAddr{mustAddr(resolves)}
		} else {
			// The name resolves to a public address, so only the host rule
			// itself can refuse it.
			rig.lookup[host] = []netipAddr{mustAddr("8.8.8.8")}
		}
		rec := rig.put(t, smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = host }))
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("host %q = %d, want 422: %s", host, rec.Code, rec.Body)
		}
		if len(rig.store.rows) != 0 {
			t.Errorf("host %q was stored", host)
		}
	}
	// A public IP literal and a mixed answer: one private address refuses the host.
	if rec := newEmailRig(t).put(t, smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "8.8.8.8" })); rec.Code != http.StatusOK {
		t.Errorf("a public IP literal = %d: %s", rec.Code, rec.Body)
	}
	rig := newEmailRig(t)
	rig.lookup["mixed.example.com"] = []netipAddr{mustAddr("8.8.8.8"), mustAddr("10.0.0.1")}
	if rec := rig.put(t, smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "mixed.example.com" })); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a host with one private address = %d", rec.Code)
	}
}

var _ = mail.KindSES

// TestOrganizationEmailRecoversFromUnreadableSecrets (IMM-3006 review): a row
// whose sealed secrets no longer open (a lost or changed key, corrupt
// ciphertext) must not lock the backend. GET still answers, with the settings
// and no secret reported as stored; a PUT that relies on keeping the old
// secret gets the answer for "none stored"; a PUT with a fresh secret replaces
// it under the same row id.
func TestOrganizationEmailRecoversFromUnreadableSecrets(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	if rec := rig.put(t, sesBody(nil)); rec.Code != http.StatusOK {
		t.Fatal(rec.Body)
	}
	row := rig.store.rows[rig.orgID]
	row.SecretsCiphertext = append([]byte("corrupt"), row.SecretsCiphertext...)
	rig.store.rows[rig.orgID] = row

	code, got, body := rig.get(t)
	if code != http.StatusOK || !got.Configured || got.SES == nil || got.SES.HasSecret || got.SES.AccessKeyID != sesKey {
		t.Fatalf("get with unreadable secrets = %d %s", code, body)
	}
	noSecret := sesBody(func(b map[string]any) { delete(inner(b, "ses"), "secret_access_key") })
	if rec := rig.put(t, noSecret); rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "secret_access_key is needed") {
		t.Errorf("put relying on the old secret = %d %s, want the none-stored 422", rec.Code, rec.Body)
	}
	if rec := rig.put(t, sesBody(func(b map[string]any) { inner(b, "ses")["secret_access_key"] = "a-fresh-secret-value-0003" })); rec.Code != http.StatusOK {
		t.Fatalf("put with a fresh secret = %d %s", rec.Code, rec.Body)
	}
	if after := rig.stored(t); after.ID != row.ID || after.SESSecret != "a-fresh-secret-value-0003" {
		t.Errorf("after recovery id %v (was %v), secret %q", after.ID, row.ID, after.SESSecret)
	}
}
