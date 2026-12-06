// Copyright Immutable Software LLC
// SPDX-License-Identifier: AGPL-3.0-only

// Wire verification against the Go fixtures. The Go side (harness/hub/
// wire_test.go) encodes the same literals as <name>.bin under
// harness/hub/testdata/wire. For every fixture we:
//   1. decode the Go bytes and assert every field against the literals in
//      `expected` below (written out independently of src/wireFixtures.ts),
//   2. assert every field of the TS-built message is non-zero, so a field
//      dropped from src/wireFixtures.ts (or added to the proto without a
//      fixture value) reddens,
//   3. assert that re-encoding the decoded message is byte-identical to the
//      Go file (the TS codec is lossless over Go output),
//   4. assert that the message this package builds (src/wireFixtures.ts)
//      encodes byte-identically to the Go file,
//   5. write ts-<name>.bin so Go's TestWireFromTypeScript can read it back.
//
// pnpm test rewrites the ts-*.bin files as a side effect, only after step 4
// matched, so the tree stays clean. With WIRE_TS_MODE=compare (set by CI) it
// compares them instead and writes nothing. To write them without the test runner:
//   node --experimental-strip-types scripts/write-wire.ts
//
// The Go .bin files are the source of truth:
//   go test ./harness/hub -run TestWireFixtures -update

import type { Message } from '@bufbuild/protobuf';
import { reflect, type ReflectMessage } from '@bufbuild/protobuf/reflect';
import { existsSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { FromHarnessSchema, ToHarnessSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { wireDir, wireFixtures, type WireFixture } from './wireFixtures.js';

const hex = (bytes: Uint8Array | Buffer): string => Buffer.from(bytes).toString('hex');

function dump(message: unknown): string {
  try {
    return JSON.stringify(message, (_k, v) => (typeof v === 'bigint' ? `${v}n` : v));
  } catch {
    return String(message);
  }
}

function check(name: string, fixture: WireFixture): void {
  const goPath = join(wireDir, `${name}.bin`);
  if (!existsSync(goPath)) {
    throw new Error(
      `missing ${goPath}: run 'go test ./harness/hub -run TestWireFixtures -update' from the repo root first`,
    );
  }
  const goBytes = readFileSync(goPath);
  const goHex = hex(goBytes);

  // 3: the TS codec round-trips the Go bytes without loss.
  const roundTrip = hex(fixture.encode(fixture.decode(goBytes)));
  expect(roundTrip, `${name}: decoding the Go fixture and re-encoding it changed the bytes\ngo: ${goHex}\nts: ${roundTrip}`).toBe(goHex);

  // 4: the TS-built message encodes identically to the Go fixture.
  const tsBytes = fixture.encode(fixture.message);
  expect(
    hex(tsBytes),
    `${name}: the TS-built message does not encode like the Go fixture\ngo:  ${goHex}\nts:  ${hex(tsBytes)}\ngo message:  ${dump(fixture.decode(goBytes))}\nts message:  ${dump(fixture.message)}`,
  ).toBe(goHex);

  // 5: hand the bytes to the Go side. CI sets WIRE_TS_MODE=compare: the
  // workspace is shared with steps that read these tracked files in parallel
  // (TestWireFromTypeScript), and a write truncates the file first, so CI
  // checks the committed file against what this package encodes and writes
  // nothing (IMM-2543). Developers leave it unset and the file is rewritten.
  const tsPath = join(wireDir, `ts-${name}.bin`);
  if (process.env.WIRE_TS_MODE === 'compare') {
    const committed = existsSync(tsPath) ? hex(readFileSync(tsPath)) : '<missing>';
    expect(
      committed,
      `${name}: the committed ts-${name}.bin differs from what this package encodes; run 'pnpm test' without WIRE_TS_MODE=compare and commit the result`,
    ).toBe(hex(tsBytes));
    return;
  }
  mkdirSync(wireDir, { recursive: true });
  writeFileSync(tsPath, tsBytes);
}

// Field values of the Go fixtures, written out literally. Enum fields use
// their numeric values so this file does not lean on the generated names.
const at = { seconds: 1700000000n, nanos: 5 };
const event = (seq: bigint, kind: { case: string; value: object }) => ({
  msg: { case: 'agentEvent', value: { agentId: 'agent-1', seq, at, kind } },
});
const expected: Record<string, object> = {
  hello: {
    msg: {
      case: 'hello',
      value: {
        harnessId: 'claude-code',
        harnessKind: 'claude-agent-sdk',
        harnessVersion: '2.1.60',
        capabilities: {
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
          thoughtEvents: true,
        questionRequests: true,
          structuredOutput: true,
          promptConsumed: true,
          inlineMediaTypes: ['image/png', 'application/pdf'],
          attachmentFiles: true,
          projectPermissionRules: true,
          liveMcpServers: true,
          liveSessionContext: true,
          repoClones: true,
          sessionGoal: true,
          dispatchBackgroundDefault: true,
          compactContext: true,
          contextUsageEvents: true,
        },
      },
    },
  },
  'dispatch-requested': {
    msg: { case: 'dispatchRequested', value: { requestId: 'dispatch-1', toolCallId: 'tool-1', prompt: 'review the diff', agentType: 'reviewer', image: 'img-1', provider: 'local', model: 'qwen3', profile: 'coder', background: true } },
  },
  'dispatch-requested-background-false': {
    msg: { case: 'dispatchRequested', value: { requestId: 'dispatch-1', toolCallId: 'tool-1', prompt: 'review the diff', agentType: 'reviewer', image: 'img-1', provider: 'local', model: 'qwen3', profile: 'coder', background: false } },
  },
  'dispatch-requested-background-unset': {
    msg: { case: 'dispatchRequested', value: { requestId: 'dispatch-1', toolCallId: 'tool-1', prompt: 'review the diff', agentType: 'reviewer', image: 'img-1', provider: 'local', model: 'qwen3', profile: 'coder' } },
  },
  'dispatch-detach': {
    msg: { case: 'dispatchDetach', value: { requestId: 'dispatch-1' } },
  },
  'dispatch-cancel': {
    msg: { case: 'dispatchCancel', value: { requestId: 'dispatch-1' } },
  },
  'list-agents-requested': {
    msg: { case: 'listAgentsRequested', value: { requestId: 'agents-1' } },
  },
  'read-agent-requested': {
    msg: { case: 'readAgentRequested', value: { requestId: 'agents-2', sessionId: 'c1' } },
  },
  'stop-agent-requested': {
    msg: { case: 'stopAgentRequested', value: { requestId: 'agents-3', sessionId: 'c1' } },
  },
  'agents-result': {
    msg: {
      case: 'agentsResult',
      value: {
        requestId: 'agents-1',
        error: 'none',
        text: 'partial',
        truncated: true,
        agents: [{ sessionId: 'c1', title: 'reviewer', state: 'finished', startedUnixMs: 1780000000000n, elapsedMs: 4500n, background: true, branch: 'huddle/c1', head: 'abc123', error: 'e' }],
      },
    },
  },
  'worktree-report': {
    msg: { case: 'worktreeReport', value: { path: '/workspace/.huddle/worktrees/c1', branch: 'huddle/c1', head: 'abc123', hasCommits: true, dirty: true, error: 'could not remove', state: 'kept' } },
  },
  'repo-clone-report': { msg: { case: 'repoCloneReport', value: { repository: 'acme/api', path: '/repos/api', status: 'failed', reason: 'the folder holds something that is not a clone of this repository' } } },
  'goal-outcome': {
    msg: { case: 'goalOutcome', value: { status: 'blocked', text: 'needs the production key', goalVersion: '2026-12-04T10:00:00.123456Z' } },
  },
  'goal-proposal': {
    msg: { case: 'goalProposal', value: { objective: 'ship the report', criteria: 'tests pass\nPR open', note: 'the owner asked for it in chat' } },
  },
  'session-goal': {
    msg: { case: 'sessionGoal', value: { cleared: true, objective: 'ship the report', criteria: 'tests pass\nPR open', version: '2026-12-04T10:00:00.123456Z' } },
  },
  'branch-report': { msg: { case: 'branchReport', value: { branch: 'feat/imm-2952-session-branch' } } },
  heartbeat: { msg: { case: 'heartbeat', value: { sentAt: at } } },
  'event-agent-started': event(1n, {
    case: 'agentStarted',
    value: {
      parentAgentId: 'agent-0',
      parentToolCallId: 'call_0',
      name: 'main',
      model: 'opus-4-8',
      provider: 'anthropic',
      background: true,
      sessionId: 'sess-1',
    },
  }),
  'event-state-changed': event(2n, {
    case: 'stateChanged',
    value: { state: 4, reason: 'tool permission', activity: 2 },
  }),
  'event-tool-started': event(3n, {
    case: 'toolStarted',
    value: { toolCallId: 'call_1', name: 'Write', inputSummary: 'wrote src/x.ts', inputJson: '{"file_path":"src/x.ts"}', inputTruncated: true },
  }),
  'event-tool-finished': event(4n, {
    case: 'toolFinished',
    value: { toolCallId: 'call_1', status: 4, error: 'denied by policy', output: 'wrote 12 bytes', outputTruncated: true },
  }),
  'event-turn-started': event(5n, {
    case: 'turnStarted',
    value: { turnId: 'turn-1', promptId: 'prompt-1' },
  }),
  'event-turn-completed': event(6n, {
    case: 'turnCompleted',
    value: {
      turnId: 'turn-1',
      promptId: 'prompt-1',
      success: true,
      error: 'partial output',
      structuredOutput: {
        kind: { case: 'structValue', value: { fields: { answer: { kind: { case: 'stringValue', value: 'yes' } } } } },
      },
      failure: 1,
    },
  }),
  'event-message': event(7n, { case: 'message', value: { text: 'hello' } }),
  'event-agent-finished': event(8n, {
    case: 'agentFinished',
    value: { state: 6, error: 'rate limited' },
  }),
  'event-hook': event(9n, {
    case: 'hook',
    value: {
      name: 'PreToolUse',
      payloadJson: '{"tool_name":"Bash"}',
      truncated: true,
      category: 4,
      source: 1,
      turnId: 'turn-1',
      toolCallId: 'call_1',
      toolName: 'Bash',
      sdkAgentId: 'sdk-agent-1',
      error: 'hook timed out',
    },
  }),
  'event-provider-error': event(10n, {
    case: 'providerError',
    value: {
      statusCode: 503,
      kind: 'server_error',
      message: 'loading model',
      retrying: true,
      attempt: 2,
      maxRetries: 10,
      retryDelayMs: 1200,
    },
  }),
  'event-compaction': event(11n, {
    case: 'compaction',
    value: { phase: 2, trigger: 2, requestId: 'compact-1', error: 'not enough messages to compact' },
  }),
  'event-context-usage': event(22n, {
    case: 'contextUsage',
    value: { usedTokens: 41000n, windowTokens: 200000n, estimated: true, model: 'claude-sonnet-4-6' },
  }),
  'event-background-tasks-changed': event(24n, {
    case: 'backgroundTasksChanged',
    value: { tasks: [{ taskId: 'bf6x', kind: 1, description: 'gh pr checks --watch', startedAt: at }] },
  }),
  'event-agent-model-changed': event(23n, {
    case: 'agentModelChanged',
    value: { model: 'claude-haiku-4-5' },
  }),
  'event-workspace-changed': event(12n, {
    case: 'workspaceChanged',
    value: { cwd: '/work/src', worktreePath: '/work/.worktrees/fix', worktreeRemoved: true },
  }),
  'event-task-updated': event(13n, {
    case: 'taskUpdated',
    value: { taskId: 'task-1', subject: 'write the tests', status: 2 },
  }),
  'event-progress': event(14n, {
    case: 'progress',
    value: { summary: 'writing the wire tests', lastTool: 'Write' },
  }),
  'event-usage': event(15n, {
    case: 'usage',
    value: {
      inputTokens: 1200n,
      outputTokens: 300n,
      cacheReadTokens: 800n,
      cacheWriteTokens: 200n,
      costUsd: 0.045,
      model: 'claude-sonnet-4-6',
      turnId: 'turn-1',
    },
  }),
  snapshot: {
    msg: {
      case: 'snapshot',
      value: {
        requestId: 'req-1',
        takenAt: at,
        agents: [
          {
            agentId: 'agent-1',
            parentAgentId: 'agent-0',
            parentToolCallId: 'call_0',
            name: 'main',
            model: 'opus-4-8',
            provider: 'anthropic',
            state: 2,
            toolsInFlight: [{ toolCallId: 'call_1', name: 'Bash', status: 1, startedAt: at }],
            lastSeq: 7n,
            updatedAt: at,
            sessionId: 'sess-1',
            background: true,
            activity: 1,
            cwd: '/work',
            worktreePath: '/work/.worktrees/fix',
            tasks: [{ taskId: 'task-1', subject: 'write the tests', status: 3 }],
            backgroundTasks: [{ taskId: 'bf6x', kind: 2, description: 'tail -f build.log', startedAt: at }],
            pendingQuestions: [{ requestId: 'q-1', toolCallId: 'call_1' }],
            pendingPermissions: [
              {
                requestId: 'perm-1',
                toolCallId: 'call_1',
                toolName: 'Bash',
                inputJson: '{"command":"ls"}',
                suggestions: [{ allow: true, rule: 'allow Bash(ls) for this session', suggestionId: 's0', toolName: 'Bash', ruleContent: 'ls' }],
                inputTruncated: true,
                targetRealPath: '/work/x',
                cwdRealPath: '/work',
                targetRootRealPath: '/repos/x',
              },
            ],
          },
          {
            agentId: 'agent-2',
            parentAgentId: 'agent-1',
            parentToolCallId: 'call_1',
            name: 'researcher',
            model: 'sonnet-4-6',
            provider: 'bedrock',
            state: 3,
            toolsInFlight: [{ toolCallId: 'call_2', name: 'Read', status: 2, startedAt: at }],
            lastSeq: 3n,
            updatedAt: at,
            sessionId: 'sess-2',
            background: true,
            activity: 4,
            cwd: '/work/sub',
            worktreePath: '/work/.worktrees/sub',
            tasks: [{ taskId: 'task-2', subject: 'read the docs', status: 1 }],
            backgroundTasks: [{ taskId: 'bf7y', kind: 3, description: 'review the diff', startedAt: at }],
            pendingPermissions: [
              {
                requestId: 'perm-2',
                toolCallId: 'call_2',
                toolName: 'Write',
                inputJson: '{"file_path":"x"}',
                suggestions: [{ allow: true, rule: 'allow Write(x) for this session', suggestionId: 's1', toolName: 'Write', ruleContent: 'x' }],
                inputTruncated: true,
                targetRealPath: '/work/x',
                cwdRealPath: '/work',
                targetRootRealPath: '/repos/x',
              },
            ],
          },
        ],
      },
    },
  },
  'event-permission-requested': event(16n, {
    case: 'permissionRequested',
    value: {
      requestId: 'perm-1',
      toolCallId: 'call_1',
      toolName: 'Bash',
      inputJson: '{"command":"npm test"}',
      suggestions: [{ allow: true, rule: 'allow Bash(npm test:*) for this session', suggestionId: 's0', toolName: 'Bash', ruleContent: 'npm test:*' }],
      inputTruncated: true,
      targetRealPath: '/work/x',
      cwdRealPath: '/work',
      targetRootRealPath: '/repos/x',
    },
  }),
  'event-permission-resolved': event(17n, {
    case: 'permissionResolved',
    value: { requestId: 'perm-1', outcome: 2, answeredBy: 1, answerer: 'user-1', rule: 'Bash(npm test:*)' },
  }),
  'event-thought': event(18n, {
    case: 'thought',
    value: { text: 'The user wants a count. Let me list the directory.' },
  }),
  'event-prompt-consumed': event(21n, { case: 'promptConsumed', value: { promptId: 'prompt-2' } }),
  'event-question-asked': event(19n, {
    case: 'questionAsked',
    value: {
      requestId: 'q-1',
      toolCallId: 'call_q',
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
    },
  }),
  'event-question-answered': event(20n, {
    case: 'questionAnswered',
    value: {
      requestId: 'q-1',
      outcome: 1,
      answers: [{ question: 'Which sizes?', selected: ['S', 'L'], custom: 'XL too', discuss: true, answer: 'S, L, XL too' }],
      answeredBy: 1,
      answerer: 'user-1',
    },
  }),
  prompt: {
    msg: {
      case: 'prompt',
      value: {
        promptId: 'prompt-1',
        text: 'ship it',
        outputSchema: { type: 'object' },
        // A Buffer, as decoding from a read file gives one: toMatchObject
        // tells it from a plain Uint8Array.
        attachments: [
          { mediaType: 'image/png', data: Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x00, 0xff]), name: 'a.png', inline: true },
          { mediaType: 'application/pdf', data: Buffer.from([0x25, 0x50, 0x44, 0x46]), name: 'b.pdf', inline: true },
        ],
      },
    },
  },
  'snapshot-request': { msg: { case: 'snapshotRequest', value: { requestId: 'req-1' } } },
  attached: {
    msg: { case: 'attached', value: { appliedSeq: { 'agent-1': 7n, 'agent-2': 3n }, agentControl: true } },
  },
  'permission-decision': {
    msg: {
      case: 'permissionDecision',
      value: {
        requestId: 'perm-1',
        allow: true,
        message: 'yes, run it',
        answeredBy: 1,
        updatedInput: '{"command":"npm test -- --run"}',
        answerer: 'user-1',
        suggestionIds: ['s0'],
      },
    },
  },
  'question-answer': {
    msg: {
      case: 'questionAnswer',
      value: {
        requestId: 'q-1',
        replies: [{ selected: ['S', 'L'], custom: 'XL too', discuss: true }],
        answeredBy: 1,
        answerer: 'user-1',
      },
    },
  },
  'interrupt-turn': {
    msg: { case: 'interruptTurn', value: { turnId: 'turn-1', detachChildren: true } },
  },
  'dispatch-result': {
    msg: { case: 'dispatchResult', value: { requestId: 'dispatch-1', text: 'two findings', error: 'none', branch: 'huddle/c1', head: 'abc123', childSessionId: 'c1', childTitle: 'reviewer', detached: true } },
  },
  'mcp-list-tools': {
    msg: { case: 'mcpListTools', value: { requestId: 'mcp-1', server: 'monarch' } },
  },
  'mcp-call-tool': {
    msg: { case: 'mcpCallTool', value: { requestId: 'mcp-2', server: 'monarch', tool: 'get_accounts', argumentsJson: '{"limit":5}' } },
  },
  'mcp-cancel': {
    msg: { case: 'mcpCancel', value: { requestId: 'mcp-2' } },
  },
  'skill-fetch': {
    msg: { case: 'skillFetch', value: { requestId: 'skill-1', skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001' } },
  },
  'skills-loaded': {
    msg: { case: 'skillsLoaded', value: { loaded: ['pdf'], skipped: [{ skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000002', name: 'docx', reason: 'hash_mismatch' }] } },
  },
  'login-url': {
    msg: { case: 'loginUrl', value: { url: 'https://claude.com/cai/oauth/authorize?code=true&state=s1' } },
  },
  'login-result': {
    msg: { case: 'loginResult', value: { success: true, error: 'e', accountEmail: 'a@example.com', organizationName: 'Org' } },
  },
  'login-code': {
    msg: { case: 'loginCode', value: { code: 'c0de#s1' } },
  },
  'skill-bundle': {
    msg: {
      case: 'skillBundle',
      value: { requestId: 'skill-1', skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001', bundle: Buffer.from([0x50, 0x4b, 3, 4, 0]), sha256: Buffer.from([1, 2, 3, 4]), error: 'z', errorKind: 2 },
    },
  },
  'mcp-list-tools-result': {
    msg: { case: 'mcpListToolsResult', value: { requestId: 'mcp-1', toolsJson: '[{"name":"a","inputSchema":{}}]', error: 'x', errorKind: 2 } },
  },
  'mcp-call-tool-result': {
    msg: {
      case: 'mcpCallToolResult',
      value: { requestId: 'mcp-2', contentJson: '[{"type":"text","text":"hi"}]', isError: true, structuredContentJson: '{"n":1}', error: 'y', errorKind: 4 },
    },
  },
  'compact-context': {
    msg: { case: 'compactContext', value: { requestId: 'compact-1' } },
  },
  'permission-rules': {
    msg: {
      case: 'permissionRules',
      value: {
        rules: [
          { toolName: 'Bash', ruleContent: 'npm test:*' },
          { toolName: 'WebFetch', ruleContent: 'domain:example.com' },
        ],
      },
    },
  },
  'mcp-servers': {
    msg: {
      case: 'mcpServers',
      value: {
        servers: [
          { name: 'monarch', tier: 3 },
          { name: 'docs', tier: 1 },
        ],
      },
    },
  },
  'session-context': {
    msg: { case: 'sessionContext', value: { markdown: '# This session\n- Project: P. Session id: s1.\n' } },
  },
};

// Fields a fixture leaves unset on purpose: an optional field's absence is a
// case on the wire (IMM-3103). harness/hub/wire_test.go lists the same paths.
const unsetOnPurpose = new Set(['dispatch-requested-background-unset.dispatch_requested.background']);

// Collects the path of every field (recursively) that holds its zero value.
// Only the selected member of a oneof is required, but a oneof must be set.
function unsetFields(path: string, r: ReflectMessage, out: string[]): void {
  for (const oneof of r.oneofs) {
    if (r.oneofCase(oneof) === undefined) out.push(`${path}.${oneof.name}`);
  }
  for (const field of r.fields) {
    if (field.oneof && r.oneofCase(field.oneof) !== field) continue;
    const at = `${path}.${field.name}`;
    if (!r.isSet(field)) {
      if (unsetOnPurpose.has(at)) continue;
      out.push(at);
      continue;
    }
    if (field.fieldKind === 'list') {
      if (field.listKind !== 'message') continue;
      let i = 0;
      for (const item of r.get(field)) {
        unsetFields(`${at}[${i}]`, item as ReflectMessage, out);
        i += 1;
      }
    } else if (field.fieldKind === 'message') {
      unsetFields(at, r.get(field), out);
    }
  }
}

function reflectFixture(message: Message): ReflectMessage {
  return message.$typeName === FromHarnessSchema.typeName
    ? reflect(FromHarnessSchema, message as never)
    : reflect(ToHarnessSchema, message as never);
}

describe('wire fixtures (Go <-> TypeScript)', () => {
  it('asserts field values for exactly the fixtures that exist', () => {
    expect(Object.keys(wireFixtures).sort()).toEqual(Object.keys(expected).sort());
  });

  for (const name of Object.keys(wireFixtures)) {
    it(`${name}: the Go fixture decodes to the expected field values`, () => {
      const goBytes = readFileSync(join(wireDir, `${name}.bin`));
      const decoded = wireFixtures[name].decode(goBytes);
      expect(decoded).toMatchObject(expected[name]);
      // An unset optional field is absent, not false (IMM-3103).
      if (name.endsWith('-background-unset')) {
        expect((decoded as unknown as { msg: { value: { background?: boolean } } }).msg.value.background).toBeUndefined();
      }
    });

    it(`${name}: the TS-built message sets every field`, () => {
      const missing: string[] = [];
      unsetFields(name, reflectFixture(wireFixtures[name].message), missing);
      expect(missing).toEqual([]);
    });

    it(`${name}: identical to the Go fixture`, () => check(name, wireFixtures[name]));
  }
});
