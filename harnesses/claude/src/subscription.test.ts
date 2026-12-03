import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import {
  isSubscriptionLaunch,
  scrubAccountMetadata,
  sdkEnv,
  startAccountScrub,
  subscriptionDenyRules,
  subscriptionWithheld,
} from './subscription.js';

const STORE = '/huddle/auth/claude';
// What a launch carrying every variable that could take precedence over a login looks like.
const loaded = {
  PATH: '/usr/bin',
  HOME: '/home',
  CLAUDE_CONFIG_DIR: '/sessions',
  HUDDLE_HUB_TOKEN: 'hub-secret',
  ANTHROPIC_API_KEY: 'sk-ant',
  ANTHROPIC_BASE_URL: 'https://elsewhere.invalid',
  ANTHROPIC_AUTH_TOKEN: 'tok',
  CLAUDE_CODE_OAUTH_TOKEN: 'oauth',
  CLAUDE_CODE_USE_BEDROCK: '1',
};

describe('sdkEnv', () => {
  it('passes the credential store through and withholds the key and tokens of a subscription launch', () => {
    const out = sdkEnv({ ...loaded, HUDDLE_PROVIDER: 'subscription', CLAUDE_SECURESTORAGE_CONFIG_DIR: STORE });
    expect(out['CLAUDE_SECURESTORAGE_CONFIG_DIR']).toBe(STORE);
    expect(out['PATH']).toBe('/usr/bin');
    expect(out['CLAUDE_CONFIG_DIR']).toBe('/sessions');
    for (const name of [
      'ANTHROPIC_API_KEY',
      'ANTHROPIC_BASE_URL',
      'ANTHROPIC_AUTH_TOKEN',
      'CLAUDE_CODE_OAUTH_TOKEN',
      'CLAUDE_CODE_USE_BEDROCK',
      'HUDDLE_HUB_TOKEN',
    ]) {
      expect(out, name).not.toHaveProperty(name);
    }
  });

  it('refuses a subscription launch that has no credential store', () => {
    expect(() => sdkEnv({ ...loaded, HUDDLE_PROVIDER: 'subscription' })).toThrow(/CLAUDE_SECURESTORAGE_CONFIG_DIR/);
  });

  it('keeps an API key for a provider launch, as it always did, and still withholds the hub and OAuth tokens', () => {
    const out = sdkEnv({ ...loaded, HUDDLE_PROVIDER: 'anthropic' });
    expect(out['ANTHROPIC_API_KEY']).toBe('sk-ant');
    expect(out['ANTHROPIC_BASE_URL']).toBe('https://elsewhere.invalid');
    expect(out).not.toHaveProperty('HUDDLE_HUB_TOKEN');
    expect(out).not.toHaveProperty('CLAUDE_CODE_OAUTH_TOKEN');
  });

  it('does not change the env it is given', () => {
    const env = { ...loaded, HUDDLE_PROVIDER: 'subscription', CLAUDE_SECURESTORAGE_CONFIG_DIR: STORE };
    sdkEnv(env);
    expect(env.ANTHROPIC_API_KEY).toBe('sk-ant');
  });
});

describe('subscriptionWithheld', () => {
  // The same fixture harness/runtime's Go test reads (SubscriptionEnvWithheld),
  // so the two lists cannot drift apart.
  const fx = JSON.parse(
    readFileSync(join(import.meta.dirname, '../../../harness/runtime/testdata/subscription-env.json'), 'utf8'),
  ) as { withheld: string[]; allowed: string[] };

  it('withholds every name the fixture lists and none it allows', () => {
    expect(fx.withheld.length).toBeGreaterThan(10);
    for (const n of fx.withheld) expect(subscriptionWithheld(n), n).toBe(true);
    for (const n of fx.allowed) expect(subscriptionWithheld(n), n).toBe(false);
  });

  it('recognises a subscription launch', () => {
    expect(isSubscriptionLaunch({ HUDDLE_PROVIDER: 'subscription' })).toBe(true);
    expect(isSubscriptionLaunch({ HUDDLE_PROVIDER: 'anthropic' })).toBe(false);
    expect(isSubscriptionLaunch({})).toBe(false);
  });
});

describe('subscriptionDenyRules', () => {
  it('denies the three file tools the store and what is under it, for a subscription only', () => {
    const r = subscriptionDenyRules({ HUDDLE_PROVIDER: 'subscription', CLAUDE_SECURESTORAGE_CONFIG_DIR: '/huddle/auth/claude' });
    expect(r).toEqual([
      'Read(//huddle/auth/claude)', 'Read(//huddle/auth/claude/**)',
      'Grep(//huddle/auth/claude)', 'Grep(//huddle/auth/claude/**)',
      'Glob(//huddle/auth/claude)', 'Glob(//huddle/auth/claude/**)',
    ]);
    expect(subscriptionDenyRules({ HUDDLE_PROVIDER: 'anthropic', CLAUDE_SECURESTORAGE_CONFIG_DIR: '/x' })).toEqual([]);
    expect(subscriptionDenyRules({ HUDDLE_PROVIDER: 'subscription' })).toEqual([]);
  });
});

describe('scrubAccountMetadata', () => {
  let dir: string;
  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'scrub-'));
  });
  afterEach(() => rmSync(dir, { recursive: true, force: true }));
  const file = () => join(dir, '.claude.json');

  it('removes oauthAccount and keeps every other key and the file mode', () => {
    writeFileSync(file(), JSON.stringify({ numStartups: 3, projects: { '/w': { x: 1 } }, oauthAccount: { emailAddress: 'a@b.c', organizationName: 'Org' } }), { mode: 0o640 });
    chmodSync(file(), 0o640);
    expect(scrubAccountMetadata(dir)).toBe(true);
    const text = readFileSync(file(), 'utf8');
    expect(text).not.toContain('a@b.c');
    expect(text).not.toContain('oauthAccount');
    expect(JSON.parse(text)).toEqual({ numStartups: 3, projects: { '/w': { x: 1 } } });
    expect(statSync(file()).mode & 0o777).toBe(0o640);
    expect(readdirSync(dir)).toEqual(['.claude.json']);
  });

  it('leaves a file with no account, a missing file and an unreadable one alone', () => {
    expect(scrubAccountMetadata(dir)).toBe(false);
    expect(readdirSync(dir)).toEqual([]);
    writeFileSync(file(), '{"numStartups":1}');
    expect(scrubAccountMetadata(dir)).toBe(false);
    expect(readFileSync(file(), 'utf8')).toBe('{"numStartups":1}');
    writeFileSync(file(), 'not json {');
    expect(scrubAccountMetadata(dir)).toBe(false);
    expect(readFileSync(file(), 'utf8')).toBe('not json {');
    writeFileSync(file(), '[1]');
    expect(scrubAccountMetadata(dir)).toBe(false);
  });

  it('holds the CLI lock while it writes and releases it after', () => {
    writeFileSync(file(), JSON.stringify({ oauthAccount: { emailAddress: 'a@b.c' }, k: 1 }));
    expect(scrubAccountMetadata(dir)).toBe(true);
    expect(existsSync(`${file()}.lock`)).toBe(false);
  });

  it('does not write while the CLI holds its lock, and leaves that lock alone', () => {
    const body = JSON.stringify({ oauthAccount: { emailAddress: 'a@b.c' }, k: 1 });
    writeFileSync(file(), body);
    mkdirSync(`${file()}.lock`);
    expect(scrubAccountMetadata(dir)).toBe(false);
    expect(readFileSync(file(), 'utf8')).toBe(body);
    expect(existsSync(`${file()}.lock`)).toBe(true);
  });

  it('gives up rather than replace a write that landed after it read the file', () => {
    writeFileSync(file(), JSON.stringify({ oauthAccount: { emailAddress: 'a@b.c' }, k: 1 }));
    const changed = JSON.stringify({ oauthAccount: { emailAddress: 'a@b.c' }, k: 2 });
    const ok = scrubAccountMetadata(dir, undefined, () => writeFileSync(file(), changed));
    expect(ok).toBe(false);
    expect(readFileSync(file(), 'utf8')).toBe(changed);
    expect(readdirSync(dir).sort()).toEqual(['.claude.json']);
    // The next pass sees the new file and scrubs it.
    expect(scrubAccountMetadata(dir)).toBe(true);
    expect(JSON.parse(readFileSync(file(), 'utf8'))).toEqual({ k: 2 });
  });

  it('does not throw for a directory it cannot write to, and leaves the file alone', () => {
    const body = JSON.stringify({ oauthAccount: { emailAddress: 'a@b.c' } });
    writeFileSync(file(), body);
    chmodSync(dir, 0o500);
    try {
      expect(() => scrubAccountMetadata(dir)).not.toThrow();
      // (root ignores directory modes, so the file may then have been scrubbed.)
      const now = readFileSync(file(), 'utf8');
      expect([body, '{}']).toContain(now.replace(/\s/g, ''));
    } finally {
      chmodSync(dir, 0o700);
    }
  });
});

describe('startAccountScrub', () => {
  let dir: string;
  beforeEach(() => {
    dir = mkdtempSync(join(tmpdir(), 'scrub-'));
  });
  afterEach(() => rmSync(dir, { recursive: true, force: true }));
  const body = JSON.stringify({ oauthAccount: { emailAddress: 'a@b.c' }, k: 1 });

  it('scrubs a subscription launch at start and at stop', () => {
    writeFileSync(join(dir, '.claude.json'), body);
    const stop = startAccountScrub({ HUDDLE_PROVIDER: 'subscription' }, dir, () => undefined);
    expect(readFileSync(join(dir, '.claude.json'), 'utf8')).not.toContain('oauthAccount');
    // The CLI writes it again while the session runs; the last scrub removes it.
    writeFileSync(join(dir, '.claude.json'), body);
    stop();
    expect(readFileSync(join(dir, '.claude.json'), 'utf8')).not.toContain('oauthAccount');
  });

  it('does nothing for a launch on a provider', () => {
    writeFileSync(join(dir, '.claude.json'), body);
    const stop = startAccountScrub({ HUDDLE_PROVIDER: 'anthropic' }, dir, () => undefined);
    stop();
    expect(readFileSync(join(dir, '.claude.json'), 'utf8')).toBe(body);
  });
});
