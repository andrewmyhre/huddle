// IMM-2772: runs the real bundled Claude CLI against a loopback fake API, so
// it is skipped unless HUDDLE_PROBE_SETMCP=1. CI never sets it. Read
// README.md first; run.sh holds the guards (env -i, fake key, strace
// loopback watcher) and the test only drives it.
import { execFileSync } from 'node:child_process';
import { mkdtempSync, readFileSync, readdirSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { describe, expect, it } from 'vitest';

const here = dirname(fileURLToPath(import.meta.url));

describe.skipIf(process.env.HUDDLE_PROBE_SETMCP !== '1')('setMcpServers on a live query (IMM-2772)', () => {
  it('swaps in-process servers mid-session', { timeout: 300_000 }, () => {
    // Outside the repo, as run.sh requires.
    const scratch = mkdtempSync(join(tmpdir(), 'imm-2772-'));
    const run = (c: string) => execFileSync(join(here, 'run.sh'), [scratch, c], { encoding: 'utf8' });
    run('setup');
    run('swap');
    const dir = join(scratch, 'runs', readdirSync(join(scratch, 'runs')).find((d) => d.startsWith('swap-'))!);
    const rec = JSON.parse(readFileSync(join(dir, 'record.json'), 'utf8'));
    const reqs = readFileSync(join(dir, 'requests.jsonl'), 'utf8')
      .split('\n')
      .filter(Boolean)
      .map((l) => JSON.parse(l));
    const tools = (kind: string) => reqs.find((r) => r.kind === kind).body.tools.map((t: { name: string }) => t.name);

    expect(rec.setMcpServers).toEqual({ added: ['beta'], removed: ['alpha'], errors: {} });
    expect(rec.handlerCalls.map((c: { server: string }) => c.server)).toEqual(['alpha', 'beta']);
    expect(tools('main_turn_T1')).toEqual(['mcp__alpha__ping']);
    expect(tools('main_turn_T2')).toEqual(['mcp__beta__pong']);
    // The removed server's tool is gone and a call to it never reaches a handler.
    expect(tools('main_turn_T3')).not.toContain('mcp__alpha__ping');
    expect(JSON.stringify(reqs.at(-1).body.messages.at(-1))).toContain('No such tool available: mcp__alpha__ping');
    expect(JSON.stringify(reqs.at(-1).body.messages.at(-1))).toContain('"is_error":true');
    // alpha's allow rule did not cover beta: only beta reached canUseTool.
    expect(rec.permissionAsks.map((a: { toolName: string }) => a.toolName)).toEqual(['mcp__beta__pong']);
  });
});
