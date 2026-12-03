// Test support (IMM-2196): a model of how the CLI bundled with agent-sdk
// 0.3.322 marks the frames of a turn with the messages it answers, so the
// fakes in the tests stamp from the uuid the runner actually sent, never from
// the mapper's own state.
//
// What the CLI was measured to do against the fake API, with
// --replay-user-messages (the runner sets it):
// - a message waits in the CLI's queue until a turn takes it up. Then the CLI
//   echoes it (a user frame, isReplay, uuid = the message's), and the first
//   top-level assistant message of the turn carries user_message_uuid and
//   user_message_uuids [uuid]; later frames carry none; the success result
//   echoes both;
// - a turn after a system/task_notification is the CLI's own: no echo, no
//   stamp, and a message waiting meanwhile stays queued (the resume case:
//   the redelivered notice's result has num_turns 0 and no stamp);
// - a result with num_turns 0 and no error made no model call and answers
//   no message.
// Not measured (no probe contains an error result): an error result carries
// both fields too, read from the bundle (IMM-2205). Its errorVariantFields()
// returns resultFields(), the same user_message_uuid and user_message_uuids a
// success result gets, falling back to user_message_uuid undefined only when
// the turn consumed nothing.
// Frames that already carry user_message_uuid, or an isReplay frame, pass
// through as they are.
//
// Folding (IMM-2209), with { fold: true }: a message sent while a turn runs
// is taken in between that turn's tool rounds, that is at the next top-level
// assistant frame after a tool result. The CLI echoes it there. Into a turn
// that answers a message, the fold stamps no assistant frame and the result
// lists the folded uuid after the turn's own; into a turn of the CLI's own,
// the assistant frame after the fold carries the folded message's stamp and
// the turn is that message's from there (both measured in the #109 probes,
// see the README's Folds). A message that arrives after the turn's last tool
// round, when only its final reply or its result is left, is not folded: it
// waits and runs as the next turn. Without fold, a message sent while a turn
// runs waits for the next turn, as a CLI that never folds would.
//
// Batching (IMM-2209), with { batch: true }, read from sdk.d.ts and not
// measured: several messages waiting when a turn starts run as that one
// turn. The CLI echoes each, in order, and the turn's user_message_uuid is
// the LAST member's while user_message_uuids lists them all in consumption
// order (folds after them).

/** frame stamped with uuid, as the CLI stamps the first frame of uuid's turn. */
export function stamped<T extends Record<string, unknown>>(frame: T, uuid: string, also: string[] = []): T {
  return { ...frame, user_message_uuid: uuid, user_message_uuids: [uuid, ...also] };
}

/** The replay echo the CLI sends when it consumes the message sent with uuid. */
export function replay(uuid: string): Record<string, unknown> {
  return { type: 'user', isReplay: true, uuid, parent_tool_use_id: null, message: { role: 'user', content: '' } };
}

export class FakeCli {
  private readonly fold: boolean;
  private readonly batch: boolean;
  /** The messages the running turn started for, in consumption order (a batch has several). */
  private members: string[] = [];
  /** Messages folded into the running turn, in fold order. */
  private folded: string[] = [];
  /** The running turn's latest frame was a tool result: the next assistant frame starts a new tool round. */
  private afterTools = false;

  constructor(opts: { fold?: boolean; batch?: boolean } = {}) {
    this.fold = opts.fold === true;
    this.batch = opts.batch === true;
  }

  /** Messages sent and not yet taken up, oldest first. */
  private readonly queued: string[] = [];
  /** Notices the CLI will run a turn of its own for before the next message. */
  private notices = 0;
  /** The turn running: the uuid it answers, '' for one of the CLI's own; undefined between turns. */
  private turn: string | undefined;

  /** The runner pushed a message with this uuid into the CLI's input. */
  send(uuid: string | undefined): void {
    if (uuid) this.queued.push(uuid);
  }

  /** The frames the CLI emits for frame: frame stamped, after the echo of a message it takes up. */
  frames(frame: Record<string, unknown>): Record<string, unknown>[] {
    if (frame.type === 'system' && frame.subtype === 'task_notification') {
      this.notices += 1;
      return [frame];
    }
    const assistant = frame.type === 'assistant' && !frame.parent_tool_use_id;
    const result = frame.type === 'result';
    if (!assistant && !result) {
      if (this.turn !== undefined && isToolResult(frame)) this.afterTools = true;
      return [frame];
    }
    if ('user_message_uuid' in frame) {
      if (result) this.turn = undefined;
      return [frame];
    }
    const out: Record<string, unknown>[] = [];
    let first = false;
    if (assistant && this.turn !== undefined && this.fold && this.afterTools && this.queued.length > 0) {
      // Between tool rounds: the CLI takes in what was sent meanwhile.
      const taken = this.queued.splice(0);
      for (const u of taken) out.push(replay(u));
      if (this.turn === '') {
        // Folded into a turn of the CLI's own: the turn is the first folded message's from here.
        this.turn = taken[0]!;
        this.members = [this.turn];
        this.folded = taken.slice(1);
        first = true;
      } else {
        this.folded.push(...taken);
      }
    }
    if (assistant) this.afterTools = false;
    if (this.turn === undefined) {
      const zeroCall = result && frame.num_turns === 0 && frame.is_error !== true;
      if (this.notices > 0 || zeroCall || this.queued.length === 0) {
        if (this.notices > 0) this.notices -= 1;
        this.turn = '';
      } else {
        const taken = this.batch ? this.queued.splice(0) : [this.queued.shift()!];
        for (const u of taken) out.push(replay(u));
        this.turn = taken[taken.length - 1]!;
        this.members = taken;
        first = true;
      }
    }
    const uuid = this.turn;
    const listed = [...this.members, ...this.folded];
    const members = [...this.members];
    if (result) {
      this.turn = undefined;
      this.members = [];
      this.folded = [];
      this.afterTools = false;
    }
    if (uuid === '') return [...out, frame];
    if (result) {
      out.push({ ...frame, user_message_uuid: uuid, user_message_uuids: listed });
      return out;
    }
    out.push(first ? { ...frame, user_message_uuid: uuid, user_message_uuids: members } : frame);
    return out;
  }
}

/** Whether frame is a user frame carrying a tool result. */
function isToolResult(frame: Record<string, unknown>): boolean {
  const content = (frame.message as { content?: unknown } | undefined)?.content;
  return frame.type === 'user' && frame.isReplay !== true && Array.isArray(content) && content.some((b) => (b as { type?: unknown })?.type === 'tool_result');
}

/**
 * A turn id minter for tests (MapperOptions.newTurnId): turn-1, turn-2, ...
 * per Mapper, so expectations stay readable. Production mints random UUIDs,
 * since a counter restarts in every harness launch (IMM-2209).
 */
export function countedTurnIds(): () => string {
  let n = 0;
  return () => `turn-${++n}`;
}
