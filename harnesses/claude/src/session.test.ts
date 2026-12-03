import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { chooseSession } from './session.js';

const ID = '0b7f6a52-3c2e-4d8b-9a51-2f0e1d3c4b5a';

describe('chooseSession', () => {
  it('makes no choice without an id', async () => {
    const lookups: string[] = [];
    const got = await chooseSession(undefined, '/workspace', () => undefined, async (id) => {
      lookups.push(id);
      return [];
    });
    expect(got).toBeUndefined();
    expect(lookups).toEqual([]);
  });

  it('starts the session under its id when there is no transcript, and resumes it when there is', async () => {
    const dirs: string[] = [];
    const none = await chooseSession(ID, '/workspace', () => undefined, async (_id, o) => {
      dirs.push(o.dir);
      return [];
    });
    expect(none).toEqual({ id: ID, resume: false });
    const some = await chooseSession(ID, '/workspace', () => undefined, async () => [{}]);
    expect(some).toEqual({ id: ID, resume: true });
    expect(dirs).toEqual(['/workspace']);
  });

  it('reports a failed lookup and leaves the session to the SDK', async () => {
    const errors: unknown[] = [];
    const got = await chooseSession(ID, '/workspace', (e) => errors.push(e), async () => {
      throw new Error('EACCES');
    });
    expect(got).toBeUndefined();
    expect(String(errors[0])).toContain('EACCES');
  });
});

// The real SDK lookup, against a transcript in a temporary CLAUDE_CONFIG_DIR:
// it finds the session only under that config dir and only for the working
// directory it was written in, which is what lets a later container resume
// what an earlier one wrote (the kube driver fixes both paths).
describe('chooseSession with the SDK', () => {
  let root: string;
  let saved: string | undefined;
  beforeEach(() => {
    root = mkdtempSync(join(tmpdir(), 'session-test-'));
    saved = process.env['CLAUDE_CONFIG_DIR'];
  });
  afterEach(() => {
    if (saved === undefined) delete process.env['CLAUDE_CONFIG_DIR'];
    else process.env['CLAUDE_CONFIG_DIR'] = saved;
    rmSync(root, { recursive: true, force: true });
  });

  it('resumes a transcript written under CLAUDE_CONFIG_DIR for the same cwd', async () => {
    const config = join(root, 'sessions');
    // The SDK's project directory is the cwd with each '/' turned into '-'.
    const project = join(config, 'projects', '-workspace');
    mkdirSync(project, { recursive: true });
    const line = {
      type: 'user',
      uuid: '11111111-1111-4111-8111-111111111111',
      parentUuid: null,
      sessionId: ID,
      timestamp: '2026-11-12T00:00:00.000Z',
      cwd: '/workspace',
      message: { role: 'user', content: 'my name is Ada' },
    };
    writeFileSync(join(project, `${ID}.jsonl`), JSON.stringify(line) + '\n');

    process.env['CLAUDE_CONFIG_DIR'] = config;
    const onError = (e: unknown): void => {
      throw e;
    };
    expect(await chooseSession(ID, '/workspace', onError)).toEqual({ id: ID, resume: true });
    expect(await chooseSession(ID, '/elsewhere', onError)).toEqual({ id: ID, resume: false });
    expect(await chooseSession('2b7f6a52-3c2e-4d8b-9a51-2f0e1d3c4b5a', '/workspace', onError)).toEqual({
      id: '2b7f6a52-3c2e-4d8b-9a51-2f0e1d3c4b5a',
      resume: false,
    });
    process.env['CLAUDE_CONFIG_DIR'] = join(root, 'other');
    expect(await chooseSession(ID, '/workspace', onError)).toEqual({ id: ID, resume: false });
  });
});
