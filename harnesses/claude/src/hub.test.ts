import http2 from 'node:http2';
import { afterEach, describe, expect, it } from 'vitest';
import { create } from '@bufbuild/protobuf';
import { timestampNow } from '@bufbuild/protobuf/wkt';
import {
  connectNodeAdapter,
  createGrpcTransport,
  Http2SessionManager,
} from '@connectrpc/connect-node';
import { Code, ConnectError } from '@connectrpc/connect';
import { HubClient, type HubOptions } from './hub.js';
import { DispatchBroker } from './dispatch.js';
import {
  AgentEventSchema,
  AgentsResultSchema,
  type AgentsResult,
  ListAgentsRequestedSchema,
  ReadAgentRequestedSchema,
  AgentStartedSchema,
  AttachedSchema,
  DispatchRequestedSchema,
  BranchReportSchema,
  WorktreeReportSchema,
  DispatchResultSchema,
  type DispatchResult,
  PermissionDecisionSchema,
  HarnessHub,
  PromptSchema,
  SnapshotRequestSchema,
  InterruptTurnSchema,
  PermissionRuleSchema,
  PermissionRulesSchema,
  McpServerSchema,
  McpServersSchema,
  SessionGoalSchema,
  GoalOutcomeSchema,
  GoalProposalSchema,
  SessionContextSchema,
  SnapshotSchema,
  ToHarnessSchema,
  type AgentEvent,
  type PermissionDecision,
  type FromHarness,
  type Prompt,
  type ToHarness,
  SkillBundleSchema,
  SkillFetchSchema,
  SkillsLoadedSchema,
} from './gen/huddle/harness/v1/harness_pb.js';

const TOKEN = 'hub-token-1';
const LAUNCH_ID = 'launch-9';
const HOOKS = ['PreToolUse', 'Stop'];
const TOOLS = ['Read', 'Task'];

let server: http2.Http2Server | undefined;
let sessionMgr: Http2SessionManager | undefined;
const clients: HubClient[] = [];

afterEach(async () => {
  for (const c of clients.splice(0)) c.close();
  // Release the client's pooled http2 session so the server can close.
  sessionMgr?.abort();
  sessionMgr = undefined;
  const s = server;
  server = undefined;
  if (s) await new Promise<void>((resolve) => s.close(() => resolve()));
});

function listen(
  handler: (
    request: http2.Http2ServerRequest,
    response: http2.Http2ServerResponse,
  ) => void,
): Promise<{
  server: http2.Http2Server;
  addr: string;
}> {
  const s = http2.createServer(handler);
  return new Promise((resolve) => {
    s.listen(0, '127.0.0.1', () => {
      const port = (s.address() as { port: number }).port;
      resolve({ server: s, addr: `127.0.0.1:${port}` });
    });
  });
}

async function until(cond: () => boolean, timeoutMs = 3000): Promise<void> {
  const deadline = Date.now() + timeoutMs;
  while (!cond()) {
    if (Date.now() > deadline) throw new Error('timed out waiting for condition');
    await new Promise((resolve) => setTimeout(resolve, 5));
  }
}

// Blocks the event loop, which the client shares with the test server. A
// stall longer than heartbeatMs (50 here) lets the client's heartbeat timer
// fire before it reads an answer the server wrote at the end of the stall.
function stall(ms: number): void {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    // busy wait
  }
}

// The seqs of the agent events in stream, in arrival order.
function seqs(stream: FromHarness[] | undefined): bigint[] {
  return (stream ?? []).flatMap((m) => (m.msg.case === 'agentEvent' ? [m.msg.value.seq] : []));
}

function event(seq: bigint): AgentEvent {
  return create(AgentEventSchema, {
    agentId: 'a1',
    seq,
    at: timestampNow(),
    kind: { case: 'agentStarted', value: create(AgentStartedSchema, {}) },
  });
}

// What the Go hub sends as the first frame of every accepted stream: for
// each agent, the last event seq it has applied.
function attachAck(applied: Record<string, bigint> = {}): ToHarness {
  return create(ToHarnessSchema, {
    msg: { case: 'attached', value: create(AttachedSchema, { appliedSeq: applied }) },
  });
}

function makeClient(
  addr: string,
  over: Partial<HubOptions> = {},
): { client: HubClient; prompts: Prompt[] } {
  const prompts: Prompt[] = [];
  sessionMgr = new Http2SessionManager(`http://${addr}`);
  const client = new HubClient({
    addr,
    token: TOKEN,
    launchId: LAUNCH_ID,
    harnessId: 'h1',
    harnessVersion: '0.1.0',
    hookNames: HOOKS,
    allowedTools: TOOLS,
    onPrompt: (p) => prompts.push(p),
    onSnapshotRequest: (r) =>
      create(SnapshotSchema, { requestId: r.requestId, takenAt: timestampNow() }),
    heartbeatMs: 50,
    backoffStartMs: 20,
    backoffMaxMs: 100,
    giveUpMs: 300,
    transport: createGrpcTransport({ baseUrl: `http://${addr}`, sessionManager: sessionMgr }),
    ...over,
  });
  clients.push(client);
  return { client, prompts };
}

describe('HubClient', () => {
  it(
    'greets, sends heartbeats, answers snapshot requests and forwards prompts',
    async () => {
      const state: {
        auth: string | null;
        launch: string | null;
        seen: FromHarness[];
      } = { auth: null, launch: null, seen: [] };
      const { server: s, addr } = await listen(
        connectNodeAdapter({
          routes: (router) =>
            router.service(HarnessHub, {
              async *attach(reqs, ctx) {
                state.auth = ctx.requestHeader.get('authorization');
                state.launch = ctx.requestHeader.get('huddle-launch-id');
                state.seen = [];
                let replied = false;
                for await (const m of reqs) {
                  state.seen.push(m);
                  if (!replied) {
                    replied = true;
                    yield attachAck({});
                    yield create(ToHarnessSchema, {
                      msg: {
                        case: 'prompt',
                        value: create(PromptSchema, { promptId: 'p1', text: 'do it' }),
                      },
                    });
                    yield create(ToHarnessSchema, {
                      msg: {
                        case: 'snapshotRequest',
                        value: create(SnapshotRequestSchema, { requestId: 'r1' }),
                      },
                    });
                  }
                }
              },
            }),
        }),
      );
      server = s;

      const { client, prompts } = makeClient(addr);
      const runP = client.run();

      const heartbeats = () => state.seen.filter((m) => m.msg.case === 'heartbeat').length;
      const snapshot = () => state.seen.find((m) => m.msg.case === 'snapshot');
      await until(() => prompts.length >= 1 && heartbeats() >= 2 && snapshot() !== undefined, 4000);

      expect(state.auth).toBe(`Bearer ${TOKEN}`);
      expect(state.launch).toBe(LAUNCH_ID);

      const first = state.seen[0];
      expect(first.msg.case).toBe('hello');
      if (first.msg.case !== 'hello') return;
      const hello = first.msg.value;
      expect(hello.harnessId).toBe('h1');
      expect(hello.harnessKind).toBe('claude-agent-sdk');
      expect(hello.harnessVersion).toBe('0.1.0');
      expect(hello.capabilities).toMatchObject({
        subagentTools: true,
        subagentState: true,
        exactParentLinks: true,
        agentModel: true,
        agentProvider: true,
        permissionRequests: false,
        unattended: false,
        modelCallActivity: true,
        compactionEvents: true,
        cwdEvents: true,
        worktreeEvents: false,
        taskEvents: true,
        progressEvents: true,
        thoughtEvents: true,
        structuredOutput: true,
        promptConsumed: true,
        freshTurns: true,
        temperature: true,
        interruptTurn: true,
        projectPermissionRules: false,
        liveMcpServers: false,
        liveSessionContext: false,
        repoClones: true,
        inlineMediaTypes: ['image/png', 'image/jpeg', 'image/webp', 'image/gif', 'application/pdf'],
        attachmentFiles: true,
        hookNames: HOOKS,
        allowedTools: TOOLS,
      });

      expect(heartbeats()).toBeGreaterThanOrEqual(2);

      const snap = (snapshot() as { msg: { value: { requestId: string } } }).msg.value;
      expect(snap.requestId).toBe('r1');

      expect(prompts).toHaveLength(1);
      expect(prompts[0].promptId).toBe('p1');
      expect(prompts[0].text).toBe('do it');

      client.close();
      await runP;
    },
    10000,
  );

  it('reopens with a fresh Hello after the server ends the stream, resending queued events in order', async () => {
    const seenAll: FromHarness[][] = [];
    let firstEnded = false;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              const seen: FromHarness[] = [];
              seenAll.push(seen);
              const first = seenAll.length === 1;
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'hello') yield attachAck({});
                if (first && m.msg.case === 'hello') {
                  firstEnded = true;
                  return; // end the first stream from the server side
                }
              }
            },
          }),
      }),
    );
    server = s;

    const { client } = makeClient(addr);
    const runP = client.run();

    await until(() => firstEnded, 4000);
    client.send(event(1n));
    client.send(event(2n));

    await until(() => (seenAll[1]?.length ?? 0) >= 3, 2000);
    expect(seenAll.length).toBeGreaterThanOrEqual(2);
    const second = seenAll[1];

    expect(second[0].msg.case).toBe('hello');
    expect(second[1].msg.case).toBe('agentEvent');
    expect(second[2].msg.case).toBe('agentEvent');
    if (second[1].msg.case !== 'agentEvent' || second[2].msg.case !== 'agentEvent') return;
    expect(second[1].msg.value.seq).toBe(1n);
    expect(second[2].msg.value.seq).toBe(2n);

    client.close();
    await runP;
  }, 10000);

  it('redelivers the gap after a crash, once, and nothing the restarted hub already has', async () => {
    // The stall this covers: the first hub applies e1 and e2, then dies
    // before applying e3 while the client believes the stream is live. The
    // restarted hub acks a1 up to seq 2 and dedupes by seq, exactly as the
    // Go hub does. e3 must be applied exactly once, and e1, e2 must not be
    // applied a second time.
    const appliedAfterReboot: bigint[] = [];
    let heartbeatsAfterReboot = 0;
    let n = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              n += 1;
              const first = n === 1;
              let acked = false;
              for await (const m of reqs) {
                if (!acked) {
                  acked = true;
                  // The restarted hub persisted e1, e2 before it died.
                  yield attachAck(first ? {} : { a1: 2n });
                }
                if (!first && m.msg.case === 'heartbeat') heartbeatsAfterReboot++;
                if (m.msg.case !== 'agentEvent') continue;
                const seq = m.msg.value.seq;
                if (first) {
                  if (seq >= 3n) {
                    // Stay open past a heartbeat, then die with e3
                    // unapplied.
                    await new Promise((resolve) => setTimeout(resolve, 100));
                    throw new ConnectError('crash', Code.Unavailable);
                  }
                  // e1, e2 applied; the hub dedupes by seq, so resends of
                  // seqs at or below its last applied one are ignored.
                } else if (seq > 2n) {
                  appliedAfterReboot.push(seq);
                }
              }
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, { giveUpMs: 10000 });
    const runP = client.run();
    client.send(event(1n));
    client.send(event(2n));
    client.send(event(3n));
    // A heartbeat follows the resent queue on the same stream, so by the
    // first one the restarted hub has read every resent event.
    await until(() => heartbeatsAfterReboot >= 1, 4000);
    // close() half-closes the stream and run() settles only once the hub
    // has ended it, so by then the hub has read every frame the client will
    // ever send: a duplicate cannot arrive later.
    client.close();
    await runP;
    expect(n).toBe(2);
    expect(appliedAfterReboot).toEqual([3n]);
  }, 10000);

  it('rejects run() after giveUpMs when it can never connect', async () => {
    // Listen once so we have a real address, then close it: connections to
    // the freed port are refused.
    const { server: s } = await listen(
      connectNodeAdapter({
        routes: (router) => router.service(HarnessHub, { attach: async function* () {} }),
      }),
    );
    await new Promise<void>((resolve) => s.close(() => resolve()));
    server = undefined;

    const client = new HubClient({
      addr: '127.0.0.1:1',
      token: TOKEN,
      launchId: LAUNCH_ID,
      harnessId: 'h1',
      harnessVersion: '0.1.0',
      hookNames: HOOKS,
      allowedTools: TOOLS,
      onPrompt: () => {},
      onSnapshotRequest: (r) => create(SnapshotSchema, { requestId: r.requestId }),
      backoffStartMs: 20,
      backoffMaxMs: 40,
      giveUpMs: 300,
    });

    const t0 = Date.now();
    await expect(client.run()).rejects.toThrow('no connection');
    const elapsed = Date.now() - t0;
    expect(elapsed).toBeGreaterThanOrEqual(250);
    expect(elapsed).toBeLessThan(5000);
  }, 10000);
  it('holds events sent while the hub is down and delivers each once, in order, when it comes up', async () => {
    // Reserve a port, then free it so attempts are refused until we listen again.
    const reserved = await listen(() => {});
    const addr = reserved.addr;
    const port = Number(addr.split(':')[1]);
    await new Promise<void>((resolve) => reserved.server.close(() => resolve()));

    const streams: FromHarness[][] = [];
    const { client } = makeClient(addr, { giveUpMs: 10000, backoffMaxMs: 40 });
    const runP = client.run();
    // Spread the sends over several refused attempts.
    for (let i = 1n; i <= 6n; i++) {
      client.send(event(i));
      await new Promise((resolve) => setTimeout(resolve, 15));
    }

    const s = http2.createServer(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              const seen: FromHarness[] = [];
              streams.push(seen);
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'hello') yield attachAck({});
              }
            },
          }),
      }),
    );
    await new Promise<void>((resolve) => s.listen(port, '127.0.0.1', () => resolve()));
    server = s;

    const events = () => seqs(streams[0]);
    await until(() => events().length >= 6, 2000);
    client.send(event(7n));
    await until(() => events().length >= 7, 2000);
    // Once run() settles the hub has ended the stream after reading all of
    // it, so a duplicate would be in streams already.
    client.close();
    await runP;

    expect(streams).toHaveLength(1);
    expect(streams[0][0].msg.case).toBe('hello');
    expect(events()).toEqual([1n, 2n, 3n, 4n, 5n, 6n, 7n]);
  }, 10000);

  it('loses no queued event to a stream the hub refuses', async () => {
    // The transport pulls frames before the hub answers, so a refused
    // stream may already hold queued events.
    const streams: FromHarness[][] = [];
    let n = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              n++;
              if (n <= 3) throw new ConnectError('not yet', Code.Unauthenticated);
              const seen: FromHarness[] = [];
              streams.push(seen);
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'hello') yield attachAck({});
              }
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, { giveUpMs: 10000, backoffMaxMs: 40 });
    for (let i = 1n; i <= 3n; i++) client.send(event(i));
    const runP = client.run();
    for (let i = 4n; i <= 6n; i++) {
      await new Promise((resolve) => setTimeout(resolve, 15));
      client.send(event(i));
    }
    const events = () => seqs(streams[0]);
    await until(() => events().length >= 6, 2000);
    client.close();
    await runP;
    expect(streams).toHaveLength(1);
    expect(streams[0][0].msg.case).toBe('hello');
    expect(events()).toEqual([1n, 2n, 3n, 4n, 5n, 6n]);
  }, 10000);

  // An event-loop stall longer than heartbeatMs lets the heartbeat timer
  // fire before the client reads an answer the hub already wrote. Neither
  // the timer nor anything else short of a message from the hub may count
  // such a stream as live, or its events are dropped.
  it('loses no event to a stream refused during an event-loop stall', async () => {
    const streams: FromHarness[][] = [];
    let n = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              n++;
              if (n === 1) {
                stall(80);
                throw new ConnectError('not yet', Code.Unauthenticated);
              }
              const seen: FromHarness[] = [];
              streams.push(seen);
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'hello') yield attachAck({});
              }
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, { giveUpMs: 10000 });
    for (let i = 1n; i <= 3n; i++) client.send(event(i));
    const runP = client.run();
    await until(() => streams.length >= 1 && streams[0].some((m) => m.msg.case === 'heartbeat'), 4000);
    client.close();
    await runP;
    expect(n).toBe(2);
    expect(seqs(streams[0])).toEqual([1n, 2n, 3n]);
  }, 10000);

  it('loses no event to a stream the hub ends, without an ack, during an event-loop stall', async () => {
    const streams: FromHarness[][] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              const seen: FromHarness[] = [];
              streams.push(seen);
              const first = streams.length === 1;
              for await (const m of reqs) {
                seen.push(m);
                if (first && m.msg.case === 'hello') {
                  stall(80);
                  return; // end the stream cleanly, before any Attached
                }
                if (m.msg.case === 'hello') yield attachAck({});
              }
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, { giveUpMs: 10000 });
    client.send(event(1n));
    client.send(event(2n));
    const runP = client.run();
    await until(() => streams.length >= 2 && streams[1].some((m) => m.msg.case === 'heartbeat'), 4000);
    client.close();
    await runP;
    expect(streams).toHaveLength(2);
    expect(streams[1][0].msg.case).toBe('hello');
    expect(seqs(streams[1])).toEqual([1n, 2n]);
  }, 10000);

  it('gives up on a hub that refuses every stream during an event-loop stall', async () => {
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            // eslint-disable-next-line require-yield
            async *attach() {
              stall(80);
              throw new ConnectError('unauthenticated', Code.Unauthenticated);
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr);
    const runP = client.run();
    // giveUpMs is 300. If a refused stream counted as live the clock would
    // restart on every attempt and run() would never settle.
    const outcome = await Promise.race([
      runP.then(
        () => 'resolved',
        (err: Error) => err.message,
      ),
      new Promise<string>((resolve) => setTimeout(() => resolve('still running'), 3000)),
    ]);
    expect(outcome).toBe('hub: no connection for 300ms');
  }, 10000);

  it('backs off doubling to the cap, and resets after a live stream', async () => {
    const attachAt: number[] = [];
    let n = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              attachAt.push(Date.now());
              n++;
              if (n !== 5) throw new ConnectError('refused', Code.Unauthenticated);
              // The fifth stream is live: it acks, answers, then fails.
              yield attachAck({});
              yield create(ToHarnessSchema, {
                msg: { case: 'prompt', value: create(PromptSchema, { promptId: 'p' }) },
              });
              for await (const m of reqs) if (m.msg.case === 'heartbeat') break;
              throw new ConnectError('dropped', Code.Unavailable);
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, { backoffStartMs: 40, backoffMaxMs: 160, giveUpMs: 10000 });
    const runP = client.run();
    await until(() => attachAt.length >= 7, 6000);
    client.close();
    await runP;

    const gap = (i: number) => attachAt[i] - attachAt[i - 1];
    // Refusals: about 40, 80, 160 (capped), 160.
    expect(gap(1)).toBeGreaterThanOrEqual(35);
    expect(gap(2)).toBeGreaterThanOrEqual(75);
    expect(gap(3)).toBeGreaterThanOrEqual(155);
    expect(gap(4)).toBeGreaterThanOrEqual(155);
    expect(gap(4)).toBeLessThan(310);
    // After the live fifth stream the backoff restarts at 40.
    expect(gap(6)).toBeLessThan(140);
  }, 10000);

  it('rejects run() when the hub refuses every stream, as for an ended session', async () => {
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            // eslint-disable-next-line require-yield
            async *attach() {
              throw new ConnectError('unauthenticated', Code.Unauthenticated);
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr);
    const t0 = Date.now();
    await expect(client.run()).rejects.toThrow('no connection');
    expect(Date.now() - t0).toBeGreaterThanOrEqual(250);
  }, 10000);

  // The hub acks every accepted stream (Attached is its first frame), so a
  // stream that answers nothing else must still count as live.
  it.each([
    ['answers', true],
    ['stays quiet', false],
  ])('measures giveUpMs from the end of a live stream that %s, not from start', async (_, answers) => {
    let failedAt = 0;
    let n = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach() {
              n++;
              if (n > 1) throw new ConnectError('unauthenticated', Code.Unauthenticated);
              yield attachAck({});
              if (answers) {
                yield create(ToHarnessSchema, {
                  msg: { case: 'prompt', value: create(PromptSchema, { promptId: 'p' }) },
                });
              }
              // Stay live for longer than giveUpMs, then drop.
              await new Promise((resolve) => setTimeout(resolve, 400));
              failedAt = Date.now();
              throw new ConnectError('dropped', Code.Unavailable);
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr);
    await expect(client.run()).rejects.toThrow('no connection');
    expect(failedAt).toBeGreaterThan(0);
    expect(Date.now() - failedAt).toBeGreaterThanOrEqual(250);
  }, 10000);

  it('close() ends run() promptly, even during a long backoff', async () => {
    const { client } = makeClient('127.0.0.1:1', { backoffStartMs: 5000, backoffMaxMs: 5000 });
    const runP = client.run();
    await new Promise((resolve) => setTimeout(resolve, 100));
    const t0 = Date.now();
    client.close();
    await runP;
    expect(Date.now() - t0).toBeLessThan(500);
  }, 10000);

  it('keeps the stream when a callback throws', async () => {
    let attaches = 0;
    let replied = false;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              attaches++;
              yield attachAck({});
              yield create(ToHarnessSchema, {
                msg: { case: 'prompt', value: create(PromptSchema, { promptId: 'p' }) },
              });
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'r2' }) },
              });
              for await (const m of reqs) if (m.msg.case === 'heartbeat') replied = true;
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, {
      onPrompt: () => {
        throw new Error('prompt handler bug');
      },
      onSnapshotRequest: () => {
        throw new Error('snapshot handler bug');
      },
    });
    const runP = client.run();
    await until(() => replied, 4000);
    expect(attaches).toBe(1);
    client.close();
    await runP;
  }, 10000);
  it('advertises permission requests when asked and hands each PermissionDecision to its callback (IMM-2063)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              yield create(ToHarnessSchema, {
                msg: {
                  case: 'permissionDecision',
                  value: create(PermissionDecisionSchema, { requestId: 'perm-1', allow: true, message: 'go', updatedInput: '{"a":1}' }),
                },
              });
              // The client handles messages in order, so the reply to this
              // request proves the decision before it was handled.
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'after' }) },
              });
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const decisions: PermissionDecision[] = [];
    const { client } = makeClient(addr, { permissionRequests: true, onPermissionDecision: (d) => decisions.push(d) });
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'snapshot'), 4000);
    expect(decisions).toHaveLength(1);
    expect(decisions[0]).toMatchObject({ requestId: 'perm-1', allow: true, message: 'go', updatedInput: '{"a":1}' });
    const hello = seen[0];
    expect(hello.msg.case).toBe('hello');
    if (hello.msg.case === 'hello') expect(hello.msg.value.capabilities?.permissionRequests).toBe(true);
    client.close();
    await runP;
  }, 10000);

  it('sends a dispatch request on the live stream, hands the result to its callback, and (IMM-2655)', async () => {
    const seen: FromHarness[] = [];
    let attaches = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              attaches++;
              yield attachAck({});
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'dispatchRequested') {
                  yield create(ToHarnessSchema, {
                    msg: { case: 'dispatchResult', value: create(DispatchResultSchema, { requestId: m.msg.value.requestId, text: 'done', branch: 'huddle/c1' }) },
                  });
                }
              }
            },
          }),
      }),
    );
    server = s;
    const results: DispatchResult[] = [];
    const { client } = makeClient(addr, { onDispatchResult: (r) => results.push(r) });
    // No stream yet: nothing goes out and nothing is queued for later.
    expect(client.sendDispatch(create(DispatchRequestedSchema, { requestId: 'early', prompt: 'p' }))).toBe(false);
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'hello'), 4000);
    expect(client.sendDispatch(create(DispatchRequestedSchema, { requestId: 'd1', toolCallId: 't1', prompt: 'go', agentType: 'reviewer', image: 'img' }))).toBe(true);
    await until(() => results.length === 1, 4000);
    expect(results[0]).toMatchObject({ requestId: 'd1', text: 'done', branch: 'huddle/c1' });
    const req = seen.find((m) => m.msg.case === 'dispatchRequested');
    expect(req?.msg.case === 'dispatchRequested' && req.msg.value).toMatchObject({ requestId: 'd1', toolCallId: 't1', prompt: 'go', agentType: 'reviewer', image: 'img' });
    expect(seen.some((m) => m.msg.case === 'dispatchRequested' && m.msg.value.requestId === 'early')).toBe(false);
    client.close();
    await runP;
    expect(attaches).toBe(1);
    // After close a request goes nowhere.
    expect(client.sendDispatch(create(DispatchRequestedSchema, { requestId: 'late', prompt: 'p' }))).toBe(false);
  }, 10000);

  it('sends an agents request on the live stream and hands the result and Attached.agent_control to their callbacks (IMM-3097)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield create(ToHarnessSchema, { msg: { case: 'attached', value: create(AttachedSchema, { appliedSeq: {}, agentControl: true }) } });
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'readAgentRequested') {
                  yield create(ToHarnessSchema, {
                    msg: { case: 'agentsResult', value: create(AgentsResultSchema, { requestId: m.msg.value.requestId, text: 'reply' }) },
                  });
                }
              }
            },
          }),
      }),
    );
    server = s;
    const results: AgentsResult[] = [];
    const attached: boolean[] = [];
    const { client } = makeClient(addr, { onAgentsResult: (r) => results.push(r), onAttached: (a) => attached.push(a.agentControl) });
    expect(client.sendAgents({ case: 'listAgentsRequested', value: create(ListAgentsRequestedSchema, { requestId: 'early' }) })).toBe(false);
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'hello'), 4000);
    await until(() => attached.length === 1, 4000);
    expect(attached).toEqual([true]);
    expect(client.sendAgents({ case: 'readAgentRequested', value: create(ReadAgentRequestedSchema, { requestId: 'a1', sessionId: 'c1' }) })).toBe(true);
    await until(() => results.length === 1, 4000);
    expect(results[0]).toMatchObject({ requestId: 'a1', text: 'reply' });
    const req = seen.find((m) => m.msg.case === 'readAgentRequested');
    expect(req?.msg.case === 'readAgentRequested' && req.msg.value).toMatchObject({ requestId: 'a1', sessionId: 'c1' });
    expect(seen.some((m) => m.msg.case === 'listAgentsRequested')).toBe(false);
    client.close();
    await runP;
  }, 10000);

  it('sends a dispatch cancel on the live stream, and nothing without one (IMM-2659)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, {});
    expect(client.sendDispatchCancel('early')).toBe(false);
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'hello'), 4000);
    expect(client.sendDispatchCancel('d1')).toBe(true);
    await until(() => seen.some((m) => m.msg.case === 'dispatchCancel'), 4000);
    const got = seen.filter((m) => m.msg.case === 'dispatchCancel').map((m) => (m.msg.case === 'dispatchCancel' ? m.msg.value.requestId : ''));
    expect(got).toEqual(['d1']);
    client.close();
    await runP;
    expect(client.sendDispatchCancel('late')).toBe(false);
  }, 10000);

  it('sends a worktree report on the live stream, and nothing without one (IMM-2656)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              for await (const m of reqs) seen.push(m);
              yield create(ToHarnessSchema, {});
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, {});
    const report = create(WorktreeReportSchema, { path: '/workspace/.huddle/worktrees/c1', branch: 'huddle/c1', head: 'abc', hasCommits: true, dirty: true, error: '' });
    expect(client.sendWorktreeReport(report)).toBe(false);
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'hello'), 4000);
    expect(client.sendWorktreeReport(report)).toBe(true);
    await until(() => seen.some((m) => m.msg.case === 'worktreeReport'), 4000);
    const got = seen.find((m) => m.msg.case === 'worktreeReport');
    expect(got?.msg.case === 'worktreeReport' && got.msg.value).toMatchObject({ branch: 'huddle/c1', head: 'abc', hasCommits: true, dirty: true });
    client.close();
    await runP;
    expect(client.sendWorktreeReport(report)).toBe(false);
  }, 10000);

  it('sends a branch report on the live stream, and false without one (IMM-2952)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              for await (const m of reqs) seen.push(m);
              yield create(ToHarnessSchema, {});
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, {});
    const report = create(BranchReportSchema, { branch: 'feat/x' });
    expect(client.sendBranchReport(report)).toBe(false);
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'hello'), 4000);
    expect(client.sendBranchReport(report)).toBe(true);
    await until(() => seen.some((m) => m.msg.case === 'branchReport'), 4000);
    const got = seen.find((m) => m.msg.case === 'branchReport');
    expect(got?.msg.case === 'branchReport' && got.msg.value).toMatchObject({ branch: 'feat/x' });
    client.close();
    await runP;
    expect(client.sendBranchReport(report)).toBe(false);
  }, 10000);

  it('sends a skill fetch and a skills report on the live stream, and hands the bundle answer to its callback (IMM-2879)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              for await (const m of reqs) {
                seen.push(m);
                if (m.msg.case === 'skillFetch') {
                  yield create(ToHarnessSchema, { msg: { case: 'skillBundle', value: create(SkillBundleSchema, { requestId: m.msg.value.requestId, skillId: m.msg.value.skillId, bundle: new Uint8Array([1, 2, 3]) }) } });
                }
              }
            },
          }),
      }),
    );
    server = s;
    const answers: { requestId: string; skillId: string; bundle: number[] }[] = [];
    const { client } = makeClient(addr, { onSkillBundle: (b) => answers.push({ requestId: b.requestId, skillId: b.skillId, bundle: [...b.bundle] }) });
    const fetchReq = create(SkillFetchSchema, { requestId: 'f1', skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001' });
    const report = create(SkillsLoadedSchema, { loaded: ['pdf'] });
    // No stream yet: nothing goes out and nothing is queued.
    expect(client.sendSkillFetch(fetchReq)).toBe(false);
    expect(client.sendSkillsLoaded(report)).toBe(false);
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'hello'), 4000);
    expect(client.sendSkillFetch(fetchReq)).toBe(true);
    expect(client.sendSkillsLoaded(report)).toBe(true);
    await until(() => answers.length === 1 && seen.some((m) => m.msg.case === 'skillsLoaded'), 4000);
    expect(answers).toEqual([{ requestId: 'f1', skillId: 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001', bundle: [1, 2, 3] }]);
    const got = seen.find((m) => m.msg.case === 'skillsLoaded');
    expect(got?.msg.case === 'skillsLoaded' && got.msg.value.loaded).toEqual(['pdf']);
    client.close();
    await runP;
    expect(client.sendSkillFetch(fetchReq)).toBe(false);
  }, 10000);

  it('keeps a pending dispatch across a stream ending and a reconnect, and settles it from the result on the new stream (IMM-2655)', async () => {
    let attaches = 0;
    let requestId = '';
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              const n = ++attaches;
              yield attachAck({});
              if (n === 1) {
                // The first stream takes the request, then ends without answering.
                for await (const m of reqs) {
                  if (m.msg.case === 'dispatchRequested') {
                    requestId = m.msg.value.requestId;
                    return;
                  }
                }
                return;
              }
              // The second stream answers it: the server's wait outlived the reconnect.
              await until(() => requestId !== '', 4000);
              yield create(ToHarnessSchema, {
                msg: { case: 'dispatchResult', value: create(DispatchResultSchema, { requestId, text: 'late but whole' }) },
              });
              for await (const _ of reqs) void _;
            },
          }),
      }),
    );
    server = s;
    let live: DispatchBroker | undefined;
    const { client } = makeClient(addr, { onDispatchResult: (r) => void live?.resolve(r) });
    live = new DispatchBroker((req) => client.sendDispatch(req));
    const runP = client.run();
    await until(() => attaches === 1, 4000);
    await new Promise((r) => setTimeout(r, 100));
    const call = live.dispatch({ prompt: 'go' }, 'toolu_1');
    await until(() => attaches >= 2, 6000);
    await expect(call).resolves.toEqual({ ok: true, text: 'late but whole', branch: '', head: '' });
    expect(live.size()).toBe(0);
    client.close();
    await runP;
  }, 15000);

  it('hands each InterruptTurn to its callback, and a callback error does not end the stream (IMM-2026)', async () => {
    const seen: FromHarness[] = [];
    let attaches = 0;
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              attaches++;
              yield attachAck({});
              yield create(ToHarnessSchema, { msg: { case: 'interruptTurn', value: create(InterruptTurnSchema, { turnId: 'turn-7' }) } });
              yield create(ToHarnessSchema, { msg: { case: 'interruptTurn', value: create(InterruptTurnSchema, { turnId: 'turn-8' }) } });
              // The reply proves both interrupts before it were handled.
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'after' }) },
              });
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const turns: string[] = [];
    const { client } = makeClient(addr, {
      onInterruptTurn: (i) => {
        turns.push(i.turnId);
        if (i.turnId === 'turn-7') throw new Error('interrupt handler bug');
      },
    });
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'snapshot'), 4000);
    expect(turns).toEqual(['turn-7', 'turn-8']);
    expect(attaches).toBe(1);
    client.close();
    await runP;
  }, 10000);

  it('hands each PermissionRules list to its callback, and says project_permission_rules in Hello only when asked (IMM-2417)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              yield create(ToHarnessSchema, {
                msg: {
                  case: 'permissionRules',
                  value: create(PermissionRulesSchema, { rules: [create(PermissionRuleSchema, { toolName: 'Bash', ruleContent: 'npm test:*' })] }),
                },
              });
              yield create(ToHarnessSchema, { msg: { case: 'permissionRules', value: create(PermissionRulesSchema, { rules: [] }) } });
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'after' }) },
              });
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const lists: string[][] = [];
    const { client } = makeClient(addr, {
      projectPermissionRules: true,
      onPermissionRules: (r) => {
        lists.push(r.rules.map((x) => `${x.toolName}:${x.ruleContent}`));
        if (lists.length === 1) throw new Error('rules handler bug');
      },
    });
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'snapshot'), 4000);
    expect(lists).toEqual([['Bash:npm test:*'], []]);
    const hello = seen[0];
    if (hello.msg.case === 'hello') expect(hello.msg.value.capabilities?.projectPermissionRules).toBe(true);
    else throw new Error('first message is not Hello');
    client.close();
    await runP;
  }, 10000);

  it('hands each McpServers list to its callback, and says live_mcp_servers in Hello only when asked (IMM-2773)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              yield create(ToHarnessSchema, {
                msg: { case: 'mcpServers', value: create(McpServersSchema, { servers: [create(McpServerSchema, { name: 'monarch', tier: 3 })] }) },
              });
              yield create(ToHarnessSchema, { msg: { case: 'mcpServers', value: create(McpServersSchema, { servers: [] }) } });
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'after' }) },
              });
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const lists: string[][] = [];
    const { client } = makeClient(addr, {
      liveMcpServers: true,
      onMcpServers: (m) => {
        lists.push(m.servers.map((x) => `${x.name}:${x.tier}`));
        if (lists.length === 1) throw new Error('mcp handler bug');
      },
    });
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'snapshot'), 4000);
    expect(lists).toEqual([['monarch:3'], []]);
    const hello = seen[0];
    if (hello.msg.case === 'hello') expect(hello.msg.value.capabilities?.liveMcpServers).toBe(true);
    else throw new Error('first message is not Hello');
    client.close();
    await runP;
  }, 10000);

  it('hands each SessionContext to its callback, and says live_session_context in Hello only when asked (IMM-2776)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              yield create(ToHarnessSchema, { msg: { case: 'sessionContext', value: create(SessionContextSchema, { markdown: 'one' }) } });
              yield create(ToHarnessSchema, { msg: { case: 'sessionContext', value: create(SessionContextSchema, { markdown: 'two' }) } });
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'after' }) },
              });
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const docs: string[] = [];
    const { client } = makeClient(addr, {
      liveSessionContext: true,
      onSessionContext: (c) => {
        docs.push(c.markdown);
        if (docs.length === 1) throw new Error('context handler bug');
      },
    });
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'snapshot'), 4000);
    expect(docs).toEqual(['one', 'two']);
    const hello = seen[0];
    if (hello.msg.case === 'hello') expect(hello.msg.value.capabilities?.liveSessionContext).toBe(true);
    else throw new Error('first message is not Hello');
    client.close();
    await runP;
  }, 10000);

  it('hands each SessionGoal to its callback, and says session_goal in Hello only when asked (IMM-3058)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              yield create(ToHarnessSchema, { msg: { case: 'sessionGoal', value: create(SessionGoalSchema, { objective: 'ship', criteria: 'c', version: 'v1' }) } });
              yield create(ToHarnessSchema, { msg: { case: 'sessionGoal', value: create(SessionGoalSchema, { cleared: true }) } });
              yield create(ToHarnessSchema, {
                msg: { case: 'snapshotRequest', value: create(SnapshotRequestSchema, { requestId: 'after' }) },
              });
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const goals: Array<[boolean, string, string]> = [];
    const { client } = makeClient(addr, {
      sessionGoal: true,
      onSessionGoal: (g) => {
        goals.push([g.cleared, g.objective, g.version]);
        if (goals.length === 1) throw new Error('goal handler bug');
      },
    });
    const runP = client.run();
    await until(() => seen.some((m) => m.msg.case === 'snapshot'), 4000);
    expect(goals).toEqual([
      [false, 'ship', 'v1'],
      [true, '', ''],
    ]);
    const hello = seen[0];
    if (hello.msg.case === 'hello') {
      expect(hello.msg.value.capabilities?.sessionGoal).toBe(true);
      // IMM-3103: the server reads an unset dispatch background as its own to decide only from this.
      expect(hello.msg.value.capabilities?.dispatchBackgroundDefault).toBe(true);
    }
    else throw new Error('first message is not Hello');
    // An outcome goes up the stream.
    expect(client.sendGoalOutcome(create(GoalOutcomeSchema, { status: 'met', text: 'ok', goalVersion: 'v1' }))).toBe(true);
    await until(() => seen.some((m) => m.msg.case === 'goalOutcome'), 4000);
    const out = seen.find((m) => m.msg.case === 'goalOutcome');
    expect(out?.msg.value).toMatchObject({ status: 'met', text: 'ok', goalVersion: 'v1' });
    // A proposal goes up too (IMM-3060).
    expect(client.sendGoalProposal(create(GoalProposalSchema, { objective: 'o', criteria: 'c', note: 'n' }))).toBe(true);
    await until(() => seen.some((m) => m.msg.case === 'goalProposal'), 4000);
    expect(seen.find((m) => m.msg.case === 'goalProposal')?.msg.value).toMatchObject({ objective: 'o', criteria: 'c', note: 'n' });
    client.close();
    await runP;
  }, 10000);

  it('advertises an unattended session when asked (IMM-2217)', async () => {
    const seen: FromHarness[] = [];
    const { server: s, addr } = await listen(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              yield attachAck({});
              for await (const m of reqs) seen.push(m);
            },
          }),
      }),
    );
    server = s;
    const { client } = makeClient(addr, { unattended: true });
    const runP = client.run();
    await until(() => seen.length > 0, 4000);
    const hello = seen[0];
    expect(hello.msg.case).toBe('hello');
    if (hello.msg.case === 'hello') {
      expect(hello.msg.value.capabilities).toMatchObject({ unattended: true, permissionRequests: false, questionRequests: false });
    }
    client.close();
    await runP;
  }, 10000);
});
