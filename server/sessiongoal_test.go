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

	"github.com/andrewmyhre/huddle/db/sqlc"
)

// A session's goal (IMM-3057), over memConvDB, which has the semantics of
// db/query/session_goals.sql: a set replaces the goal and makes it active with
// no evidence or reason, a clear keeps the objective, and an outcome lands
// only on an active goal.

func (m *memConvDB) GetSessionGoal(_ context.Context, id pgtype.UUID) (sqlc.SessionGoal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if g, ok := m.goals[id]; ok {
		return g, nil
	}
	return sqlc.SessionGoal{}, pgx.ErrNoRows
}

func (m *memConvDB) putGoal(g sqlc.SessionGoal) sqlc.SessionGoal {
	if m.goals == nil {
		m.goals = map[pgtype.UUID]sqlc.SessionGoal{}
	}
	g.UpdatedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	m.goals[g.SessionID] = g
	return g
}

func (m *memConvDB) SetSessionGoal(_ context.Context, a sqlc.SetSessionGoalParams) (sqlc.SessionGoal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.putGoal(sqlc.SessionGoal{SessionID: a.SessionID, Objective: a.Objective, Criteria: a.Criteria, Status: GoalActive, UpdatedBy: a.UpdatedBy}), nil
}

func (m *memConvDB) ClearSessionGoal(_ context.Context, a sqlc.ClearSessionGoalParams) (sqlc.SessionGoal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.goals[a.SessionID]
	if !ok {
		return sqlc.SessionGoal{}, pgx.ErrNoRows
	}
	g.Status, g.Evidence, g.Reason, g.UpdatedBy = GoalCleared, "", "", a.UpdatedBy
	return m.putGoal(g), nil
}

func (m *memConvDB) RecordSessionGoalOutcome(_ context.Context, a sqlc.RecordSessionGoalOutcomeParams) (sqlc.SessionGoal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.goals[a.SessionID]
	if !ok || g.Status != GoalActive || !g.UpdatedAt.Time.Equal(a.ExpectedUpdatedAt.Time) {
		return sqlc.SessionGoal{}, pgx.ErrNoRows
	}
	g.Status, g.Evidence, g.Reason, g.UpdatedBy = a.Status, a.Evidence, a.Reason, a.UpdatedBy
	return m.putGoal(g), nil
}

func goalBody(objective, criteria string) string {
	b, _ := json.Marshal(map[string]string{"objective": objective, "criteria": criteria})
	return string(b)
}

func (rig *convAPIRig) goalReq(t *testing.T, method, id, body string) (int, *SessionGoal) {
	t.Helper()
	rec := rig.do(t, method, convPath(ConversationGoalPath, rig.project, id), body)
	var out SessionGoalOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	return rec.Code, out.Body.Goal
}

// goalNotices are the goal_changed notices of the session, once a live run has
// stored what it holds: a goal notice of a live session goes through the run
// (IMM-3058), which writes on its own schedule.
func (rig *convAPIRig) goalNotices(t *testing.T, id string) []string {
	t.Helper()
	if r := rig.api.runner.activeSession(id); r != nil {
		waitUntil(t, "the run's events stored", func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return len(r.pending) == 0
		})
		prev := rig.goalNoticesNow(t, id)
		for i := 0; i < 20; i++ {
			time.Sleep(10 * time.Millisecond)
			cur := rig.goalNoticesNow(t, id)
			if len(cur) == len(prev) {
				return cur
			}
			prev = cur
		}
		return prev
	}
	return rig.goalNoticesNow(t, id)
}

func (rig *convAPIRig) goalNoticesNow(t *testing.T, id string) []string {
	t.Helper()
	var out []string
	for _, e := range rig.eventsAs(t, "", id) {
		if e.Kind != noticeEventKind {
			continue
		}
		b, _ := json.Marshal(e.Event)
		var body map[string]SessionNotice
		if json.Unmarshal(b, &body) == nil && body["notice"].Code == NoticeGoalChanged {
			out = append(out, body["notice"].Text)
		}
	}
	return out
}

// goalVersion is the updated_at of the session's goal as GET reports it, zero
// for none: the version an outcome names.
func (rig *convAPIRig) goalVersion(t *testing.T, id string) time.Time {
	t.Helper()
	if _, g := rig.goalReq(t, http.MethodGet, id, ""); g != nil {
		return g.UpdatedAt
	}
	return time.Time{}
}

func goalRig(t *testing.T) (*convAPIRig, Conversation) {
	t.Helper()
	rig := newConvAPIRig(t, nil)
	rig.nameTheCaller()
	c := rig.create(t, "hello")
	rig.waitTurns(t, c.ID, 1)
	return rig, c
}

// TestGoalNeedsTheRightToSendAPrompt: PUT and DELETE take AgentMessages: Create,
// GET takes AgentMessages: Read, and a refusal changes nothing.
func TestGoalNeedsTheRightToSendAPrompt(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "")); code != http.StatusOK {
		t.Fatalf("set = %d", code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgRead))
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if code, _ := rig.goalReq(t, m, c.ID, goalBody("other", "")); code != http.StatusForbidden {
			t.Errorf("%s without AgentMessages: Create = %d, want 403", m, code)
		}
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate))
	if code, _ := rig.goalReq(t, http.MethodGet, c.ID, ""); code != http.StatusForbidden {
		t.Errorf("GET without AgentMessages: Read = %d, want 403", code)
	}
	rig.authz.set(grantsIn(rig.project, convCreate, convRead, msgCreate, msgRead))
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g == nil || g.Objective != "ship" || g.Status != GoalActive {
		t.Fatalf("goal after refusals = %+v, want ship active", g)
	}
}

// TestGoalValidationLimits: the objective is 1 to 300 characters on one
// line, the criteria at most 4000, and the limits are inclusive.
func TestGoalValidationLimits(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	for name, body := range map[string]string{
		"empty objective":       goalBody("  ", ""),
		"objective too long":    goalBody(strings.Repeat("o", 301), ""),
		"objective newline":     goalBody("a\nb", ""),
		"criteria too long":     goalBody("ship", strings.Repeat("c", 4001)),
		"criteria NUL":          goalBody("ship", "a\x00b"),
		"criteria control char": goalBody("ship", "a\x07b"),
	} {
		if code, _ := rig.goalReq(t, http.MethodPut, c.ID, body); code != http.StatusUnprocessableEntity {
			t.Errorf("%s = %d, want 422", name, code)
		}
	}
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g != nil {
		t.Fatalf("a refused set stored %+v", g)
	}
	// Multibyte characters count as one: 300 of them are within the limit.
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody(strings.Repeat("é", 300), strings.Repeat("c", 4000)+"")); code != http.StatusOK {
		t.Fatalf("limits are inclusive: = %d, want 200", code)
	}
	if code, g := rig.goalReq(t, http.MethodPut, c.ID, goalBody("  ship  ", "line1\nline2\ttab")); code != http.StatusOK || g.Objective != "ship" || g.Criteria != "line1\nline2\ttab" {
		t.Fatalf("trim and newlines in criteria = %d %+v", code, g)
	}
}

// TestGoalSetEditResetsStatusAndClear: an edit after the agent recorded an
// outcome starts the goal over, a clear keeps the objective, and a repeat
// clear stores no second notice.
func TestGoalSetEditResetsStatusAndClear(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	if code, g := rig.goalReq(t, http.MethodGet, c.ID, ""); code != http.StatusOK || g != nil {
		t.Fatalf("goal before any = %d %+v, want 200 null", code, g)
	}
	if code, g := rig.goalReq(t, http.MethodDelete, c.ID, ""); code != http.StatusOK || g != nil {
		t.Fatalf("clear with none = %d %+v, want 200 null", code, g)
	}
	if code, g := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", "tests green")); code != http.StatusOK || g.Status != GoalActive || g.UpdatedBy != testSub {
		t.Fatalf("set = %d %+v", code, g)
	}
	cid := rig.storedRow(c.ID).ID
	if _, err := rig.api.RecordGoalOutcome(context.Background(), cid, rig.goalVersion(t, c.ID), GoalMet, "all green", "agent-1"); err != nil {
		t.Fatal(err)
	}
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalMet || g.Evidence != "all green" {
		t.Fatalf("after outcome = %+v", g)
	}
	if code, g := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship v2", "")); code != http.StatusOK || g.Status != GoalActive || g.Evidence != "" || g.Reason != "" || g.Criteria != "" || g.Objective != "ship v2" {
		t.Fatalf("edit = %d %+v, want active with nothing carried over", code, g)
	}
	if code, g := rig.goalReq(t, http.MethodDelete, c.ID, ""); code != http.StatusOK || g.Status != GoalCleared || g.Objective != "ship v2" {
		t.Fatalf("clear = %d %+v", code, g)
	}
	n := len(rig.goalNotices(t, c.ID))
	if code, g := rig.goalReq(t, http.MethodDelete, c.ID, ""); code != http.StatusOK || g.Status != GoalCleared {
		t.Fatalf("repeat clear = %d %+v", code, g)
	}
	if got := rig.goalNotices(t, c.ID); len(got) != n {
		t.Fatalf("a repeat clear stored a notice: %v", got)
	}
	// Setting again after a clear revives it.
	if _, g := rig.goalReq(t, http.MethodPut, c.ID, goalBody("again", "")); g.Status != GoalActive {
		t.Fatalf("set after clear = %+v", g)
	}
}

// TestGoalChangesStoreANoticeAndWakeTheStream: each change is a stored
// goal_changed notice, and the session's streams are woken by the time the
// route returns.
func TestGoalChangesStoreANoticeAndWakeTheStream(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	sub := rig.api.runner.broker.subscribe(c.ID)
	defer sub.close()
	for len(sub.C) > 0 {
		<-sub.C
	}
	if code, _ := rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship the thing", "")); code != http.StatusOK {
		t.Fatalf("set = %d", code)
	}
	select {
	case <-sub.C:
	default:
		t.Fatal("setting a goal did not wake the session's streams")
	}
	if code, _ := rig.goalReq(t, http.MethodDelete, c.ID, ""); code != http.StatusOK {
		t.Fatal("clear failed")
	}
	got := rig.goalNotices(t, c.ID)
	if len(got) != 2 || got[0] != goalTester+" set the goal: ship the thing" || got[1] != goalTester+" cleared the goal" {
		t.Fatalf("goal notices = %q, want set then cleared", got)
	}
}

// TestCreateWithAGoal: a goal given at create is validated like a PUT before
// anything is stored, is stored with the session, and is part of the
// idempotency digest.
func TestCreateWithAGoal(t *testing.T) {
	t.Parallel()
	rig := newConvAPIRig(t, nil)
	body := func(extra string) string {
		return `{"provider_id":"` + rig.provider + `","model":"claude-test","message":"hi",` + extra + `}`
	}
	path := convPath(ConversationsPath, rig.project, "")
	for _, goal := range []string{`"goal":{"objective":""}`, `"goal":{"objective":"` + strings.Repeat("o", 301) + `"}`, `"goal":{"objective":"ok","criteria":"` + strings.Repeat("c", 4001) + `"}`} {
		rig.db.mu.Lock()
		before := len(rig.db.convs)
		rig.db.mu.Unlock()
		rec := rig.do(t, http.MethodPost, path, body(goal))
		rig.db.mu.Lock()
		after := len(rig.db.convs)
		rig.db.mu.Unlock()
		if rec.Code != http.StatusUnprocessableEntity || after != before {
			t.Errorf("create with bad goal %.40s = %d, sessions %d -> %d, want 422 and none stored", goal, rec.Code, before, after)
		}
	}
	rec := rig.do(t, http.MethodPost, path, body(`"goal":{"objective":"  land it  ","criteria":"CI green"}`))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", rec.Code, rec.Body)
	}
	var out ConversationCreatedOutput
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	if code, g := rig.goalReq(t, http.MethodGet, out.Body.Conversation.ID, ""); code != http.StatusOK || g == nil || g.Objective != "land it" || g.Criteria != "CI green" || g.Status != GoalActive || g.UpdatedBy != testSub {
		t.Fatalf("goal after create = %d %+v", code, g)
	}
	// Without a goal there is none.
	rec = rig.do(t, http.MethodPost, path, body(`"title":"x"`))
	_ = json.Unmarshal(rec.Body.Bytes(), &out.Body)
	if _, g := rig.goalReq(t, http.MethodGet, out.Body.Conversation.ID, ""); g != nil {
		t.Fatalf("a create with no goal stored %+v", g)
	}
	// The digest tells two creates apart by their goal.
	mk := func(g *GoalInput) []byte {
		in := &CreateConversationInput{}
		in.Body.Message, in.Body.Goal = "m", g
		return createDigest("u", "claude-agent-sdk", in)
	}
	if string(mk(nil)) == string(mk(&GoalInput{Objective: "a"})) || string(mk(&GoalInput{Objective: "a"})) == string(mk(&GoalInput{Objective: "b"})) || string(mk(&GoalInput{Objective: "a"})) == string(mk(&GoalInput{Objective: "a", Criteria: "c"})) {
		t.Fatal("the create digest does not cover the goal")
	}
}

// TestRecordGoalOutcome: the harness's entry records met with evidence or
// blocked with a reason on an active goal only, notices it, and wakes the
// streams.
func TestRecordGoalOutcome(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	ctx := context.Background()
	id := rig.storedRow(c.ID).ID
	if _, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalMet, "x", "agent"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("outcome with no goal = %v, want ErrNoActiveGoal", err)
	}
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	for name, tc := range map[string]struct{ status, text, by string }{
		"active is not an outcome": {GoalActive, "x", "a"},
		"blank evidence":           {GoalMet, "  ", "a"},
		"over long":                {GoalMet, strings.Repeat("e", 4001), "a"},
		"NUL":                      {GoalBlocked, "a\x00", "a"},
		"no author":                {GoalBlocked, "stuck", ""},
	} {
		if _, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), tc.status, tc.text, tc.by); err == nil || errors.Is(err, ErrNoActiveGoal) {
			t.Errorf("%s: err = %v, want a validation error", name, err)
		}
	}
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalActive {
		t.Fatalf("a refused outcome changed the goal: %+v", g)
	}
	sub := rig.api.runner.broker.subscribe(c.ID)
	defer sub.close()
	for len(sub.C) > 0 {
		<-sub.C
	}
	g, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalBlocked, "  need creds ", "agent-7")
	if err != nil || g.Status != GoalBlocked || g.Reason != "need creds" || g.Evidence != "" || g.UpdatedBy != "agent-7" {
		t.Fatalf("blocked = %+v, %v", g, err)
	}
	select {
	case <-sub.C:
	default:
		t.Fatal("recording an outcome did not wake the streams")
	}
	if got := rig.goalNotices(t, c.ID); got[len(got)-1] != "The agent reported the goal blocked: need creds" {
		t.Fatalf("notices = %q", got)
	}
	// A recorded outcome is not overwritten, and a cleared goal is not revived.
	if _, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalMet, "later", "agent"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("outcome on a blocked goal = %v", err)
	}
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	rig.goalReq(t, http.MethodDelete, c.ID, "")
	if _, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalMet, "late", "agent"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("outcome on a cleared goal = %v", err)
	}
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("ship", ""))
	if g, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalMet, strings.Repeat("e", 4000), "agent"); err != nil || g.Status != GoalMet {
		t.Fatalf("4000 characters of evidence = %+v, %v", g, err)
	}
	if got := rig.goalNotices(t, c.ID); len(got[len(got)-1]) > 220 {
		t.Fatalf("the notice carries the whole evidence: %d characters", len(got[len(got)-1]))
	}
}

// TestGoalIsTheOwnersToChange: a participant who did not start the session
// reads the goal but neither sets nor clears it, a non-participant reads
// nothing and changes nothing, and a Project Manager may change it.
func TestGoalIsTheOwnersToChange(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	id := rig.started(t)
	rig.invite(t, alice, id, bob)
	rig.post(t, bob, ConversationParticipantJoinPath, id)
	path := rig.partPath(ConversationGoalPath, id)
	if rec := rig.as(t, alice, http.MethodPut, path, goalBody("ship", "")); rec.Code != http.StatusOK {
		t.Fatalf("starter set = %d: %s", rec.Code, rec.Body)
	}
	for _, m := range []string{http.MethodPut, http.MethodDelete} {
		if rec := rig.as(t, bob, m, path, goalBody("bob's", "")); rec.Code != http.StatusForbidden {
			t.Errorf("participant %s = %d, want 403", m, rec.Code)
		}
		if rec := rig.as(t, carol, m, path, goalBody("carol's", "")); rec.Code != http.StatusForbidden {
			t.Errorf("non-participant %s = %d, want 403", m, rec.Code)
		}
	}
	if rec := rig.as(t, bob, http.MethodGet, path, ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"objective":"ship"`) {
		t.Errorf("participant GET = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.as(t, carol, http.MethodGet, path, ""); rec.Code != http.StatusForbidden {
		t.Errorf("non-participant GET = %d, want 403", rec.Code)
	}
	if _, g := rig.goalReq(t, http.MethodGet, id, ""); g.Objective != "ship" || g.Status != GoalActive {
		t.Fatalf("a refused change altered the goal: %+v", g)
	}
	if rec := rig.as(t, pam, http.MethodPut, path, goalBody("manager's", "")); rec.Code != http.StatusOK {
		t.Errorf("manager PUT = %d: %s", rec.Code, rec.Body)
	}
	if rec := rig.as(t, pam, http.MethodDelete, path, ""); rec.Code != http.StatusOK {
		t.Errorf("manager DELETE = %d: %s", rec.Code, rec.Body)
	}
}

// TestGoalTokensChangeOnlyTheirOwnSessions: a project token sets a goal on a
// session it started and is refused on a person's, and a person's session
// stays closed to it whatever its scope.
func TestGoalTokensChangeOnlyTheirOwnSessions(t *testing.T) {
	t.Parallel()
	rig := newPartRig(t)
	secret := rig.mint(t, rig.project, "bot")
	own := rig.tokenCreate(t, "Bearer "+secret, "x")
	mine := rig.started(t)
	put := func(id string) int {
		return rig.doBearer(t, "Bearer "+secret, false, http.MethodPut, rig.partPath(ConversationGoalPath, id), goalBody("bot goal", "")).Code
	}
	if code := put(own.ID); code != http.StatusOK {
		t.Errorf("token PUT on its own session = %d, want 200", code)
	}
	if code := put(mine); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Errorf("token PUT on a person's session = %d, want 403 or 404", code)
	}
	if _, g := rig.goalReq(t, http.MethodGet, mine, ""); g != nil {
		t.Fatalf("a token set a goal on a person's session: %+v", g)
	}
}

// TestRecordGoalOutcomeRefusesAStaleGoal: an outcome for the goal as it was
// before the owner edited it does not land on the edited one.
func TestRecordGoalOutcomeRefusesAStaleGoal(t *testing.T) {
	t.Parallel()
	rig, c := goalRig(t)
	ctx := context.Background()
	id := rig.storedRow(c.ID).ID
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("first", ""))
	old := rig.goalVersion(t, c.ID)
	time.Sleep(2 * time.Millisecond)
	rig.goalReq(t, http.MethodPut, c.ID, goalBody("second", ""))
	if _, err := rig.api.RecordGoalOutcome(ctx, id, old, GoalMet, "done the first", "agent"); !errors.Is(err, ErrNoActiveGoal) {
		t.Fatalf("outcome for the old goal = %v, want ErrNoActiveGoal", err)
	}
	if _, g := rig.goalReq(t, http.MethodGet, c.ID, ""); g.Status != GoalActive || g.Objective != "second" || g.Evidence != "" {
		t.Fatalf("a stale outcome landed: %+v", g)
	}
	if g, err := rig.api.RecordGoalOutcome(ctx, id, rig.goalVersion(t, c.ID), GoalMet, "done the second", "agent"); err != nil || g.Status != GoalMet {
		t.Fatalf("outcome for the current goal = %+v, %v", g, err)
	}
}
