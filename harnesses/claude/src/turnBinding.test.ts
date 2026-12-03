// IMM-2196: a turn belongs to a prompt only when a frame names the uuid the
// prompt was sent with. Frame shapes are the ones agent-sdk 0.3.322's CLI
// was measured to emit against the fake API (see cliStamp.ts).

import { describe, expect, it } from 'vitest';
import { toJson } from '@bufbuild/protobuf';
import { ValueSchema } from '@bufbuild/protobuf/wkt';
import { Mapper, MISSING_STAMP_REASON, NO_REPLAY_REASON, NO_REPLAY_SAID, NO_STRUCTURED_OUTPUT_REASON } from './mapper.js';
import { countedTurnIds, FakeCli, replay, stamped } from './cliStamp.js';
import { AgentState, type AgentEvent, type StateChanged, type TurnCompleted, type TurnStarted, type Usage } from './gen/huddle/harness/v1/harness_pb.js';

const makeMapper = (resumed = false): Mapper => {
  const m = new Mapper({ model: 'm', provider: 'p', now: () => new Date(1_700_000_000_000), resumed, newTurnId: countedTurnIds() });
  m.message({ type: 'system', subtype: 'init', session_id: 's' });
  return m;
};
const text = (t: string) => ({ type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'text', text: t }] } });
const tool = (id: string) => ({ type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'tool_use', id, name: 'Read', input: {} }] } });
const toolResult = (id: string) => ({ type: 'user', parent_tool_use_id: null, message: { content: [{ type: 'tool_result', tool_use_id: id }] } });
/** The frame the CLI emits before a turn of its own for a finished background task (measured, r-notify). */
const notification = () => ({ type: 'system', subtype: 'task_notification', task_id: 'bg', status: 'completed' });
const ok = (extra: Record<string, unknown> = {}) => ({ type: 'result', subtype: 'success', is_error: false, result: 'ok', ...extra });
const usage = (input: number) => ({ modelUsage: { m: { inputTokens: input, outputTokens: 1, cacheReadInputTokens: 0, cacheCreationInputTokens: 0, costUSD: 0 } } });

/** The turn and state events, as [kind, prompt id, turn id, success] or [stateChanged, state]. */
function turns(events: AgentEvent[]): unknown[][] {
  return events.flatMap((e) => {
    if (e.kind.case === 'turnStarted') {
      const v = e.kind.value as TurnStarted;
      return [['started', v.promptId, v.turnId]];
    }
    if (e.kind.case === 'turnCompleted') {
      const v = e.kind.value as TurnCompleted;
      return [['completed', v.promptId, v.turnId, v.success]];
    }
    if (e.kind.case === 'stateChanged') return [['state', AgentState[(e.kind.value as StateChanged).state]]];
    if (e.kind.case === 'usage') return [['usage', (e.kind.value as Usage).turnId]];
    return [];
  });
}

function feed(m: Mapper, ...frames: Record<string, unknown>[]): AgentEvent[] {
  return frames.flatMap((f) => m.message(f));
}

describe('binding turns to prompts by uuid (IMM-2196)', () => {
  it('names a prompted turn from the stamp on its first assistant message, through to its result', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const evs = feed(m, stamped(tool('t1'), u1), toolResult('t1'), text('done'), stamped(ok(), u1));
    expect(turns(evs)).toEqual([
      ['started', 'p1', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-1', true],
      ['state', 'IDLE'],
    ]);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('binds a stamp carried in user_message_uuid alone, as from a producer without user_message_uuids', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const evs = feed(m, { ...text('hi'), user_message_uuid: u1 }, { ...ok(), user_message_uuid: u1 });
    expect(turns(evs)[0]).toEqual(['started', 'p1', 'turn-1']);
  });

  it('reports an unstamped turn between two prompts as unprompted and never charges it to the waiting prompt', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    feed(m, replay(u1), stamped(text('one'), u1), stamped(ok(), u1));
    // p2 goes out, then the CLI runs a task notification's turn before it.
    const u2 = m.promptSent('p2');
    const notice = feed(m, notification(), text('the task finished'), ok());
    expect(turns(notice)).toEqual([
      ['started', '', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', '', 'turn-2', true],
      ['state', 'IDLE'],
    ]);
    expect(m.unboundPromptUuids()).toEqual([u2]);
    const second = feed(m, replay(u2), stamped(text('two'), u2), stamped(ok(), u2));
    expect(turns(second)[0]).toEqual(['started', 'p2', 'turn-3']);
    expect(turns(second)[2]).toEqual(['completed', 'p2', 'turn-3', true]);
  });

  it('opens no turn for an unstamped result with no turn open, as for a notice redelivered on resume', () => {
    const m = makeMapper();
    m.promptSent('p1');
    // Measured: 0 API calls, no stamp, about 30 ms after the CLI says running.
    expect(turns(feed(m, { type: 'system', subtype: 'task_notification', task_id: 'x', status: 'stopped' }, ok({ num_turns: 0 })))).toEqual([]);
    expect(m.unboundPromptUuids()).toHaveLength(1);
  });

  it('keeps the structured reply of a resumed query whose first result answers a redelivered notice', () => {
    const m = makeMapper(true);
    const u1 = m.promptSent('p1', true);
    const evs = feed(
      m,
      { type: 'system', subtype: 'task_notification', task_id: 'x', status: 'stopped' },
      ok({ num_turns: 0 }),
      stamped({ ...tool('so'), message: { content: [{ type: 'tool_use', id: 'so', name: 'StructuredOutput', input: { answer: 'forty-two' } }] } }, u1),
      toolResult('so'),
      stamped(ok({ structured_output: { answer: 'forty-two' } }), u1),
    );
    const done = evs.filter((e) => e.kind.case === 'turnCompleted').map((e) => e.kind.value as TurnCompleted);
    expect(done).toHaveLength(1);
    expect(done[0]!.promptId).toBe('p1');
    expect(done[0]!.success).toBe(true);
    expect(toJson(ValueSchema, done[0]!.structuredOutput!)).toEqual({ answer: 'forty-two' });
  });

  it('splits a turn the CLI started on its own at the fold of a prompt, and gives the prompt the rest', () => {
    const m = makeMapper();
    // A notification turn is running when p1 goes out; the CLI folds p1 in
    // between tool rounds and stamps the first assistant message after it.
    const before = feed(m, tool('t1'));
    const u1 = m.promptSent('p1', true);
    const evs = feed(
      m,
      toolResult('t1'),
      stamped(text('answer to p1'), u1),
      stamped(ok({ structured_output: { answer: 'x' }, ...usage(10) }), u1),
    );
    expect(turns([...before, ...evs])).toEqual([
      ['started', '', 'turn-1'],
      ['state', 'WORKING'],
      // No IDLE between: the agent never stopped working.
      ['completed', '', 'turn-1', true],
      ['started', 'p1', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-2', true],
      ['usage', 'turn-2'],
      ['state', 'IDLE'],
    ]);
    const done = evs.filter((e) => e.kind.case === 'turnCompleted').map((e) => e.kind.value as TurnCompleted);
    expect(toJson(ValueSchema, done[1]!.structuredOutput!)).toEqual({ answer: 'x' });
  });

  it('answers a prompt folded into a prompted turn with the same turn, named in the result', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const u2 = m.promptSent('p2');
    // Measured: a fold into a typed prompt's turn stamps no assistant
    // message; the result lists it after the turn's own uuid.
    const evs = feed(m, stamped(tool('t1'), u1), toolResult('t1'), text('both'), stamped(ok({ is_error: true, result: 'boom' }), u1, [u2]));
    expect(turns(evs)).toEqual([
      ['started', 'p1', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-1', false],
      ['completed', 'p2', 'turn-1', false],
      ['state', 'IDLE'],
    ]);
    const done = evs.filter((e) => e.kind.case === 'turnCompleted').map((e) => e.kind.value as TurnCompleted);
    expect(done.map((d) => d.error)).toEqual(['boom', 'boom']);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('answers every message of a batch the CLI ran as one turn, named after the last', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const u2 = m.promptSent('p2');
    // sdk.d.ts: a batch runs as one turn whose user_message_uuid is the LAST member's.
    const evs = feed(m, stamped(text('both'), u2, [u1]), ok());
    expect(turns(evs)).toEqual([
      ['started', 'p2', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', 'p2', 'turn-1', true],
      ['completed', 'p1', 'turn-1', true],
      ['state', 'IDLE'],
    ]);
  });

  it('maps a replay echo to one PromptConsumed and binds nothing by it (IMM-2209)', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const echo = { type: 'user', isReplay: true, uuid: u1, parent_tool_use_id: null, message: { role: 'user', content: 'hi' } };
    expect(feed(m, echo).map((e) => [e.kind.case, (e.kind.value as { promptId?: string }).promptId])).toEqual([['promptConsumed', 'p1']]);
    // A repeated echo says nothing more.
    expect(feed(m, echo)).toEqual([]);
    expect(m.unboundPromptUuids()).toEqual([u1]);
    expect(turns(feed(m, stamped(text('hi'), u1)))[0]).toEqual(['started', 'p1', 'turn-1']);
  });

  it('binds nothing to a uuid it did not send', () => {
    const m = makeMapper();
    m.promptSent('p1');
    // The CLI echoes the message it consumed, which is not ours.
    const evs = feed(m, replay('00000000-0000-4000-8000-000000000000'), stamped(text('hi'), '00000000-0000-4000-8000-000000000000'), stamped(ok(), '00000000-0000-4000-8000-000000000000'));
    expect(turns(evs)[0]).toEqual(['started', '', 'turn-1']);
    expect(m.unboundPromptUuids()).toHaveLength(1);
  });

  it('fails a consumed prompt when a result closes without naming it, as a CLI that does not stamp', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const evs = feed(m, replay(u1), text('an answer nobody can attribute'), ok());
    expect(turns(evs)).toEqual([
      ['started', '', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', '', 'turn-1', true],
      ['state', 'IDLE'],
      ['started', 'p1', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-2', false],
      ['state', 'IDLE'],
    ]);
    expect((evs.filter((e) => e.kind.case === 'turnCompleted')[1]!.kind.value as TurnCompleted).error).toBe(MISSING_STAMP_REASON);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('fails a consumed prompt answered only by an unstamped result with no assistant message', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const evs = feed(m, replay(u1), ok({ is_error: true, subtype: 'error_during_execution', num_turns: 0 }));
    expect(turns(evs)).toEqual([
      ['started', 'p1', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-1', false],
      ['state', 'IDLE'],
    ]);
  });

  it('leaves a prompt the CLI has not consumed alone when a turn of its own closes (the R1 race)', () => {
    // P is pushed just as the CLI ends a notice turn, and the CLI takes P up
    // only after that turn's result and idle: P's turn, when it runs, is P's.
    const m = makeMapper();
    const p = m.promptSent('P', true);
    feed(m, notification(), text('NOTICE-SEEN'), ok());
    expect(m.unboundPromptUuids()).toEqual([p]);
    const real = feed(m, replay(p), stamped(tool('so'), p), toolResult('so'), stamped(ok({ structured_output: { a: 1 } }), p));
    expect(turns(real)).toEqual([
      ['started', 'P', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'P', 'turn-2', true],
      ['state', 'IDLE'],
    ]);
  });

  it('gives each prompt its own reply when the next is folded into the first after the R1 race (R2)', () => {
    const m = makeMapper();
    const p = m.promptSent('P', true);
    feed(m, notification(), text('NOTICE-SEEN'), ok());
    const q = m.promptSent('Q', true);
    const evs = feed(m, replay(p), stamped(tool('t'), p), toolResult('t'), replay(q), text('x'), stamped(ok({ structured_output: { answerFor: 'P and Q' } }), p, [q]));
    const done = evs.filter((e) => e.kind.case === 'turnCompleted').map((e) => e.kind.value as TurnCompleted);
    // Q was folded into P's turn: the CLI says so, and the one result answers both.
    expect(done.map((d) => [d.promptId, d.success, d.turnId])).toEqual([
      ['P', true, 'turn-2'],
      ['Q', true, 'turn-2'],
    ]);
  });

  it('fails a prompt that never ran with a turn of its own, even while a notice turn is open', () => {
    const m = makeMapper();
    feed(m, text('the notice turn is running'));
    const evs = m.failPrompt('S', true, 'swap wait ran out');
    expect(turns(evs)).toEqual([
      ['started', 'S', 'turn-2'],
      ['completed', 'S', 'turn-2', false],
    ]);
    // The notice turn is still open and still the CLI's own.
    expect(turns(feed(m, ok()))).toEqual([
      ['completed', '', 'turn-1', true],
      ['state', 'IDLE'],
    ]);
  });

  it('fails the open turn and every unbound prompt when the query ends', () => {
    const m = makeMapper();
    feed(m, text('a notice turn'));
    m.promptSent('p1', true);
    const evs = m.failOpenTurn('gone');
    expect(turns(evs)).toEqual([
      ['completed', '', 'turn-1', false],
      ['state', 'IDLE'],
      ['started', 'p1', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-2', false],
      ['state', 'IDLE'],
    ]);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('starts no turn on a retry, which carries no stamp', () => {
    const m = makeMapper();
    m.promptSent('p1');
    const evs = feed(m, { type: 'system', subtype: 'api_retry', attempt: 1, max_retries: 3, retry_delay_ms: 10, error_status: 529, error: 'overloaded' });
    expect(turns(evs)).toEqual([]);
  });

  it('still fails a structured turn without a structured reply, once it is bound', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1', true);
    const evs = feed(m, stamped(text('prose'), u1), stamped(ok(), u1));
    const done = evs.find((e) => e.kind.case === 'turnCompleted')!.kind.value as TurnCompleted;
    expect(done.success).toBe(false);
    expect(done.error).toBe(NO_STRUCTURED_OUTPUT_REASON);
  });
});

/** The failed prompts in events, as [prompt id, error]. */
function failures(events: AgentEvent[]): string[][] {
  return events
    .filter((e) => e.kind.case === 'turnCompleted')
    .map((e) => e.kind.value as TurnCompleted)
    .filter((t) => !t.success)
    .map((t) => [t.promptId, t.error]);
}

describe('a CLI that neither echoes nor stamps (IMM-2205)', () => {
  it('fails the prompt the first time a result closes with it unconsumed and no echo ever seen', () => {
    const m = makeMapper();
    m.promptSent('p1');
    const evs = feed(m, text('an answer nobody can attribute'), ok({ num_turns: 1 }));
    expect(turns(evs)).toEqual([
      ['started', '', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', '', 'turn-1', true],
      ['state', 'IDLE'],
      ['started', 'p1', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-2', false],
      ['state', 'IDLE'],
    ]);
    expect(failures(evs)).toEqual([['p1', NO_REPLAY_REASON]]);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('fails it on an error result that made no model call, and keeps the result\'s own error text', () => {
    const m = makeMapper();
    m.promptSent('p1');
    const evs = feed(m, ok({ is_error: true, subtype: 'error_during_execution', num_turns: 0, result: '', errors: ['could not start'] }));
    expect(failures(evs)).toEqual([['p1', NO_REPLAY_REASON + NO_REPLAY_SAID + 'could not start']]);
  });

  it('fails it with the bare reason on an error result with no text of its own', () => {
    const m = makeMapper();
    m.promptSent('p1');
    const evs = feed(m, ok({ is_error: true, subtype: 'error_during_execution', num_turns: 0, result: '' }));
    expect(failures(evs)).toEqual([['p1', NO_REPLAY_REASON]]);
  });

  it('fails it when its turn ran a foreground sub-agent, whose stop notification starts no turn', () => {
    // Every sub-agent stop emits task_notification, a foreground one inside
    // the parent's turn too; that turn's result must still trip the guard.
    const m = makeMapper();
    m.promptSent('p1');
    const evs = feed(
      m,
      { type: 'assistant', parent_tool_use_id: null, message: { content: [{ type: 'tool_use', id: 'ag', name: 'Agent', input: { description: 'd', prompt: 'p', subagent_type: 'general-purpose' } }] } },
      { type: 'system', subtype: 'task_started', task_id: 'sub-1', tool_use_id: 'ag', subagent_type: 'general-purpose', is_backgrounded: false },
      { type: 'system', subtype: 'task_notification', task_id: 'sub-1', status: 'completed' },
      toolResult('ag'),
      text('done'),
      ok({ num_turns: 3 }),
    );
    expect(failures(evs)).toEqual([['p1', NO_REPLAY_REASON]]);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('fails every later prompt too, since the CLI still echoes nothing', () => {
    const m = makeMapper();
    m.promptSent('p1');
    feed(m, text('one'), ok());
    m.promptSent('p2');
    expect(failures(feed(m, text('two'), ok()))).toEqual([['p2', NO_REPLAY_REASON]]);
  });

  it('leaves the first prompt of a fresh query alone when a notice turn closes before the CLI takes it up', () => {
    // Nothing echoed yet; the CLI runs a task notification's turn first.
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const notice = feed(m, notification(), text('NOTICE-SEEN'), ok({ num_turns: 1 }));
    expect(failures(notice)).toEqual([]);
    expect(m.unboundPromptUuids()).toEqual([u1]);
    const real = feed(m, replay(u1), stamped(text('reply'), u1), stamped(ok(), u1));
    expect(turns(real)).toEqual([
      ['started', 'p1', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-2', true],
      ['state', 'IDLE'],
    ]);
  });

  it('clears two notices the CLI batched into one turn with that turn\'s result, then fires on the next', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    expect(failures(feed(m, notification(), notification(), text('both notices'), ok()))).toEqual([]);
    expect(m.unboundPromptUuids()).toEqual([u1]);
    expect(failures(feed(m, text('an answer nobody can attribute'), ok()))).toEqual([['p1', NO_REPLAY_REASON]]);
  });

  it('clears a notice whose turn ended in an error, so the next result still trips', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    expect(failures(feed(m, notification(), text('notice'), ok({ is_error: true, subtype: 'error_during_execution', result: 'API error' })))).toEqual([['', 'API error']]);
    expect(m.unboundPromptUuids()).toEqual([u1]);
    expect(failures(feed(m, text('an answer nobody can attribute'), ok()))).toEqual([['p1', NO_REPLAY_REASON]]);
  });

  it('clears a pending notice when the query ends, so the next query\'s first result still trips', () => {
    const m = makeMapper();
    feed(m, notification());
    m.queryEnded();
    m.promptSent('p1');
    expect(failures(feed(m, text('answer'), ok()))).toEqual([['p1', NO_REPLAY_REASON]]);
  });

  it('clears a pending notice when the open turn is failed at a query\'s end', () => {
    const m = makeMapper();
    feed(m, notification());
    m.failOpenTurn('gone');
    m.promptSent('p1');
    expect(failures(feed(m, text('answer'), ok()))).toEqual([['p1', NO_REPLAY_REASON]]);
  });

  it('leaves it alone on a zero-call success with no notice pending, which answers no message', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    expect(failures(feed(m, ok({ num_turns: 0 })))).toEqual([]);
    expect(m.unboundPromptUuids()).toEqual([u1]);
  });

  it('leaves a waiting prompt alone once the CLI has echoed any message (the R1 race on a healthy CLI)', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    feed(m, replay(u1), stamped(text('one'), u1), stamped(ok(), u1));
    const u2 = m.promptSent('p2');
    // No notification seen for this turn: only the earlier echo disarms it.
    expect(failures(feed(m, text('a turn of its own'), ok()))).toEqual([]);
    expect(m.unboundPromptUuids()).toEqual([u2]);
  });

  it('never fires on the frames the FakeCli emits for a healthy CLI, fresh query and notice first', () => {
    const cli = new FakeCli();
    const m = makeMapper();
    const send = (id: string): void => cli.send(m.promptSent(id));
    const run = (...frames: Record<string, unknown>[]): AgentEvent[] => frames.flatMap((f) => cli.frames(f)).flatMap((f) => m.message(f));
    send('p1');
    const evs = [...run(notification(), text('NOTICE-SEEN'), ok()), ...run(text('reply'), ok())];
    send('p2');
    evs.push(...run(text('reply two'), ok({ is_error: true, subtype: 'error_during_execution' })));
    expect(failures(evs).map((f) => f[1])).not.toContain(NO_REPLAY_REASON);
    expect(turns(evs).filter((t) => t[0] === 'completed').map((t) => [t[1], t[3]])).toEqual([
      ['', true],
      ['p1', true],
      ['p2', false],
    ]);
  });
});

describe('FakeCli error results (IMM-2205)', () => {
  it('stamps an error result with both user_message_uuid and user_message_uuids, as the bundle\'s resultFields() does', () => {
    const cli = new FakeCli();
    cli.send('u1');
    const frames = cli.frames(ok({ is_error: true, subtype: 'error_during_execution', num_turns: 1 }));
    expect(frames).toEqual([
      replay('u1'),
      { ...ok({ is_error: true, subtype: 'error_during_execution', num_turns: 1 }), user_message_uuid: 'u1', user_message_uuids: ['u1'] },
    ]);
  });
});

describe('folding and turn ids (IMM-2209)', () => {
  const feedCli = (m: Mapper, cli: FakeCli, ...frames: Record<string, unknown>[]): AgentEvent[] =>
    frames.flatMap((f) => cli.frames(f)).flatMap((f) => m.message(f));

  it('mints turn ids that a resumed session never repeats', () => {
    // Two launches of one session, each a fresh Mapper as a fresh harness process is.
    const ids: string[] = [];
    for (const resumed of [false, true]) {
      const m = new Mapper({ model: 'm', provider: 'p', resumed });
      m.message({ type: 'system', subtype: 'init', session_id: 's' });
      const cli = new FakeCli();
      for (const id of ['p1', 'p2']) {
        cli.send(m.promptSent(id));
        const evs = feedCli(m, cli, text('answer'), ok());
        ids.push(...evs.filter((e) => e.kind.case === 'turnStarted').map((e) => (e.kind.value as TurnStarted).turnId));
      }
    }
    expect(ids).toHaveLength(4);
    expect(new Set(ids).size).toBe(4);
    // Opaque: not the per-process counter a resume would restart.
    expect(ids.some((id) => /^turn-\d+$/.test(id))).toBe(false);
  });

  it('binds a prompt echoed inside a prompted turn to that turn at once', () => {
    const m = makeMapper();
    const cli = new FakeCli({ fold: true });
    const u1 = m.promptSent('p1');
    cli.send(u1);
    feedCli(m, cli, tool('t1'));
    const u2 = m.promptSent('p2');
    cli.send(u2);
    feedCli(m, cli, toolResult('t1'), text('working on both'));
    // Folded at the echo: nothing waits unbound, so a query that ends now
    // fails p2 with the turn it joined.
    expect(m.unboundPromptUuids()).toEqual([]);
    expect(turns(m.failOpenTurn('gone'))).toEqual([
      ['completed', 'p1', 'turn-1', false],
      ['completed', 'p2', 'turn-1', false],
      ['state', 'IDLE'],
    ]);
  });

  it('splits a turn of the CLI\'s own at an echoed fold, from the stamp after it', () => {
    const m = makeMapper();
    const cli = new FakeCli({ fold: true });
    const before = feedCli(m, cli, notification(), tool('t1'));
    const u1 = m.promptSent('p1');
    cli.send(u1);
    const evs = feedCli(m, cli, toolResult('t1'), text('answer to p1'), ok());
    expect(evs.filter((e) => e.kind.case === 'promptConsumed')).toHaveLength(1);
    expect(turns([...before, ...evs])).toEqual([
      ['started', '', 'turn-1'],
      ['state', 'WORKING'],
      ['completed', '', 'turn-1', true],
      ['started', 'p1', 'turn-2'],
      ['state', 'WORKING'],
      ['completed', 'p1', 'turn-2', true],
      ['state', 'IDLE'],
    ]);
  });

  it('spares a prompt sent into the closing turn from the no-echo guard once, then fails it', () => {
    const m = makeMapper();
    // A CLI that neither stamps nor echoes, running a turn of its own with no notification.
    feed(m, text('a turn of its own'));
    m.promptSent('late');
    expect(turns(feed(m, ok()))).toEqual([
      ['completed', '', 'turn-1', true],
      ['state', 'IDLE'],
    ]);
    expect(m.unboundPromptUuids()).toHaveLength(1);
    const evs = feed(m, text('the next turn, still unnamed'), ok());
    const failed = evs.filter((e) => e.kind.case === 'turnCompleted').map((e) => e.kind.value as TurnCompleted);
    expect(failed.map((t) => [t.promptId, t.error])).toEqual([
      ['', ''],
      ['late', NO_REPLAY_REASON],
    ]);
  });
});

// The review probes on #123 (IMM-2209), as tests: R1 a stamp before the echo,
// R2 an echo the CLI sends for its next turn before the running turn's
// result, R3 a batch whose user_message_uuid is its last member's.
describe('consumption and binding edge cases (IMM-2209)', () => {
  const tool1 = tool('t1');
  const consumed = (evs: AgentEvent[]) => evs.filter((e) => e.kind.case === 'promptConsumed').map((e) => (e.kind.value as { promptId: string }).promptId);
  const withConsumed = (evs: AgentEvent[]) =>
    evs.flatMap((e) => (e.kind.case === 'promptConsumed' ? [['consumed', (e.kind.value as { promptId: string }).promptId]] : turns([e]).filter((t) => t[0] !== 'state' && t[0] !== 'usage')));

  it('R1: sends PromptConsumed from a stamp that comes before the echo, and not again at the echo', () => {
    const m = makeMapper();
    const u0 = m.promptSent('p0');
    feed(m, replay(u0), stamped(text('a'), u0), stamped(ok(), u0));
    const u1 = m.promptSent('p1');
    const evs = feed(m, stamped(tool1, u1), toolResult('t1'), text('done'), stamped(ok(), u1), replay(u1));
    expect(withConsumed(evs)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-2'],
      ['completed', 'p1', 'turn-2', true],
    ]);
  });

  it('R1: sends PromptConsumed for a CLI that stamps and never echoes', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const evs = feed(m, stamped(text('answer'), u1), stamped(ok(), u1));
    expect(withConsumed(evs)).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true],
    ]);
  });

  it('R1: a prompt a result alone names (it failed before any reply) is consumed once too', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const evs = feed(m, stamped(ok({ is_error: true, subtype: 'error_during_execution', num_turns: 1 }), u1));
    expect(consumed(evs)).toEqual(['p1']);
  });

  it('R2: gives an echoed prompt the result does not list back to its own turn', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const before = feed(m, replay(u1), stamped(tool1, u1), toolResult('t1'), text('final answer to p1'));
    const u2 = m.promptSent('p2');
    const evs = feed(m, replay(u2), stamped(ok(), u1), stamped(text('answer to p2'), u2), stamped(ok(), u2));
    expect(withConsumed([...before, ...evs])).toEqual([
      ['consumed', 'p1'],
      ['started', 'p1', 'turn-1'],
      ['consumed', 'p2'],
      ['completed', 'p1', 'turn-1', true],
      ['started', 'p2', 'turn-2'],
      ['completed', 'p2', 'turn-2', true],
    ]);
    expect(m.unboundPromptUuids()).toEqual([]);
  });

  it('R2: keeps an echo fold when the result has no user_message_uuids (an older CLI)', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    feed(m, replay(u1), stamped(tool1, u1), toolResult('t1'));
    const u2 = m.promptSent('p2');
    const evs = feed(m, replay(u2), text('both'), { ...ok(), user_message_uuid: u1 });
    expect(withConsumed(evs)).toEqual([
      ['consumed', 'p2'],
      ['completed', 'p1', 'turn-1', true],
      ['completed', 'p2', 'turn-1', true],
    ]);
  });

  it('R2: spares a prompt echoed in the closing turn once, then fails it if the next result does not name it either', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    feed(m, replay(u1), stamped(tool1, u1), toolResult('t1'));
    const u2 = m.promptSent('p2');
    const first = feed(m, replay(u2), stamped(ok(), u1));
    expect(first.filter((e) => e.kind.case === 'turnCompleted')).toHaveLength(1);
    expect(m.unboundPromptUuids()).toEqual([u2]);
    const evs = feed(m, text('a turn nobody names'), ok());
    const done = evs.filter((e) => e.kind.case === 'turnCompleted').map((e) => e.kind.value as TurnCompleted);
    expect(done.map((t) => [t.promptId, t.error])).toEqual([
      ['', ''],
      ['p2', MISSING_STAMP_REASON],
    ]);
  });

  it('R3: opens a batched turn for its first member and completes in consumption order', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const u2 = m.promptSent('p2');
    const batch = { user_message_uuid: u2, user_message_uuids: [u1, u2] };
    const evs = feed(m, replay(u1), replay(u2), { ...text('both'), ...batch }, { ...ok(), ...batch });
    expect(withConsumed(evs)).toEqual([
      ['consumed', 'p1'],
      ['consumed', 'p2'],
      ['started', 'p1', 'turn-1'],
      ['completed', 'p1', 'turn-1', true],
      ['completed', 'p2', 'turn-1', true],
    ]);
  });

  it('R3: FakeCli batches what waits when a turn starts, stamped with the last member', () => {
    const cli = new FakeCli({ batch: true });
    cli.send('u1');
    cli.send('u2');
    expect(cli.frames(text('both'))).toEqual([replay('u1'), replay('u2'), { ...text('both'), user_message_uuid: 'u2', user_message_uuids: ['u1', 'u2'] }]);
    expect(cli.frames(ok())).toEqual([{ ...ok(), user_message_uuid: 'u2', user_message_uuids: ['u1', 'u2'] }]);
  });

  it('R4: sends no PromptConsumed once the runner is stopping, at an echo or a stamp', () => {
    const m = makeMapper();
    const u1 = m.promptSent('p1');
    const u2 = m.promptSent('p2');
    m.stopping();
    const evs = feed(m, replay(u1), stamped(text('late'), u2));
    expect(consumed(evs)).toEqual([]);
  });
});
