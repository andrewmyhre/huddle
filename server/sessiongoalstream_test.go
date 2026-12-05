package server

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// IMM-3071: every change of a goal is a readable stream entry that names who
// and what.

// goalTester is the name the rig's caller has in the directory.
const goalTester = "Ada Admin"

// nameTheCaller gives the rig's signed-in caller a directory name, as a real
// install has once they signed in.
func (rig *convAPIRig) nameTheCaller() {
	rig.api.runner.names = func(_ context.Context, subjects []string) ([]sqlc.User, error) {
		var out []sqlc.User
		for _, s := range subjects {
			if s == testSub {
				out = append(out, sqlc.User{Subject: testSub, Name: goalTester, Email: "ada@example.com"})
			}
		}
		return out, nil
	}
}

// goalStreamNotices is every goal notice (either code) of the session, in order.
func (rig *convAPIRig) goalStreamNotices(t *testing.T, id string) []SessionNotice {
	t.Helper()
	rig.goalNotices(t, id) // settles the run's pending events
	var out []SessionNotice
	for _, e := range rig.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && (body["notice"].Code == NoticeGoalChanged || body["notice"].Code == NoticeGoalProposed) {
			out = append(out, body["notice"])
		}
	}
	return out
}

func wantGoalNotice(t *testing.T, got SessionNotice, code, action, actor, text, detail string) {
	t.Helper()
	if got.Code != code || got.Action != action || got.Actor != actor || got.Text != text || got.Detail != detail {
		t.Fatalf("notice = %+v, want code %q action %q actor %q text %q detail %q", got, code, action, actor, text, detail)
	}
}

// Killed by: a text that does not name the person, the same verb for a set and
// an edit, an actor left out, or the criteria dropped from the detail.
func TestGoalSetEditClearNoticesNameThePerson(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship v1", "tests pass"))
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship v2", ""))
	rig.goalReq(t, http.MethodDelete, c.ID, "")
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship v3", ""))
	got := rig.goalStreamNotices(t, c.ID)
	if len(got) != 4 {
		t.Fatalf("notices = %+v, want 4", got)
	}
	wantGoalNotice(t, got[0], NoticeGoalChanged, GoalActionSet, testSub, goalTester+" set the goal: ship v1", "tests pass")
	wantGoalNotice(t, got[1], NoticeGoalChanged, GoalActionChanged, testSub, goalTester+" changed the goal: ship v2", "")
	wantGoalNotice(t, got[2], NoticeGoalChanged, GoalActionCleared, testSub, goalTester+" cleared the goal", "")
	// After a clear the goal is new again, not an edit.
	wantGoalNotice(t, got[3], NoticeGoalChanged, GoalActionSet, testSub, goalTester+" set the goal: ship v3", "")
}

// Killed by: a met notice that carries the evidence in its text instead of its
// detail, a blocked text with no reason, or a reason not cut to 200 characters.
func TestGoalOutcomeNoticesSayTheAgentReported(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	id := rig.storedRow(c.ID).ID
	ctx := context.Background()
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	if _, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalMet, "all green", "agent"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship again", ""))
	long := ""
	for i := 0; i < 300; i++ {
		long += "x"
	}
	if _, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalBlocked, long, "agent"); err != nil {
		t.Fatal(err)
	}
	got := rig.goalStreamNotices(t, c.ID)
	if len(got) != 4 {
		t.Fatalf("notices = %+v, want 4", got)
	}
	wantGoalNotice(t, got[1], NoticeGoalChanged, GoalMet, "", "The agent reported the goal met", "all green")
	wantGoalNotice(t, got[3], NoticeGoalChanged, GoalBlocked, "", "The agent reported the goal blocked: "+long[:200]+"...", long)
}

// Killed by: the approval's text missing the person or the word approved, or a
// rejection that stays a bare proposal text.
func TestGoalProposalNoticesNameWhoDecided(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	sendProposal(s, "ship v2", "tests pass", "")
	rig.barrier(t, s, c.ID)
	_, p := rig.goalState(t, c.ID)
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalApprovePath, p.ProposedAt); code != http.StatusOK {
		t.Fatalf("approve = %d", code)
	}
	sendProposal(s, "ship v3", "", "")
	rig.barrier(t, s, c.ID)
	_, p = rig.goalState(t, c.ID)
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalRejectPath, p.ProposedAt); code != http.StatusOK {
		t.Fatalf("reject = %d", code)
	}
	got := rig.goalStreamNotices(t, c.ID)
	if len(got) != 4 {
		t.Fatalf("notices = %+v, want 4", got)
	}
	wantGoalNotice(t, got[0], NoticeGoalProposed, GoalActionProposed, "", "The agent proposed a goal: ship v2", "tests pass")
	wantGoalNotice(t, got[1], NoticeGoalChanged, GoalActionApproved, testSub, goalTester+" approved the agent's goal: ship v2", "tests pass")
	wantGoalNotice(t, got[2], NoticeGoalProposed, GoalActionProposed, "", "The agent proposed a goal: ship v3", "")
	wantGoalNotice(t, got[3], NoticeGoalProposed, GoalActionRejected, testSub, goalTester+" rejected the agent's proposed goal", "ship v3")
}

// Killed by: labelling a caller the directory does not know with anything but
// the unknown-user wording, so an id never reaches the stream as a name.
func TestGoalNoticeNamesAnUnknownPersonSafely(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	rig.api.runner.names = nil
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	got := rig.goalStreamNotices(t, c.ID)
	if len(got) != 1 || got[0].Text != senderUnknown+" set the goal: ship" {
		t.Fatalf("notices = %+v", got)
	}
}

// Killed by: no notice at create, a text that does not name the creator, or
// the criteria left out of the detail.
func TestGoalGivenAtCreateIsRecordedInTheStream(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.createWithGoal(t, "ship it", "tests pass")
	rig.launched(t)
	got := rig.goalStreamNotices(t, c.ID)
	if len(got) != 1 {
		t.Fatalf("notices = %+v, want 1", got)
	}
	wantGoalNotice(t, got[0], NoticeGoalChanged, GoalActionSet, testSub, goalTester+" set the goal: ship it", "tests pass")
}

// Killed by: removing the cap on a goal notice's detail, or on a proposal
// notice's detail.
func TestGoalNoticeDetailIsCapped(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	row := rig.storedRow(c.ID)
	long := ""
	for i := 0; i < maxGoalText+500; i++ {
		long += "y"
	}
	rig.api.goalNotice(context.Background(), row, SessionNotice{Text: "a", Detail: long})
	rig.api.proposalNotice(context.Background(), row, SessionNotice{Text: "b", Detail: long})
	got := rig.goalStreamNotices(t, c.ID)
	if len(got) != 2 {
		t.Fatalf("notices = %d, want 2", len(got))
	}
	for _, n := range got {
		if r := []rune(n.Detail); len(r) != maxGoalText+3 {
			t.Fatalf("detail has %d runes, want the cap %d plus the ellipsis", len(r), maxGoalText)
		}
	}
}
