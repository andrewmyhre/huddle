import http2 from 'node:http2';
import { mkdtempSync, readFileSync, existsSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { afterEach, describe, expect, it } from 'vitest';
import { create } from '@bufbuild/protobuf';
import { connectNodeAdapter, createGrpcTransport, Http2SessionManager } from '@connectrpc/connect-node';
import { AttachedSchema, HarnessHub, LoginCodeSchema, ToHarnessSchema, type FromHarness, type ToHarness } from './gen/huddle/harness/v1/harness_pb.js';
import { cliEnv, parseAuthorizeUrl, startLogin, validCode, type LoginOutcome } from './login.js';
import { runLoginMode } from './loginMain.js';

const testdata = fileURLToPath(new URL('./testdata/login/', import.meta.url));
const FAKE = join(testdata, 'fake-claude.mjs');
const GOOD = 'AbC123-good_code.x~#St4te-xyz';
const captured = readFileSync(join(testdata, 'auth-login-claudeai.out'), 'utf8');
const capturedFailed = readFileSync(join(testdata, 'auth-login-failed.out'), 'utf8');

function recordFile(): string {
  return join(mkdtempSync(join(tmpdir(), 'login-test-')), 'record.jsonl');
}

function records(path: string): Array<{ args: string[]; env: string[]; stdin?: string[] }> {
  if (!existsSync(path)) return [];
  return readFileSync(path, 'utf8').trim().split('\n').map((l) => JSON.parse(l));
}

function baseEnv(extra: Record<string, string> = {}): NodeJS.ProcessEnv {
  return {
    PATH: process.env.PATH,
    HOME: '/login/home',
    CLAUDE_CONFIG_DIR: '/login/config',
    CLAUDE_SECURESTORAGE_CONFIG_DIR: '/huddle/auth/claude',
    BROWSER: '/bin/false',
    HUDDLE_HUB_TOKEN: 'hub-SECRET',
    ANTHROPIC_API_KEY: 'sk-SECRET',
    ANTHROPIC_BASE_URL: 'http://proxy',
    CLAUDE_CODE_OAUTH_TOKEN: 'oat-SECRET',
    FAKE_GOOD_CODE: GOOD,
    ...extra,
  };
}

async function until(cond: () => boolean, ms = 5000): Promise<void> {
  const end = Date.now() + ms;
  while (!cond()) {
    if (Date.now() > end) throw new Error('timed out waiting');
    await new Promise((r) => setTimeout(r, 10));
  }
}

describe('parseAuthorizeUrl, against the real CLI output', () => {
  it('finds the authorize URL in the captured auth login output', () => {
    const url = parseAuthorizeUrl(captured);
    expect(url).toBeDefined();
    const line = captured.split('\n').find((l) => l.startsWith("If the browser didn't open, visit: "))!;
    expect(url).toBe(line.slice("If the browser didn't open, visit: ".length));
    const u = new URL(url!);
    expect(u.hostname).toBe('claude.com');
    expect(u.pathname).toBe('/cai/oauth/authorize');
    expect(u.searchParams.get('redirect_uri')).toBe('https://platform.claude.com/oauth/code/callback');
    expect(u.searchParams.get('state')).toBeTruthy();
    expect(u.searchParams.get('code_challenge_method')).toBe('S256');
    // The same shape precedes the failure capture.
    expect(new URL(parseAuthorizeUrl(capturedFailed)!).pathname).toBe('/cai/oauth/authorize');
  });

  it('takes no URL before its line ends, none off a Claude host, and none without a state', () => {
    const url = parseAuthorizeUrl(captured)!;
    expect(parseAuthorizeUrl(captured.slice(0, captured.indexOf(url) + url.length))).toBeUndefined();
    expect(parseAuthorizeUrl(captured.replace('https://claude.com/', 'https://claude.com.evil.example/'))).toBeUndefined();
    expect(parseAuthorizeUrl(captured.replace('https://claude.com/', 'https://evilclaude.com/'))).toBeUndefined();
    expect(parseAuthorizeUrl(captured.replace(/&state=[^&\s]*/, ''))).toBeUndefined();
    expect(parseAuthorizeUrl(captured.replace('/oauth/authorize', '/oauth/other'))).toBeUndefined();
    expect(parseAuthorizeUrl(`visit: https://platform.claude.com/oauth/authorize?state=s\n`)).toBe('https://platform.claude.com/oauth/authorize?state=s');
  });

  it('accepts only a code#state shape', () => {
    expect(validCode(GOOD)).toBe(true);
    expect(validCode('nohash')).toBe(false);
    expect(validCode('a#b\nc')).toBe(false);
    expect(validCode('a b#c')).toBe(false);
    expect(validCode('#b')).toBe(false);
    expect(validCode(`${'a'.repeat(2049)}#b`)).toBe(false);
  });
});

describe('the relay with a fake CLI', () => {
  it('relays the URL, writes the code to stdin, and reports the account from auth status', async () => {
    const rec = recordFile();
    const urls: string[] = [];
    const logs: string[] = [];
    const relay = startLogin({ cliPath: FAKE, action: 'login', env: baseEnv({ FAKE_RECORD: rec }), onUrl: (u) => urls.push(u), log: (l) => logs.push(l) });
    expect(relay.submitCode(GOOD)).toBe(false); // no URL yet
    await until(() => urls.length === 1);
    expect(urls[0]).toBe(parseAuthorizeUrl(captured));
    expect(relay.submitCode('not a code')).toBe(false);
    expect(relay.submitCode(GOOD)).toBe(true);
    expect(relay.submitCode(GOOD)).toBe(false); // once only
    const out = await relay.done;
    expect(out).toEqual({ success: true, error: '', accountEmail: 'owner@example.com', organizationName: 'Owner Org' });
    const rs = records(rec);
    const login = rs.filter((r) => r.args.join(' ') === 'auth login --claudeai');
    expect(login.at(-1)!.stdin).toEqual([GOOD]);
    expect(rs.some((r) => r.args.join(' ') === 'auth status --json')).toBe(true);
    for (const r of rs) {
      expect(r.env).toContain('CLAUDE_SECURESTORAGE_CONFIG_DIR');
      expect(r.env).toContain('CLAUDE_CONFIG_DIR');
      expect(r.env).not.toContain('HUDDLE_HUB_TOKEN');
      expect(r.env).not.toContain('CLAUDE_CODE_OAUTH_TOKEN');
      expect(r.env.filter((k) => k.startsWith('ANTHROPIC_'))).toEqual([]);
    }
    expect(urls).toHaveLength(1);
  });

  it('reports the CLI failure line for a wrong code, with the code scrubbed and in no log line', async () => {
    const urls: string[] = [];
    const logs: string[] = [];
    const bad = 'WRONGc0de-1234#WRONGstate-5678';
    const relay = startLogin({ cliPath: FAKE, action: 'login', env: baseEnv({ FAKE_ECHO_CODE: '1' }), onUrl: (u) => urls.push(u), log: (l) => logs.push(l) });
    await until(() => urls.length === 1);
    expect(relay.submitCode(bad)).toBe(true);
    const out = await relay.done;
    expect(out.success).toBe(false);
    expect(out.error).toMatch(/^Login failed: Invalid code \[redacted\]$/);
    // Positive control: the failure is logged, so the logs are being captured.
    expect(logs.some((l) => l.startsWith('login: Login failed:'))).toBe(true);
    for (const text of [out.error, ...logs]) {
      for (const part of [bad, 'WRONGc0de-1234', 'WRONGstate-5678']) expect(text).not.toContain(part);
    }
  });

  it('times out: the CLI is killed and the outcome says so', async () => {
    const urls: string[] = [];
    // The cap must outlast the fake CLI's start, or under load it fires
    // before the URL is printed and the URL assertion races it.
    const relay = startLogin({ cliPath: FAKE, action: 'login', env: baseEnv(), onUrl: (u) => urls.push(u), log: () => undefined, timeoutMs: 2_500 });
    await until(() => urls.length === 1);
    const out: LoginOutcome = await relay.done;
    expect(out).toEqual({ success: false, error: 'the sign-in timed out', accountEmail: '', organizationName: '' });
    expect(urls).toHaveLength(1);
    expect(relay.submitCode(GOOD)).toBe(false);
  });

  it('cancels: the outcome carries the reason and a later code is refused', async () => {
    const urls: string[] = [];
    const relay = startLogin({ cliPath: FAKE, action: 'login', env: baseEnv(), onUrl: (u) => urls.push(u), log: () => undefined });
    await until(() => urls.length === 1);
    relay.cancel('the sign-in was cancelled');
    expect(await relay.done).toEqual({ success: false, error: 'the sign-in was cancelled', accountEmail: '', organizationName: '' });
    expect(relay.submitCode(GOOD)).toBe(false);
  });

  it('sends no URL the CLI did not print', async () => {
    const urls: string[] = [];
    const relay = startLogin({ cliPath: FAKE, action: 'login', env: baseEnv({ FAKE_NO_URL: '1' }), onUrl: (u) => urls.push(u), log: () => undefined, timeoutMs: 300 });
    expect((await relay.done).error).toBe('the sign-in timed out');
    expect(urls).toEqual([]);
  });

  it('signs out with auth logout, and reports a failed one', async () => {
    const rec = recordFile();
    const ok = startLogin({ cliPath: FAKE, action: 'logout', env: baseEnv({ FAKE_RECORD: rec }), onUrl: () => undefined, log: () => undefined });
    expect(await ok.done).toEqual({ success: true, error: '', accountEmail: '', organizationName: '' });
    expect(records(rec).map((r) => r.args.join(' '))).toEqual(['auth logout']);
    const bad = startLogin({ cliPath: FAKE, action: 'logout', env: baseEnv({ FAKE_LOGOUT_EXIT: '3' }), onUrl: () => undefined, log: () => undefined });
    expect(await bad.done).toMatchObject({ success: false, error: 'sign-out failed (exit 3)' });
  });

  it('reports a CLI that cannot start', async () => {
    const relay = startLogin({ cliPath: join(testdata, 'no-such-cli'), action: 'login', env: baseEnv(), onUrl: () => undefined, log: () => undefined });
    expect(await relay.done).toMatchObject({ success: false, error: 'the Claude CLI could not start' });
  });

  it('cliEnv drops the hub token and every other way to authenticate', () => {
    expect(cliEnv(baseEnv())).toEqual({
      PATH: process.env.PATH,
      HOME: '/login/home',
      CLAUDE_CONFIG_DIR: '/login/config',
      CLAUDE_SECURESTORAGE_CONFIG_DIR: '/huddle/auth/claude',
      BROWSER: '/bin/false',
      FAKE_GOOD_CODE: GOOD,
    });
  });
});

// The whole harness side end to end: a fake hub (the Go hub's wire), the
// HubClient, the relay and the fake CLI.
describe('login mode over the hub stream', () => {
  let server: http2.Http2Server | undefined;
  let mgr: Http2SessionManager | undefined;
  afterEach(async () => {
    mgr?.abort();
    const s = server;
    server = undefined;
    if (s) await new Promise<void>((r) => s.close(() => r()));
  });

  async function hubWith(code: string): Promise<{ addr: string; seen: FromHarness[] }> {
    const seen: FromHarness[] = [];
    const s = http2.createServer(
      connectNodeAdapter({
        routes: (router) =>
          router.service(HarnessHub, {
            async *attach(reqs) {
              let acked = false;
              for await (const m of reqs) {
                seen.push(m);
                if (!acked) {
                  acked = true;
                  yield create(ToHarnessSchema, { msg: { case: 'attached', value: create(AttachedSchema, {}) } }) as ToHarness;
                }
                if (m.msg.case === 'loginUrl') {
                  yield create(ToHarnessSchema, { msg: { case: 'loginCode', value: create(LoginCodeSchema, { code }) } });
                }
              }
            },
          }),
      }),
    );
    server = s;
    const addr = await new Promise<string>((resolve) => s.listen(0, '127.0.0.1', () => resolve(`127.0.0.1:${(s.address() as { port: number }).port}`)));
    return { addr, seen };
  }

  async function run(code: string): Promise<{ exit: number; seen: FromHarness[]; logs: string[] }> {
    const { addr, seen } = await hubWith(code);
    mgr = new Http2SessionManager(`http://${addr}`);
    const logs: string[] = [];
    const exit = await runLoginMode({
      cliPath: FAKE,
      env: baseEnv({ HUDDLE_HUB_ADDR: addr, HUDDLE_LAUNCH_ID: 'l1', HUDDLE_LOGIN_ACTION: 'login' }),
      log: (l) => logs.push(l),
      transport: createGrpcTransport({ baseUrl: `http://${addr}`, sessionManager: mgr }),
      giveUpMs: 2000,
    });
    return { exit, seen, logs };
  }

  it('sends Hello, the URL, then a successful LoginResult, and exits 0', async () => {
    const { exit, seen } = await run(GOOD);
    expect(exit).toBe(0);
    const kinds = seen.map((m) => m.msg.case).filter((k) => k !== 'heartbeat');
    expect(kinds).toEqual(['hello', 'loginUrl', 'loginResult']);
    const url = seen.find((m) => m.msg.case === 'loginUrl')!;
    expect(url.msg.case === 'loginUrl' && url.msg.value.url).toBe(parseAuthorizeUrl(captured));
    const res = seen.find((m) => m.msg.case === 'loginResult')!;
    expect(res.msg.case === 'loginResult' && res.msg.value).toMatchObject({ success: true, accountEmail: 'owner@example.com', organizationName: 'Owner Org' });
  });

  it('reports a failed sign-in and exits 1', async () => {
    // A short half such as "code" is not scrubbed from the CLI's own words.
    const { exit, seen } = await run('bad#code');
    expect(exit).toBe(1);
    const res = seen.find((m) => m.msg.case === 'loginResult')!;
    expect(res.msg.case === 'loginResult' && res.msg.value).toMatchObject({ success: false, error: 'Login failed: Request failed with status code 400' });
  });
});
