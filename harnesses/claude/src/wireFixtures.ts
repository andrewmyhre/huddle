// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Wire fixtures: the canonical huddle.harness.v1 messages cross-verified
// between the Go tests (harness/hub/wire_test.go) and this package. Both
// runtimes must produce byte-identical protobuf, so keep the literals here
// in sync with wireFixtures() on the Go side: the two tests only pass while
// both sides build identical messages.

import { create, fromBinary, toBinary, type Message, type MessageInitShape } from '@bufbuild/protobuf';
import type { GenMessage } from '@bufbuild/protobuf/codegenv2';
import { TimestampSchema, ValueSchema, type Timestamp } from '@bufbuild/protobuf/wkt';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  Activity,
  AgentEventSchema,
  AgentFinishedSchema,
  AgentNodeSchema,
  AgentStartedSchema,
  AgentState,
  AttachedSchema,
  CapabilitiesSchema,
  CompactionPhase,
  CompactionSchema,
  CompactionTrigger,
  CompactContextSchema,
  AgentInfoSchema,
  AgentsResultSchema,
  DispatchCancelSchema,
  ListAgentsRequestedSchema,
  ReadAgentRequestedSchema,
  StopAgentRequestedSchema,
  DispatchDetachSchema,
  DispatchRequestedSchema,
  BranchReportSchema,
  RepoCloneReportSchema,
  GoalOutcomeSchema,
  GoalProposalSchema,
  SessionGoalSchema,
  WorktreeReportSchema,
  DispatchResultSchema,
  McpCallToolResultSchema,
  SkillBundleSchema,
  SkillErrorKind,
  SkillFetchSchema,
  SkillsLoadedSchema,
  LoginUrlSchema,
  LoginResultSchema,
  LoginCodeSchema,
  SkillSkippedSchema,
  McpCallToolSchema,
  McpCancelSchema,
  McpErrorKind,
  McpListToolsResultSchema,
  McpListToolsSchema,
  AgentModelChangedSchema,
  BackgroundTaskKind,
  BackgroundTaskSchema,
  BackgroundTasksChangedSchema,
  ContextUsageSchema,
  HeartbeatSchema,
  HelloSchema,
  HookCategory,
  HookSchema,
  HookSource,
  McpServerSchema,
  McpServersSchema,
  SessionContextSchema,
  McpTier,
  MessageSchema,
  PermissionAnswerer,
  PermissionDecisionSchema,
  PermissionOutcome,
  PermissionRequestedSchema,
  PermissionResolvedSchema,
  PermissionRuleSchema,
  PermissionRulesSchema,
  PermissionSuggestionSchema,
  ProgressSchema,
  PromptSchema,
  ProviderErrorSchema,
  InterruptTurnSchema,
  QuestionAnswerSchema,
  QuestionAnsweredSchema,
  QuestionAskedSchema,
  QuestionOutcome,
  SnapshotRequestSchema,
  SnapshotSchema,
  StateChangedSchema,
  TaskSchema,
  TaskStatus,
  TaskUpdatedSchema,
  ThoughtSchema,
  PromptConsumedSchema,
  PromptAttachmentSchema,
  ToolCallSchema,
  ToolFinishedSchema,
  ToolStartedSchema,
  ToolStatus,
  TurnCancellationSchema,
  TurnCompletedSchema,
  TurnFailure,
  TurnStartedSchema,
  UsageSchema,
  WorkspaceChangedSchema,
  FromHarnessSchema,
  ToHarnessSchema,
  type AgentEvent,
  type FromHarness,
  type ToHarness,
} from './gen/huddle/harness/v1/harness_pb.js';

// The only timestamp the fixtures use. The 5 nanos catch sub-second
// precision truncation in either codec.
const FIXED_AT: Timestamp = create(TimestampSchema, {
  seconds: 1700000000n,
  nanos: 5,
});

// Oneof init for the nine AgentEvent kinds, e.g.
// { case: 'agentStarted', value: { ... } } (the shape mapper.ts builds).
type AgentEventKindInit = MessageInitShape<typeof AgentEventSchema>['kind'];

function agentEvent(seq: number, kind: AgentEventKindInit): AgentEvent {
  return create(AgentEventSchema, {
    agentId: 'agent-1',
    seq: BigInt(seq),
    at: FIXED_AT,
    kind,
  });
}

export interface WireFixture {
  /** The message this package builds for the fixture. */
  message: Message;
  /** Decode bytes into the fixture's message type. */
  decode(bytes: Uint8Array): Message;
  /** Encode a message of the fixture's type to bytes. */
  encode(message: Message): Uint8Array;
}

function wireFixture<M extends Message>(schema: GenMessage<M>, message: M): WireFixture {
  return {
    message,
    decode: (bytes: Uint8Array) => fromBinary(schema, bytes),
    encode: (message: Message) => toBinary(schema, message as M),
  };
}

function fromHarness(msg: FromHarness['msg']): WireFixture {
  return wireFixture(FromHarnessSchema, create(FromHarnessSchema, { msg }));
}

function toHarness(msg: ToHarness['msg']): WireFixture {
  return wireFixture(ToHarnessSchema, create(ToHarnessSchema, { msg }));
}

// The QuestionAsked the fixtures share (IMM-2015), as fixtureQuestion in
// harness/hub/wire_test.go builds it.
function fixtureQuestion(requestId: string, toolCallId: string) {
  return create(QuestionAskedSchema, {
    requestId,
    toolCallId,
    questions: [
      {
        question: 'Which sizes?',
        header: 'Sizes',
        multiSelect: true,
        options: [
          { label: 'S', description: 'small' },
          { label: 'L', description: 'large' },
        ],
      },
    ],
  });
}

// The canonical fixtures, keyed by name: the Go tests own
// harness/hub/testdata/wire/<name>.bin, and this package owns
// harness/hub/testdata/wire/ts-<name>.bin (see wire.test.ts and
// scripts/write-wire.ts).
export const wireFixtures: Record<string, WireFixture> = {
  hello: fromHarness({
    case: 'hello',
    value: create(HelloSchema, {
      harnessId: 'claude-code',
      harnessKind: 'claude-agent-sdk',
      harnessVersion: '2.1.60',
      capabilities: create(CapabilitiesSchema, {
        subagentTools: true,
        subagentState: true,
        exactParentLinks: true,
        permissionRequests: true,
        agentModel: true,
        agentProvider: true,
        hookNames: ['PreToolUse', 'Stop'],
        modelCallActivity: true,
        allowedTools: ['Read', 'Task'],
        compactionEvents: true,
        cwdEvents: true,
        worktreeEvents: true,
        taskEvents: true,
        progressEvents: true,
        usageEvents: true,
        usagePerAgent: true,
        thoughtEvents: true,
        questionRequests: true,
        structuredOutput: true,
        unattended: true,
        promptConsumed: true,
        freshTurns: true,
        temperature: true,
        interruptTurn: true,
        dispatchBackgroundDefault: true,
        projectPermissionRules: true,
        liveMcpServers: true,
        liveSessionContext: true,
        repoClones: true,
        sessionGoal: true,
        compactContext: true,
        contextUsageEvents: true,
        inlineMediaTypes: ['image/png', 'application/pdf'],
        attachmentFiles: true,
      }),
    }),
  }),

  'event-agent-started': fromHarness({
    case: 'agentEvent',
    value: agentEvent(1, {
      case: 'agentStarted',
      value: create(AgentStartedSchema, {
        parentAgentId: 'agent-0',
        parentToolCallId: 'call_0',
        name: 'main',
        model: 'opus-4-8',
        provider: 'anthropic',
        background: true,
        sessionId: 'sess-1',
      }),
    }),
  }),

  'event-state-changed': fromHarness({
    case: 'agentEvent',
    value: agentEvent(2, {
      case: 'stateChanged',
      value: create(StateChangedSchema, {
        state: AgentState.AWAITING_PERMISSION,
        reason: 'tool permission',
        activity: Activity.TOOL,
      }),
    }),
  }),

  'event-tool-started': fromHarness({
    case: 'agentEvent',
    value: agentEvent(3, {
      case: 'toolStarted',
      value: create(ToolStartedSchema, {
        toolCallId: 'call_1',
        name: 'Write',
        inputSummary: 'wrote src/x.ts',
        inputJson: '{"file_path":"src/x.ts"}',
        inputTruncated: true,
      }),
    }),
  }),

  'event-tool-finished': fromHarness({
    case: 'agentEvent',
    value: agentEvent(4, {
      case: 'toolFinished',
      value: create(ToolFinishedSchema, {
        toolCallId: 'call_1',
        status: ToolStatus.DENIED,
        error: 'denied by policy',
        output: 'wrote 12 bytes',
        outputTruncated: true,
      }),
    }),
  }),

  'event-turn-started': fromHarness({
    case: 'agentEvent',
    value: agentEvent(5, {
      case: 'turnStarted',
      value: create(TurnStartedSchema, {
        turnId: 'turn-1',
        promptId: 'prompt-1',
      }),
    }),
  }),

  'event-turn-completed': fromHarness({
    case: 'agentEvent',
    value: agentEvent(6, {
      case: 'turnCompleted',
      value: create(TurnCompletedSchema, {
        turnId: 'turn-1',
        promptId: 'prompt-1',
        success: true,
        error: 'partial output',
        // IMM-2191. One key, so key order cannot differ from Go's.
        structuredOutput: create(ValueSchema, {
          kind: {
            case: 'structValue',
            value: { fields: { answer: { kind: { case: 'stringValue', value: 'yes' } } } },
          },
        }),
        failure: TurnFailure.STRUCTURED_OUTPUT_RETRIES,
        // IMM-2452. Huddle sets it on the stored event only; the fixture
        // carries it so both runtimes agree on its encoding.
        cancellation: create(TurnCancellationSchema, { by: 'user-1', at: FIXED_AT }),
      }),
    }),
  }),

  'event-message': fromHarness({
    case: 'agentEvent',
    value: agentEvent(7, {
      case: 'message',
      value: create(MessageSchema, { text: 'hello' }),
    }),
  }),

  'event-agent-finished': fromHarness({
    case: 'agentEvent',
    value: agentEvent(8, {
      case: 'agentFinished',
      value: create(AgentFinishedSchema, {
        state: AgentState.FAILED,
        error: 'rate limited',
      }),
    }),
  }),

  'event-hook': fromHarness({
    case: 'agentEvent',
    value: agentEvent(9, {
      case: 'hook',
      value: create(HookSchema, {
        name: 'PreToolUse',
        payloadJson: '{"tool_name":"Bash"}',
        truncated: true,
        category: HookCategory.TOOL,
        source: HookSource.HOOK,
        turnId: 'turn-1',
        toolCallId: 'call_1',
        toolName: 'Bash',
        sdkAgentId: 'sdk-agent-1',
        error: 'hook timed out',
      }),
    }),
  }),

  'event-provider-error': fromHarness({
    case: 'agentEvent',
    value: agentEvent(10, {
      case: 'providerError',
      value: create(ProviderErrorSchema, {
        statusCode: 503,
        kind: 'server_error',
        message: 'loading model',
        retrying: true,
        attempt: 2,
        maxRetries: 10,
        retryDelayMs: 1200,
      }),
    }),
  }),

  'event-compaction': fromHarness({
    case: 'agentEvent',
    value: agentEvent(11, {
      case: 'compaction',
      value: create(CompactionSchema, {
        phase: CompactionPhase.FINISHED,
        trigger: CompactionTrigger.MANUAL,
        requestId: 'compact-1',
        error: 'not enough messages to compact',
      }),
    }),
  }),

  'event-context-usage': fromHarness({
    case: 'agentEvent',
    value: agentEvent(22, {
      case: 'contextUsage',
      value: create(ContextUsageSchema, {
        usedTokens: 41000n,
        windowTokens: 200000n,
        estimated: true,
        model: 'claude-sonnet-4-6',
      }),
    }),
  }),

  'event-background-tasks-changed': fromHarness({
    case: 'agentEvent',
    value: agentEvent(24, {
      case: 'backgroundTasksChanged',
      value: create(BackgroundTasksChangedSchema, {
        tasks: [
          create(BackgroundTaskSchema, {
            taskId: 'bf6x',
            kind: BackgroundTaskKind.SHELL,
            description: 'gh pr checks --watch',
            startedAt: FIXED_AT,
          }),
        ],
      }),
    }),
  }),

  'event-agent-model-changed': fromHarness({
    case: 'agentEvent',
    value: agentEvent(23, {
      case: 'agentModelChanged',
      value: create(AgentModelChangedSchema, { model: 'claude-haiku-4-5' }),
    }),
  }),

  'event-workspace-changed': fromHarness({
    case: 'agentEvent',
    value: agentEvent(12, {
      case: 'workspaceChanged',
      value: create(WorkspaceChangedSchema, {
        cwd: '/work/src',
        worktreePath: '/work/.worktrees/fix',
        worktreeRemoved: true,
      }),
    }),
  }),

  'event-task-updated': fromHarness({
    case: 'agentEvent',
    value: agentEvent(13, {
      case: 'taskUpdated',
      value: create(TaskUpdatedSchema, {
        taskId: 'task-1',
        subject: 'write the tests',
        status: TaskStatus.IN_PROGRESS,
      }),
    }),
  }),

  'event-progress': fromHarness({
    case: 'agentEvent',
    value: agentEvent(14, {
      case: 'progress',
      value: create(ProgressSchema, {
        summary: 'writing the wire tests',
        lastTool: 'Write',
      }),
    }),
  }),

  'event-usage': fromHarness({
    case: 'agentEvent',
    value: agentEvent(15, {
      case: 'usage',
      value: create(UsageSchema, {
        inputTokens: 1200n,
        outputTokens: 300n,
        cacheReadTokens: 800n,
        cacheWriteTokens: 200n,
        costUsd: 0.045,
        model: 'claude-sonnet-4-6',
        turnId: 'turn-1',
      }),
    }),
  }),

  'event-permission-requested': fromHarness({
    case: 'agentEvent',
    value: agentEvent(16, {
      case: 'permissionRequested',
      value: create(PermissionRequestedSchema, {
        requestId: 'perm-1',
        toolCallId: 'call_1',
        toolName: 'Bash',
        inputJson: '{"command":"npm test"}',
        suggestions: [
          create(PermissionSuggestionSchema, {
            allow: true,
            rule: 'allow Bash(npm test:*) for this session',
            suggestionId: 's0',
            toolName: 'Bash',
            ruleContent: 'npm test:*',
          }),
        ],
        inputTruncated: true,
        targetRealPath: '/work/x',
        cwdRealPath: '/work',
        targetRootRealPath: '/repos/x',
      }),
    }),
  }),

  'event-permission-resolved': fromHarness({
    case: 'agentEvent',
    value: agentEvent(17, {
      case: 'permissionResolved',
      value: create(PermissionResolvedSchema, {
        requestId: 'perm-1',
        outcome: PermissionOutcome.DENIED,
        answeredBy: PermissionAnswerer.PERSON,
        answerer: 'user-1',
        rule: 'Bash(npm test:*)',
        ruleTier: 'organization',
      }),
    }),
  }),

  'event-thought': fromHarness({
    case: 'agentEvent',
    value: agentEvent(18, {
      case: 'thought',
      value: create(ThoughtSchema, {
        text: 'The user wants a count. Let me list the directory.',
      }),
    }),
  }),

  'event-prompt-consumed': fromHarness({
    case: 'agentEvent',
    value: agentEvent(21, { case: 'promptConsumed', value: create(PromptConsumedSchema, { promptId: 'prompt-2' }) }),
  }),

  'event-question-asked': fromHarness({
    case: 'agentEvent',
    value: agentEvent(19, { case: 'questionAsked', value: fixtureQuestion('q-1', 'call_q') }),
  }),

  'event-question-answered': fromHarness({
    case: 'agentEvent',
    value: agentEvent(20, {
      case: 'questionAnswered',
      value: create(QuestionAnsweredSchema, {
        requestId: 'q-1',
        outcome: QuestionOutcome.ANSWERED,
        answers: [{ question: 'Which sizes?', selected: ['S', 'L'], custom: 'XL too', discuss: true, answer: 'S, L, XL too' }],
        answeredBy: PermissionAnswerer.PERSON,
        answerer: 'user-1',
      }),
    }),
  }),

  'dispatch-requested': fromHarness({
    case: 'dispatchRequested',
    value: create(DispatchRequestedSchema, { requestId: 'dispatch-1', toolCallId: 'tool-1', prompt: 'review the diff', agentType: 'reviewer', image: 'img-1', provider: 'local', model: 'qwen3', profile: 'coder', background: true }),
  }),

  'dispatch-requested-background-false': fromHarness({
    case: 'dispatchRequested',
    value: create(DispatchRequestedSchema, { requestId: 'dispatch-1', toolCallId: 'tool-1', prompt: 'review the diff', agentType: 'reviewer', image: 'img-1', provider: 'local', model: 'qwen3', profile: 'coder', background: false }),
  }),

  'dispatch-requested-background-unset': fromHarness({
    case: 'dispatchRequested',
    value: create(DispatchRequestedSchema, { requestId: 'dispatch-1', toolCallId: 'tool-1', prompt: 'review the diff', agentType: 'reviewer', image: 'img-1', provider: 'local', model: 'qwen3', profile: 'coder' }),
  }),

  'dispatch-detach': fromHarness({
    case: 'dispatchDetach',
    value: create(DispatchDetachSchema, { requestId: 'dispatch-1' }),
  }),

  'list-agents-requested': fromHarness({
    case: 'listAgentsRequested',
    value: create(ListAgentsRequestedSchema, { requestId: 'agents-1' }),
  }),

  'read-agent-requested': fromHarness({
    case: 'readAgentRequested',
    value: create(ReadAgentRequestedSchema, { requestId: 'agents-2', sessionId: 'c1' }),
  }),

  'stop-agent-requested': fromHarness({
    case: 'stopAgentRequested',
    value: create(StopAgentRequestedSchema, { requestId: 'agents-3', sessionId: 'c1' }),
  }),

  'agents-result': toHarness({
    case: 'agentsResult',
    value: create(AgentsResultSchema, {
      requestId: 'agents-1',
      error: 'none',
      text: 'partial',
      truncated: true,
      agents: [
        create(AgentInfoSchema, { sessionId: 'c1', title: 'reviewer', state: 'finished', startedUnixMs: 1780000000000n, elapsedMs: 4500n, background: true, branch: 'huddle/c1', head: 'abc123', error: 'e' }),
      ],
    }),
  }),

  'dispatch-cancel': fromHarness({
    case: 'dispatchCancel',
    value: create(DispatchCancelSchema, { requestId: 'dispatch-1' }),
  }),

  'worktree-report': fromHarness({
    case: 'worktreeReport',
    value: create(WorktreeReportSchema, { path: '/workspace/.huddle/worktrees/c1', branch: 'huddle/c1', head: 'abc123', hasCommits: true, dirty: true, error: 'could not remove', state: 'kept' }),
  }),

  'goal-outcome': fromHarness({
    case: 'goalOutcome',
    value: create(GoalOutcomeSchema, { status: 'blocked', text: 'needs the production key', goalVersion: '2026-12-04T10:00:00.123456Z' }),
  }),

  'goal-proposal': fromHarness({
    case: 'goalProposal',
    value: create(GoalProposalSchema, { objective: 'ship the report', criteria: 'tests pass\nPR open', note: 'the owner asked for it in chat' }),
  }),

  'session-goal': toHarness({
    case: 'sessionGoal',
    value: create(SessionGoalSchema, { cleared: true, objective: 'ship the report', criteria: 'tests pass\nPR open', version: '2026-12-04T10:00:00.123456Z' }),
  }),

  'repo-clone-report': fromHarness({
    case: 'repoCloneReport',
    value: create(RepoCloneReportSchema, { repository: 'acme/api', path: '/repos/api', status: 'failed', reason: 'the folder holds something that is not a clone of this repository' }),
  }),

  'branch-report': fromHarness({
    case: 'branchReport',
    value: create(BranchReportSchema, { branch: 'feat/imm-2952-session-branch' }),
  }),

  heartbeat: fromHarness({
    case: 'heartbeat',
    value: create(HeartbeatSchema, { sentAt: FIXED_AT }),
  }),

  snapshot: fromHarness({
    case: 'snapshot',
    value: create(SnapshotSchema, {
      requestId: 'req-1',
      takenAt: FIXED_AT,
      agents: [
        create(AgentNodeSchema, {
          agentId: 'agent-1',
          parentAgentId: 'agent-0',
          parentToolCallId: 'call_0',
          name: 'main',
          model: 'opus-4-8',
          provider: 'anthropic',
          state: AgentState.WORKING,
          toolsInFlight: [
            create(ToolCallSchema, {
              toolCallId: 'call_1',
              name: 'Bash',
              status: ToolStatus.RUNNING,
              startedAt: FIXED_AT,
            }),
          ],
          lastSeq: 7n,
          updatedAt: FIXED_AT,
          sessionId: 'sess-1',
          background: true,
          activity: Activity.MODEL_CALL,
          cwd: '/work',
          worktreePath: '/work/.worktrees/fix',
          tasks: [
            create(TaskSchema, {
              taskId: 'task-1',
              subject: 'write the tests',
              status: TaskStatus.COMPLETED,
            }),
          ],
          backgroundTasks: [
            create(BackgroundTaskSchema, {
              taskId: 'bf6x',
              kind: BackgroundTaskKind.MONITOR,
              description: 'tail -f build.log',
              startedAt: FIXED_AT,
            }),
          ],
          pendingQuestions: [fixtureQuestion('q-1', 'call_1')],
          pendingPermissions: [
            create(PermissionRequestedSchema, {
              requestId: 'perm-1',
              toolCallId: 'call_1',
              toolName: 'Bash',
              inputJson: '{"command":"ls"}',
              suggestions: [
                create(PermissionSuggestionSchema, { allow: true, rule: 'allow Bash(ls) for this session', suggestionId: 's0', toolName: 'Bash', ruleContent: 'ls' }),
              ],
              inputTruncated: true,
              targetRealPath: '/work/x',
              cwdRealPath: '/work',
              targetRootRealPath: '/repos/x',
            }),
          ],
        }),
        create(AgentNodeSchema, {
          agentId: 'agent-2',
          parentAgentId: 'agent-1',
          parentToolCallId: 'call_1',
          name: 'researcher',
          model: 'sonnet-4-6',
          provider: 'bedrock',
          state: AgentState.IDLE,
          toolsInFlight: [
            create(ToolCallSchema, {
              toolCallId: 'call_2',
              name: 'Read',
              status: ToolStatus.SUCCEEDED,
              startedAt: FIXED_AT,
            }),
          ],
          lastSeq: 3n,
          updatedAt: FIXED_AT,
          sessionId: 'sess-2',
          background: true,
          activity: Activity.COMPACTING,
          cwd: '/work/sub',
          worktreePath: '/work/.worktrees/sub',
          tasks: [
            create(TaskSchema, {
              taskId: 'task-2',
              subject: 'read the docs',
              status: TaskStatus.PENDING,
            }),
          ],
          backgroundTasks: [
            create(BackgroundTaskSchema, {
              taskId: 'bf7y',
              kind: BackgroundTaskKind.AGENT,
              description: 'review the diff',
              startedAt: FIXED_AT,
            }),
          ],
          pendingQuestions: [fixtureQuestion('q-2', 'call_2')],
          pendingPermissions: [
            create(PermissionRequestedSchema, {
              requestId: 'perm-2',
              toolCallId: 'call_2',
              toolName: 'Write',
              inputJson: '{"file_path":"x"}',
              suggestions: [
                create(PermissionSuggestionSchema, { allow: true, rule: 'allow Write(x) for this session', suggestionId: 's1', toolName: 'Write', ruleContent: 'x' }),
              ],
              inputTruncated: true,
              targetRealPath: '/work/x',
              cwdRealPath: '/work',
              targetRootRealPath: '/repos/x',
            }),
          ],
        }),
      ],
    }),
  }),

  prompt: toHarness({
    case: 'prompt',
    value: create(PromptSchema, {
      promptId: 'prompt-1',
      text: 'ship it',
      outputSchema: { type: 'object' },
      fresh: true,
      // IMM-2219: 0, so the fixture pins that presence is encoded.
      temperature: 0,
      attachments: [
        create(PromptAttachmentSchema, { mediaType: 'image/png', data: new Uint8Array([0x89, 0x50, 0x4e, 0x47, 0x00, 0xff]), name: 'a.png', inline: true }),
        create(PromptAttachmentSchema, { mediaType: 'application/pdf', data: new Uint8Array([0x25, 0x50, 0x44, 0x46]), name: 'b.pdf', inline: true }),
      ],
    }),
  }),

  'snapshot-request': toHarness({
    case: 'snapshotRequest',
    value: create(SnapshotRequestSchema, { requestId: 'req-1' }),
  }),

  attached: toHarness({
    case: 'attached',
    value: create(AttachedSchema, {
      appliedSeq: {
        'agent-1': 7n,
        'agent-2': 3n,
      },
      agentControl: true,
    }),
  }),

  'permission-decision': toHarness({
    case: 'permissionDecision',
    value: create(PermissionDecisionSchema, {
      requestId: 'perm-1',
      allow: true,
      message: 'yes, run it',
      answeredBy: PermissionAnswerer.PERSON,
      updatedInput: '{"command":"npm test -- --run"}',
      answerer: 'user-1',
      suggestionIds: ['s0'],
    }),
  }),

  'question-answer': toHarness({
    case: 'questionAnswer',
    value: create(QuestionAnswerSchema, {
      requestId: 'q-1',
      replies: [{ selected: ['S', 'L'], custom: 'XL too', discuss: true }],
      answeredBy: PermissionAnswerer.PERSON,
      answerer: 'user-1',
    }),
  }),

  'interrupt-turn': toHarness({
    case: 'interruptTurn',
    value: create(InterruptTurnSchema, { turnId: 'turn-1', detachChildren: true }),
  }),

  'dispatch-result': toHarness({
    case: 'dispatchResult',
    value: create(DispatchResultSchema, { requestId: 'dispatch-1', text: 'two findings', error: 'none', branch: 'huddle/c1', head: 'abc123', childSessionId: 'c1', childTitle: 'reviewer', detached: true }),
  }),

  'mcp-list-tools': fromHarness({
    case: 'mcpListTools',
    value: create(McpListToolsSchema, { requestId: 'mcp-1', server: 'monarch' }),
  }),

  'mcp-call-tool': fromHarness({
    case: 'mcpCallTool',
    value: create(McpCallToolSchema, { requestId: 'mcp-2', server: 'monarch', tool: 'get_accounts', argumentsJson: '{"limit":5}' }),
  }),

  'mcp-cancel': fromHarness({
    case: 'mcpCancel',
    value: create(McpCancelSchema, { requestId: 'mcp-2' }),
  }),

  'skill-fetch': fromHarness({
    case: 'skillFetch',
    value: create(SkillFetchSchema, { requestId: 'skill-1', skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001' }),
  }),

  'skills-loaded': fromHarness({
    case: 'skillsLoaded',
    value: create(SkillsLoadedSchema, {
      loaded: ['pdf'],
      skipped: [create(SkillSkippedSchema, { skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000002', name: 'docx', reason: 'hash_mismatch' })],
    }),
  }),

  'login-url': fromHarness({
    case: 'loginUrl',
    value: create(LoginUrlSchema, { url: 'https://claude.com/cai/oauth/authorize?code=true&state=s1' }),
  }),

  'login-result': fromHarness({
    case: 'loginResult',
    value: create(LoginResultSchema, { success: true, error: 'e', accountEmail: 'a@example.com', organizationName: 'Org' }),
  }),

  'login-code': toHarness({
    case: 'loginCode',
    value: create(LoginCodeSchema, { code: 'c0de#s1' }),
  }),

  'skill-bundle': toHarness({
    case: 'skillBundle',
    value: create(SkillBundleSchema, {
      requestId: 'skill-1',
      skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001',
      bundle: new Uint8Array([0x50, 0x4b, 3, 4, 0]),
      sha256: new Uint8Array([1, 2, 3, 4]),
      error: 'z',
      errorKind: SkillErrorKind.GONE,
    }),
  }),

  'mcp-list-tools-result': toHarness({
    case: 'mcpListToolsResult',
    value: create(McpListToolsResultSchema, {
      requestId: 'mcp-1',
      toolsJson: '[{"name":"a","inputSchema":{}}]',
      error: 'x',
      errorKind: McpErrorKind.NEEDS_AUTH,
    }),
  }),

  'mcp-call-tool-result': toHarness({
    case: 'mcpCallToolResult',
    value: create(McpCallToolResultSchema, {
      requestId: 'mcp-2',
      contentJson: '[{"type":"text","text":"hi"}]',
      isError: true,
      structuredContentJson: '{"n":1}',
      error: 'y',
      errorKind: McpErrorKind.TIMEOUT,
    }),
  }),

  'compact-context': toHarness({
    case: 'compactContext',
    value: create(CompactContextSchema, { requestId: 'compact-1' }),
  }),

  'permission-rules': toHarness({
    case: 'permissionRules',
    value: create(PermissionRulesSchema, {
      rules: [
        create(PermissionRuleSchema, { toolName: 'Bash', ruleContent: 'npm test:*', tier: 'organization' }),
        create(PermissionRuleSchema, { toolName: 'WebFetch', ruleContent: 'domain:example.com', tier: 'install' }),
      ],
    }),
  }),

  'mcp-servers': toHarness({
    case: 'mcpServers',
    value: create(McpServersSchema, {
      servers: [
        create(McpServerSchema, { name: 'monarch', tier: McpTier.PROJECT }),
        create(McpServerSchema, { name: 'docs', tier: McpTier.INSTALL }),
      ],
    }),
  }),

  'session-context': toHarness({
    case: 'sessionContext',
    value: create(SessionContextSchema, { markdown: '# This session\n- Project: P. Session id: s1.\n' }),
  }),
};

// The shared fixture directory, resolved relative to this file so the result
// is the same when imported from src/ or from the dist/ build.
export const wireDir = join(
  fileURLToPath(new URL('../../..', import.meta.url)),
  'harness', 'hub', 'testdata', 'wire',
);

