import { readFileSync } from 'node:fs';
import { execFileSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, realpathSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { create } from '@bufbuild/protobuf';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { BranchWatcher, branchGit, mayChangeBranch, readBranch } from './branch.js';
import { AgentEventSchema, type AgentEvent, type BranchReport } from './gen/huddle/harness/v1/harness_pb.js';
import { realGit, type Git } from './worktree.js';

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', ['-c', 'user.name=t', '-c', 'user.email=t@t', '-c', 'commit.gpgsign=false', ...args], { cwd, encoding: 'utf8' }).trim();
}

let root: string;
beforeEach(() => {
  root = realpathSync(mkdtempSync(join(tmpdir(), 'br-')));
});
afterEach(() => {
  rmSync(root, { recursive: true, force: true });
});

function commit(dir: string): string {
  writeFileSync(join(dir, 'a.txt'), String(Math.random()));
  git(dir, 'add', '.');
  git(dir, 'commit', '-q', '-m', 'c');
  return git(dir, 'rev-parse', 'HEAD');
}

const ev = (kind: AgentEvent['kind']): AgentEvent => create(AgentEventSchema, { kind });

describe('readBranch (real git)', () => {
  it('names the branch, keeping a slash in it', async () => {
    git(root, 'init', '-q', '-b', 'feat/x');
    commit(root);
    expect(await readBranch(root)).toBe('feat/x');
  });

  it('reads from a subfolder of the repository', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    mkdirSync(join(root, 'sub'));
    expect(await readBranch(join(root, 'sub'))).toBe('main');
  });

  it('is empty on an unborn branch, where symbolic-ref would still name main', async () => {
    git(root, 'init', '-q', '-b', 'main');
    // The control: git itself names the branch, so only the HEAD check hides it.
    expect(git(root, 'symbolic-ref', '--short', 'HEAD')).toBe('main');
    expect(await readBranch(root)).toBe('');
  });

  it('is empty on a detached HEAD', async () => {
    git(root, 'init', '-q', '-b', 'main');
    const sha = commit(root);
    git(root, 'checkout', '-q', '--detach', sha);
    expect(await readBranch(root)).toBe('');
  });

  it('is empty outside a repository and for a directory that does not exist', async () => {
    expect(await readBranch(root)).toBe('');
    expect(await readBranch(join(root, 'nope'))).toBe('');
  });

  it('is empty when git cannot be run (a git that exits with no code)', async () => {
    const noGit: Git = async () => ({ code: null, stdout: '', stderr: 'ENOENT' });
    expect(await readBranch(root, noGit)).toBe('');
  });

  it('is empty for a HEAD that is not under refs/heads', async () => {
    const odd: Git = async (_d, args) => ({ code: 0, stdout: args[0] === 'symbolic-ref' ? 'refs/remotes/x\n' : 'abc\n', stderr: '' });
    expect(await readBranch(root, odd)).toBe('');
  });
});

describe('mayChangeBranch', () => {
  it('is true for a finished tool, a completed turn and a workspace change only', () => {
    expect(mayChangeBranch(ev({ case: 'toolFinished', value: {} as never }))).toBe(true);
    expect(mayChangeBranch(ev({ case: 'turnCompleted', value: {} as never }))).toBe(true);
    expect(mayChangeBranch(ev({ case: 'workspaceChanged', value: {} as never }))).toBe(true);
    expect(mayChangeBranch(ev({ case: 'toolStarted', value: {} as never }))).toBe(false);
    expect(mayChangeBranch(ev({ case: 'message', value: {} as never }))).toBe(false);
  });
});

describe('BranchWatcher', () => {
  function watcher(dir: string, live = () => true) {
    const sent: string[] = [];
    const w = new BranchWatcher(dir, {
      git: realGit,
      send: (r: BranchReport) => {
        if (!live()) return false;
        sent.push(r.branch);
        return true;
      },
    });
    return { w, sent };
  }

  it('sends the branch once, then only when it changes', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    const { w, sent } = watcher(root);
    await w.check();
    await w.check();
    expect(sent).toEqual(['main']);
    git(root, 'checkout', '-q', '-b', 'feat/y');
    await w.check();
    await w.check();
    expect(sent).toEqual(['main', 'feat/y']);
  });

  it('sends an empty branch once when the workspace has none (not an error)', async () => {
    const { w, sent } = watcher(root);
    await w.check();
    await w.check();
    expect(sent).toEqual(['']);
    expect(w.reported).toBe(true);
  });

  it('sends an empty branch when HEAD goes detached, clearing the old one', async () => {
    git(root, 'init', '-q', '-b', 'main');
    const sha = commit(root);
    const { w, sent } = watcher(root);
    await w.check();
    git(root, 'checkout', '-q', '--detach', sha);
    await w.check();
    expect(sent).toEqual(['main', '']);
  });

  it('retries a branch the stream was not up for', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    let up = false;
    const { w, sent } = watcher(root, () => up);
    await w.check();
    expect(sent).toEqual([]);
    expect(w.reported).toBe(false);
    up = true;
    await w.check();
    expect(sent).toEqual(['main']);
  });

  it('observe reads after a finished tool and not after a started one', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    const { w, sent } = watcher(root);
    w.observe(ev({ case: 'toolStarted', value: {} as never }));
    await w.check();
    expect(sent).toEqual(['main']);
    git(root, 'checkout', '-q', '-b', 'feat/z');
    w.observe(ev({ case: 'toolStarted', value: {} as never }));
    await new Promise((r) => setTimeout(r, 150));
    expect(sent).toEqual(['main']);
    w.observe(ev({ case: 'toolFinished', value: {} as never }));
    await until(() => sent.length === 2);
    expect(sent).toEqual(['main', 'feat/z']);
  });

  it('follows a workspace change cwd, and ignores an empty cwd', async () => {
    const a = join(root, 'a');
    const b = join(root, 'b');
    mkdirSync(a);
    mkdirSync(b);
    git(a, 'init', '-q', '-b', 'one');
    commit(a);
    git(b, 'init', '-q', '-b', 'two');
    commit(b);
    const { w, sent } = watcher(a);
    await w.check();
    w.observe(ev({ case: 'workspaceChanged', value: { cwd: b, worktreePath: '' } as never }));
    await until(() => sent.length === 2);
    expect(sent).toEqual(['one', 'two']);
    // An empty cwd means "no change" on the wire: it must not move us to ''.
    w.observe(ev({ case: 'workspaceChanged', value: { cwd: '', worktreePath: '/x' } as never }));
    await new Promise((r) => setTimeout(r, 150));
    expect(sent).toEqual(['one', 'two']);
  });

  it('a check that arrives during a read runs again after it, so the last read follows the last trigger', async () => {
    let calls = 0;
    let release!: () => void;
    const gate = new Promise<void>((r) => (release = r));
    const slow: Git = async (_d, args) => {
      if (args[0] === 'rev-parse') {
        calls++;
        if (calls === 1) await gate;
        return { code: 0, stdout: 'abc\n', stderr: '' };
      }
      return { code: 0, stdout: calls === 1 ? 'refs/heads/old\n' : 'refs/heads/new\n', stderr: '' };
    };
    const sent: string[] = [];
    const w = new BranchWatcher(root, { git: slow, send: (r) => (sent.push(r.branch), true) });
    const first = w.check();
    const second = w.check();
    release();
    await Promise.all([first, second]);
    expect(sent).toEqual(['old', 'new']);
  });

  it('reports a failing read and keeps going', async () => {
    const errors: string[] = [];
    const boom: Git = async () => {
      throw new Error('boom');
    };
    const w = new BranchWatcher(root, { git: boom, send: () => true, onError: (e) => errors.push(e.message) });
    await w.check();
    expect(errors).toEqual(['boom']);
    expect(w.reported).toBe(false);
  });
});

async function until(f: () => boolean, ms = 4000): Promise<void> {
  const end = Date.now() + ms;
  while (!f()) {
    if (Date.now() > end) throw new Error('timed out');
    await new Promise((r) => setTimeout(r, 20));
  }
}

const never: Git = () => new Promise(() => undefined);
// An instant answer for a repository on main: a test with a short deadline must not depend on how fast a real git runs on a loaded host.
const fakeMain: Git = async (_d, args) => ({ code: 0, stdout: args[0] === 'symbolic-ref' ? 'refs/heads/main\n' : 'abc\n', stderr: '' });
const settles = (p: Promise<unknown>, ms = 2000): Promise<'settled' | 'hung'> =>
  Promise.race([p.then(() => 'settled' as const), new Promise<'hung'>((r) => setTimeout(() => r('hung'), ms))]);

describe('a git that never answers (IMM-2952 review)', () => {
  it('a check settles within its timeout, reports the failure, sends nothing and leaves the branch unsent', async () => {
    const errors: string[] = [];
    const sent: string[] = [];
    const w = new BranchWatcher(root, { git: never, timeoutMs: 50, send: (r) => (sent.push(r.branch), true), onError: (e) => errors.push(e.message) });
    expect(await settles(w.check())).toBe('settled');
    expect(errors).toEqual(['branch read timed out after 50ms']);
    expect(sent).toEqual([]);
    expect(w.reported).toBe(false);
  });

  it('does not clear a branch that was sent: a timed-out read is not "no branch"', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    const sent: string[] = [];
    let hang = false;
    const flaky: Git = (d, a) => (hang ? never(d, a) : fakeMain(d, a));
    const w = new BranchWatcher(root, { git: flaky, timeoutMs: 50, send: (r) => (sent.push(r.branch), true) });
    await w.check();
    hang = true;
    await w.check();
    expect(sent).toEqual(['main']);
  });

  it('running clears: a later check works again after a hung one', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    const sent: string[] = [];
    let hang = true;
    const flaky: Git = (d, a) => (hang ? never(d, a) : fakeMain(d, a));
    const w = new BranchWatcher(root, { git: flaky, timeoutMs: 50, send: (r) => (sent.push(r.branch), true) });
    expect(await settles(w.check())).toBe('settled');
    hang = false;
    expect(await settles(w.check())).toBe('settled');
    expect(sent).toEqual(['main']);
  });

  it('a check that arrives while a read hangs ends with it, not after the end of time', async () => {
    const w = new BranchWatcher(root, { git: never, timeoutMs: 50, send: () => true });
    const first = w.check();
    const second = w.check();
    expect(await settles(Promise.all([first, second]))).toBe('settled');
  });

  it('events reach the sink at once while a read hangs: the tap sends first and never waits for git', () => {
    const w = new BranchWatcher(root, { git: never, timeoutMs: 60000, send: () => true });
    const seen: string[] = [];
    const sink = w.tap((ev) => seen.push(ev.kind.case ?? ''));
    sink(ev({ case: 'toolFinished', value: {} as never }));
    sink(ev({ case: 'toolFinished', value: {} as never }));
    expect(seen).toEqual(['toolFinished', 'toolFinished']);
  });

  it('the tap hands the event to the sink before any git runs', () => {
    let gitCalls = 0;
    const spy: Git = (d, a) => (gitCalls++, never(d, a));
    const w = new BranchWatcher(root, { git: spy, timeoutMs: 60000, send: () => true });
    let callsWhenSinkRan = -1;
    w.tap(() => (callsWhenSinkRan = gitCalls))(ev({ case: 'toolFinished', value: {} as never }));
    expect(callsWhenSinkRan).toBe(0);
    expect(gitCalls).toBe(1);
  });

  it('the start report runs beside the session: it is a promise the caller can leave, and it gives up when stopping', async () => {
    const w = new BranchWatcher(root, { git: never, timeoutMs: 20, send: () => false });
    let stop = false;
    const p = w.reportAtStart(() => stop, 1000, 5);
    stop = true;
    expect(await settles(p)).toBe('settled');
    expect(w.reported).toBe(false);
  });

  it('the start report retries until a stream is up, then stops', async () => {
    git(root, 'init', '-q', '-b', 'main');
    commit(root);
    let up = 0;
    const sent: string[] = [];
    const w = new BranchWatcher(root, { send: (r) => (++up < 3 ? false : (sent.push(r.branch), true)) });
    await w.reportAtStart(() => false, 50, 5);
    expect(sent).toEqual(['main']);
    expect(up).toBe(3);
  });

  it('branchGit kills a real git that outlasts its timeout and rejects (not "no branch")', async () => {
    const bin = join(root, 'bin');
    mkdirSync(bin);
    writeFileSync(join(bin, 'git'), '#!/bin/sh\nexec sleep 30\n', { mode: 0o755 });
    const oldPath = process.env.PATH;
    process.env.PATH = `${bin}:${oldPath}`;
    try {
      const started = Date.now();
      const out = await Promise.race([branchGit(100)(root, ['status']).then(() => 'resolved', (e: Error) => e.message), new Promise((r) => setTimeout(() => r('hung'), 3000))]);
      expect(out).toBe('git status timed out after 100ms');
      expect(Date.now() - started).toBeLessThan(2500);
    } finally {
      process.env.PATH = oldPath;
    }
  });

  it('branchGit answers a real git, a failing one with its code, and no git binary with a null code', async () => {
    git(root, 'init', '-q', '-b', 'main');
    expect((await branchGit()(root, ['rev-parse', '--git-dir'])).code).toBe(0);
    expect((await branchGit()(root, ['rev-parse', '--verify', '--quiet', 'HEAD'])).code).toBe(1);
    const oldPath = process.env.PATH;
    process.env.PATH = join(root, 'nothing');
    try {
      expect((await branchGit()(root, ['status'])).code).toBeNull();
    } finally {
      process.env.PATH = oldPath;
    }
  });
});

// main.ts is the composition root and cannot run in a test. The behaviour is tested above on the watcher's own
// methods; what is pinned here, in its source, is only that main.ts uses them: the runner sink is tapped, and the
// start report is not awaited (an `await` here is what held a session's start behind a hung git).
describe('main.ts uses the watcher (IMM-2952)', () => {
  const src = readFileSync(join(__dirname, 'main.ts'), 'utf8');
  it('taps the runner sink and sends over the hub', () => {
    expect(src).toMatch(/branchWatcher\.tap\(\(ev\) => hubSend\(ev\)\)/);
    expect(src).toMatch(/hubBranch = \(r\) => hub\.sendBranchReport\(r\)/);
  });
  it('starts the start report without awaiting it', () => {
    expect(src).toMatch(/\n\s*void branchWatcher\.reportAtStart\(\(\) => stopping\);/);
    expect(src).not.toMatch(/await branchWatcher/);
  });
});
