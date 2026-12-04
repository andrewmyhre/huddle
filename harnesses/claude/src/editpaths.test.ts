import { mkdirSync, mkdtempSync, realpathSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { editTargetPath, realpathAllowMissing, resolveEditPaths } from './editpaths.js';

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
    expect(resolveEditPaths('Edit', { file_path: join(work, 'a.txt') }, work)).toEqual({ target: join(work, 'a.txt'), cwd: work });
    expect(resolveEditPaths('Write', { file_path: join(work, 'new', 'deep', 'b.txt') }, work)).toEqual({
      target: join(work, 'new', 'deep', 'b.txt'),
      cwd: work,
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
    expect(resolveEditPaths('Edit', { file_path: join(viaLink, 'a.txt') }, viaLink)).toEqual({ target: join(work, 'a.txt'), cwd: work });
  });

  it('gives up (empty) for a dangling symlink, a ".." segment, a relative path, no cwd and a non-edit tool', () => {
    symlinkSync(join(outside, 'gone'), join(work, 'dangle'));
    const none = { target: '', cwd: '' };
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

  describe('cloned repositories are workspaces (IMM-3051)', () => {
    let repos: string;
    let x: string;
    beforeEach(() => {
      repos = join(root, 'repos');
      x = join(repos, 'x');
      mkdirSync(x, { recursive: true });
      mkdirSync(join(repos, 'other'));
      mkdirSync(join(repos, '.y.partial'));
    });
    const at = (file: string, roots: string[]) => resolveEditPaths('Edit', { file_path: file }, work, roots);

    it('reports the clone as the cwd for an edit inside it, new file included', () => {
      expect(at(join(x, 'a.ts'), [x])).toEqual({ target: join(x, 'a.ts'), cwd: x });
      expect(at(join(x, 'new', 'b.ts'), [x]).cwd).toBe(x);
    });

    it('keeps the working directory for an edit inside it', () => {
      expect(at(join(work, 'a.txt'), [x]).cwd).toBe(work);
    });

    it('a symlink inside the clone that points outside still reports the cwd, so the edit prompts', () => {
      symlinkSync(outside, join(x, 'esc'));
      const r = at(join(x, 'esc', 'secret.txt'), [x]);
      expect(r.target).toBe(join(outside, 'secret.txt'));
      expect(r.cwd).toBe(work);
    });

    it('a sibling folder, a partial and a name prefixed by the clone are not workspaces', () => {
      mkdirSync(join(repos, 'x2'));
      for (const f of [join(repos, 'other', 'a'), join(repos, '.y.partial', 'a'), join(repos, 'x2', 'a')]) expect(at(f, [x]).cwd).toBe(work);
    });

    it('with nothing cloned an edit under /repos reports the cwd as before', () => {
      expect(at(join(x, 'a.ts'), [])).toEqual({ target: join(x, 'a.ts'), cwd: work });
    });

    it('a ".." path is still refused', () => {
      expect(at(`${x}/../other/a`, [x])).toEqual({ target: '', cwd: '' });
    });
  });
});
