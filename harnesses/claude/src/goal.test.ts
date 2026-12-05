import { describe, expect, it } from 'vitest';
import {
  createGoalServer,
  DEFAULT_GOAL_STOP_LIMIT,
  goalStopHook,
  goalStopLimit,
  GoalEnforcer,
  GOAL_SERVER,
  GOAL_TOOL,
  GOAL_PROPOSE_TOOL,
  MAX_PROPOSALS,
  parseGoalEnv,
  stopReason,
  type GoalOutcomeOut,
  type GoalProposalOut,
  type GoalSpec,
} from './goal.js';

const V1 = '2026-12-04T10:00:00.123456Z';
const V2 = '2026-12-04T10:05:00.000001Z';
const spec = (version = V1): GoalSpec => ({ objective: 'ship the report', criteria: 'tests pass\nPR open', version });

function make(limit = 3, up = true) {
  const sent: GoalOutcomeOut[] = [];
  const goal = new GoalEnforcer({
    limit,
    send: (o) => {
      if (up) sent.push(o);
      return up;
    },
  });
  return { goal, sent };
}

const stopInput = { hook_event_name: 'Stop', session_id: 's', stop_hook_active: false };
const run = (goal: GoalEnforcer) => goalStopHook(goal)(stopInput as never, undefined, { signal: AbortSignal.abort() });

describe('parseGoalEnv', () => {
  it('reads the launch goal, and refuses what is not one', () => {
    expect(parseGoalEnv(JSON.stringify({ objective: 'o', criteria: 'c', version: V1 }))).toEqual({ objective: 'o', criteria: 'c', version: V1 });
    expect(parseGoalEnv(JSON.stringify({ objective: 'o', version: V1 }))).toEqual({ objective: 'o', criteria: '', version: V1 });
    expect(parseGoalEnv(undefined)).toBeUndefined();
    expect(parseGoalEnv('not json')).toBeUndefined();
    expect(parseGoalEnv(JSON.stringify({ objective: '', version: V1 }))).toBeUndefined();
    expect(parseGoalEnv(JSON.stringify({ objective: 'o' }))).toBeUndefined();
  });
});

describe('goalStopLimit', () => {
  it('defaults to 3 and takes a whole number from 1 to 20', () => {
    expect(DEFAULT_GOAL_STOP_LIMIT).toBe(3);
    expect(goalStopLimit(undefined)).toBe(3);
    expect(goalStopLimit('')).toBe(3);
    expect(goalStopLimit('5')).toBe(5);
    expect(goalStopLimit('1')).toBe(1);
    expect(goalStopLimit('0')).toBe(3);
    expect(goalStopLimit('21')).toBe(3);
    expect(goalStopLimit('two')).toBe(3);
    expect(goalStopLimit('-1')).toBe(3);
  });
});

describe('the goal Stop hook (IMM-3058)', () => {
  it('lets a stop through when there is no goal', async () => {
    const { goal, sent } = make();
    expect(await run(goal)).toEqual({});
    expect(sent).toEqual([]);
  });

  it('blocks a stop while the goal is active, with a reason that names the criteria and the tool', async () => {
    const { goal } = make();
    goal.set(spec());
    const out = (await run(goal)) as { decision: string; reason: string };
    expect(out.decision).toBe('block');
    expect(out.reason).toContain('ship the report');
    expect(out.reason).toContain('> tests pass\n> PR open');
    expect(out.reason).toContain(GOAL_TOOL);
    expect(out.reason).toContain('evidence');
    expect(out.reason).toContain('"blocked"');
  });

  it('lets the stop through after a "met" report, and sends it with the goal version', async () => {
    const { goal, sent } = make();
    goal.set(spec());
    expect(((await run(goal)) as { decision: string }).decision).toBe('block');
    expect(goal.report('met', 'tests: go test passed; PR #9 is open')).toMatchObject({ ok: true });
    expect(await run(goal)).toEqual({});
    expect(await run(goal)).toEqual({});
    expect(sent).toEqual([{ status: 'met', text: 'tests: go test passed; PR #9 is open', goalVersion: V1 }]);
  });

  it('lets the stop through after a "blocked" report, and sends it', async () => {
    const { goal, sent } = make();
    goal.set(spec());
    goal.report('blocked', 'needs the production key');
    expect(await run(goal)).toEqual({});
    expect(sent).toEqual([{ status: 'blocked', text: 'needs the production key', goalVersion: V1 }]);
  });

  it('stops blocking once the limit is reached, sends stop_limit once, and does not block again', async () => {
    const { goal, sent } = make(3);
    goal.set(spec());
    for (let i = 0; i < 3; i++) expect(((await run(goal)) as { decision: string }).decision, `stop ${i + 1}`).toBe('block');
    expect(sent).toEqual([]);
    expect(await run(goal)).toEqual({});
    expect(sent).toHaveLength(1);
    expect(sent[0]).toMatchObject({ status: 'stop_limit', goalVersion: V1 });
    expect(sent[0].text).toContain('ship the report');
    expect(await run(goal)).toEqual({});
    expect(sent).toHaveLength(1);
  });

  it('honours a limit of 1', async () => {
    const { goal, sent } = make(1);
    goal.set(spec());
    expect(((await run(goal)) as { decision: string }).decision).toBe('block');
    expect(await run(goal)).toEqual({});
    expect(sent.map((o) => o.status)).toEqual(['stop_limit']);
  });

  it('a cleared goal means the hook lets every stop through', async () => {
    const { goal, sent } = make();
    goal.set(spec());
    expect(((await run(goal)) as { decision: string }).decision).toBe('block');
    goal.set(undefined);
    expect(goal.enforcing()).toBe(false);
    expect(await run(goal)).toEqual({});
    expect(sent).toEqual([]);
  });

  it('a goal edited mid-run replaces the criteria and starts the count again', async () => {
    const { goal, sent } = make(2);
    goal.set(spec(V1));
    await run(goal);
    await run(goal);
    goal.set({ objective: 'ship the report', criteria: 'docs updated', version: V2 });
    const out = (await run(goal)) as { decision: string; reason: string };
    expect(out.decision).toBe('block');
    expect(out.reason).toContain('docs updated');
    expect(out.reason).not.toContain('tests pass');
    // The count began again: two more blocks before the limit, not one.
    expect(((await run(goal)) as { decision: string }).decision).toBe('block');
    expect(await run(goal)).toEqual({});
    expect(sent).toEqual([expect.objectContaining({ status: 'stop_limit', goalVersion: V2 })]);
  });

  it('an edit after a report enforces the new version', async () => {
    const { goal } = make();
    goal.set(spec(V1));
    goal.report('met', 'done');
    expect(await run(goal)).toEqual({});
    goal.set(spec(V2));
    expect(((await run(goal)) as { decision: string }).decision).toBe('block');
  });

  it('the same version pushed again changes nothing', async () => {
    const { goal } = make(2);
    goal.set(spec(V1));
    await run(goal);
    goal.set(spec(V1));
    await run(goal);
    expect(await run(goal)).toEqual({});
  });

  it('a report sent while the stream is down is sent again at the next stop', async () => {
    const sent: GoalOutcomeOut[] = [];
    let up = false;
    const goal = new GoalEnforcer({ limit: 3, send: (o) => (up ? (sent.push(o), true) : false) });
    goal.set(spec());
    goal.report('met', 'ok');
    expect(sent).toEqual([]);
    up = true;
    expect(await run(goal)).toEqual({});
    expect(sent).toEqual([{ status: 'met', text: 'ok', goalVersion: V1 }]);
    await run(goal);
    expect(sent).toHaveLength(1);
  });
});

describe('a person stopping the session (IMM-3058)', () => {
  it('is never blocked and costs no count', async () => {
    const { goal, sent } = make(2);
    goal.set(spec());
    let person = true;
    const hook = goalStopHook(goal, () => person);
    for (let i = 0; i < 5; i++) expect(await hook(stopInput as never, undefined, { signal: AbortSignal.abort() })).toEqual({});
    expect(sent).toEqual([]);
    person = false;
    expect(((await hook(stopInput as never, undefined, { signal: AbortSignal.abort() })) as { decision: string }).decision).toBe('block');
    expect(((await hook(stopInput as never, undefined, { signal: AbortSignal.abort() })) as { decision: string }).decision).toBe('block');
    expect(await hook(stopInput as never, undefined, { signal: AbortSignal.abort() })).toEqual({});
    expect(sent.map((o) => o.status)).toEqual(['stop_limit']);
  });

  it('quotes every line of criteria in the reason, a lone CR included', () => {
    const r = stopReason({ objective: 'o', criteria: 'a\r# Heading\r\nb\nc', version: V1 }, 1, 3);
    expect(r).not.toContain('\r');
    expect(r).toContain('> a\n> # Heading\n> b\n> c');
  });
});

describe('goal_report (IMM-3058)', () => {
  it('does nothing without a goal', () => {
    const { goal, sent } = make();
    expect(goal.report('met', 'x')).toMatchObject({ ok: true });
    expect(sent).toEqual([]);
  });

  it('refuses an empty report, an unknown status, and sends nothing for them', () => {
    const { goal, sent } = make();
    goal.set(spec());
    expect(goal.report('met', '  ')).toMatchObject({ ok: false });
    expect(goal.report('blocked', '')).toMatchObject({ ok: false });
    expect(goal.report('done', 'x')).toMatchObject({ ok: false });
    expect(sent).toEqual([]);
    expect(goal.enforcing()).toBe(true);
  });

  it('reports once: a second report on the same goal sends nothing', () => {
    const { goal, sent } = make();
    goal.set(spec());
    goal.report('met', 'a');
    goal.report('blocked', 'b');
    expect(sent).toHaveLength(1);
  });

  it('caps the text at 4000 characters', () => {
    const { goal, sent } = make();
    goal.set(spec());
    goal.report('met', 'x'.repeat(5000));
    expect(sent[0].text).toHaveLength(4000);
  });

  it('is offered as mcp__huddle_goal__goal_report by an sdk server', () => {
    expect(GOAL_TOOL).toBe(`mcp__${GOAL_SERVER}__goal_report`);
    const s = createGoalServer(make().goal);
    expect(s.type).toBe('sdk');
    expect(s.name).toBe(GOAL_SERVER);
  });

  it('stopReason says which stop of the limit it is', () => {
    expect(stopReason(spec(), 2, 3)).toContain('stop 2 of 3');
    expect(stopReason({ objective: 'o', criteria: '', version: V1 }, 1, 3)).toContain('no criteria were written');
  });
});

describe('goal_propose (IMM-3060)', () => {
  function makeP(up = true) {
    const proposals: GoalProposalOut[] = [];
    const outcomes: GoalOutcomeOut[] = [];
    const goal = new GoalEnforcer({
      limit: 3,
      send: (o) => (outcomes.push(o), true),
      sendProposal: (p) => {
        if (up) proposals.push(p);
        return up;
      },
    });
    return { goal, proposals, outcomes };
  }

  it('sends the proposal and never touches the active goal', () => {
    const { goal, proposals, outcomes } = makeP();
    goal.set(spec());
    const before = goal.current();
    const r = goal.propose('  a new goal ', ' done when X ', ' because Y ');
    expect(r).toMatchObject({ ok: true });
    expect(r.text).toContain('the owner will decide');
    expect(proposals).toEqual([{ objective: 'a new goal', criteria: 'done when X', note: 'because Y' }]);
    expect(goal.current()).toEqual(before);
    expect(goal.enforcing()).toBe(true);
    expect(outcomes).toEqual([]);
  });

  it('proposes with no goal set, and leaves it unset', () => {
    const { goal, proposals } = makeP();
    expect(goal.propose('o', '', '')).toMatchObject({ ok: true });
    expect(proposals).toHaveLength(1);
    expect(goal.current()).toBeUndefined();
    expect(goal.enforcing()).toBe(false);
  });

  it('refuses a bad objective, criteria or note, and sends nothing', () => {
    const { goal, proposals } = makeP();
    expect(goal.propose('  ', '', '')).toMatchObject({ ok: false });
    expect(goal.propose('x'.repeat(301), '', '')).toMatchObject({ ok: false });
    expect(goal.propose('two\nlines', '', '')).toMatchObject({ ok: false });
    expect(goal.propose('o', 'x'.repeat(4001), '')).toMatchObject({ ok: false });
    expect(goal.propose('o', '', 'x'.repeat(1001))).toMatchObject({ ok: false });
    expect(proposals).toEqual([]);
    expect(goal.propose('x'.repeat(300), 'x'.repeat(4000), 'x'.repeat(1000))).toMatchObject({ ok: true });
  });

  it('tells the agent when the stream is down, and counts only what was sent', () => {
    const down = makeP(false);
    expect(down.goal.propose('o', '', '')).toMatchObject({ ok: false });
    for (let i = 0; i < MAX_PROPOSALS + 3; i++) down.goal.propose('o', '', '');
    const up = makeP();
    for (let i = 0; i < MAX_PROPOSALS; i++) expect(up.goal.propose(`o${i}`, '', '')).toMatchObject({ ok: true });
    expect(up.goal.propose('one more', '', '')).toMatchObject({ ok: false });
    expect(up.proposals).toHaveLength(MAX_PROPOSALS);
  });

  it('is refused when the enforcer has no way to send', () => {
    const goal = new GoalEnforcer({ limit: 3, send: () => true });
    expect(goal.propose('o', '', '')).toMatchObject({ ok: false });
  });

  it('is offered as mcp__huddle_goal__goal_propose next to goal_report', () => {
    expect(GOAL_PROPOSE_TOOL).toBe(`mcp__${GOAL_SERVER}__goal_propose`);
    const s = createGoalServer(makeP().goal);
    const tools = Object.keys((s.instance as unknown as { _registeredTools: Record<string, unknown> })._registeredTools);
    expect(tools.sort()).toEqual(['goal_propose', 'goal_report']);
  });

  // IMM-3075: deferred behind tool search, the tool is not in the model's list, so a hold reason that names it reads as naming a tool it lacks.
  it('marks every goal tool always loaded, so tool search never defers it', () => {
    const s = createGoalServer(makeP().goal);
    const reg = (s.instance as unknown as { _registeredTools: Record<string, { _meta?: Record<string, unknown> }> })._registeredTools;
    for (const name of ['goal_report', 'goal_propose']) expect(reg[name]?._meta?.['anthropic/alwaysLoad']).toBe(true);
  });
});
