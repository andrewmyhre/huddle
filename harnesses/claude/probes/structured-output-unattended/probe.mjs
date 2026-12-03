// The IMM-2224 probe driver: one structured turn through the harness's own
// Runner (harnesses/claude/src/runner.ts, compiled), with the Agent SDK's
// real query() and so the real bundled CLI, against the fake API that
// fake-api.mjs serves. Run it only through run.sh, which builds the
// harness, starts the fake API and runs this under env -i and strace.
//
// The Runner is driven exactly as main.ts drives it (runnerOptions in
// wiring.ts): the same RunnerOptions, the same SDK env rule (the process
// env, less the hub token and CLAUDE_CODE_OAUTH_TOKEN). The only addition is
// a pass-through queryFn that records the options the Runner handed to
// query() and every SDKMessage the SDK yielded, so the raw result message
// can be read beside the AgentEvents the Runner emitted.
//
// Usage: node probe.mjs <out.json> <unattended: 1|0>

import { writeFileSync } from 'node:fs';

const [, , outFile, unattendedArg] = process.argv;
if (!outFile || !unattendedArg) {
  process.stderr.write('usage: node probe.mjs <out.json> <1|0>\n');
  process.exit(2);
}
// Defence in depth: run.sh sets these, but refuse to start at all if the
// API is not loopback or a real-looking credential is present.
const base = process.env.ANTHROPIC_BASE_URL ?? '';
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base)) {
  process.stderr.write(`probe: ANTHROPIC_BASE_URL must be http://127.0.0.1:<port>, got ${JSON.stringify(base)}\n`);
  process.exit(2);
}
if (process.env.CLAUDE_CODE_OAUTH_TOKEN || process.env.ANTHROPIC_AUTH_TOKEN || process.env.ANTHROPIC_API_KEY !== 'sk-ant-fake-probe-key') {
  process.stderr.write('probe: refusing to run with anything but the fake key\n');
  process.exit(2);
}

// Run from a copy of harnesses/claude (run.sh makes one): dist/ is two
// levels up and the SDK resolves from that copy's node_modules.
const { Runner } = await import('../../dist/runner.js');
const { Mapper } = await import('../../dist/mapper.js');
const { AgentEventSchema } = await import('../../dist/gen/huddle/harness/v1/harness_pb.js');
const { query } = await import('@anthropic-ai/claude-agent-sdk');
const { toJson } = await import('@bufbuild/protobuf');

const unattended = unattendedArg === '1';
const SCHEMA = { type: 'object', properties: { answer: { type: 'string' } }, required: ['answer'] };
const PROMPT = 'IMM2224-PROBE: name a small citrus fruit. Reply with the structured answer.';

const record = { unattended, schema: SCHEMA, prompt: PROMPT, queryOptions: [], sdkMessages: [], events: [], errors: [] };

// The SDK env rule from src/subscription.ts (sdkEnv): the process env less these.
const WITHHELD_ENV = ['HUDDLE_HUB_TOKEN', 'CLAUDE_CODE_OAUTH_TOKEN'];
const env = { ...process.env };
for (const n of WITHHELD_ENV) delete env[n];

const plain = (v) =>
  JSON.parse(JSON.stringify(v, (_k, x) => (typeof x === 'function' ? '[function]' : typeof x === 'bigint' ? String(x) : x)));

const tapQuery = (params) => {
  record.queryOptions.push(plain(params.options));
  const h = query(params);
  return {
    [Symbol.asyncIterator]() {
      const it = h[Symbol.asyncIterator]();
      return {
        async next() {
          const r = await it.next();
          if (!r.done) record.sdkMessages.push(plain(r.value));
          return r;
        },
        async return(v) {
          return it.return ? it.return(v) : { done: true, value: v };
        },
      };
    },
    interrupt: () => h.interrupt(),
    close: () => h.close(),
  };
};

let completed;
const turnDone = new Promise((resolve) => (completed = resolve));
const mapper = new Mapper({ model: 'claude-sonnet-4-5', provider: 'anthropic', secrets: [], resumed: false });
const runner = new Runner(
  mapper,
  {
    cwd: process.cwd(),
    model: 'claude-sonnet-4-5',
    env,
    onError: (err) => record.errors.push(err instanceof Error ? err.message : String(err)),
    allowedTools: undefined,
    session: undefined,
    askPermission: false,
    unattended,
    swapWaitMs: undefined,
  },
  (ev) => {
    record.events.push(toJson(AgentEventSchema, ev));
    if (ev.kind?.case === 'turnCompleted') completed('turnCompleted');
  },
  tapQuery,
);

const session = runner.start();
runner.prompt('probe-1', PROMPT, { outputSchema: SCHEMA });
const outcome = await Promise.race([
  turnDone,
  session.then(() => 'session ended'),
  new Promise((r) => setTimeout(() => r('timeout after 120s'), 120_000)),
]);
record.outcome = outcome;
await Promise.race([runner.stop(), new Promise((r) => setTimeout(r, 15_000))]);

const result = record.sdkMessages.filter((m) => m.type === 'result');
const init = record.sdkMessages.find((m) => m.type === 'system' && m.subtype === 'init');
record.summary = {
  outcome,
  initTools: init?.tools,
  cliVersion: init?.claude_code_version,
  results: result.map((m) => ({ subtype: m.subtype, is_error: m.is_error, structured_output: m.structured_output, errors: m.errors, permission_denials: m.permission_denials })),
  turnCompleted: record.events.filter((e) => e.turnCompleted).map((e) => e.turnCompleted),
  toolStarted: record.events.filter((e) => e.toolStarted).map((e) => e.toolStarted),
  errors: record.errors,
};
writeFileSync(outFile, JSON.stringify(record, null, 2));
process.stdout.write(JSON.stringify(record.summary, null, 2) + '\n');
process.exit(0);
