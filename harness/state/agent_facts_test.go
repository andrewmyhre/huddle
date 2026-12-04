package state

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

const (
	compactStarted  = harnessv1.CompactionPhase_COMPACTION_PHASE_STARTED
	compactFinished = harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED
	taskPending     = harnessv1.TaskStatus_TASK_STATUS_PENDING
	taskCompleted   = harnessv1.TaskStatus_TASK_STATUS_COMPLETED
	compacting      = harnessv1.Activity_ACTIVITY_COMPACTING
	modelCall       = harnessv1.Activity_ACTIVITY_MODEL_CALL
)

func compaction(id string, seq uint64, phase harnessv1.CompactionPhase) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_Compaction{Compaction: &harnessv1.Compaction{
		Phase: phase, Trigger: harnessv1.CompactionTrigger_COMPACTION_TRIGGER_AUTO,
	}}
	return e
}

func workspace(id string, seq uint64, cwd, worktree string, removed bool) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_WorkspaceChanged{WorkspaceChanged: &harnessv1.WorkspaceChanged{
		Cwd: cwd, WorktreePath: worktree, WorktreeRemoved: removed,
	}}
	return e
}

func taskUpdate(id string, seq uint64, taskID, subject string, st harnessv1.TaskStatus) *harnessv1.AgentEvent {
	e := base(id, seq)
	e.Kind = &harnessv1.AgentEvent_TaskUpdated{TaskUpdated: &harnessv1.TaskUpdated{
		TaskId: taskID, Subject: subject, Status: st,
	}}
	return e
}

// IMM-2058, rule 9: Compaction STARTED makes an idle agent WORKING with
// activity COMPACTING; FINISHED ends the activity and keeps the state.
func TestCompactionSetsWorkingAndActivity(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), set("a", 2, idle), compaction("a", 3, compactStarted))
	n := tr.View(c.now()).Agent("a")
	if n.State != working || n.StoredState != working || n.Activity != compacting {
		t.Fatalf("after STARTED: state %v stored %v activity %v, want WORKING/WORKING/COMPACTING", n.State, n.StoredState, n.Activity)
	}
	mustApply(t, tr, c, compaction("a", 4, compactFinished))
	n = tr.View(c.now()).Agent("a")
	if n.State != working || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("after FINISHED: state %v activity %v, want WORKING/UNSPECIFIED", n.State, n.Activity)
	}
}

// FINISHED ends only the compacting activity: one a StateChanged set since
// the compaction started is left alone.
func TestCompactionFinishedKeepsOtherActivity(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), compaction("a", 2, compactStarted),
		setAct("a", 3, working, modelCall), compaction("a", 4, compactFinished))
	if n := tr.View(c.now()).Agent("a"); n.Activity != modelCall {
		t.Fatalf("activity = %v, want MODEL_CALL kept", n.Activity)
	}
}

// A compaction does not outlive its agent: a finished agent ignores it.
func TestCompactionIgnoredWhenTerminal(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), finish("a", 2, harnessv1.AgentState_STOPPED, ""), compaction("a", 3, compactStarted))
	if n := tr.View(c.now()).Agent("a"); n.State != harnessv1.AgentState_STOPPED || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("terminal agent = %v/%v", n.State, n.Activity)
	}
}

// IMM-2058, rule 9: WorkspaceChanged sets cwd and worktree from its
// non-empty fields, and worktree_removed clears only the current worktree.
func TestWorkspaceChanged(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), workspace("a", 2, "/w", "", false))
	if n := tr.View(c.now()).Agent("a"); n.Cwd != "/w" || n.WorktreePath != "" {
		t.Fatalf("after cwd: %q %q", n.Cwd, n.WorktreePath)
	}
	mustApply(t, tr, c, workspace("a", 3, "", "/wt/one", false))
	if n := tr.View(c.now()).Agent("a"); n.Cwd != "/w" || n.WorktreePath != "/wt/one" {
		t.Fatalf("after worktree (cwd must stay): %q %q", n.Cwd, n.WorktreePath)
	}
	mustApply(t, tr, c, workspace("a", 4, "/wt/one/src", "", false))
	if n := tr.View(c.now()).Agent("a"); n.Cwd != "/wt/one/src" || n.WorktreePath != "/wt/one" {
		t.Fatalf("a cwd-only change must keep the worktree: %q %q", n.Cwd, n.WorktreePath)
	}
	mustApply(t, tr, c, workspace("a", 5, "", "/wt/other", true))
	if n := tr.View(c.now()).Agent("a"); n.WorktreePath != "/wt/one" {
		t.Fatalf("removing another worktree cleared the current one: %q", n.WorktreePath)
	}
	mustApply(t, tr, c, workspace("a", 6, "/w/sub", "/wt/one", true))
	if n := tr.View(c.now()).Agent("a"); n.Cwd != "/w/sub" || n.WorktreePath != "" {
		t.Fatalf("after removing the current worktree: %q %q", n.Cwd, n.WorktreePath)
	}
	// AgentFinished keeps the facts.
	mustApply(t, tr, c, finish("a", 7, harnessv1.AgentState_STOPPED, ""))
	if n := tr.View(c.now()).Agent("a"); n.Cwd != "/w/sub" {
		t.Fatalf("after AgentFinished cwd = %q", n.Cwd)
	}
}

// IMM-2058, rule 9: TaskUpdated keeps the task list in creation order,
// updates status in place, and keeps the subject when none is given.
func TestTaskUpdated(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""),
		taskUpdate("a", 2, "t1", "write tests", taskPending),
		taskUpdate("a", 3, "t2", "ship", taskPending),
		taskUpdate("a", 4, "t1", "", taskCompleted))
	want := []Task{{ID: "t1", Subject: "write tests", Status: taskCompleted}, {ID: "t2", Subject: "ship", Status: taskPending}}
	if got := tr.View(c.now()).Agent("a").Tasks; !reflect.DeepEqual(got, want) {
		t.Fatalf("tasks = %+v, want %+v", got, want)
	}
	mustApply(t, tr, c, taskUpdate("a", 5, "t2", "ship it", taskCompleted))
	if got := tr.View(c.now()).Agent("a").Tasks[1]; got.Subject != "ship it" || got.Status != taskCompleted {
		t.Fatalf("t2 = %+v, want subject updated", got)
	}
	// The view is detached: changing it does not change the tree.
	v := tr.View(c.now())
	v.Agent("a").Tasks[0].Subject = "changed"
	if got := tr.View(c.now()).Agent("a").Tasks[0].Subject; got != "write tests" {
		t.Fatalf("view not detached: %q", got)
	}
}

// Invalid content is consumed as a no-op with ErrInvalidEvent.
func TestAgentFactsInvalidContent(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   *harnessv1.AgentEvent
	}{
		{"compaction no phase", compaction("a", 2, harnessv1.CompactionPhase_COMPACTION_PHASE_UNSPECIFIED)},
		{"workspace empty", workspace("a", 2, "", "", false)},
		{"workspace removed without path", workspace("a", 2, "/w", "", true)},
		{"task no id", taskUpdate("a", 2, "", "s", taskPending)},
		{"task no status", taskUpdate("a", 2, "t1", "s", harnessv1.TaskStatus_TASK_STATUS_UNSPECIFIED)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, c := newTree(t)
			mustApply(t, tr, c, start("a", 1, "", ""))
			if err := tr.Apply(tc.ev, c.now()); !errors.Is(err, ErrInvalidEvent) {
				t.Fatalf("Apply = %v, want ErrInvalidEvent", err)
			}
			n := tr.View(c.now()).Agent("a")
			if n.LastSeq != 2 || n.Cwd != "" || len(n.Tasks) != 0 || n.StoredState != harnessv1.AgentState_STARTING {
				t.Fatalf("invalid event changed the node: %+v", n)
			}
		})
	}
}

// The valid edge cases of the checks above stay valid.
func TestAgentFactsValidEdges(t *testing.T) {
	for _, tc := range []struct {
		name string
		ev   *harnessv1.AgentEvent
	}{
		{"compaction finished", compaction("a", 2, compactFinished)},
		{"workspace cwd only", workspace("a", 2, "/w", "", false)},
		{"workspace removed with path", workspace("a", 2, "", "/wt", true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr, c := newTree(t)
			mustApply(t, tr, c, start("a", 1, "", ""), tc.ev)
		})
	}
}

// A snapshot node replaces cwd, worktree and tasks; an older snapshot
// leaves the applied facts alone.
func TestSnapshotCarriesAgentFacts(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), workspace("a", 2, "/old", "", false), taskUpdate("a", 3, "t0", "old", taskPending))
	snap := &harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{
		AgentId: "a", State: working, LastSeq: 5, Activity: compacting,
		Cwd: "/w", WorktreePath: "/wt",
		Tasks: []*harnessv1.Task{
			{TaskId: "t1", Subject: "one", Status: taskCompleted},
			{TaskId: "", Subject: "no id"},
			{TaskId: "t1", Subject: "duplicate"},
			{TaskId: "t2", Subject: "two", Status: taskPending},
		},
	}}}
	if err := tr.ApplySnapshot(snap, c.now()); err != nil {
		t.Fatal(err)
	}
	n := tr.View(c.now()).Agent("a")
	want := []Task{{ID: "t1", Subject: "one", Status: taskCompleted}, {ID: "t2", Subject: "two", Status: taskPending}}
	if n.Cwd != "/w" || n.WorktreePath != "/wt" || n.Activity != compacting || !reflect.DeepEqual(n.Tasks, want) {
		t.Fatalf("after snapshot: cwd %q worktree %q activity %v tasks %+v", n.Cwd, n.WorktreePath, n.Activity, n.Tasks)
	}
	// Compaction FINISHED after the snapshot still ends the activity it set.
	mustApply(t, tr, c, compaction("a", 6, compactFinished))
	if n := tr.View(c.now()).Agent("a"); n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("activity after FINISHED = %v", n.Activity)
	}
}

// IMM-2058, rule 8: each new capability flag reaches the view on its own.
func TestCapabilitiesAgentFacts(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   *harnessv1.Capabilities
		want Capabilities
	}{
		{"compaction", &harnessv1.Capabilities{CompactionEvents: true}, Capabilities{CompactionEvents: true}},
		{"live session context", &harnessv1.Capabilities{LiveSessionContext: true}, Capabilities{LiveSessionContext: true}},
		{"repo clones", &harnessv1.Capabilities{RepoClones: true}, Capabilities{RepoClones: true}},
		{"session goal", &harnessv1.Capabilities{SessionGoal: true}, Capabilities{SessionGoal: true}},
		{"live mcp servers", &harnessv1.Capabilities{LiveMcpServers: true}, Capabilities{LiveMcpServers: true}},
		{"cwd", &harnessv1.Capabilities{CwdEvents: true}, Capabilities{CwdEvents: true}},
		{"worktree", &harnessv1.Capabilities{WorktreeEvents: true}, Capabilities{WorktreeEvents: true}},
		{"tasks", &harnessv1.Capabilities{TaskEvents: true}, Capabilities{TaskEvents: true}},
		{"structured output", &harnessv1.Capabilities{StructuredOutput: true}, Capabilities{StructuredOutput: true}},
		{"project permission rules", &harnessv1.Capabilities{ProjectPermissionRules: true}, Capabilities{ProjectPermissionRules: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := New(Options{})
			tr.Hello(&harnessv1.Hello{Capabilities: tc.in}, t0)
			if got := tr.View(t0).Capabilities; !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("capabilities = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// IMM-2624: AgentModelChanged replaces the model AgentStarted reported, for
// that agent only; an empty model is invalid content and changes nothing.
func TestAgentModelChanged(t *testing.T) {
	model := func(id string, seq uint64, m string) *harnessv1.AgentEvent {
		e := base(id, seq)
		e.Kind = &harnessv1.AgentEvent_AgentModelChanged{AgentModelChanged: &harnessv1.AgentModelChanged{Model: m}}
		return e
	}
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), start("b", 1, "a", "tool-1"), model("b", 2, "claude-haiku-4-5"))
	v := tr.View(c.now())
	if got := v.Agent("b").Model; got != "claude-haiku-4-5" {
		t.Fatalf("b model = %q, want the corrected one", got)
	}
	if got := v.Agent("a").Model; got != "m" {
		t.Fatalf("a model = %q, want the parent's own model untouched", got)
	}
	if err := tr.Apply(model("b", 3, ""), c.now()); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("empty model: err = %v, want ErrInvalidEvent", err)
	}
	if got := tr.View(c.now()).Agent("b").Model; got != "claude-haiku-4-5" {
		t.Fatalf("after an empty model, b model = %q, want it kept", got)
	}
}

// IMM-2625: Retire removes a finished sub-agent now and keeps a snapshot
// that still lists it from bringing it back; it refuses what Sweep keeps.
func TestRetire(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c,
		start("main", 1, "", ""),
		start("failed", 1, "main", "t1"), finish("failed", 2, harnessv1.AgentState_FAILED, "boom"),
		start("kid", 1, "failed", "t2"), finish("kid", 2, harnessv1.AgentState_STOPPED, ""),
		start("live", 1, "main", "t3"), set("live", 2, working))

	for _, id := range []string{"main", "live"} {
		if err := tr.Retire(id); !errors.Is(err, ErrNotRetirable) {
			t.Errorf("Retire(%s) = %v, want ErrNotRetirable (a root, or not finished)", id, err)
		}
	}
	if err := tr.Retire("nope"); !errors.Is(err, ErrNoAgent) {
		t.Errorf("Retire(nope) = %v, want ErrNoAgent", err)
	}
	// A finished root stays: a session always lists its main agent.
	mustApply(t, tr, c, start("root2", 1, "", ""), finish("root2", 2, harnessv1.AgentState_STOPPED, ""))
	if err := tr.Retire("root2"); !errors.Is(err, ErrNotRetirable) {
		t.Errorf("Retire(finished root) = %v, want ErrNotRetirable", err)
	}
	// A finished agent above a running one stays.
	mustApply(t, tr, c, start("deep", 1, "kid", "t4"), set("deep", 2, working))
	if err := tr.Retire("failed"); !errors.Is(err, ErrNotRetirable) {
		t.Fatalf("Retire above a running descendant = %v, want ErrNotRetirable", err)
	}
	mustApply(t, tr, c, finish("deep", 3, harnessv1.AgentState_STOPPED, ""))

	if err := tr.Retire("failed"); err != nil {
		t.Fatalf("Retire(failed) = %v", err)
	}
	v := tr.View(c.now())
	for _, id := range []string{"failed", "kid", "deep"} {
		if v.Agent(id) != nil {
			t.Errorf("%s still in the view after Retire", id)
		}
	}
	if v.Agent("main") == nil || v.Agent("live") == nil {
		t.Fatalf("Retire removed an agent it should not have")
	}
	// A snapshot from the harness that still lists the dismissed agent does not bring it back.
	snap := &harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{
		{AgentId: "main", State: harnessv1.AgentState_IDLE, LastSeq: 1},
		{AgentId: "failed", ParentAgentId: "main", State: harnessv1.AgentState_FAILED, LastSeq: 2},
		{AgentId: "live", ParentAgentId: "main", State: harnessv1.AgentState_WORKING, LastSeq: 2},
	}}
	if err := tr.ApplySnapshot(snap, c.now()); err != nil {
		t.Fatal(err)
	}
	if tr.View(c.now()).Agent("failed") != nil {
		t.Errorf("a snapshot brought the dismissed agent back")
	}
}

// IMM-2636: one turn as the Claude harness reports it. The model call sets
// MODEL_CALL; while a tool is in flight the node reads TOOL and names the tool
// (the UI says "Running Bash" or "Waiting on <child>" from Tools, so the name
// and the call id are the contract); once it finishes the stored MODEL_CALL
// shows again, until the turn's IDLE clears it.
func TestActivityAcrossOneTurnNamesTheTool(t *testing.T) {
	tr, c := newTree(t)
	named := func(seq uint64, id, name string) *harnessv1.AgentEvent {
		e := toolStart("a", seq, id)
		e.GetToolStarted().Name = name
		return e
	}
	read := func() *Node { return tr.View(c.now()).Agent("a") }

	mustApply(t, tr, c, start("a", 1, "", ""), setAct("a", 2, working, modelCall))
	if n := read(); n.Activity != modelCall || len(n.Tools) != 0 {
		t.Fatalf("model call: activity %v tools %v, want MODEL_CALL and none", n.Activity, n.Tools)
	}
	mustApply(t, tr, c, named(3, "call-1", "Agent"))
	n := read()
	if n.State != working || n.Activity != harnessv1.Activity_ACTIVITY_TOOL || len(n.Tools) != 1 || n.Tools[0].Name != "Agent" || n.Tools[0].ID != "call-1" {
		t.Fatalf("tool: %v/%v tools %+v, want WORKING/TOOL with the Agent call call-1", n.State, n.Activity, n.Tools)
	}
	mustApply(t, tr, c, toolEnd("a", 4, "call-1", harnessv1.ToolStatus_SUCCEEDED))
	if n := read(); n.Activity != modelCall || len(n.Tools) != 0 {
		t.Fatalf("after the tool: activity %v tools %v, want MODEL_CALL and none", n.Activity, n.Tools)
	}
	mustApply(t, tr, c, set("a", 5, idle))
	if n := read(); n.State != idle || n.Activity != harnessv1.Activity_ACTIVITY_UNSPECIFIED {
		t.Fatalf("idle: %v/%v, want IDLE/UNSPECIFIED", n.State, n.Activity)
	}
}

// IMM-2926: BackgroundTasksChanged replaces the agent's live background
// tasks (the whole list, so an empty one clears them), for that agent only,
// and never moves its state.
func TestBackgroundTasksChanged(t *testing.T) {
	at := time.Unix(1700000000, 0).UTC()
	bg := func(id string, seq uint64, tasks ...*harnessv1.BackgroundTask) *harnessv1.AgentEvent {
		e := base(id, seq)
		e.Kind = &harnessv1.AgentEvent_BackgroundTasksChanged{BackgroundTasksChanged: &harnessv1.BackgroundTasksChanged{Tasks: tasks}}
		return e
	}
	shell := &harnessv1.BackgroundTask{TaskId: "t1", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL, Description: "gh pr checks --watch", StartedAt: timestamppb.New(at)}
	mon := &harnessv1.BackgroundTask{TaskId: "t2", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_MONITOR, Description: "tail"}
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), start("b", 1, "a", "tool-1"), bg("a", 2, shell, mon))
	v := tr.View(c.now())
	want := []BackgroundTask{
		{ID: "t1", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL, Description: "gh pr checks --watch", StartedAt: at},
		{ID: "t2", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_MONITOR, Description: "tail"},
	}
	if got := v.Agent("a").BackgroundTasks; !reflect.DeepEqual(got, want) {
		t.Fatalf("a tasks = %+v, want %+v", got, want)
	}
	if got := v.Agent("b").BackgroundTasks; len(got) != 0 {
		t.Fatalf("b tasks = %+v, want none: the list is per agent", got)
	}
	if v.Agent("a").Terminal || v.Agent("a").StoredState != harnessv1.AgentState_STARTING {
		t.Fatalf("a task list moved a's state: %v", v.Agent("a").StoredState)
	}
	// REPLACE: a later list is the whole list, and an empty one clears it.
	mustApply(t, tr, c, bg("a", 3, mon))
	if got := tr.View(c.now()).Agent("a").BackgroundTasks; len(got) != 1 || got[0].ID != "t2" {
		t.Fatalf("after a shorter list: %+v, want only t2", got)
	}
	mustApply(t, tr, c, bg("a", 4))
	if got := tr.View(c.now()).Agent("a").BackgroundTasks; len(got) != 0 {
		t.Fatalf("after an empty list: %+v, want none", got)
	}
	// A task with no id is invalid content and changes nothing.
	mustApply(t, tr, c, bg("a", 5, shell))
	if err := tr.Apply(bg("a", 6, &harnessv1.BackgroundTask{Description: "no id"}), c.now()); !errors.Is(err, ErrInvalidEvent) {
		t.Fatalf("task with no id: err = %v, want ErrInvalidEvent", err)
	}
	if got := tr.View(c.now()).Agent("a").BackgroundTasks; len(got) != 1 || got[0].ID != "t1" {
		t.Fatalf("after an invalid list: %+v, want t1 kept", got)
	}
}

// IMM-2926: a snapshot node carries the live background tasks (a client that
// connects late, or a harness that resyncs, sees them), a task with no id is
// dropped, and an older snapshot leaves the applied list alone.
func TestSnapshotCarriesBackgroundTasks(t *testing.T) {
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""))
	snap := &harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{
		AgentId: "a", State: working, LastSeq: 5,
		BackgroundTasks: []*harnessv1.BackgroundTask{
			{TaskId: "t1", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_WORKFLOW, Description: "wf"},
			{Description: "no id"},
		},
	}}}
	if err := tr.ApplySnapshot(snap, c.now()); err != nil {
		t.Fatal(err)
	}
	got := tr.View(c.now()).Agent("a").BackgroundTasks
	if len(got) != 1 || got[0].ID != "t1" || got[0].Kind != harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_WORKFLOW {
		t.Fatalf("after snapshot: %+v, want t1 as a workflow", got)
	}
	stale := &harnessv1.Snapshot{Agents: []*harnessv1.AgentNode{{AgentId: "a", State: working, LastSeq: 2}}}
	if err := tr.ApplySnapshot(stale, c.now()); err != nil {
		t.Fatal(err)
	}
	if got := tr.View(c.now()).Agent("a").BackgroundTasks; len(got) != 1 {
		t.Fatalf("an older snapshot changed the list: %+v", got)
	}
}

// IMM-2926: a LOST agent's tasks are unknowable and a finished agent has none;
// both read empty, and the list comes back with the harness.
func TestBackgroundTasksHiddenWhenLostOrFinished(t *testing.T) {
	bg := func(id string, seq uint64) *harnessv1.AgentEvent {
		e := base(id, seq)
		e.Kind = &harnessv1.AgentEvent_BackgroundTasksChanged{BackgroundTasksChanged: &harnessv1.BackgroundTasksChanged{
			Tasks: []*harnessv1.BackgroundTask{{TaskId: "t1", Description: "d"}}}}
		return e
	}
	tr, c := newTree(t)
	mustApply(t, tr, c, start("a", 1, "", ""), start("b", 1, "a", "tool-1"), bg("a", 2), bg("b", 2))
	if got := tr.View(c.now()).Agent("a").BackgroundTasks; len(got) != 1 {
		t.Fatalf("live: %+v", got)
	}
	c.advance(DefaultLivenessTimeout + time.Minute)
	v := tr.View(c.now())
	if !v.Lost || len(v.Agent("a").BackgroundTasks) != 0 || len(v.Agent("b").BackgroundTasks) != 0 {
		t.Fatalf("lost %v: a %+v b %+v, want none", v.Lost, v.Agent("a").BackgroundTasks, v.Agent("b").BackgroundTasks)
	}
	tr.Heartbeat(c.now())
	if got := tr.View(c.now()).Agent("a").BackgroundTasks; len(got) != 1 {
		t.Fatalf("after a heartbeat the tasks come back: %+v", got)
	}
	fin := base("b", 3)
	fin.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: harnessv1.AgentState_STOPPED}}
	mustApply(t, tr, c, fin)
	if got := tr.View(c.now()).Agent("b").BackgroundTasks; len(got) != 0 {
		t.Fatalf("a finished agent lists %+v, want none", got)
	}
}
