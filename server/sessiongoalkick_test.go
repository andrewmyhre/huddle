package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// Starting an idle agent on a goal (IMM-3072). Every case sets the goal through
// the real routes against a session in a known state and reads what messages
// the session holds afterwards.

func kickRig(t *testing.T, plan *sessionPlan) (*convAPIRig, Conversation) {
	t.Helper()
	rig := newConvAPIRig(t, plan)
	rig.nameTheCaller()
	rig.api.wireGoal()
	c := rig.create(t, "hello")
	return rig, c
}

// settled waits for the first turn, then for the session to stay idle: the
// status can read idle and then running once more while the turn's last writes
// land, and a goal set in that window finds a session that is not idle yet.
func (rig *convAPIRig) settled(t *testing.T, id string) {
	t.Helper()
	rig.waitTurns(t, id, 1)
	for stable := 0; stable < 10; {
		time.Sleep(20 * time.Millisecond)
		if rig.get(t, id).Body.Conversation.Status == SessionIdle {
			stable++
		} else {
			stable = 0
		}
	}
}

func (rig *convAPIRig) messages(t *testing.T, id string) []ConversationMessage {
	t.Helper()
	return rig.get(t, id).Body.Messages
}

// quietMessages is the session's message count once a kick that would have
// happened has had time to: the negative cases cannot poll for it.
func (rig *convAPIRig) quietMessages(t *testing.T, id string) int {
	t.Helper()
	time.Sleep(150 * time.Millisecond)
	return len(rig.messages(t, id))
}

func (rig *convAPIRig) kickNotices(t *testing.T, id string) []string {
	t.Helper()
	var out []string
	for _, e := range rig.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == NoticeGoalKickFailed {
			out = append(out, body["notice"].Text)
		}
	}
	return out
}

func (rig *convAPIRig) setRow(t *testing.T, id string, f func(*sqlc.Session)) {
	t.Helper()
	var cid pgtype.UUID
	if err := cid.Scan(id); err != nil {
		t.Fatal(err)
	}
	rig.db.mu.Lock()
	defer rig.db.mu.Unlock()
	row := rig.db.convs[cid]
	f(&row)
	rig.db.convs[cid] = row
}

// Killed by: not calling kickGoal from SetGoal (no second message), sending a
// different text (assertions), or sending as someone else (CreatedBy).
func TestSetGoalStartsAnIdleAgent(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, nil)
	rig.settled(t, c.ID)
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship the report", "tests pass")); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	out := rig.waitTurns(t, c.ID, 2)
	m := out.Body.Messages[1]
	for _, want := range []string{"The goal was set: ship the report", "tests pass", "goal_report"} {
		if !strings.Contains(m.Message, want) {
			t.Errorf("kick message %q lacks %q", m.Message, want)
		}
	}
	if m.CreatedBy != testSub {
		t.Errorf("kick sent by %q, want the person %q", m.CreatedBy, testSub)
	}
}

// Killed by: gating on status running instead of resumable, or sending to the
// live run only (no relaunch, so no second launch).
func TestSetGoalResumesAnEndedIdleSession(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, nil)
	rig.settled(t, c.ID)
	rig.endIdle(t, c.ID, 0)
	launches := len(rig.launcher.all())
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	rig.waitTurns(t, c.ID, 2)
	if got := len(rig.launcher.all()); got != launches+1 {
		t.Errorf("launches = %d, want %d (a resume)", got, launches+1)
	}
}

// Killed by: dropping the status check (a message is queued mid-turn).
func TestSetGoalDoesNotKickMidTurn(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, &sessionPlan{hang: map[int]bool{1: true}})
	waitUntil(t, "launch", func() bool { return len(rig.launcher.all()) == 1 })
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "")); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	if n := rig.quietMessages(t, c.ID); n != 1 {
		t.Errorf("messages = %d, want 1: a running turn is not kicked", n)
	}
}

// Killed by: dropping the unattended, stopped or profile checks in goalKickable.
func TestSetGoalDoesNotKickWhereTheAgentCannotBe(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]func(*sqlc.Session){
		"unattended": func(r *sqlc.Session) { r.Unattended = true },
		"stopped":    func(r *sqlc.Session) { r.Status = SessionStopped },
		"failed":     func(r *sqlc.Session) { r.Status = SessionFailed },
		"single":     func(r *sqlc.Session) { r.SingleReply = true },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, c := kickRig(t, nil)
			rig.settled(t, c.ID)
			rig.endIdle(t, c.ID, 0)
			rig.setRow(t, c.ID, f)
			if code, g := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "")); code != http.StatusOK || g == nil || g.Status != GoalActive {
				t.Fatalf("PUT = %d, %+v: the goal is saved whatever", code, g)
			}
			if n := rig.quietMessages(t, c.ID); n != 1 {
				t.Errorf("messages = %d, want 1", n)
			}
			if n := rig.kickNotices(t, c.ID); len(n) != 0 {
				t.Errorf("notices = %v, want none for a skipped kick", n)
			}
		})
	}
}

// Killed by: dropping the profile check in goalKickable.
func TestSetGoalDoesNotKickAProfileSession(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, nil)
	rig.settled(t, c.ID)
	rig.endIdle(t, c.ID, 0)
	var cid pgtype.UUID
	_ = cid.Scan(c.ID)
	rig.db.mu.Lock()
	rig.db.profiles = map[pgtype.UUID]sqlc.SessionProfile{cid: {SessionID: cid, Profile: "coder"}}
	rig.db.mu.Unlock()
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "")); code != http.StatusOK {
		t.Fatalf("PUT = %d", code)
	}
	if n := rig.quietMessages(t, c.ID); n != 1 {
		t.Errorf("messages = %d, want 1: a profile session has no goal tools", n)
	}
}

// Killed by: kicking from ClearGoal, from a created goal, from an outcome, or
// from a reject.
func TestOtherGoalChangesDoNotKick(t *testing.T) {
	t.Parallel()
	// Created with a goal: the launch carries it; no second message.
	rig := goalRunRig(t)
	c := rig.createWithGoal(t, "ship", "")
	rig.settled(t, c.ID)
	if n := rig.quietMessages(t, c.ID); n != 1 {
		t.Errorf("create with a goal: messages = %d, want 1", n)
	}
	// An outcome, then a clear, on an idle session.
	ctx := context.Background()
	var cid pgtype.UUID
	_ = cid.Scan(c.ID)
	if _, err := rig.api.RecordGoalOutcome(ctx, cid, rig.goalVersion(t, c.ID), GoalMet, "done", "agent-1"); err != nil {
		t.Fatal(err)
	}
	if n := rig.quietMessages(t, c.ID); n != 1 {
		t.Errorf("outcome: messages = %d, want 1", n)
	}
	rig.goalReq(t, http.MethodDelete, c.ID, "")
	if n := rig.quietMessages(t, c.ID); n != 1 {
		t.Errorf("clear: messages = %d, want 1", n)
	}
	// A rejected proposal.
	if err := rig.api.RecordGoalProposal(ctx, cid, "other", "", "", "agent"); err != nil {
		t.Fatal(err)
	}
	_, p := rig.goalState(t, c.ID)
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalRejectPath, p.ProposedAt); code != http.StatusOK {
		t.Fatalf("reject = %d", code)
	}
	if n := rig.quietMessages(t, c.ID); n != 1 {
		t.Errorf("reject: messages = %d, want 1", n)
	}
}

// Killed by: dropping the unchanged guard (a third message).
func TestSetGoalUnchangedDoesNotKickAgain(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, nil)
	rig.settled(t, c.ID)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests"))
	rig.waitTurns(t, c.ID, 2)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("  ship ", "tests"))
	if n := rig.quietMessages(t, c.ID); n != 2 {
		t.Errorf("messages = %d, want 2: the same goal is not started again", n)
	}
	// An edit is a new goal and starts again.
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests and docs"))
	rig.waitTurns(t, c.ID, 3)
}

// Killed by: returning the send's error from SetGoal, or not storing the notice.
func TestKickFailureKeepsTheGoalAndSaysSo(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, nil)
	rig.settled(t, c.ID)
	rig.endIdle(t, c.ID, 0)
	rig.setRow(t, c.ID, func(r *sqlc.Session) { r.ProviderID = pgtype.UUID{} })
	code, g := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	if code != http.StatusOK || g == nil || g.Status != GoalActive {
		t.Fatalf("PUT = %d, %+v: a failed kick must not fail it", code, g)
	}
	waitUntil(t, "the notice", func() bool { return len(rig.kickNotices(t, c.ID)) == 1 })
	if n := rig.kickNotices(t, c.ID)[0]; !strings.HasPrefix(n, "Could not start the agent on the goal: ") || !strings.Contains(n, "provider") {
		t.Errorf("notice = %q", n)
	}
}

// Killed by: not calling kickGoal from ApproveGoalProposal.
func TestApproveStartsAnIdleAgent(t *testing.T) {
	t.Parallel()
	rig, c := kickRig(t, nil)
	rig.settled(t, c.ID)
	var cid pgtype.UUID
	_ = cid.Scan(c.ID)
	if err := rig.api.RecordGoalProposal(context.Background(), cid, "ship v2", "more tests", "why", "agent"); err != nil {
		t.Fatal(err)
	}
	_, p := rig.goalState(t, c.ID)
	if code, _ := rig.decide(t, c.ID, ConversationGoalProposalApprovePath, p.ProposedAt); code != http.StatusOK {
		t.Fatalf("approve = %d", code)
	}
	out := rig.waitTurns(t, c.ID, 2)
	if m := out.Body.Messages[1].Message; !strings.Contains(m, "ship v2") || !strings.Contains(m, "more tests") {
		t.Errorf("kick message = %q", m)
	}
}
