// The list_agents, read_agent and stop_agent MCP tools (IMM-3097): how a
// parent manages the sub-agents it dispatched, now that a background child
// (IMM-3096) leaves it no pending call to hold. They sit on the same `huddle`
// MCP server as dispatch_agent (dispatch.ts createDispatchServer). Each call
// sends FromHarness.list_agents_requested, read_agent_requested or
// stop_agent_requested and stays pending until the server's
// ToHarness.agents_result with the same request id; the server decides what
// the caller may see (its own direct children only), so nothing is judged here.
//
// Version skew: a server that predates this does not answer, so the tools
// work only once a stream's Attached says agent_control (setSupported). Until
// then, and on a stream whose Attached did not say it, a call fails at once
// with an error result in words and sends nothing. A server newer than this
// harness is never asked: an older harness has no such tool.

import { randomUUID } from 'node:crypto';
import { tool } from '@anthropic-ai/claude-agent-sdk';
import { create } from '@bufbuild/protobuf';
import { z } from 'zod/v4';
import {
  ListAgentsRequestedSchema,
  ReadAgentRequestedSchema,
  StopAgentRequestedSchema,
  type AgentInfo,
  type AgentsResult,
  type ListAgentsRequested,
  type ReadAgentRequested,
  type StopAgentRequested,
} from './gen/huddle/harness/v1/harness_pb.js';

/** The tools' names on the `huddle` MCP server (dispatch.ts DISPATCH_SERVER), and as the CLI and the allowlist name them. */
export const LIST_AGENTS_TOOL_NAME = 'list_agents';
export const READ_AGENT_TOOL_NAME = 'read_agent';
export const STOP_AGENT_TOOL_NAME = 'stop_agent';
export const LIST_AGENTS_TOOL = `mcp__huddle__${LIST_AGENTS_TOOL_NAME}`;
export const READ_AGENT_TOOL = `mcp__huddle__${READ_AGENT_TOOL_NAME}`;
export const STOP_AGENT_TOOL = `mcp__huddle__${STOP_AGENT_TOOL_NAME}`;
export const AGENT_TOOLS: readonly string[] = [LIST_AGENTS_TOOL, READ_AGENT_TOOL, STOP_AGENT_TOOL];

export const AGENTS_UNSUPPORTED_REASON = 'this Huddle server cannot list, read or stop sub-agents yet; use the session id and the "[Sub-agent finished]" messages instead';
export const AGENTS_UNREACHABLE_REASON = 'Huddle could not be reached; try again later';
export const AGENTS_LOST_REASON = 'this session ended before Huddle answered';
export const AGENTS_CANCELLED_REASON = 'the call was cancelled before Huddle answered';
export const AGENTS_TIMEOUT_REASON = 'Huddle did not answer in time; try again later';
/** The most a call may wait: the server's stop waits up to 30s for the child, so a little over twice that. Pinned by TestAgentsHarnessWaitCoversTheStopBound in server/. */
export const AGENTS_WAIT_MS = 70_000;

export type AgentsOutcome = { ok: true; text: string } | { ok: false; error: string };

/** A request as FromHarness carries it. */
export type AgentsRequest =
  | { case: 'listAgentsRequested'; value: ListAgentsRequested }
  | { case: 'readAgentRequested'; value: ReadAgentRequested }
  | { case: 'stopAgentRequested'; value: StopAgentRequested };

interface Pending {
  settle: (o: AgentsOutcome) => void;
  kind: 'list' | 'read' | 'stop';
}

export class AgentsBroker {
  private readonly pending = new Map<string, Pending>();
  private readonly send: (req: AgentsRequest) => boolean;
  private readonly newId: () => string;
  private readonly waitMs: number;
  private supported = false;

  /** send hands the request to the hub stream and says whether it went out. */
  constructor(send: (req: AgentsRequest) => boolean, newId: () => string = randomUUID, waitMs: number = AGENTS_WAIT_MS) {
    this.send = send;
    this.newId = newId;
    this.waitMs = waitMs;
  }

  /** The stream's Attached said whether the server answers agent requests. */
  setSupported(v: boolean): void {
    this.supported = v;
  }

  size(): number {
    return this.pending.size;
  }

  list(signal?: AbortSignal): Promise<AgentsOutcome> {
    const requestId = this.newId();
    return this.call(requestId, 'list', { case: 'listAgentsRequested', value: create(ListAgentsRequestedSchema, { requestId }) }, signal);
  }

  read(sessionId: string, signal?: AbortSignal): Promise<AgentsOutcome> {
    const requestId = this.newId();
    return this.call(requestId, 'read', { case: 'readAgentRequested', value: create(ReadAgentRequestedSchema, { requestId, sessionId }) }, signal);
  }

  stop(sessionId: string, signal?: AbortSignal): Promise<AgentsOutcome> {
    const requestId = this.newId();
    return this.call(requestId, 'stop', { case: 'stopAgentRequested', value: create(StopAgentRequestedSchema, { requestId, sessionId }) }, signal);
  }

  /** Send req and wait for its answer. Never rejects. */
  private call(requestId: string, kind: Pending['kind'], req: AgentsRequest, signal?: AbortSignal): Promise<AgentsOutcome> {
    if (!this.supported) return Promise.resolve({ ok: false, error: AGENTS_UNSUPPORTED_REASON });
    if (signal?.aborted) return Promise.resolve({ ok: false, error: AGENTS_CANCELLED_REASON });
    return new Promise<AgentsOutcome>((resolve) => {
      const done = (o: AgentsOutcome): void => {
        clearTimeout(timer);
        signal?.removeEventListener('abort', onAbort);
        resolve(o);
      };
      const end = (error: string): void => {
        if (this.pending.delete(requestId)) done({ ok: false, error });
      };
      // A stop's effect on the server is not undone by an abort: the answer is simply dropped.
      const onAbort = (): void => end(AGENTS_CANCELLED_REASON);
      const timer = setTimeout(() => end(AGENTS_TIMEOUT_REASON), this.waitMs);
      signal?.addEventListener('abort', onAbort, { once: true });
      this.pending.set(requestId, { kind, settle: done });
      let sent = false;
      try {
        sent = this.send(req);
      } catch {
        sent = false;
      }
      if (!sent) end(AGENTS_UNREACHABLE_REASON);
    });
  }

  /** The server's answer; an unknown request id is dropped and false says so. */
  resolve(r: AgentsResult): boolean {
    const p = this.pending.get(r.requestId);
    if (!p) return false;
    this.pending.delete(r.requestId);
    p.settle(r.error !== '' ? { ok: false, error: r.error } : { ok: true, text: agentsText(p.kind, r) });
    return true;
  }

  /** End every pending call: nothing can answer them any more. */
  failAll(reason: string = AGENTS_LOST_REASON): void {
    for (const [id, p] of [...this.pending]) {
      this.pending.delete(id);
      p.settle({ ok: false, error: reason });
    }
  }
}

function elapsed(ms: bigint): string {
  const s = Math.round(Number(ms) / 1000);
  if (s < 60) return `${s}s`;
  const m = Math.floor(s / 60);
  return m < 60 ? `${m}m${s % 60}s` : `${Math.floor(m / 60)}h${m % 60}m`;
}

function agentLine(a: AgentInfo): string {
  const parts = [
    `session ${a.sessionId}`,
    `"${a.title}"`,
    a.state,
    a.background ? 'background' : 'blocking',
    `started ${new Date(Number(a.startedUnixMs)).toISOString()}`,
    `elapsed ${elapsed(a.elapsedMs)}`,
  ];
  if (a.branch) parts.push(`branch ${a.branch}${a.head ? ` at ${a.head}` : ''}`);
  if (a.error) parts.push(`error: ${a.error}`);
  return parts.join(', ');
}

/** The tool result text for a successful answer. */
export function agentsText(kind: Pending['kind'], r: AgentsResult): string {
  if (kind === 'list') return r.agents.length === 0 ? 'You have not dispatched any sub-agents.' : r.agents.map((a) => `- ${agentLine(a)}`).join('\n');
  const head = r.agents[0] ? agentLine(r.agents[0]) : '';
  if (kind === 'stop') return [head, r.text].filter((x) => x !== '').join('\n');
  const body = r.text === '' ? '(no reply yet)' : r.text;
  return `${head}\n\n${body}${r.truncated ? '\n\n[The text was cut: it is longer than the server returns.]' : ''}`;
}

type ToolResult = { content: Array<{ type: 'text'; text: string }>; isError?: true };

function asResult(o: AgentsOutcome): ToolResult {
  return { content: [{ type: 'text', text: o.ok ? o.text : o.error }], ...(o.ok ? {} : { isError: true as const }) };
}

function signalOf(extra: unknown): AbortSignal | undefined {
  const s = (extra as { signal?: unknown } | undefined)?.signal;
  return s instanceof AbortSignal ? s : undefined;
}

export const LIST_AGENTS_DESCRIPTION =
  'List the sub-agents you dispatched with dispatch_agent: each one\'s session id, title, state (starting, running, idle, finished, failed or stopped), when it started and how long it has run, whether it runs in the background, and the git branch and head once it reported them. Use it to see what is still running after a background dispatch.';
export const READ_AGENT_DESCRIPTION =
  'Read one of your sub-agents by session id: its state, and its final reply, or its latest message while it still runs. Long text is cut, and the result says so. A session that is not a sub-agent you dispatched yourself (another session\'s, or your sub-agent\'s own sub-agent) is refused.';
export const STOP_AGENT_DESCRIPTION =
  'Stop one of your sub-agents by session id, as if you were stopped: its own sub-agents stop with it. It waits until the sub-agent has ended. A stopped sub-agent\'s result is not delivered as a "[Sub-agent finished]" message; this call\'s answer is the word on it. Anything it did not commit or push to origin may be lost. A session that is not a sub-agent you dispatched yourself is refused.';

/** The three tools, for createDispatchServer to put beside dispatch_agent. */
export function agentTools(broker: AgentsBroker) {
  return [
    // IMM-3110: read-only, so the CLI runs them concurrently with dispatch_agent.
    tool(LIST_AGENTS_TOOL_NAME, LIST_AGENTS_DESCRIPTION, {}, async (_args, extra) => asResult(await broker.list(signalOf(extra))), { annotations: { readOnlyHint: true } }),
    tool(READ_AGENT_TOOL_NAME, READ_AGENT_DESCRIPTION, { session_id: z.string().describe('The sub-agent\'s session id, from list_agents or the background dispatch result.') }, async (args, extra) =>
      asResult(await broker.read(args.session_id, signalOf(extra))),
      { annotations: { readOnlyHint: true } },
    ),
    tool(STOP_AGENT_TOOL_NAME, STOP_AGENT_DESCRIPTION, { session_id: z.string().describe('The sub-agent\'s session id, from list_agents or the background dispatch result.') }, async (args, extra) =>
      asResult(await broker.stop(args.session_id, signalOf(extra))),
      { annotations: { destructiveHint: true } },
    ),
  ];
}
