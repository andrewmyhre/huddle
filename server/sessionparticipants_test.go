package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/andrewmyhre/huddle/db"
)

// These tests serve the participants model (IMM-2606) through the real router
// and guard over the in-memory store (participants_fake_test.go). The SQL is
// exercised against Postgres in db/participants_test.go, which CI runs.

// The people of the rig. alice is the rig's signed-in user (testSub), who
// starts every session; bob and carol are members of the project; dave
// is not a member; pam is a Project Manager.
const (
	alice = testSub
	bob   = "user-bob"
	carol = "user-carol"
	dave  = "user-dave"
	pam   = "user-pam"
)

// partRig is the session rig with several people.
type partRig struct {
	*convAPIRig
	cookies map[string]string
}

func newPartRig(t *testing.T) *partRig {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz})
	member := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate, reqPatch)
	rig.authz.set(member)
	manager := grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate, reqPatch, convDelete)
	rig.authz.setFor(pam, manager)
	// dave holds nothing anywhere: not a member.
	rig.authz.setFor(dave, map[string]bool{})
	pr := &partRig{convAPIRig: rig, cookies: map[string]string{alice: testSessionID}}
	for _, u := range []string{bob, carol, dave, pam} {
		id, err := rig.sessions.Create(context.Background(), SessionTTL, sessionData(&Session{UserID: u}))
		if err != nil {
			t.Fatal(err)
		}
		pr.cookies[u] = id
	}
	return pr
}

// as sends a request as user.
func (rig *partRig) as(t *testing.T, user, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.AddCookie(&http.Cookie{Name: SessionCookie, Value: rig.cookies[user]})
	rig.h.ServeHTTP(rec, req)
	return rec
}

func (rig *partRig) partPath(tmpl, id string) string { return convPath(tmpl, rig.project, id) }

// invite has by invite target and answers the status.
func (rig *partRig) invite(t *testing.T, by, id, target string) *httptest.ResponseRecorder {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"user_id": target})
	return rig.as(t, by, http.MethodPost, rig.partPath(ConversationParticipantsPath, id), string(b))
}

// participants lists the session's people as user.
func (rig *partRig) participants(t *testing.T, user, id string) ListParticipantsOutput {
	t.Helper()
	rec := rig.as(t, user, http.MethodGet, rig.partPath(ConversationParticipantsPath, id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list participants = %d: %s", rec.Code, rec.Body)
	}
	var out ListParticipantsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out
}

// states is "user:state" for each listed person, in order.
func states(out ListParticipantsOutput) []string {
	var s []string
	for _, p := range out.Body.Participants {
		s = append(s, p.UserID+":"+p.State)
	}
	return s
}

func (rig *partRig) post(t *testing.T, user, tmpl, id string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.as(t, user, http.MethodPost, rig.partPath(tmpl, id), "")
}

// started starts a session as alice and waits for its first turn.
func (rig *partRig) started(t *testing.T) string {
	t.Helper()
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	return c.ID
}

func (rig *partRig) sendAs(t *testing.T, user, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.as(t, user, http.MethodPost, rig.partPath(ConversationMessagesPath, id), body)
}

func (rig *partRig) audits() []string {
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	var out []string
	for _, a := range rig.db.participantAudits {
		out = append(out, a.Actor+" "+a.Action+" "+a.Subject)
	}
	return out
}

// TestStartingASessionMakesItsStarterTheOwner: the first participant of
// a session a person starts is that person, as owner and joined; one a
// project token starts has none.
func TestStartingASessionMakesItsStarterTheOwner(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	out := rig.participants(t, alice, id)
	if got := states(out); !slices.Equal(got, []string{alice + ":joined"}) {
		t.Fatalf("participants = %v, want just the starter, joined", got)
	}
	if p := out.Body.Participants[0]; p.Role != ParticipantOwner || p.InvitedBy != "" || p.JoinedAt == nil {
		t.Errorf("owner row = %+v, want role owner, no inviter, joined", p)
	}
	if !out.Body.You.CanInvite || !out.Body.You.CanManage || out.Body.You.State != ParticipantJoined {
		t.Errorf("you = %+v, want joined, may invite and manage", out.Body.You)
	}

	secret := rig.mint(t, rig.project, "bot")
	tc := rig.tokenCreate(t, "Bearer "+secret, "from a token")
	rig.db.mu.Lock()
	n := 0
	for k := range rig.db.participants {
		if k.id.Valid && uuidString(k.id) == tc.ID {
			n++
		}
	}
	rig.db.mu.Unlock()
	if n != 0 {
		t.Errorf("a token's session has %d participants, want none", n)
	}
}

// TestInviteJoinDismissLeaveRemove walks one person through the whole
// lifecycle and checks every state, status and audit row on the way.
func TestInviteJoinDismissLeaveRemove(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)

	if rec := rig.invite(t, alice, id, bob); rec.Code != http.StatusCreated {
		t.Fatalf("invite = %d: %s", rec.Code, rec.Body)
	}
	if got := states(rig.participants(t, alice, id)); !slices.Equal(got, []string{alice + ":joined", bob + ":invited"}) {
		t.Fatalf("after the invite: %v", got)
	}
	// A repeat changes nothing and is not audited again.
	if rec := rig.invite(t, alice, id, bob); rec.Code != http.StatusCreated {
		t.Fatalf("repeat invite = %d", rec.Code)
	}
	// An invited person is not yet a participant: they may not send.
	if rec := rig.sendAs(t, bob, id, `{"message":"hi"}`); rec.Code != http.StatusForbidden {
		t.Errorf("an invitee's message = %d, want 403", rec.Code)
	}
	// They dismiss, and may be invited again.
	if rec := rig.post(t, bob, ConversationParticipantDismissPath, id); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.post(t, bob, ConversationParticipantDismissPath, id); rec.Code != http.StatusOK {
		t.Errorf("repeat dismiss = %d, want 200", rec.Code)
	}
	if rec := rig.post(t, bob, ConversationParticipantJoinPath, id); rec.Code != http.StatusConflict {
		t.Errorf("join after dismiss = %d, want 409: there is no invitation", rec.Code)
	}
	if got := states(rig.participants(t, alice, id)); !slices.Equal(got, []string{alice + ":joined"}) {
		t.Errorf("a dismissed person is listed: %v", got)
	}
	if rec := rig.invite(t, alice, id, bob); rec.Code != http.StatusCreated {
		t.Fatalf("invite again = %d", rec.Code)
	}
	if rec := rig.post(t, bob, ConversationParticipantJoinPath, id); rec.Code != http.StatusOK {
		t.Fatalf("join = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.post(t, bob, ConversationParticipantJoinPath, id); rec.Code != http.StatusOK {
		t.Errorf("repeat join = %d, want 200", rec.Code)
	}
	if rec := rig.post(t, bob, ConversationParticipantDismissPath, id); rec.Code != http.StatusConflict {
		t.Errorf("dismiss after joining = %d, want 409", rec.Code)
	}
	out := rig.participants(t, bob, id)
	if got := states(out); !slices.Equal(got, []string{alice + ":joined", bob + ":joined"}) || out.Body.You.State != ParticipantJoined {
		t.Fatalf("after joining: %v you=%+v", got, out.Body.You)
	}
	if !out.Body.You.CanInvite || out.Body.You.CanManage {
		t.Errorf("a participant's you = %+v, want may invite, may not manage", out.Body.You)
	}
	// A participant leaves; the starter cannot.
	if rec := rig.post(t, alice, ConversationParticipantLeavePath, id); rec.Code != http.StatusConflict {
		t.Errorf("the starter leaving = %d, want 409", rec.Code)
	}
	if rec := rig.post(t, bob, ConversationParticipantLeavePath, id); rec.Code != http.StatusOK {
		t.Fatalf("leave = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.post(t, bob, ConversationParticipantLeavePath, id); rec.Code != http.StatusOK {
		t.Errorf("repeat leave = %d, want 200", rec.Code)
	}
	if rec := rig.sendAs(t, bob, id, `{"message":"hi"}`); rec.Code != http.StatusForbidden {
		t.Errorf("a message after leaving = %d, want 403", rec.Code)
	}
	// Invite, join, then the starter removes them; the row is gone.
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	del := func(by, target string) int {
		return rig.as(t, by, http.MethodDelete, rig.partPath(ConversationParticipantsPath, id)+"/"+target, "").Code
	}
	if code := del(alice, bob); code != http.StatusNoContent {
		t.Fatalf("remove = %d, want 204", code)
	}
	if code := del(alice, bob); code != http.StatusNotFound {
		t.Errorf("remove again = %d, want 404", code)
	}
	if code := del(alice, alice); code != http.StatusConflict {
		t.Errorf("removing the starter = %d, want 409", code)
	}

	got := rig.audits()
	wantActions := []string{"invite", "dismiss", "invite", "join", "leave", "invite", "join", "remove"}
	if len(got) != len(wantActions) {
		t.Fatalf("audit rows = %v, want %d", got, len(wantActions))
	}
	for i, a := range wantActions {
		if !strings.Contains(got[i], " "+a+" conversation "+id+": "+bob) {
			t.Errorf("audit %d = %q, want action %s on %s", i, got[i], a, bob)
		}
	}
	if !strings.HasPrefix(got[0], alice+" ") || !strings.HasPrefix(got[1], bob+" ") || !strings.HasPrefix(got[7], alice+" ") {
		t.Errorf("audit actors = %v: the inviter, the invitee and the remover", got)
	}
}

// TestInviteRules: who may invite whom.
func TestInviteRules(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	if rec := rig.invite(t, alice, id, dave); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("inviting a non-member = %d, want 422", rec.Code)
	}
	for _, bad := range []string{" bob", "token:bot"} {
		if rec := rig.invite(t, alice, id, bad); rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("inviting %q = %d, want 422", bad, rec.Code)
		}
	}
	// bob is a member but not in the session: he may not invite.
	if rec := rig.invite(t, bob, id, carol); rec.Code != http.StatusForbidden {
		t.Errorf("a non-participant inviting = %d, want 403", rec.Code)
	}
	// Once joined, a participant invites.
	rig.invite(t, alice, id, bob)
	if rec := rig.invite(t, bob, id, carol); rec.Code != http.StatusForbidden {
		t.Errorf("an invitee inviting = %d, want 403: not joined yet", rec.Code)
	}
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	if rec := rig.invite(t, bob, id, carol); rec.Code != http.StatusCreated {
		t.Errorf("a participant inviting = %d, want 201: %s", rec.Code, rec.Body)
	}
	// A Project Manager who is not in the session may invite.
	other := rig.started(t)
	if rec := rig.invite(t, pam, other, carol); rec.Code != http.StatusCreated {
		t.Errorf("a Project Manager inviting = %d, want 201: %s", rec.Code, rec.Body)
	}
	// A project token cannot invite, and its session has no participants.
	secret := rig.mint(t, rig.project, "bot")
	tc := rig.tokenCreate(t, "Bearer "+secret, "x")
	b, _ := json.Marshal(map[string]string{"user_id": bob})
	rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodPost, rig.partPath(ConversationParticipantsPath, tc.ID), string(b))
	if rec.Code != http.StatusForbidden {
		t.Errorf("a token inviting = %d, want 403", rec.Code)
	}
	// A person who is not the manager cannot invite into a token's session.
	if rec := rig.invite(t, alice, tc.ID, bob); rec.Code != http.StatusForbidden {
		t.Errorf("a member inviting into a token's session = %d, want 403", rec.Code)
	}
	if rec := rig.invite(t, pam, tc.ID, bob); rec.Code != http.StatusCreated {
		t.Errorf("a Project Manager inviting into a token's session = %d, want 201", rec.Code)
	}
}

// TestRemoveRules: only the starter or a Project Manager removes a
// participant, and a participant cancels an invitation they made.
func TestRemoveRules(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	rig.invite(t, alice, id, carol)
	rig.post(t, carol, ConversationParticipantJoinPath, id)
	del := func(by, target string) int {
		return rig.as(t, by, http.MethodDelete, rig.partPath(ConversationParticipantsPath, id)+"/"+target, "").Code
	}
	if code := del(bob, carol); code != http.StatusForbidden {
		t.Errorf("a participant removing another = %d, want 403", code)
	}
	if code := del(dave, carol); code != http.StatusForbidden {
		t.Errorf("a non-member removing = %d, want 403 from the route", code)
	}
	// bob invites a person and cancels their own invitation.
	rig.authz.setFor("user-erin", grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	if rec := rig.invite(t, bob, id, "user-erin"); rec.Code != http.StatusCreated {
		t.Fatalf("invite = %d: %s", rec.Code, rec.Body)
	}
	if code := del(carol, "user-erin"); code != http.StatusForbidden {
		t.Errorf("cancelling someone else's invitation = %d, want 403", code)
	}
	if code := del(bob, "user-erin"); code != http.StatusNoContent {
		t.Errorf("cancelling their own invitation = %d, want 204", code)
	}
	// An invitation cancels only while it is an invitation: bob invited
	// carol-like frank, who joined, and bob may not remove a joined person.
	rig.authz.setFor("user-frank", grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	rig.invite(t, bob, id, "user-frank")
	rig.cookies["user-frank"] = rig.newSession(t, "user-frank")
	rig.post(t, "user-frank", ConversationParticipantJoinPath, id)
	if code := del(bob, "user-frank"); code != http.StatusForbidden {
		t.Errorf("cancelling an invitation that was accepted = %d, want 403: that is a removal", code)
	}
	// And only a participant cancels: bob invites a person, leaves, and may
	// no longer cancel it.
	rig.authz.setFor("user-gina", grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	rig.invite(t, bob, id, "user-gina")
	rig.post(t, bob, ConversationParticipantLeavePath, id)
	if code := del(bob, "user-gina"); code != http.StatusForbidden {
		t.Errorf("a participant who left cancelling their invitation = %d, want 403", code)
	}
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	if code := del(pam, carol); code != http.StatusNoContent {
		t.Errorf("a Project Manager removing = %d, want 204", code)
	}
	if code := del(alice, bob); code != http.StatusNoContent {
		t.Errorf("the starter removing = %d, want 204", code)
	}
	del(alice, "user-frank")
	del(alice, "user-gina")
	if got := states(rig.participants(t, alice, id)); !slices.Equal(got, []string{alice + ":joined"}) {
		t.Errorf("participants after the removals = %v", got)
	}
	// A removed person can be invited afresh.
	if rec := rig.invite(t, alice, id, bob); rec.Code != http.StatusCreated {
		t.Errorf("invite after removal = %d", rec.Code)
	}
}

// TestWhatAParticipantMayDo: the owner's table of rules, one cell at a time.
func TestWhatAParticipantMayDo(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	// carol is a member who is not in the session; pam is a manager.
	cases := []struct {
		name string
		do   func(user string) int
		// who gets through, as a status other than 403.
		allowed []string
	}{
		{"send a message", func(u string) int { return rig.sendAs(t, u, id, `{"message":"more"}`).Code }, []string{alice, bob, pam}},
		{"answer a prompt", func(u string) int {
			return rig.as(t, u, http.MethodPost, strings.Replace(convPath(ConversationPermissionPath, rig.project, id), "{requestID}", "none", 1), `{"allow":true}`).Code
		}, []string{alice, bob, pam}},
		{"answer a question", func(u string) int {
			return rig.as(t, u, http.MethodPost, questionPath(rig.project, id, "none"), `{"answers":[{"custom":"x"}]}`).Code
		}, []string{alice, bob, pam}},
		{"cancel a turn", func(u string) int { return rig.post(t, u, ConversationCancelTurnPath, id).Code }, []string{alice, bob, pam}},
		{"compact", func(u string) int { return rig.post(t, u, ConversationCompactPath, id).Code }, []string{alice, bob, pam}},
		{"turn Auto on", func(u string) int {
			return rig.as(t, u, http.MethodPut, rig.partPath(ConversationPermissionModePath, id), `{"mode":"auto"}`).Code
		}, []string{alice, pam}},
		{"turn Auto-accept edits on", func(u string) int {
			return rig.as(t, u, http.MethodPut, rig.partPath(ConversationPermissionModePath, id), `{"mode":"accept_edits"}`).Code
		}, []string{alice, pam}},
		{"go back to Ask", func(u string) int {
			return rig.as(t, u, http.MethodPut, rig.partPath(ConversationPermissionModePath, id), `{"mode":"ask"}`).Code
		}, []string{alice, bob, pam}},
		{"stop", func(u string) int { return rig.post(t, u, ConversationStopPath, id).Code }, []string{alice, bob, pam}},
		{"resume", func(u string) int { return rig.post(t, u, ConversationResumePath, id).Code }, []string{alice, bob, pam}},
		{"restart", func(u string) int { return rig.post(t, u, ConversationRestartPath, id).Code }, []string{alice, bob, pam}},
	}
	for _, tc := range cases {
		for _, u := range []string{alice, bob, carol, pam} {
			code := tc.do(u)
			if got := code != http.StatusForbidden; got != slices.Contains(tc.allowed, u) {
				t.Errorf("%s as %s = %d, allowed should be %v", tc.name, u, code, slices.Contains(tc.allowed, u))
			}
		}
	}
	// Reading stays open to every member of the project.
	if rec := rig.as(t, carol, http.MethodGet, rig.partPath(ConversationPath, id), ""); rec.Code != http.StatusOK {
		t.Errorf("a non-participant member reading = %d, want 200", rec.Code)
	}
}

// TestATokenSessionKeepsTheRoleChecks: a session a project token
// started has no participants, so a person with the roles acts in it as
// before, and so does the token.
func TestATokenSessionKeepsTheRoleChecks(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	secret := rig.mint(t, rig.project, "bot")
	tc := rig.tokenCreate(t, "Bearer "+secret, "x")
	// An Agent Client token reaches only its own session (ReadOwn), a
	// person with Contributor's roles reaches any: the person's send is not
	// refused for lack of a participant row.
	if rec := rig.sendAs(t, bob, tc.ID, `{"message":"hello bot"}`); rec.Code == http.StatusForbidden {
		t.Errorf("a member sending into a token's session = 403: %s", rec.Body)
	}
	b, _ := json.Marshal(map[string]string{"message": "again"})
	if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodPost, rig.partPath(ConversationMessagesPath, tc.ID), string(b)); rec.Code != http.StatusAccepted {
		t.Errorf("the token's own send = %d, want 202: %s", rec.Code, rec.Body)
	}
}

// TestMineScope: the sessions list's mine filter is the owner's and the
// joined, never the invited, other people's or a token's.
func TestMineScope(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead, promptAnswer, rulesRead, rulesCreate, reqPatch))
	rig.bindActivity(t)
	mine := rig.started(t)
	// bob starts one of his own, and invites alice, who has not joined.
	bobs := rig.createAs(t, bob)
	rig.invite(t, bob, bobs, alice)
	secret := rig.mint(t, rig.project, "bot")
	token := rig.tokenCreate(t, "Bearer "+secret, "x")
	joined := rig.createAs(t, bob)
	rig.invite(t, bob, joined, alice)
	rig.post(t, alice, ConversationParticipantJoinPath, joined)
	// The listing reads the stored status, which lags the live one.
	for _, id := range []string{mine, joined, bobs} {
		waitUntil(t, "the stored status is idle", func() bool { return rig.storedRow(id).Status == SessionIdle })
	}

	ids := func(path, user string) []string {
		rec := rig.as(t, user, http.MethodGet, path, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, rec.Code, rec.Body)
		}
		var out struct {
			Sessions      []ActivitySession `json:"sessions"`
			Conversations []Conversation    `json:"conversations"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range out.Sessions {
			got = append(got, s.ID)
		}
		for _, c := range out.Conversations {
			got = append(got, c.ID)
		}
		slices.Sort(got)
		return got
	}
	want := []string{mine, joined}
	slices.Sort(want)
	all := []string{mine, bobs, token.ID, joined}
	slices.Sort(all)
	if got := ids(ActivityPath+"?mine=true", alice); !slices.Equal(got, want) {
		t.Errorf("activity mine = %v, want %v", got, want)
	}
	if got := ids(ActivityPath, alice); !slices.Equal(got, all) {
		t.Errorf("activity without mine = %v, want every session %v", got, all)
	}
	if got := ids(ActivityPath+"?mine=true&status=idle", alice); !slices.Equal(got, want) {
		t.Errorf("activity mine, idle only = %v, want %v", got, want)
	}
	if got := ids(convPath(ConversationsPath, rig.project, "")+"?mine=true", alice); !slices.Equal(got, want) {
		t.Errorf("project list mine = %v, want %v", got, want)
	}
	if got := ids(convPath(ConversationsPath, rig.project, ""), alice); !slices.Equal(got, all) {
		t.Errorf("project list without mine = %v, want every session %v", got, all)
	}
	// Each query behind the listing gets the filter, whichever statuses ask:
	// the running one is not reached by the idle sessions above.
	for _, q := range []string{"?status=running,queued", "?status=running,queued,idle", "?status=failed"} {
		ids(ActivityPath+q+"&mine=true", alice)
		if !rig.db.lastActivity(t).Mine {
			t.Errorf("GET activity%s&mine=true did not pass mine to its query", q)
		}
		ids(ActivityPath+q, alice)
		if rig.db.lastActivity(t).Mine {
			t.Errorf("GET activity%s passed mine without being asked", q)
		}
	}
	// Leaving takes a session out of mine.
	rig.post(t, alice, ConversationParticipantLeavePath, joined)
	if got := ids(ActivityPath+"?mine=true", alice); !slices.Equal(got, []string{mine}) {
		t.Errorf("activity mine after leaving = %v, want %v", got, []string{mine})
	}
	// A project token has no mine.
	rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, convPath(ConversationsPath, rig.project, "")+"?mine=true", "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a token's mine = %d, want 422", rec.Code)
	}
}

// bindActivity gives every rig user the project's readable set for the
// Activity listing and invitations: their bindings in the rig's project.
func (rig *partRig) bindActivity(t *testing.T) {
	t.Helper()
	rig.api.WithActivityAccess(ActivityAccess{Authorizer: rig.authz, Roles: rolesIn{project: rig.project}})
}

// rolesIn is every subject bound in one project, so the readable set is
// that project wherever the authorizer grants the read.
type rolesIn struct{ project string }

func (r rolesIn) RoleBindingsOf(string) ([]db.Binding, error) {
	return []db.Binding{{Role: "Contributor", Domain: r.project}}, nil
}

// newSession signs user in and returns the cookie.
func (rig *partRig) newSession(t *testing.T, user string) string {
	t.Helper()
	id, err := rig.sessions.Create(context.Background(), SessionTTL, sessionData(&Session{UserID: user}))
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// createAs starts a session as user and waits for its first turn.
func (rig *partRig) createAs(t *testing.T, user string) string {
	t.Helper()
	rec := rig.as(t, user, http.MethodPost, convPath(ConversationsPath, rig.project, ""), createBody(rig.provider, "claude-test", "hi from "+user))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create as %s = %d: %s", user, rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	rig.waitTurns(t, out.Body.Conversation.ID, 1)
	return out.Body.Conversation.ID
}

// TestInvitationsList: the caller's open invitations, with who and what
// message, and gone once answered.
func TestInvitationsList(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	rig.bindActivity(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	list := func(user string) []SessionInvitation {
		rec := rig.as(t, user, http.MethodGet, SessionInvitationsPath, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("invitations = %d: %s", rec.Code, rec.Body)
		}
		var out ListSessionInvitationsOutput
		if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
			t.Fatal(err)
		}
		return out.Body.Invitations
	}
	got := list(bob)
	if len(got) == 1 && got[0].SessionID != id {
		t.Errorf("session_id = %q, want %s (IMM-2662: the session name of conversation_id)", got[0].SessionID, id)
	}
	if len(got) != 1 || got[0].SessionID != id || got[0].InvitedBy != alice || got[0].Project.ID != rig.project {
		t.Fatalf("bob's invitations = %+v, want one to %s from %s", got, id, alice)
	}
	// IMM-2713: the invitation says how many people are in the session, the
	// pending invitee and the starter, so the popout can mark it shared.
	if got[0].ParticipantCount != 2 {
		t.Errorf("invitation participant_count = %d, want 2 (alice and the invited bob)", got[0].ParticipantCount)
	}
	if got := list(carol); len(got) != 0 {
		t.Errorf("carol's invitations = %+v, want none", got)
	}
	if got := list(alice); len(got) != 0 {
		t.Errorf("the starter's invitations = %+v, want none: they are not invited", got)
	}
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	if got := list(bob); len(got) != 0 {
		t.Errorf("after joining: %+v, want none", got)
	}
	// A project token is refused by the guard.
	secret := rig.mint(t, rig.project, "bot")
	if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodGet, SessionInvitationsPath, ""); rec.Code != http.StatusForbidden {
		t.Errorf("a token listing invitations = %d, want 403", rec.Code)
	}
}

// TestMentions: a mention invites a non-participant and notes a participant,
// and the mentions come back on the message.
func TestMentions(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	rig.bindActivity(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	send := func(by string, mentions ...string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]any{"message": "look at this @carol @bob", "mentions": mentions})
		return rig.sendAs(t, by, id, string(b))
	}
	rec := send(alice, carol, bob, alice, carol)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("send with mentions = %d: %s", rec.Code, rec.Body)
	}
	var sent SendConversationMessageOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &sent.Body); err != nil {
		t.Fatal(err)
	}
	if want := []string{carol, bob}; !slices.Equal(sent.Body.Message.Mentions, want) {
		t.Errorf("mentions on the sent message = %v, want %v: once each, the sender left out", sent.Body.Message.Mentions, want)
	}
	if got := states(rig.participants(t, alice, id)); !slices.Equal(got, []string{alice + ":joined", bob + ":joined", carol + ":invited"}) {
		t.Errorf("participants = %v: carol invited, bob (a participant) unchanged", got)
	}
	// Carol's invitation carries the message that mentioned her, once the
	// run has stored it.
	rig.waitTurns(t, id, 2)
	waitUntil(t, "the message is stored", func() bool {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return len(rig.db.messages[mustUUIDNoT(id)]) == 2
	})
	rec = rig.as(t, carol, http.MethodGet, SessionInvitationsPath, "")
	var inv ListSessionInvitationsOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &inv.Body)
	if len(inv.Body.Invitations) != 1 || inv.Body.Invitations[0].Message != "look at this @carol @bob" || inv.Body.Invitations[0].InvitedBy != alice {
		t.Errorf("carol's invitations = %+v, want the mentioning message from alice", inv.Body.Invitations)
	}
	// The session reports each message's mentions.
	var found bool
	for _, m := range rig.get(t, id).Body.Messages {
		if m.N == sent.Body.Message.N {
			found = slices.Equal(m.Mentions, []string{bob, carol})
		}
	}
	if !found {
		t.Errorf("the session's message %d lacks its mentions", sent.Body.Message.N)
	}
	// Every participant (bob, joined) and an invitee are recorded; a mention
	// of someone who left does not invite them again (see
	// TestAMentionDoesNotAskAgainWhoLeftOrDeclined).
	rig.post(t, bob, ConversationParticipantLeavePath, id)
	if rec := send(alice, bob); rec.Code != http.StatusAccepted {
		t.Fatalf("mention after leaving = %d: %s", rec.Code, rec.Body)
	}
	if got := states(rig.participants(t, alice, id)); slices.Contains(got, bob+":invited") {
		t.Errorf("participants = %v, want bob not invited again", got)
	}
	// Refusals leave nothing sent: a non-member, a token, and a sender who
	// is not in the session.
	before := len(rig.get(t, id).Body.Messages)
	if rec := send(alice, dave); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("mentioning a non-member = %d, want 422", rec.Code)
	}
	if rec := send(alice, "token:bot"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("mentioning a token = %d, want 422", rec.Code)
	}
	if rec := send(carol, bob); rec.Code != http.StatusForbidden {
		t.Errorf("an invitee mentioning = %d, want 403", rec.Code)
	}
	secret := rig.mint(t, rig.project, "bot")
	tc := rig.tokenCreate(t, "Bearer "+secret, "x")
	b, _ := json.Marshal(map[string]any{"message": "hi", "mentions": []string{bob}})
	if rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodPost, rig.partPath(ConversationMessagesPath, tc.ID), string(b)); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a token mentioning = %d, want 422", rec.Code)
	}
	// In a token's session there is no participant row to gate the send, so
	// the mention's own check is what stops a member inviting from it.
	mb, _ := json.Marshal(map[string]any{"message": "hi", "mentions": []string{carol}})
	if rec := rig.sendAs(t, bob, tc.ID, string(mb)); rec.Code != http.StatusForbidden {
		t.Errorf("a member mentioning in a token's session = %d, want 403: they cannot invite there", rec.Code)
	}
	if rec := rig.sendAs(t, pam, tc.ID, string(mb)); rec.Code != http.StatusAccepted {
		t.Errorf("a Project Manager mentioning in a token's session = %d, want 202: %s", rec.Code, rec.Body)
	}
	if after := len(rig.get(t, id).Body.Messages); after != before {
		t.Errorf("messages = %d after refused mentions, want %d: nothing was sent", after, before)
	}
}

// TestMentionsAreRecordedOncePerMessage: a repeat of a keyed message does not
// invite or record again.
func TestMentionsOfAReplayedMessage(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	b := `{"message":"hi","idempotency_key":"k1","mentions":["` + carol + `"]}`
	for i := 0; i < 2; i++ {
		if rec := rig.sendAs(t, alice, id, b); rec.Code != http.StatusAccepted {
			t.Fatalf("send %d = %d: %s", i, rec.Code, rec.Body)
		}
	}
	n := 0
	for _, a := range rig.audits() {
		if strings.Contains(a, " invite ") {
			n++
		}
	}
	if n != 1 {
		t.Errorf("invitations audited = %d, want 1: %v", n, rig.audits())
	}
	// A repeat of the message does not invite again, even once the person
	// has answered: carol dismisses and the keyed repeat leaves it so.
	if rec := rig.post(t, carol, ConversationParticipantDismissPath, id); rec.Code != http.StatusOK {
		t.Fatalf("dismiss = %d", rec.Code)
	}
	if rec := rig.sendAs(t, alice, id, b); rec.Code != http.StatusAccepted {
		t.Fatalf("keyed repeat = %d: %s", rec.Code, rec.Body)
	}
	rig.db.mu.Lock()
	state := rig.db.participants[readKey{carol, mustUUIDNoT(id)}].State
	rig.db.mu.Unlock()
	if state != ParticipantDismissed {
		t.Errorf("after a keyed repeat carol is %q, want dismissed: a replay invites no one", state)
	}
}

// TestInvitationMessageIsCut: the message on an invitation is cut to 500
// characters, counted in characters and not bytes.
func TestInvitationMessageIsCut(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	rig.bindActivity(t)
	id := rig.started(t)
	long := strings.Repeat("\u00e9", 600)
	b, _ := json.Marshal(map[string]any{"message": long, "mentions": []string{carol}})
	if rec := rig.sendAs(t, alice, id, string(b)); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	waitUntil(t, "the message is stored", func() bool {
		rig.db.mu.Lock()
		defer rig.db.mu.Unlock()
		return len(rig.db.messages[mustUUIDNoT(id)]) == 2
	})
	rec := rig.as(t, carol, http.MethodGet, SessionInvitationsPath, "")
	var inv ListSessionInvitationsOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &inv.Body); err != nil || len(inv.Body.Invitations) != 1 {
		t.Fatalf("invitations = %d %s", rec.Code, rec.Body)
	}
	if got := inv.Body.Invitations[0].Message; got != strings.Repeat("\u00e9", 500) {
		t.Errorf("the invitation's message is %d runes, want 500", len([]rune(got)))
	}
}

// TestInviteNeedsAPerson: a project token is not a participant and cannot
// invite, nor answer, nor leave.
func TestAProjectTokenIsNotAParticipant(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	secret := rig.mint(t, rig.project, "bot")
	for _, tc := range []struct{ method, tmpl, body string }{
		{http.MethodPost, ConversationParticipantsPath, `{"user_id":"` + bob + `"}`},
		{http.MethodPost, ConversationParticipantJoinPath, ""},
		{http.MethodPost, ConversationParticipantDismissPath, ""},
		{http.MethodPost, ConversationParticipantLeavePath, ""},
		{http.MethodDelete, ConversationParticipantsPath + "/" + bob, ""},
	} {
		rec := rig.doBearer(t, "Bearer "+secret, false, tc.method, rig.partPath(tc.tmpl, id), tc.body)
		if rec.Code != http.StatusForbidden && rec.Code != http.StatusNotFound {
			t.Errorf("%s %s with a token = %d, want 403 or 404", tc.method, tc.tmpl, rec.Code)
		}
	}
}

// TestDismissAgentNeedsAParticipant: retiring a sub-agent is a write in the
// session, so a member who is not in it is refused before the agent is looked
// up, as for Stop, and a participant is not.
func TestDismissAgentNeedsAParticipant(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	path := strings.Replace(rig.partPath(ConversationAgentDismissPath, id), "{agentID}", "none", 1)
	for _, tc := range []struct {
		user    string
		allowed bool
	}{{alice, true}, {bob, true}, {pam, true}, {carol, false}} {
		code := rig.as(t, tc.user, http.MethodPost, path, "").Code
		if got := code != http.StatusForbidden; got != tc.allowed {
			t.Errorf("dismiss agent as %s = %d, allowed should be %v", tc.user, code, tc.allowed)
		}
	}
}

// TestAMentionDoesNotAskAgainWhoLeftOrDeclined: a person who left or
// dismissed is recorded as mentioned but not invited again; an explicit
// invite still is.
func TestAMentionDoesNotAskAgainWhoLeftOrDeclined(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	rig.post(t, bob, ConversationParticipantLeavePath, id)
	rig.invite(t, alice, id, carol)
	rig.post(t, carol, ConversationParticipantDismissPath, id)
	b, _ := json.Marshal(map[string]any{"message": "again @bob @carol", "mentions": []string{bob, carol}})
	if rec := rig.sendAs(t, alice, id, string(b)); rec.Code != http.StatusAccepted {
		t.Fatalf("send = %d: %s", rec.Code, rec.Body)
	}
	if got := states(rig.participants(t, alice, id)); !slices.Equal(got, []string{alice + ":joined"}) {
		t.Errorf("participants = %v, want nobody asked again", got)
	}
	rig.db.mu.Lock()
	var recorded []string
	for _, m := range rig.db.mentions {
		recorded = append(recorded, m.UserID)
	}
	rig.db.mu.Unlock()
	slices.Sort(recorded)
	if want := []string{bob, carol}; !slices.Equal(recorded, want) {
		t.Errorf("recorded mentions = %v, want %v: they are still recorded for notification", recorded, want)
	}
	if rec := rig.invite(t, alice, id, bob); rec.Code != http.StatusCreated {
		t.Fatalf("explicit invite = %d", rec.Code)
	}
	if got := states(rig.participants(t, alice, id)); !slices.Equal(got, []string{alice + ":joined", bob + ":invited"}) {
		t.Errorf("after an explicit invite: %v, want bob invited", got)
	}
}
