// The IMM-2883 probe driver: what does a child start with? Builds the
// harness's Runner from env exactly as main.ts does (readEnv, runnerOptions),
// runs one prompt through the SDK's real query() and so the real bundled CLI,
// and the fake API (../set-mcp-servers/fake-api.mjs) records the request the
// CLI would have sent to the model: system prompt and tool definitions
// included. No model is called. Run it only through run.sh (env -i, strace
// loopback guard).
//
// Usage: node probe.mjs <profile|default> <out.json>
// Needs the compiled harness (dist/) from run.sh's setup step.

import { writeFileSync } from 'node:fs';
import { pathToFileURL } from 'node:url';
import { join } from 'node:path';

const [, , profile, outFile] = process.argv;
if (!profile || !outFile) {
  process.stderr.write('usage: node probe.mjs <profile|default> <out.json>\n');
  process.exit(2);
}
const base = process.env.ANTHROPIC_BASE_URL ?? '';
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base)) {
  process.stderr.write('probe: ANTHROPIC_BASE_URL must be a loopback fake API\n');
  process.exit(2);
}
if (process.env.CLAUDE_CODE_OAUTH_TOKEN || process.env.ANTHROPIC_AUTH_TOKEN || process.env.ANTHROPIC_API_KEY !== 'sk-ant-fake-probe-key') {
  process.stderr.write('probe: refusing to run with anything but the fake key\n');
  process.exit(2);
}

const dist = (f) => import(pathToFileURL(join(process.env.HARNESS_DIST, f)).href);
const { readEnv } = await dist('env.js');
const { Runner } = await dist('runner.js');
const { Mapper } = await dist('mapper.js');
const { DispatchBroker } = await dist('dispatch.js');
const { runnerOptions } = await dist('wiring.js');

// What the server puts in a child's env that matters here; the model is the
// local one a coder child runs on, behind the non-Anthropic provider path
// (no tool search).
const env = {
  HUDDLE_HUB_ADDR: '127.0.0.1:1',
  HUDDLE_HUB_TOKEN: 'probe-hub-token-0123456789',
  HUDDLE_LAUNCH_ID: 'probe',
  HUDDLE_MODEL: 'qwen38-27b-general',
  HUDDLE_PROVIDER: 'llama-swap',
  HUDDLE_ASK_PERMISSION: '1',
  HUDDLE_WORKTREE_ID: 'probe-child',
  ...(profile === 'default' ? {} : { HUDDLE_PROFILE: profile }),
};
const config = readEnv(env);
const events = [];
const mapper = new Mapper({ model: config.model, provider: config.provider, now: () => new Date(), newTurnId: (() => { let n = 0; return () => `t${++n}`; })() });
const runner = new Runner(
  mapper,
  runnerOptions(config, { env: { ...process.env }, onError: (e) => process.stderr.write(`probe: runner error ${String(e)}\n`), dispatch: new DispatchBroker(() => true) }),
  (ev) => events.push(ev.kind?.case),
);
runner.start();
runner.prompt('p1', 'Say hello.');
// The fake API answers at once; give the CLI time to start and send.
await new Promise((r) => setTimeout(r, 12000));
await runner.stop();
writeFileSync(outFile, JSON.stringify({ profile, allowedTools: runner.allowedTools(), events }, null, 2));
process.stdout.write(`profile=${profile} events=${events.length}\n`);
process.exit(0);
