import { chmodSync, mkdirSync, mkdtempSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { CLAUDE_CLI_ENV, HARNESS_PREFIX, packagedCli } from './cliPath.js';

function tmp(): string {
  return mkdtempSync(join(tmpdir(), 'cli-'));
}
function exe(path: string, mode = 0o755): string {
  writeFileSync(path, '');
  chmodSync(path, mode);
  return path;
}

describe('packagedCli', () => {
  it('is undefined for a plain node install', () => {
    expect(packagedCli({}, '/usr/local/bin/node')).toBeUndefined();
  });
  it('defaults the prefix to /harness/', () => {
    expect(HARNESS_PREFIX).toBe('/harness/');
    expect(() => packagedCli({ [CLAUDE_CLI_ENV]: '/tmp/claude' }, '/usr/local/bin/node')).toThrow();
  });

  describe('environment override', () => {
    it('accepts an executable file under the prefix', () => {
      const root = tmp();
      const cli = exe(join(root, 'claude'));
      expect(packagedCli({ [CLAUDE_CLI_ENV]: cli }, '/usr/local/bin/node', root)).toBe(cli);
    });
    it('rejects a relative path', () => {
      const root = tmp();
      exe(join(root, 'claude'));
      expect(() => packagedCli({ [CLAUDE_CLI_ENV]: 'claude' }, '/usr/local/bin/node', root)).toThrow(/absolute/);
    });
    it('rejects a path outside the prefix', () => {
      const root = tmp();
      const other = exe(join(tmp(), 'claude'));
      expect(() => packagedCli({ [CLAUDE_CLI_ENV]: other }, '/usr/local/bin/node', root)).toThrow(/outside/);
    });
    it('rejects a symlink that escapes the prefix', () => {
      const root = tmp();
      const other = exe(join(tmp(), 'claude'));
      symlinkSync(other, join(root, 'claude'));
      expect(() => packagedCli({ [CLAUDE_CLI_ENV]: join(root, 'claude') }, '/usr/local/bin/node', root)).toThrow(/outside/);
    });
    it('rejects a non-executable file', () => {
      const root = tmp();
      const cli = exe(join(root, 'claude'), 0o644);
      expect(() => packagedCli({ [CLAUDE_CLI_ENV]: cli }, '/usr/local/bin/node', root)).toThrow(/not executable/);
    });
    it('rejects a directory and a missing file', () => {
      const root = tmp();
      mkdirSync(join(root, 'd'), { mode: 0o755 });
      expect(() => packagedCli({ [CLAUDE_CLI_ENV]: join(root, 'd') }, '/usr/local/bin/node', root)).toThrow(/regular file/);
      expect(() => packagedCli({ [CLAUDE_CLI_ENV]: join(root, 'nope') }, '/usr/local/bin/node', root)).toThrow(/does not exist/);
    });
  });

  describe('beside huddle-harness', () => {
    it('finds claude beside huddle-harness, and only there', () => {
      const dir = tmp();
      expect(packagedCli({}, exe(join(dir, 'huddle-harness')))).toBeUndefined();
      const cli = exe(join(dir, 'claude'));
      expect(packagedCli({}, join(dir, 'huddle-harness'))).toBe(cli);
      expect(packagedCli({}, join(dir, 'node'))).toBeUndefined();
    });
    it('rejects a non-executable claude', () => {
      const dir = tmp();
      exe(join(dir, 'huddle-harness'));
      exe(join(dir, 'claude'), 0o644);
      expect(() => packagedCli({}, join(dir, 'huddle-harness'))).toThrow(/not executable/);
    });
    it('rejects a claude symlink that leaves the executable directory', () => {
      const dir = tmp();
      exe(join(dir, 'huddle-harness'));
      symlinkSync(exe(join(tmp(), 'claude')), join(dir, 'claude'));
      expect(() => packagedCli({}, join(dir, 'huddle-harness'))).toThrow(/outside/);
    });
  });
});
