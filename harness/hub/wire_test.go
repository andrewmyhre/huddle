// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Wire fixtures for the harness protocol. TestWireFixtures owns the .bin
// files in testdata/wire: each one is the deterministic proto.Marshal of the
// message with the same name in wireFixtures below. Run with -update to
// rewrite them after changing the values.
//
// The TypeScript harness owns the ts-<name>.bin files: it writes them with
// node --experimental-strip-types harnesses/claude/scripts/write-wire.ts and
// asserts on them in harnesses/claude/src/wire.test.ts. TestWireFromTypeScript
// reads those files and proves the two runtimes agree: every ts-<name>.bin must
// unmarshal into the exact same message as the Go fixture.
//
// Keep the values here and in harnesses/claude/scripts/write-wire.ts in sync;
// the pair of tests only passes while both sides build identical messages.

package hub

import (
	"bytes"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	harnessv1 "github.com/andrewmyhre/huddle/harness/gen/harnessv1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var updateWireFixtures = flag.Bool("update", false, "write the testdata/wire/<name>.bin fixtures and skip the comparisons")

const wireDir = "testdata/wire"

// fixedAt is the only timestamp the fixtures use. It carries nanos so a
// codec that truncates sub-second precision cannot pass unnoticed.
var fixedAt = timestamppb.New(time.Unix(1700000000, 5))

func newAgentEvent(seq uint64, kind proto.Message) *harnessv1.FromHarness {
	ev := &harnessv1.AgentEvent{AgentId: "agent-1", Seq: seq, At: fixedAt}
	switch k := kind.(type) {
	case *harnessv1.AgentStarted:
		ev.Kind = &harnessv1.AgentEvent_AgentStarted{AgentStarted: k}
	case *harnessv1.StateChanged:
		ev.Kind = &harnessv1.AgentEvent_StateChanged{StateChanged: k}
	case *harnessv1.ToolStarted:
		ev.Kind = &harnessv1.AgentEvent_ToolStarted{ToolStarted: k}
	case *harnessv1.ToolFinished:
		ev.Kind = &harnessv1.AgentEvent_ToolFinished{ToolFinished: k}
	case *harnessv1.TurnStarted:
		ev.Kind = &harnessv1.AgentEvent_TurnStarted{TurnStarted: k}
	case *harnessv1.TurnCompleted:
		ev.Kind = &harnessv1.AgentEvent_TurnCompleted{TurnCompleted: k}
	case *harnessv1.Message:
		ev.Kind = &harnessv1.AgentEvent_Message{Message: k}
	case *harnessv1.AgentFinished:
		ev.Kind = &harnessv1.AgentEvent_AgentFinished{AgentFinished: k}
	case *harnessv1.Hook:
		ev.Kind = &harnessv1.AgentEvent_Hook{Hook: k}
	case *harnessv1.ProviderError:
		ev.Kind = &harnessv1.AgentEvent_ProviderError{ProviderError: k}
	case *harnessv1.Compaction:
		ev.Kind = &harnessv1.AgentEvent_Compaction{Compaction: k}
	case *harnessv1.WorkspaceChanged:
		ev.Kind = &harnessv1.AgentEvent_WorkspaceChanged{WorkspaceChanged: k}
	case *harnessv1.TaskUpdated:
		ev.Kind = &harnessv1.AgentEvent_TaskUpdated{TaskUpdated: k}
	case *harnessv1.Progress:
		ev.Kind = &harnessv1.AgentEvent_Progress{Progress: k}
	case *harnessv1.Usage:
		ev.Kind = &harnessv1.AgentEvent_Usage{Usage: k}
	case *harnessv1.PermissionRequested:
		ev.Kind = &harnessv1.AgentEvent_PermissionRequested{PermissionRequested: k}
	case *harnessv1.PermissionResolved:
		ev.Kind = &harnessv1.AgentEvent_PermissionResolved{PermissionResolved: k}
	case *harnessv1.Thought:
		ev.Kind = &harnessv1.AgentEvent_Thought{Thought: k}
	case *harnessv1.QuestionAsked:
		ev.Kind = &harnessv1.AgentEvent_QuestionAsked{QuestionAsked: k}
	case *harnessv1.QuestionAnswered:
		ev.Kind = &harnessv1.AgentEvent_QuestionAnswered{QuestionAnswered: k}
	case *harnessv1.PromptConsumed:
		ev.Kind = &harnessv1.AgentEvent_PromptConsumed{PromptConsumed: k}
	case *harnessv1.AgentModelChanged:
		ev.Kind = &harnessv1.AgentEvent_AgentModelChanged{AgentModelChanged: k}
	case *harnessv1.BackgroundTasksChanged:
		ev.Kind = &harnessv1.AgentEvent_BackgroundTasksChanged{BackgroundTasksChanged: k}
	case *harnessv1.ContextUsage:
		ev.Kind = &harnessv1.AgentEvent_ContextUsage{ContextUsage: k}
	default:
		panic(fmt.Sprintf("wire_fixtures: unknown AgentEvent kind %T", kind))
	}
	return &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_AgentEvent{AgentEvent: ev}}
}

// wireFixtures is the single source of truth for the wire fixture values.
// Names are the file stems in testdata/wire.
// trueV is the address of true, for an optional bool field.
var trueV = true

// falseV is the address of false: an explicit false is on the wire for an
// optional bool, where a plain proto3 false is not.
var falseV = false

func wireFixtures() map[string]proto.Message {
	return map[string]proto.Message{
		"hello": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Hello{Hello: &harnessv1.Hello{
			HarnessId:      "claude-code",
			HarnessKind:    "claude-agent-sdk",
			HarnessVersion: "2.1.60",
			Capabilities: &harnessv1.Capabilities{
				SubagentTools:             true,
				SubagentState:             true,
				ExactParentLinks:          true,
				PermissionRequests:        true,
				AgentModel:                true,
				AgentProvider:             true,
				HookNames:                 []string{"PreToolUse", "Stop"},
				ModelCallActivity:         true,
				AllowedTools:              []string{"Read", "Task"},
				CompactionEvents:          true,
				CwdEvents:                 true,
				WorktreeEvents:            true,
				TaskEvents:                true,
				ProgressEvents:            true,
				UsageEvents:               true,
				UsagePerAgent:             true,
				ThoughtEvents:             true,
				QuestionRequests:          true,
				StructuredOutput:          true,
				Unattended:                true,
				PromptConsumed:            true,
				FreshTurns:                true,
				Temperature:               true,
				InterruptTurn:             true,
				ProjectPermissionRules:    true,
				LiveMcpServers:            true,
				LiveSessionContext:        true,
				RepoClones:                true,
				SessionGoal:               true,
				DispatchBackgroundDefault: true,
				CompactContext:            true,
				ContextUsageEvents:        true,
				InlineMediaTypes:          []string{"image/png", "application/pdf"},
				AttachmentFiles:           true,
			},
		}}},
		"event-agent-started": newAgentEvent(1, &harnessv1.AgentStarted{
			ParentAgentId:    "agent-0",
			ParentToolCallId: "call_0",
			Name:             "main",
			Model:            "opus-4-8",
			Provider:         "anthropic",
			Background:       true,
			SessionId:        "sess-1",
		}),
		"event-state-changed": newAgentEvent(2, &harnessv1.StateChanged{
			State:    harnessv1.AgentState_AWAITING_PERMISSION,
			Reason:   "tool permission",
			Activity: harnessv1.Activity_ACTIVITY_TOOL,
		}),
		"event-tool-started": newAgentEvent(3, &harnessv1.ToolStarted{
			ToolCallId:     "call_1",
			Name:           "Write",
			InputSummary:   "wrote src/x.ts",
			InputJson:      `{"file_path":"src/x.ts"}`,
			InputTruncated: true,
		}),
		"event-tool-finished": newAgentEvent(4, &harnessv1.ToolFinished{
			ToolCallId:      "call_1",
			Status:          harnessv1.ToolStatus_DENIED,
			Error:           "denied by policy",
			Output:          "wrote 12 bytes",
			OutputTruncated: true,
		}),
		"event-turn-started": newAgentEvent(5, &harnessv1.TurnStarted{
			TurnId:   "turn-1",
			PromptId: "prompt-1",
		}),
		"event-turn-completed": newAgentEvent(6, &harnessv1.TurnCompleted{
			TurnId:   "turn-1",
			PromptId: "prompt-1",
			Success:  true,
			Error:    "partial output",
			// IMM-2191. One key each, so Go's sorted map order and the
			// TypeScript side's insertion order cannot differ.
			StructuredOutput: structpb.NewStructValue(&structpb.Struct{Fields: map[string]*structpb.Value{
				"answer": structpb.NewStringValue("yes"),
			}}),
			Failure: harnessv1.TurnFailure_TURN_FAILURE_STRUCTURED_OUTPUT_RETRIES,
			// IMM-2452. Huddle sets it on the stored event only; the fixture
			// carries it so both runtimes agree on its encoding.
			Cancellation: &harnessv1.TurnCancellation{By: "user-1", At: fixedAt},
		}),
		"event-message": newAgentEvent(7, &harnessv1.Message{
			Text: "hello",
		}),
		"event-agent-finished": newAgentEvent(8, &harnessv1.AgentFinished{
			State: harnessv1.AgentState_FAILED,
			Error: "rate limited",
		}),
		"event-hook": newAgentEvent(9, &harnessv1.Hook{
			Name:        "PreToolUse",
			PayloadJson: `{"tool_name":"Bash"}`,
			Truncated:   true,
			Category:    harnessv1.HookCategory_HOOK_CATEGORY_TOOL,
			Source:      harnessv1.HookSource_HOOK_SOURCE_HOOK,
			TurnId:      "turn-1",
			ToolCallId:  "call_1",
			ToolName:    "Bash",
			SdkAgentId:  "sdk-agent-1",
			Error:       "hook timed out",
		}),
		"event-provider-error": newAgentEvent(10, &harnessv1.ProviderError{
			StatusCode:   503,
			Kind:         "server_error",
			Message:      "loading model",
			Retrying:     true,
			Attempt:      2,
			MaxRetries:   10,
			RetryDelayMs: 1200,
		}),
		"event-compaction": newAgentEvent(11, &harnessv1.Compaction{
			Phase:     harnessv1.CompactionPhase_COMPACTION_PHASE_FINISHED,
			Trigger:   harnessv1.CompactionTrigger_COMPACTION_TRIGGER_MANUAL,
			RequestId: "compact-1",
			Error:     "not enough messages to compact",
		}),
		"event-context-usage": newAgentEvent(22, &harnessv1.ContextUsage{
			UsedTokens:   41000,
			WindowTokens: 200000,
			Estimated:    true,
			Model:        "claude-sonnet-4-6",
		}),
		"event-background-tasks-changed": newAgentEvent(24, &harnessv1.BackgroundTasksChanged{Tasks: []*harnessv1.BackgroundTask{{
			TaskId:      "bf6x",
			Kind:        harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_SHELL,
			Description: "gh pr checks --watch",
			StartedAt:   fixedAt,
		}}}),
		"event-agent-model-changed": newAgentEvent(23, &harnessv1.AgentModelChanged{Model: "claude-haiku-4-5"}),
		"event-workspace-changed": newAgentEvent(12, &harnessv1.WorkspaceChanged{
			Cwd:             "/work/src",
			WorktreePath:    "/work/.worktrees/fix",
			WorktreeRemoved: true,
		}),
		"event-task-updated": newAgentEvent(13, &harnessv1.TaskUpdated{
			TaskId:  "task-1",
			Subject: "write the tests",
			Status:  harnessv1.TaskStatus_TASK_STATUS_IN_PROGRESS,
		}),
		"event-progress": newAgentEvent(14, &harnessv1.Progress{
			Summary:  "writing the wire tests",
			LastTool: "Write",
		}),
		"event-usage": newAgentEvent(15, &harnessv1.Usage{
			InputTokens:      1200,
			OutputTokens:     300,
			CacheReadTokens:  800,
			CacheWriteTokens: 200,
			CostUsd:          0.045,
			Model:            "claude-sonnet-4-6",
			TurnId:           "turn-1",
		}),
		"event-permission-requested": newAgentEvent(16, &harnessv1.PermissionRequested{
			RequestId:  "perm-1",
			ToolCallId: "call_1",
			ToolName:   "Bash",
			InputJson:  `{"command":"npm test"}`,
			Suggestions: []*harnessv1.PermissionSuggestion{{
				Allow:        true,
				Rule:         "allow Bash(npm test:*) for this session",
				SuggestionId: "s0",
				ToolName:     "Bash",
				RuleContent:  "npm test:*",
			}},
			InputTruncated: true,
			TargetRealPath: "/work/x",
			CwdRealPath:    "/work",
			// IMM-3055
			TargetRootRealPath: "/repos/x",
		}),
		"event-permission-resolved": newAgentEvent(17, &harnessv1.PermissionResolved{
			RequestId:  "perm-1",
			Outcome:    harnessv1.PermissionOutcome_PERMISSION_OUTCOME_DENIED,
			AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
			Answerer:   "user-1",
			Rule:       "Bash(npm test:*)",
			RuleTier:   "organization",
		}),
		"event-thought": newAgentEvent(18, &harnessv1.Thought{
			Text: "The user wants a count. Let me list the directory.",
		}),
		"event-prompt-consumed": newAgentEvent(21, &harnessv1.PromptConsumed{PromptId: "prompt-2"}),
		"event-question-asked":  newAgentEvent(19, fixtureQuestion("q-1", "call_q")),
		"event-question-answered": newAgentEvent(20, &harnessv1.QuestionAnswered{
			RequestId: "q-1",
			Outcome:   harnessv1.QuestionOutcome_QUESTION_OUTCOME_ANSWERED,
			Answers: []*harnessv1.QuestionResponse{{
				Question: "Which sizes?",
				Selected: []string{"S", "L"},
				Custom:   "XL too",
				Discuss:  true,
				Answer:   "S, L, XL too",
			}},
			AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
			Answerer:   "user-1",
		}),
		"heartbeat": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Heartbeat{Heartbeat: &harnessv1.Heartbeat{
			SentAt: fixedAt,
		}}},
		"snapshot": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_Snapshot{Snapshot: &harnessv1.Snapshot{
			RequestId: "req-1",
			TakenAt:   fixedAt,
			Agents: []*harnessv1.AgentNode{{
				AgentId:          "agent-1",
				ParentAgentId:    "agent-0",
				ParentToolCallId: "call_0",
				Name:             "main",
				Model:            "opus-4-8",
				Provider:         "anthropic",
				State:            harnessv1.AgentState_WORKING,
				ToolsInFlight: []*harnessv1.ToolCall{{
					ToolCallId: "call_1",
					Name:       "Bash",
					Status:     harnessv1.ToolStatus_RUNNING,
					StartedAt:  fixedAt,
				}},
				LastSeq:      7,
				UpdatedAt:    fixedAt,
				SessionId:    "sess-1",
				Background:   true,
				Activity:     harnessv1.Activity_ACTIVITY_MODEL_CALL,
				Cwd:          "/work",
				WorktreePath: "/work/.worktrees/fix",
				Tasks: []*harnessv1.Task{{
					TaskId:  "task-1",
					Subject: "write the tests",
					Status:  harnessv1.TaskStatus_TASK_STATUS_COMPLETED,
				}},
				BackgroundTasks: []*harnessv1.BackgroundTask{{
					TaskId:      "bf6x",
					Kind:        harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_MONITOR,
					Description: "tail -f build.log",
					StartedAt:   fixedAt,
				}},
				PendingQuestions: []*harnessv1.QuestionAsked{fixtureQuestion("q-1", "call_1")},
				PendingPermissions: []*harnessv1.PermissionRequested{{
					RequestId:  "perm-1",
					ToolCallId: "call_1",
					ToolName:   "Bash",
					InputJson:  `{"command":"ls"}`,
					Suggestions: []*harnessv1.PermissionSuggestion{{
						Allow: true, Rule: "allow Bash(ls) for this session", SuggestionId: "s0", ToolName: "Bash", RuleContent: "ls",
					}},
					InputTruncated:     true,
					TargetRealPath:     "/work/x",
					CwdRealPath:        "/work",
					TargetRootRealPath: "/repos/x",
				}},
			}, {
				AgentId:          "agent-2",
				ParentAgentId:    "agent-1",
				ParentToolCallId: "call_1",
				Name:             "researcher",
				Model:            "sonnet-4-6",
				Provider:         "bedrock",
				State:            harnessv1.AgentState_IDLE,
				ToolsInFlight: []*harnessv1.ToolCall{{
					ToolCallId: "call_2",
					Name:       "Read",
					Status:     harnessv1.ToolStatus_SUCCEEDED,
					StartedAt:  fixedAt,
				}},
				LastSeq:      3,
				UpdatedAt:    fixedAt,
				SessionId:    "sess-2",
				Background:   true,
				Activity:     harnessv1.Activity_ACTIVITY_COMPACTING,
				Cwd:          "/work/sub",
				WorktreePath: "/work/.worktrees/sub",
				Tasks: []*harnessv1.Task{{
					TaskId:  "task-2",
					Subject: "read the docs",
					Status:  harnessv1.TaskStatus_TASK_STATUS_PENDING,
				}},
				BackgroundTasks: []*harnessv1.BackgroundTask{{
					TaskId:      "bf7y",
					Kind:        harnessv1.BackgroundTaskKind_BACKGROUND_TASK_KIND_AGENT,
					Description: "review the diff",
					StartedAt:   fixedAt,
				}},
				PendingQuestions: []*harnessv1.QuestionAsked{fixtureQuestion("q-2", "call_2")},
				PendingPermissions: []*harnessv1.PermissionRequested{{
					RequestId:  "perm-2",
					ToolCallId: "call_2",
					ToolName:   "Write",
					InputJson:  `{"file_path":"x"}`,
					Suggestions: []*harnessv1.PermissionSuggestion{{
						Allow: true, Rule: "allow Write(x) for this session", SuggestionId: "s1", ToolName: "Write", RuleContent: "x",
					}},
					InputTruncated:     true,
					TargetRealPath:     "/work/x",
					CwdRealPath:        "/work",
					TargetRootRealPath: "/repos/x",
				}},
			}},
		}}},
		"prompt": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_Prompt{Prompt: &harnessv1.Prompt{
			PromptId: "prompt-1",
			Text:     "ship it",
			OutputSchema: &structpb.Struct{Fields: map[string]*structpb.Value{
				"type": structpb.NewStringValue("object"),
			}},
			Fresh: true,
			// IMM-2219: 0, so the fixture pins that presence is encoded.
			Temperature: proto.Float64(0),
			Attachments: []*harnessv1.PromptAttachment{
				{MediaType: "image/png", Data: []byte{0x89, 'P', 'N', 'G', 0x00, 0xff}, Name: "a.png", Inline: true},
				{MediaType: "application/pdf", Data: []byte{'%', 'P', 'D', 'F'}, Name: "b.pdf", Inline: true},
			},
		}}},
		"snapshot-request": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_SnapshotRequest{
			SnapshotRequest: &harnessv1.SnapshotRequest{RequestId: "req-1"},
		}},
		"attached": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_Attached{Attached: &harnessv1.Attached{
			AppliedSeq: map[string]uint64{
				"agent-1": 7,
				"agent-2": 3,
			},
			AgentControl: true,
		}}},
		"permission-decision": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_PermissionDecision{
			PermissionDecision: &harnessv1.PermissionDecision{
				RequestId:     "perm-1",
				Allow:         true,
				Message:       "yes, run it",
				AnsweredBy:    harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
				UpdatedInput:  `{"command":"npm test -- --run"}`,
				Answerer:      "user-1",
				SuggestionIds: []string{"s0"},
			},
		}},
		"question-answer": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_QuestionAnswer{
			QuestionAnswer: &harnessv1.QuestionAnswer{
				RequestId: "q-1",
				Replies: []*harnessv1.QuestionReply{{
					Selected: []string{"S", "L"},
					Custom:   "XL too",
					Discuss:  true,
				}},
				AnsweredBy: harnessv1.PermissionAnswerer_PERMISSION_ANSWERER_PERSON,
				Answerer:   "user-1",
			},
		}},
		"interrupt-turn": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_InterruptTurn{
			InterruptTurn: &harnessv1.InterruptTurn{TurnId: "turn-1", DetachChildren: true},
		}},
		"dispatch-requested": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
			DispatchRequested: &harnessv1.DispatchRequested{RequestId: "dispatch-1", ToolCallId: "tool-1", Prompt: "review the diff", AgentType: "reviewer", Image: "img-1", Provider: "local", Model: "qwen3", Profile: "coder", Background: &trueV},
		}},
		"dispatch-requested-background-false": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
			DispatchRequested: &harnessv1.DispatchRequested{RequestId: "dispatch-1", ToolCallId: "tool-1", Prompt: "review the diff", AgentType: "reviewer", Image: "img-1", Provider: "local", Model: "qwen3", Profile: "coder", Background: &falseV},
		}},
		"dispatch-requested-background-unset": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchRequested{
			DispatchRequested: &harnessv1.DispatchRequested{RequestId: "dispatch-1", ToolCallId: "tool-1", Prompt: "review the diff", AgentType: "reviewer", Image: "img-1", Provider: "local", Model: "qwen3", Profile: "coder"},
		}},
		"dispatch-detach": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchDetach{
			DispatchDetach: &harnessv1.DispatchDetach{RequestId: "dispatch-1"},
		}},
		"dispatch-cancel": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_DispatchCancel{
			DispatchCancel: &harnessv1.DispatchCancel{RequestId: "dispatch-1"},
		}},
		"list-agents-requested": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_ListAgentsRequested{
			ListAgentsRequested: &harnessv1.ListAgentsRequested{RequestId: "agents-1"},
		}},
		"read-agent-requested": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_ReadAgentRequested{
			ReadAgentRequested: &harnessv1.ReadAgentRequested{RequestId: "agents-2", SessionId: "c1"},
		}},
		"stop-agent-requested": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_StopAgentRequested{
			StopAgentRequested: &harnessv1.StopAgentRequested{RequestId: "agents-3", SessionId: "c1"},
		}},
		"agents-result": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_AgentsResult{
			AgentsResult: &harnessv1.AgentsResult{RequestId: "agents-1", Error: "none", Text: "partial", Truncated: true, Agents: []*harnessv1.AgentInfo{
				{SessionId: "c1", Title: "reviewer", State: "finished", StartedUnixMs: 1780000000000, ElapsedMs: 4500, Background: true, Branch: "huddle/c1", Head: "abc123", Error: "e"},
			}},
		}},
		"branch-report": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_BranchReport{
			BranchReport: &harnessv1.BranchReport{Branch: "feat/imm-2952-session-branch"},
		}},
		"goal-outcome": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_GoalOutcome{
			GoalOutcome: &harnessv1.GoalOutcome{Status: "blocked", Text: "needs the production key", GoalVersion: "2026-12-04T10:00:00.123456Z"},
		}},
		"goal-proposal": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_GoalProposal{
			GoalProposal: &harnessv1.GoalProposal{Objective: "ship the report", Criteria: "tests pass\nPR open", Note: "the owner asked for it in chat"},
		}},
		"session-goal": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_SessionGoal{
			SessionGoal: &harnessv1.SessionGoal{Cleared: true, Objective: "ship the report", Criteria: "tests pass\nPR open", Version: "2026-12-04T10:00:00.123456Z"},
		}},
		"repo-clone-report": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_RepoCloneReport{
			RepoCloneReport: &harnessv1.RepoCloneReport{Repository: "acme/api", Path: "/repos/api", Status: "failed", Reason: "the folder holds something that is not a clone of this repository"},
		}},
		"worktree-report": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_WorktreeReport{
			WorktreeReport: &harnessv1.WorktreeReport{Path: "/workspace/.huddle/worktrees/c1", Branch: "huddle/c1", Head: "abc123", HasCommits: true, Dirty: true, Error: "could not remove", State: "kept"},
		}},
		"dispatch-result": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_DispatchResult{
			DispatchResult: &harnessv1.DispatchResult{RequestId: "dispatch-1", Text: "two findings", Error: "none", Branch: "huddle/c1", Head: "abc123", ChildSessionId: "c1", ChildTitle: "reviewer", Detached: true},
		}},
		"mcp-list-tools": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpListTools{
			McpListTools: &harnessv1.McpListTools{RequestId: "mcp-1", Server: "monarch"},
		}},
		"mcp-call-tool": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCallTool{
			McpCallTool: &harnessv1.McpCallTool{RequestId: "mcp-2", Server: "monarch", Tool: "get_accounts", ArgumentsJson: `{"limit":5}`},
		}},
		"mcp-cancel": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_McpCancel{
			McpCancel: &harnessv1.McpCancel{RequestId: "mcp-2"},
		}},
		"skill-fetch": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_SkillFetch{
			SkillFetch: &harnessv1.SkillFetch{RequestId: "skill-1", SkillId: "aaaaaaaa-aaaa-4aaa-8aaa-000000000001"},
		}},
		"skills-loaded": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_SkillsLoaded{
			SkillsLoaded: &harnessv1.SkillsLoaded{Loaded: []string{"pdf"}, Skipped: []*harnessv1.SkillSkipped{{SkillId: "aaaaaaaa-aaaa-4aaa-8aaa-000000000002", Name: "docx", Reason: "hash_mismatch"}}},
		}},
		"login-url": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginUrl{
			LoginUrl: &harnessv1.LoginUrl{Url: "https://claude.com/cai/oauth/authorize?code=true&state=s1"},
		}},
		"login-result": &harnessv1.FromHarness{Msg: &harnessv1.FromHarness_LoginResult{
			LoginResult: &harnessv1.LoginResult{Success: true, Error: "e", AccountEmail: "a@example.com", OrganizationName: "Org"},
		}},
		"login-code": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_LoginCode{
			LoginCode: &harnessv1.LoginCode{Code: "c0de#s1"},
		}},
		"skill-bundle": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_SkillBundle{
			SkillBundle: &harnessv1.SkillBundle{RequestId: "skill-1", SkillId: "aaaaaaaa-aaaa-4aaa-8aaa-000000000001", Bundle: []byte{'P', 'K', 3, 4, 0}, Sha256: []byte{1, 2, 3, 4}, Error: "z", ErrorKind: harnessv1.SkillErrorKind_SKILL_ERROR_KIND_GONE},
		}},
		"mcp-list-tools-result": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_McpListToolsResult{
			McpListToolsResult: &harnessv1.McpListToolsResult{RequestId: "mcp-1", ToolsJson: `[{"name":"a","inputSchema":{}}]`, Error: "x", ErrorKind: harnessv1.McpErrorKind_MCP_ERROR_KIND_NEEDS_AUTH},
		}},
		"mcp-call-tool-result": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_McpCallToolResult{
			McpCallToolResult: &harnessv1.McpCallToolResult{RequestId: "mcp-2", ContentJson: `[{"type":"text","text":"hi"}]`, IsError: true, StructuredContentJson: `{"n":1}`, Error: "y", ErrorKind: harnessv1.McpErrorKind_MCP_ERROR_KIND_TIMEOUT},
		}},
		"compact-context": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_CompactContext{
			CompactContext: &harnessv1.CompactContext{RequestId: "compact-1"},
		}},
		"permission-rules": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_PermissionRules{
			PermissionRules: &harnessv1.PermissionRules{Rules: []*harnessv1.PermissionRule{
				{ToolName: "Bash", RuleContent: "npm test:*", Tier: "organization"},
				{ToolName: "WebFetch", RuleContent: "domain:example.com", Tier: "install"},
			}},
		}},
		"session-context": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_SessionContext{
			SessionContext: &harnessv1.SessionContext{Markdown: "# This session\n- Project: P. Session id: s1.\n"},
		}},
		"mcp-servers": &harnessv1.ToHarness{Msg: &harnessv1.ToHarness_McpServers{
			McpServers: &harnessv1.McpServers{Servers: []*harnessv1.McpServer{
				{Name: "monarch", Tier: harnessv1.McpTier_MCP_TIER_PROJECT},
				{Name: "docs", Tier: harnessv1.McpTier_MCP_TIER_INSTALL},
			}},
		}},
	}
}

// fixtureQuestion is the QuestionAsked the fixtures share (IMM-2015).
func fixtureQuestion(reqID, toolCall string) *harnessv1.QuestionAsked {
	return &harnessv1.QuestionAsked{
		RequestId:  reqID,
		ToolCallId: toolCall,
		Questions: []*harnessv1.Question{{
			Question:    "Which sizes?",
			Header:      "Sizes",
			MultiSelect: true,
			Options: []*harnessv1.QuestionOption{
				{Label: "S", Description: "small"},
				{Label: "L", Description: "large"},
			},
		}},
	}
}

func sortedFixtureNames(fixtures map[string]proto.Message) []string {
	names := make([]string, 0, len(fixtures))
	for name := range fixtures {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func TestWireFixtures(t *testing.T) {
	fixtures := wireFixtures()
	for _, name := range sortedFixtureNames(fixtures) {
		want, err := proto.MarshalOptions{Deterministic: true}.Marshal(fixtures[name])
		if err != nil {
			t.Fatalf("%s: marshal: %v", name, err)
		}
		path := filepath.Join(wireDir, name+".bin")
		if *updateWireFixtures {
			if err := os.MkdirAll(wireDir, 0o755); err != nil {
				t.Fatalf("%s: create %s: %v", name, wireDir, err)
			}
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatalf("%s: write %s: %v", name, path, err)
			}
			t.Logf("wrote %s (%d bytes)", path, len(want))
			continue
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%s: read %s: %v (run with -update to write the fixtures)", name, path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: stored fixture does not match the deterministic encoding of the same message (%d vs %d bytes)", name, len(got), len(want))
		}
	}
}

func TestWireFromTypeScript(t *testing.T) {
	fixtures := wireFixtures()
	for _, name := range sortedFixtureNames(fixtures) {
		tsPath := filepath.Join(wireDir, "ts-"+name+".bin")
		got, err := os.ReadFile(tsPath)
		if err != nil {
			t.Fatalf("%s: read %s: %v (run node --experimental-strip-types harnesses/claude/scripts/write-wire.ts first)", name, tsPath, err)
		}
		msg := fixtures[name].ProtoReflect().New().Interface()
		if err := proto.Unmarshal(got, msg); err != nil {
			t.Fatalf("%s: unmarshal TypeScript fixture: %v", name, err)
		}
		if !proto.Equal(msg, fixtures[name]) {
			t.Errorf("%s: the TypeScript encoding does not decode to the same message as the Go fixture", name)
		}
	}
}

// unsetFixtureFields names the fields a fixture leaves unset on purpose: an
// optional field's absence is itself a case on the wire (IMM-3103), and the
// TypeScript check (wire.test.ts) lists the same paths.
var unsetFixtureFields = map[string]bool{
	"dispatch-requested-background-unset.dispatch_requested.background": true,
}

// requireEveryFieldSet fails for any field of m (recursively) that holds its
// zero value, so a field dropped from the fixture literals, or one added to
// the proto without a fixture value, cannot slip past the byte comparisons.
// Only the selected member of a oneof is required.
func requireEveryFieldSet(t *testing.T, path string, m protoreflect.Message) {
	t.Helper()
	fields := m.Descriptor().Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if od := fd.ContainingOneof(); od != nil && m.WhichOneof(od) != fd {
			continue
		}
		at := path + "." + string(fd.Name())
		if !m.Has(fd) && unsetFixtureFields[at] {
			continue
		}
		if !m.Has(fd) {
			t.Errorf("%s is unset or zero", at)
			continue
		}
		switch {
		case fd.IsList():
			list := m.Get(fd).List()
			if list.Len() < 1 {
				t.Errorf("%s is empty", at)
			}
			if fd.Message() != nil {
				for j := 0; j < list.Len(); j++ {
					requireEveryFieldSet(t, fmt.Sprintf("%s[%d]", at, j), list.Get(j).Message())
				}
			}
		case fd.IsMap():
			mm := m.Get(fd).Map()
			if mm.Len() < 1 {
				t.Errorf("%s is empty", at)
			}
		case fd.Message() != nil:
			requireEveryFieldSet(t, at, m.Get(fd).Message())
		}
	}
}

// TestWireFixturesSetEveryField proves the fixtures exercise every field and
// every oneof member of FromHarness, ToHarness and AgentEvent.kind.
func TestWireFixturesSetEveryField(t *testing.T) {
	fixtures := wireFixtures()
	seen := map[protoreflect.FullName]bool{}
	for _, name := range sortedFixtureNames(fixtures) {
		m := fixtures[name].ProtoReflect()
		requireEveryFieldSet(t, name, m)
		var mark func(protoreflect.Message)
		mark = func(m protoreflect.Message) {
			m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
				if fd.ContainingOneof() != nil {
					seen[fd.FullName()] = true
				}
				if fd.Message() != nil && !fd.IsList() && !fd.IsMap() {
					mark(v.Message())
				}
				return true
			})
		}
		mark(m)
	}
	for _, md := range []protoreflect.MessageDescriptor{
		(&harnessv1.FromHarness{}).ProtoReflect().Descriptor(),
		(&harnessv1.ToHarness{}).ProtoReflect().Descriptor(),
		(&harnessv1.AgentEvent{}).ProtoReflect().Descriptor(),
	} {
		oneofs := md.Oneofs()
		for i := 0; i < oneofs.Len(); i++ {
			members := oneofs.Get(i).Fields()
			for j := 0; j < members.Len(); j++ {
				if fd := members.Get(j); !seen[fd.FullName()] {
					t.Errorf("no fixture sets oneof member %s", fd.FullName())
				}
			}
		}
	}
}

// TestWireNoOrphanFixtures fails on a .bin in testdata/wire that no fixture
// names, so a renamed or removed fixture cannot leave a stale file behind.
func TestWireNoOrphanFixtures(t *testing.T) {
	fixtures := wireFixtures()
	entries, err := os.ReadDir(wireDir)
	if err != nil {
		t.Fatalf("read %s: %v", wireDir, err)
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".bin") {
			continue
		}
		stem := strings.TrimPrefix(strings.TrimSuffix(e.Name(), ".bin"), "ts-")
		if _, ok := fixtures[stem]; !ok {
			t.Errorf("%s/%s matches no fixture in wireFixtures()", wireDir, e.Name())
		}
	}
}
