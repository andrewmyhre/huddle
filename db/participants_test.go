package db

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	sqlc "github.com/andrewmyhre/huddle/db/sqlc"
)

// The participants model (IMM-2606, migration 000028) against Postgres:
// the owner trigger and backfill, the constraints, each state change with
// its audit row, and the mine scope in every listing query. The server's
// tests (server/sessionparticipants_test.go) run the handlers over an
// in-memory copy of these queries; these pin the SQL itself.

// addBy is f.add for a conversation started by someone other than u1. It
// inserts with that creator, so the owner trigger gives it that owner.
func (f *activityFixture) addBy(t *testing.T, n int, by string, project pgtype.UUID, status string, minutes int) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	id.Bytes[15] = byte(n)
	id.Bytes[6], id.Bytes[8] = 0x40, 0x80
	id.Valid = true
	ctx := context.Background()
	if _, err := f.q.CreateSession(ctx, sqlc.CreateSessionParams{
		ID: id, ProjectID: project, CreatedBy: by, HarnessKind: "h", ProviderName: "p", Model: "m", Status: status,
	}); err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE sessions SET updated_at = $2 WHERE id = $1`,
		id, f.t0.Add(time.Duration(minutes)*time.Minute)); err != nil {
		t.Fatalf("set updated_at: %v", err)
	}
	return id
}

func (f *activityFixture) participant(t *testing.T, id pgtype.UUID, user string) (sqlc.SessionParticipant, bool) {
	t.Helper()
	p, err := f.q.GetSessionParticipant(context.Background(), sqlc.GetSessionParticipantParams{SessionID: id, UserID: user})
	if err == pgx.ErrNoRows {
		return p, false
	}
	if err != nil {
		t.Fatalf("GetConversationParticipant: %v", err)
	}
	return p, true
}

func (f *activityFixture) invite(t *testing.T, id, project pgtype.UUID, user, by string) (sqlc.InviteSessionParticipantRow, error) {
	t.Helper()
	return f.q.InviteSessionParticipant(context.Background(), sqlc.InviteSessionParticipantParams{
		SessionID: id, UserID: user, InvitedBy: by, AuditID: newTestID(t), ProjectID: project,
	})
}

var testIDs atomic.Int64

// newTestID is a fresh audit id.
func newTestID(t *testing.T) pgtype.UUID {
	t.Helper()
	var id pgtype.UUID
	n := testIDs.Add(1)
	id.Bytes[0], id.Bytes[1], id.Bytes[2], id.Bytes[3] = 0xee, 0xee, byte(n>>8), byte(n)
	id.Bytes[6], id.Bytes[8] = 0x40, 0x80
	id.Valid = true
	return id
}

func (f *activityFixture) audits(t *testing.T) []string {
	t.Helper()
	rows, err := f.pool.Query(context.Background(), `SELECT actor || ' ' || action || ' ' || subject FROM project_audit_events WHERE kind = 'participant' ORDER BY at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

// TestConversationsGetTheirOwnerRow: a conversation a person starts has its
// owner row, joined, from the trigger, whichever query inserted it; one a
// token starts has none; the backfill statement does the same for existing
// rows.
func TestConversationsGetTheirOwnerRow(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	person := f.addBy(t, 1, "alice", f.pa1, "idle", 1)
	token := f.addBy(t, 2, "token:bot", f.pa1, "idle", 2)
	p, ok := f.participant(t, person, "alice")
	if !ok || p.Role != "owner" || p.State != "joined" || !p.JoinedAt.Valid || p.InvitedBy != "" {
		t.Fatalf("owner row = %+v (found %v), want an owner, joined", p, ok)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `SELECT count(*) FROM session_participants WHERE session_id = $1`, token).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a token's conversation has %d participants (err %v), want none", n, err)
	}
	// The backfill, as migration 000028 writes it, restores a lost owner row
	// and skips the token's.
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `DELETE FROM session_participants`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO session_participants (session_id, user_id, role, state, invited_by, invited_at, joined_at)
SELECT id, created_by, 'owner', 'joined', '', created_at, created_at
FROM sessions
WHERE created_by <> '' AND created_by NOT LIKE 'token:%'
ON CONFLICT (session_id, user_id) DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.participant(t, person, "alice"); !ok {
		t.Error("the backfill did not restore the owner row")
	}
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM session_participants`).Scan(&n); err != nil || n != 1 {
		t.Errorf("rows after the backfill = %d (err %v), want 1", n, err)
	}
}

// TestParticipantConstraints: each CHECK refuses the row only it can refuse.
func TestParticipantConstraints(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	id := f.addBy(t, 1, "alice", f.pa1, "idle", 1)
	ins := func(user, role, state string, joined bool) error {
		j := "NULL"
		if joined {
			j = "now()"
		}
		_, err := f.pool.Exec(context.Background(), `INSERT INTO session_participants (session_id, user_id, role, state, joined_at) VALUES ($1, $2, $3, $4, `+j+`)`, id, user, role, state)
		return err
	}
	for _, c := range []struct {
		name, constraint, user, role, state string
		joined                              bool
	}{
		{"a token", "user_check", "token:bot", "participant", "invited", false},
		{"a blank subject", "user_check", "", "participant", "invited", false},
		{"another role", "role_check", "bob", "admin", "invited", false},
		{"another state", "state_check", "bob", "participant", "pending", false},
		{"an owner who is not joined", "owner_check", "bob", "owner", "invited", false},
		{"a joined row with no joined_at", "joined_check", "bob", "participant", "joined", false},
	} {
		err := ins(c.user, c.role, c.state, c.joined)
		if err == nil || !strings.Contains(err.Error(), "session_participants_"+c.constraint) {
			t.Errorf("%s: err = %v, want session_participants_%s", c.name, err, c.constraint)
		}
	}
	if err := ins("bob", "participant", "invited", false); err != nil {
		t.Errorf("a valid invited row: %v", err)
	}
	if err := ins("bob", "participant", "invited", false); err == nil {
		t.Error("a second row for the same person was accepted")
	}
}

// TestParticipantLifecycle: every query's state change, no-rows answer and
// audit row.
func TestParticipantLifecycle(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	id := f.addBy(t, 1, "alice", f.pa1, "idle", 1)
	audit := func() pgtype.UUID { return newTestID(t) }

	if r, err := f.invite(t, id, f.pa1, "bob", "alice"); err != nil || r.State != "invited" || r.InvitedBy != "alice" {
		t.Fatalf("invite = %+v, %v", r, err)
	}
	// A live row is left as it is: no rows, no audit.
	for _, who := range []string{"bob", "alice"} {
		if _, err := f.invite(t, id, f.pa1, who, "carol"); err != pgx.ErrNoRows {
			t.Errorf("inviting %s again = %v, want no rows", who, err)
		}
	}
	if p, _ := f.participant(t, id, "alice"); p.Role != "owner" || p.State != "joined" {
		t.Errorf("inviting the owner changed their row: %+v", p)
	}
	// Nothing to join, dismiss or leave.
	if _, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: id, UserID: "nobody", AuditID: audit(), ProjectID: f.pa1}); err != pgx.ErrNoRows {
		t.Errorf("join with no invitation = %v, want no rows", err)
	}
	if _, err := f.q.LeaveSession(ctx, sqlc.LeaveSessionParams{SessionID: id, UserID: "alice", AuditID: audit(), ProjectID: f.pa1}); err != pgx.ErrNoRows {
		t.Errorf("the owner leaving = %v, want no rows", err)
	}
	if _, err := f.q.LeaveSession(ctx, sqlc.LeaveSessionParams{SessionID: id, UserID: "bob", AuditID: audit(), ProjectID: f.pa1}); err != pgx.ErrNoRows {
		t.Errorf("an invitee leaving = %v, want no rows", err)
	}
	if r, err := f.q.DismissSessionInvitation(ctx, sqlc.DismissSessionInvitationParams{SessionID: id, UserID: "bob", AuditID: audit(), ProjectID: f.pa1}); err != nil || r.State != "dismissed" {
		t.Fatalf("dismiss = %+v, %v", r, err)
	}
	if _, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: id, UserID: "bob", AuditID: audit(), ProjectID: f.pa1}); err != pgx.ErrNoRows {
		t.Errorf("join after dismissing = %v, want no rows", err)
	}
	// Invited again after declining, then joined, then left, then again.
	if r, err := f.invite(t, id, f.pa1, "bob", "carol"); err != nil || r.State != "invited" || r.InvitedBy != "carol" {
		t.Fatalf("invite after dismiss = %+v, %v", r, err)
	}
	if r, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: id, UserID: "bob", AuditID: audit(), ProjectID: f.pa1}); err != nil || r.State != "joined" || !r.JoinedAt.Valid {
		t.Fatalf("join = %+v, %v", r, err)
	}
	if _, err := f.q.DismissSessionInvitation(ctx, sqlc.DismissSessionInvitationParams{SessionID: id, UserID: "bob", AuditID: audit(), ProjectID: f.pa1}); err != pgx.ErrNoRows {
		t.Errorf("dismiss after joining = %v, want no rows", err)
	}
	if r, err := f.q.LeaveSession(ctx, sqlc.LeaveSessionParams{SessionID: id, UserID: "bob", AuditID: audit(), ProjectID: f.pa1}); err != nil || r.State != "left" || !r.LeftAt.Valid {
		t.Fatalf("leave = %+v, %v", r, err)
	}
	if r, err := f.invite(t, id, f.pa1, "bob", "alice"); err != nil || r.State != "invited" || r.JoinedAt.Valid || r.LeftAt.Valid {
		t.Fatalf("invite after leaving = %+v, %v: want joined_at and left_at cleared", r, err)
	}
	// Remove deletes the row and never the owner's.
	if _, err := f.q.RemoveSessionParticipant(ctx, sqlc.RemoveSessionParticipantParams{SessionID: id, UserID: "alice", Actor: "pam", AuditID: audit(), ProjectID: f.pa1}); err != pgx.ErrNoRows {
		t.Errorf("removing the owner = %v, want no rows", err)
	}
	if r, err := f.q.RemoveSessionParticipant(ctx, sqlc.RemoveSessionParticipantParams{SessionID: id, UserID: "bob", Actor: "pam", AuditID: audit(), ProjectID: f.pa1}); err != nil || r.State != "invited" {
		t.Fatalf("remove = %+v, %v: want the row as it was", r, err)
	}
	if _, ok := f.participant(t, id, "bob"); ok {
		t.Error("the removed participant still has a row")
	}
	got := f.audits(t)
	actions := []string{"invite", "dismiss", "invite", "join", "leave", "invite", "remove"}
	if len(got) != len(actions) {
		t.Fatalf("audit rows = %v, want %d (refused changes write none)", got, len(actions))
	}
	for i, a := range actions {
		if !strings.Contains(got[i], " "+a+" conversation "+uuidText(id)+": bob") {
			t.Errorf("audit %d = %q, want %s of bob", i, got[i], a)
		}
	}
	for i, actor := range []string{"alice", "bob", "carol", "bob", "bob", "alice", "pam"} {
		if !strings.HasPrefix(got[i], actor+" ") {
			t.Errorf("audit %d = %q, want actor %s", i, got[i], actor)
		}
	}
}

// TestListConversationParticipants: the owner first, then the joined, then
// the invited; people who left or declined are not listed.
func TestListConversationParticipants(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	id := f.addBy(t, 1, "alice", f.pa1, "idle", 1)
	for _, u := range []string{"zed", "bob", "cat", "dan"} {
		if _, err := f.invite(t, id, f.pa1, u, "alice"); err != nil {
			t.Fatal(err)
		}
	}
	join := func(u string) {
		if _, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: id, UserID: u, AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
			t.Fatal(err)
		}
	}
	join("zed")
	join("bob")
	join("dan")
	if _, err := f.q.LeaveSession(ctx, sqlc.LeaveSessionParams{SessionID: id, UserID: "dan", AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	rows, err := f.q.ListSessionParticipants(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows {
		got = append(got, r.UserID+":"+r.State)
	}
	if want := []string{"alice:joined", "zed:joined", "bob:joined", "cat:invited"}; !slices.Equal(got, want) {
		t.Errorf("participants = %v, want %v", got, want)
	}
}

// TestMineScope: the mine filter lists the viewer's owner and joined rows in
// each of the three activity queries and the project list, never invited,
// dismissed, left or others', and the idle cap of ListOpenActivity is of
// the viewer's own.
func TestMineScope(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	mineRunning := f.addBy(t, 1, "alice", f.pa1, "running", 10)
	mineIdle := f.addBy(t, 2, "alice", f.pa1, "idle", 9)
	joined := f.addBy(t, 3, "bob", f.pa1, "idle", 8)
	invited := f.addBy(t, 4, "bob", f.pa1, "idle", 7)
	dismissed := f.addBy(t, 5, "bob", f.pa1, "idle", 6)
	left := f.addBy(t, 6, "bob", f.pa1, "idle", 5)
	others := f.addBy(t, 7, "bob", f.pa1, "running", 4)
	f.addBy(t, 8, "token:bot", f.pa1, "idle", 3)
	otherProject := f.addBy(t, 9, "alice", f.pb1, "idle", 2)
	for _, id := range []pgtype.UUID{joined, invited, dismissed, left} {
		if _, err := f.invite(t, id, f.pa1, "alice", "bob"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: joined, UserID: "alice", AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.DismissSessionInvitation(ctx, sqlc.DismissSessionInvitationParams{SessionID: dismissed, UserID: "alice", AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: left, UserID: "alice", AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.LeaveSession(ctx, sqlc.LeaveSessionParams{SessionID: left, UserID: "alice", AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	empty := []pgtype.UUID{}

	// ListActivity, every status.
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Viewer: "alice", Mine: true}), mineRunning, mineIdle, joined, otherProject)
	// Without it, every session.
	if got := f.list(t, sqlc.ListActivityParams{Viewer: "alice"}); len(got) != 9 {
		t.Errorf("without mine: %d rows, want all 9", len(got))
	}
	// The viewer is another person: bob's are his own and what he joined.
	wantIDs(t, f.list(t, sqlc.ListActivityParams{Viewer: "bob", Mine: true, ProjectID: f.pa1}), joined, invited, dismissed, left, others)
	// ListRunningActivity.
	run, err := f.q.ListRunningActivity(ctx, sqlc.ListRunningActivityParams{Viewer: "alice", Mine: true, AllProjects: true, ReadableOrganizationIds: empty, ReadableProjectIds: empty, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(run) != 1 || run[0].ID != mineRunning {
		t.Errorf("ListRunningActivity mine = %v, want just %v", run, mineRunning)
	}
	// ListOpenActivity: the live part and the idle part.
	open, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "alice", Mine: true, AllProjects: true, ReadableOrganizationIds: empty, ReadableProjectIds: empty, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var gotOpen []pgtype.UUID
	for _, r := range open {
		gotOpen = append(gotOpen, r.ID)
	}
	if !reflect.DeepEqual(gotOpen, []pgtype.UUID{mineRunning, mineIdle, joined, otherProject}) {
		t.Errorf("ListOpenActivity mine = %v, want live first then idle: %v", gotOpen, []pgtype.UUID{mineRunning, mineIdle, joined, otherProject})
	}
	// The project list.
	rows, err := f.q.ListSessionsByProject(ctx, sqlc.ListSessionsByProjectParams{
		ProjectID: f.pa1, Participant: pgtype.Text{String: "alice", Valid: true}, RowLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var gotList []pgtype.UUID
	for _, r := range rows {
		gotList = append(gotList, r.ID)
	}
	if !reflect.DeepEqual(gotList, []pgtype.UUID{mineRunning, mineIdle, joined}) {
		t.Errorf("ListConversationsByProject participant = %v, want %v", gotList, []pgtype.UUID{mineRunning, mineIdle, joined})
	}
}

// TestIdleCapIsOfTheViewersOwn: more than 200 idle sessions in one project
// that are not the viewer's do not push the viewer's own off ListOpenActivity,
// which is why the mine test is inside the LATERAL and not after it.
func TestIdleCapIsOfTheViewersOwn(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
INSERT INTO sessions (id, project_id, created_by, title, harness_kind, provider_name, model, status, updated_at)
SELECT gen_random_uuid(), $1, 'bob', '', 'h', 'p', 'm', 'idle', now() + make_interval(secs => g)
FROM generate_series(1, 230) g`, f.pa1); err != nil {
		t.Fatal(err)
	}
	mine := f.addBy(t, 1, "alice", f.pa1, "idle", -1000)
	empty := []pgtype.UUID{}
	open, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "alice", Mine: true, AllProjects: true, ReadableOrganizationIds: empty, ReadableProjectIds: empty, RowLimit: 300})
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 1 || open[0].ID != mine {
		t.Errorf("ListOpenActivity mine = %d rows, want just alice's own (older than 230 of bob's)", len(open))
	}
	all, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{Viewer: "alice", AllProjects: true, ReadableOrganizationIds: empty, ReadableProjectIds: empty, RowLimit: 300})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 200 {
		t.Errorf("ListOpenActivity without mine = %d rows, want the 200 cap", len(all))
	}
}

// TestListConversationInvitations: the viewer's invited rows, newest first,
// with the mentioning message and only in the readable set.
func TestListConversationInvitations(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	a := f.addBy(t, 1, "bob", f.pa1, "idle", 1)
	b := f.addBy(t, 2, "bob", f.pb1, "idle", 2)
	if _, err := f.pool.Exec(ctx, `INSERT INTO session_messages (session_id, n, prompt_id, prompt, sent_at) VALUES ($1, 2, 'p2', 'look @alice', now())`, a); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.InviteSessionParticipant(ctx, sqlc.InviteSessionParticipantParams{
		SessionID: a, UserID: "alice", InvitedBy: "bob", InviteMessageN: pgtype.Int4{Int32: 2, Valid: true}, AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.invite(t, b, f.pb1, "alice", "bob"); err != nil {
		t.Fatal(err)
	}
	empty := []pgtype.UUID{}
	list := func(p sqlc.ListSessionInvitationsParams) []sqlc.ListSessionInvitationsRow {
		p.UserID, p.RowLimit = "alice", 100
		if p.ReadableOrganizationIds == nil {
			p.ReadableOrganizationIds = empty
		}
		if p.ReadableProjectIds == nil {
			p.ReadableProjectIds = empty
		}
		rows, err := f.q.ListSessionInvitations(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	rows := list(sqlc.ListSessionInvitationsParams{AllProjects: true})
	if len(rows) != 2 || rows[0].SessionID != b || rows[1].SessionID != a {
		t.Fatalf("invitations = %v, want b then a (newest first)", rows)
	}
	if rows[1].Message != "look @alice" || rows[0].Message != "" || rows[1].InvitedBy != "bob" || rows[1].OrganizationSlug != "org-a" || rows[1].ProjectID != f.pa1 {
		t.Errorf("invitation rows = %+v", rows)
	}
	// Only the readable projects.
	if rows := list(sqlc.ListSessionInvitationsParams{ReadableProjectIds: []pgtype.UUID{f.pa1}}); len(rows) != 1 || rows[0].SessionID != a {
		t.Errorf("readable project pa1: %v, want only a", rows)
	}
	if rows := list(sqlc.ListSessionInvitationsParams{ReadableOrganizationIds: []pgtype.UUID{f.orgB}}); len(rows) != 1 || rows[0].SessionID != b {
		t.Errorf("readable organization B: %v, want only b", rows)
	}
	if rows := list(sqlc.ListSessionInvitationsParams{}); len(rows) != 0 {
		t.Errorf("nothing readable: %v, want none", rows)
	}
	// Joining takes it off the list.
	if _, err := f.q.JoinSession(ctx, sqlc.JoinSessionParams{SessionID: a, UserID: "alice", AuditID: newTestID(t), ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	if rows := list(sqlc.ListSessionInvitationsParams{AllProjects: true}); len(rows) != 1 {
		t.Errorf("after joining a: %d invitations, want 1", len(rows))
	}
}

// TestMentionsAreRecordedOnce: a repeat adds nothing, and they go with the
// conversation, as do its participants.
func TestMentionsAreRecordedOnce(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	id := f.addBy(t, 1, "alice", f.pa1, "idle", 1)
	for range 2 {
		if err := f.q.InsertSessionMentions(ctx, sqlc.InsertSessionMentionsParams{SessionID: id, N: 3, UserIds: []string{"bob", "cat"}}); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := f.q.ListSessionMentions(ctx, id)
	if err != nil || len(rows) != 2 || rows[0].UserID != "bob" || rows[1].UserID != "cat" || rows[0].N != 3 {
		t.Fatalf("mentions = %+v, %v, want bob and cat on message 3, once", rows, err)
	}
	if _, err := f.q.DeleteSession(ctx, sqlc.DeleteSessionParams{ID: id, ProjectID: f.pa1}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM session_message_mentions) + (SELECT count(*) FROM session_participants)`).Scan(&n); err != nil || n != 0 {
		t.Errorf("rows left after the delete = %d (err %v), want 0", n, err)
	}
}

// TestParticipantCountInTheLists (IMM-2713): ListActivity, ListRunningActivity,
// ListOpenActivity and ListSessionInvitations each return the people in the
// session, the starter included, counting invited and joined and not left or
// dismissed, in the same statement as the rows. The three activity queries
// are separate SQL, so each is read.
func TestParticipantCountInTheLists(t *testing.T) {
	t.Parallel()
	f := newActivityFixture(t)
	ctx := context.Background()
	solo := f.add(t, 1, f.pa1, "running", "m", 1)
	shared := f.add(t, 2, f.pa1, "idle", "m", 2)
	crowd := f.add(t, 3, f.pa1, "running", "m", 3)
	if _, err := f.invite(t, shared, f.pa1, "bob", "u1"); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"bob", "carol"} {
		if _, err := f.invite(t, crowd, f.pa1, u, "u1"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.pool.Exec(ctx, `UPDATE session_participants SET state = 'joined', joined_at = now() WHERE session_id = $1 AND user_id = 'bob'`, crowd); err != nil {
		t.Fatal(err)
	}
	// dave left and erin dismissed: neither counts.
	for _, u := range []struct{ user, state string }{{"dave", "left"}, {"erin", "dismissed"}} {
		if _, err := f.pool.Exec(ctx, `INSERT INTO session_participants (session_id, user_id, role, state, invited_by, joined_at) VALUES ($1, $2, 'participant', $3, 'u1', now())`, crowd, u.user, u.state); err != nil {
			t.Fatal(err)
		}
	}
	want := map[pgtype.UUID]int32{solo: 1, shared: 2, crowd: 3}
	// A token-started session has no owner row: the token counts as the starter, and an invitee makes it shared.
	tokenSolo := f.addBy(t, 4, "token:bot", f.pa1, "running", 4)
	tokenShared := f.addBy(t, 5, "token:bot", f.pa1, "running", 5)
	if _, err := f.invite(t, tokenShared, f.pa1, "bob", "pam"); err != nil {
		t.Fatal(err)
	}
	want[tokenSolo], want[tokenShared] = 1, 2
	check := func(name string, got map[pgtype.UUID]int32) {
		t.Helper()
		for id, n := range want {
			if v, ok := got[id]; ok && v != n {
				t.Errorf("%s: participant_count of %v = %d, want %d", name, id, v, n)
			}
		}
	}
	base := sqlc.ListActivityParams{Statuses: activityStatuses, AllProjects: true, RowLimit: 100, ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{}}
	all, err := f.q.ListActivity(ctx, base)
	if err != nil || len(all) != 5 {
		t.Fatalf("ListActivity = %d rows, %v", len(all), err)
	}
	got := map[pgtype.UUID]int32{}
	for _, r := range all {
		got[r.ID] = r.ParticipantCount
	}
	if len(got) != 5 {
		t.Fatalf("rows = %v", got)
	}
	check("ListActivity", got)
	running, err := f.q.ListRunningActivity(ctx, sqlc.ListRunningActivityParams{AllProjects: true, RowLimit: 100, ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{}})
	if err != nil || len(running) != 4 {
		t.Fatalf("ListRunningActivity = %d rows, %v", len(running), err)
	}
	got = map[pgtype.UUID]int32{}
	for _, r := range running {
		got[r.ID] = r.ParticipantCount
	}
	if got[solo] != 1 || got[crowd] != 3 || got[tokenSolo] != 1 || got[tokenShared] != 2 {
		t.Errorf("ListRunningActivity counts = %v, want solo 1, crowd 3, token 1 and 2", got)
	}
	open, err := f.q.ListOpenActivity(ctx, sqlc.ListOpenActivityParams{AllProjects: true, RowLimit: 100, ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{}})
	if err != nil || len(open) != 5 {
		t.Fatalf("ListOpenActivity = %d rows, %v", len(open), err)
	}
	got = map[pgtype.UUID]int32{}
	for _, r := range open {
		got[r.ID] = r.ParticipantCount
	}
	if got[solo] != 1 || got[shared] != 2 || got[crowd] != 3 || got[tokenSolo] != 1 || got[tokenShared] != 2 {
		t.Errorf("ListOpenActivity counts = %v, want 1, 2 and 3", got)
	}
	inv, err := f.q.ListSessionInvitations(ctx, sqlc.ListSessionInvitationsParams{UserID: "bob", AllProjects: true, RowLimit: 10, ReadableOrganizationIds: []pgtype.UUID{}, ReadableProjectIds: []pgtype.UUID{}})
	if err != nil || len(inv) != 2 {
		t.Fatalf("invitations = %d rows, %v, want the shared and the token session's", len(inv), err)
	}
	gotInv := map[pgtype.UUID]int32{}
	for _, r := range inv {
		gotInv[r.SessionID] = r.ParticipantCount
	}
	if gotInv[shared] != 2 || gotInv[tokenShared] != 2 {
		t.Errorf("invitation counts = %v, want shared 2 and the token session 2", gotInv)
	}
}
