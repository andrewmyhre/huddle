import { describe, it, expect } from 'vitest';
import { projectSecretNames, readEnv, secretValues, type Env } from './env.js';
import { ALLOWED_TOOLS } from './runner.js';

// A valid env with all three required variables and a real-looking token.
const base: Env = {
  HUDDLE_HUB_ADDR: 'localhost:9090',
  HUDDLE_HUB_TOKEN: 'hub-token-0123456789',
  HUDDLE_LAUNCH_ID: 'launch-1',
};

describe('readEnv', () => {
  it('throws naming each missing required variable', () => {
    for (const name of ['HUDDLE_HUB_ADDR', 'HUDDLE_HUB_TOKEN', 'HUDDLE_LAUNCH_ID'] as const) {
      const env: Env = { ...base };
      delete env[name];
      expect(() => readEnv(env)).toThrow(name);
    }
  });

  it('reports the missing variable by name and never by value', () => {
    const env: Env = { ...base };
    delete env['HUDDLE_HUB_ADDR'];
    let message = '';
    try {
      readEnv(env);
    } catch (err) {
      message = String((err as Error).message);
    }
    expect(message).toContain('HUDDLE_HUB_ADDR');
    // The value of a *present* variable must not leak into the error either.
    expect(message).not.toContain('hub-token-0123456789');
    expect(message).not.toContain('localhost:9090');
  });

  it('applies defaults for the unset optional variables', () => {
    const config = readEnv({ ...base });
    expect(config.hubAddr).toBe('localhost:9090');
    expect(config.hubToken).toBe('hub-token-0123456789');
    expect(config.launchId).toBe('launch-1');
    expect(config.model).toBeUndefined();
    expect(config.provider).toBe('anthropic');
    expect(config.workdir).toBe(process.cwd());
    expect(config.claudeConfigDir).toBeUndefined();
    expect(config.sessionId).toBeUndefined();
  });

  it('reads the optional variables when they are set', () => {
    const config = readEnv({
      ...base,
      HUDDLE_MODEL: 'claude-sonnet-4-5',
      HUDDLE_PROVIDER: 'openai',
      HUDDLE_WORKDIR: '/tmp/wd',
      CLAUDE_CONFIG_DIR: '/tmp/claude',
      HUDDLE_SESSION_ID: '0b7f6a52-3c2e-4d8b-9a51-2f0e1d3c4b5a',
    });
    expect(config.sessionId).toBe('0b7f6a52-3c2e-4d8b-9a51-2f0e1d3c4b5a');
    expect(config.model).toBe('claude-sonnet-4-5');
    expect(config.provider).toBe('openai');
    expect(config.workdir).toBe('/tmp/wd');
    expect(config.claudeConfigDir).toBe('/tmp/claude');
  });

  it('defaults the allowed tools to ALLOWED_TOOLS when HUDDLE_HARNESS_ALLOWED_TOOLS is unset', () => {
    const config = readEnv({ ...base });
    expect(config.allowedTools).toEqual([...ALLOWED_TOOLS]);
    expect(config.ignoredTools).toEqual([]);
  });

  it('narrows the allowed tools from HUDDLE_HARNESS_ALLOWED_TOOLS and reports unknown names', () => {
    const config = readEnv({ ...base, HUDDLE_HARNESS_ALLOWED_TOOLS: 'mcp__huddle__dispatch_agent, Read,Bash,,Agent,WebSearch' });
    // In ALLOWED_TOOLS order, not the request's; Bash and WebSearch are not
    // added, they are reported.
    expect(config.allowedTools).toEqual(['Read', 'mcp__huddle__dispatch_agent']);
    // The SDK's own Agent tool is no longer a name a session may ask for.
    expect(config.ignoredTools).toEqual(['Bash', 'Agent', 'WebSearch']);
  });

  it('treats a set but empty HUDDLE_HARNESS_ALLOWED_TOOLS as no tools, not the default', () => {
    const config = readEnv({ ...base, HUDDLE_HARNESS_ALLOWED_TOOLS: '' });
    expect(config.allowedTools).toEqual([]);
  });

  it.each([
    [undefined, false],
    ['true', true],
    ['1', true],
    ['false', false],
    ['0', false],
    ['', false],
    ['yes', false],
  ])('reads HUDDLE_ASK_PERMISSION=%s as askPermission %s (IMM-2063)', (value, want) => {
    expect(readEnv({ ...base, HUDDLE_ASK_PERMISSION: value }).askPermission).toBe(want);
  });

  it.each([
    [undefined, false],
    ['true', true],
    ['1', true],
    ['false', false],
    ['', false],
    ['yes', false],
  ])('reads HUDDLE_UNATTENDED=%s as unattended %s (IMM-2217)', (value, want) => {
    expect(readEnv({ ...base, HUDDLE_UNATTENDED: value }).unattended).toBe(want);
  });

  it.each([
    [undefined, undefined],
    ['', undefined],
    ['Be brief.', 'Be brief.'],
  ])('reads HUDDLE_AGENT_INSTRUCTIONS=%j as agentInstructions %j (IMM-2566)', (value, want) => {
    expect(readEnv({ ...base, HUDDLE_AGENT_INSTRUCTIONS: value }).agentInstructions).toBe(want);
  });

  it.each([
    [undefined, undefined],
    ['', undefined],
    ['11111111-1111-4111-8111-111111111111', '11111111-1111-4111-8111-111111111111'],
  ])('reads HUDDLE_WORKTREE_ID=%j as worktreeId %j (IMM-2656)', (value, want) => {
    expect(readEnv({ ...base, HUDDLE_WORKTREE_ID: value }).worktreeId).toBe(want);
  });

  it('turns askPermission off for an unattended session (IMM-2217)', () => {
    expect(readEnv({ ...base, HUDDLE_UNATTENDED: '1', HUDDLE_ASK_PERMISSION: '1' })).toMatchObject({ unattended: true, askPermission: false });
    expect(readEnv({ ...base, HUDDLE_ASK_PERMISSION: '1' })).toMatchObject({ unattended: false, askPermission: true });
  });

  it.each([
    [undefined, 0],
    ['', 0],
    ['5000', 0],
    [' 0 ', 0],
    ['999', 0],
    ['9999', 0],
    ['10000', 10_000],
    ['12345', 12_345],
    ['2147483647', 2_147_483_647],
    ['2147483648', 2_147_483_647],
    ['99999999999999', 2_147_483_647],
    ['-1', 0],
    ['1.5', 0],
    ['soon', 0],
  ])('reads HUDDLE_STRUCTURED_SWAP_WAIT_MS=%s as swapWaitMs %s (IMM-2192)', (value, want) => {
    expect(readEnv({ ...base, HUDDLE_STRUCTURED_SWAP_WAIT_MS: value }).swapWaitMs).toBe(want);
  });

  it('treats an empty HUDDLE_SESSION_ID as unset', () => {
    expect(readEnv({ ...base, HUDDLE_SESSION_ID: '' }).sessionId).toBeUndefined();
  });

  it('treats an empty required variable as missing', () => {
    const env: Env = { ...base };
    env['HUDDLE_HUB_TOKEN'] = '';
    expect(() => readEnv(env)).toThrow('HUDDLE_HUB_TOKEN');
  });
});

describe('secretValues', () => {
  it('includes the hub token and long ANTHROPIC_* values, excludes short or unrelated ones', () => {
    const env: Env = {
      ...base,
      ANTHROPIC_API_KEY: 'sk-ant-api03-0123456789abcdef',
      ANTHROPIC_SHORT: 'abc',
      ANTHROPIC_EMPTY: '',
      OTHER_LONG: 'unrelated-but-long-enough',
    };
    const secrets = secretValues(env);
    expect(secrets).toContain('hub-token-0123456789');
    expect(secrets).toContain('sk-ant-api03-0123456789abcdef');
    expect(secrets).not.toContain('abc');
    expect(secrets).not.toContain('');
    expect(secrets).not.toContain('unrelated-but-long-enough');
  });

  it('includes every credential-named variable, not only ANTHROPIC_*', () => {
    const named: Env = {
      GITHUB_PAT: 'ghp_0123456789abcdef',
      GH_HOST_CRED: 'gh-cred-0123456789',
      AWS_REGION_X: 'aws-value-0123456789',
      DB_PASSWORD: 'p4ssw0rd-long-enough',
      STRIPE_API_KEY: 'sk_live_0123456789',
      SERVICE_TOKEN: 'svc-token-0123456789',
      app_secret: 'lowercase-secret-0123',
      NPM_KEY: 'short',
      PATH: '/usr/local/bin:/usr/bin:/bin',
      KEYBOARD: 'not-a-credential-name',
    };
    const secrets = secretValues({ ...base, ...named });
    for (const n of ['GITHUB_PAT', 'GH_HOST_CRED', 'AWS_REGION_X', 'DB_PASSWORD', 'STRIPE_API_KEY', 'SERVICE_TOKEN', 'app_secret']) {
      expect(secrets, n).toContain(named[n]);
    }
    expect(secrets).not.toContain('short');
    expect(secrets).not.toContain('/usr/local/bin:/usr/bin:/bin');
    expect(secrets).not.toContain('not-a-credential-name');
  });

  it('returns only the token when there are no ANTHROPIC_* variables', () => {
    expect(secretValues({ ...base })).toEqual(['hub-token-0123456789']);
  });

  it('returns an empty list when nothing secret is set', () => {
    expect(secretValues({})).toEqual([]);
  });

  // IMM-2461: a project secret is redacted whatever its name. TV_URL
  // matches no credential pattern, so only HUDDLE_SECRET_NAMES catches it.
  it('includes every value HUDDLE_SECRET_NAMES names, whatever the name', () => {
    const env: Env = {
      ...base,
      TV_URL: 'http://tv.media.svc:8989/k/7f3a9c41e2',
      LIDARR_HOST: 'lidarr.media.svc.cluster.local',
      MOVIES_PORT: '7878',
      UNLISTED_URL: 'http://not-a-project-secret.example',
      HUDDLE_SECRET_NAMES: 'TV_URL, LIDARR_HOST,MOVIES_PORT,,MISSING_NAME',
    };
    const secrets = secretValues(env);
    expect(secrets).toContain('http://tv.media.svc:8989/k/7f3a9c41e2');
    expect(secrets).toContain('lidarr.media.svc.cluster.local');
    // The length floor still applies: a 4-character value would mangle text.
    expect(secrets).not.toContain('7878');
    expect(secrets).not.toContain('http://not-a-project-secret.example');
    // The list itself is names, not a secret.
    expect(secrets).not.toContain(env['HUDDLE_SECRET_NAMES']);
    expect(secretValues({ ...base, TV_URL: 'http://tv.media.svc:8989/k/7f3a9c41e2' })).not.toContain(
      'http://tv.media.svc:8989/k/7f3a9c41e2',
    );
  });

  it('reads HUDDLE_SECRET_NAMES as trimmed, non-empty names', () => {
    expect([...projectSecretNames({ HUDDLE_SECRET_NAMES: ' A_URL ,,B ' })]).toEqual(['A_URL', 'B']);
    expect(projectSecretNames({}).size).toBe(0);
  });
});

describe('HUDDLE_SKILLS (IMM-2879)', () => {
  const ID = 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001';
  const SHA = 'a'.repeat(64);
  const raw = JSON.stringify([{ id: ID, name: 'pdf', sha256: SHA }, { id: 'bad', name: 'x', sha256: SHA }]);

  it('is none when unset, and reads the valid entries, naming the ones it skipped', () => {
    expect(readEnv(base)).toMatchObject({ skills: [], ignoredSkills: [] });
    expect(readEnv({ ...base, HUDDLE_SKILLS: raw })).toMatchObject({ skills: [{ id: ID, name: 'pdf', sha256: SHA }], ignoredSkills: ['bad'] });
  });

  it('is none for an unattended session, whatever the launch lists', () => {
    expect(readEnv({ ...base, HUDDLE_SKILLS: raw, HUDDLE_UNATTENDED: '1' })).toMatchObject({ unattended: true, skills: [], ignoredSkills: [] });
  });

  it('is none under the coder profile (IMM-2883), even if the launch lists some', () => {
    expect(readEnv({ ...base, HUDDLE_SKILLS: raw, HUDDLE_PROFILE: 'coder' })).toMatchObject({ profile: 'coder', skills: [], ignoredSkills: [] });
  });
});
