import { mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';
import { create } from '@bufbuild/protobuf';
import { RepoCloneReportSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { describeRepos, REPO_CLONE_SKIPPED, repoPromptLine, repoSection, type RepoGit, type RepoOutcome } from './repoClone.js';
import { DOCS_DIR, MAX_SESSION_CONTEXT_BYTES, READ_DIRS, refreshSessionContext, SESSION_DIR, setRepoSection, writeSessionContext } from './sessionContext.js';

describe('writeSessionContext (IMM-2766)', () => {
  it('writes the text to dir/session.md where Read can open it', () => {
    const root = mkdtempSync(join(tmpdir(), 'sc-'));
    try {
      const dir = join(root, 'agent');
      const path = writeSessionContext('# This session\n- Internet: off.', dir);
      expect(path).toBe(join(dir, 'session.md'));
      expect(readFileSync(path as string, 'utf8')).toBe('# This session\n- Internet: off.\n');
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('replaces the file in place and leaves no temp file behind', () => {
    const root = mkdtempSync(join(tmpdir(), 'sc-'));
    try {
      writeSessionContext('one', root);
      writeSessionContext('two', root);
      expect(readFileSync(join(root, 'session.md'), 'utf8')).toBe('two\n');
      expect(readdirSync(root)).toEqual(['session.md']);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('swaps the file in with a rename, so a reader never sees a half-written one', () => {
    const root = mkdtempSync(join(tmpdir(), 'sc-'));
    try {
      writeSessionContext('one', root);
      const first = statSync(join(root, 'session.md')).ino;
      writeSessionContext('two', root);
      // A truncate-and-write would keep the inode; a rename gives a new file.
      expect(statSync(join(root, 'session.md')).ino).not.toBe(first);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it.each([[undefined], ['']])('writes nothing for %j', (raw) => {
    const errors: unknown[] = [];
    expect(writeSessionContext(raw, '/nonexistent/x', (e) => errors.push(e))).toBeUndefined();
    expect(errors).toEqual([]);
  });

  it('reports a failed write and returns undefined', () => {
    const root = mkdtempSync(join(tmpdir(), 'sc-'));
    try {
      // A directory that would sit under a regular file cannot be made (ENOTDIR).
      writeFileSync(join(root, 'file'), 'x');
      const errors: unknown[] = [];
      expect(writeSessionContext('x', join(root, 'file', 'sub'), (e) => errors.push(e))).toBeUndefined();
      expect(errors).toHaveLength(1);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('lists both docs directories as readable', () => {
    expect(READ_DIRS).toEqual([DOCS_DIR, SESSION_DIR]);
  });
});

describe('refreshSessionContext (IMM-2776)', () => {
  const tmp = () => mkdtempSync(join(tmpdir(), 'sc-'));

  it('replaces the launch file with the pushed text, atomically', () => {
    const root = tmp();
    try {
      writeSessionContext('launch', root);
      const first = statSync(join(root, 'session.md')).ino;
      expect(refreshSessionContext('- MCP servers attached: mcp__docs__*.', root)).toBe(join(root, 'session.md'));
      expect(readFileSync(join(root, 'session.md'), 'utf8')).toBe('- MCP servers attached: mcp__docs__*.\n');
      // A rename gives a new inode; a truncate-and-write would keep it.
      expect(statSync(join(root, 'session.md')).ino).not.toBe(first);
      expect(readdirSync(root)).toEqual(['session.md']);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('keeps the file and reports when the document is over the byte budget', () => {
    const root = tmp();
    try {
      writeSessionContext('launch', root);
      const errors: unknown[] = [];
      expect(refreshSessionContext('x'.repeat(MAX_SESSION_CONTEXT_BYTES + 1), root, (e) => errors.push(e))).toBeUndefined();
      expect(errors).toHaveLength(1);
      expect(readFileSync(join(root, 'session.md'), 'utf8')).toBe('launch\n');
      // Exactly the budget is taken.
      expect(refreshSessionContext('y'.repeat(MAX_SESSION_CONTEXT_BYTES), root)).toBe(join(root, 'session.md'));
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('counts bytes, not characters', () => {
    const root = tmp();
    try {
      const errors: unknown[] = [];
      // Under the budget in characters, over it in UTF-8 bytes.
      const doc = 'é'.repeat(MAX_SESSION_CONTEXT_BYTES / 2 + 1);
      expect(refreshSessionContext(doc, root, (e) => errors.push(e))).toBeUndefined();
      expect(errors).toHaveLength(1);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('never blanks the file with an empty push', () => {
    const root = tmp();
    try {
      writeSessionContext('launch', root);
      const errors: unknown[] = [];
      expect(refreshSessionContext('  \n', root, (e) => errors.push(e))).toBeUndefined();
      expect(errors).toHaveLength(1);
      expect(readFileSync(join(root, 'session.md'), 'utf8')).toBe('launch\n');
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });
});

describe('the Repositories section (IMM-3051)', () => {
  const outs: RepoOutcome[] = [
    { repository: 'o/a', path: '/repos/a', status: 'cloned', reason: '', branch: 'main' },
    { repository: 'o/b', path: '/repos/b', status: 'failed', reason: 'auth failed' },
    { repository: 'o/c', path: '/repos/c', status: 'skipped', reason: 'skipped, the clone budget ran out' },
  ];

  it('is written beside the launch text, and a refresh keeps it', () => {
    const root = mkdtempSync(join(tmpdir(), 'sc-'));
    try {
      writeSessionContext('launch', root);
      setRepoSection(repoSection(outs), root);
      const text = () => readFileSync(join(root, 'session.md'), 'utf8');
      expect(text()).toContain('launch\n\n## Repositories');
      expect(text()).toContain('- `/repos/a`: o/a, cloned, branch `main`');
      expect(text()).toContain('- `/repos/b`: o/b, failed: auth failed');
      expect(text()).toContain('- `/repos/c`: o/c, skipped: skipped, the clone budget ran out');
      refreshSessionContext('pushed', root);
      expect(text()).toContain('pushed\n\n## Repositories');
      expect(text().startsWith('pushed')).toBe(true);
      expect(readdirSync(root)).toEqual(['session.md']);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('writes the file with only the section when the launch text is empty', () => {
    const root = mkdtempSync(join(tmpdir(), 'sc-'));
    try {
      expect(writeSessionContext(undefined, root)).toBeUndefined();
      expect(setRepoSection(repoSection(outs), root)).toBe(join(root, 'session.md'));
      expect(readFileSync(join(root, 'session.md'), 'utf8').startsWith('## Repositories')).toBe(true);
    } finally {
      rmSync(root, { recursive: true, force: true });
    }
  });

  it('describeRepos reads the branch and labels a budget skip', async () => {
    const git: RepoGit = async (cwd) => ({ code: 0, stdout: cwd === '/repos/a' ? 'feat\n' : 'HEAD\n', stderr: '' });
    const mk = (repository: string, path: string, status: string, reason = '') => create(RepoCloneReportSchema, { repository, path, status, reason });
    const got = await describeRepos([mk('o/a', '/repos/a', 'updated'), mk('o/b', '/repos/b', 'cloned'), mk('o/c', '/repos/c', 'failed', REPO_CLONE_SKIPPED), mk('o/d', '/repos/d', 'failed', 'x')], git);
    expect(got.map((o) => [o.status, o.branch])).toEqual([['updated', 'feat'], ['cloned', undefined], ['skipped', undefined], ['failed', undefined]]);
    expect(repoSection([])).toBe('');
    expect(repoPromptLine([got[3]])).toBe('');
  });

  it('keeps repository-controlled text out of the markup and the prompt', async () => {
    const git: RepoGit = async (cwd) => ({ code: 0, stdout: cwd === '/repos/a' ? 'x`\n# injected\n' : 'feature/ok-1.2_x\n', stderr: '' });
    const mk = (repository: string, path: string, status: string, reason = '') => create(RepoCloneReportSchema, { repository, path, status, reason });
    const got = await describeRepos([mk('o/a', '/repos/a', 'cloned'), mk('o/b', '/repos/b', 'cloned'), mk('o/c', '/repos/c', 'failed')], git);
    expect(got.map((o) => o.branch)).toEqual([undefined, 'feature/ok-1.2_x', undefined]);
    const long = await describeRepos([mk('o/d', '/repos/d', 'cloned')], async () => ({ code: 0, stdout: 'a'.repeat(101), stderr: '' }));
    expect(long[0].branch).toBeUndefined();
    const sec = repoSection([{ repository: 'o/c', path: '/repos/c', status: 'failed', reason: 'bad `x`\n# Heading ' + 'z'.repeat(400) }]);
    expect(sec).not.toMatch(/bad `x`/);
    expect(sec.split('\n').filter((l) => l.startsWith('#')).length).toBe(1);
    expect(sec.split('\n').length).toBe(5);
    expect(sec.length).toBeLessThan(600);
    expect(repoPromptLine([{ repository: 'o/a', path: '/repos/a', status: 'cloned', reason: '' }, { repository: 'o/c', path: '/repos/c', status: 'failed', reason: 'secret reason' }])).not.toContain('secret reason');
  });
});
