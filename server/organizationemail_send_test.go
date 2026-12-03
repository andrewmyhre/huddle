package server

import (
	"context"
	"time"

	"errors"
	"github.com/andrewmyhre/huddle/db"
	"github.com/danielgtaylor/huma/v2"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/mail"
)

// TestOrganizationEmailKeepsASecretOnlyForTheSameDestination: leaving a
// secret out keeps the stored one while nothing it is sent to changed, and
// otherwise needs it typed again.
func TestOrganizationEmailKeepsASecretOnlyForTheSameDestination(t *testing.T) {
	t.Parallel()
	t.Run("ses", func(t *testing.T) {
		t.Parallel()
		rig := newEmailRig(t)
		rig.put(t, sesBody(nil))
		first := rig.store.rows[rig.orgID].SesSecretCiphertext
		noSecret := func(mod func(map[string]any)) map[string]any {
			return sesBody(func(b map[string]any) {
				delete(inner(b, "ses"), "secret_access_key")
				if mod != nil {
					mod(b)
				}
			})
		}
		// Same key id, other fields changed: kept, byte for byte.
		if rec := rig.put(t, noSecret(func(b map[string]any) {
			b["sender_address"] = "new@acme.example"
			inner(b, "ses")["region"] = "eu-west-1"
		})); rec.Code != http.StatusOK {
			t.Fatalf("keep = %d: %s", rec.Code, rec.Body)
		}
		row := rig.store.rows[rig.orgID]
		if string(row.SesSecretCiphertext) != string(first) || row.SenderAddress != "new@acme.example" || row.SesRegion.String != "eu-west-1" {
			t.Errorf("the kept secret changed or the other fields did not: %+v", row)
		}
		// A new access key id with no secret is refused, and nothing changes.
		if rec := rig.put(t, noSecret(func(b map[string]any) { inner(b, "ses")["access_key_id"] = "AKIAOTHERKEY0000002" })); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("new key id without a secret = %d", rec.Code)
		}
		if rig.store.rows[rig.orgID].SesAccessKeyID.String != sesKey {
			t.Error("a refused put changed the key id")
		}
		// Switching from smtp to ses with no secret is refused too.
		rig.put(t, smtpBody(nil))
		if rec := rig.put(t, noSecret(nil)); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("ses after smtp without a secret = %d", rec.Code)
		}
		// Typing it again replaces it, and the new one opens.
		rec := rig.put(t, sesBody(func(b map[string]any) { inner(b, "ses")["secret_access_key"] = "a-new-secret-value-0002" }))
		if rec.Code != http.StatusOK {
			t.Fatal(rec.Body)
		}
		if got, _ := rig.api.open(rig.orgID, emailColSESSecret, rig.store.rows[rig.orgID].SesSecretCiphertext); got != "a-new-secret-value-0002" {
			t.Errorf("replaced secret = %q", got)
		}
	})
	t.Run("smtp", func(t *testing.T) {
		t.Parallel()
		rig := newEmailRig(t)
		rig.lookup["other.example.com"] = []netipAddr{mustAddr("8.8.4.4")}
		rig.put(t, smtpBody(nil))
		first := rig.store.rows[rig.orgID].SmtpPasswordCiphertext
		noPass := func(mod func(map[string]any)) map[string]any {
			return smtpBody(func(b map[string]any) {
				delete(inner(b, "smtp"), "password")
				if mod != nil {
					mod(b)
				}
			})
		}
		if rec := rig.put(t, noPass(func(b map[string]any) { inner(b, "smtp")["tls"] = "implicit"; b["sender_address"] = "n@acme.example" })); rec.Code != http.StatusOK {
			t.Fatalf("keep = %d: %s", rec.Code, rec.Body)
		}
		if string(rig.store.rows[rig.orgID].SmtpPasswordCiphertext) != string(first) {
			t.Error("the kept password changed")
		}
		// Each of host, port and username re-asks for the password: a stored
		// password is never sent somewhere new.
		for name, mod := range map[string]func(map[string]any){
			"host":     func(b map[string]any) { inner(b, "smtp")["host"] = "other.example.com" },
			"port":     func(b map[string]any) { inner(b, "smtp")["port"] = 2525 },
			"username": func(b map[string]any) { inner(b, "smtp")["username"] = "someone-else" },
		} {
			if rec := rig.put(t, noPass(mod)); rec.Code != http.StatusUnprocessableEntity {
				t.Errorf("changed %s without a password = %d", name, rec.Code)
			}
		}
		if got := rig.store.rows[rig.orgID]; got.SmtpHost.String != "smtp.example.com" || got.SmtpPort.Int32 != 587 || got.SmtpUsername.String != "mailer" {
			t.Errorf("a refused put changed the destination: %+v", got)
		}
		// Changing the host with the password typed again is fine.
		if rec := rig.put(t, smtpBody(func(b map[string]any) { inner(b, "smtp")["host"] = "other.example.com" })); rec.Code != http.StatusOK {
			t.Errorf("new host with a password = %d: %s", rec.Code, rec.Body)
		}
		// Dropping the username drops the login.
		rec := rig.put(t, smtpBody(func(b map[string]any) { delete(inner(b, "smtp"), "username"); delete(inner(b, "smtp"), "password") }))
		if rec.Code != http.StatusOK {
			t.Fatal(rec.Body)
		}
		if row := rig.store.rows[rig.orgID]; row.SmtpUsername.Valid || len(row.SmtpPasswordCiphertext) != 0 {
			t.Errorf("a relay with no login kept credentials: %+v", row)
		}
		// From ses to smtp with no password is refused.
		rig.put(t, sesBody(nil))
		if rec := rig.put(t, noPass(nil)); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("smtp after ses without a password = %d", rec.Code)
		}
	})
}

func TestOrganizationEmailTestSend(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	if rec := rig.do(t, http.MethodPost, OrganizationEmailTestPath, ""); rec.Code != http.StatusConflict {
		t.Fatalf("test with no backend = %d: %s", rec.Code, rec.Body)
	}
	rig.put(t, sesBody(func(b map[string]any) { b["enabled"] = false }))
	rec := rig.do(t, http.MethodPost, OrganizationEmailTestPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("test = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), `"sent_to":"test@example.com"`) {
		t.Errorf("answer = %s", rec.Body)
	}
	sent := rig.fake.Sent()
	if len(sent) != 1 {
		t.Fatalf("%d messages sent", len(sent))
	}
	m := sent[0]
	if len(m.To) != 1 || m.To[0] != "test@example.com" || len(m.Cc) != 0 || m.From.Email != "agents@acme.example" || m.From.Name != "Acme Corp" || m.ReplyTo != "" {
		t.Errorf("message = %+v", m)
	}
	// It was built from the opened secret (a disabled backend still tests).
	if len(rig.built) != 1 || rig.built[0].Kind != mail.KindSES || rig.built[0].SES.SecretAccessKey != sesSecret || rig.built[0].SES.AccessKeyID != sesKey {
		t.Errorf("sender config = %+v", rig.built)
	}
	if strings.Contains(rig.logs.String(), sesSecret) || strings.Contains(m.Text, sesSecret) {
		t.Error("a secret reached the log or the message")
	}
}

// TestOrganizationEmailTestSendFailure: the backend's refusal is 502 with
// its text, with the secret taken out of it.
func TestOrganizationEmailTestSendFailure(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, smtpBody(nil))
	rig.fake.Err = errors.New("SMTP authentication: 535 bad credentials, password " + smtpPass + " rejected")
	rec := rig.do(t, http.MethodPost, OrganizationEmailTestPath, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("test = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "535 bad credentials") {
		t.Errorf("the backend's reason is missing: %s", rec.Body)
	}
	if strings.Contains(rec.Body.String(), smtpPass) || strings.Contains(rig.logs.String(), smtpPass) {
		t.Errorf("the password is in the answer or the log: %s", rec.Body)
	}
	// A backend that cannot be built is 422, also without the secret.
	rig.api.newSender = func(mail.Config) (mail.Sender, error) { return nil, errors.New("bad config with " + smtpPass) }
	rec = rig.do(t, http.MethodPost, OrganizationEmailTestPath, "")
	if rec.Code != http.StatusUnprocessableEntity || strings.Contains(rec.Body.String(), smtpPass) {
		t.Errorf("unbuildable = %d: %s", rec.Code, rec.Body)
	}
}

func TestOrganizationEmailTestSendNeedsACallerAddress(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, sesBody(nil))
	ctx := noteRequestSession(context.Background(), &Session{UserID: testSub})
	ctx = noteAuthScope(ctx, db.Scope{Organization: db.OrganizationDomain(rig.orgID)})
	_, err := rig.api.Test(ctx, &OrganizationEmailInput{OrgID: rig.org})
	var se huma.StatusError
	if !errors.As(err, &se) || se.GetStatus() != http.StatusUnprocessableEntity || !strings.Contains(err.Error(), "no email address") {
		t.Errorf("a caller with no email address: %v, want 422", err)
	}
	if len(rig.fake.Sent()) != 0 {
		t.Error("a message was sent to no one")
	}
}

// TestOrganizationEmailGuardedDial: the dialler refuses a host that is not
// public, and dials the address it checked, not the name.
func TestOrganizationEmailGuardedDial(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	ctx := context.Background()
	rig.lookup["priv.example.com"] = []netipAddr{mustAddr("10.0.0.7")}
	rig.lookup["mixed.example.com"] = []netipAddr{mustAddr("8.8.8.8"), mustAddr("127.0.0.1")}
	for _, addr := range []string{"127.0.0.1:25", "10.1.1.1:587", "169.254.169.254:80", "priv.example.com:587", "mixed.example.com:587", "gone.example.com:587", "[::1]:25"} {
		if _, err := rig.api.guardedDial(ctx, "tcp", addr); err == nil {
			t.Errorf("dialled %s", addr)
		}
	}
	if len(rig.dialed) != 0 {
		t.Fatalf("a refused host was dialled: %v", rig.dialed)
	}
	var c net.Conn
	_, _ = c, rig.api.dial
	if _, err := rig.api.guardedDial(ctx, "tcp", "smtp.example.com:587"); err == nil || err.Error() != "dial stub" {
		t.Errorf("err = %v, want the stub's", err)
	}
	if len(rig.dialed) != 1 || rig.dialed[0] != "8.8.8.8:587" {
		t.Errorf("dialled %v, want the checked address 8.8.8.8:587", rig.dialed)
	}
	if _, err := rig.api.guardedDial(ctx, "tcp", "8.8.4.4:465"); err == nil || len(rig.dialed) != 2 || rig.dialed[1] != "8.8.4.4:465" {
		t.Errorf("an IP literal: %v %v", err, rig.dialed)
	}
	if _, err := rig.api.guardedDial(ctx, "tcp", "nohostport"); err == nil {
		t.Error("an address with no port was dialled")
	}
}

func TestOrganizationEmailSenderFor(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	ctx := context.Background()
	if _, _, _, found, _, err := rig.api.SenderFor(ctx, rig.orgID); err != nil || found {
		t.Errorf("none: found=%v err=%v", found, err)
	}
	rig.put(t, sesBody(func(b map[string]any) {
		b["sender_domain"], b["address_template"] = "mail.acme.example", "{project}-{org}"
	}))
	s, id, secrets, found, enabled, err := rig.api.SenderFor(ctx, rig.orgID)
	if err != nil || !found || !enabled || s == nil || len(secrets) != 1 || secrets[0] != sesSecret {
		t.Fatalf("SenderFor = %v %+v %v %v %v %v", s, id, secrets, found, enabled, err)
	}
	if a, _ := id.AddressFor("roadmap", "acme"); a != "roadmap-acme@mail.acme.example" {
		t.Errorf("identity address = %q", a)
	}
	rig.put(t, sesBody(func(b map[string]any) { b["enabled"] = false }))
	if s, _, _, found, enabled, err := rig.api.SenderFor(ctx, rig.orgID); err != nil || !found || enabled || s != nil {
		t.Errorf("disabled: %v %v %v %v", s, found, enabled, err)
	}
}

// TestOrganizationEmailSMTPUsesTheGuardedDialer: the config a send is built
// from dials through guardedDial, so a stored host that later resolves to a
// private address is still refused.
func TestOrganizationEmailSMTPUsesTheGuardedDialer(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, smtpBody(nil))
	cfg, secrets, err := rig.api.config(rig.orgID, rig.store.rows[rig.orgID])
	if err != nil || cfg.SMTP.Dial == nil || cfg.SMTP.Password != smtpPass || len(secrets) != 1 {
		t.Fatalf("config = %+v %v %v", cfg, secrets, err)
	}
	rig.lookup["smtp.example.com"] = []netipAddr{mustAddr("10.9.9.9")}
	if _, err := cfg.SMTP.Dial(context.Background(), "tcp", "smtp.example.com:587"); err == nil {
		t.Error("the send's dialer reached a host that now resolves to a private address")
	}
	if len(rig.dialed) != 0 {
		t.Errorf("dialled %v", rig.dialed)
	}
}

// TestOrganizationEmailTestSendDoesNotProbe: a failure to reach the server is
// one fixed 502 with no address, port, banner or cause, and the cause is in
// the log (without the secret).
func TestOrganizationEmailTestSendDoesNotProbe(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, smtpBody(nil))
	cause := errors.New("connect to the SMTP server: dial tcp 8.8.8.8:587: connect: connection refused, banner 220 secret-banner " + smtpPass)
	rig.fake.Err = &mail.ConnectError{Err: cause}
	rec := rig.do(t, http.MethodPost, OrganizationEmailTestPath, "")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("test = %d: %s", rec.Code, rec.Body)
	}
	for _, leak := range []string{"8.8.8.8", "587", "refused", "secret-banner", smtpPass} {
		if strings.Contains(rec.Body.String(), leak) {
			t.Errorf("the answer carries %q: %s", leak, rec.Body)
		}
	}
	if !strings.Contains(rec.Body.String(), "could not reach the SMTP server: check the host, the port and the encryption") {
		t.Errorf("answer = %s", rec.Body)
	}
	if log := rig.logs.String(); !strings.Contains(log, "connection refused") || strings.Contains(log, smtpPass) {
		t.Errorf("the log should carry the cause and not the password: %s", log)
	}
}

// TestOrganizationEmailTestSendIsRateLimited: five tests in ten minutes for
// an organization, counted per organization and aging out; the refused one
// sends nothing.
func TestOrganizationEmailTestSendIsRateLimited(t *testing.T) {
	t.Parallel()
	rig := newEmailRig(t)
	rig.put(t, sesBody(nil))
	clock := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	rig.api.now = func() time.Time { return clock }
	send := func() int { return rig.do(t, http.MethodPost, OrganizationEmailTestPath, "").Code }
	for i := 0; i < emailTestMax; i++ {
		if c := send(); c != http.StatusOK {
			t.Fatalf("test %d = %d", i+1, c)
		}
		clock = clock.Add(time.Second)
	}
	if c := send(); c != http.StatusTooManyRequests {
		t.Fatalf("the sixth test = %d, want 429", c)
	}
	if n := len(rig.fake.Sent()); n != emailTestMax {
		t.Errorf("%d messages sent, want %d", n, emailTestMax)
	}
	// A refused attempt is not recorded: the window still ends when the first
	// five age out, and one second before that it is still closed.
	clock = clock.Add(emailTestWindow - 6*time.Second)
	if c := send(); c != http.StatusTooManyRequests {
		t.Errorf("just inside the window = %d, want 429", c)
	}
	clock = clock.Add(2 * time.Second)
	if c := send(); c != http.StatusOK {
		t.Errorf("after the first test aged out = %d, want 200", c)
	}
	// Another organization has its own allowance.
	other := newEmailRig(t)
	other.put(t, sesBody(nil))
	other.api.now = func() time.Time { return clock }
	for i := 0; i < emailTestMax; i++ {
		if c := other.do(t, http.MethodPost, OrganizationEmailTestPath, "").Code; c != http.StatusOK {
			t.Fatalf("the other organization's test %d = %d", i+1, c)
		}
	}
	// Refusals that send nothing (no backend) do not use the allowance.
	fresh := newEmailRig(t)
	fresh.api.now = func() time.Time { return clock }
	for i := 0; i < emailTestMax+2; i++ {
		if c := fresh.do(t, http.MethodPost, OrganizationEmailTestPath, "").Code; c != http.StatusConflict {
			t.Fatalf("a test with no backend = %d, want 409", c)
		}
	}
}
