import { mkdtempSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { CLAUDE_CLI_ENV, packagedCli } from './cliPath.js';

describe('packagedCli', () => {
  it('is undefined for a plain node install', () => {
    expect(packagedCli({}, '/usr/local/bin/node')).toBeUndefined();
  });
  it('takes the environment override first', () => {
    expect(packagedCli({ [CLAUDE_CLI_ENV]: '/x/claude' }, '/usr/local/bin/node')).toBe('/x/claude');
  });
  it('finds claude beside huddle-harness, and only there', () => {
    const dir = mkdtempSync(join(tmpdir(), 'cli-'));
    expect(packagedCli({}, join(dir, 'huddle-harness'))).toBeUndefined();
    writeFileSync(join(dir, 'claude'), '');
    expect(packagedCli({}, join(dir, 'huddle-harness'))).toBe(join(dir, 'claude'));
    expect(packagedCli({}, join(dir, 'node'))).toBeUndefined();
  });
});
