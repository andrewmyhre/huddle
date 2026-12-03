// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

package state

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// clock is a fake clock that only moves when asked.
type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

var t0 = time.Date(2026, 11, 11, 12, 0, 0, 0, time.UTC)

func newTree(t *testing.T) (*Tree, *clock) {
	t.Helper()
	c := &clock{t: t0}
	tr := New(Options{})
	tr.Hello(&harnessv1.Hello{
		HarnessId: "h1", HarnessKind: "test", HarnessVersion: "1",
		Capabilities: &harnessv1.Capabilities{SubagentState: true, AgentModel: true},
	}, c.now())
	return tr, c
}

// at stamps an event n seconds after t0.
func at(n int) *timestamppb.Timestamp { return timestamppb.New(t0.Add(time.Duration(n) * time.Second)) }

// base is an event with its slot filled in and no kind yet. Kind is set
// directly by each builder below, since the oneof interface type is not
// exported but the concrete wrappers are.
func base(id string, seq uint64) *harnessv1.AgentEvent {
	return &harnessv1.AgentEvent{AgentId: id, Seq: seq, At: at(int(seq))}
}

func start(id string, seq uint64, parent, tool string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: &harnessv1.AgentStarted{
		ParentAgentId: parent, ParentToolCallId: tool, Name: "n", Model: "m", Provider: "p",
	}}
	return e
}

func set(id string, seq uint64, s harnessv1.AgentState) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: s}}
	return e
}

// setAct is a StateChanged that also carries the working-state activity.
func setAct(id string, seq uint64, s harnessv1.AgentState, act harnessv1.Activity) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: s, Activity: act}}
	return e
}

func toolStart(id string, seq uint64, tool string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_ToolStarted{ToolStarted: &harnessv1.ToolStarted{ToolCallId: tool, Name: "Bash", InputSummary: "ls"}}
	return e
}

func toolEnd(id string, seq uint64, tool string, st harnessv1.ToolStatus) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: &harnessv1.ToolFinished{ToolCallId: tool, Status: st}}
	return e
}

func finish(id string, seq uint64, st harnessv1.AgentState, msg string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: st, Error: msg}}
	return e
}

func turnStart(id string, seq uint64, turn, prompt string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: &harnessv1.TurnStarted{TurnId: turn, PromptId: prompt}}
	return e
}

func turnDone(id string, seq uint64, turn string, ok bool, msg string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{TurnId: turn, Success: ok, Error: msg}}
	return e
}

func message(id string, seq uint64, s string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_Message{Message: &harnessv1.Message{Text: s}}
	return e
}

func hook(id string, seq uint64, name string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_Hook{Hook: &harnessv1.Hook{Name: name, PayloadJson: `{"k":1}`}}
	return e
}

// progress is a Progress event with a running summary and the last tool it ran.
func progress(id string, seq uint64, summary, lastTool string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_Progress{Progress: &harnessv1.Progress{Summary: summary, LastTool: lastTool}}
	return e
}

// thought is a Thought event: the model's reasoning text (IMM-2013).
func thought(id string, seq uint64, text string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_Thought{Thought: &harnessv1.Thought{Text: text}}
	return e
}

func permRequest(id string, seq uint64, reqID, toolCall, tool, input string) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: wirePermission(reqID, toolCall, tool, input)}
	return e
}

func wirePermission(reqID, toolCall, tool, input string) *harnessv1.PermissionRequested {
	return &harnessv1.PermissionRequested{
		RequestId: reqID, ToolCallId: toolCall, ToolName: tool, InputJson: input,
	}
}

func permResolved(id string, seq uint64, reqID string, outcome harnessv1.PermissionOutcome) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_PermissionResolved{PermissionResolved: &harnessv1.PermissionResolved{
		RequestId: reqID, Outcome: outcome,
	}}
	return e
}

func mustApply(t *testing.T, tr *Tree, c *clock, evs ...*harnessv1.AgentEvent) {
	t.Helper()
	for _, e := range evs {
		if err := tr.Apply(e, c.now()); err != nil {
			t.Fatalf("Apply(%s seq %d): %v", e.GetAgentId(), e.GetSeq(), err)
		}
	}
}

// state returns the displayed state of id, failing when it is not shown.
func state(t *testing.T, v View, id string) harnessv1.AgentState {
	t.Helper()
	n := v.Agent(id)
	if n == nil {
		t.Fatalf("agent %q not in view", id)
	}
	return n.State
}

func wantState(t *testing.T, v View, id string, want harnessv1.AgentState) {
	t.Helper()
	if got := state(t, v, id); got != want {
		t.Fatalf("agent %q state = %v, want %v", id, got, want)
	}
}

const (
	starting = harnessv1.AgentState_STARTING
	working  = harnessv1.AgentState_WORKING
	idle     = harnessv1.AgentState_IDLE
	awaiting = harnessv1.AgentState_AWAITING_PERMISSION
	stopped  = harnessv1.AgentState_STOPPED
	failed   = harnessv1.AgentState_FAILED
	lost     = harnessv1.AgentState_LOST
	ok       = harnessv1.ToolStatus_SUCCEEDED
)

// Rule 1: in order, duplicates dropped, gaps buffered and drained.
func TestRule1Ordering(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	// seq 3 and 4 arrive before 2: buffered, Gap true, not applied.
	mustApply(t, tr, c, set("a", 3, idle), set("a", 4, working))
	v := tr.View(c.now())
	if !v.Gap {
		t.Fatal("Gap = false with seq 2 missing")
	}
	wantState(t, v, "a", starting)
	if n := v.Agent("a"); n.LastSeq != 1 {
		t.Fatalf("LastSeq = %d, want 1", n.LastSeq)
	}
	// seq 2 fills the gap: 2, 3, 4 apply in order, so 4 (WORKING) wins.
	mustApply(t, tr, c, set("a", 2, awaiting))
	v = tr.View(c.now())
	if v.Gap {
		t.Fatal("Gap = true after the gap filled")
	}
	wantState(t, v, "a", working)
	if n := v.Agent("a"); n.LastSeq != 4 {
		t.Fatalf("LastSeq = %d, want 4", n.LastSeq)
	}
	// Duplicates, applied or buffered, are dropped without error.
	mustApply(t, tr, c, set("a", 3, idle), set("a", 1, idle))
	wantState(t, tr.View(c.now()), "a", working)
	mustApply(t, tr, c, set("a", 6, idle), set("a", 6, awaiting), set("a", 5, working),
		set("a", 6, working)) // the last one repeats exactly the applied seq
	v = tr.View(c.now())
	wantState(t, v, "a", idle)
	if v.Gap {
		t.Fatal("Gap = true after duplicates: a duplicate was buffered")
	}
}

// Rule 1 corollary: an ignorable or invalid event consumes its seq.
func TestRule1BadEventsConsumeTheirSeq(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	cases := []struct {
		name string
		ev   *harnessv1.AgentEvent
		want error
	}{
		{"unknown tool", toolEnd("a", 2, "nope", ok), nil},
		{"no kind", base("a", 3), ErrInvalidEvent},
		{"state LOST", set("a", 4, lost), ErrInvalidEvent},
		{"state STOPPED", set("a", 5, stopped), ErrInvalidEvent},
		{"state unspecified", set("a", 6, harnessv1.AgentState_AGENT_STATE_UNSPECIFIED), ErrInvalidEvent},
		{"tool running", toolEnd("a", 7, "x", harnessv1.ToolStatus_RUNNING), ErrInvalidEvent},
		{"empty tool id", toolStart("a", 8, ""), ErrInvalidEvent},
		{"finished IDLE", finish("a", 9, idle, ""), ErrInvalidEvent},
		{"start at seq 10", start("a", 10, "", ""), ErrInvalidEvent},
		{"empty message", message("a", 11, ""), nil},
	}
	for _, tc := range cases {
		if err := tr.Apply(tc.ev, c.now()); !errors.Is(err, tc.want) {
			t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.want)
		}
	}
	mustApply(t, tr, c, set("a", 12, idle))
	v := tr.View(c.now())
	if v.Gap {
		t.Fatal("Gap = true: a bad event wedged the stream")
	}
	wantState(t, v, "a", idle)
	if n := v.Agent("a"); n.LastSeq != 12 {
		t.Fatalf("LastSeq = %d, want 12", n.LastSeq)
	}
	// seq 1 that is not AgentStarted is invalid and the agent never shows.
	if err := tr.Apply(set("b", 1, working), c.now()); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("seq 1 StateChanged: err = %v", err)
	}
	mustApply(t, tr, c, set("b", 2, working))
	if v := tr.View(c.now()); v.Agent("b") != nil || v.Gap {
		t.Fatalf("agent b shown or Gap set: %+v", v)
	}
}

// PromptConsumed (IMM-2209) is observation only: it consumes its seq,
// leaves the agent as it was, and is invalid content with no prompt id.
func TestPromptConsumedObservationOnly(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, working))
	before := tr.View(c.now()).Agent("a").UpdatedAt
	c.advance(time.Minute)
	consumed := func(seq uint64, id string) *harnessv1.AgentEvent {
		e := base("a", seq)
		e.Kind = &harnessv1.AgentEvent_PromptConsumed{PromptConsumed: &harnessv1.PromptConsumed{PromptId: id}}
		return e
	}
	if err := tr.Apply(consumed(3, "p1"), c.now()); err != nil {
		t.Fatalf("PromptConsumed: err = %v", err)
	}
	if err := tr.Apply(consumed(4, ""), c.now()); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("PromptConsumed with no prompt id: err = %v, want ErrInvalidEvent", err)
	}
	v := tr.View(c.now())
	wantState(t, v, "a", working)
	if n := v.Agent("a"); n.LastSeq != 4 || v.Gap || !n.UpdatedAt.Equal(before) {
		t.Fatalf("LastSeq = %d, Gap = %v, UpdatedAt = %v; want 4, no gap and %v (stored nothing)", n.LastSeq, v.Gap, n.UpdatedAt, before)
	}
}

// Malformed events have no slot: error, nothing recorded.
func TestMalformedEvents(t *testing.T) {
	tr, c := newTree(t)
	for _, e := range []*harnessv1.AgentEvent{nil, start("", 1, "", ""), start("a", 0, "", "")} {
		if err := tr.Apply(e, c.now()); !errors.Is(err, ErrMalformed) {
			t.Fatalf("err = %v, want ErrMalformed", err)
		}
	}
	if v := tr.View(c.now()); len(v.Roots) != 0 || v.Gap {
		t.Fatalf("malformed events changed the tree: %+v", v)
	}
}

// Rule 2: a child whose parent is unknown is held, with its later events.
func TestRule2UnknownParentHeld(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("child", 1, "root", "call-1"), toolStart("child", 2, "t1"))
	v := tr.View(c.now())
	if v.Agent("child") != nil {
		t.Fatal("held child is shown")
	}
	if !v.Gap {
		t.Fatal("Gap = false while a child is held")
	}
	mustApply(t, tr, c, start("root", 1, "", ""))
	v = tr.View(c.now())
	if v.Gap {
		t.Fatal("Gap = true after the parent arrived")
	}
	if len(v.Roots) != 1 || v.Roots[0].ID != "root" || len(v.Roots[0].Children) != 1 {
		t.Fatalf("tree shape wrong: %+v", v.Roots)
	}
	ch := v.Roots[0].Children[0]
	if ch.ID != "child" || ch.ParentToolCallID != "call-1" || ch.LastSeq != 2 || len(ch.Tools) != 1 {
		t.Fatalf("child = %+v", ch)
	}
	wantState(t, v, "child", working)
}

// Rule 2 via snapshot: a snapshot that provides the parent releases the child.
func TestRule2ParentFromSnapshot(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("child", 1, "root", ""))
	err := tr.ApplySnapshot(&harnessv1.Snapshot{TakenAt: at(0), Agents: []*harnessv1.AgentNode{
		{AgentId: "root", State: idle, LastSeq: 4},
	}}, c.now())
	if err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if v.Gap || v.Agent("child") == nil || v.Agent("root").Children[0].ID != "child" {
		t.Fatalf("child not attached under snapshot parent: %+v", v.Roots)
	}
	wantState(t, v, "child", starting)
}

// Rule 3: tools in flight.
func TestRule3Tools(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), toolStart("a", 2, "t1"), toolStart("a", 3, "t2"),
		toolStart("a", 4, "t1")) // a repeated id is ignored
	n := tr.View(c.now()).Agent("a")
	if len(n.Tools) != 2 || n.Tools[0].ID != "t1" || n.Tools[1].ID != "t2" {
		t.Fatalf("tools = %+v", n.Tools)
	}
	if n.Tools[0].Status != harnessv1.ToolStatus_RUNNING || n.Tools[0].Name != "Bash" || n.Tools[0].InputSummary != "ls" || n.Tools[0].Lost {
		t.Fatalf("tool = %+v", n.Tools[0])
	}
	mustApply(t, tr, c, toolEnd("a", 5, "t1", harnessv1.ToolStatus_DENIED), toolEnd("a", 6, "zz", ok))
	n = tr.View(c.now()).Agent("a")
	if len(n.Tools) != 1 || n.Tools[0].ID != "t2" {
		t.Fatalf("tools after finish = %+v", n.Tools)
	}
	mustApply(t, tr, c, toolEnd("a", 7, "t2", harnessv1.ToolStatus_ERRORED))
	if n := tr.View(c.now()).Agent("a"); len(n.Tools) != 0 || n.LastSeq != 7 {
		t.Fatalf("after all finished: %+v", n)
	}
}

// Rule 4: states are independent per agent.
func TestRule4IndependentStates(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("p", 1, "", ""), start("c", 1, "p", "call"),
		set("p", 2, idle), set("c", 2, working))
	v := tr.View(c.now())
	wantState(t, v, "p", idle)
	wantState(t, v, "c", working)
	// Parent finishing leaves the child alone.
	mustApply(t, tr, c, finish("p", 3, stopped, ""))
	v = tr.View(c.now())
	wantState(t, v, "p", stopped)
	wantState(t, v, "c", working)
}

// Scenario: a sub-agent finishes while its parent keeps working.
func TestSubAgentFinishesParentKeepsWorking(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("p", 1, "", ""), set("p", 2, working), toolStart("p", 3, "agent-call"),
		start("c", 1, "p", "agent-call"), set("c", 2, working), finish("c", 3, failed, "boom"))
	v := tr.View(c.now())
	wantState(t, v, "c", failed)
	if n := v.Agent("c"); !n.Terminal || n.Error != "boom" {
		t.Fatalf("child = %+v", n)
	}
	wantState(t, v, "p", working)
	// Events after the terminal event are ignored; the child stays FAILED.
	mustApply(t, tr, c, set("c", 4, working), toolStart("c", 5, "x"))
	if n := tr.View(c.now()).Agent("c"); n.State != failed || len(n.Tools) != 0 {
		t.Fatalf("terminal child changed: %+v", n)
	}
}

// Rule 5: tools imply WORKING; turns and messages never set state.
func TestRule5WorkingMeansWorking(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	wantState(t, tr.View(c.now()), "a", starting)
	mustApply(t, tr, c, toolStart("a", 2, "t"))
	v := tr.View(c.now())
	wantState(t, v, "a", working)
	if v.Agent("a").StoredState != starting {
		t.Fatal("ToolStarted overwrote the stored state")
	}
	mustApply(t, tr, c, toolEnd("a", 3, "t", ok))
	wantState(t, tr.View(c.now()), "a", starting)
	// Turns and messages record facts but never set state.
	mustApply(t, tr, c, set("a", 4, working), turnStart("a", 5, "turn-1", "prompt-1"), message("a", 6, "hi"))
	n := tr.View(c.now()).Agent("a")
	if n.State != working || !n.TurnOpen || n.TurnID != "turn-1" || n.TurnPromptID != "prompt-1" || n.LastMessage != "hi" {
		t.Fatalf("during turn: %+v", n)
	}
	mustApply(t, tr, c, turnDone("a", 7, "turn-1", false, "oops"))
	n = tr.View(c.now()).Agent("a")
	if n.State != working {
		t.Fatalf("TurnCompleted set state to %v; IDLE must never be inferred", n.State)
	}
	if n.TurnOpen || n.TurnID != "" || n.LastTurnSuccess || n.LastTurnError != "oops" {
		t.Fatalf("after turn: %+v", n)
	}
	// A stated IDLE with a tool in flight reads WORKING; AWAITING_PERMISSION
	// with a tool in flight stays AWAITING_PERMISSION.
	mustApply(t, tr, c, set("a", 8, idle), toolStart("a", 9, "t2"))
	wantState(t, tr.View(c.now()), "a", working)
	mustApply(t, tr, c, set("a", 10, awaiting))
	wantState(t, tr.View(c.now()), "a", awaiting)
	// AgentFinished clears tools and the open turn.
	mustApply(t, tr, c, turnStart("a", 11, "turn-2", ""), finish("a", 12, stopped, ""))
	if n := tr.View(c.now()).Agent("a"); n.State != stopped || len(n.Tools) != 0 || n.TurnOpen {
		t.Fatalf("after finish: %+v", n)
	}
}

// Rule 5: Activity is reported only while WORKING: TOOL under an in-flight
// tool, else the last StateChanged.activity, else UNSPECIFIED.
func TestActivityWhileWorking(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	if n := tr.View(c.now()).Agent("a"); n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("STARTING activity = %v, want UNSPECIFIED", n.Activity)
	}

	// A stated WORKING reports the last StateChanged.activity; each value
	// passes through.
	seq := 2
	for _, act := range []harnessv1.Activity{
		harnessv1.Activity_ACTIVITY_MODEL_CALL,
		harnessv1.Activity_ACTIVITY_RETRYING,
		harnessv1.Activity_ACTIVITY_COMPACTING,
	} {
		mustApply(t, tr, c, setAct("a", uint64(seq), working, act))
		seq++
		if n := tr.View(c.now()).Agent("a"); n.State != working || n.Activity != act {
			t.Fatalf("WORKING activity = %v, want %v (state %v)", n.Activity, act, n.State)
		}
	}

	// A tool in flight reports TOOL, overriding the last stated activity.
	mustApply(t, tr, c, toolStart("a", uint64(seq), "t"))
	seq++
	if n := tr.View(c.now()).Agent("a"); n.State != working || n.Activity != harnessv1.Activity_ACTIVITY_TOOL {
		t.Fatalf("tools in flight: state=%v activity=%v, want WORKING/TOOL", n.State, n.Activity)
	}

	// The tool finishing returns to the last stated activity.
	mustApply(t, tr, c, toolEnd("a", uint64(seq), "t", ok))
	seq++
	if n := tr.View(c.now()).Agent("a"); n.Activity != harnessv1.Activity_ACTIVITY_COMPACTING {
		t.Fatalf("after tool: activity = %v, want last stated COMPACTING", n.Activity)
	}

	// A non-WORKING StateChanged clears the reported activity even if the
	// event also carries one.
	mustApply(t, tr, c, setAct("a", uint64(seq), idle, harnessv1.Activity_ACTIVITY_MODEL_CALL))
	seq++
	if n := tr.View(c.now()).Agent("a"); n.State != idle || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("IDLE: state=%v activity=%v, want IDLE/UNSPECIFIED", n.State, n.Activity)
	}

	// A stated activity on AWAITING_PERMISSION is stored but not reported,
	// even with a tool in flight.
	mustApply(t, tr, c, setAct("a", uint64(seq), awaiting, harnessv1.Activity_ACTIVITY_MODEL_CALL))
	seq++
	mustApply(t, tr, c, toolStart("a", uint64(seq), "t2"))
	if n := tr.View(c.now()).Agent("a"); n.State != awaiting || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("AWAITING_PERMISSION + tool: state=%v activity=%v, want AWAITING_PERMISSION/UNSPECIFIED", n.State, n.Activity)
	}
}

// AgentStarted carries session_id (opaque to Huddle) and background.
func TestAgentStartedSessionAndBackground(t *testing.T) {
	tr, c := newTree(t)
	e := start("a", 1, "", "")
	s := e.Kind.(*harnessv1.AgentEvent_AgentStarted).AgentStarted
	s.SessionId = "sess-1"
	s.Background = true
	mustApply(t, tr, c, e)
	if n := tr.View(c.now()).Agent("a"); n.SessionID != "sess-1" || !n.Background {
		t.Fatalf("session/background = %q/%v, want sess-1/true", n.SessionID, n.Background)
	}
	// Defaults are empty/false.
	mustApply(t, tr, c, start("b", 1, "", ""))
	if n := tr.View(c.now()).Agent("b"); n.SessionID != "" || n.Background {
		t.Fatalf("defaults = %q/%v, want empty/false", n.SessionID, n.Background)
	}
}

// Rule 7: a snapshot carries session_id, background, and activity onto the
// agent it replaces.
func TestSnapshotCarriesSessionBackgroundActivity(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{
		TakenAt: at(5),
		Agents: []*harnessv1.AgentNode{{
			AgentId: "a", State: working, LastSeq: 2,
			SessionId: "sess-2", Background: true, Activity: harnessv1.Activity_ACTIVITY_MODEL_CALL,
		}},
	}, c.now()); err != nil {
		t.Fatal(err)
	}
	if n := tr.View(c.now()).Agent("a"); n.SessionID != "sess-2" || !n.Background || n.Activity != harnessv1.Activity_ACTIVITY_MODEL_CALL {
		t.Fatalf("snapshot node = %+v", n)
	}
}

// A non-WORKING StateChanged clears the stored activity, so a carried value
// cannot resurface later.
func TestActivityClearedByNonWorkingStateChanged(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""),
		setAct("a", 2, working, harnessv1.Activity_ACTIVITY_RETRYING),
		setAct("a", 3, idle, harnessv1.Activity_ACTIVITY_COMPACTING))
	if got := tr.agents["a"].activity; got != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("stored activity after IDLE = %v, want UNSPECIFIED", got)
	}
	// WORKING without an activity reports UNSPECIFIED, not the old value.
	mustApply(t, tr, c, set("a", 4, working))
	if n := tr.View(c.now()).Agent("a"); n.State != working || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("WORKING without activity: state=%v activity=%v", n.State, n.Activity)
	}
}

// Rule 6: a lost agent shows UNSPECIFIED, with or without a tool in flight,
// and the stored activity returns once the harness is live again.
func TestActivityWhileLost(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), setAct("a", 2, working, harnessv1.Activity_ACTIVITY_MODEL_CALL),
		start("b", 1, "", ""), set("b", 2, idle), toolStart("b", 3, "t"))
	past := c.now().Add(DefaultLivenessTimeout + time.Nanosecond)
	v := tr.View(past)
	for _, id := range []string{"a", "b"} {
		if n := v.Agent(id); n.State != lost || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
			t.Fatalf("lost %s: state=%v activity=%v, want LOST/UNSPECIFIED", id, n.State, n.Activity)
		}
	}
	v = tr.View(c.now())
	if a, b := v.Agent("a"), v.Agent("b"); a.Activity != harnessv1.Activity_ACTIVITY_MODEL_CALL || b.Activity != harnessv1.Activity_ACTIVITY_TOOL {
		t.Fatalf("live again: a=%v b=%v, want MODEL_CALL/TOOL", a.Activity, b.Activity)
	}
}

// Rule 7: a snapshot node's activity is reported under the same rules as a
// StateChanged: TOOL with tools in flight, nothing when not WORKING.
func TestSnapshotActivityRules(t *testing.T) {
	tr, c := newTree(t)
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{
		TakenAt: at(5),
		Agents: []*harnessv1.AgentNode{
			{AgentId: "w", State: working, LastSeq: 2, Activity: harnessv1.Activity_ACTIVITY_MODEL_CALL,
				ToolsInFlight: []*harnessv1.ToolCall{{ToolCallId: "t", Name: "Bash"}}},
			{AgentId: "i", State: idle, LastSeq: 2, Activity: harnessv1.Activity_ACTIVITY_MODEL_CALL},
		},
	}, c.now()); err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if n := v.Agent("w"); n.State != working || n.Activity != harnessv1.Activity_ACTIVITY_TOOL {
		t.Fatalf("w: state=%v activity=%v, want WORKING/TOOL", n.State, n.Activity)
	}
	if n := v.Agent("i"); n.State != idle || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("i: state=%v activity=%v, want IDLE/UNSPECIFIED", n.State, n.Activity)
	}
}

// Raw hooks: a Hook carrying every typed envelope field still stores nothing.
func TestHookEnvelopeNotStored(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), setAct("a", 2, working, harnessv1.Activity_ACTIVITY_MODEL_CALL))
	before := *tr.agents["a"]
	beforeView := tr.View(c.now()).Agent("a")
	c.advance(time.Second)
	e := base("a", 3)
	e.Kind = &harnessv1.AgentEvent_Hook{Hook: &harnessv1.Hook{
		Name: "PostToolUseFailure", PayloadJson: "{}",
		Category: harnessv1.HookCategory_HOOK_CATEGORY_ERROR, Source: harnessv1.HookSource_HOOK_SOURCE_HOOK,
		TurnId: "turn-9", ToolCallId: "tc-9", ToolName: "Bash", SdkAgentId: "sdk-9", Error: "boom",
	}}
	mustApply(t, tr, c, e)
	after := tr.agents["a"]
	n := tr.View(c.now()).Agent("a")
	if after.err != "" || after.turnID != before.turnID || len(after.tools) != 0 || after.activity != before.activity ||
		after.sessionID != "" || n.Error != "" || n.TurnID != "" || len(n.Tools) != 0 ||
		n.Activity != harnessv1.Activity_ACTIVITY_MODEL_CALL || !n.UpdatedAt.Equal(beforeView.UpdatedAt) || n.LastSeq != 3 {
		t.Fatalf("Hook envelope was stored: %+v", n)
	}
}

// Scenario: a turn that starts with no prompt id.
func TestTurnWithNoPromptID(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), turnStart("a", 2, "bg-turn", ""))
	n := tr.View(c.now()).Agent("a")
	if !n.TurnOpen || n.TurnID != "bg-turn" || n.TurnPromptID != "" {
		t.Fatalf("turn = %+v", n)
	}
	mustApply(t, tr, c, turnDone("a", 3, "bg-turn", true, ""))
	if n := tr.View(c.now()).Agent("a"); n.TurnOpen || !n.LastTurnSuccess || n.State != starting {
		t.Fatalf("after turn = %+v", n)
	}
}

// Scenario (IMM-2205): the Claude harness fails a prompt in a turn of its
// own while a turn the CLI runs on its own is open. The failed turn's
// completion leaves the outer turn open; the outer one's completion closes it.
func TestNestedFailedTurnKeepsOuterTurnOpen(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), turnStart("a", 2, "turn-1", ""), turnStart("a", 3, "turn-2", "p1"),
		turnDone("a", 4, "turn-2", false, "no echo"))
	if n := tr.View(c.now()).Agent("a"); !n.TurnOpen || n.TurnID != "turn-1" || n.TurnPromptID != "" || n.LastTurnSuccess || n.LastTurnError != "no echo" {
		t.Fatalf("after the inner turn = %+v", n)
	}
	mustApply(t, tr, c, turnDone("a", 5, "turn-1", true, ""))
	if n := tr.View(c.now()).Agent("a"); n.TurnOpen || n.TurnID != "" || !n.LastTurnSuccess {
		t.Fatalf("after the outer turn = %+v", n)
	}
	// The outer turn ending first leaves the inner one open.
	mustApply(t, tr, c, turnStart("a", 6, "turn-3", ""), turnStart("a", 7, "turn-4", "p2"), turnDone("a", 8, "turn-3", true, ""))
	if n := tr.View(c.now()).Agent("a"); !n.TurnOpen || n.TurnID != "turn-4" || n.TurnPromptID != "p2" {
		t.Fatalf("after the outer turn ended first = %+v", n)
	}
	mustApply(t, tr, c, turnDone("a", 9, "turn-4", true, ""))
	if n := tr.View(c.now()).Agent("a"); n.TurnOpen {
		t.Fatalf("after both = %+v", n)
	}
}

// A snapshot taken while a failed prompt's turn is nested in a turn of the
// CLI's own keeps the outer turn, so the inner one's completion reopens it.
func TestSnapshotKeepsNestedOuterTurn(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), turnStart("a", 2, "turn-1", ""), turnStart("a", 3, "turn-2", "p1"))
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{TakenAt: at(5), Agents: []*harnessv1.AgentNode{{AgentId: "a", State: working, LastSeq: 3}}}, c.now()); err != nil {
		t.Fatal(err)
	}
	mustApply(t, tr, c, turnDone("a", 4, "turn-2", false, "no echo"))
	if n := tr.View(c.now()).Agent("a"); !n.TurnOpen || n.TurnID != "turn-1" {
		t.Fatalf("after the inner turn = %+v", n)
	}
}

// A prompt's turn whose TurnCompleted was lost is not brought back as an
// outer turn when the next turn completes (IMM-2205): only a prompt's turn
// inside an unprompted one nests.
func TestLostCompletionIsNotResurrected(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), turnStart("a", 2, "turn-1", "p1"), turnStart("a", 3, "turn-2", "p2"),
		turnDone("a", 4, "turn-2", true, ""))
	if n := tr.View(c.now()).Agent("a"); n.TurnOpen || n.TurnID != "" {
		t.Fatalf("after turn-2 = %+v", n)
	}
	// Two unprompted turns do not nest either.
	mustApply(t, tr, c, turnStart("a", 5, "turn-3", ""), turnStart("a", 6, "turn-4", ""), turnDone("a", 7, "turn-4", true, ""))
	if n := tr.View(c.now()).Agent("a"); n.TurnOpen {
		t.Fatalf("after turn-4 = %+v", n)
	}
	// A start over a nested pair (the inner completion lost) replaces both.
	mustApply(t, tr, c, turnStart("a", 8, "turn-5", ""), turnStart("a", 9, "turn-6", "p3"), turnStart("a", 10, "turn-7", "p4"),
		turnDone("a", 11, "turn-7", true, ""))
	if n := tr.View(c.now()).Agent("a"); n.TurnOpen {
		t.Fatalf("after turn-7 = %+v", n)
	}
}

// Rule 6: liveness, including exactly at the timeout, with the default 10s.
func TestRule6Liveness(t *testing.T) {
	if DefaultLivenessTimeout != 10*time.Second {
		t.Fatalf("DefaultLivenessTimeout = %v, want 10s", DefaultLivenessTimeout)
	}
	if v := New(Options{}).View(t0.Add(time.Hour)); v.Lost {
		t.Fatal("a tree that never heard anything reads Lost")
	}
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), start("done", 1, "", ""), finish("done", 2, stopped, ""))
	c.advance(DefaultLivenessTimeout)
	v := tr.View(c.now())
	if v.Lost {
		t.Fatal("Lost at exactly the timeout")
	}
	wantState(t, v, "a", idle)
	v = tr.View(c.now().Add(time.Nanosecond))
	if !v.Lost {
		t.Fatal("not Lost just past the timeout")
	}
	wantState(t, v, "a", lost)
	wantState(t, v, "done", stopped)
	if v.Agent("a").StoredState != idle {
		t.Fatal("LOST overwrote the stored state")
	}
}

// Rule 6: every kind of message refreshes liveness, even when rejected.
func TestRule6EveryMessageRefreshesLiveness(t *testing.T) {
	msgs := map[string]func(tr *Tree, now time.Time){
		"hello":            func(tr *Tree, now time.Time) { tr.Hello(nil, now) },
		"heartbeat":        func(tr *Tree, now time.Time) { tr.Heartbeat(now) },
		"apply":            func(tr *Tree, now time.Time) { _ = tr.Apply(set("a", 2, idle), now) },
		"apply malformed":  func(tr *Tree, now time.Time) { _ = tr.Apply(nil, now) },
		"apply invalid":    func(tr *Tree, now time.Time) { _ = tr.Apply(set("a", 2, lost), now) },
		"apply duplicate":  func(tr *Tree, now time.Time) { _ = tr.Apply(start("a", 1, "", ""), now) },
		"snapshot":         func(tr *Tree, now time.Time) { _ = tr.ApplySnapshot(&harnessv1.Snapshot{}, now) },
		"snapshot invalid": func(tr *Tree, now time.Time) { _ = tr.ApplySnapshot(nil, now) },
	}
	for name, send := range msgs {
		t.Run(name, func(t *testing.T) {
			tr, c := newTree(t)
			mustApply(t, tr, c, start("a", 1, "", ""))
			c.advance(9 * time.Second)
			send(tr, c.now())
			c.advance(9 * time.Second)
			if tr.View(c.now()).Lost {
				t.Fatal("message did not refresh liveness")
			}
		})
	}
}

// Rule 6: a heartbeat after LOST restores the real view.
func TestHeartbeatRestoresFromLost(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), toolStart("a", 2, "t"))
	c.advance(11 * time.Second)
	wantState(t, tr.View(c.now()), "a", lost)
	tr.Heartbeat(c.now())
	v := tr.View(c.now())
	if v.Lost {
		t.Fatal("still Lost after a heartbeat")
	}
	wantState(t, v, "a", working)
	if v.Agent("a").Tools[0].Lost {
		t.Fatal("tool still Lost after a heartbeat")
	}
}

// Scenario: the container is killed mid-tool with a sub-agent running.
func TestContainerKilledMidTool(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("p", 1, "", ""), toolStart("p", 2, "agent-call"),
		start("c", 1, "p", "agent-call"), set("c", 2, working), toolStart("c", 3, "grep"))
	// Then nothing more arrives.
	v := tr.View(c.now().Add(DefaultLivenessTimeout - time.Millisecond))
	if v.Lost {
		t.Fatal("Lost before the timeout")
	}
	wantState(t, v, "p", working)
	wantState(t, v, "c", working)
	v = tr.View(c.now().Add(DefaultLivenessTimeout + time.Millisecond))
	if !v.Lost {
		t.Fatal("not Lost after the timeout")
	}
	for _, id := range []string{"p", "c"} {
		n := v.Agent(id)
		if n.State != lost {
			t.Fatalf("%s state = %v, want LOST", id, n.State)
		}
		if len(n.Tools) != 1 || !n.Tools[0].Lost {
			t.Fatalf("%s tools not marked Lost: %+v", id, n.Tools)
		}
	}
}

// Rule 7: per-agent merge by last_seq, absent agents dropped unless newer.
func TestRule7SnapshotMerge(t *testing.T) {
	tr, c := newTree(t)
	// "old" applied up to seq 2, "ahead" up to seq 5, "gone" and "fresh"
	// are absent from the snapshot; fresh's last event (at t0+9s) is after
	// taken_at (t0+5s), gone's (t0+2s) is not.
	mustApply(t, tr, c, start("old", 1, "", ""), set("old", 2, working),
		start("ahead", 1, "", ""), set("ahead", 2, idle), set("ahead", 3, idle), set("ahead", 4, idle), set("ahead", 5, working),
		start("gone", 1, "", ""), set("gone", 2, idle))
	fresh := start("fresh", 1, "", "")
	fresh.At = at(9)
	mustApply(t, tr, c, fresh)
	// Buffered events: old seq 4 (beyond the snapshot's 3, applies after),
	// old seq 3 (covered by the snapshot, discarded).
	mustApply(t, tr, c, set("old", 4, awaiting))
	err := tr.ApplySnapshot(&harnessv1.Snapshot{TakenAt: at(5), Agents: []*harnessv1.AgentNode{
		{AgentId: "old", State: idle, LastSeq: 3, Model: "snap-model",
			ToolsInFlight: []*harnessv1.ToolCall{{ToolCallId: "s1", Name: "Read"}, {ToolCallId: "s1"}, {ToolCallId: ""}}},
		{AgentId: "ahead", State: stopped, LastSeq: 4},
		{AgentId: "new", ParentAgentId: "old", State: working, LastSeq: 7},
		{AgentId: "fin", State: failed, LastSeq: 2, ToolsInFlight: []*harnessv1.ToolCall{{ToolCallId: "x"}}},
	}}, c.now())
	if err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if v.Gap {
		t.Fatal("Gap = true after the snapshot covered the gap")
	}
	o := v.Agent("old")
	if o.StoredState != awaiting || o.LastSeq != 4 || o.Model != "snap-model" || len(o.Tools) != 1 || o.Tools[0].Name != "Read" {
		t.Fatalf("old = %+v", o)
	}
	if a := v.Agent("ahead"); a.State != working || a.LastSeq != 5 {
		t.Fatalf("ahead lost its newer applied state: %+v", a)
	}
	if v.Agent("gone") != nil {
		t.Fatal("gone survived a snapshot that does not list it")
	}
	if v.Agent("fresh") == nil {
		t.Fatal("fresh was dropped though its event is after taken_at")
	}
	if n := v.Agent("new"); n == nil || n.ParentID != "old" || n.LastSeq != 7 {
		t.Fatalf("new = %+v", n)
	}
	if n := v.Agent("fin"); n.State != failed || len(n.Tools) != 0 {
		t.Fatalf("terminal snapshot node = %+v", n)
	}
	// Later events continue from the snapshot's seq.
	mustApply(t, tr, c, set("new", 8, idle))
	wantState(t, tr.View(c.now()), "new", idle)
}

// Rule 7: a snapshot with no taken_at covers everything, and buffered
// events of ids it does not list are discarded when covered.
func TestRule7SnapshotWithoutTakenAt(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("ghost", 5, idle), start("orphan", 1, "missing", ""))
	if !tr.View(c.now()).Gap {
		t.Fatal("Gap = false before the snapshot")
	}
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{}, c.now()); err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if len(v.Roots) != 0 || v.Gap {
		t.Fatalf("empty snapshot left %+v (Gap %v)", v.Roots, v.Gap)
	}
	// A buffered event newer than taken_at survives and keeps Gap true.
	late := set("ghost", 5, idle)
	late.At = at(100)
	mustApply(t, tr, c, late)
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{TakenAt: at(50)}, c.now()); err != nil {
		t.Fatal(err)
	}
	if !tr.View(c.now()).Gap {
		t.Fatal("a buffered event after taken_at was discarded")
	}
}

func TestRule7InvalidSnapshot(t *testing.T) {
	bad := []*harnessv1.Snapshot{
		nil,
		{Agents: []*harnessv1.AgentNode{{AgentId: "", State: idle}}},
		{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: idle}, {AgentId: "a", State: idle}}},
		{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: lost}}},
		{Agents: []*harnessv1.AgentNode{{AgentId: "a"}}},
	}
	for i, s := range bad {
		tr, c := newTree(t)
		mustApply(t, tr, c, start("keep", 1, "", ""))
		if err := tr.ApplySnapshot(s, c.now()); !errors.Is(err, ErrInvalidSnapshot) {
			t.Fatalf("case %d: err = %v", i, err)
		}
		if tr.View(c.now()).Agent("keep") == nil {
			t.Fatalf("case %d: an invalid snapshot changed the tree", i)
		}
	}
}

// Rule 8: capabilities, all false before Hello.
func TestRule8Capabilities(t *testing.T) {
	v := New(Options{}).View(t0)
	if v.Helloed || !reflect.DeepEqual(v.Capabilities, Capabilities{}) {
		t.Fatalf("before Hello: %+v", v)
	}
	tr := New(Options{LivenessTimeout: time.Minute})
	tr.Hello(&harnessv1.Hello{HarnessId: "h", HarnessKind: "k", HarnessVersion: "v", Capabilities: &harnessv1.Capabilities{
		SubagentTools: true, SubagentState: true, ExactParentLinks: true, PermissionRequests: true, AgentModel: true, AgentProvider: true, ModelCallActivity: true,
	}}, t0)
	v = tr.View(t0.Add(30 * time.Second))
	want := Capabilities{SubagentTools: true, SubagentState: true, ExactParentLinks: true, PermissionRequests: true, AgentModel: true, AgentProvider: true, ModelCallActivity: true, HookNames: nil}
	if !v.Helloed || v.HarnessID != "h" || v.HarnessKind != "k" || v.HarnessVersion != "v" || !reflect.DeepEqual(v.Capabilities, want) || v.Lost {
		t.Fatalf("after Hello: %+v", v)
	}
	// A reconnect Hello replaces them.
	tr.Hello(&harnessv1.Hello{Capabilities: &harnessv1.Capabilities{AgentModel: true}}, t0)
	if got := tr.View(t0).Capabilities; !reflect.DeepEqual(got, Capabilities{AgentModel: true}) {
		t.Fatalf("after second Hello: %+v", got)
	}
}

// Scenario: out-of-order delivery interleaved across two agents.
func TestOutOfOrderAcrossTwoAgents(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c,
		set("b", 3, idle), start("a", 1, "", ""), set("a", 3, idle), start("b", 1, "", ""),
		set("b", 2, working), set("a", 2, working))
	v := tr.View(c.now())
	if v.Gap {
		t.Fatal("Gap after all events arrived")
	}
	wantState(t, v, "a", idle)
	wantState(t, v, "b", idle)
	if v.Agent("a").LastSeq != 3 || v.Agent("b").LastSeq != 3 {
		t.Fatal("seq not fully applied")
	}
}

// Scenario: the stream drops, events are missed, a snapshot resyncs, then
// later events apply.
func TestDroppedStreamResync(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, working))
	// seq 3..5 lost with the stream; after reconnect seq 7 arrives first.
	tr.Hello(&harnessv1.Hello{HarnessId: "h1"}, c.now())
	mustApply(t, tr, c, set("a", 7, awaiting))
	if !tr.View(c.now()).Gap {
		t.Fatal("Gap = false with seq 3 to 6 missing")
	}
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{TakenAt: at(6), Agents: []*harnessv1.AgentNode{
		{AgentId: "a", State: idle, LastSeq: 6, ToolsInFlight: []*harnessv1.ToolCall{{ToolCallId: "t", Name: "Bash"}}},
	}}, c.now()); err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if v.Gap {
		t.Fatal("Gap after resync")
	}
	n := v.Agent("a")
	if n.StoredState != awaiting || n.LastSeq != 7 || len(n.Tools) != 1 {
		t.Fatalf("after resync = %+v", n)
	}
	mustApply(t, tr, c, toolEnd("a", 8, "t", ok), set("a", 9, idle))
	if n := tr.View(c.now()).Agent("a"); n.State != idle || len(n.Tools) != 0 || n.LastSeq != 9 {
		t.Fatalf("after later events = %+v", n)
	}
}

// Scenario: after a reconnect the harness retransmits events already applied.
func TestDuplicateRetransmitAfterReconnect(t *testing.T) {
	tr, c := newTree(t)
	evs := []*harnessv1.AgentEvent{start("a", 1, "", ""), toolStart("a", 2, "t"), toolEnd("a", 3, "t", ok), set("a", 4, idle)}
	mustApply(t, tr, c, evs...)
	tr.Hello(&harnessv1.Hello{HarnessId: "h1"}, c.now())
	mustApply(t, tr, c, evs...)
	n := tr.View(c.now()).Agent("a")
	if n.State != idle || len(n.Tools) != 0 || n.LastSeq != 4 {
		t.Fatalf("retransmit changed the agent: %+v", n)
	}
	if len(tr.View(c.now()).Roots) != 1 {
		t.Fatal("retransmitted AgentStarted made a second agent")
	}
}

// View: children ordered by start, orphans shown as roots.
func TestViewTreeOrder(t *testing.T) {
	tr, c := newTree(t)
	late := start("c-late", 1, "p", "")
	late.At = at(20)
	early := start("c-early", 1, "p", "")
	early.At = at(10)
	// The later child arrives first; both are held until p arrives.
	mustApply(t, tr, c, late, early, start("p", 1, "", ""))
	kids := tr.View(c.now()).Agent("p").Children
	if len(kids) != 2 || kids[0].ID != "c-early" || kids[1].ID != "c-late" {
		t.Fatalf("children not ordered by start: %v, %v", kids[0].ID, kids[1].ID)
	}
	// A snapshot that drops the parent but keeps a child shows it as a root.
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{
		{AgentId: "c-early", ParentAgentId: "p", State: idle, LastSeq: 1},
		{AgentId: "self", ParentAgentId: "self", State: idle, LastSeq: 1},
	}}, c.now()); err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if len(v.Roots) != 2 || v.Agent("p") != nil || v.Agent("c-early") == nil || v.Agent("self") == nil {
		t.Fatalf("roots = %+v", v.Roots)
	}
	if v.Agent("nobody") != nil {
		t.Fatal("Agent found a missing id")
	}
}

// Rule 7: buffered events at or below a node's last_seq are discarded, the
// rest apply after the snapshot; a node at last_seq 0 is not re-created by
// its own AgentStarted.
func TestRule7SnapshotDiscardsCoveredBuffer(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, set("a", 5, working), set("a", 9, awaiting))
	if err := tr.ApplySnapshot(&harnessv1.Snapshot{TakenAt: at(7), Agents: []*harnessv1.AgentNode{
		{AgentId: "a", State: idle, LastSeq: 7},
		{AgentId: "z", State: idle, Name: "from-snapshot"},
	}}, c.now()); err != nil {
		t.Fatal(err)
	}
	v := tr.View(c.now())
	if !v.Gap {
		t.Fatal("Gap = false with seq 8 missing")
	}
	wantState(t, v, "a", idle)
	mustApply(t, tr, c, set("a", 8, working))
	v = tr.View(c.now())
	if n := v.Agent("a"); n.StoredState != awaiting || n.LastSeq != 9 {
		t.Fatalf("a = %+v", n)
	}
	if v.Gap {
		t.Fatal("Gap = true: the snapshot left a covered event buffered")
	}
	mustApply(t, tr, c, start("z", 1, "", ""))
	v = tr.View(c.now())
	if n := v.Agent("z"); n.Name != "from-snapshot" || n.State != idle || n.LastSeq != 1 || len(v.Roots) != 2 {
		t.Fatalf("z = %+v", n)
	}
}

// Raw hooks: a Hook between tool events consumes its seq and changes nothing.
func TestHookBetweenToolEvents(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), toolStart("a", 3, "t1"))
	before := tr.View(c.now()).Agent("a")
	c.advance(time.Second)
	mustApply(t, tr, c, hook("a", 4, "PostToolBatch"))
	n := tr.View(c.now()).Agent("a")
	if n.LastSeq != 4 {
		t.Fatalf("LastSeq = %d after Hook, want 4", n.LastSeq)
	}
	if n.State != working || n.StoredState != idle || len(n.Tools) != 1 || n.Tools[0].ID != "t1" {
		t.Fatalf("Hook changed state or tools: %+v", n)
	}
	if !n.UpdatedAt.Equal(before.UpdatedAt) || n.LastMessage != "" {
		t.Fatalf("Hook was stored in the tree: %+v", n)
	}
	mustApply(t, tr, c, toolEnd("a", 5, "t1", ok))
	n = tr.View(c.now()).Agent("a")
	if n.LastSeq != 5 || len(n.Tools) != 0 || n.State != idle {
		t.Fatalf("after ToolFinished: %+v", n)
	}
}

// Raw hooks: a Hook does not set lastAt, so it cannot keep an agent alive
// across a snapshot that does not list it (rule 7).
func TestHookDoesNotOutliveSnapshot(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), hook("a", 2, "Notification"))
	snap := &harnessv1.Snapshot{RequestId: "r", TakenAt: at(1)}
	if err := tr.ApplySnapshot(snap, c.now()); err != nil {
		t.Fatal(err)
	}
	if v := tr.View(c.now()); v.Agent("a") != nil {
		t.Fatal("a Hook stamped after taken_at kept an unlisted agent")
	}
}

// Raw hooks: a buffered out-of-order Hook drains in order.
func TestHookOutOfOrderDrains(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), hook("a", 3, "PreCompact"), set("a", 4, idle))
	if v := tr.View(c.now()); !v.Gap || v.Agent("a").LastSeq != 1 {
		t.Fatalf("seq 2 missing: Gap = %v, LastSeq = %d", v.Gap, v.Agent("a").LastSeq)
	}
	mustApply(t, tr, c, set("a", 2, working))
	v := tr.View(c.now())
	if v.Gap || v.Agent("a").LastSeq != 4 {
		t.Fatalf("after seq 2: Gap = %v, LastSeq = %d", v.Gap, v.Agent("a").LastSeq)
	}
	wantState(t, v, "a", idle)
}

// Raw hooks: an empty name is invalid content, and still consumes its seq.
func TestHookEmptyNameConsumesSeq(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	if err := tr.Apply(hook("a", 2, ""), c.now()); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("empty name: err = %v, want ErrInvalidEvent", err)
	}
	mustApply(t, tr, c, set("a", 3, idle))
	v := tr.View(c.now())
	if v.Gap || v.Agent("a").LastSeq != 3 {
		t.Fatalf("empty-name Hook wedged the stream: Gap = %v, LastSeq = %d", v.Gap, v.Agent("a").LastSeq)
	}
	wantState(t, v, "a", idle)
}

// Progress: observation only, like Hook: it consumes its seq and changes
// nothing, and its summary and last_tool are not stored in the tree.
func TestProgressNotStored(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), toolStart("a", 3, "t1"))
	before := tr.View(c.now()).Agent("a")
	c.advance(time.Second)
	mustApply(t, tr, c, progress("a", 4, "writing the wire tests", "Write"))
	n := tr.View(c.now()).Agent("a")
	if n.LastSeq != 4 {
		t.Fatalf("LastSeq = %d after Progress, want 4", n.LastSeq)
	}
	if n.State != working || n.StoredState != idle || len(n.Tools) != 1 || n.Tools[0].ID != "t1" {
		t.Fatalf("Progress changed state or tools: %+v", n)
	}
	if !n.UpdatedAt.Equal(before.UpdatedAt) || n.LastMessage != "" {
		t.Fatalf("Progress was stored in the tree: %+v", n)
	}
	mustApply(t, tr, c, toolEnd("a", 5, "t1", ok))
	n = tr.View(c.now()).Agent("a")
	if n.LastSeq != 5 || len(n.Tools) != 0 || n.State != idle {
		t.Fatalf("after ToolFinished: %+v", n)
	}
}

// Thought: observation only, like Progress. It consumes its seq, and its
// text is not the agent's last message: that stays the answer.
func TestThoughtNotStored(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), message("a", 3, "the answer"))
	before := tr.View(c.now()).Agent("a")
	c.advance(time.Second)
	mustApply(t, tr, c, thought("a", 4, "let me think"))
	n := tr.View(c.now()).Agent("a")
	if n.LastSeq != 4 {
		t.Fatalf("LastSeq = %d after Thought, want 4", n.LastSeq)
	}
	if n.State != idle || !n.UpdatedAt.Equal(before.UpdatedAt) || n.LastMessage != "the answer" {
		t.Fatalf("Thought was stored in the tree: %+v", n)
	}
}

// Progress: unlike a Hook with an empty name (invalid content), Progress has no
// required field, so a fully empty Progress is valid and still consumes its seq.
func TestProgressEmptyIsValid(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	e := base("a", 2)
	e.Kind = &harnessv1.AgentEvent_Progress{Progress: &harnessv1.Progress{}}
	if err := tr.Apply(e, c.now()); err != nil {
		t.Fatalf("empty Progress: err = %v, want nil", err)
	}
	mustApply(t, tr, c, set("a", 3, idle))
	v := tr.View(c.now())
	if v.Gap || v.Agent("a").LastSeq != 3 {
		t.Fatalf("empty Progress wedged the stream: Gap = %v, LastSeq = %d", v.Gap, v.Agent("a").LastSeq)
	}
	wantState(t, v, "a", idle)
}

// Usage: observation only, like Progress: it consumes its seq and changes
// nothing, and its token counts and cost are not stored in the tree.
func TestUsageNotStored(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), toolStart("a", 3, "t1"))
	before := tr.View(c.now()).Agent("a")
	c.advance(time.Second)
	e := base("a", 4)
	e.Kind = &harnessv1.AgentEvent_Usage{Usage: &harnessv1.Usage{
		InputTokens:      1200,
		OutputTokens:     300,
		CacheReadTokens:  800,
		CacheWriteTokens: 200,
		CostUsd:          0.045,
		Model:            "claude-sonnet-4-6",
		TurnId:           "turn-1",
	}}
	if err := tr.Apply(e, c.now()); err != nil {
		t.Fatalf("Usage: err = %v, want nil", err)
	}
	n := tr.View(c.now()).Agent("a")
	if n.LastSeq != 4 {
		t.Fatalf("LastSeq = %d after Usage, want 4", n.LastSeq)
	}
	if n.State != working || n.StoredState != idle || len(n.Tools) != 1 || n.Tools[0].ID != "t1" {
		t.Fatalf("Usage changed state or tools: %+v", n)
	}
	if !n.UpdatedAt.Equal(before.UpdatedAt) || n.LastMessage != "" {
		t.Fatalf("Usage was stored in the tree: %+v", n)
	}
	mustApply(t, tr, c, toolEnd("a", 5, "t1", ok))
	n = tr.View(c.now()).Agent("a")
	if n.LastSeq != 5 || len(n.Tools) != 0 || n.State != idle {
		t.Fatalf("after ToolFinished: %+v", n)
	}
}

// Rule 8: hook_names round-trip through Hello and the view is detached.
func TestCapabilitiesHookNames(t *testing.T) {
	tr := New(Options{})
	if got := tr.View(t0).Capabilities.HookNames; len(got) != 0 {
		t.Fatalf("before Hello: HookNames = %v", got)
	}
	names := []string{"SessionStart", "PreToolUse", "PreCompact"}
	tr.Hello(&harnessv1.Hello{Capabilities: &harnessv1.Capabilities{HookNames: names}}, t0)
	names[0] = "mutated"
	v := tr.View(t0)
	want := []string{"SessionStart", "PreToolUse", "PreCompact"}
	if !reflect.DeepEqual(v.Capabilities.HookNames, want) {
		t.Fatalf("HookNames = %v, want %v", v.Capabilities.HookNames, want)
	}
	v.Capabilities.HookNames[1] = "mutated"
	if got := tr.View(t0).Capabilities.HookNames; !reflect.DeepEqual(got, want) {
		t.Fatalf("view not detached: HookNames = %v", got)
	}
	tr.Hello(&harnessv1.Hello{}, t0)
	if got := tr.View(t0).Capabilities.HookNames; len(got) != 0 {
		t.Fatalf("after second Hello: HookNames = %v", got)
	}
}

// Rule 8: allowed_tools round-trip through Hello and the view is detached.
func TestCapabilitiesAllowedTools(t *testing.T) {
	tr := New(Options{})
	if got := tr.View(t0).Capabilities.AllowedTools; len(got) != 0 {
		t.Fatalf("before Hello: AllowedTools = %v", got)
	}
	tools := []string{"Read", "Task", "ExitPlanMode"}
	tr.Hello(&harnessv1.Hello{Capabilities: &harnessv1.Capabilities{AllowedTools: tools}}, t0)
	tools[0] = "mutated"
	v := tr.View(t0)
	want := []string{"Read", "Task", "ExitPlanMode"}
	if !reflect.DeepEqual(v.Capabilities.AllowedTools, want) {
		t.Fatalf("AllowedTools = %v, want %v", v.Capabilities.AllowedTools, want)
	}
	v.Capabilities.AllowedTools[1] = "mutated"
	if got := tr.View(t0).Capabilities.AllowedTools; !reflect.DeepEqual(got, want) {
		t.Fatalf("view not detached: AllowedTools = %v", got)
	}
	tr.Hello(&harnessv1.Hello{}, t0)
	if got := tr.View(t0).Capabilities.AllowedTools; len(got) != 0 {
		t.Fatalf("after second Hello: AllowedTools = %v", got)
	}
}

// IMM-2063: PermissionRequested holds a tool call for a human decision; the
// harness's StateChanged carries AWAITING_PERMISSION. An agent can hold
// several, each answered and closed on its own, by request id.
func TestPermissionRequested(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c,
		start("a", 1, "", ""),
		set("a", 2, working),
		toolStart("a", 3, "call-1"),
		toolStart("a", 4, "call-2"),
		set("a", 5, awaiting),
		permRequest("a", 6, "req-1", "call-1", "Bash", `{"command":"rm -rf /"}`),
		permRequest("a", 7, "req-2", "call-2", "Write", `{"file_path":"x"}`),
	)
	n := tr.View(c.now()).Agent("a")
	if n.State != awaiting {
		t.Fatalf("state = %v, want AWAITING_PERMISSION", n.State)
	}
	if len(n.PermissionRequests) != 2 {
		t.Fatalf("requests = %+v, want two", n.PermissionRequests)
	}
	pr := n.PermissionRequests[0]
	if pr.RequestID != "req-1" || pr.ToolCallID != "call-1" || pr.ToolName != "Bash" || pr.InputJSON != `{"command":"rm -rf /"}` || pr.Answer != nil {
		t.Fatalf("first request = %+v", pr)
	}
	if !pr.RequestedAt.Equal(at(6).AsTime()) {
		t.Fatalf("requestedAt = %v, want %v", pr.RequestedAt, at(6).AsTime())
	}
	if n.PermissionRequests[1].RequestID != "req-2" {
		t.Fatalf("second request = %+v", n.PermissionRequests[1])
	}

	// The hub answers req-2: it stays listed, answered, until the harness
	// closes it, and cannot be answered twice.
	ans := PermissionAnswer{AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON, Answerer: "human-42", Allow: false, At: c.now()}
	if !tr.AnswerPermission("req-2", ans) {
		t.Fatal("AnswerPermission(req-2) = false, want true")
	}
	if tr.AnswerPermission("req-2", ans) {
		t.Fatal("second AnswerPermission(req-2) = true, want false")
	}
	if tr.AnswerPermission("nope", ans) {
		t.Fatal("AnswerPermission(nope) = true, want false")
	}
	n = tr.View(c.now()).Agent("a")
	if len(n.PermissionRequests) != 2 || n.PermissionRequests[1].Answer == nil || n.PermissionRequests[1].Answer.Answerer != "human-42" {
		t.Fatalf("after answer: %+v", n.PermissionRequests)
	}

	// The harness closes req-2. req-1 is still held, so the agent still
	// reads AWAITING_PERMISSION as the harness stated.
	mustApply(t, tr, c, permResolved("a", 8, "req-2", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED))
	n = tr.View(c.now()).Agent("a")
	if len(n.PermissionRequests) != 1 || n.PermissionRequests[0].RequestID != "req-1" {
		t.Fatalf("after resolve: %+v", n.PermissionRequests)
	}
	if n.State != awaiting {
		t.Fatalf("state = %v, want AWAITING_PERMISSION while req-1 is held", n.State)
	}
	lp := n.LastPermission
	if lp == nil || lp.RequestID != "req-2" || lp.ToolCallID != "call-2" || lp.Outcome != harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED ||
		lp.Answer == nil || lp.Answer.AnsweredBy != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON || lp.Answer.Answerer != "human-42" ||
		!lp.ResolvedAt.Equal(at(8).AsTime()) {
		t.Fatalf("last permission = %+v", lp)
	}

	// A resolution for an id nobody holds changes nothing.
	mustApply(t, tr, c, permResolved("a", 9, "req-9", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED))
	if n = tr.View(c.now()).Agent("a"); len(n.PermissionRequests) != 1 || n.LastPermission.RequestID != "req-2" {
		t.Fatalf("unknown resolve changed state: %+v / %+v", n.PermissionRequests, n.LastPermission)
	}

	// Finishing drops what is held and keeps the audit.
	mustApply(t, tr, c, finish("a", 10, stopped, ""))
	n = tr.View(c.now()).Agent("a")
	if len(n.PermissionRequests) != 0 || n.LastPermission == nil {
		t.Fatalf("finish: requests %+v, last %+v", n.PermissionRequests, n.LastPermission)
	}
	if tr.AnswerPermission("req-1", ans) {
		t.Fatal("AnswerPermission on a finished agent = true, want false")
	}
}

// IMM-2063: a send that failed drops the answer, so the request can be
// answered again.
func TestUnanswerPermission(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", "{}"))
	ans := PermissionAnswer{AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON, At: c.now()}
	if tr.UnanswerPermission("req-1") {
		t.Fatal("UnanswerPermission before any answer = true, want false")
	}
	if !tr.AnswerPermission("req-1", ans) {
		t.Fatal("AnswerPermission = false")
	}
	if !tr.UnanswerPermission("req-1") {
		t.Fatal("UnanswerPermission = false, want true")
	}
	if n := tr.View(c.now()).Agent("a"); n.PermissionRequests[0].Answer != nil {
		t.Fatalf("answer kept: %+v", n.PermissionRequests[0])
	}
	if !tr.AnswerPermission("req-1", ans) {
		t.Fatal("AnswerPermission after unanswer = false, want true")
	}
}

// IMM-2063 B1: a snapshot at the same seq, as on a reconnect while a call is
// held, must keep the request answerable.
func TestSnapshotKeepsPendingPermission(t *testing.T) {
	held := func(t *testing.T) (*Tree, *clock) {
		tr, c := newTree(t)
		mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", `{"command":"ls"}`))
		return tr, c
	}
	snap := func(t *testing.T, tr *Tree, c *clock, node *harnessv1.AgentNode) *Node {
		t.Helper()
		if err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{node}}, c.now()); err != nil {
			t.Fatalf("ApplySnapshot: %v", err)
		}
		return tr.View(c.now()).Agent("a")
	}

	t.Run("node lists the request", func(t *testing.T) {
		tr, c := held(t)
		// The hub answered, but the answer was lost: the harness still lists
		// the request, so it must be answerable again.
		if !tr.AnswerPermission("req-1", PermissionAnswer{At: c.now()}) {
			t.Fatal("AnswerPermission = false")
		}
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 3,
			PendingPermissions: []*harnessv1.PermissionRequested{wirePermission("req-1", "call-1", "Bash", `{"command":"ls"}`)}})
		if n.State != awaiting || len(n.PermissionRequests) != 1 {
			t.Fatalf("state=%v requests=%+v", n.State, n.PermissionRequests)
		}
		p := n.PermissionRequests[0]
		if p.RequestID != "req-1" || p.InputJSON != `{"command":"ls"}` || p.Answer != nil || !p.RequestedAt.Equal(at(3).AsTime()) {
			t.Fatalf("request after snapshot = %+v", p)
		}
		if !tr.AnswerPermission("req-1", PermissionAnswer{At: c.now()}) {
			t.Fatal("request not answerable after resync")
		}
	})

	t.Run("node omits the field but still awaits", func(t *testing.T) {
		// The reviewer's probe: start, AWAITING, PermissionRequested, a
		// snapshot at the same seq with no pending_permissions.
		tr, c := held(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 3})
		if n.State != awaiting || len(n.PermissionRequests) != 1 || n.PermissionRequests[0].RequestID != "req-1" {
			t.Fatalf("state=%v requests=%+v", n.State, n.PermissionRequests)
		}
	})

	t.Run("node is no longer waiting", func(t *testing.T) {
		tr, c := held(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: working, LastSeq: 3})
		if len(n.PermissionRequests) != 0 {
			t.Fatalf("requests = %+v, want none: the snapshot says nothing is held", n.PermissionRequests)
		}
	})

	t.Run("node lists a request the tree never saw", func(t *testing.T) {
		tr, c := newTree(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: awaiting, LastSeq: 5,
			PendingPermissions: []*harnessv1.PermissionRequested{
				wirePermission("req-7", "call-7", "Bash", "{}"),
				wirePermission("req-7", "call-7", "Bash", "{}"), // duplicate id: dropped
				wirePermission("", "call-8", "Bash", "{}"),      // no id: dropped
			}})
		if len(n.PermissionRequests) != 1 || n.PermissionRequests[0].RequestID != "req-7" || !n.PermissionRequests[0].RequestedAt.Equal(c.now()) {
			t.Fatalf("requests = %+v", n.PermissionRequests)
		}
	})

	t.Run("terminal node holds nothing", func(t *testing.T) {
		tr, c := held(t)
		n := snap(t, tr, c, &harnessv1.AgentNode{AgentId: "a", State: stopped, LastSeq: 3,
			PendingPermissions: []*harnessv1.PermissionRequested{wirePermission("req-1", "call-1", "Bash", "{}")}})
		if len(n.PermissionRequests) != 0 {
			t.Fatalf("requests = %+v", n.PermissionRequests)
		}
	})
}

// IMM-2063: a PermissionRequested without a request id or tool name, and a
// PermissionResolved without a request id or outcome, are invalid and
// consume their seq as a no-op.
func TestPermissionRequestedValidation(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", "{}"))
	cases := []struct {
		name string
		ev   *harnessv1.AgentEvent
	}{
		{"no request id", &harnessv1.AgentEvent{
			AgentId: "a", Seq: 4, At: at(4),
			Kind: &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{ToolName: "Bash"}},
		}},
		{"no tool name", &harnessv1.AgentEvent{
			AgentId: "a", Seq: 5, At: at(5),
			Kind: &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{RequestId: "req-2"}},
		}},
		{"resolved without id", permResolved("a", 6, "", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED)},
		{"resolved without outcome", permResolved("a", 7, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_UNSPECIFIED)},
	}
	for _, tc := range cases {
		if err := tr.Apply(tc.ev, c.now()); !errors.Is(err, ErrInvalidEvent) {
			t.Fatalf("%s: err = %v, want ErrInvalidEvent", tc.name, err)
		}
	}
	n := tr.View(c.now()).Agent("a")
	if len(n.PermissionRequests) != 1 || n.PermissionRequests[0].RequestID != "req-1" || n.LastPermission != nil {
		t.Fatalf("invalid events changed state: %+v / %+v", n.PermissionRequests, n.LastPermission)
	}
}

// IMM-2063: a repeated PermissionRequested id keeps the first request.
func TestPermissionRequestedRepeat(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting),
		permRequest("a", 3, "req-1", "call-1", "Bash", "first"),
		permRequest("a", 4, "req-1", "call-1", "Bash", "second"))
	n := tr.View(c.now()).Agent("a")
	if len(n.PermissionRequests) != 1 || n.PermissionRequests[0].InputJSON != "first" {
		t.Fatalf("requests = %+v", n.PermissionRequests)
	}
}

// IMM-2063: View is detached: changing a returned request does not change
// the tree.
func TestPermissionViewDetached(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", "{}"))
	if !tr.AnswerPermission("req-1", PermissionAnswer{Answerer: "p1"}) {
		t.Fatal("AnswerPermission = false")
	}
	n := tr.View(c.now()).Agent("a")
	n.PermissionRequests[0].Answer.Answerer = "changed"
	if got := tr.View(c.now()).Agent("a").PermissionRequests[0].Answer.Answerer; got != "p1" {
		t.Fatalf("answerer = %q, want p1", got)
	}
}

func permResolvedBy(id string, seq uint64, reqID string, outcome harnessv1.PermissionOutcome, by harnessv1.PermissionAnswerer, who string) *harnessv1.AgentEvent {
	e := permResolved(id, seq, reqID, outcome)
	e.GetPermissionResolved().AnsweredBy, e.GetPermissionResolved().Answerer = by, who
	return e
}

const person = harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON

// IMM-2011 carry-over 2: a LOST agent's held request is neither listed nor
// answerable; it comes back, answerable, once the harness is heard again.
func TestPermissionNotOfferedWhileLost(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", "{}"))
	c.advance(DefaultLivenessTimeout + time.Second)
	n := tr.View(c.now()).Agent("a")
	if n.State != harnessv1.AgentState_LOST || len(n.PermissionRequests) != 0 {
		t.Fatalf("lost: state %v, requests %+v; want LOST with none offered", n.State, n.PermissionRequests)
	}
	if tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "u", Allow: true, At: c.now()}) {
		t.Fatal("AnswerPermission on a LOST agent = true, want false")
	}
	tr.Heartbeat(c.now())
	if n := tr.View(c.now()).Agent("a"); len(n.PermissionRequests) != 1 || n.PermissionRequests[0].Answer != nil {
		t.Fatalf("after heartbeat: %+v, want req-1 listed and unanswered", n.PermissionRequests)
	}
	if !tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "u", Allow: true, At: c.now()}) {
		t.Fatal("AnswerPermission after the harness is heard again = false, want true")
	}
}

// IMM-2011 carry-over 3: the harness's PermissionResolved is the audit.
func TestPermissionResolutionFollowsTheHarness(t *testing.T) {
	held := func(t *testing.T) (*Tree, *clock) {
		tr, c := newTree(t)
		mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, awaiting), permRequest("a", 3, "req-1", "call-1", "Bash", "{}"))
		return tr, c
	}
	last := func(t *testing.T, tr *Tree, c *clock) *PermissionResolution {
		t.Helper()
		lp := tr.View(c.now()).Agent("a").LastPermission
		if lp == nil {
			t.Fatal("no last permission")
		}
		return lp
	}

	t.Run("an allow the harness denied is audited as a denial", func(t *testing.T) {
		tr, c := held(t)
		answeredAt := c.now()
		tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "alice", Allow: true, At: answeredAt})
		c.advance(time.Second)
		mustApply(t, tr, c, permResolvedBy("a", 4, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED, person, "alice"))
		lp := last(t, tr, c)
		if lp.Outcome != harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED || lp.Answer == nil || lp.Answer.Allow ||
			lp.Answer.Answerer != "alice" || !lp.Answer.At.Equal(answeredAt) {
			t.Fatalf("last = %+v / %+v, want DENIED by alice, Allow false, at the answer time", lp, lp.Answer)
		}
	})

	t.Run("a second answer after a resync is not the one audited", func(t *testing.T) {
		tr, c := held(t)
		tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "alice", Allow: true, At: c.now()})
		// The resync snapshot raced alice's answer and lists the request
		// unanswered, so bob can answer too.
		if err := tr.ApplySnapshot(&harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: awaiting, LastSeq: 3,
			PendingPermissions: []*harnessv1.PermissionRequested{wirePermission("req-1", "call-1", "Bash", "{}")}}}}, c.now()); err != nil {
			t.Fatal(err)
		}
		if !tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "bob", Allow: false, At: c.now()}) {
			t.Fatal("bob could not answer after the resync")
		}
		// The harness had already applied alice's.
		mustApply(t, tr, c, permResolvedBy("a", 4, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_ALLOWED, person, "alice"))
		if lp := last(t, tr, c); lp.Answer == nil || lp.Answer.Answerer != "alice" || !lp.Answer.Allow {
			t.Fatalf("audit = %+v, want alice's allow", lp.Answer)
		}
	})

	t.Run("a cancelled call has no answer", func(t *testing.T) {
		tr, c := held(t)
		tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "alice", Allow: true, At: c.now()})
		mustApply(t, tr, c, permResolved("a", 4, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_CANCELLED))
		if lp := last(t, tr, c); lp.Answer != nil {
			t.Fatalf("answer = %+v, want nil for a cancel", lp.Answer)
		}
	})

	t.Run("a harness that names no answerer falls back to the hub's, following the outcome", func(t *testing.T) {
		tr, c := held(t)
		tr.AnswerPermission("req-1", PermissionAnswer{AnsweredBy: person, Answerer: "alice", Allow: true, At: c.now()})
		mustApply(t, tr, c, permResolved("a", 4, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED))
		if lp := last(t, tr, c); lp.Answer == nil || lp.Answer.Answerer != "alice" || lp.Answer.Allow {
			t.Fatalf("answer = %+v, want alice with Allow false", lp.Answer)
		}
	})

	t.Run("an unanswered request the harness resolved names the harness's answerer", func(t *testing.T) {
		tr, c := held(t)
		mustApply(t, tr, c, permResolvedBy("a", 4, "req-1", harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED,
			harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT, ""))
		if lp := last(t, tr, c); lp.Answer == nil || lp.Answer.AnsweredBy != harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_TIMEOUT || lp.Answer.Allow {
			t.Fatalf("answer = %+v, want a TIMEOUT denial", lp.Answer)
		}
	})
}

// ContextUsage (IMM-2455): observation only, like Usage: it consumes its seq
// and changes nothing; a negative count is invalid content, which still
// consumes its seq.
func TestContextUsageNotStored(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle))
	before := tr.View(c.now()).Agent("a")
	c.advance(time.Second)
	e := base("a", 3)
	e.Kind = &harnessv1.AgentEvent_ContextUsage{ContextUsage: &harnessv1.ContextUsage{UsedTokens: 41000, WindowTokens: 200000, Estimated: true}}
	if err := tr.Apply(e, c.now()); err != nil {
		t.Fatalf("ContextUsage: err = %v, want nil", err)
	}
	n := tr.View(c.now()).Agent("a")
	if n.LastSeq != 3 || n.State != idle || !n.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("ContextUsage changed the agent: %+v", n)
	}
	for _, bad := range []*harnessv1.ContextUsage{{UsedTokens: -1, WindowTokens: 10}, {UsedTokens: 1, WindowTokens: -10}} {
		seq := tr.View(c.now()).Agent("a").LastSeq + 1
		e := base("a", seq)
		e.Kind = &harnessv1.AgentEvent_ContextUsage{ContextUsage: bad}
		if err := tr.Apply(e, c.now()); !errors.Is(err, ErrInvalidEvent) {
			t.Fatalf("ContextUsage %v: err = %v, want ErrInvalidEvent", bad, err)
		}
		if got := tr.View(c.now()).Agent("a").LastSeq; got != seq {
			t.Fatalf("invalid ContextUsage did not consume its seq: LastSeq = %d, want %d", got, seq)
		}
	}
}
