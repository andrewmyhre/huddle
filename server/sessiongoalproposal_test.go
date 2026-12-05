package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db/sqlc"
	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// A goal an agent proposes (IMM-3060), over memConvDB, which has the semantics
// of db/query/session_goals.sql: a proposal replaces the pending one, a
// decision names the proposal's version and changes nothing for another, and
// an approval writes the goal as SetSessionGoal does.

func (m *memConvDB) GetSessionGoalProposal(_ context.Context, id pgtype.UUID) (sqlc.SessionGoalProposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p, ok := m.proposals[id]; ok {
		return p, nil
	}
	return sqlc.SessionGoalProposal{}, pgx.ErrNoRows
}

func (m *memConvDB) SetSessionGoalProposal(_ context.Context, a sqlc.SetSessionGoalProposalParams) (sqlc.SessionGoalProposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.proposals == nil {
		m.proposals = map[pgtype.UUID]sqlc.SessionGoalProposal{}
	}
	p := sqlc.SessionGoalProposal{SessionID: a.SessionID, Objective: a.Objective, Criteria: a.Criteria, Note: a.Note, ProposedBy: a.ProposedBy,
		ProposedAt: pgtype.Timestamptz{Time: time.Now().Truncate(time.Microsecond), Valid: true}}
	m.proposals[a.SessionID] = p
	return p, nil
}

func (m *memConvDB) DeleteSessionGoalProposal(_ context.Context, a sqlc.DeleteSessionGoalProposalParams) (sqlc.SessionGoalProposal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.proposals[a.SessionID]
	if !ok || !p.ProposedAt.Time.Equal(a.ProposedAt.Time) {
		return sqlc.SessionGoalProposal{}, pgx.ErrNoRows
	}
	delete(m.proposals, a.SessionID)
	return p, nil
}

func (m *memConvDB) ApproveSessionGoalProposal(_ context.Context, a sqlc.ApproveSessionGoalProposalParams) (sqlc.SessionGoal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p, ok := m.proposals[a.SessionID]
	if !ok || !p.ProposedAt.Time.Equal(a.ProposedAt.Time) {
		return sqlc.SessionGoal{}, pgx.ErrNoRows
	}
	delete(m.proposals, a.SessionID)
	return m.putGoal(sqlc.SessionGoal{SessionID: a.SessionID, Objective: p.Objective, Criteria: p.Criteria, Status: GoalActive, UpdatedBy: a.UpdatedBy}), nil
}

func sendProposal(s *fakeLabSession, objective, criteria, note string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_GoalProposal{GoalProposal: &harnessv1.GoalProposal{Objective: objective, Criteria: criteria, Note: note}}})
}

// goalState is the goal and the pending proposal as GET reports them.
func (rig *convAPIRig) goalState(t *testing.T, id string) (*SessionGoal, *GoalProposal) {
	t.Helper()
	rec := rig.do(t, http.MethodGet, convPath(ConversationGoalPath, rig.project, id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET goal = %d: %s", rec.Code, rec.Body)
	}
	var out SessionGoalOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Goal, out.Body.Proposal
}

func decisionBody(at time.Time) string {
	b, _ := json.Marshal(map[string]time.Time{"proposed_at": at})
	return string(b)
}

func (rig *convAPIRig) decide(t *testing.T, id, tmpl string, at time.Time) (int, *SessionGoal) {
	t.Helper()
	rec := rig.do(t, http.MethodPost, convPath(tmpl, rig.project, id), decisionBody(at))
	var out SessionGoalOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	return rec.Code, out.Body.Goal
}

// goalNoticeTexts are the notices of the session with code, once the run stored them.
func (rig *convAPIRig) goalNoticeTexts(t *testing.T, id, code string) []string {
	t.Helper()
	rig.goalNotices(t, id) // settles the run's pending events
	var out []string
	for _, e := range rig.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == code {
			out = append(out, body["notice"].Text)
		}
	}
	return out
}

// Killed by: deleting the GetGoalProposal case in the loop, storing no proposal,
// making a proposal write the goal (SetSessionGoal) or replace its version,
// storing the proposal without the note, or no goal_proposed notice.
func TestHarnessProposalIsPendingAndNeverChangesTheGoal(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests pass"))
	before, _ := rig.goalState(t, c.ID)
	sentBefore := len(s.sentGoals())
	sendProposal(s, "  ship v2 ", "tests pass\nPR open", "the owner asked")
	rig.barrier(t, s, c.ID)
	g, p := rig.goalState(t, c.ID)
	if p == nil || p.Objective != "ship v2" || p.Criteria != "tests pass\nPR open" || p.Note != "the owner asked" || p.ProposedBy != goalOutcomeBy || p.ProposedAt.IsZero() {
		t.Fatalf("proposal = %+v", p)
	}
	if g.Objective != "ship" || g.Criteria != "tests pass" || g.Status != GoalActive || !g.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("a proposal changed the goal: %+v, was %+v", g, before)
	}
	if len(s.sentGoals()) != sentBefore {
		t.Fatal("a proposal was pushed to the harness as a goal")
	}
	if got := rig.goalNoticeTexts(t, c.ID, NoticeGoalProposed); len(got) != 1 || got[0] != "The agent proposed a goal: ship v2" {
		t.Fatalf("goal_proposed notices = %q", got)
	}
	// A new proposal replaces the pending one.
	time.Sleep(2 * time.Millisecond)
	sendProposal(s, "ship v3", "", "")
	rig.barrier(t, s, c.ID)
	g2, p2 := rig.goalState(t, c.ID)
	if p2 == nil || p2.Objective != "ship v3" || p2.Note != "" || !p2.ProposedAt.After(p.ProposedAt) {
		t.Fatalf("replacing proposal = %+v (was %+v)", p2, p)
	}
	if g2.Objective != "ship" {
		t.Fatalf("goal after a second proposal = %+v", g2)
	}
}

// A session with no goal takes a proposal too, and still has no goal.
func TestProposalOnASessionWithNoGoal(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	sendProposal(s, "first goal", "", "")
	rig.barrier(t, s, c.ID)
	if g, p := rig.goalState(t, c.ID); g != nil || p == nil || p.Objective != "first goal" {
		t.Fatalf("goal = %+v, proposal = %+v", g, p)
	}
}

// Killed by: dropping the checkedProposal call, or any one of its limits.
func TestProposalBreakingTheLimitsIsDropped(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	for _, bad := range [][3]string{
		{"", "", ""},
		{"   ", "", ""},
		{strings.Repeat("x", 301), "", ""},
		{"two\nlines", "", ""},
		{"o", strings.Repeat("x", 4001), ""},
		{"o", "bell\x07", ""},
		{"o", "", strings.Repeat("x", 1001)},
		{"o", "", "bell\x07"},
	} {
		sendProposal(s, bad[0], bad[1], bad[2])
	}
	rig.barrier(t, s, c.ID)
	if _, p := rig.goalState(t, c.ID); p != nil {
		t.Fatalf("a proposal over the limits was stored: %+v", p)
	}
	// The limits are inclusive.
	sendProposal(s, strings.Repeat("x", 300), strings.Repeat("y", 4000), strings.Repeat("z", 1000))
	rig.barrier(t, s, c.ID)
	if _, p := rig.goalState(t, c.ID); p == nil || len(p.Objective) != 300 || len(p.Criteria) != 4000 || len(p.Note) != 1000 {
		t.Fatalf("a proposal at the limits was not stored: %+v", p)
	}
}

// A proposal that is the active goal already is dropped: there is nothing to
// decide. One for a cleared or met goal is not.
func TestProposalEqualToTheActiveGoalIsDropped(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests"))
	sendProposal(s, "ship", "tests", "same")
	rig.barrier(t, s, c.ID)
	if _, p := rig.goalState(t, c.ID); p != nil {
		t.Fatalf("a proposal equal to the active goal was stored: %+v", p)
	}
	rig.goalReq(t, http.MethodDelete, c.ID, "")
	sendProposal(s, "ship", "tests", "again")
	rig.barrier(t, s, c.ID)
	if _, p := rig.goalState(t, c.ID); p == nil {
		t.Fatal("a proposal equal to a cleared goal was dropped")
	}
}

// An unattended run has no tool to propose with, so a proposal from one is
// dropped before it is stored.
func TestUnattendedRunsProposalIsDropped(t *testing.T) {
	t.Parallel()
	called := false
	r := &sessionRun{unattended: true, log: zap.NewNop(), c: &sessionRunner{goalProposal: func(context.Context, pgtype.UUID, string, string, string, string) error {
		called = true
		return nil
	}}}
	r.recordGoalProposal(&harnessv1.GoalProposal{Objective: "x"})
	if called {
		t.Fatal("an unattended run's proposal was stored")
	}
}

// Killed by: not deleting the proposal, applying a different objective, not
// setting active, not pushing to the run, or not making a new version.
func TestApproveAppliesTheProposalLikeAPut(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests"))
	old := rig.goalVersion(t, c.ID)
	// The run met it, so the new goal also revives a finished one.
	sendOutcome(s, "met", "done", goalVersion(old))
	rig.barrier(t, s, c.ID)
	time.Sleep(2 * time.Millisecond)
	sendProposal(s, "ship v2", "more tests", "scope grew")
	rig.barrier(t, s, c.ID)
	_, p := rig.goalState(t, c.ID)
	pushed := len(s.sentGoals())
	code, g := rig.decide(t, c.ID, ConversationGoalProposalApprovePath, p.ProposedAt)
	if code != http.StatusOK || g == nil {
		t.Fatalf("approve = %d, %+v", code, g)
	}
	if g.Objective != "ship v2" || g.Criteria != "more tests" || g.Status != GoalActive || g.Evidence != "" || g.Reason != "" || g.UpdatedBy != testSub || !g.UpdatedAt.After(old) {
		t.Fatalf("goal after approve = %+v", g)
	}
	got, pending := rig.goalState(t, c.ID)
	if pending != nil || got.Objective != "ship v2" || got.Status != GoalActive {
		t.Fatalf("after approve: goal %+v, proposal %+v", got, pending)
	}
	waitUntil(t, "the approved goal pushed", func() bool { return len(s.sentGoals()) > pushed })
	if last := s.sentGoals()[len(s.sentGoals())-1]; last.GetObjective() != "ship v2" || last.GetVersion() != goalVersion(g.UpdatedAt) || last.GetCleared() {
		t.Fatalf("pushed goal = %v", last)
	}
	if n := rig.goalNotices(t, c.ID); n[len(n)-1] != goalTester+" approved the agent's goal: ship v2" {
		t.Fatalf("goal_changed notices = %q", n)
	}
	// The same proposal cannot be decided twice.
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalApprovePath, p.ProposedAt); code != http.StatusConflict {
		t.Fatalf("a second approve = %d, want 409", code)
	}
}

// Killed by: not deleting the proposal, or touching the goal.
func TestRejectDiscardsTheProposalAndKeepsTheGoal(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests"))
	before := rig.goalVersion(t, c.ID)
	sendProposal(s, "something else", "", "")
	rig.barrier(t, s, c.ID)
	_, p := rig.goalState(t, c.ID)
	pushed := len(s.sentGoals())
	code, g := rig.decide(t, c.ID, ConversationGoalProposalRejectPath, p.ProposedAt)
	if code != http.StatusOK || g == nil || g.Objective != "ship" {
		t.Fatalf("reject = %d, %+v", code, g)
	}
	got, pending := rig.goalState(t, c.ID)
	if pending != nil || got.Objective != "ship" || !got.UpdatedAt.Equal(before) || got.Status != GoalActive {
		t.Fatalf("after reject: goal %+v, proposal %+v", got, pending)
	}
	if len(s.sentGoals()) != pushed {
		t.Fatal("a rejection pushed a goal to the harness")
	}
	if n := rig.goalNoticeTexts(t, c.ID, NoticeGoalProposed); len(n) != 2 || n[1] != goalTester+" rejected the agent's proposed goal" {
		t.Fatalf("goal_proposed notices = %q", n)
	}
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalRejectPath, p.ProposedAt); code != http.StatusConflict {
		t.Fatalf("a second reject = %d, want 409", code)
	}
}

// A decision names the proposal the person saw: a replaced one is 409 and
// changes nothing, and so is a decision with none pending.
func TestDecisionOfAReplacedOrMissingProposalIs409(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalApprovePath, time.Now()); code != http.StatusConflict {
		t.Fatalf("approve with none pending = %d, want 409", code)
	}
	sendProposal(s, "first", "", "")
	rig.barrier(t, s, c.ID)
	_, seen := rig.goalState(t, c.ID)
	time.Sleep(2 * time.Millisecond)
	sendProposal(s, "second", "", "")
	rig.barrier(t, s, c.ID)
	for _, tmpl := range []string{ConversationGoalProposalApprovePath, ConversationGoalProposalRejectPath} {
		if code, _ := rig.decide(t, c.ID, tmpl, seen.ProposedAt); code != http.StatusConflict {
			t.Fatalf("%s of a replaced proposal = %d, want 409", tmpl, code)
		}
	}
	g, p := rig.goalState(t, c.ID)
	if g != nil || p == nil || p.Objective != "second" {
		t.Fatalf("a refused decision changed state: goal %+v, proposal %+v", g, p)
	}
}

// Killed by: gating approve or reject on read only, not on the starter, or
// dropping the token's own-session check.
func TestGoalProposalDecisionsAreTheOwnersToMake(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	rig.api.wireGoal()
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	sid := rig.storedRow(id).ID
	ctx := context.Background()
	n := 0
	propose := func(sess pgtypeUUID) time.Time {
		t.Helper()
		n++
		if err := rig.api.RecordGoalProposal(ctx, sess, "a goal "+strings.Repeat("v", n), "done", "why", goalOutcomeBy); err != nil {
			t.Fatal(err)
		}
		p, err := rig.db.GetSessionGoalProposal(ctx, sess)
		if err != nil {
			t.Fatal(err)
		}
		return p.ProposedAt.Time
	}
	at := propose(sid)
	approve := rig.partPath(ConversationGoalProposalApprovePath, id)
	reject := rig.partPath(ConversationGoalProposalRejectPath, id)
	for _, path := range []string{approve, reject} {
		if rec := rig.as(t, bob, http.MethodPost, path, decisionBody(at)); rec.Code != http.StatusForbidden {
			t.Errorf("participant POST %s = %d, want 403", path, rec.Code)
		}
		if rec := rig.as(t, carol, http.MethodPost, path, decisionBody(at)); rec.Code != http.StatusForbidden {
			t.Errorf("non-participant POST %s = %d, want 403", path, rec.Code)
		}
	}
	// A participant reads the proposal, and it is still pending.
	if rec := rig.as(t, bob, http.MethodGet, rig.partPath(ConversationGoalPath, id), ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"objective":"a goal v"`) {
		t.Fatalf("participant GET = %d: %s", rec.Code, rec.Body)
	}
	if _, err := rig.db.GetSessionGoalProposal(ctx, sid); err != nil {
		t.Fatalf("a refused decision removed the proposal: %v", err)
	}
	if rec := rig.as(t, alice, http.MethodPost, approve, decisionBody(at)); rec.Code != http.StatusOK {
		t.Fatalf("starter approve = %d: %s", rec.Code, rec.Body)
	}
	// A Project Manager may decide, here a reject.
	at = propose(sid)
	if rec := rig.as(t, pam, http.MethodPost, reject, decisionBody(at)); rec.Code != http.StatusOK {
		t.Fatalf("manager reject = %d: %s", rec.Code, rec.Body)
	}
	// A token decides only on a session it started.
	secret := rig.mint(t, rig.project, "bot")
	own := rig.tokenCreate(t, "Bearer "+secret, "x")
	ownID := rig.storedRow(own.ID).ID
	for _, tc := range []struct {
		id   string
		sess pgtypeUUID
		want []int
	}{{own.ID, ownID, []int{http.StatusOK}}, {id, sid, []int{http.StatusForbidden, http.StatusNotFound}}} {
		at := propose(tc.sess)
		rec := rig.doBearer(t, "Bearer "+secret, false, http.MethodPost, rig.partPath(ConversationGoalProposalApprovePath, tc.id), decisionBody(at))
		ok := false
		for _, w := range tc.want {
			ok = ok || rec.Code == w
		}
		if !ok {
			t.Errorf("token approve on %s = %d, want one of %v", tc.id, rec.Code, tc.want)
		}
	}
	if g, err := rig.db.GetSessionGoal(ctx, sid); err != nil || g.Objective != "a goal v" || g.UpdatedBy != alice {
		t.Fatalf("goal after the token was refused = %+v, %v (want alice's approval only)", g, err)
	}
}

type pgtypeUUID = pgtype.UUID

// RecordGoalProposal is the harness's entry and has no route: it validates, is
// idempotent per proposal and never writes the goal.
func TestRecordGoalProposalRefusesBadInput(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	ctx := context.Background()
	id := rig.storedRow(c.ID).ID
	if err := rig.api.RecordGoalProposal(ctx, id, "o", "", "", ""); err == nil {
		t.Error("a proposal with no proposer was stored")
	}
	if err := rig.api.RecordGoalProposal(ctx, id, "", "", "", "agent"); err == nil {
		t.Error("an empty objective was stored")
	}
	if err := rig.api.RecordGoalProposal(ctx, id, "o", "", "", "agent"); err != nil {
		t.Fatal(err)
	}
	if g, p := rig.goalState(t, c.ID); g != nil || p == nil {
		t.Fatalf("goal %+v, proposal %+v", g, p)
	}
}
