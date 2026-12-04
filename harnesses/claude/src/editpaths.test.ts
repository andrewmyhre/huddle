import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { editTargetPath, realpathAllowMissing, reposRootRealPath, resolveEditPaths } from './editpaths.js';

describe('resolveEditPaths (IMM-2579)', () => {
  let root: string;
  let work: string;
  let outside: string;
  beforeEach(() => {
    root = realpathSync(mkdtempSync(join(tmpdir(), 'editpaths-')));
    work = join(root, 'work');
    outside = join(root, 'outside');
    mkdirSync(work);
    mkdirSync(outside);
    writeFileSync(join(work, 'a.txt'), 'x');
    writeFileSync(join(outside, 'secret.txt'), 'x');
  });
  afterEach(() => rmSync(root, { recursive: true, force: true }));

  it('reports the target and the cwd for a file that exists and for one that does not', () => {
    expect(resolveEditPaths('Edit', { file_path: join(work, 'a.txt') }, work)).toEqual({ target: join(work, 'a.txt'), cwd: work, root: '' });
    expect(resolveEditPaths('Write', { file_path: join(work, 'new', 'deep', 'b.txt') }, work)).toEqual({
      target: join(work, 'new', 'deep', 'b.txt'),
      cwd: work,
      root: '',
    });
  });

  it('follows a symlink out of the working directory, so the real target is outside', () => {
    symlinkSync(outside, join(work, 'link'));
    const r = resolveEditPaths('Write', { file_path: join(work, 'link', 'secret.txt') }, work);
    expect(r.target).toBe(join(outside, 'secret.txt'));
    expect(r.cwd).toBe(work);
  });

  it('follows a symlinked file and a symlink to a file not yet created', () => {
    symlinkSync(join(outside, 'secret.txt'), join(work, 'flink'));
    expect(resolveEditPaths('Edit', { file_path: join(work, 'flink') }, work).target).toBe(join(outside, 'secret.txt'));
    symlinkSync(outside, join(work, 'dir'));
    expect(resolveEditPaths('Write', { file_path: join(work, 'dir', 'fresh.txt') }, work).target).toBe(join(outside, 'fresh.txt'));
  });

  it('resolves a working directory that is itself a symlink', () => {
    const viaLink = join(root, 'wlink');
    symlinkSync(work, viaLink);
    expect(resolveEditPaths('Edit', { file_path: join(viaLink, 'a.txt') }, viaLink)).toEqual({ target: join(work, 'a.txt'), cwd: work, root: '' });
  });

  it('gives up (empty) for a dangling symlink, a ".." segment, a relative path, no cwd and a non-edit tool', () => {
    symlinkSync(join(outside, 'gone'), join(work, 'dangle'));
    const none = { target: '', cwd: '', root: '' };
    expect(resolveEditPaths('Write', { file_path: join(work, 'dangle') }, work)).toEqual(none);
    expect(resolveEditPaths('Write', { file_path: `${work}/../outside/x` }, work)).toEqual(none);
    expect(resolveEditPaths('Write', { file_path: 'a.txt' }, work)).toEqual(none);
    expect(resolveEditPaths('Write', { file_path: join(work, 'a.txt') }, '')).toEqual(none);
    expect(resolveEditPaths('Bash', { command: 'ls' }, work)).toEqual(none);
    expect(resolveEditPaths('Write', { file_path: join(work, 'a.txt') }, join(root, 'nope'))).toEqual(none);
  });

  it('reads NotebookEdit from notebook_path and ignores a non-string path', () => {
    expect(editTargetPath('NotebookEdit', { notebook_path: '/w/n.ipynb' })).toBe('/w/n.ipynb');
    expect(editTargetPath('NotebookEdit', { file_path: '/w/n.ipynb' })).toBe('');
    expect(editTargetPath('Edit', { file_path: 7 })).toBe('');
    expect(editTargetPath('Edit', null)).toBe('');
  });

  it('realpathAllowMissing is a plain realpath for an existing path', () => {
    expect(realpathAllowMissing(work)).toBe(work);
  });
});

describe('reposRootRealPath (IMM-3055)', () => {
  let root: string;
  let repos: string;
  beforeEach(() => {
    root = realpathSync(mkdtempSync(join(tmpdir(), 'reposroot-')));
    repos = join(root, 'repos');
    mkdirSync(join(repos, 'api'), { recursive: true });
    mkdirSync(join(root, 'elsewhere'));
    symlinkSync(join(root, 'elsewhere'), join(repos, 'linked'));
  });
  afterEach(() => rmSync(root, { recursive: true, force: true }));

  it('reports the real path of the folder under the repos directory, a symlinked one resolving away', () => {
    expect(reposRootRealPath(join(repos, 'api', 'a.go'), repos)).toBe(join(repos, 'api'));
    expect(reposRootRealPath(join(repos, 'api', 'x', 'y.go'), repos)).toBe(join(repos, 'api'));
    expect(reposRootRealPath(join(repos, 'linked', 'a.go'), repos)).toBe(join(root, 'elsewhere'));
  });

  it('is empty outside the repos directory, for the folder itself and for a missing folder', () => {
    expect(reposRootRealPath(join(root, 'elsewhere', 'a.go'), repos)).toBe('');
    expect(reposRootRealPath(`${repos}2/api/a.go`, repos)).toBe('');
    expect(reposRootRealPath(join(repos, 'api'), repos)).toBe('');
    expect(reposRootRealPath(join(repos, 'missing', 'a.go'), repos)).toBe('');
    expect(reposRootRealPath('/repos/api/a.go')).toBe('');
  });
});
