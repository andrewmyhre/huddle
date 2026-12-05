package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// Running a session's goal (IMM-3058): the launch carries it, a PUT or DELETE
// reaches the live harness, and the harness's outcome is recorded against the
// version it was given.

// goalRunRig is a rig whose runner reads goals at launch, records outcomes and
// catches a launched run up, as the API wires them.
func goalRunRig(t *testing.T) *convAPIRig {
	t.Helper()
	return goalRunRigWith(t, nil)
}

// goalRunRigHeld keeps the first turn open, so the harness stays live for the
// events a test sends it (the barrier waits on the stream, which a session that
// ended no longer reads).
func goalRunRigHeld(t *testing.T) *convAPIRig {
	t.Helper()
	return goalRunRigWith(t, &sessionPlan{hang: map[int]bool{1: true}})
}

func goalRunRigWith(t *testing.T, plan *sessionPlan) *convAPIRig {
	t.Helper()
	rig := newConvAPIRig(t, plan)
	rig.nameTheCaller()
	rig.api.wireGoal()
	rig.api.runner.afterLaunch = rig.api.catchUpGoal
	return rig
}

func (rig *convAPIRig) createWithGoal(t *testing.T, objective, criteria string) Conversation {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"provider_id": rig.provider, "model": "claude-test", "message": "hi", "title": "First",
		"goal": map[string]string{"objective": objective, "criteria": criteria},
	})
	rec := rig.do(t, http.MethodPost, convPath(ConversationsPath, rig.project, ""), string(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	if err := json.Unmarshal(rec.Body.Bytes(), &out.Body); err != nil {
		t.Fatal(err)
	}
	return out.Body.Conversation
}

func (rig *convAPIRig) launched(t *testing.T) *fakeLabSession {
	t.Helper()
	var s *fakeLabSession
	waitUntil(t, "a harness launched", func() bool {
		rig.launcher.mu.Lock()
		defer rig.launcher.mu.Unlock()
		if len(rig.launcher.sessions) == 0 {
			return false
		}
		s = rig.launcher.sessions[len(rig.launcher.sessions)-1]
		return true
	})
	return s
}

// Killed by: dropping the env var in launchSession, dropping the Goal fact
// (session.md), reading no goal at launch, or sending an inactive goal.
func TestLaunchCarriesTheActiveGoal(t *testing.T) {
	t.Parallel()
	rig := goalRunRig(t)
	c := rig.createWithGoal(t, "ship the report", "tests pass\nPR open")
	s := rig.launched(t)
	_, g := rig.goalReq(t, http.MethodGet, c.ID, "")
	raw := s.spec.Env[SessionGoalEnv]
	if raw == "" {
		t.Fatalf("the launch env has no %s", SessionGoalEnv)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got["objective"] != "ship the report" || got["criteria"] != "tests pass\nPR open" || got["version"] != goalVersion(g.UpdatedAt) {
		t.Fatalf("launch goal = %v, want the stored goal at version %s", got, goalVersion(g.UpdatedAt))
	}
	doc := s.spec.Env[SessionContextEnv]
	for _, want := range []string{"## Goal", "Objective: ship the report", "> tests pass", "> PR open", "goal_report"} {
		if !strings.Contains(doc, want) {
			t.Errorf("session.md lacks %q:\n%s", want, doc)
		}
	}
}

// A session with no goal, or a cleared one, launches with neither.
func TestLaunchWithoutAnActiveGoalCarriesNone(t *testing.T) {
	t.Parallel()
	rig := goalRunRig(t)
	rig.create(t, "hi")
	s := rig.launched(t)
	if v, ok := s.spec.Env[SessionGoalEnv]; ok {
		t.Fatalf("a session with no goal launched with %s=%q", SessionGoalEnv, v)
	}
	if strings.Contains(s.spec.Env[SessionContextEnv], "## Goal") {
		t.Fatal("session.md has a Goal section for a session with no goal")
	}
	if g := goalEnvValue(&SessionGoal{Objective: "x", Status: GoalCleared}); g != "" {
		t.Fatalf("a cleared goal's env value = %q", g)
	}
	if g := goalEnvValue(&SessionGoal{Objective: "x", Status: GoalMet}); g != "" {
		t.Fatalf("a met goal's env value = %q", g)
	}
}

// Killed by: deleting the pushGoal call in SetGoal or in ClearGoal, or sending
// the old version.
func TestPutAndDeleteReachTheLiveHarness(t *testing.T) {
	t.Parallel()
	rig := goalRunRig(t)
	c := rig.create(t, "hi")
	rig.waitTurns(t, c.ID, 1)
	s := rig.launched(t)
	if len(s.sentGoals()) != 0 {
		t.Fatalf("a session with no goal was sent %v", s.sentGoals())
	}
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("land it", "CI green")); code != http.StatusOK {
		t.Fatalf("set = %d", code)
	}
	v1 := rig.goalVersion(t, c.ID)
	sent := s.sentGoals()
	if len(sent) != 1 || sent[0].GetCleared() || sent[0].GetObjective() != "land it" || sent[0].GetCriteria() != "CI green" || sent[0].GetVersion() != goalVersion(v1) {
		t.Fatalf("after PUT the harness was sent %v, want land it at version %s", sent, goalVersion(v1))
	}
	waitUntil(t, "session.md re-rendered with the goal", func() bool {
		return len(s.ctxDocs) > 0 && strings.Contains(s.ctxDocs[len(s.ctxDocs)-1], "Objective: land it")
	})
	// An edit is a new version.
	time.Sleep(2 * time.Millisecond)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("land it", "CI green and reviewed"))
	v2 := rig.goalVersion(t, c.ID)
	sent = s.sentGoals()
	if len(sent) != 2 || sent[1].GetCriteria() != "CI green and reviewed" || sent[1].GetVersion() != goalVersion(v2) || v1.Equal(v2) {
		t.Fatalf("after the edit the harness was sent %v, want the edited criteria at a new version", sent)
	}
	if code, _ := rig.goalReq(t, http.MethodDelete, c.ID, ""); code != http.StatusOK {
		t.Fatal("clear failed")
	}
	sent = s.sentGoals()
	if len(sent) != 3 || !sent[2].GetCleared() || sent[2].GetObjective() != "" {
		t.Fatalf("after DELETE the harness was sent %v, want cleared", sent)
	}
	waitUntil(t, "session.md without the goal", func() bool {
		return !strings.Contains(s.ctxDocs[len(s.ctxDocs)-1], "## Goal")
	})
}

// A launch catches up a goal set between the plan and the harness's attach.
func TestCatchUpSendsTheGoalAfterLaunch(t *testing.T) {
	t.Parallel()
	rig := goalRunRig(t)
	c := rig.createWithGoal(t, "ship", "")
	rig.waitTurns(t, c.ID, 1)
	s := rig.launched(t)
	waitUntil(t, "the catch-up goal", func() bool { return len(s.sentGoals()) > 0 })
	if g := s.sentGoals()[0]; g.GetObjective() != "ship" || g.GetCleared() {
		t.Fatalf("catch-up sent %v", g)
	}
}

func sendOutcome(s *fakeLabSession, status, text, version string) {
	s.send(&harnessv1.FromHarness{Msg: &harnessv1.FromHarness_GoalOutcome{GoalOutcome: &harnessv1.GoalOutcome{Status: status, Text: text, GoalVersion: version}}})
}

// Killed by: deleting the GetGoalOutcome case in the loop, recording without
// the version (a stale report would land), or recording as the wrong status.
func TestHarnessOutcomeIsRecordedWithItsVersion(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests"))
	v := goalVersion(rig.goalVersion(t, c.ID))
	sendOutcome(s, "met", "go test passed", v)
	rig.barrier(t, s, c.ID)
	_, g := rig.goalReq(t, http.MethodGet, c.ID, "")
	if g.Status != GoalMet || g.Evidence != "go test passed" || g.UpdatedBy != goalOutcomeBy {
		t.Fatalf("goal after a met report = %+v", g)
	}
	// Blocked, on a new goal.
	time.Sleep(2 * time.Millisecond)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship again", ""))
	v = goalVersion(rig.goalVersion(t, c.ID))
	sendOutcome(s, "blocked", "needs the prod key", v)
	rig.barrier(t, s, c.ID)
	if _, g = rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalBlocked || g.Reason != "needs the prod key" {
		t.Fatalf("goal after a blocked report = %+v", g)
	}
	got := rig.goalNotices(t, c.ID)
	if got[len(got)-1] != "The agent reported the goal blocked: needs the prod key" {
		t.Fatalf("notices = %q", got)
	}
}

// A report for a goal the owner has since edited is dropped with a log, and
// the new goal stays active. The same for an unparsable version, an unknown
// status and a cleared goal.
func TestStaleOutcomeIsDroppedNotAnError(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("first", ""))
	old := goalVersion(rig.goalVersion(t, c.ID))
	time.Sleep(2 * time.Millisecond)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("second", ""))
	sendOutcome(s, "met", "evidence for the first", old)
	sendOutcome(s, "met", "x", "not a time")
	sendOutcome(s, "done", "x", goalVersion(rig.goalVersion(t, c.ID)))
	rig.barrier(t, s, c.ID)
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalActive || g.Objective != "second" || g.Evidence != "" {
		t.Fatalf("a stale or malformed report changed the goal: %+v", g)
	}
	if !strings.Contains(rig.logs.String(), "no longer active was dropped") {
		t.Fatal("the stale report was not logged")
	}
	// A cleared goal takes no outcome either.
	cur := goalVersion(rig.goalVersion(t, c.ID))
	rig.goalReq(t, http.MethodDelete, c.ID, "")
	sendOutcome(s, "met", "late", cur)
	rig.barrier(t, s, c.ID)
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalCleared {
		t.Fatalf("a late report revived a cleared goal: %+v", g)
	}
}

// Killed by: deleting the stop_limit case (nothing is stored), or storing it
// under another code.
func TestStopLimitIsANoticeAndLeavesTheGoalActive(t *testing.T) {
	t.Parallel()
	rig := goalRunRigHeld(t)
	c := rig.create(t, "hi")
	s := rig.launched(t)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	sendOutcome(s, "stop_limit", "the agent tried to stop 4 times", goalVersion(rig.goalVersion(t, c.ID)))
	rig.barrier(t, s, c.ID)
	var got []string
	for _, e := range rig.eventsAs(t, "", c.ID) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == NoticeGoalStopLimit {
			got = append(got, body["notice"].Text)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], "the agent tried to stop 4 times") {
		t.Fatalf("stop limit notices = %q", got)
	}
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalActive {
		t.Fatalf("the stop limit changed the goal: %+v", g)
	}
}

// An unattended session has no tools to report with, so it is neither given a
// goal at launch nor pushed one.
func TestUnattendedRunIsNeverHeldToAGoal(t *testing.T) {
	t.Parallel()
	r := &sessionRun{unattended: true}
	if err := r.setSessionGoal(context.Background(), &SessionGoal{Objective: "x", Status: GoalActive}); err != nil {
		t.Fatal(err)
	}
}

func TestGoalMessageIsClearedForAnInactiveGoal(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 4, 10, 0, 0, 123456000, time.FixedZone("x", 3600))
	m := goalMessage(&SessionGoal{Objective: "o", Criteria: "c", Status: GoalActive, UpdatedAt: at})
	if m.GetCleared() || m.GetObjective() != "o" || m.GetCriteria() != "c" || m.GetVersion() != "2026-12-04T09:00:00.123456Z" {
		t.Fatalf("active goal message = %v", m)
	}
	for _, g := range []*SessionGoal{nil, {Objective: "o", Status: GoalCleared}, {Objective: "o", Status: GoalMet}, {Objective: "o", Status: GoalBlocked}} {
		if m := goalMessage(g); !m.GetCleared() || m.GetObjective() != "" || m.GetVersion() != "" {
			t.Fatalf("goalMessage(%+v) = %v, want cleared", g, m)
		}
	}
	// The version round-trips to the instant, which is what the outcome's
	// UPDATE compares.
	back, err := time.Parse(time.RFC3339Nano, goalVersion(at))
	if err != nil || !back.Equal(at) {
		t.Fatalf("version round trip = %v, %v", back, err)
	}
}

// The in-process goal server's name is reserved at every tier: validateMCPName
// is what the project, personal, organization and install creates share.
// Killed by: deleting the mcpReservedGoalName check.
func TestMCPServerNameHuddleGoalIsReserved(t *testing.T) {
	t.Parallel()
	if err := validateMCPName("huddle_goal"); err == nil || !strings.Contains(err.Error(), "reserved") {
		t.Fatalf("validateMCPName(huddle_goal) = %v, want a reserved refusal", err)
	}
	for _, tier := range []string{"project", "personal", "organization", "install"} {
		if err := validateMCPServerName("huddle_goal", tier); err == nil {
			t.Errorf("tier %s accepted huddle_goal", tier)
		}
	}
	if err := validateMCPName("huddle_goals"); err != nil {
		t.Fatalf("a different name was refused: %v", err)
	}
}
