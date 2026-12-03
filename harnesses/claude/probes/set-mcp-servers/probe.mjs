// The IMM-2772 probe driver: does Query.setMcpServers work mid-session with
// in-process (type: 'sdk') servers? Uses the Agent SDK's real query() and so
// the real bundled CLI, against the fake API fake-api.mjs serves. Run it only
// through run.sh (env -i, strace loopback guard). Needs zod and the SDK from
// the harness's node_modules.
//
// Usage: node probe.mjs <out.json>

import { writeFileSync } from 'node:fs';

const [, , outFile] = process.argv;
if (!outFile) {
  process.stderr.write('usage: node probe.mjs <out.json>\n');
  process.exit(2);
}
const base = process.env.ANTHROPIC_BASE_URL ?? '';
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base)) {
  process.stderr.write(`probe: ANTHROPIC_BASE_URL must be http://127.0.0.1:<port>, got ${JSON.stringify(base)}\n`);
  process.exit(2);
}
if (process.env.CLAUDE_CODE_OAUTH_TOKEN || process.env.ANTHROPIC_AUTH_TOKEN || process.env.ANTHROPIC_API_KEY !== 'sk-ant-fake-probe-key') {
  process.stderr.write('probe: refusing to run with anything but the fake key\n');
  process.exit(2);
}

const { query, createSdkMcpServer, tool } = await import('@anthropic-ai/claude-agent-sdk');
const { z } = await import('zod');

const record = { handlerCalls: [], permissionAsks: [], phases: [], errors: [] };
const server = (name, toolName) =>
  createSdkMcpServer({
    name,
    version: '1.0.0',
    tools: [
      tool(toolName, `probe tool ${toolName}`, { n: z.number() }, async (args) => {
        record.handlerCalls.push({ server: name, tool: toolName, args });
        return { content: [{ type: 'text', text: `${name}:${toolName} ran` }] };
      }),
    ],
  });
const alpha = server('alpha', 'ping');
const beta = server('beta', 'pong');

// Streaming input: one user message per phase, released by the driver.
const waiters = [];
const queue = [];
const push = (text) => {
  const m = { type: 'user', message: { role: 'user', content: text }, parent_tool_use_id: null };
  const w = waiters.shift();
  if (w) w(m);
  else queue.push(m);
};
async function* prompts() {
  for (;;) yield queue.length ? queue.shift() : await new Promise((r) => waiters.push(r));
}

const q = query({
  prompt: prompts(),
  options: {
    cwd: process.cwd(),
    model: 'claude-sonnet-4-5',
    env: { ...process.env },
    mcpServers: { alpha },
    // Only alpha's tool is allow-listed: whether beta's needs a prompt shows
    // in permissionAsks.
    allowedTools: ['mcp__alpha__ping'],
    permissionMode: 'default',
    tools: [],
    canUseTool: async (toolName, input) => {
      record.permissionAsks.push({ toolName, input });
      return { behavior: 'allow', updatedInput: input };
    },
  },
});

const results = [];
let resolveResult;
(async () => {
  try {
    for await (const m of q) {
      if (m.type === 'result') {
        results.push({ subtype: m.subtype, is_error: m.is_error, result: m.result, denials: m.permission_denials });
        resolveResult?.();
      }
      if (m.type === 'system' && m.subtype === 'init') record.initMcp = { tools: m.tools, mcp_servers: m.mcp_servers };
    }
  } catch (e) {
    record.errors.push(String(e));
    resolveResult?.();
  }
})();

const runPhase = async (name, text) => {
  const done = new Promise((r) => (resolveResult = r));
  push(text);
  await Promise.race([done, new Promise((r) => setTimeout(r, 60_000))]);
  record.phases.push({ name, handlerCallsSoFar: record.handlerCalls.length, resultsSoFar: results.length });
};

try {
  await runPhase('T1 (alpha only)', 'PROBE-T1 call alpha ping');
  record.statusBefore = await q.mcpServerStatus();
  record.setMcpServers = await q.setMcpServers({ beta });
  record.statusAfter = await q.mcpServerStatus();
  await runPhase('T2 (after swap: call beta)', 'PROBE-T2 call beta pong');
  await runPhase('T3 (after swap: call removed alpha)', 'PROBE-T3 call alpha ping');
} catch (e) {
  record.errors.push(String(e));
}
record.results = results;
try {
  q.close();
} catch {}
writeFileSync(outFile, JSON.stringify(record, null, 2));
process.stdout.write(JSON.stringify(record, null, 2) + '\n');
process.exit(0);
