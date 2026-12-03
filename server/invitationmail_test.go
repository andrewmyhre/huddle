package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
	huddlemail "github.com/andrewmyhre/huddle/mail"
	"github.com/andrewmyhre/huddle/settings"
)

// The invitation email (IMM-2690): its content on its own, and through the
// invitation routes over the real test Postgres with huddlemail.Fake as the
// sender, so nothing here calls SES.

func TestInvitationEmailContent(t *testing.T) {
	t.Parallel()
	m := InvitationEmail{
		Inviter: "Ada <b>Lovelace</b>", Organization: "Acme & Sons", Project: `Web "site"`, Role: "Contributor",
		Email: "new@example.com", SignInURL: "https://huddle.example",
	}
	subject, text, htmlBody := m.Render()
	if subject != "Ada <b>Lovelace</b> invited you to Huddle" {
		t.Errorf("subject = %q", subject)
	}
	for _, want := range []string{"Ada <b>Lovelace</b> invited you", `the project Web "site" in the organization Acme & Sons`, "role Contributor", "https://huddle.example", "with Google", "new@example.com"} {
		if !strings.Contains(text, want) {
			t.Errorf("text lacks %q:\n%s", want, text)
		}
	}
	for _, want := range []string{"Ada &lt;b&gt;Lovelace&lt;/b&gt; invited you", "the project <strong>Web &#34;site&#34;</strong> in the organization <strong>Acme &amp; Sons</strong>",
		"<strong>Contributor</strong>", `<a href="https://huddle.example">`, "new@example.com"} {
		if !strings.Contains(htmlBody, want) {
			t.Errorf("html lacks %q:\n%s", want, htmlBody)
		}
	}
	if strings.Contains(htmlBody, "<b>") || strings.Contains(htmlBody, `"site"`) || strings.Contains(htmlBody, "Acme & Sons") {
		t.Errorf("html holds an unescaped value:\n%s", htmlBody)
	}
	// No token, code or query in any part: the link is only the address.
	for _, part := range []string{subject, text, htmlBody} {
		if strings.Contains(strings.ToLower(part), "token") || strings.Contains(part, "?") || strings.Contains(part, "code=") {
			t.Errorf("a part carries something like a token or query:\n%s", part)
		}
	}
}

// Every interpolated value is escaped in the HTML, the role, the address and
// the link included, which a person with the right to invite cannot reach
// through a normal role name but a bad setting or a future caller could.
func TestInvitationEmailEscapesEveryValue(t *testing.T) {
	t.Parallel()
	_, _, htmlBody := InvitationEmail{
		Inviter: "I<1>", Organization: "O<2>", Project: "P<3>", Role: "R<4>", Email: "e<5>@x.co", SignInURL: `https://h.example/"><6>`,
	}.Render()
	for _, raw := range []string{"<1>", "<2>", "<3>", "<4>", "<5>", "<6>", `"><`} {
		if strings.Contains(htmlBody, raw) {
			t.Errorf("html holds the raw value %q:\n%s", raw, htmlBody)
		}
	}
	for _, escaped := range []string{"I&lt;1&gt;", "O&lt;2&gt;", "P&lt;3&gt;", "R&lt;4&gt;", "e&lt;5&gt;@x.co", "https://h.example/&#34;&gt;&lt;6&gt;"} {
		if !strings.Contains(htmlBody, escaped) {
			t.Errorf("html lacks %q:\n%s", escaped, htmlBody)
		}
	}
}

func TestInvitationEmailWholeOrganizationAndAnonymousInviter(t *testing.T) {
	t.Parallel()
	subject, text, htmlBody := InvitationEmail{Organization: "Acme", Role: "Owner", Email: "a@b.co", SignInURL: "https://h.example"}.Render()
	if subject != "Someone invited you to Huddle" || !strings.Contains(text, "Someone invited you to the organization Acme on Huddle") ||
		!strings.Contains(htmlBody, "the organization <strong>Acme</strong>") || strings.Contains(text, "project") {
		t.Errorf("subject %q text %q html %q", subject, text, htmlBody)
	}
}

func TestInvitationEmailLineBreaksAndLength(t *testing.T) {
	t.Parallel()
	subject, text, _ := InvitationEmail{Inviter: "Eve\r\nBcc: x@evil.example", Organization: "O\nrg", Role: "R", Email: "a@b.co", SignInURL: "https://h.example"}.Render()
	if strings.ContainsAny(subject, "\r\n") || subject != "Eve Bcc: x@evil.example invited you to Huddle" {
		t.Errorf("subject = %q, want the line break folded to a space", subject)
	}
	if !strings.Contains(text, "organization O rg ") {
		t.Errorf("text = %q, want the organization on one line", text)
	}
	// Controls that are not white space (NUL is refused in a header, DEL and
	// ESC are junk there) become spaces too.
	ctl, _, _ := InvitationEmail{Inviter: "a\x00b\x7fc\x1bd", Organization: "O", Role: "R", Email: "a@b.co", SignInURL: "u"}.Render()
	if ctl != "a b c d invited you to Huddle" {
		t.Errorf("subject = %q, want the control characters folded to spaces", ctl)
	}
	long, _, _ := InvitationEmail{Inviter: strings.Repeat("x", 300), Organization: "O", Role: "R", Email: "a@b.co", SignInURL: "u"}.Render()
	if len(long) > 140 || !strings.Contains(long, "...") {
		t.Errorf("a 300 character name left a %d byte subject: %q", len(long), long)
	}
}

// inviteMailRig is the invitation rig with an inviter in the users table and a Fake
// sender, which the tests switch on and off.
type inviteMailRig struct {
	*invitationRig
	fake *huddlemail.Fake
}

func newInviteMailRig(t *testing.T, configured bool) *inviteMailRig {
	t.Helper()
	rig := &inviteMailRig{invitationRig: newInvitationRig(t), fake: &huddlemail.Fake{}}
	if err := sqlc.New(rig.pool).UpsertUser(context.Background(), sqlc.UpsertUserParams{Subject: subAdmin, Name: "Ada Admin", Email: "ada@example.com"}); err != nil {
		t.Fatal(err)
	}
	if configured {
		rig.invitations.WithMailer(InvitationMailer{Sender: rig.fake, From: "rik@immutablesoftware.dev", PublicURL: "https://huddle.example"})
	}
	return rig
}

func (rig *inviteMailRig) status(t *testing.T, id string) (string, bool) {
	t.Helper()
	var status string
	var attempted *time.Time
	if err := rig.pool.QueryRow(context.Background(), `SELECT email_status, email_attempted_at FROM organization_invitations WHERE id = $1`, id).Scan(&status, &attempted); err != nil {
		t.Fatal(err)
	}
	return status, attempted != nil
}

func (rig *inviteMailRig) resend(t *testing.T, as, org, id string, want int) Invitation {
	t.Helper()
	rec := rig.do(t, as, http.MethodPost, OrganizationsPath+"/"+org+"/invitations/"+id+"/resend", "")
	if rec.Code != want {
		t.Fatalf("POST resend as %s = %d %s, want %d", as, rec.Code, rec.Body, want)
	}
	var inv Invitation
	if want == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &inv); err != nil {
			t.Fatal(err)
		}
	}
	return inv
}

func TestInvitationCreateSendsOneEmail(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, true)
	proj := rig.do(t, subAdmin, http.MethodPost, OrganizationsPath+"/acme/projects", `{"slug":"web","name":"Web"}`)
	if proj.Code != http.StatusCreated {
		t.Fatalf("create project = %d %s", proj.Code, proj.Body)
	}
	inv := rig.invite(t, subAdmin, "acme", `{"email":"Invitee@Example.com","role":"Contributor","project":"web"}`, http.StatusCreated)
	sent := rig.fake.Sent()
	if len(sent) != 1 {
		t.Fatalf("%d emails sent, want 1", len(sent))
	}
	m := sent[0]
	if len(m.To) != 1 || m.To[0] != inviteeMail || m.From.Email != "rik@immutablesoftware.dev" {
		t.Errorf("sent to %v from %+v, want the normalized invitee from rik@immutablesoftware.dev", m.To, m.From)
	}
	for _, want := range []string{"Ada Admin invited you", "the project Web in the organization ACME", "Contributor", "https://huddle.example", inviteeMail} {
		if !strings.Contains(m.Text, want) {
			t.Errorf("text lacks %q:\n%s", want, m.Text)
		}
	}
	if inv.EmailStatus != EmailStatusSent || inv.EmailAttemptedAt == nil {
		t.Errorf("response status %q attempted %v, want sent with a time", inv.EmailStatus, inv.EmailAttemptedAt)
	}
	if status, attempted := rig.status(t, inv.ID); status != EmailStatusSent || !attempted {
		t.Errorf("stored status %q attempted %v, want sent and attempted", status, attempted)
	}
	if got := rig.pending(t, subAdmin); len(got) != 1 || got[0].EmailStatus != EmailStatusSent {
		t.Errorf("listed %+v, want one sent invitation", got)
	}
}

func TestInvitationSurvivesAFailedSend(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, true)
	rig.fake.Err = errors.New("SES: AccessDenied")
	inv := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if inv.EmailStatus != EmailStatusFailed {
		t.Errorf("status = %q, want failed", inv.EmailStatus)
	}
	if rig.pendingRows(t) != 1 {
		t.Fatal("a failed send left no invitation")
	}
	if status, attempted := rig.status(t, inv.ID); status != EmailStatusFailed || !attempted {
		t.Errorf("stored status %q attempted %v, want failed and attempted", status, attempted)
	}
	// The invitation still works at sign-in.
	if got := rig.gate(settings.SignupInviteOnly, subInvitee, inviteeMail); got != 0 {
		t.Errorf("sign-in with a failed-send invitation = %d, want 0 (admitted)", got)
	}
}

func TestInvitationWithNoMailSender(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, false)
	inv := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if inv.EmailStatus != EmailStatusNotConfigured || inv.EmailAttemptedAt != nil {
		t.Errorf("status %q attempted %v, want not_configured and never attempted", inv.EmailStatus, inv.EmailAttemptedAt)
	}
	if status, attempted := rig.status(t, inv.ID); status != EmailStatusNotConfigured || attempted {
		t.Errorf("stored status %q attempted %v, want not_configured, not attempted", status, attempted)
	}
	// A resend with nothing configured sends nothing and says so.
	if got := rig.resend(t, subAdmin, "acme", inv.ID, http.StatusOK); got.EmailStatus != EmailStatusNotConfigured {
		t.Errorf("resend status = %q, want not_configured", got.EmailStatus)
	}
	if n := len(rig.fake.Sent()); n != 0 {
		t.Errorf("%d emails sent with no sender configured", n)
	}
	// A mailer missing its public address or From is just as unconfigured.
	for i, m := range []InvitationMailer{{Sender: rig.fake, From: "rik@immutablesoftware.dev"}, {Sender: rig.fake, PublicURL: "https://h.example"}, {From: "rik@immutablesoftware.dev", PublicURL: "https://h.example"}} {
		rig.invitations.WithMailer(m)
		half := rig.invite(t, subAdmin, "acme", `{"email":"half`+string(rune('a'+i))+`@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
		if half.EmailStatus != EmailStatusNotConfigured {
			t.Errorf("half-configured mailer %d: status %q, want not_configured", i, half.EmailStatus)
		}
	}
	if n := len(rig.fake.Sent()); n != 0 {
		t.Errorf("%d emails sent by a half-configured mailer", n)
	}
}

func TestInvitationResend(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, true)
	rig.fake.Err = errors.New("SES: throttled")
	inv := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	if inv.EmailStatus != EmailStatusFailed || len(rig.fake.Sent()) != 0 {
		t.Fatalf("setup: status %q, %d sent", inv.EmailStatus, len(rig.fake.Sent()))
	}

	// Within the interval it is refused and sends nothing, even once SES works.
	rig.fake.Err = nil
	rig.clock.add(ResendInterval - time.Second)
	rig.resend(t, subAdmin, "acme", inv.ID, http.StatusTooManyRequests)
	if len(rig.fake.Sent()) != 0 {
		t.Fatal("a paced resend sent an email")
	}

	// At the interval it sends, and the status moves from failed to sent.
	rig.clock.add(time.Second)
	got := rig.resend(t, subAdmin, "acme", inv.ID, http.StatusOK)
	if got.EmailStatus != EmailStatusSent || len(rig.fake.Sent()) != 1 {
		t.Errorf("resend status %q with %d sent, want sent and 1", got.EmailStatus, len(rig.fake.Sent()))
	}
	if status, _ := rig.status(t, inv.ID); status != EmailStatusSent {
		t.Errorf("stored status %q, want sent", status)
	}
	// And that send paces the next one.
	rig.resend(t, subAdmin, "acme", inv.ID, http.StatusTooManyRequests)

	// A resend that fails again is recorded as failed.
	rig.clock.add(ResendInterval)
	rig.fake.Err = errors.New("down")
	if got := rig.resend(t, subAdmin, "acme", inv.ID, http.StatusOK); got.EmailStatus != EmailStatusFailed {
		t.Errorf("failed resend status = %q, want failed", got.EmailStatus)
	}
}

func TestInvitationResendRules(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, true)
	inv := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	rig.clock.add(ResendInterval)

	// Another organization's invitation id is not found there.
	other := rig.createOrg(t, "other")
	rig.resend(t, subAdmin, other, inv.ID, http.StatusNotFound)
	rig.resend(t, subAdmin, "acme", "not-a-uuid", http.StatusNotFound)
	rig.resend(t, subAdmin, "acme", "00000000-0000-4000-8000-000000000000", http.StatusNotFound)
	// Someone who cannot read the organization's bindings is refused by the guard.
	rig.resend(t, subNobody, "acme", inv.ID, http.StatusForbidden)
	// An Organization Admin may not grant Owner, so may not resend that invitation.
	owner := rig.invite(t, subAdmin, "acme", `{"email":"boss@example.com","role":"`+db.OrganizationOwnerRole+`"}`, http.StatusCreated)
	rig.clock.add(ResendInterval)
	rig.resend(t, subInvAdmin, "acme", owner.ID, http.StatusForbidden)
	if n := len(rig.fake.Sent()); n != 2 {
		t.Errorf("%d emails sent, want only the two on creation", n)
	}

	// An expired invitation is gone.
	rig.clock.add(InvitationTTL)
	rig.resend(t, subAdmin, "acme", inv.ID, http.StatusNotFound)
}

// TestClaimInvitationResendIsAtomic pins the claim itself, below the handler's
// own checks: the claim stamps the attempt, so a second one in the interval
// finds nothing (two resends at once send one email), and it refuses an
// expired invitation even if a caller skipped the handler's read.
func TestClaimInvitationResendIsAtomic(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, true)
	inv := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	q := sqlc.New(rig.pool)
	var id, org pgtype.UUID
	if err := rig.pool.QueryRow(context.Background(), `SELECT id, organization_id FROM organization_invitations WHERE id = $1`, inv.ID).Scan(&id, &org); err != nil {
		t.Fatal(err)
	}
	now := rig.clock.Now().Add(ResendInterval)
	claim := func(at time.Time) error {
		_, err := q.ClaimInvitationResend(context.Background(), sqlc.ClaimInvitationResendParams{ID: id, OrganizationID: org, Now: pgTime(at), Cutoff: pgTime(at.Add(-ResendInterval))})
		return err
	}
	if err := claim(now); err != nil {
		t.Fatalf("first claim: %v", err)
	}
	if err := claim(now.Add(time.Second)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("second claim a second later = %v, want no rows: the first must stamp the attempt", err)
	}
	if err := claim(now.Add(ResendInterval)); err != nil {
		t.Errorf("claim after the interval: %v", err)
	}
	if err := claim(inv.ExpiresAt.Add(ResendInterval * 3)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("claim after expiry = %v, want no rows", err)
	}
}

// A client that hangs up while the email is sent does not stop the status
// being recorded.
func TestInvitationStatusIsRecordedAfterTheClientHangsUp(t *testing.T) {
	t.Parallel()
	rig := newInviteMailRig(t, true)
	inv := rig.invite(t, subAdmin, "acme", `{"email":"invitee@example.com","role":"`+db.OrganizationAdminRole+`"}`, http.StatusCreated)
	q := sqlc.New(rig.pool)
	var id, orgID pgtype.UUID
	if err := rig.pool.QueryRow(context.Background(), `SELECT id, organization_id FROM organization_invitations WHERE id = $1`, inv.ID).Scan(&id, &orgID); err != nil {
		t.Fatal(err)
	}
	row, err := q.GetInvitation(context.Background(), sqlc.GetInvitationParams{ID: id, OrganizationID: orgID})
	if err != nil {
		t.Fatal(err)
	}
	org, err := q.GetOrganization(context.Background(), orgID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), `UPDATE organization_invitations SET email_status = 'none', email_attempted_at = NULL WHERE id = $1`, inv.ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rig.invitations.deliver(ctx, row, org, rig.clock.Now())
	if status, attempted := rig.status(t, inv.ID); status != EmailStatusSent || !attempted {
		t.Errorf("stored status %q attempted %v after a cancelled request, want sent and attempted", status, attempted)
	}
}
