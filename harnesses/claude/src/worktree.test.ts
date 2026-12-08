import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, utimesSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { readFileSync as readSrc } from 'node:fs';
import { BRANCH_PREFIX, createWorktree, endWorktree, reportSharedEarly, realGit, settleWorktree, startHeartbeat, sweepWorktrees, type Git, type Settled } from './worktree.js';

const ID_A = '11111111-1111-4111-8111-111111111111';
const ID_B = '22222222-2222-4222-8222-222222222222';

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@t', '-c', 'commit.gpgsign=false', ...args], { cwd, encoding: 'utf8' }).trim();
}

let root: string;
let repo: string;
beforeEach(() => {
  root = realpathSync(mkdtempSync(join(tmpdir(), 'wt-')));
  repo = join(root, 'workspace');
  mkdirSync(repo);
});
afterEach(() => {
  rmSync(root, { recursive: true, force: true });
});

function makeRepo(): string {
  git(repo, 'init', '-q', '-b', 'main');
  writeFileSync(join(repo, 'a.txt'), 'one\n');
  git(repo, 'add', '.');
  git(repo, 'commit', '-q', '-m', 'first');
  return git(repo, 'rev-parse', 'HEAD');
}

describe('createWorktree', () => {
  it('makes a worktree on huddle/<id> at the parent HEAD, under a path keyed by the id', async () => {
    const head = makeRepo();
    const wt = await createWorktree(repo, ID_A);
    expect(wt).toBeDefined();
    expect(wt!.path).toBe(join(repo, '.huddle/worktrees', ID_A));
    expect(wt!.branch).toBe(BRANCH_PREFIX + ID_A);
    expect(wt!.base).toBe(head);
    expect(git(wt!.path, 'rev-parse', '--abbrev-ref', 'HEAD')).toBe(BRANCH_PREFIX + ID_A);
    expect(git(wt!.path, 'rev-parse', 'HEAD')).toBe(head);
    expect(readFileSync(join(wt!.path, 'a.txt'), 'utf8')).toBe('one\n');
    // .huddle/ stays out of the parent's status.
    expect(git(repo, 'status', '--porcelain')).toBe('');
  });

  it('shares the workspace (undefined) when it is not a git repository', async () => {
    const shared: string[] = [];
    expect(await createWorktree(repo, ID_A, { onShared: (r) => shared.push(r) })).toBeUndefined();
    expect(existsSync(join(repo, '.huddle'))).toBe(false);
    expect(shared).toEqual([]);
  });

  it('shares the workspace when the repository has no commits', async () => {
    git(repo, 'init', '-q', '-b', 'main');
    const errs: string[] = [];
    const shared: string[] = [];
    expect(await createWorktree(repo, ID_A, { onError: (e) => errs.push(e.message), onShared: (r) => shared.push(r) })).toBeUndefined();
    expect(errs.join()).toMatch(/no commits/);
    expect(shared).toEqual(['the repository has no commits']);
  });

  it('shares the workspace when git cannot be run', async () => {
    const none: Git = async () => ({ code: null, stdout: '', stderr: 'spawn git ENOENT' });
    const errs: string[] = [];
    const shared: string[] = [];
    expect(await createWorktree(repo, ID_A, { git: none, onError: (e) => errs.push(e.message), onShared: (r) => shared.push(r) })).toBeUndefined();
    expect(errs.join()).toMatch(/git could not be run/);
    expect(shared).toEqual([]);
  });

  it('refuses an id that is not a conversation id', async () => {
    makeRepo();
    const shared: string[] = [];
    const errs: string[] = [];
    expect(await createWorktree(repo, '../../etc', { onShared: (r) => shared.push(r), onError: (e) => errs.push(e.message) })).toBeUndefined();
    expect(existsSync(join(repo, '.huddle'))).toBe(false);
    expect(shared).toEqual([]);
    expect(errs.join()).toMatch(/not a conversation id/);
  });

  it('refuses an id git would accept but that is not one segment of a path', async () => {
    makeRepo();
    expect(await createWorktree(repo, 'abcdefgh/ijklmnop')).toBeUndefined();
    expect(existsSync(join(repo, '.huddle/worktrees/abcdefgh'))).toBe(false);
    expect(git(repo, 'branch', '--list', 'huddle/*')).toBe('');
  });

  it('makes the enclosing repository\'s worktree when the workspace is below its root, and starts in the matching folder (IMM-2935)', async () => {
    makeRepo();
    mkdirSync(join(repo, 'sub', 'deep'), { recursive: true });
    writeFileSync(join(repo, 'sub', 'deep', 'f.txt'), 'f\n');
    git(repo, 'add', '.');
    git(repo, 'commit', '-q', '-m', 'sub');
    const head = git(repo, 'rev-parse', 'HEAD');
    const parentBranch = git(repo, 'rev-parse', '--abbrev-ref', 'HEAD');
    const parentStatus = git(repo, 'status', '--porcelain');
    const sub = join(repo, 'sub', 'deep');
    const shared: string[] = [];
    const wt = (await createWorktree(sub, ID_A, { onShared: (r) => shared.push(r) }))!;
    expect(wt).toBeDefined();
    expect(shared).toEqual([]);
    expect(wt.repo).toBe(repo);
    expect(wt.path).toBe(join(repo, '.huddle/worktrees', ID_A));
    expect(wt.cwd).toBe(join(wt.path, 'sub', 'deep'));
    expect(readFileSync(join(wt.cwd, 'f.txt'), 'utf8')).toBe('f\n');
    expect(git(wt.cwd, 'rev-parse', '--abbrev-ref', 'HEAD')).toBe(BRANCH_PREFIX + ID_A);
    // The child commits from its cwd: the parent checkout does not move.
    writeFileSync(join(wt.cwd, 'child.txt'), 'c\n');
    git(wt.cwd, 'add', '.');
    git(wt.cwd, 'commit', '-q', '-m', 'child work');
    expect(git(repo, 'rev-parse', '--abbrev-ref', 'HEAD')).toBe(parentBranch);
    expect(git(repo, 'rev-parse', 'HEAD')).toBe(head);
    expect(git(repo, 'status', '--porcelain')).toBe(parentStatus);
    expect(existsSync(join(sub, 'child.txt'))).toBe(false);
    expect(existsSync(join(sub, '.huddle'))).toBe(false);
  });

  it('starts at the worktree root, with a warning, when the workspace folder is not in the repository HEAD', async () => {
    makeRepo();
    const sub = join(repo, 'untracked');
    mkdirSync(sub);
    const errs: string[] = [];
    const wt = (await createWorktree(sub, ID_A, { onError: (e) => errs.push(e.message) }))!;
    expect(wt.cwd).toBe(wt.path);
    expect(errs.join()).toMatch(/untracked is not in the repository/);
  });

  it('cleans up the enclosing-repository worktree when the child ends clean, and keeps it after commits', async () => {
    makeRepo();
    mkdirSync(join(repo, 'sub'));
    writeFileSync(join(repo, 'sub', 'f.txt'), 'f\n');
    git(repo, 'add', '.');
    git(repo, 'commit', '-q', '-m', 'sub');
    const sub = join(repo, 'sub');
    const clean = (await createWorktree(sub, ID_A))!;
    const worked = (await createWorktree(sub, ID_B))!;
    writeFileSync(join(worked.cwd, 'x.txt'), 'x\n');
    git(worked.cwd, 'add', '.');
    git(worked.cwd, 'commit', '-q', '-m', 'work');
    expect(await settleWorktree(clean)).toEqual({ removed: true });
    expect(existsSync(clean.path)).toBe(false);
    expect(git(repo, 'branch', '--list', BRANCH_PREFIX + ID_A)).toBe('');
    const kept = await settleWorktree(worked);
    expect(kept.removed).toBe(false);
    expect(existsSync(worked.path)).toBe(true);
  });

  it('reuses the enclosing-repository worktree a resumed container left, still in the matching folder', async () => {
    makeRepo();
    mkdirSync(join(repo, 'sub'));
    writeFileSync(join(repo, 'sub', 'f.txt'), 'f\n');
    git(repo, 'add', '.');
    git(repo, 'commit', '-q', '-m', 'sub');
    const first = (await createWorktree(join(repo, 'sub'), ID_A))!;
    const again = await createWorktree(join(repo, 'sub'), ID_A);
    expect(again).toEqual(first);
    expect(again!.cwd).toBe(join(first.path, 'sub'));
  });

  it('gives two concurrent children two separate worktrees', async () => {
    makeRepo();
    const [a, b] = await Promise.all([createWorktree(repo, ID_A, { retryDelayMs: 20 }), createWorktree(repo, ID_B, { retryDelayMs: 20 })]);
    expect(a).toBeDefined();
    expect(b).toBeDefined();
    expect(a!.path).not.toBe(b!.path);
    expect(a!.branch).not.toBe(b!.branch);
    writeFileSync(join(a!.path, 'only-a.txt'), 'a');
    expect(existsSync(join(b!.path, 'only-a.txt'))).toBe(false);
    expect(git(repo, 'worktree', 'list', '--porcelain')).toContain(a!.path);
    expect(git(repo, 'worktree', 'list', '--porcelain')).toContain(b!.path);
  });

  it('retries a lock race and then succeeds', async () => {
    makeRepo();
    let adds = 0;
    const racy: Git = async (cwd, args) => {
      if (args[0] === 'worktree' && args[1] === 'add' && adds++ < 2) {
        return { code: 128, stdout: '', stderr: "fatal: Unable to create '/x/.git/worktrees/y.lock': File exists." };
      }
      return realGit(cwd, args);
    };
    const wt = await createWorktree(repo, ID_A, { git: racy, retryDelayMs: 1 });
    expect(wt).toBeDefined();
    expect(adds).toBe(3);
    expect(existsSync(join(wt!.path, 'a.txt'))).toBe(true);
  });

  it('does not retry a failure that is not a lock, and shares the workspace', async () => {
    makeRepo();
    let adds = 0;
    const broken: Git = async (cwd, args) => {
      if (args[0] === 'worktree' && args[1] === 'add') {
        adds++;
        return { code: 128, stdout: '', stderr: 'fatal: invalid reference' };
      }
      return realGit(cwd, args);
    };
    const errs: string[] = [];
    const shared: string[] = [];
    expect(await createWorktree(repo, ID_A, { git: broken, retryDelayMs: 1, onError: (e) => errs.push(e.message), onShared: (r) => shared.push(r) })).toBeUndefined();
    expect(adds).toBe(1);
    expect(errs.join()).toMatch(/invalid reference/);
    expect(shared.join()).toMatch(/could not create .*invalid reference/);
  });

  it('gives up after the attempt bound when the lock never clears', async () => {
    makeRepo();
    let adds = 0;
    const stuck: Git = async (cwd, args) => {
      if (args[0] === 'worktree' && args[1] === 'add') {
        adds++;
        return { code: 128, stdout: '', stderr: 'fatal: could not lock config file' };
      }
      return realGit(cwd, args);
    };
    expect(await createWorktree(repo, ID_A, { git: stuck, retryDelayMs: 1, attempts: 3 })).toBeUndefined();
    expect(adds).toBe(3);
  });

  it('keeps, never deletes, a half-made worktree found on resume (no recorded start)', async () => {
    makeRepo();
    const first = (await createWorktree(repo, ID_A))!;
    rmSync(join(git(first.path, 'rev-parse', '--absolute-git-dir'), 'huddle-base'));
    const errs: string[] = [];
    const again = (await createWorktree(repo, ID_A, { onError: (e) => errs.push(e.message) }))!;
    expect(again.path).toBe(first.path);
    expect(again.base).toBe('');
    expect(errs.join()).toMatch(/no recorded start/);
    const settled = await settleWorktree(again);
    expect(settled).toMatchObject({ removed: false });
    expect((settled as { error: string }).error).toMatch(/start commit is unknown/);
    expect(existsSync(first.path)).toBe(true);
  });

  it('reattaches a branch left with its path gone, with an unknown start that keeps it', async () => {
    makeRepo();
    const first = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(first.path, 'w.txt'), 'w');
    git(first.path, 'add', '.');
    git(first.path, 'commit', '-q', '-m', 'work');
    git(repo, 'worktree', 'remove', first.path);
    const again = (await createWorktree(repo, ID_A))!;
    expect(again).toBeDefined();
    expect(again.base).toBe('');
    expect(existsSync(join(again.path, 'w.txt'))).toBe(true);
    expect(await settleWorktree(again)).toMatchObject({ removed: false });
  });

  it('reuses the worktree a resumed container of the same conversation left', async () => {
    makeRepo();
    const first = await createWorktree(repo, ID_A);
    writeFileSync(join(first!.path, 'wip.txt'), 'x');
    const again = await createWorktree(repo, ID_A);
    expect(again).toEqual(first);
    expect(existsSync(join(again!.path, 'wip.txt'))).toBe(true);
  });
});

describe('settleWorktree / endWorktree', () => {
  it('removes a clean worktree and its branch', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    const sent: Settled[] = [];
    const settled = await endWorktree(wt, (k) => sent.push(k));
    expect(settled).toEqual({ removed: true });
    expect(sent).toEqual([{ removed: true }]);
    expect(existsSync(wt.path)).toBe(false);
    expect(git(repo, 'branch', '--list', wt.branch)).toBe('');
    expect(git(repo, 'worktree', 'list', '--porcelain')).not.toContain(wt.path);
  });

  it('keeps a worktree with an uncommitted change and reports it', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(wt.path, 'a.txt'), 'changed\n');
    const sent: Settled[] = [];
    const settled = await endWorktree(wt, (k) => sent.push(k));
    expect(settled).toMatchObject({ removed: false, path: wt.path, branch: wt.branch, dirty: true, hasCommits: false, error: '' });
    expect(sent).toHaveLength(1);
    expect(existsSync(join(wt.path, 'a.txt'))).toBe(true);
    expect(git(repo, 'branch', '--list', wt.branch)).not.toBe('');
  });

  it('keeps a worktree with only an untracked file', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(wt.path, 'new.txt'), 'n');
    expect(await settleWorktree(wt)).toMatchObject({ removed: false, dirty: true, hasCommits: false });
    expect(existsSync(wt.path)).toBe(true);
  });

  it('keeps a worktree whose work is committed, reporting the head', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(wt.path, 'b.txt'), 'b');
    git(wt.path, 'add', '.');
    git(wt.path, 'commit', '-q', '-m', 'child work');
    const head = git(wt.path, 'rev-parse', 'HEAD');
    const settled = await settleWorktree(wt);
    expect(settled).toMatchObject({ removed: false, head, hasCommits: true, dirty: false, error: '' });
    expect(head).not.toBe(wt.base);
    // The commit is on the shared repository's branch, visible to the parent.
    expect(git(repo, 'rev-parse', wt.branch)).toBe(head);
  });

  it('keeps the worktree when its status cannot be read', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    const failing: Git = async (cwd, args) => (args[0] === 'status' ? { code: 128, stdout: '', stderr: 'boom' } : realGit(cwd, args));
    const settled = await settleWorktree(wt, { git: failing });
    expect(settled).toMatchObject({ removed: false });
    expect((settled as { error: string }).error).toMatch(/boom/);
    expect(existsSync(wt.path)).toBe(true);
  });

  it('keeps the worktree, with the reason, when removal fails', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    const failing: Git = async (cwd, args) => (args[0] === 'worktree' && args[1] === 'remove' ? { code: 1, stdout: '', stderr: 'locked' } : realGit(cwd, args));
    const settled = await settleWorktree(wt, { git: failing });
    expect(settled).toMatchObject({ removed: false, dirty: false, hasCommits: false });
    expect((settled as { error: string }).error).toMatch(/locked/);
  });

  it('applies the same rule to a stopped child (settle after the session is stopped)', async () => {
    makeRepo();
    const clean = (await createWorktree(repo, ID_A))!;
    const dirty = (await createWorktree(repo, ID_B))!;
    writeFileSync(join(dirty.path, 'half.txt'), 'unfinished');
    // A stop is the finish path in main.ts: runner.stop() then endWorktree.
    const sent: Settled[] = [];
    await endWorktree(clean, (k) => sent.push(k));
    await endWorktree(dirty, (k) => sent.push(k));
    expect(existsSync(clean.path)).toBe(false);
    expect(existsSync(dirty.path)).toBe(true);
    expect(sent).toHaveLength(2);
    expect(sent[0]).toEqual({ removed: true });
    expect(sent[1]).toMatchObject({ path: dirty.path, dirty: true });
  });

  it('keeps a worktree holding an ignored file that is not regenerable, naming it', async () => {
    makeRepo();
    writeFileSync(join(repo, '.gitignore'), '.env\nnode_modules/\n');
    git(repo, 'add', '.');
    git(repo, 'commit', '-q', '-m', 'ignore');
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(wt.path, '.env'), 'SECRET=1');
    const settled = await settleWorktree(wt);
    expect(settled).toMatchObject({ removed: false, dirty: false, hasCommits: false });
    expect((settled as { error: string }).error).toMatch(/^holds ignored files: .*\.env/);
    expect(existsSync(join(wt.path, '.env'))).toBe(true);
  });

  it('still removes a worktree whose only ignored files are in a regenerable folder', async () => {
    makeRepo();
    writeFileSync(join(repo, '.gitignore'), '.env\nnode_modules/\n');
    git(repo, 'add', '.');
    git(repo, 'commit', '-q', '-m', 'ignore');
    const wt = (await createWorktree(repo, ID_A))!;
    mkdirSync(join(wt.path, 'node_modules/pkg'), { recursive: true });
    writeFileSync(join(wt.path, 'node_modules/pkg/i.js'), 'x');
    expect(await settleWorktree(wt)).toEqual({ removed: true });
    expect(existsSync(wt.path)).toBe(false);
  });

  it('keeps a worktree when the ignored-file listing fails', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    const failing: Git = async (cwd, args) => (args.includes('--ignored=matching') ? { code: 128, stdout: '', stderr: 'nope' } : realGit(cwd, args));
    const settled = await settleWorktree(wt, { git: failing });
    expect(settled).toMatchObject({ removed: false });
    expect((settled as { error: string }).error).toMatch(/nope/);
  });

  it('never throws: a git that blows up is reported and the call returns', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    const errs: string[] = [];
    const throwing: Git = async () => {
      throw new Error('kaput');
    };
    expect(await endWorktree(wt, () => undefined, { git: throwing, onError: (e) => errs.push(e.message) })).toBeUndefined();
    expect(errs).toEqual(['kaput']);
  });
});

describe('reportSharedEarly (IMM-2935)', () => {
  it('sends a shared report with the reason, retrying until the stream is up', async () => {
    const sent: { state: string; error: string }[] = [];
    let calls = 0;
    const ok = await reportSharedEarly('the repository has no commits', (m) => {
      if (calls++ < 2) return false;
      sent.push({ state: m.state, error: m.error });
      return true;
    }, () => false, 10, 1);
    expect(ok).toBe(true);
    expect(calls).toBe(3);
    expect(sent).toEqual([{ state: 'shared', error: 'the repository has no commits' }]);
  });
  it('sends nothing for an empty reason, and stops when asked', async () => {
    let calls = 0;
    expect(await reportSharedEarly('', () => (calls++, true), () => false)).toBe(false);
    expect(await reportSharedEarly('x', () => (calls++, true), () => true)).toBe(false);
    expect(calls).toBe(0);
  });
  it('gives up after the bound when the stream never comes up', async () => {
    let calls = 0;
    expect(await reportSharedEarly('x', () => (calls++, false), () => false, 4, 1)).toBe(false);
    expect(calls).toBe(4);
  });
  it('is wired in main.ts with the reason createWorktree gave (source pin: main() runs at import, so it cannot be driven here)', () => {
    const src = readSrc(new URL('./main.ts', import.meta.url), 'utf8');
    expect(src).toMatch(/onShared: \(r\) => \(sharedReason = r\)/);
    expect(src).toMatch(/await reportSharedEarly\(sharedReason, \(m\) => hub\.sendWorktreeReport\(m\), \(\) => stopping\)/);
  });
});

describe('sweepWorktrees (IMM-2660)', () => {
  const ID_C = '33333333-3333-4333-8333-333333333333';
  const alive = (id: string, ageMs: number): void => {
    const f = join(repo, '.huddle/worktrees', `${id}.alive`);
    writeFileSync(f, '1\n');
    const t = new Date(Date.now() - ageMs);
    utimesSync(f, t, t);
  };

  it('removes a dead clean worktree and its branch', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    alive(ID_A, 10 * 60_000);
    const r = await sweepWorktrees(repo);
    expect(r.removed).toEqual([ID_A]);
    expect(existsSync(wt.path)).toBe(false);
    expect(existsSync(`${wt.path}.alive`)).toBe(false);
    expect(git(repo, 'branch', '--list', wt.branch)).toBe('');
    expect(existsSync(join(repo, '.huddle/worktrees/KEPT.md'))).toBe(false);
  });

  it('keeps a dead dirty worktree and lists it in KEPT.md', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(wt.path, 'new.txt'), 'work\n');
    alive(ID_A, 10 * 60_000);
    const r = await sweepWorktrees(repo);
    expect(r.removed).toEqual([]);
    expect(r.kept).toHaveLength(1);
    expect(r.kept[0].path).toBe(wt.path);
    expect(existsSync(join(wt.path, 'new.txt'))).toBe(true);
    const kept = readFileSync(join(repo, '.huddle/worktrees/KEPT.md'), 'utf8');
    expect(kept).toContain(wt.path);
    expect(kept).toContain('uncommitted changes');
  });

  it('keeps a live worktree (fresh heartbeat), a self one and one with no heartbeat', async () => {
    makeRepo();
    const a = (await createWorktree(repo, ID_A))!;
    const b = (await createWorktree(repo, ID_B))!;
    const c = (await createWorktree(repo, ID_C))!;
    alive(ID_A, 5_000);
    alive(ID_B, 10 * 60_000);
    const r = await sweepWorktrees(repo, { selfId: ID_B });
    expect(r).toEqual({ removed: [], kept: [] });
    for (const w of [a, b, c]) expect(existsSync(w.path)).toBe(true);
  });

  it('prunes a worktree whose directory is gone and does nothing outside a repository', async () => {
    expect(await sweepWorktrees(repo)).toEqual({ removed: [], kept: [] });
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    rmSync(wt.path, { recursive: true });
    await sweepWorktrees(repo);
    expect(git(repo, 'worktree', 'list', '--porcelain')).not.toContain(ID_A);
  });

  it('keeps a worktree whose heartbeat turns fresh between the liveness read and the removal', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    alive(ID_A, 10 * 60_000);
    // The child resumes while the slow status scan runs.
    const slow: Git = async (cwd, args) => {
      const r = await realGit(cwd, args);
      if (args[0] === 'status') writeFileSync(`${wt.path}.alive`, '2\n');
      return r;
    };
    const r = await sweepWorktrees(repo, { git: slow });
    expect(r).toEqual({ removed: [], kept: [] });
    expect(existsSync(wt.path)).toBe(true);
    expect(git(repo, 'branch', '--list', wt.branch)).toContain(wt.branch);
    expect(existsSync(`${wt.path}.alive`)).toBe(true);
    expect(existsSync(`${wt.path}.sweeping`)).toBe(false);
    expect(existsSync(join(repo, '.huddle/worktrees/KEPT.md'))).toBe(false);
  });

  it('settles a worktree once when two sweeps race on it, with no error entry', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    alive(ID_A, 10 * 60_000);
    const [x, y] = await Promise.all([sweepWorktrees(repo), sweepWorktrees(repo)]);
    expect(x.removed.length + y.removed.length).toBe(1);
    expect(x.kept).toEqual([]);
    expect(y.kept).toEqual([]);
    expect(existsSync(wt.path)).toBe(false);
    expect(existsSync(`${wt.path}.sweeping`)).toBe(false);
    expect(existsSync(join(repo, '.huddle/worktrees/KEPT.md'))).toBe(false);
  });

  it('leaves a fresh .sweeping claim alone and reclaims a stale one', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(`${wt.path}.sweeping`, '1\n');
    // Another sweeper holds it now.
    expect(await sweepWorktrees(repo)).toEqual({ removed: [], kept: [] });
    expect(existsSync(wt.path)).toBe(true);
    // That sweeper died: the claim is older than the stale threshold.
    const r = await sweepWorktrees(repo, { now: Date.now() + 10 * 60_000 });
    expect(r.removed).toEqual([ID_A]);
    expect(existsSync(wt.path)).toBe(false);
    expect(existsSync(`${wt.path}.sweeping`)).toBe(false);
  });

  it('keeps a dead dirty worktree listed on every sweep', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(join(wt.path, 'new.txt'), 'work\n');
    alive(ID_A, 10 * 60_000);
    await sweepWorktrees(repo);
    expect(existsSync(`${wt.path}.sweeping`)).toBe(false);
    expect((await sweepWorktrees(repo)).kept).toHaveLength(1);
  });

  it('a resumed child clears a stale .sweeping marker with its first heartbeat', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    writeFileSync(`${wt.path}.sweeping`, '1\n');
    const stop = startHeartbeat(wt, ID_A, undefined, 1_000_000);
    expect(existsSync(`${wt.path}.sweeping`)).toBe(false);
    stop();
  });

  it('startHeartbeat writes the file and its stop removes it', async () => {
    makeRepo();
    const wt = (await createWorktree(repo, ID_A))!;
    const stop = startHeartbeat(wt, ID_A, undefined, 1_000_000);
    expect(existsSync(`${wt.path}.alive`)).toBe(true);
    stop();
    expect(existsSync(`${wt.path}.alive`)).toBe(false);
  });
});
