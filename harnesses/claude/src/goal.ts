// The session goal (IMM-3058, epic IMM-2949): a Stop hook that holds the agent
// to the goal a person set, and the goal_report tool the agent ends it with.
//
// The server gives the goal at launch (HUDDLE_SESSION_GOAL) and on every edit
// or clear (ToHarness.session_goal). While it is active, an attempt to end the
// turn is blocked, with a reason that asks the agent to check each criterion
// against evidence, until the agent calls goal_report with status "met" (the
// text is the evidence) or "blocked" (the text says why it needs the owner).
// Either report ends the loop for that goal version and goes to the server as
// a GoalOutcome. The loop is bounded: after `limit` blocked stops (counted
// per harness process and per goal version, not only consecutive ones) the
// hook lets the stop through and tells the server (status "stop_limit"), so a
// stuck agent cannot spin forever. After that the goal is not enforced again
// for the rest of this process unless a person edits it. A resume or relaunch
// is a new process with a fresh count, so the goal is enforced again: at most
// `limit` blocked stops per resume. A person's stop, cancel or interrupt is
// never blocked and is not counted.
//
// Why a tool and not the agent's words: free text would have to be parsed for
// a verdict, and "all criteria met, except..." parses either way. A tool call
// has a typed status the harness can trust without interpreting prose, and it
// is recorded the moment it is made, so the hook that runs later only checks a
// field. The tool is registered on every query and is a no-op while there is
// no goal, so a goal that arrives mid-run needs no new query.

import { createSdkMcpServer, tool } from '@anthropic-ai/claude-agent-sdk';
import type { HookCallback, McpSdkServerConfigWithInstance } from '@anthropic-ai/claude-agent-sdk';
import { z } from 'zod/v4';

/** The launch variable carrying the active goal as JSON {objective, criteria, version}. */
export const SESSION_GOAL_ENV = 'HUDDLE_SESSION_GOAL';
/** The variable that sets how many blocked stops, per harness process and goal version, end the enforcement (default 3). */
export const GOAL_STOP_LIMIT_ENV = 'HUDDLE_GOAL_STOP_LIMIT';
export const DEFAULT_GOAL_STOP_LIMIT = 3;
/** The most a limit may be set to: a bound on how long a stuck agent can be held. */
export const MAX_GOAL_STOP_LIMIT = 20;

/** The in-process MCP server: the tool is mcp__huddle_goal__goal_report. */
export const GOAL_SERVER = 'huddle_goal';
export const GOAL_TOOL_NAME = 'goal_report';
export const GOAL_TOOL = `mcp__${GOAL_SERVER}__${GOAL_TOOL_NAME}`;
/** The tool that proposes a goal for the owner to approve (IMM-3060). */
export const GOAL_PROPOSE_TOOL_NAME = 'goal_propose';
export const GOAL_PROPOSE_TOOL = `mcp__${GOAL_SERVER}__${GOAL_PROPOSE_TOOL_NAME}`;
/** The most proposals one harness process sends: a stuck agent cannot flood the owner. The server keeps one, the newest. */
export const MAX_PROPOSALS = 10;
const MAX_OBJECTIVE_CHARS = 300;
const MAX_NOTE_CHARS = 1000;

/** The most text one report carries; the server holds at most this many characters. */
const MAX_REPORT_CHARS = 4000;

export interface GoalSpec {
  objective: string;
  criteria: string;
  /** The goal's version, echoed in every outcome so the server can tell a stale report. */
  version: string;
}

/** What goes to the server: a GoalOutcome's fields. */
export interface GoalOutcomeOut {
  status: 'met' | 'blocked' | 'stop_limit';
  text: string;
  goalVersion: string;
}

/** The goal in HUDDLE_SESSION_GOAL, or undefined when it is absent or unusable. */
export function parseGoalEnv(raw: string | undefined): GoalSpec | undefined {
  if (!raw) return undefined;
  try {
    const v = JSON.parse(raw) as Record<string, unknown>;
    if (typeof v.objective !== 'string' || v.objective === '' || typeof v.version !== 'string' || v.version === '') return undefined;
    return { objective: v.objective, criteria: typeof v.criteria === 'string' ? v.criteria : '', version: v.version };
  } catch {
    return undefined;
  }
}

/** The stop limit in env: a whole number from 1 to MAX_GOAL_STOP_LIMIT, else the default. */
export function goalStopLimit(raw: string | undefined): number {
  if (raw === undefined || !/^\d+$/.test(raw.trim())) return DEFAULT_GOAL_STOP_LIMIT;
  const n = Number(raw.trim());
  return n >= 1 && n <= MAX_GOAL_STOP_LIMIT ? n : DEFAULT_GOAL_STOP_LIMIT;
}

/** What goes to the server for a proposal: a GoalProposal's fields. */
export interface GoalProposalOut {
  objective: string;
  criteria: string;
  note: string;
}

export interface GoalEnforcerOptions {
  limit: number;
  /** Sends a proposal to the server; false when there is no live stream. Without it a proposal is refused. */
  sendProposal?: (p: GoalProposalOut) => boolean;
  /** Sends an outcome to the server; false when there is no live stream (it is sent again later). */
  send: (o: GoalOutcomeOut) => boolean;
}

/** One session's goal state: what is active, what was reported, how many stops were blocked. */
export class GoalEnforcer {
  private goal: GoalSpec | undefined;
  /** Set once the agent reported, or the limit was reached, for the current version. */
  private settled = false;
  private blocked = 0;
  private unsent: GoalOutcomeOut[] = [];
  private proposals = 0;

  constructor(private readonly opts: GoalEnforcerOptions) {}

  /** Replace the goal: undefined clears it. A new version starts the count again. */
  set(spec: GoalSpec | undefined): void {
    if (spec === undefined) {
      this.goal = undefined;
      this.settled = false;
      this.blocked = 0;
      return;
    }
    if (this.goal?.version === spec.version) return;
    this.goal = { ...spec };
    this.settled = false;
    this.blocked = 0;
  }

  /** Whether stops are being blocked right now. */
  enforcing(): boolean {
    return this.goal !== undefined && !this.settled;
  }

  current(): GoalSpec | undefined {
    return this.goal ? { ...this.goal } : undefined;
  }

  /** The tool's work: record a report, send it, and say what happens next. */
  report(status: string, text: string): { ok: boolean; text: string } {
    const goal = this.goal;
    if (goal === undefined) return { ok: true, text: 'There is no active goal, so there is nothing to report.' };
    if (status !== 'met' && status !== 'blocked') return { ok: false, text: 'status must be "met" or "blocked".' };
    const body = text.trim().slice(0, MAX_REPORT_CHARS);
    if (body === '') {
      return { ok: false, text: status === 'met' ? 'Say which evidence shows each criterion is met, then report again.' : 'Say why you are blocked and what you need from the owner, then report again.' };
    }
    if (this.settled) return { ok: true, text: 'The goal has already been reported on. You may finish.' };
    this.settled = true;
    this.blocked = 0;
    this.deliver({ status, text: body, goalVersion: goal.version });
    return {
      ok: true,
      text: status === 'met' ? 'Recorded: the goal is met. You may finish.' : 'Recorded: you are blocked and the owner has been told. You may finish.',
    };
  }

  /**
   * The propose tool's work (IMM-3060): send the owner a goal to approve. It
   * never touches the active goal, whatever it is: only a person changes the
   * goal, and the server keeps this as the one pending proposal, replacing an
   * earlier one. A bounded number per process; one that did not reach the
   * server is not queued, because the agent is told and may propose again.
   */
  propose(objective: string, criteria: string, note: string): { ok: boolean; text: string } {
    const obj = objective.trim();
    const crit = criteria.trim();
    if (obj === '') return { ok: false, text: 'objective must not be empty: say in one line what the session should achieve.' };
    if ([...obj].length > MAX_OBJECTIVE_CHARS) return { ok: false, text: `objective must be at most ${MAX_OBJECTIVE_CHARS} characters.` };
    if (/[\u0000-\u001f\u007f]/.test(obj)) return { ok: false, text: 'objective must be one line with no control character.' };
    if ([...crit].length > MAX_REPORT_CHARS) return { ok: false, text: `criteria must be at most ${MAX_REPORT_CHARS} characters.` };
    const n = note.trim();
    if ([...n].length > MAX_NOTE_CHARS) return { ok: false, text: `note must be at most ${MAX_NOTE_CHARS} characters.` };
    if (this.proposals >= MAX_PROPOSALS) return { ok: false, text: 'You have proposed enough goals in this session. Wait for the owner to decide.' };
    if (!this.opts.sendProposal || !this.opts.sendProposal({ objective: obj, criteria: crit, note: n })) {
      return { ok: false, text: 'The proposal could not be sent right now. Try again in a moment.' };
    }
    this.proposals++;
    return { ok: true, text: 'Proposed; the owner will decide. The session goal has not changed and only the owner can change it.' };
  }

  /** The Stop hook's decision: block the stop, or let it through. */
  decide(): { block: true; reason: string } | undefined {
    this.retry();
    const goal = this.goal;
    if (goal === undefined || this.settled) return undefined;
    if (this.blocked >= this.opts.limit) {
      this.settled = true;
      const n = this.blocked;
      this.blocked = 0;
      this.deliver({
        status: 'stop_limit',
        text: `The agent tried to end its turn ${n + 1} times without reporting the goal "${goal.objective}" as met or blocked, so it was let go.`,
        goalVersion: goal.version,
      });
      return undefined;
    }
    this.blocked++;
    return { block: true, reason: stopReason(goal, this.blocked, this.opts.limit) };
  }

  private deliver(o: GoalOutcomeOut): void {
    if (!this.opts.send(o)) this.unsent.push(o);
  }

  /** Send again what the stream was down for. */
  private retry(): void {
    if (this.unsent.length === 0) return;
    const pending = this.unsent;
    this.unsent = [];
    for (const o of pending) this.deliver(o);
  }
}

/** The reason a blocked stop gives the agent. */
export function stopReason(goal: GoalSpec, n: number, limit: number): string {
  const criteria = goal.criteria.trim() === '' ? '(no criteria were written: judge the objective itself)' : goal.criteria.trim().split(/\r\n|\r|\n/).map((l) => `> ${l}`).join('\n');
  return [
    `You are not done yet: this session has a goal set by its owner, and you have not reported on it (stop ${n} of ${limit} held).`,
    `Objective: ${goal.objective}`,
    `Criteria:\n${criteria}`,
    'Go through each criterion now and check it against evidence you can point to (a command you ran and its output, a file you read, a test result). Do not rely on memory or on what you intended to do.',
    `If every criterion is met, call the ${GOAL_TOOL} tool with status "met" and, in text, the evidence for each criterion. If something is not met, keep working on it.`,
    `If you cannot go on without the owner (a decision, access or information only they have), call ${GOAL_TOOL} with status "blocked" and, in text, what you need. Then you may finish.`,
  ].join('\n\n');
}

/** The Stop hook: blocks the stop while the goal is being enforced, unless a person is stopping the session. */
export function goalStopHook(goal: GoalEnforcer, personStopped: () => boolean = () => false): HookCallback {
  return async () => {
    // A person's stop, cancel or interrupt is never blocked, and costs no count.
    if (personStopped()) return {};
    const d = goal.decide();
    return d ? { decision: 'block', reason: d.reason } : {};
  };
}

export const GOAL_TOOL_DESCRIPTION =
  'Report where the session goal stands. Call it with status "met" and the evidence for each criterion when the goal is done, ' +
  'or with status "blocked" and what you need when you cannot go on without the session owner. It ends the check that stops you finishing. ' +
  'It does nothing when the session has no goal.';

export const GOAL_PROPOSE_DESCRIPTION =
  'Propose a goal for this session. The owner sees it as pending and decides: nothing changes until they approve it, ' +
  'and you cannot set, edit or clear the session goal yourself. A new proposal replaces your earlier pending one. ' +
  'Use it when you think the session should have a goal, or a different one; give the criteria that say it is done.';

/** The in-process MCP server that offers goal_report and goal_propose. */
export function createGoalServer(goal: GoalEnforcer): McpSdkServerConfigWithInstance {
  const report = tool(
    GOAL_TOOL_NAME,
    GOAL_TOOL_DESCRIPTION,
    {
      status: z.enum(['met', 'blocked']).describe('"met": every criterion is met. "blocked": you cannot go on without the owner.'),
      text: z.string().describe('For "met", the evidence for each criterion. For "blocked", what is stopping you and what you need from the owner.'),
    },
    async (args) => {
      const r = goal.report(args.status, args.text);
      return { content: [{ type: 'text' as const, text: r.text }], ...(r.ok ? {} : { isError: true as const }) };
    },
  );
  const propose = tool(
    GOAL_PROPOSE_TOOL_NAME,
    GOAL_PROPOSE_DESCRIPTION,
    {
      objective: z.string().describe('What the session should achieve, in one line of at most 300 characters.'),
      criteria: z.string().describe('Free text that says when the objective is done. May be empty.'),
      note: z.string().optional().describe('Why you propose it. Optional.'),
    },
    async (args) => {
      const r = goal.propose(args.objective, args.criteria, args.note ?? '');
      return { content: [{ type: 'text' as const, text: r.text }], ...(r.ok ? {} : { isError: true as const }) };
    },
  );
  return createSdkMcpServer({
    name: GOAL_SERVER,
    tools: [report, propose],
    // IMM-3075: with tool search on (Anthropic), the SDK defers an MCP tool's schema
    // until the model searches for it. The hold reason names goal_report, so a model that
    // does not see it listed concludes it has no such tool and gives up. Always load.
    alwaysLoad: true,
  });
}
