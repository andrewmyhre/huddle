package client

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
)

// call is one handler call a recorder saw: the Handlers field and its
// argument.
type handlerCall struct {
	field string
	arg   any
}

// recorder is Handlers with every field set, each appending its call.
func recorder(calls *[]handlerCall) Handlers {
	var h Handlers
	hv := reflect.ValueOf(&h).Elem()
	errNil := reflect.Zero(reflect.TypeFor[error]())
	for i := range hv.NumField() {
		name := hv.Type().Field(i).Name
		hv.Field(i).Set(reflect.MakeFunc(hv.Field(i).Type(), func(args []reflect.Value) []reflect.Value {
			*calls = append(*calls, handlerCall{name, args[0].Interface()})
			return []reflect.Value{errNil}
		}))
	}
	return h
}

// fieldOf is the Handlers field of a stored kind: agent_started is
// AgentStarted.
func fieldOf(kind string) string {
	var b strings.Builder
	for _, part := range strings.Split(kind, "_") {
		b.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return b.String()
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// devFixtures are real stored events, one per kind, read from the
// huddle-go-dev database's conversation_events on 2026-11-15 (every kind
// it has ever stored), received_at as the API formats it.
func devFixtures(t *testing.T) map[string]string {
	t.Helper()
	f, err := os.Open("testdata/dev-stored-events.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		var e struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			t.Fatal(err)
		}
		out[e.Kind] = sc.Text()
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// payloadString is a string field of a stored agent event's payload, for
// the long texts the table does not retype.
func payloadString(t *testing.T, fixture, kind, field string) string {
	t.Helper()
	var e struct {
		Event map[string]map[string]json.RawMessage `json:"event"`
	}
	if err := json.Unmarshal([]byte(fixture), &e); err != nil {
		t.Fatal(err)
	}
	var p map[string]any
	if err := json.Unmarshal(e.Event["agent_event"][kind], &p); err != nil {
		t.Fatal(err)
	}
	return p[field].(string)
}

type decodeCase struct {
	name    string
	fixture string
	// field is the Handlers field it must reach; want its argument.
	field string
	want  any
}

// am is the AgentMeta of a generated event at seq of agent.
func am(seq int64, agent, parent string) AgentMeta {
	return AgentMeta{EventMeta: EventMeta{Seq: seq, ReceivedAt: fixtureTime(seq)}, AgentID: agent, ParentAgentID: parent,
		AgentSeq: uint64(seq), At: harnessTime(seq)}
}

func decodeCases(t *testing.T) []decodeCase {
	dev := devFixtures(t)
	devMeta := func(seq int64, recv, at string, agentSeq uint64) AgentMeta {
		return AgentMeta{EventMeta: EventMeta{Seq: seq, ReceivedAt: mustTime(t, recv)}, AgentID: "main", AgentSeq: agentSeq, At: mustTime(t, at)}
	}
	gen := func(seq int64, kind string, set func(*harnessv1.AgentEvent)) string {
		return storedAgent(t, seq, kind, "sub-1", set)
	}
	value, err := structpb.NewValue(map[string]any{"risks": []any{map[string]any{"title": "late", "severity": 3}}})
	if err != nil {
		t.Fatal(err)
	}
	return []decodeCase{
		// Real stored events, from the dev database.
		{"dev agent_started", dev["agent_started"], "AgentStarted", AgentStarted{
			AgentMeta: devMeta(2, "2026-11-13T12:08:00.357009Z", "2026-11-13T12:08:00.353Z", 1),
			Name:      "main", Model: "claude-opus-5-5", Provider: "anthropic", SessionID: "154c76a4-3a84-4d60-96a9-6a17f1e5debd"}},
		{"dev heartbeat", dev["heartbeat"], "Heartbeat", Heartbeat{
			EventMeta: EventMeta{Seq: 333, ReceivedAt: mustTime(t, "2026-11-13T12:23:39.008436Z")}, SentAt: mustTime(t, "2026-11-13T12:23:39.007Z")}},
		{"repo_clone event", `{"seq":9,"received_at":"2026-11-13T12:23:39.008436Z","kind":"repo_clone","event":{"repo_clone":{"repository":"acme/widgets","path":"/repos/widgets","status":"failed","reason":"auth required"}}}`,
			"RepoCloneReport", RepoCloneReport{EventMeta: EventMeta{Seq: 9, ReceivedAt: mustTime(t, "2026-11-13T12:23:39.008436Z")},
				Repository: "acme/widgets", Path: "/repos/widgets", Status: "failed", Reason: "auth required"}},
		{"dev hello", dev["hello"], "Hello", Hello{
			EventMeta: EventMeta{Seq: 1, ReceivedAt: mustTime(t, "2026-11-12T23:23:22.204154Z")},
			HarnessID: "1tDC8OBM2b4DlA85b1xzMA", HarnessKind: "claude-agent-sdk", HarnessVersion: "0.3.322",
			Capabilities: Capabilities{
				SubagentTools: true, SubagentState: true, ExactParentLinks: true, AgentModel: true, AgentProvider: true,
				HookNames: []string{"PreToolUse", "PostToolUse", "PostToolUseFailure", "PostToolBatch", "Notification", "UserPromptSubmit",
					"SessionStart", "SessionEnd", "Stop", "StopFailure", "SubagentStart", "SubagentStop", "PreCompact", "PostCompact",
					"PermissionRequest", "PermissionDenied", "CwdChanged", "TaskCreated", "TaskCompleted"},
				AllowedTools: []string{"Read", "ToolSearch", "Skill", "ReportFindings", "Task", "Agent", "TaskStop", "ListAgents",
					"SendMessage", "EnterPlanMode", "ExitPlanMode"},
			}}},
		{"dev hook", dev["hook"], "Hook", Hook{
			AgentMeta: devMeta(312, "2026-11-12T23:38:14.809812Z", "2026-11-12T23:38:14.808Z", 14),
			Name:      "Stop", Source: "HOOK_SOURCE_HOOK", Category: "HOOK_CATEGORY_TURN",
			PayloadJSON: payloadString(t, dev["hook"], "hook", "payload_json")}},
		{"dev message", dev["message"], "Message", Message{
			AgentMeta: devMeta(311, "2026-11-12T23:38:14.788959Z", "2026-11-12T23:38:14.786Z", 13),
			Text:      payloadString(t, dev["message"], "message", "text")}},
		{"dev provider_error", dev["provider_error"], "ProviderError", ProviderError{
			AgentMeta: devMeta(126, "2026-11-12T23:29:22.957682Z", "2026-11-12T23:29:22.955Z", 5),
			Kind:      "unknown", Attempt: 1, Message: "unknown, no HTTP response; retry 1 of 10 in 574 ms",
			Retrying: true, MaxRetries: 10, RetryDelayMS: 574}},
		{"dev state_changed", dev["state_changed"], "StateChanged", StateChanged{
			AgentMeta: devMeta(314, "2026-11-12T23:38:14.821344Z", "2026-11-12T23:38:14.820Z", 16), State: "IDLE"}},
		{"dev tool_finished", dev["tool_finished"], "ToolFinished", ToolFinished{
			AgentMeta: devMeta(27, "2026-11-13T12:08:36.733616Z", "2026-11-13T12:08:36.730Z", 14),
			Error:     "Huddle denies tools until permission prompts land (Phase 4c)", Status: "DENIED",
			ToolCallID: "toolu_015UJPr37PHoXzp3iFPh2m76"}},
		{"dev tool_started", dev["tool_started"], "ToolStarted", ToolStarted{
			AgentMeta: devMeta(25, "2026-11-13T12:08:36.723728Z", "2026-11-13T12:08:36.721Z", 12),
			Name:      "Bash", ToolCallID: "toolu_015UJPr37PHoXzp3iFPh2m76",
			InputSummary: `{"command":"ls -la /workspace","description":"List files in working directory"}`}},
		{"dev turn_completed", dev["turn_completed"], "TurnCompleted", TurnCompleted{
			AgentMeta: devMeta(313, "2026-11-12T23:38:14.821096Z", "2026-11-12T23:38:14.820Z", 15),
			Success:   true, TurnID: "turn-2", PromptID: "conv-e7157b29-6212-4ca9-a721-74d6b5cabf18-2"}},
		{"dev turn_started", dev["turn_started"], "TurnStarted", TurnStarted{
			AgentMeta: devMeta(309, "2026-11-12T23:38:14.787576Z", "2026-11-12T23:38:14.786Z", 11),
			TurnID:    "turn-2", PromptID: "conv-e7157b29-6212-4ca9-a721-74d6b5cabf18-2"}},

		// The kinds the dev database has never stored, through the
		// server's own encoder (protojson with proto names, as
		// sessionRun.record stores them).
		{"structured turn_completed", gen(5, "turn_completed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{
				TurnId: "turn-1", PromptId: "conv-x-1", Success: true, StructuredOutput: value}}
		}), "TurnCompleted", TurnCompleted{AgentMeta: am(5, "sub-1", ""), TurnID: "turn-1", PromptID: "conv-x-1", Success: true,
			StructuredOutput: json.RawMessage(`{"risks":[{"severity":3,"title":"late"}]}`)}},
		{"failed structured turn_completed", gen(5, "turn_completed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: &harnessv1.TurnCompleted{
				TurnId: "turn-1", PromptId: "conv-x-1", Error: "the turn asked for structured output, but the harness gave none",
				Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_INVALID}}
		}), "TurnCompleted", TurnCompleted{AgentMeta: am(5, "sub-1", ""), TurnID: "turn-1", PromptID: "conv-x-1",
			Error: "the turn asked for structured output, but the harness gave none", Failure: FailureStructuredOutputInvalid}},
		{"agent_finished", gen(6, "agent_finished", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: &harnessv1.AgentFinished{State: harnessv1.AgentState_FAILED, Error: "exit 1"}}
		}), "AgentFinished", AgentFinished{AgentMeta: am(6, "sub-1", ""), State: "FAILED", Error: "exit 1"}},
		{"compaction", gen(7, "compaction", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Compaction{Compaction: &harnessv1.Compaction{
				Phase: harnessv1.CompactionPhase_COMPACTION_PHASE_STARTED, Trigger: harnessv1.CompactionTrigger_COMPACTION_TRIGGER_AUTO}}
		}), "Compaction", Compaction{AgentMeta: am(7, "sub-1", ""), Phase: "COMPACTION_PHASE_STARTED", Trigger: "COMPACTION_TRIGGER_AUTO"}},
		{"workspace_changed", gen(8, "workspace_changed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_WorkspaceChanged{WorkspaceChanged: &harnessv1.WorkspaceChanged{
				Cwd: "/workspace/api", WorktreePath: "/workspace/.claude/worktrees/a1", WorktreeRemoved: true}}
		}), "WorkspaceChanged", WorkspaceChanged{AgentMeta: am(8, "sub-1", ""), Cwd: "/workspace/api",
			WorktreePath: "/workspace/.claude/worktrees/a1", WorktreeRemoved: true}},
		{"task_updated", gen(9, "task_updated", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_TaskUpdated{TaskUpdated: &harnessv1.TaskUpdated{
				TaskId: "3", Subject: "Write the tests", Status: harnessv1.TaskStatus_TASK_STATUS_IN_PROGRESS}}
		}), "TaskUpdated", TaskUpdated{AgentMeta: am(9, "sub-1", ""), TaskID: "3", Subject: "Write the tests", Status: "TASK_STATUS_IN_PROGRESS"}},
		{"progress", gen(10, "progress", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Progress{Progress: &harnessv1.Progress{Summary: "Reading the plan", LastTool: "Read"}}
		}), "Progress", Progress{AgentMeta: am(10, "sub-1", ""), Summary: "Reading the plan", LastTool: "Read"}},
		{"usage", gen(11, "usage", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Usage{Usage: &harnessv1.Usage{InputTokens: 12000, OutputTokens: 345, CacheReadTokens: 9000,
				CacheWriteTokens: 2000, CostUsd: 0.0425, Model: "claude-opus-5-5", TurnId: "turn-1"}}
		}), "Usage", Usage{AgentMeta: am(11, "sub-1", ""), InputTokens: 12000, OutputTokens: 345, CacheReadTokens: 9000,
			CacheWriteTokens: 2000, CostUSD: 0.0425, Model: "claude-opus-5-5", TurnID: "turn-1"}},
		{"permission_requested", gen(12, "permission_requested", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: &harnessv1.PermissionRequested{
				RequestId: "req-1", ToolCallId: "toolu_1", ToolName: "Bash", InputJson: `{"command":"rm -rf build"}`,
				Suggestions: []*harnessv1.PermissionSuggestion{{Allow: true, Rule: "Bash(rm:*)", SuggestionId: "s1", ToolName: "Bash", RuleContent: "rm:*"}}, InputTruncated: true,
				TargetRealPath: "/work/build", CwdRealPath: "/work"}}
		}), "PermissionRequested", PermissionRequested{AgentMeta: am(12, "sub-1", ""), RequestID: "req-1", ToolCallID: "toolu_1",
			ToolName: "Bash", InputJSON: `{"command":"rm -rf build"}`,
			Suggestions: []PermissionSuggestion{{Allow: true, Rule: "Bash(rm:*)", SuggestionID: "s1", ToolName: "Bash", RuleContent: "rm:*"}}, InputTruncated: true,
			TargetRealPath: "/work/build", CwdRealPath: "/work"}},
		{"permission_resolved", gen(13, "permission_resolved", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_PermissionResolved{PermissionResolved: &harnessv1.PermissionResolved{
				RequestId: "req-1", Outcome: harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED,
				AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_RULE, Rule: "Bash(rm:*)"}}
		}), "PermissionResolved", PermissionResolved{AgentMeta: am(13, "sub-1", ""), RequestID: "req-1",
			Outcome: "PERMISSION_OUTCOME_DENIED", AnsweredBy: "PERMISSION_ANSWERER_RULE", Rule: "Bash(rm:*)"}},
		{"thought", gen(14, "thought", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Thought{Thought: &harnessv1.Thought{Text: "The plan has three risks."}}
		}), "Thought", Thought{AgentMeta: am(14, "sub-1", ""), Text: "The plan has three risks."}},
		{"question_asked", gen(15, "question_asked", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: &harnessv1.QuestionAsked{
				RequestId: "q-1", ToolCallId: "toolu_2", Questions: []*harnessv1.Question{{Question: "Which database?", Header: "Database",
					MultiSelect: true, Options: []*harnessv1.QuestionOption{{Label: "Postgres", Description: "the default"}}}}}}
		}), "QuestionAsked", QuestionAsked{AgentMeta: am(15, "sub-1", ""), RequestID: "q-1", ToolCallID: "toolu_2",
			Questions: []Question{{Question: "Which database?", Header: "Database", MultiSelect: true,
				Options: []QuestionOption{{Label: "Postgres", Description: "the default"}}}}}},
		{"question_answered", gen(16, "question_answered", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_QuestionAnswered{QuestionAnswered: &harnessv1.QuestionAnswered{
				RequestId: "q-1", Outcome: harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED,
				Answers: []*harnessv1.QuestionResponse{{Question: "Which database?", Selected: []string{"Postgres"}, Custom: "v18",
					Discuss: true, Answer: "Postgres, v18"}},
				AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON, Answerer: "sub-1"}}
		}), "QuestionAnswered", QuestionAnswered{AgentMeta: am(16, "sub-1", ""), RequestID: "q-1", Outcome: "QUESTION_OUTCOME_ANSWERED",
			Answers: []QuestionResponse{{Question: "Which database?", Selected: []string{"Postgres"}, Custom: "v18", Discuss: true,
				Answer: "Postgres, v18"}}, AnsweredBy: "PERMISSION_ANSWERER_PERSON", Answerer: "sub-1"}},
		{"manual compaction with its request (IMM-2455)", gen(42, "compaction", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Compaction{Compaction: &harnessv1.Compaction{
				Phase: harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED, Trigger: harnessv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL,
				RequestId: "c-1", Error: "Not enough messages to compact."}}
		}), "Compaction", Compaction{AgentMeta: am(42, "sub-1", ""), Phase: "COMPACTION_PHASE_FINISHED", Trigger: "COMPACTION_TRIGGER_MANUAL",
			RequestID: "c-1", Error: "Not enough messages to compact."}},
		{"context_usage", gen(43, "context_usage", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ContextUsage{ContextUsage: &harnessv1.ContextUsage{UsedTokens: 41000, WindowTokens: 200000,
				Estimated: true, Model: "claude-sonnet-4-6"}}
		}), "ContextUsage", ContextUsage{AgentMeta: am(43, "sub-1", ""), UsedTokens: 41000, WindowTokens: 200000, Estimated: true,
			Model: "claude-sonnet-4-6"}},
		{"agent_model_changed", gen(44, "agent_model_changed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_AgentModelChanged{AgentModelChanged: &harnessv1.AgentModelChanged{Model: "claude-haiku-4-5"}}
		}), "AgentModelChanged", AgentModelChanged{AgentMeta: am(44, "sub-1", ""), Model: "claude-haiku-4-5"}},
		{"background_tasks_changed", gen(45, "background_tasks_changed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_BackgroundTasksChanged{BackgroundTasksChanged: &harnessv1.BackgroundTasksChanged{Tasks: []*harnessv1.BackgroundTask{
				{TaskId: "bf6x", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL, Description: "gh pr checks --watch",
					StartedAt: timestamppb.New(harnessTime(30))}}}}
		}), "BackgroundTasksChanged", BackgroundTasksChanged{AgentMeta: am(45, "sub-1", ""), Tasks: []BackgroundTask{
			{TaskID: "bf6x", Kind: "BACKGROUND_TASK_KIND_SHELL", Description: "gh pr checks --watch", StartedAt: harnessTime(30)}}}},
		{"prompt_consumed", gen(41, "prompt_consumed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_PromptConsumed{PromptConsumed: &harnessv1.PromptConsumed{PromptId: "conv-1-2"}}
		}), "PromptConsumed", PromptConsumed{AgentMeta: am(41, "sub-1", ""), PromptID: "conv-1-2"}},
		{"hook with every field", gen(17, "hook", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_Hook{Hook: &harnessv1.Hook{Name: "PostToolUseFailure", PayloadJson: `{"a":1}`, Truncated: true,
				Category: harnessv1.HookCategory_HOOK_CATEGORY_TOOL, Source: harnessv1.HookSource_HOOK_SOURCE_STREAM, TurnId: "turn-1",
				ToolCallId: "toolu_3", ToolName: "Edit", SdkAgentId: "a77", Error: "no such file"}}
		}), "Hook", Hook{AgentMeta: am(17, "sub-1", ""), Name: "PostToolUseFailure", PayloadJSON: `{"a":1}`, Truncated: true,
			Category: "HOOK_CATEGORY_TOOL", Source: "HOOK_SOURCE_STREAM", TurnID: "turn-1", ToolCallID: "toolu_3", ToolName: "Edit",
			SDKAgentID: "a77", Error: "no such file"}},
		{"provider_error with a status", gen(18, "provider_error", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_ProviderError{ProviderError: &harnessv1.ProviderError{StatusCode: 429, Kind: "rate_limit",
				Message: "429 rate limited"}}
		}), "ProviderError", ProviderError{AgentMeta: am(18, "sub-1", ""), StatusCode: 429, Kind: "rate_limit", Message: "429 rate limited"}},
		{"sub-agent agent_started", gen(19, "agent_started", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: &harnessv1.AgentStarted{ParentAgentId: "main",
				ParentToolCallId: "toolu_4", Name: "counter", Model: "gpt-oss:20b", Provider: "ollama", Background: true, SessionId: "s-2"}}
		}), "AgentStarted", AgentStarted{AgentMeta: am(19, "sub-1", "main"), ParentToolCallID: "toolu_4", Name: "counter",
			Model: "gpt-oss:20b", Provider: "ollama", Background: true, SessionID: "s-2"}},
		{"state_changed with activity", gen(20, "state_changed", func(e *harnessv1.AgentEvent) {
			e.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: &harnessv1.StateChanged{State: harnessv1.AgentState_WORKING,
				Reason: "tool", Activity: harnessv1.Activity_ACTIVITY_TOOL}}
		}), "StateChanged", StateChanged{AgentMeta: am(20, "sub-1", ""), State: "WORKING", Reason: "tool", Activity: "ACTIVITY_TOOL"}},
		{"snapshot", stored(t, 21, "snapshot", &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Snapshot{Snapshot: &harnessv1.Snapshot{
			RequestId: "snap-1", TakenAt: timestamppb.New(harnessTime(21)),
			Agents: []*harnessv1.AgentNode{{AgentId: "sub-1", ParentAgentId: "main", ParentToolCallId: "toolu_4", Name: "counter",
				Model: "gpt-oss:20b", Provider: "ollama", State: harnessv1.AgentState_AWAITING_PERMISSION,
				ToolsInFlight: []*harnessv1.ToolCall{{ToolCallId: "toolu_1", Name: "Bash", Status: harnessv1.ToolStatus_RUNNING,
					StartedAt: timestamppb.New(harnessTime(12))}},
				LastSeq: 9876543210, UpdatedAt: timestamppb.New(harnessTime(20)), SessionId: "s-2", Background: true,
				Activity: harnessv1.Activity_ACTIVITY_TOOL, Cwd: "/workspace", WorktreePath: "/wt",
				Tasks:              []*harnessv1.Task{{TaskId: "3", Subject: "Write the tests", Status: harnessv1.TaskStatus_TASK_STATUS_PENDING}},
				PendingPermissions: []*harnessv1.PermissionRequested{{RequestId: "req-1", ToolName: "Bash"}},
				PendingQuestions:   []*harnessv1.QuestionAsked{{RequestId: "q-1", Questions: []*harnessv1.Question{{Question: "Which?"}}}},
				BackgroundTasks:    []*harnessv1.BackgroundTask{{TaskId: "bf6x", Kind: harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_MONITOR, Description: "tail", StartedAt: timestamppb.New(harnessTime(31))}},
			}}}}}),
			"Snapshot", Snapshot{EventMeta: EventMeta{Seq: 21, ReceivedAt: fixtureTime(21)}, RequestID: "snap-1", TakenAt: harnessTime(21),
				Agents: []SnapshotAgent{{AgentID: "sub-1", ParentAgentID: "main", ParentToolCallID: "toolu_4", Name: "counter",
					Model: "gpt-oss:20b", Provider: "ollama", State: "AWAITING_PERMISSION",
					ToolsInFlight: []SnapshotTool{{ToolCallID: "toolu_1", Name: "Bash", Status: "RUNNING", StartedAt: harnessTime(12)}},
					LastSeq:       9876543210, UpdatedAt: harnessTime(20), SessionID: "s-2", Background: true, Activity: "ACTIVITY_TOOL",
					Cwd: "/workspace", WorktreePath: "/wt",
					Tasks:              []SnapshotTask{{TaskID: "3", Subject: "Write the tests", Status: "TASK_STATUS_PENDING"}},
					PendingPermissions: []PermissionRequested{{RequestID: "req-1", ToolName: "Bash"}},
					PendingQuestions:   []QuestionAsked{{RequestID: "q-1", Questions: []Question{{Question: "Which?"}}}},
					BackgroundTasks:    []BackgroundTask{{TaskID: "bf6x", Kind: "BACKGROUND_TASK_KIND_MONITOR", Description: "tail", StartedAt: harnessTime(31)}},
				}}}},
	}
}

// TestWatchDecodesEveryKind: each stored event reaches exactly its own
// Handlers field, decoded to its typed struct with the common fields, and
// then Any with the event as ListEvents answers it. A sub-agent's parent
// comes from its own AgentStarted's payload, so it is the only case with
// a ParentAgentID.
func TestWatchDecodesEveryKind(t *testing.T) {
	for _, tc := range decodeCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			s := &watchServer{events: []string{tc.fixture}, statuses: []string{"stopped"}}
			c := s.client(t)
			var calls []handlerCall
			if err := c.Watch(boundedCtx(t), testProject, testConv, recorder(&calls)); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 2 {
				t.Fatalf("calls = %+v, want %s then Any", calls, tc.field)
			}
			if calls[0].field != tc.field {
				t.Errorf("first call to %s, want %s", calls[0].field, tc.field)
			}
			if !reflect.DeepEqual(calls[0].arg, tc.want) {
				t.Errorf("decoded\n %#v\nwant\n %#v", calls[0].arg, tc.want)
			}
			any, ok := calls[1].arg.(Event)
			if calls[1].field != "Any" || !ok {
				t.Fatalf("second call %s(%T), want Any(Event)", calls[1].field, calls[1].arg)
			}
			var want Event
			if err := json.Unmarshal([]byte(tc.fixture), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(any, want) {
				t.Errorf("Any got %+v, want the event as ListEvents decodes it %+v", any, want)
			}
		})
	}
}

// TestDecodeCasesCoverEveryKind: the table above holds every kind a
// stored event can have, so a kind added to the proto without a fixture
// fails here.
func TestDecodeCasesCoverEveryKind(t *testing.T) {
	have := map[string]bool{}
	for _, tc := range decodeCases(t) {
		have[tc.field] = true
	}
	for _, kind := range protoKinds() {
		if !have[fieldOf(kind)] {
			t.Errorf("no decode case for %s", kind)
		}
	}
}

// protoKinds are the stored event kinds harness.proto defines: each
// FromHarness msg but agent_event, and each AgentEvent kind. The server
// files a stored event under its proto field name (labEventKind).
func protoKinds() []string {
	var out []string
	add := func(md protoreflect.MessageDescriptor, oneof string, skip string) {
		fields := md.Oneofs().ByName(protoreflect.Name(oneof)).Fields()
		for i := range fields.Len() {
			// A DispatchRequested (IMM-2653) and a DispatchCancel (IMM-2659) and a DispatchDetach (IMM-3096) and the agent requests (IMM-3097) are never stored: the server
			// serves it and the child's session holds its prompt. Nor is
			// a WorktreeReport (IMM-2656): it becomes a notice and part of
			// the dispatch result.
			// Nor is a BranchReport (IMM-2952): the server keeps the latest
			// per session (session_branches) and stores no event.
			// Nor are the MCP proxy requests (IMM-2675): the server proxies
			// them to the remote server and answers on the stream.
			// Nor are LoginUrl and LoginResult (IMM-2961): they come from a
			// claude-login launch, which is no session, and the login relay
			// (server/claudelogin.go) consumes them.
			// Nor is a GoalOutcome (IMM-3058): it is recorded on the session's
			// goal and noticed, and stored as no event. Nor a GoalProposal
			// (IMM-3060): it is kept as the pending proposal and noticed.
			if name := string(fields.Get(i).Name()); name != skip && name != "dispatch_requested" && name != "dispatch_cancel" && name != "dispatch_detach" && name != "list_agents_requested" && name != "read_agent_requested" && name != "stop_agent_requested" && name != "worktree_report" && name != "branch_report" &&
				name != "mcp_list_tools" && name != "mcp_call_tool" && name != "mcp_cancel" && name != "skill_fetch" && name != "skills_loaded" &&
				name != "login_url" && name != "login_result" && name != "goal_outcome" && name != "goal_proposal" {
				out = append(out, name)
			}
		}
	}
	add((&harnessv1.FromHarness{}).ProtoReflect().Descriptor(), "msg", "agent_event")
	add((&harnessv1.AgentEvent{}).ProtoReflect().Descriptor(), "kind", "")
	return out
}

// TestHandlersCoverEveryProtoKind: every kind of harness.proto has a
// Handlers field taking its own typed struct, and every Handlers field
// but Any is a proto kind, so the proto and the client cannot drift apart
// silently.
func TestHandlersCoverEveryProtoKind(t *testing.T) {
	ht := reflect.TypeFor[Handlers]()
	kinds := protoKinds()
	if len(kinds) != 28 {
		t.Errorf("%d proto kinds, the client knows 28: %v", len(kinds), kinds)
	}
	fromProto := map[string]bool{}
	for _, kind := range kinds {
		name := fieldOf(kind)
		fromProto[name] = true
		f, ok := ht.FieldByName(name)
		if !ok {
			t.Errorf("Handlers has no %s field for kind %s", name, kind)
			continue
		}
		if f.Type.Kind() != reflect.Func || f.Type.NumIn() != 1 || f.Type.In(0).Name() != name ||
			f.Type.NumOut() != 1 || f.Type.Out(0) != reflect.TypeFor[error]() {
			t.Errorf("Handlers.%s is %s, want func(%s) error", name, f.Type, name)
		}
	}
	for i := range ht.NumField() {
		if name := ht.Field(i).Name; name != "Any" && !fromProto[name] {
			t.Errorf("Handlers.%s is no proto kind", name)
		}
	}
}

// TestDecodeTurnStructured: a succeeded structured turn decodes, null
// included; a failed one is a *TurnFailedError with its reason; an
// unstructured one is ErrNotStructured.
func TestDecodeTurnStructured(t *testing.T) {
	type risks struct {
		Risks []struct{ Title string } `json:"risks"`
	}
	got, err := DecodeTurnStructured[risks](TurnCompleted{Success: true, StructuredOutput: json.RawMessage(`{"risks":[{"title":"late"}]}`)})
	if err != nil || len(got.Risks) != 1 || got.Risks[0].Title != "late" {
		t.Errorf("decoded %+v, %v", got, err)
	}
	p, err := DecodeTurnStructured[*risks](TurnCompleted{Success: true, StructuredOutput: json.RawMessage(`null`)})
	if err != nil || p != nil {
		t.Errorf("null decoded %+v, %v, want nil, nil", p, err)
	}
	_, err = DecodeTurnStructured[risks](TurnCompleted{Error: "gave up", Failure: FailureStructuredOutputRetries,
		StructuredOutput: json.RawMessage(`{}`)})
	var tf *TurnFailedError
	if !errors.As(err, &tf) || tf.Failure != FailureStructuredOutputRetries || tf.Reason != "gave up" {
		t.Errorf("failed turn: %v, want a TurnFailedError with its failure and reason", err)
	}
	if _, err := DecodeTurnStructured[risks](TurnCompleted{Success: true}); err != ErrNotStructured {
		t.Errorf("unstructured turn: %v, want ErrNotStructured", err)
	}
	if _, err := DecodeTurnStructured[risks](TurnCompleted{Success: true, StructuredOutput: json.RawMessage(`[1]`)}); err == nil {
		t.Error("a value of another shape decoded without error")
	}
}
