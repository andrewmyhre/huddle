// The drift guard for CLAUDE_SECURESTORAGE_CONFIG_DIR (IMM-2961, spike
// IMM-2962). The variable is undocumented: the login relay and every session
// on a subscription rely on the CLI reading its credential from the directory
// it names, not from CLAUDE_CONFIG_DIR. This runs the SDK's own pinned CLI
// binary and fails if that stops being true, so an SDK bump that drops the
// variable fails here rather than in production.
//
// Safety: the CLI runs with an env built from nothing (no inherited variable
// at all, as `env -i`), a throwaway HOME and config directories, and a dead
// proxy and base URL (127.0.0.1:9). The store holds a FAKE credential that
// no server would accept, and nothing signs in. It is skipped where the
// pinned binary is not installed (a non-linux machine).

import { chmodSync, existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { spawnSync } from 'node:child_process';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterAll, describe, expect, it } from 'vitest';
import { bundledCli } from './loginMain.js';

function cli(): string | undefined {
  try {
    return bundledCli();
  } catch {
    return undefined;
  }
}

const bin = cli();
const root = mkdtempSync(join(tmpdir(), 'cli-drift-'));
afterAll(() => rmSync(root, { recursive: true, force: true }));

const FAKE = {
  claudeAiOauth: {
    accessToken: 'sk-ant-oat01-FAKE-drift-test',
    refreshToken: 'sk-ant-ort01-FAKE-drift-test',
    expiresAt: 4102444800000,
    scopes: ['user:inference', 'user:profile'],
    subscriptionType: 'pro',
  },
};

function dirs(name: string): { home: string; cfg: string; store: string } {
  const d = { home: join(root, name, 'home'), cfg: join(root, name, 'cfg'), store: join(root, name, 'store') };
  for (const p of Object.values(d)) mkdirSync(p, { recursive: true });
  return d;
}

function seed(store: string): string {
  const f = join(store, '.credentials.json');
  writeFileSync(f, JSON.stringify(FAKE));
  chmodSync(f, 0o600);
  return f;
}

function run(args: string[], d: { home: string; cfg: string; store?: string }): { status: number | null; stdout: string } {
  const env: Record<string, string> = {
    PATH: '/usr/bin:/bin',
    HOME: d.home,
    CLAUDE_CONFIG_DIR: d.cfg,
    BROWSER: '/bin/false',
    ANTHROPIC_BASE_URL: 'http://127.0.0.1:9',
    HTTPS_PROXY: 'http://127.0.0.1:9',
    HTTP_PROXY: 'http://127.0.0.1:9',
    https_proxy: 'http://127.0.0.1:9',
    http_proxy: 'http://127.0.0.1:9',
  };
  if (d.store !== undefined) env.CLAUDE_SECURESTORAGE_CONFIG_DIR = d.store;
  const r = spawnSync(bin!, args, { env, encoding: 'utf8', timeout: 60_000, stdio: ['ignore', 'pipe', 'pipe'] });
  return { status: r.status, stdout: r.stdout };
}

function status(d: { home: string; cfg: string; store?: string }): { loggedIn?: boolean; authMethod?: string } {
  return JSON.parse(run(['auth', 'status', '--json'], d).stdout) as { loggedIn?: boolean; authMethod?: string };
}

describe.skipIf(!bin)('CLAUDE_SECURESTORAGE_CONFIG_DIR drift guard (the pinned CLI)', () => {
  it('auth status sees the store the variable names, and only that store', () => {
    const d = dirs('status');
    seed(d.store);
    // The variable selects the seeded store.
    expect(status(d)).toMatchObject({ loggedIn: true, authMethod: 'claude.ai' });
    // Control: the same config dir without the variable sees nothing, so the
    // login above came from the store and not from CLAUDE_CONFIG_DIR.
    expect(status({ home: d.home, cfg: d.cfg })).toMatchObject({ loggedIn: false });
    // And the variable pointing at an empty store sees nothing either.
    const empty = dirs('empty');
    expect(status(empty)).toMatchObject({ loggedIn: false });
    expect(existsSync(join(d.cfg, '.credentials.json'))).toBe(false);
  }, 120_000);

  it('auth logout removes the credential from the store the variable names', () => {
    const d = dirs('logout');
    const f = seed(d.store);
    const r = run(['auth', 'logout'], d);
    expect(r.status).toBe(0);
    expect(existsSync(f)).toBe(false);
    expect(status(d)).toMatchObject({ loggedIn: false });
  }, 120_000);
});
