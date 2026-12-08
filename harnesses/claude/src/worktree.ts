// A git worktree per dispatched child (IMM-2656, part of IMM-2650; design
// docs/design/subagent-pods.md, section 4).
//
// The child's own harness makes its worktree at start and settles it at the
// end, inside the child's pod, on the project's files claim that every pod of
// the project already mounts read-write. Nothing outside the pod is needed:
// no new cluster right, no server-side git, no init container.
//
//   - The server sets HUDDLE_WORKTREE_ID to the child's session id, only
//     for a dispatched child.
//   - If the workspace is a git repository with at least one commit, the
//     harness runs `git worktree add -b huddle/<id> <workspace>/.huddle/
//     worktrees/<id> <HEAD>` and the agent works there.
//   - If the workspace is inside a repository but not at its root (IMM-2935,
//     for example /workspace/huddle-go inside /workspace), the worktree is
//     made of the ENCLOSING repository, under that repository's own
//     .huddle/worktrees, and the child starts in the matching subfolder of
//     it. The earlier rule shared the workspace here, which left a child
//     that committed (IMM-2887's run did) committing in the parent's
//     checkout. The owner's decision to share still stands for the cases
//     where no worktree can be made (no repository, no commits, no git
//     binary, a bad id, or `worktree add` failing); but each of those is
//     now said out loud: onShared carries the reason so the harness can
//     tell the server, which raises a notice (worktree_shared), instead of
//     leaving it on stderr alone.
//   - At the end the worktree is removed only when it is clean: no
//     uncommitted or untracked files and no commits beyond its start. A
//     kept one is reported (WorktreeReport) so the server can say where the
//     work is.
//
//   - A child killed outright (OOM, node loss, SIGKILL) runs no cleanup
//     (IMM-2660). While it lives the child touches a heartbeat file,
//     .huddle/worktrees/<id>.alive, every HEARTBEAT_MS. Every harness start
//     sweeps the repository: a worktree whose heartbeat is older than
//     STALE_MS is dead and settled by the same rule as a normal end (clean:
//     removed with its branch; anything else kept). A worktree with no
//     heartbeat file (made by an older harness) is never touched, because
//     liveness cannot be told. Kept ones are listed in
//     .huddle/worktrees/KEPT.md and on stderr. A file needs no API call,
//     token or cluster right, and the claim is shared by every pod.
//
// The worktree's path and branch are keyed by the session id, so a
// resumed container of the same session finds and reuses the one it
// left. Several children of one project run `git worktree add` at the same
// time from different pods; git serialises them on lock files and the loser
// fails with a "could not lock" error, so the add is retried.

import { execFile } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync, readdirSync, realpathSync, rmSync, statSync, utimesSync, writeFileSync, appendFileSync } from 'node:fs';
import { create } from '@bufbuild/protobuf';
import { WorktreeReportSchema, type WorktreeReport } from './gen/huddle/harness/v1/harness_pb.js';
import { isAbsolute, join, relative, resolve } from 'node:path';

export const WORKTREE_ID_ENV = 'HUDDLE_WORKTREE_ID';
export const WORKTREE_DIR = '.huddle/worktrees';
export const BRANCH_PREFIX = 'huddle/';

/** What a git command did. code is null when git could not be run at all. */
export interface GitResult {
  code: number | null;
  stdout: string;
  stderr: string;
}
export type Git = (cwd: string, args: string[]) => Promise<GitResult>;

/** The real git. safe.directory=* because the claim's files belong to other uids. */
export const realGit: Git = (cwd, args) =>
  new Promise((resolveResult) => {
    execFile('git', ['-c', 'safe.directory=*', ...args], { cwd, maxBuffer: 16 * 1024 * 1024, env: { ...process.env, GIT_TERMINAL_PROMPT: '0' } }, (err, stdout, stderr) => {
      if (err) {
        const code = typeof (err as NodeJS.ErrnoException & { code?: unknown }).code === 'number' ? ((err as unknown as { code: number }).code) : null;
        resolveResult({ code, stdout: String(stdout), stderr: String(stderr) || err.message });
        return;
      }
      resolveResult({ code: 0, stdout: String(stdout), stderr: String(stderr) });
    });
  });

export interface Worktree {
  /** The root of the repository the worktree was made from (the workspace, or the repository enclosing it). */
  repo: string;
  /** The worktree's root directory. */
  path: string;
  /** The child's working directory: path, or the subfolder of it matching a workspace below the repository root. */
  cwd: string;
  branch: string;
  /** The commit it started at; empty when unknown (a resumed half-made one), which keeps it. */
  base: string;
}

export interface WorktreeOptions {
  git?: Git;
  /** Waits between retries of a locked add; tests shorten it. */
  retryDelayMs?: number;
  /** How many times the add is tried. */
  attempts?: number;
  onError?: (err: Error) => void;
  /** Called with the reason when createWorktree returns undefined, so it can be shown to the user. */
  onShared?: (reason: string) => void;
}

const ID_PATTERN = /^[0-9A-Za-z][0-9A-Za-z-]{7,63}$/;
const LOCK_PATTERN = /\.lock|could not lock|unable to create|another git process/i;

const sleep = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

/**
 * Make the child's worktree, or return undefined when the child should share
 * the workspace (not a repository, no commits, no git, a bad id, or the add
 * kept failing). A failure is reported, not thrown: the child still runs.
 */
export async function createWorktree(workspace: string, id: string, opts: WorktreeOptions = {}): Promise<Worktree | undefined> {
  const git = opts.git ?? realGit;
  const warn = opts.onError ?? (() => undefined);
  // notify false: logged only. The user is told only when the workspace IS a
  // repository and isolation failed, since only then can a child's commits
  // land in the parent's checkout.
  const shared = (reason: string, notify = true): undefined => {
    warn(new Error(`worktree: ${reason}; the child shares the workspace`));
    if (notify) opts.onShared?.(reason);
    return undefined;
  };
  // A bad id is a harness bug, not something to tell the user.
  if (!ID_PATTERN.test(id)) return shared(`${WORKTREE_ID_ENV} is not a conversation id`, false);
  const topRes = await git(workspace, ['rev-parse', '--show-toplevel']);
  if (topRes.code !== 0) {
    // Not a repository (or no git binary): the owner's decision is to share.
    // Not known to be a repository, so no user notice: there is nothing to corrupt.
    return shared(topRes.code === null ? 'git could not be run' : 'the workspace is not a git repository', false);
  }
  // The repository's root: the workspace itself, or the repository enclosing it.
  const repo = topRes.stdout.trim();
  const sub = subPath(repo, workspace);
  const headRes = await git(repo, ['rev-parse', '--verify', 'HEAD']);
  if (headRes.code !== 0) {
    return shared('the repository has no commits');
  }
  const branch = BRANCH_PREFIX + id;
  const path = join(repo, WORKTREE_DIR, id);

  // A resumed container of the same session: the worktree is still there.
  if (existsSync(join(path, '.git'))) {
    // A half-made one (no recorded start) is reused with an unknown start,
    // which settleWorktree always keeps: nothing is orphaned or deleted.
    const base = await readBase(git, path);
    if (!base) warn(new Error(`worktree: ${path} has no recorded start commit; it will be kept at the end`));
    return { repo, path, cwd: cwdIn(path, sub, warn), branch, base: base ?? '' };
  }

  const base = headRes.stdout.trim();
  await hideFromParent(git, repo, warn);
  const exists = (await git(repo, ['rev-parse', '--verify', '--quiet', `refs/heads/${branch}`])).code === 0;
  const args = exists ? ['worktree', 'add', path, branch] : ['worktree', 'add', '-b', branch, path, base];
  const attempts = opts.attempts ?? 6;
  const delay = opts.retryDelayMs ?? 150;
  let last = '';
  for (let i = 0; i < attempts; i++) {
    const r = await git(repo, args);
    if (r.code === 0) {
      // A branch left by an earlier container has an unknown start: kept.
      if (!exists) await writeBase(git, path, base);
      return { repo, path, cwd: cwdIn(path, sub, warn), branch, base: exists ? ((await readBase(git, path)) ?? '') : base };
    }
    last = (r.stderr || r.stdout).trim();
    if (!LOCK_PATTERN.test(last)) break;
    // The lock is another pod's add in flight: wait a jittered, growing time.
    await sleep(delay * (i + 1) + Math.floor(Math.random() * delay));
  }
  return shared(`could not create ${path}: ${last}`);
}

/**
 * Send the early "shared" report carrying the reason, once the stream is up
 * (IMM-2935). Best effort: it retries while the stream is not up, and gives
 * up when asked to stop. An empty reason sends nothing.
 */
export async function reportSharedEarly(
  reason: string,
  send: (r: WorktreeReport) => boolean,
  stopped: () => boolean,
  tries = 50,
  delayMs = 100,
): Promise<boolean> {
  if (!reason) return false;
  const msg = create(WorktreeReportSchema, { state: 'shared', error: reason });
  for (let i = 0; i < tries && !stopped(); i++) {
    if (send(msg)) return true;
    await sleep(delayMs);
  }
  return false;
}

/** The workspace's path below the repository root ('' when it is the root). */
function subPath(repo: string, workspace: string): string {
  let rel: string;
  try {
    rel = relative(realpathSync(repo), realpathSync(workspace));
  } catch {
    rel = relative(resolve(repo), resolve(workspace));
  }
  return rel.startsWith('..') || isAbsolute(rel) ? '' : rel;
}

/**
 * The child's directory in its worktree: the one matching the workspace's
 * place in the repository. A folder git does not track (ignored, or never
 * committed) is not in the worktree; the child then starts at its root.
 */
function cwdIn(path: string, sub: string, warn: (e: Error) => void): string {
  if (sub === '') return path;
  const dir = join(path, sub);
  if (existsSync(dir)) return dir;
  warn(new Error(`worktree: ${sub} is not in the repository's HEAD, so the child starts at the worktree's root`));
  return path;
}

/** What settleWorktree did. A removed worktree has nothing to report. */
export type Settled = { removed: true } | { removed: false; path: string; branch: string; head: string; hasCommits: boolean; dirty: boolean; error: string };

/**
 * End the child's worktree: remove it when it is clean, keep it otherwise.
 * Clean means no uncommitted or untracked files and no commits past the
 * start. Anything it cannot establish keeps the worktree, so work is never
 * thrown away on a guess.
 */
export async function settleWorktree(wt: Worktree, opts: WorktreeOptions = {}): Promise<Settled> {
  const git = opts.git ?? realGit;
  const kept = (head: string, hasCommits: boolean, dirty: boolean, error: string): Settled => ({
    removed: false, path: wt.path, branch: wt.branch, head, hasCommits, dirty, error,
  });
  const status = await git(wt.path, ['status', '--porcelain', '--untracked-files=all']);
  if (status.code !== 0) return kept('', false, false, `could not read the worktree's status: ${(status.stderr || 'git failed').trim()}`);
  const dirty = status.stdout.trim() !== '';
  const headRes = await git(wt.path, ['rev-parse', '--verify', 'HEAD']);
  const head = headRes.code === 0 ? headRes.stdout.trim() : '';
  if (!head) return kept('', false, dirty, 'could not read the worktree head');
  if (!wt.base) return kept(head, false, dirty, 'its start commit is unknown, so it cannot be told whether it holds new commits');
  const hasCommits = head !== wt.base;
  if (dirty || hasCommits) return kept(head, hasCommits, dirty, '');
  // Ignored files are not changes to git but may be work (a .env, a local
  // database); only regenerable folders may go with the worktree.
  const ign = await git(wt.path, ['status', '--porcelain', '--ignored=matching', '--untracked-files=all']);
  if (ign.code !== 0) return kept(head, false, false, `could not list ignored files: ${(ign.stderr || 'git failed').trim()}`);
  const precious = ign.stdout.split('\n').filter((l) => l.startsWith('!! ')).map((l) => l.slice(3).replace(/^"|"$/g, '')).filter((p) => !isRegenerable(p));
  if (precious.length > 0) {
    const eg = precious.slice(0, 3).join(', ') + (precious.length > 3 ? `, and ${precious.length - 3} more` : '');
    return kept(head, false, false, `holds ignored files: ${eg}`);
  }
  const rm = await git(wt.repo, ['worktree', 'remove', wt.path]);
  if (rm.code !== 0) return kept(head, false, false, `could not remove the worktree: ${(rm.stderr || 'git failed').trim()}`);
  // The branch holds nothing the main one lacks: drop it with the tree.
  await git(wt.repo, ['branch', '-D', wt.branch]);
  return { removed: true };
}

/** Folders a build or install recreates; ignored files under them may be deleted. */
export const REGENERABLE_DIRS = ['node_modules', '.cache', 'dist', 'build', 'target', '__pycache__', '.venv'];

function isRegenerable(path: string): boolean {
  return path.split('/').some((seg) => REGENERABLE_DIRS.includes(seg));
}

/** Keep .huddle/ out of the parent's `git status`, in the clone's own exclude file. */
async function hideFromParent(git: Git, repo: string, warn: (e: Error) => void): Promise<void> {
  try {
    const r = await git(repo, ['rev-parse', '--git-path', 'info/exclude']);
    if (r.code !== 0) return;
    const file = resolve(repo, r.stdout.trim());
    const entry = '/.huddle/';
    const have = existsSync(file) ? readFileSync(file, 'utf8') : '';
    if (have.split('\n').includes(entry)) return;
    mkdirSync(resolve(file, '..'), { recursive: true });
    appendFileSync(file, (have === '' || have.endsWith('\n') ? '' : '\n') + entry + '\n');
  } catch (err) {
    warn(err instanceof Error ? err : new Error(String(err)));
  }
}

async function writeBase(git: Git, path: string, base: string): Promise<void> {
  const dir = await git(path, ['rev-parse', '--absolute-git-dir']);
  if (dir.code === 0) writeFileSync(join(dir.stdout.trim(), 'huddle-base'), base + '\n');
}

async function readBase(git: Git, path: string): Promise<string | undefined> {
  const dir = await git(path, ['rev-parse', '--absolute-git-dir']);
  if (dir.code !== 0) return undefined;
  try {
    return readFileSync(join(dir.stdout.trim(), 'huddle-base'), 'utf8').trim() || undefined;
  } catch {
    return undefined;
  }
}

/**
 * The end of a child's run, however it ended (finished, stopped, failed):
 * settle the worktree and send what became of it (removed or kept). Never throws:
 * the child's exit must not wait on, or fail from, its worktree.
 */
export async function endWorktree(
  wt: Worktree,
  send: (settled: Settled) => void,
  opts: WorktreeOptions = {},
): Promise<Settled | undefined> {
  try {
    const settled = await settleWorktree(wt, opts);
    send(settled);
    return settled;
  } catch (err) {
    opts.onError?.(err instanceof Error ? err : new Error(String(err)));
    return undefined;
  }
}

export const HEARTBEAT_MS = 30_000;
/** A heartbeat older than this means the child is dead (six missed beats). */
export const STALE_MS = 180_000;
export const KEPT_FILE = 'KEPT.md';

const heartbeatFile = (wt: Pick<Worktree, 'repo'>, id: string): string => join(wt.repo, WORKTREE_DIR, `${id}.alive`);

/**
 * Keep the child's heartbeat fresh until the returned stop function is
 * called, which also removes the file (a clean end leaves no trace). Best
 * effort: a failure to write is reported once and never thrown.
 */
export function startHeartbeat(wt: Worktree, id: string, onError?: (e: Error) => void, intervalMs = HEARTBEAT_MS): () => void {
  const file = heartbeatFile(wt, id);
  let warned = false;
  const beat = (): void => {
    try {
      mkdirSync(resolve(file, '..'), { recursive: true });
      if (existsSync(file)) {
        const now = new Date();
        utimesSync(file, now, now);
      } else {
        writeFileSync(file, `${process.pid}\n`);
      }
    } catch (err) {
      if (!warned) onError?.(err instanceof Error ? err : new Error(String(err)));
      warned = true;
    }
  };
  beat();
  const timer = setInterval(beat, intervalMs);
  timer.unref();
  return () => {
    clearInterval(timer);
    try {
      rmSync(file, { force: true });
    } catch {
      // Left behind it goes stale, which the sweep handles.
    }
  };
}

export interface SweepOptions extends WorktreeOptions {
  /** The current time in ms; tests set it. */
  now?: number;
  staleMs?: number;
  /** This session's own worktree id, never swept. */
  selfId?: string;
}

export interface SweepResult {
  removed: string[];
  kept: Array<{ id: string; path: string; branch: string; reason: string }>;
}

/**
 * Remove the worktrees of dead children (see the header). Never throws;
 * returns what it did. A live child's worktree, and one with no heartbeat
 * file, is left alone and not listed.
 */
export async function sweepWorktrees(workspace: string, opts: SweepOptions = {}): Promise<SweepResult> {
  const result: SweepResult = { removed: [], kept: [] };
  const git = opts.git ?? realGit;
  const warn = opts.onError ?? (() => undefined);
  try {
    const top = await git(workspace, ['rev-parse', '--show-toplevel']);
    if (top.code !== 0) return result;
    const repo = top.stdout.trim();
    const dir = join(repo, WORKTREE_DIR);
    if (!existsSync(dir)) return result;
    // Forget worktrees whose directory is already gone.
    await git(repo, ['worktree', 'prune']);
    const now = opts.now ?? Date.now();
    const stale = opts.staleMs ?? STALE_MS;
    for (const id of readdirSync(dir)) {
      if (id === opts.selfId || !ID_PATTERN.test(id)) continue;
      const path = join(dir, id);
      const alive = `${path}.alive`;
      try {
        if (!statSync(path).isDirectory() || !existsSync(join(path, '.git'))) continue;
        if (!existsSync(alive)) continue; // unknown liveness: never touch
        if (now - statSync(alive).mtimeMs < stale) continue; // live
      } catch {
        continue;
      }
      const branch = BRANCH_PREFIX + id;
      const base = (await readBase(git, path)) ?? '';
      const s = await settleWorktree({ repo, path, cwd: path, branch, base }, opts);
      if (s.removed) {
        result.removed.push(id);
        rmSync(alive, { force: true });
        continue;
      }
      const why = [s.dirty ? 'uncommitted changes' : '', s.hasCommits ? 'commits past its start' : '', s.error].filter(Boolean).join('; ');
      result.kept.push({ id, path, branch, reason: why || 'kept' });
    }
    writeKept(dir, result.kept, warn);
  } catch (err) {
    warn(err instanceof Error ? err : new Error(String(err)));
  }
  return result;
}

/** The user-visible list of worktrees a dead child left: rewritten each sweep, removed when empty. */
function writeKept(dir: string, kept: SweepResult['kept'], warn: (e: Error) => void): void {
  const file = join(dir, KEPT_FILE);
  try {
    if (kept.length === 0) {
      rmSync(file, { force: true });
      return;
    }
    const lines = ['# Worktrees kept from sub-agents that ended without cleanup', '', 'Each holds work the sweep would not delete. Merge or discard it, then run `git worktree remove --force <path>`.', ''];
    for (const k of kept) lines.push(`- \`${k.path}\` on branch \`${k.branch}\`: ${k.reason}`);
    writeFileSync(file, lines.join('\n') + '\n');
  } catch (err) {
    warn(err instanceof Error ? err : new Error(String(err)));
  }
}
