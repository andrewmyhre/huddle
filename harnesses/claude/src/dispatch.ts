// The dispatch_agent MCP tool (IMM-2655, part of IMM-2650): the harness's
// replacement for the SDK's in-process Agent/Task sub-agent tool. A call
// sends FromHarness.dispatch_requested over the hub stream and stays pending
// until the server's ToHarness.dispatch_result for the same request id comes
// back; the server runs the sub-agent as a child session in its own pod
// (docs/design/subagent-pods.md) and enforces the caps, so nothing is
// decided here beyond "ask, then wait".
//
// The broker owns the pending calls. A call ends exactly once: by the
// server's result, by the call's own abort (the CLI cancelled it, e.g. an
// interrupt), or by failAll when the run itself ends (a stop, the query
// ending, process exit). An abort also sends
// FromHarness.dispatch_cancel for the request, so the server stops the child
// it started instead of leaving it to run on unwatched (IMM-2659). An
// aborted call settles on the server's error reply (bounded by
// DISPATCH_CANCEL_WAIT_MS). A turn interrupt (a person's new message) does
// NOT stop the child (IMM-3096): the harness sends dispatch_detach, the
// server keeps the child running as a background child, and the call ends at
// once with an ok result saying its result will arrive later as a new
// message. A Cancel turn is a cancel, not a detach (InterruptTurn.
// detach_children is false): the children stop. The detach is a handshake: the
// entry stays, marked detaching, until the server answers with a
// dispatch_result { detached }; a hub reconnect resends the detach, and a
// result that arrives while detaching is not dropped, the resent detach has
// the server deliver it to the parent as a new message. A call in the background (the server's default, IMM-3103, except for a single-reply
// session, which waits by default) is answered by the
// server at once with the child's id and title, so the turn can end. A hub stream ending and reconnecting does NOT end a
// call: the server's dispatch wait survives a reconnect and answers on the
// current stream (harness/hub Session.RespondDispatch), so the result still
// arrives on the new one.

import { randomUUID } from 'node:crypto';
import { createSdkMcpServer, tool } from '@anthropic-ai/claude-agent-sdk';
import type { McpSdkServerConfigWithInstance } from '@anthropic-ai/claude-agent-sdk';
import { create } from '@bufbuild/protobuf';
import { z } from 'zod/v4';
import { agentTools, type AgentsBroker } from './agents.js';
import { DispatchRequestedSchema, type DispatchRequested, type DispatchResult } from './gen/huddle/harness/v1/harness_pb.js';

/** The MCP server's name: the tool is mcp__huddle__dispatch_agent. */
export const DISPATCH_SERVER = 'huddle';
export const DISPATCH_TOOL_NAME = 'dispatch_agent';
/** The name the CLI gives the tool, and the name in the runner's allowlist. */
export const DISPATCH_TOOL = `mcp__${DISPATCH_SERVER}__${DISPATCH_TOOL_NAME}`;

/**
 * The most a dispatch call may stay pending, as the CLI's per-server tool
 * timeout (McpSdkServerConfig.timeout, a hard wall clock). The CLI's default
 * would end a long child's wait early; the wait is bounded by the parent's
 * own stop and the server's run cap instead, so this is only a backstop.
 */
export const DISPATCH_TIMEOUT_MS = 24 * 60 * 60 * 1000;

/** The CLI's per-call metadata key for the tool use id (read from the CLI binary, unverified live). */
const TOOL_USE_ID_META = 'claudecode/toolUseId';

export const DISPATCH_TOOL_DESCRIPTION =
  'Run a sub-agent in its own pod. The sub-agent works on the same project in a separate workspace, ' +
  'with its own memory and cpu limits, so a heavy task cannot take this session down. Give it a complete, self-contained prompt: ' +
  'it sees none of this conversation. By default the call returns at once with the sub-agent\'s session id and title and the sub-agent runs in the background: ' +
  'tell the person what you started and end your turn. When the sub-agent finishes, its result arrives as a new message starting "[Sub-agent finished]", which starts a new turn; ' +
  'messages from people are answered in the meantime, and a person\'s message does not stop the sub-agent. ' +
  'To track background sub-agents use list_agents and read_agent, and stop_agent to stop one. ' +
  'Set background: false to wait for the sub-agent and get its final reply in this call: use it only when you need the result within the same turn and the wait is short. ' +
  'A single-reply session (a sub-agent, or a workflow step session) cannot dispatch in the background, so for it the call waits by default. Several blocking calls in one message run in parallel. ' +
  'It fails with an error result when the sub-agent fails, is stopped or is refused (too many sub-agents running); then do the work yourself or retry later. ' +
  'A sub-agent has its own /repos that you cannot see: if it changed code there, tell it to push its branch to origin before it ends and to report the branch and head, then git fetch to see it.';

/** What a dispatch call asks for, from the model's tool input. */
export interface DispatchInput {
  prompt: string;
  agentType?: string;
  description?: string;
  image?: string;
  /** The launch profile the child runs under (IMM-2883), such as "coder". */
  profile?: string;
  /** The provider (id or name) and model the sub-agent runs; omitted means this session's (IMM-2882). */
  provider?: string;
  model?: string;
  /** Return at once with the child's session id and title; its result arrives later as a new message (IMM-3096). Omitted: the server decides (IMM-3103): background, or a wait for a single-reply session. */
  background?: boolean;
}

/** How a dispatch call ended: the child's reply, or why there is none. */
export type DispatchOutcome = { ok: true; text: string; branch: string; head: string } | { ok: false; error: string };

export const DISPATCH_LOST_REASON = 'this session ended before the sub-agent finished';
export const DISPATCH_UNREACHABLE_REASON = 'Huddle could not be reached to start the sub-agent; do the work yourself or try again later';
export const DISPATCH_CANCELLED_REASON = 'the dispatch was cancelled before the sub-agent finished';
/**
 * How long an aborted call waits for the server's error reply before it
 * settles with DISPATCH_CANCELLED_REASON: a little over twice the server's
 * 15s harness stop timeout, which bounds how long the server waits for the
 * child to stop (IMM-2659).
 */
export const DISPATCH_CANCEL_WAIT_MS = 35_000;
/** The ok result of a call whose turn was interrupted: the child was kept (IMM-3096). */
export const DISPATCH_DETACHED_TEXT =
  'Your turn was interrupted, so this call stopped waiting, but the sub-agent was NOT stopped: it continues in the background. Its result will arrive later as a new message starting "[Sub-agent finished]".';
export const DISPATCH_EMPTY_PROMPT_REASON = 'dispatch_agent needs a non-empty prompt';

interface Pending {
  settle: (o: DispatchOutcome) => void;
  /** Set once the call was aborted and dispatch_cancel sent: it now waits for the server's reply. */
  cancelling?: boolean;
  /**
   * The call asked for background: true, or left it unset (IMM-3103) and the
   * server may choose it: either way an immediate answer with a child id is a
   * background start. Only an explicit true is known to be background before
   * the answer.
   */
  background: boolean;
  /** The call omitted background, so the server decides and the harness learns the choice from the answer. */
  unset: boolean;
  /**
   * The call was settled by a turn interrupt that kept its child (IMM-3096).
   * The entry stays, only to receive the server's answer to the detach.
   */
  detaching?: boolean;
}

export class DispatchBroker {
  private readonly pending = new Map<string, Pending>();
  private readonly send: (req: DispatchRequested) => boolean;
  private readonly newId: () => string;
  private readonly sendCancel: (requestId: string) => boolean;
  private readonly cancelWaitMs: number;
  private readonly sendDetach: (requestId: string) => boolean;
  /** Set while a turn interrupt is under way: an abort then detaches instead of cancelling (IMM-3096). */
  private interrupting = false;
  /**
   * Whether an interrupt may keep the sub-agents running. False for a session
   * that is itself a sub-agent: it ends with its turn and could never receive a
   * background result, so there an interrupt cancels them.
   */
  canDetach = true;

  /**
   * send hands the request to the hub stream and says whether it went out
   * (false: no live stream). cancel withdraws a sent request (best effort:
   * the call is settled either way). newId is for tests.
   */
  constructor(
    send: (req: DispatchRequested) => boolean,
    newId: () => string = randomUUID,
    cancel: (requestId: string) => boolean = () => false,
    cancelWaitMs: number = DISPATCH_CANCEL_WAIT_MS,
    detach: (requestId: string) => boolean = () => false,
  ) {
    this.sendDetach = detach;
    this.cancelWaitMs = cancelWaitMs;
    this.send = send;
    this.newId = newId;
    this.sendCancel = cancel;
  }

  /** Withdraw a request from the server; never throws. */
  private cancelRequest(requestId: string): void {
    try {
      this.sendCancel(requestId);
    } catch {
      // best effort: a lost cancel leaves the child to the parent's own stop
    }
  }

  /** Leave a sent request's child running on the server; never throws. */
  private detachRequest(requestId: string): void {
    try {
      this.sendDetach(requestId);
    } catch {
      // best effort: the child then ends with the parent's stop, as before
    }
  }

  // Tool use ids the PreToolUse hook saw for dispatch_agent, with the prompt
  // each carried, oldest first. The CLI may not put the id in the MCP call's
  // _meta, but the hook always has it, so the call finds its id here by its
  // prompt. Bounded: a denied call never takes its entry.
  private readonly noted: Array<{ id: string; prompt: string }> = [];

  /** Record the tool use id of a dispatch_agent call about to run (from the PreToolUse hook). */
  noteToolUse(id: string, prompt: string): void {
    this.noted.push({ id, prompt });
    if (this.noted.length > 64) this.noted.shift();
  }

  /** Take (and forget) the oldest noted id whose prompt is this one, or ''. */
  takeToolUse(prompt: string): string {
    const i = this.noted.findIndex((n) => n.prompt === prompt);
    return i < 0 ? '' : this.noted.splice(i, 1)[0].id;
  }

  /** How many calls wait for a result. */
  size(): number {
    return this.pending.size;
  }

  /**
   * Ask the server to run a sub-agent and wait for its result. Never rejects.
   * toolCallId is the model's tool call (empty when the CLI gave none, in
   * which case the request id stands in so the server's own bookkeeping,
   * which matches children to calls by it, stays unambiguous).
   */
  dispatch(input: DispatchInput, toolCallId: string, signal?: AbortSignal): Promise<DispatchOutcome> {
    const prompt = input.prompt.trim() === '' ? '' : input.prompt;
    if (prompt === '') return Promise.resolve({ ok: false, error: DISPATCH_EMPTY_PROMPT_REASON });
    const profile = input.profile?.trim() ?? '';
    if (signal?.aborted) return Promise.resolve({ ok: false, error: DISPATCH_CANCELLED_REASON });
    // Background is the server's default (IMM-3103): an omitted background is
    // sent unset, and the server answers at once for a session that can
    // receive the result, or blocks for a single-reply one. An explicit value
    // is sent as asked.
    const background = input.background === true;
    const unset = input.background === undefined;
    const requestId = this.newId();
    return new Promise<DispatchOutcome>((resolve) => {
      let timer: ReturnType<typeof setTimeout> | undefined;
      const entry: Pending = {
        background,
        unset,
        settle: (o) => {
          if (timer) clearTimeout(timer);
          signal?.removeEventListener('abort', onAbort);
          resolve(o);
        },
      };
      // An abort withdraws the request, but the call is not settled until the
      // server answers (its error result carries any kept worktree) or the
      // wait runs out: the server yielded the parent's provider slot for the
      // call and takes it back before answering, and the tool result must
      // not release the parent's next step before that (IMM-2659, IMM-2654).
      const onAbort = (): void => {
        if (this.pending.get(requestId) !== entry || entry.cancelling || entry.detaching) return;
        if (this.interrupting) {
          // The abort is the interrupt's own: keep the child (IMM-3096). A
          // background call is answered at once by the server and has no wait
          // to end, so it stays pending for that answer.
          // An unset call has not learnt the server's choice: it detaches, and
          // the server only acks a detach for a call it ran in the background.
          if (entry.background) return;
          this.detach(requestId, entry);
          return;
        }
        entry.cancelling = true;
        this.cancelRequest(requestId);
        timer = setTimeout(() => {
          if (this.pending.delete(requestId)) entry.settle({ ok: false, error: DISPATCH_CANCELLED_REASON });
        }, this.cancelWaitMs);
      };
      signal?.addEventListener('abort', onAbort, { once: true });
      this.pending.set(requestId, entry);
      const req = create(DispatchRequestedSchema, {
        requestId,
        toolCallId: toolCallId || requestId,
        prompt,
        // The label is the child's title: the type if given, else the short description.
        agentType: input.agentType || input.description || '',
        image: input.image ?? '',
        profile,
        provider: input.provider ?? '',
        model: input.model ?? '',
        // Only what the model gave: unset is the server's to decide.
        ...(input.background === undefined ? {} : { background: input.background }),
      });
      let sent = false;
      try {
        sent = this.send(req);
      } catch {
        sent = false;
      }
      if (!sent && this.pending.delete(requestId)) {
        signal?.removeEventListener('abort', onAbort);
        resolve({ ok: false, error: DISPATCH_UNREACHABLE_REASON });
      }
    });
  }

  /**
   * The server's answer. An unknown request id (answered twice, or the call
   * already ended) is dropped, and false says so.
   */
  resolve(result: DispatchResult): boolean {
    const p = this.pending.get(result.requestId);
    if (!p) return false;
    if (p.detaching) {
      if (!result.detached) {
        // The result crossed the detach on the wire. It is not dropped: the
        // server holds it for the detach, which goes out again now, and
        // delivers it to the parent as a new message.
        this.detachRequest(result.requestId);
        return true;
      }
      this.pending.delete(result.requestId);
      return true;
    }
    if (result.detached) return true; // the answer to a detach this call never sent
    this.pending.delete(result.requestId);
    const startedBackground = (p.background || p.unset) && result.error === '' && result.childSessionId !== '' && result.text === '';
    p.settle(startedBackground ? backgroundOutcome(result) : outcomeFromWire(result));
    return true;
  }

  /**
   * A turn interrupt is about to be sent (IMM-3096): an abort that arrives
   * from here until detachAll or endInterrupt detaches its call instead of
   * cancelling it.
   */
  beginInterrupt(): void {
    this.interrupting = this.canDetach;
  }

  /** The interrupt failed: aborts cancel again. */
  endInterrupt(): void {
    this.interrupting = false;
  }

  /**
   * The parent's turn was interrupted by a person (IMM-3096): every pending
   * call ends with an ok result and its child is left running on the server
   * as a background child (dispatch_detach). A call already aborted and
   * cancelled keeps its cancel.
   */
  detachAll(): void {
    this.interrupting = false;
    if (!this.canDetach) {
      this.cancelAll();
      return;
    }
    for (const [id, p] of [...this.pending]) {
      if (p.detaching) continue;
      if (p.cancelling) {
        this.pending.delete(id);
        p.settle({ ok: false, error: DISPATCH_CANCELLED_REASON });
        continue;
      }
      // A background call has no wait to end: the server answers it at once
      // and the child is the server's to keep. It stays pending and settles
      // from that answer.
      if (p.background) continue;
      this.detach(id, p);
    }
  }

  /**
   * Settle call id ok and tell the server to keep its child. The entry stays,
   * detaching, until the server answers (resolve) so a result that crosses the
   * detach is not lost, and resendDetaches can repeat it.
   */
  private detach(id: string, p: Pending): void {
    p.detaching = true;
    this.detachRequest(id);
    p.settle({ ok: true, text: DISPATCH_DETACHED_TEXT, branch: '', head: '' });
  }

  /**
   * The hub accepted a stream (a reconnect): the server's answer to a detach
   * sent on the stream before may have been lost with it, and a detach sent
   * while there was no stream went nowhere (IMM-3096). Send every unanswered one
   * again; the server answers a repeat.
   */
  resendDetaches(): void {
    for (const [id, p] of this.pending) if (p.detaching) this.detachRequest(id);
  }

  /**
   * The parent's turn was interrupted: withdraw every pending request from
   * the server and end each call with an error (IMM-2659).
   */
  cancelAll(reason: string = DISPATCH_CANCELLED_REASON): void {
    this.interrupting = false;
    for (const [id, p] of [...this.pending]) {
      if (p.detaching) continue; // settled already; its child is the server's to keep
      this.pending.delete(id);
      if (!p.cancelling) this.cancelRequest(id);
      p.settle({ ok: false, error: reason });
    }
  }

  /** End every pending call with reason: nothing can answer them any more. */
  failAll(reason: string = DISPATCH_LOST_REASON): void {
    for (const [id, p] of [...this.pending]) {
      this.pending.delete(id);
      p.settle({ ok: false, error: reason });
    }
  }
}

/** The ok result of a background call: the child's id and title, and what happens next. */
function backgroundOutcome(r: DispatchResult): DispatchOutcome {
  const text =
    `Started sub-agent "${r.childTitle}" (session ${r.childSessionId}) in the background. It is running now; you can end your turn. ` +
    'When it finishes, its result arrives as a new message starting "[Sub-agent finished]".';
  return { ok: true, text, branch: '', head: '' };
}

/** A result with an error is a failure whatever else it carries. */
export function outcomeFromWire(r: DispatchResult): DispatchOutcome {
  if (r.error !== '') return { ok: false, error: r.error };
  return { ok: true, text: r.text, branch: r.branch, head: r.head };
}

/** The tool result text for an outcome: the reply, with the branch the child committed to when it names one. */
export function outcomeText(o: DispatchOutcome): string {
  if (!o.ok) return o.error;
  const where = o.branch ? `\n\n[The sub-agent committed to branch ${o.branch}${o.head ? ` at ${o.head}` : ''}.]` : '';
  const text = o.text === '' ? '(the sub-agent finished with no reply)' : o.text;
  return text + where;
}

function toolUseIdOf(extra: unknown): string {
  const meta = (extra as { _meta?: unknown } | undefined)?._meta;
  const id = meta && typeof meta === 'object' ? (meta as Record<string, unknown>)[TOOL_USE_ID_META] : undefined;
  return typeof id === 'string' ? id : '';
}

function signalOf(extra: unknown): AbortSignal | undefined {
  const s = (extra as { signal?: unknown } | undefined)?.signal;
  return s instanceof AbortSignal ? s : undefined;
}

/** The tool's handler: a failed dispatch is an error tool result, never a throw. */
export async function runDispatchTool(
  broker: DispatchBroker,
  args: { prompt: string; agent_type?: string; description?: string; image?: string; provider?: string; model?: string; profile?: string; background?: boolean },
  extra: unknown,
): Promise<{ content: Array<{ type: 'text'; text: string }>; isError?: true }> {
  const fromHook = broker.takeToolUse(args.prompt);
  const outcome = await broker.dispatch(
    { prompt: args.prompt, agentType: args.agent_type, description: args.description, image: args.image, provider: args.provider, model: args.model, profile: args.profile, background: args.background },
    // The call's own metadata first; else the hook's record. Taken either way
    // so a noted entry never outlives its call.
    toolUseIdOf(extra) || fromHook,
    signalOf(extra),
  );
  return { content: [{ type: 'text', text: outcomeText(outcome) }], ...(outcome.ok ? {} : { isError: true as const }) };
}

/**
 * The in-process MCP server that offers dispatch_agent and, given agents,
 * list_agents, read_agent and stop_agent (IMM-3097, agents.ts). A failed dispatch is
 * an error tool result (isError), never a throw, so the parent carries on.
 */
export function createDispatchServer(broker: DispatchBroker, agents?: AgentsBroker): McpSdkServerConfigWithInstance {
  const dispatchTool = tool(
    DISPATCH_TOOL_NAME,
    DISPATCH_TOOL_DESCRIPTION,
    {
      prompt: z.string().describe('The sub-agent\'s complete task. It sees none of this conversation.'),
      agent_type: z.string().optional().describe('A short label for the kind of sub-agent, such as "reviewer" or "explorer"; it titles the sub-agent\'s session.'),
      description: z.string().optional().describe('A few words on what the sub-agent does; used as its title when agent_type is not given.'),
      image: z.string().optional().describe('The id of a harness image the project allows, for a task that needs different tooling. Omit it to use this session\'s image.'),
      model: z.string().optional().describe('The model the sub-agent runs, when it should differ from this session\'s. The project must allow it; a refused model fails the call. Omit it to use this session\'s model.'),
      provider: z.string().optional().describe('The id or name of the provider the sub-agent runs on, when it should differ from this session\'s. Needs model too. Omit both to use this session\'s.'),
      background: z.boolean().optional().describe('Default true (false for a single-reply session, such as a sub-agent or a workflow step): return at once with the sub-agent\'s session id, end your turn, and its result arrives later as a new message that starts a new turn. Pass false to wait for the result in this call, only when you need it in this turn and the wait is short.'),
      profile: z.string().optional().describe('The name of a profile for the sub-agent, such as "coder" or "reviewer". The server resolves it to the model, tools and system prompt your project set for that role, and refuses an unknown name with the names available. A profile child gets no MCP servers, no skills and no sub-agents of its own. Omit it for the default launch.'),
    },
    (args, extra) => runDispatchTool(broker, args, extra),
    // IMM-3110: the CLI runs the tool calls of one turn together only for a tool
    // whose isConcurrencySafe is true, and for an MCP tool that is
    // annotations.readOnlyHint (else they run one after another, each waiting for
    // the one before it to answer). The hint is a scheduling flag here: it does
    // not skip the permission hook, which allows dispatch_agent by name. Calls
    // that block for a child's result also overlap, which is the point.
    { annotations: { readOnlyHint: true } },
  );
  return createSdkMcpServer({ name: DISPATCH_SERVER, tools: [dispatchTool, ...(agents ? agentTools(agents) : [])], timeout: DISPATCH_TIMEOUT_MS });
}
