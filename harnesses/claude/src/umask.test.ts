import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync, statSync, writeFileSync, mkdirSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import { applyFilesUmask, FILES_UMASK } from './umask.js';

describe('applyFilesUmask', () => {
  const before = process.umask();
  afterEach(() => {
    process.umask(before);
  });

  it('sets 002 and returns the previous mask', () => {
    process.umask(0o022);
    expect(applyFilesUmask()).toBe(0o022);
    expect(process.umask()).toBe(FILES_UMASK);
  });

  it('makes new files 0664 and folders 0775', () => {
    const dir = mkdtempSync(join(tmpdir(), 'umask-'));
    try {
      process.umask(0o022);
      applyFilesUmask();
      writeFileSync(join(dir, 'f'), 'x', { mode: 0o666 });
      mkdirSync(join(dir, 'd'), { mode: 0o777 });
      expect(statSync(join(dir, 'f')).mode & 0o777).toBe(0o664);
      expect(statSync(join(dir, 'd')).mode & 0o777).toBe(0o775);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it('is inherited by a child process (the agent Bash tool)', () => {
    process.umask(0o022);
    applyFilesUmask();
    const out = execFileSync('/bin/sh', ['-c', 'umask'], { encoding: 'utf8' }).trim();
    expect(out).toBe('0002');
  });

  it('is called by main() before the hub is built', () => {
    // main.ts runs on import, so it cannot be imported here; pin the call by source.
    const src = readFileSync(new URL('./main.ts', import.meta.url.replace('/dist/', '/src/')), 'utf8');
    const body = src.slice(src.indexOf('async function main()'));
    const at = body.indexOf('applyFilesUmask();');
    expect(at).toBeGreaterThan(0);
    expect(at).toBeLessThan(body.indexOf('new HubClient'));
  });
});
