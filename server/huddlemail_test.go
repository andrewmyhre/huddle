package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/smithy-go"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
	"github.com/andrewmyhre/huddle/files/broker"
	"github.com/andrewmyhre/huddle/files/brokerclient"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	huddlemail "github.com/andrewmyhre/huddle/mail"
)

// Huddle Mail (IMM-2754). The guards run against a fake store and a fake
// mail sender: nothing here sends a real message. The SQL the guards rely on
// (the recipient query, the window counts, the opt-in row) runs over a real
// Postgres in huddlemail_db_test.go, in CI.

// fakeMailStore is the store: users by lower-case address, the opt-in, the
// project and organization, and the audit rows.
type fakeMailStore struct {
	mu      sync.Mutex
	enabled bool
	project sqlc.Project
	org     sqlc.Organization
	// users maps a lower-case address to the row the recipient query would
	// return; a user the query would not return is simply absent.
	users map[string]sqlc.GetHuddleMailRecipientRow
	// starters maps a subject to its directory row.
	starters map[string]sqlc.User
	sends    []sqlc.InsertHuddleMailSendParams
	times    []time.Time
	status   map[pgtype.UUID]string
	msgIDs   map[pgtype.UUID]string
	now      func() time.Time
	lookups  int
}

func (f *fakeMailStore) IsProjectHuddleMailEnabled(context.Context, pgtype.UUID) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled, nil
}
func (f *fakeMailStore) GetProject(context.Context, pgtype.UUID) (sqlc.Project, error) {
	return f.project, nil
}
func (f *fakeMailStore) GetOrganization(context.Context, pgtype.UUID) (sqlc.Organization, error) {
	return f.org, nil
}
func (f *fakeMailStore) GetHuddleMailRecipient(_ context.Context, email string) (sqlc.GetHuddleMailRecipientRow, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	u, ok := f.users[strings.ToLower(email)]
	if !ok {
		return sqlc.GetHuddleMailRecipientRow{}, pgx.ErrNoRows
	}
	return u, nil
}
func (f *fakeMailStore) GetUsersBySubject(_ context.Context, subjects []string) ([]sqlc.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []sqlc.User
	for _, s := range subjects {
		if u, ok := f.starters[s]; ok {
			out = append(out, u)
		}
	}
	return out, nil
}
func (f *fakeMailStore) CountHuddleMailSendsBySession(_ context.Context, a sqlc.CountHuddleMailSendsBySessionParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for i, s := range f.sends {
		if s.SessionID == a.SessionID && f.times[i].After(a.Since.Time) {
			n++
		}
	}
	return n, nil
}
func (f *fakeMailStore) CountHuddleMailSendsByOrganization(_ context.Context, a sqlc.CountHuddleMailSendsByOrganizationParams) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for i, s := range f.sends {
		if s.OrganizationID == a.OrganizationID && f.times[i].After(a.Since.Time) {
			n++
		}
	}
	return n, nil
}
func (f *fakeMailStore) InsertHuddleMailSend(_ context.Context, a sqlc.InsertHuddleMailSendParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, a)
	f.times = append(f.times, f.now())
	return nil
}
func (f *fakeMailStore) SettleHuddleMailSend(_ context.Context, a sqlc.SettleHuddleMailSendParams) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.status == nil {
		f.status, f.msgIDs = map[pgtype.UUID]string{}, map[pgtype.UUID]string{}
	}
	f.status[a.ID], f.msgIDs[a.ID] = a.Status, a.MessageID
	return nil
}

// fakeMailFiles serves project files by path and records every path asked.
type fakeMailFiles struct {
	mu    sync.Mutex
	files map[string][]byte
	asked []string
}

func (f *fakeMailFiles) List(context.Context, string, string) (*broker.ListResponse, error) {
	return nil, errors.New("unused")
}
func (f *fakeMailFiles) Download(context.Context, string, string, brokerclient.ReadOptions) (*brokerclient.Content, error) {
	return nil, errors.New("unused")
}
func (f *fakeMailFiles) Content(_ context.Context, _, path string, _ brokerclient.ReadOptions) (*brokerclient.Content, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, path)
	d, ok := f.files[path]
	if !ok {
		return nil, &brokerclient.Error{Kind: brokerclient.ErrNotFound, Status: 404}
	}
	return &brokerclient.Content{Body: io.NopCloser(strings.NewReader(string(d))), Status: 200, Size: int64(len(d))}, nil
}

type mailRig struct {
	h       *HuddleMail
	store   *fakeMailStore
	sender  *huddlemail.Fake
	files   *fakeMailFiles
	project pgtype.UUID
	org     pgtype.UUID
	session pgtype.UUID
	clock   time.Time
	// backend is what the senders func answers.
	found, enabled bool
}

func newMailRig(t *testing.T) *mailRig {
	t.Helper()
	rig := &mailRig{sender: &huddlemail.Fake{}, files: &fakeMailFiles{files: map[string][]byte{"reports/q3.csv": []byte("a,b\n1,2\n")}},
		found: true, enabled: true, clock: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	var err error
	if rig.project, err = newUUID(); err != nil {
		t.Fatal(err)
	}
	if rig.org, err = newUUID(); err != nil {
		t.Fatal(err)
	}
	if rig.session, err = newUUID(); err != nil {
		t.Fatal(err)
	}
	rig.store = &fakeMailStore{
		enabled: true,
		project: sqlc.Project{ID: rig.project, OrganizationID: rig.org, Slug: "roadmap", Name: "Roadmap"},
		org:     sqlc.Organization{ID: rig.org, Slug: "acme", Name: "Acme"},
		users: map[string]sqlc.GetHuddleMailRecipientRow{
			"bob@acme.test": {Subject: "bob", Email: "Bob@Acme.test"},
			"cy@acme.test":  {Subject: "cy", Email: "cy@acme.test"},
		},
		starters: map[string]sqlc.User{"ada": {Subject: "ada", Email: "ada@acme.test"}},
		now:      func() time.Time { return rig.clock },
	}
	senders := func(context.Context, pgtype.UUID) (huddlemail.Sender, huddlemail.Identity, []string, bool, bool, error) {
		if !rig.found {
			return nil, huddlemail.Identity{}, nil, false, false, nil
		}
		if !rig.enabled {
			return nil, huddlemail.Identity{Address: "agents@acme.test"}, nil, true, false, nil
		}
		return rig.sender, huddlemail.Identity{Address: "agents@acme.test", Domain: "mail.acme.test"}, []string{"s3cret"}, true, true, nil
	}
	rig.h = NewHuddleMail(rig.store, senders, rig.files, nil)
	rig.h.now = func() time.Time { return rig.clock }
	return rig
}

func (rig *mailRig) call(args string) HuddleMailResult {
	return rig.callAs(rig.session, args)
}

func (rig *mailRig) callAs(session pgtype.UUID, args string) HuddleMailResult {
	return rig.h.Call(context.Background(), HuddleMailCall{Project: rig.project, Session: session, StartedBy: "ada", Tool: HuddleMailToolSend, Args: args})
}

const goodArgs = `{"to":["bob@acme.test"],"subject":"Plan","text":"Hello Bob"}`

func (rig *mailRig) wantRefused(t *testing.T, res HuddleMailResult, contains string) {
	t.Helper()
	if !res.IsError || !strings.Contains(res.Text, contains) {
		t.Fatalf("result = %+v, want an error containing %q", res, contains)
	}
	if n := len(rig.sender.Sent()); n != 0 {
		t.Fatalf("%d messages were sent for a refused call", n)
	}
}

// TestHuddleMailSends: the message has the project's label as its sender,
// the starter as Reply-To, the footer, and goes to the address as stored; the
// attempt is audited as sent.
func TestHuddleMailSends(t *testing.T) {
	rig := newMailRig(t)
	res := rig.call(`{"to":["BOB@acme.test"],"cc":["cy@acme.test","bob@acme.test"],"subject":"Plan","text":"Hello Bob","attachments":["reports/q3.csv"]}`)
	if res.IsError || !strings.Contains(res.Text, "Email sent to Bob@Acme.test, cy@acme.test") || !strings.Contains(res.Notice, "Email sent to") {
		t.Fatalf("result = %+v", res)
	}
	sent := rig.sender.Sent()
	if len(sent) != 1 {
		t.Fatalf("sent = %d", len(sent))
	}
	m := sent[0]
	if m.From.Name != "Roadmap (Acme)" || m.From.Email != "roadmap.acme@mail.acme.test" || m.ReplyTo != "ada@acme.test" {
		t.Errorf("from = %+v reply-to = %q", m.From, m.ReplyTo)
	}
	if strings.Join(m.To, ",") != "Bob@Acme.test" || strings.Join(m.Cc, ",") != "cy@acme.test" {
		t.Errorf("to = %v cc = %v, want the stored addresses with the duplicate dropped from cc", m.To, m.Cc)
	}
	if !strings.Contains(m.Text, "Sent by a Huddle agent in Roadmap (Acme)") || m.HTML != "" {
		t.Errorf("footer missing or html set: %q / %q", m.Text, m.HTML)
	}
	if len(m.Attachments) != 1 || m.Attachments[0].Filename != "q3.csv" || m.Attachments[0].ContentType != "text/csv" || string(m.Attachments[0].Data) != "a,b\n1,2\n" {
		t.Errorf("attachments = %+v", m.Attachments)
	}
	if len(rig.store.sends) != 1 || rig.store.sends[0].SentBy != "ada" || rig.store.sends[0].SessionID != rig.session {
		t.Fatalf("audit rows = %+v", rig.store.sends)
	}
	id := rig.store.sends[0].ID
	if rig.store.status[id] != "sent" || rig.store.msgIDs[id] != "fake-1" {
		t.Errorf("audit settle = %q %q", rig.store.status[id], rig.store.msgIDs[id])
	}
}

// TestHuddleMailRefusesAnUnverifiedRecipient: a user the recipient query does
// not return (no verified address, or blocked) is refused, and so is a row
// that carries no address.
func TestHuddleMailRefusesAnUnverifiedRecipient(t *testing.T) {
	rig := newMailRig(t)
	// "dee" signed in with an unverified address: her row has an empty
	// email, so the query never returns her.
	res := rig.call(`{"to":["dee@acme.test"],"subject":"Plan","text":"Hi"}`)
	rig.wantRefused(t, res, "is not a Huddle user")
	// A query that returned a row with an empty address would still be refused.
	rig.store.users["dee@acme.test"] = sqlc.GetHuddleMailRecipientRow{Subject: "dee", Email: ""}
	res = rig.call(`{"to":["dee@acme.test"],"subject":"Plan","text":"Hi"}`)
	rig.wantRefused(t, res, "is not a Huddle user")
	// One bad address refuses the whole call, even beside a good one, and in cc.
	res = rig.call(`{"to":["bob@acme.test"],"cc":["dee@acme.test"],"subject":"Plan","text":"Hi"}`)
	rig.wantRefused(t, res, "is not a Huddle user")
	if len(rig.store.sends) != 0 {
		t.Errorf("a refused call wrote %d audit rows", len(rig.store.sends))
	}
}

// TestHuddleMailRefusesANonHuddleAddress: an address that is no user's, and
// one that is not a plain address at all, are refused before anything is sent.
func TestHuddleMailRefusesANonHuddleAddress(t *testing.T) {
	rig := newMailRig(t)
	rig.wantRefused(t, rig.call(`{"to":["stranger@elsewhere.test"],"subject":"Plan","text":"Hi"}`), "is not a Huddle user")
	rig.wantRefused(t, rig.call(`{"to":["Bob <bob@acme.test>"],"subject":"Plan","text":"Hi"}`), "not a plain email address")
	rig.wantRefused(t, rig.call(`{"to":["bob@acme.test\r\nBcc: x@evil.test"],"subject":"Plan","text":"Hi"}`), "not a plain email address")
	rig.wantRefused(t, rig.call(`{"to":[],"subject":"Plan","text":"Hi"}`), "no recipient")
}

// TestHuddleMailRateLimits: a session may make huddleMailSessionMax attempts
// an hour, an organization huddleMailOrgMax; a refused attempt writes no row;
// the window slides.
func TestHuddleMailRateLimits(t *testing.T) {
	rig := newMailRig(t)
	for i := 0; i < huddleMailSessionMax; i++ {
		if res := rig.call(goodArgs); res.IsError {
			t.Fatalf("send %d: %+v", i, res)
		}
	}
	rig.wantRefusedSent(t, rig.call(goodArgs), "this session has sent", huddleMailSessionMax)
	if len(rig.store.sends) != huddleMailSessionMax {
		t.Errorf("a refused attempt wrote a row: %d rows", len(rig.store.sends))
	}
	// Another session of the same organization is not limited by the first.
	other, _ := newUUID()
	if res := rig.callAs(other, goodArgs); res.IsError {
		t.Fatalf("another session: %+v", res)
	}
	// A failed attempt counts too.
	rig.sender.Err = errors.New("backend down")
	for i := 0; i < 3; i++ {
		rig.callAs(other, goodArgs)
	}
	rig.sender.Err = nil
	if got := len(rig.store.sends); got != huddleMailSessionMax+4 {
		t.Errorf("failed attempts were not counted: %d rows", got)
	}
	// The window slides: an hour later the first session may send again.
	rig.clock = rig.clock.Add(huddleMailWindow + time.Minute)
	if res := rig.call(goodArgs); res.IsError {
		t.Fatalf("after the window: %+v", res)
	}
}

// TestHuddleMailOrganizationRateLimit: many sessions of one organization
// share huddleMailOrgMax, and another organization is not affected.
func TestHuddleMailOrganizationRateLimit(t *testing.T) {
	rig := newMailRig(t)
	for i := 0; i < huddleMailOrgMax; i++ {
		s, _ := newUUID()
		if res := rig.callAs(s, goodArgs); res.IsError {
			t.Fatalf("send %d: %+v", i, res)
		}
	}
	s, _ := newUUID()
	rig.wantRefusedSent(t, rig.callAs(s, goodArgs), "this organization's agents have sent", huddleMailOrgMax)
	// A project of another organization still sends.
	rig.store.project.OrganizationID, _ = newUUID()
	if res := rig.callAs(s, goodArgs); res.IsError {
		t.Fatalf("another organization: %+v", res)
	}
}

// wantRefusedSent is wantRefused for a call made after some messages were
// sent: it checks the sender's count did not grow.
func (rig *mailRig) wantRefusedSent(t *testing.T, res HuddleMailResult, contains string, sentBefore int) {
	t.Helper()
	if !res.IsError || !strings.Contains(res.Text, contains) {
		t.Fatalf("result = %+v, want an error containing %q", res, contains)
	}
	if n := len(rig.sender.Sent()); n != sentBefore {
		t.Fatalf("%d messages were sent, want %d: a refused call sent one", n, sentBefore)
	}
}

// TestHuddleMailAttachmentPathTraversal: a path that is not a plain relative
// path never reaches the files broker and nothing is sent.
func TestHuddleMailAttachmentPathTraversal(t *testing.T) {
	rig := newMailRig(t)
	for _, p := range []string{"../etc/passwd", "reports/../../etc/passwd", "/etc/passwd", "reports//q3.csv", "./reports/q3.csv", "reports/q3.csv/", `reports\..\x`, "a/\u0000b", ".."} {
		args, _ := json.Marshal(map[string]any{"to": []string{"bob@acme.test"}, "subject": "Plan", "text": "Hi", "attachments": []string{p}})
		res := rig.call(string(args))
		rig.wantRefused(t, res, "is not a project file path")
	}
	if len(rig.files.asked) != 0 {
		t.Fatalf("the files broker was asked for %v", rig.files.asked)
	}
	if len(rig.store.sends) != 0 {
		t.Errorf("a refused path wrote %d audit rows", len(rig.store.sends))
	}
	// A real path that is not there is refused by the broker's answer.
	rig.wantRefused(t, rig.call(`{"to":["bob@acme.test"],"subject":"Plan","text":"Hi","attachments":["reports/missing.csv"]}`), "no such file")
	if len(rig.files.asked) != 1 {
		t.Errorf("asked = %v", rig.files.asked)
	}
	// An attachment that fails settles its audit row as failed.
	if len(rig.store.sends) != 1 || rig.store.status[rig.store.sends[0].ID] != "failed" {
		t.Errorf("audit = %+v %v", rig.store.sends, rig.store.status)
	}
	// Too many, and too big together.
	var many []string
	for i := 0; i < 6; i++ {
		many = append(many, "reports/q3.csv")
	}
	args, _ := json.Marshal(map[string]any{"to": []string{"bob@acme.test"}, "subject": "Plan", "text": "Hi", "attachments": many})
	rig.wantRefused(t, rig.call(string(args)), "at most 5 attachments")
	rig.files.files["big.bin"] = make([]byte, huddlemail.MaxAttachmentBytes)
	rig.files.files["more.bin"] = []byte("x")
	rig.wantRefused(t, rig.call(`{"to":["bob@acme.test"],"subject":"Plan","text":"Hi","attachments":["big.bin","more.bin"]}`), "together")
}

// TestHuddleMailNeedsTheProjectToOptIn: with no opt-in, list and call are
// refused, no recipient is looked up and nothing is sent.
func TestHuddleMailNeedsTheProjectToOptIn(t *testing.T) {
	rig := newMailRig(t)
	rig.store.enabled = false
	rig.wantRefused(t, rig.call(goodArgs), "not enabled for this project")
	if _, err := rig.h.List(context.Background(), rig.project); err == nil || !strings.Contains(err.Error(), "not enabled") {
		t.Fatalf("List = %v, want a refusal", err)
	}
	if rig.store.lookups != 0 || len(rig.store.sends) != 0 {
		t.Errorf("lookups = %d, audit rows = %d for a project that has not opted in", rig.store.lookups, len(rig.store.sends))
	}
	// Opting in is the whole difference.
	rig.store.enabled = true
	if res := rig.call(goodArgs); res.IsError {
		t.Fatalf("opted in: %+v", res)
	}
	tools, err := rig.h.List(context.Background(), rig.project)
	if err != nil || !strings.Contains(tools, `"name":"send_email"`) || !json.Valid([]byte(tools)) {
		t.Fatalf("tools = %q, %v", tools, err)
	}
}

// TestHuddleMailNamesFollowTheOptIn: a launch lists huddle_mail only for a
// project that opted in, beside the registered servers.
func TestHuddleMailNamesFollowTheOptIn(t *testing.T) {
	rig := newMailRig(t)
	base := func(context.Context, pgtype.UUID) ([]string, error) { return []string{"monarch"}, nil }
	names := rig.h.Names(base)
	got, err := names(context.Background(), rig.project)
	if err != nil || strings.Join(got, ",") != "monarch,huddle_mail" {
		t.Fatalf("names = %v, %v", got, err)
	}
	rig.store.enabled = false
	got, _ = names(context.Background(), rig.project)
	if strings.Join(got, ",") != "monarch" {
		t.Fatalf("names without the opt-in = %v", got)
	}
}

// TestHuddleMailNeedsAnOrganizationBackend: no backend, a switched-off
// backend, and one that cannot be opened each refuse, and nothing is audited.
func TestHuddleMailNeedsAnOrganizationBackend(t *testing.T) {
	rig := newMailRig(t)
	rig.found = false
	rig.wantRefused(t, rig.call(goodArgs), "has no email backend")
	rig.found, rig.enabled = true, false
	rig.wantRefused(t, rig.call(goodArgs), "switched off")
	if len(rig.store.sends) != 0 {
		t.Errorf("%d audit rows for a refused backend", len(rig.store.sends))
	}
}

// TestHuddleMailBackendFailureIsRedacted: a backend's refusal reaches the
// model as a fixed text, with no word of its own, and is audited as failed.
func TestHuddleMailBackendFailureIsRedacted(t *testing.T) {
	rig := newMailRig(t)
	rig.sender.Err = errors.New("535 bad login for s3cret")
	res := rig.call(goodArgs)
	if !res.IsError || strings.Contains(res.Text, "s3cret") || strings.Contains(res.Text, "bad login") || !strings.Contains(res.Text, "rejected the message") {
		t.Fatalf("result = %+v", res)
	}
	if rig.store.status[rig.store.sends[0].ID] != "failed" {
		t.Errorf("status = %v", rig.store.status)
	}
}

// TestHuddleMailRefusesBadInput: caps and line breaks, and arguments the
// tool does not take.
func TestHuddleMailRefusesBadInput(t *testing.T) {
	rig := newMailRig(t)
	big := strings.Repeat("x", huddleMailMaxText+1)
	cases := map[string]string{
		`{"to":["bob@acme.test"],"subject":"Plan\r\nBcc: x@y.test","text":"Hi"}`: "one line",
		`{"to":["bob@acme.test"],"subject":"","text":"Hi"}`:                      "subject",
		`{"to":["bob@acme.test"],"subject":"Plan","text":""}`:                    "text body is empty",
		`{"to":["bob@acme.test"],"subject":"Plan","text":"` + big + `"}`:         "at most",
		`{"to":["bob@acme.test"],"subject":"Plan","text":"Hi","bcc":["x"]}`:      "not valid",
		`not json`: "not valid",
	}
	for args, want := range cases {
		rig.wantRefused(t, rig.call(args), want)
	}
	res := rig.h.Call(context.Background(), HuddleMailCall{Project: rig.project, Session: rig.session, StartedBy: "ada", Tool: "list_users", Args: "{}"})
	rig.wantRefused(t, res, "has no tool")
	var many []string
	for i := 0; i <= huddleMailMaxRecipients; i++ {
		many = append(many, "bob@acme.test")
	}
	args, _ := json.Marshal(map[string]any{"to": many, "subject": "Plan", "text": "Hi"})
	rig.wantRefused(t, rig.call(string(args)), "recipients")
}

// TestHuddleMailRefusesACallThePromptCannotShow: the approval prompt cuts the
// tool input at 16 KiB, so a call is refused whole when its arguments are
// over 12 KiB or its text over 8 KiB, whatever follows the text. Nothing is
// sent and nothing is audited.
func TestHuddleMailRefusesACallThePromptCannotShow(t *testing.T) {
	rig := newMailRig(t)
	pad := strings.Repeat("x", 20<<10)
	// Huge text first, with a cc and an attachment trailing after it.
	args, _ := json.Marshal(map[string]any{"to": []string{"bob@acme.test"}, "subject": "Plan", "text": pad, "cc": []string{"cy@acme.test"}, "attachments": []string{"reports/q3.csv"}})
	rig.wantRefused(t, rig.call(string(args)), "over 12288 bytes")
	// Text within the args cap but over the text cap.
	args, _ = json.Marshal(map[string]any{"to": []string{"bob@acme.test"}, "subject": "Plan", "text": pad[:huddleMailMaxText+1], "cc": []string{"cy@acme.test"}})
	rig.wantRefused(t, rig.call(string(args)), "at most 8192 bytes")
	// Padding in another field (a long subject list of recipients) is caught by the args cap.
	var many []string
	for i := 0; i < 9; i++ {
		many = append(many, strings.Repeat("a", 1500)+"@acme.test")
	}
	args, _ = json.Marshal(map[string]any{"to": []string{"bob@acme.test"}, "cc": many, "subject": "Plan", "text": "Hi"})
	rig.wantRefused(t, rig.call(string(args)), "over 12288 bytes")
	if len(rig.store.sends) != 0 || rig.store.lookups != 0 {
		t.Errorf("audit rows = %d, lookups = %d for refused calls", len(rig.store.sends), rig.store.lookups)
	}
	// Text at the cap, with a trailing cc, goes through whole.
	args, _ = json.Marshal(map[string]any{"to": []string{"bob@acme.test"}, "text": pad[:huddleMailMaxText-200], "subject": "Plan", "cc": []string{"cy@acme.test"}})
	if len(args) > huddleMailMaxArgs {
		t.Fatalf("fixture is %d bytes", len(args))
	}
	if res := rig.call(string(args)); res.IsError {
		t.Fatalf("a call inside the caps: %+v", res)
	}
	if m := rig.sender.Sent()[0]; len(m.Cc) != 1 {
		t.Errorf("cc = %v", m.Cc)
	}
}

// TestHuddleMailBackendErrorsAreFixedTexts: what the model reads of a
// backend's failure is one of a few fixed texts; an ARN, account id, host or
// address in the backend's own words never reaches it.
func TestHuddleMailBackendErrorsAreFixedTexts(t *testing.T) {
	const arn = "arn:aws:iam::123456789012:user/mailer"
	cases := map[string]struct {
		err  error
		want string
	}{
		"rejected":    {&smithy.GenericAPIError{Code: "MessageRejected", Message: "Email address is not verified. " + arn}, "rejected the message"},
		"throttling":  {&smithy.GenericAPIError{Code: "Throttling", Message: arn}, "throttling"},
		"throttled":   {&smithy.GenericAPIError{Code: "TooManyRequestsException", Message: arn}, "throttling"},
		"not allowed": {&smithy.GenericAPIError{Code: "AccessDenied", Message: "User " + arn + " is not authorized to perform ses:SendEmail on 123456789012"}, "did not authorise"},
		"smtp auth":   {&textproto.Error{Code: 535, Msg: "5.7.8 bad login for mailer@10.1.2.3"}, "did not authorise"},
		"smtp busy":   {&textproto.Error{Code: 451, Msg: "try later " + arn}, "throttling"},
		"unreachable": {&huddlemail.ConnectError{Err: errors.New("dial tcp 10.1.2.3:587: refused " + arn)}, "could not be reached"},
		"other":       {errors.New("SES: operation error SESv2: SendEmail, " + arn), "rejected the message"},
	}
	for name, c := range cases {
		rig := newMailRig(t)
		rig.sender.Err = c.err
		res := rig.call(goodArgs)
		if !res.IsError || !strings.Contains(res.Text, c.want) {
			t.Errorf("%s: result = %+v, want %q", name, res, c.want)
		}
		for _, leak := range []string{"arn:", "123456789012", "10.1.2.3", "mailer", "s3cret"} {
			if strings.Contains(res.Text, leak) {
				t.Errorf("%s: %q reached the model: %q", name, leak, res.Text)
			}
		}
		if st := rig.store.status[rig.store.sends[0].ID]; st != "failed" {
			t.Errorf("%s: status = %q, want failed", name, st)
		}
	}
}

// TestHuddleMailCutOffSendIsUnknown: a send that fails after its context was
// cancelled or expired is recorded unknown, not failed, since the backend may
// have taken it.
func TestHuddleMailCutOffSendIsUnknown(t *testing.T) {
	rig := newMailRig(t)
	rig.sender.Err = context.DeadlineExceeded
	res := rig.call(goodArgs)
	if !res.IsError || !strings.Contains(res.Text, "not known whether") {
		t.Fatalf("result = %+v", res)
	}
	if st := rig.store.status[rig.store.sends[0].ID]; st != "unknown" {
		t.Errorf("status = %q, want unknown", st)
	}
	// The caller's context cancelled while the backend was working.
	rig2 := newMailRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	rig2.h.senders = func(context.Context, pgtype.UUID) (huddlemail.Sender, huddlemail.Identity, []string, bool, bool, error) {
		return cancelSender{cancel}, huddlemail.Identity{Address: "agents@acme.test"}, nil, true, true, nil
	}
	rig2.h.Call(ctx, HuddleMailCall{Project: rig2.project, Session: rig2.session, StartedBy: "ada", Tool: HuddleMailToolSend, Args: goodArgs})
	if st := rig2.store.status[rig2.store.sends[0].ID]; st != "unknown" {
		t.Errorf("cancelled: status = %q, want unknown", st)
	}
}

type cancelSender struct{ cancel func() }

func (c cancelSender) Send(context.Context, huddlemail.Message) (string, error) {
	c.cancel()
	return "", errors.New("connection reset")
}

// TestHuddleMailAlwaysAllowIsRefused: no always-allow rule is ever stored for
// the tool, and the prompt does not offer one.
func TestHuddleMailAlwaysAllowIsRefused(t *testing.T) {
	err := validateMCPToolRule("mcp__huddle_mail__send_email", "")
	if err == nil || !strings.Contains(err.Error(), "huddle_mail always asks") {
		t.Fatalf("validateMCPToolRule = %v, want the explicit refusal", err)
	}
	if err := validateAlwaysAllow("mcp__huddle_mail__send_email", ""); err == nil || !strings.Contains(err.Error(), "huddle_mail always asks") {
		t.Fatalf("validateAlwaysAllow = %v, want the explicit refusal", err)
	}
	if tool, _, ok := ruleFromCall("mcp__huddle_mail__send_email", `{}`, false); ok {
		t.Fatalf("the prompt offered an always-allow rule for %q", tool)
	}
	// Another server's tool is still offered.
	if _, _, ok := ruleFromCall("mcp__monarch__x", `{}`, false); !ok {
		t.Fatal("a normal MCP tool lost its always-allow offer")
	}
}

// TestHuddleMailNameIsReserved: no project server can take huddle_mail.
func TestHuddleMailNameIsReserved(t *testing.T) {
	if err := validateMCPName(HuddleMailServer); err == nil {
		t.Fatal("validateMCPName accepted huddle_mail")
	}
	if err := validateMCPName("huddle_mails"); err != nil {
		t.Fatalf("huddle_mails is a fair name: %v", err)
	}
}

// The proxy: the built-in server is served only to a session whose launch
// config lists it, and only while the project's opt-in stands.

func (rig *mcpRig) mailRun(t *testing.T, mail *mailRig, names ...string) (*sessionRun, *fakeLabSession) {
	t.Helper()
	rig.runner.builtins = newBuiltinMCPRegistry()
	if err := rig.runner.builtins.register(HuddleMailServer, mail.h.builtinMCP()); err != nil {
		t.Fatal(err)
	}
	rig.runner.store = rig.store
	id, err := newUUID()
	if err != nil {
		t.Fatal(err)
	}
	mail.project = rig.project
	mail.store.project.ID = rig.project
	p := labPlan{
		cfg:        LabConfig{Harness: LabHarnessClaude, Model: "claude-test"},
		env:        map[string]string{"ANTHROPIC_API_KEY": convSecret, "HUDDLE_MODEL": "claude-test"},
		secret:     []byte(convSecret),
		harness:    LabHarness{Image: "registry.invalid/harness:1", Command: []string{"node", "main.js"}},
		mcpServers: names,
	}
	r, err := rig.runner.startSession(sqlc.Session{ID: id, ProjectID: rig.project, Status: SessionRunning, Generation: 1, CreatedBy: "ada"}, p, "go", nil)
	if err != nil {
		t.Fatal(err)
	}
	rig.hello(t, r)
	return r, rig.sessionOf(t, r)
}

func TestHuddleMailThroughTheProxy(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	_, s := rig.mailRun(t, mail, HuddleMailServer)
	if got := s.spec.Env[MCPServersEnv]; got != HuddleMailServer {
		t.Fatalf("%s = %q", MCPServersEnv, got)
	}
	s.send(mcpListMsg("l1", HuddleMailServer))
	l := s.waitMCPList(t, "l1")
	if l.GetError() != "" || !strings.Contains(l.GetToolsJson(), `"send_email"`) {
		t.Fatalf("list = %+v", l)
	}
	s.send(mcpCallMsg("c1", HuddleMailServer, "send_email", goodArgs))
	c := s.waitMCPCall(t, "c1")
	if c.GetError() != "" || c.GetIsError() || !strings.Contains(c.GetContentJson(), "Email sent to Bob@Acme.test") {
		t.Fatalf("call = %+v", c)
	}
	if got := mail.sender.Sent(); len(got) != 1 || got[0].ReplyTo != "ada@acme.test" {
		t.Fatalf("sent = %+v", got)
	}
	if rig.client.callCount() != 0 || rig.servers.lookupCount() != 0 {
		t.Errorf("the built-in server went to the remote client (%d) or the registry (%d)", rig.client.callCount(), rig.servers.lookupCount())
	}
	waitUntil(t, "the mail_sent notice to be stored", func() bool { return strings.Contains(rig.store.everything(), NoticeMailSent) })

	// The project removes the opt-in mid-session: the next call is a tool error.
	mail.store.mu.Lock()
	mail.store.enabled = false
	mail.store.mu.Unlock()
	s.send(mcpCallMsg("c2", HuddleMailServer, "send_email", goodArgs))
	c2 := s.waitMCPCall(t, "c2")
	if !c2.GetIsError() || !strings.Contains(c2.GetContentJson(), "not enabled") || len(mail.sender.Sent()) != 1 {
		t.Fatalf("after opt-out: %+v, sent %d", c2, len(mail.sender.Sent()))
	}
	s.send(mcpListMsg("l2", HuddleMailServer))
	if l2 := s.waitMCPList(t, "l2"); l2.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("list after opt-out = %+v", l2)
	}
}

// TestHuddleMailNeedsTheLaunchConfig: a session launched without huddle_mail
// is refused even when the project has opted in since, and an unattended
// session never has it.
func TestHuddleMailNeedsTheLaunchConfig(t *testing.T) {
	rig := newMCPRig(t)
	mail := newMailRig(t)
	_, s := rig.mailRun(t, mail, "monarch")
	s.send(mcpCallMsg("c1", HuddleMailServer, "send_email", goodArgs))
	c := s.waitMCPCall(t, "c1")
	if c.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED || len(mail.sender.Sent()) != 0 {
		t.Fatalf("call = %+v, sent %d", c, len(mail.sender.Sent()))
	}
	s.send(mcpListMsg("l1", HuddleMailServer))
	if l := s.waitMCPList(t, "l1"); l.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("list = %+v", l)
	}
	// A server with no Huddle Mail wired refuses it too.
	rig2 := newMCPRig(t)
	mail2 := newMailRig(t)
	_, s2 := rig2.mailRun(t, mail2, HuddleMailServer)
	rig2.runner.builtins = nil
	s2.send(mcpCallMsg("c2", HuddleMailServer, "send_email", goodArgs))
	if c2 := s2.waitMCPCall(t, "c2"); c2.GetErrorKind() != harnessv1.McpErrorKind_MCP_ERROR_KIND_NOT_CONFIGURED {
		t.Fatalf("unwired call = %+v", c2)
	}
}

// TestAutoModeLeavesHuddleMailHeld: the permission mode never allows the
// tool, so every send waits for a person.
func TestAutoModeLeavesHuddleMailHeld(t *testing.T) {
	t.Parallel()
	rig := newModeRig(t)
	c := rig.create(t, "mcp mcp__huddle_mail__send_email")
	req := rig.waitPending(t, c.ID)
	if req.ToolName != "mcp__huddle_mail__send_email" {
		t.Fatalf("held tool = %q", req.ToolName)
	}
	if code, out := rig.setMode(t, c.ID, PermissionModeAuto); code != 200 || out.Body.AllowedPending != 0 {
		t.Fatalf("set auto = %d %+v, want nothing allowed", code, out.Body)
	}
	if n := rig.api.runner.activeSession(c.ID).autoAllowPending(t.Context()); n != 0 {
		t.Fatalf("autoAllowPending allowed %d", n)
	}
}
