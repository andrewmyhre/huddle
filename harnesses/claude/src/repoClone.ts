// Clone the project's linked repositories into the session's repository
// workspace before the agent's first turn (IMM-3041).
//
// The server lists them in HUDDLE_REPO_CLONES, a JSON array of
// {repository, path} (path is /repos/<folder>). For each:
//
//   - the folder is missing or empty: `git clone`;
//   - the folder is already a clone of that repository (a resume or a restart
//     finds the session's own claim, IMM-3041): `git fetch` and nothing else,
//     so the working tree, the index and the checked-out branch are untouched
//     and unpushed commits stay where they are;
//   - the folder holds anything else: that repository fails, and nothing is
//     overwritten.
//
// A failure never stops the launch: it is reported (RepoCloneReport) and the
// agent starts. The token reaches git only through the process env the server
// set (GIT_CONFIG_* with an http.extraheader, IMM-3004), which git reads and
// never writes down: the URL cloned is plain https://github.com/<repo>.git,
// credential helpers are switched off for these commands, and a reason is
// scrubbed of tokens, credential URLs and Authorization headers before it is
// reported or logged.

import { execFile } from 'node:child_process';
import { existsSync, lstatSync, readdirSync, realpathSync, renameSync, rmSync } from 'node:fs';
import { create } from '@bufbuild/protobuf';
import { basename, dirname, join } from 'node:path';
import { RepoCloneReportSchema, type RepoCloneReport } from './gen/huddle/harness/v1/harness_pb.js';

export const REPO_CLONES_ENV = 'HUDDLE_REPO_CLONES';
export const REPOS_ROOT = '/repos';
export const GITHUB_BASE = 'https://github.com';

export interface RepoClone {
  repository: string;
  path: string;
}

export interface RepoCloneOptions {
  /** Runs git; the real one by default. */
  git?: RepoGit;
  /** Where repositories live; /repos. */
  root?: string;
  /** The host a repository is cloned from; https://github.com. */
  base?: string;
  /** Redacts the session's secret values from a message. */
  scrub?: (s: string) => string;
  log?: (line: string) => void;
  /** The time the clone phase as a whole may take before the rest are skipped (IMM-3043); REPO_CLONE_BUDGET_MS. */
  budgetMs?: number;
  /** The clock the budget reads; Date.now. */
  now?: () => number;
  /**
   * Called as each report is ready: a `cloning` one when a repository starts
   * (IMM-3043), then its final one. Awaited, so the caller can wait for the
   * stream. A throw is ignored.
   */
  onReport?: (r: RepoCloneReport) => void | Promise<void>;
}

export type RepoGit = (cwd: string, args: string[]) => Promise<{ code: number | null; stdout: string; stderr: string }>;

const CLONE_TIMEOUT_MS = 10 * 60 * 1000;
/** The whole clone phase's budget: repositories not started by then are skipped. */
export const REPO_CLONE_BUDGET_MS = 5 * 60 * 1000;
export const REPO_CLONE_SKIPPED = 'skipped, the clone budget ran out';
/** The reason a clone that replaced a leftover of an interrupted one carries (IMM-3044). */
export const REPO_CLONE_RETRIED = 'retried after an interrupted clone';
const repoRe = /^[A-Za-z0-9][A-Za-z0-9-]{0,99}\/[A-Za-z0-9._-]{1,100}$/;

/** Parses the env value. Entries that are not usable are named in ignored, never fatal. */
export function parseRepoClones(raw: string | undefined, root = REPOS_ROOT): { clones: RepoClone[]; ignored: string[] } {
  const out = { clones: [] as RepoClone[], ignored: [] as string[] };
  if (!raw || raw.trim() === '') return out;
  let list: unknown;
  try {
    list = JSON.parse(raw);
  } catch {
    out.ignored.push('(the whole value)');
    return out;
  }
  if (!Array.isArray(list)) {
    out.ignored.push('(the whole value)');
    return out;
  }
  const seen = new Set<string>();
  for (const e of list) {
    const r = (e as { repository?: unknown })?.repository;
    const p = (e as { path?: unknown })?.path;
    const ok =
      typeof r === 'string' && typeof p === 'string' && repoRe.test(r) && p.startsWith(root + '/') && !p.slice(root.length + 1).includes('/') &&
      !p.includes('..') && p.length > root.length + 1 && !p.slice(root.length + 1).startsWith('.') && !seen.has(p);
    if (!ok) {
      out.ignored.push(typeof r === 'string' ? r : '(entry)');
      continue;
    }
    seen.add(p);
    out.clones.push({ repository: r, path: p });
  }
  return out;
}

/** git with a time limit, no prompts and no credential helper. */
export const repoGit: RepoGit = (cwd, args) =>
  new Promise((resolve) => {
    execFile(
      'git',
      ['-c', 'safe.directory=*', '-c', 'credential.helper=', ...args],
      { cwd, maxBuffer: 16 * 1024 * 1024, timeout: CLONE_TIMEOUT_MS, env: { ...process.env, GIT_TERMINAL_PROMPT: '0' } },
      (err, stdout, stderr) => {
        if (err) {
          const code = typeof (err as unknown as { code?: unknown }).code === 'number' ? (err as unknown as { code: number }).code : null;
          resolve({ code, stdout: String(stdout), stderr: String(stderr) || err.message });
          return;
        }
        resolve({ code: 0, stdout: String(stdout), stderr: String(stderr) });
      },
    );
  });

/** What no reason may carry whatever the caller's scrubber knows. */
export function scrubReason(text: string, scrub?: (s: string) => string): string {
  let s = scrub ? scrub(text) : text;
  s = s
    .replace(/\b(ghs|ghp|gho|ghu|ghr|github_pat)_[A-Za-z0-9_]{10,}/g, '[redacted]')
    .replace(/(https?:\/\/)[^\s/@]+@/gi, '$1[redacted]@')
    .replace(/(authorization:\s*)\S+(\s+\S+)?/gi, '$1[redacted]')
    .replace(/x-access-token:\S+/gi, '[redacted]')
    .replace(/\s+/g, ' ')
    .trim();
  return s.length > 300 ? s.slice(0, 300) : s;
}

function sameRepo(url: string, repository: string, base: string): boolean {
  const want = `${base}/${repository}`.toLowerCase();
  const have = url.trim().toLowerCase().replace(/\.git$/, '');
  return have === want;
}

function report(c: RepoClone, status: string, reason = ''): RepoCloneReport {
  return create(RepoCloneReportSchema, { repository: c.repository, path: c.path, status, reason });
}

function isEmptyDir(path: string): boolean {
  try {
    return readdirSync(path).length === 0;
  } catch {
    return false;
  }
}

async function one(c: RepoClone, git: RepoGit, base: string, scrub?: (s: string) => string): Promise<RepoCloneReport> {
  const fail = (why: string) => report(c, 'failed', scrubReason(why, scrub));
  const url = `${base}/${c.repository}.git`;
  const parent = dirname(c.path);
  if (!existsSync(parent)) return fail('the repository workspace is not available (it could not be created, so /repos is not mounted)');
  let kind: 'missing' | 'empty' | 'other' = 'missing';
  if (existsSync(c.path) || safeLstat(c.path)) {
    const st = lstatSync(c.path);
    if (st.isSymbolicLink() || !st.isDirectory()) return fail('the folder holds something that is not a clone of this repository, so it was left alone');
    kind = isEmptyDir(c.path) ? 'empty' : 'other';
  }
  if (kind !== 'other') {
    // Clone beside the folder and rename on success (IMM-3044): a clone killed
    // half way (the timeout, the pod) leaves only the partial, never a folder
    // that looks like something else. A partial from an earlier launch is ours
    // by its name (a folder name never starts with a dot), so it is removed and
    // the clone retried.
    const partial = join(parent, `.${basename(c.path)}.partial`);
    const retried = safeLstat(partial);
    if (retried) rmSync(partial, { recursive: true, force: true });
    const r = await git(parent, ['clone', '--quiet', url, basename(partial)]);
    if (r.code !== 0) {
      rmSync(partial, { recursive: true, force: true });
      return fail(lastLines(r.stderr) || 'git clone failed');
    }
    try {
      renameSync(partial, c.path);
    } catch (err) {
      rmSync(partial, { recursive: true, force: true });
      return fail(`the clone could not be moved into place: ${err instanceof Error ? err.message : String(err)}`);
    }
    return report(c, 'cloned', retried ? REPO_CLONE_RETRIED : '');
  }
  // A folder with content: only an existing clone of this very repository is
  // fetched. Its own top level must be the folder (not an enclosing repo).
  const top = await git(c.path, ['rev-parse', '--show-toplevel']);
  let isTop = false;
  try {
    isTop = top.code === 0 && realpathSync(top.stdout.trim()) === realpathSync(c.path);
  } catch {
    isTop = false;
  }
  const origin = isTop ? await git(c.path, ['config', '--get', 'remote.origin.url']) : undefined;
  if (!origin || origin.code !== 0 || !sameRepo(origin.stdout, c.repository, base)) {
    return fail('the folder holds something that is not a clone of this repository, so it was left alone');
  }
  // fetch moves remote-tracking refs only: no checkout, merge or reset.
  const f = await git(c.path, ['fetch', '--quiet', 'origin']);
  if (f.code === 0) return report(c, 'updated');
  return fail(lastLines(f.stderr) || 'git fetch failed');
}

function safeLstat(p: string): boolean {
  try {
    lstatSync(p);
    return true;
  } catch {
    return false;
  }
}

function lastLines(stderr: string): string {
  const lines = stderr.split('\n').map((l) => l.trim()).filter((l) => l !== '');
  return lines.slice(-2).join(' ');
}

/**
 * Clones or fetches each repository in turn. Never throws: each outcome is a
 * report. A repository not started within the budget is reported failed and
 * skipped (IMM-3043); one already running is not cut short here (git's own
 * limit applies). onReport sees a `cloning` report as each repository starts
 * and its final one; the returned list holds the final ones only.
 */
export async function cloneRepos(clones: RepoClone[], opts: RepoCloneOptions = {}): Promise<RepoCloneReport[]> {
  const git = opts.git ?? repoGit;
  const base = (opts.base ?? GITHUB_BASE).replace(/\/+$/, '');
  const now = opts.now ?? Date.now;
  const budget = opts.budgetMs ?? REPO_CLONE_BUDGET_MS;
  const began = now();
  const out: RepoCloneReport[] = [];
  const emit = async (r: RepoCloneReport) => {
    try {
      await opts.onReport?.(r);
    } catch {
      // progress is best effort
    }
  };
  for (const c of clones) {
    let r: RepoCloneReport;
    if (now() - began >= budget) {
      r = report(c, 'failed', REPO_CLONE_SKIPPED);
    } else {
      await emit(report(c, 'cloning'));
      try {
        r = await one(c, git, base, opts.scrub);
      } catch (err) {
        r = report(c, 'failed', scrubReason(err instanceof Error ? err.message : String(err), opts.scrub));
      }
    }
    opts.log?.(`repository ${c.repository}: ${r.status}${r.reason ? ` (${r.reason})` : ''}`);
    out.push(r);
    await emit(r);
  }
  return out;
}

const sleep = (ms: number): Promise<void> => new Promise((r) => setTimeout(r, ms));

/** Sends one report once the stream is up (best effort, like reportSharedEarly). */
export async function sendRepoCloneReport(
  r: RepoCloneReport,
  send: (r: RepoCloneReport) => boolean,
  stopped: () => boolean,
  tries = 50,
  delayMs = 100,
): Promise<void> {
  for (let i = 0; i < tries && !stopped(); i++) {
    if (send(r)) return;
    await sleep(delayMs);
  }
}

const SAFE_BRANCH = /^[A-Za-z0-9._/-]{1,100}$/;

/** A failure reason as plain text for session.md: no backticks or newlines, capped. */
function plain(reason: string): string {
  return reason.replace(/[`\r\n]+/g, ' ').replace(/\s+/g, ' ').trim().slice(0, 300);
}

/** One linked repository as the agent should be told of it (IMM-3051): the clone's ACTUAL outcome. */
export interface RepoOutcome {
  repository: string;
  path: string;
  /** cloned, updated, failed or skipped (the budget ran out before it started). */
  status: 'cloned' | 'updated' | 'failed' | 'skipped';
  reason: string;
  /** The branch checked out, when it could be read. */
  branch?: string;
}

/** Whether the outcome left a usable clone on disk. */
export function repoUsable(o: RepoOutcome): boolean {
  return o.status === 'cloned' || o.status === 'updated';
}

/**
 * Turns the clone reports into outcomes, reading each usable clone's branch
 * (best effort: a git failure just leaves it out). Never throws.
 */
export async function describeRepos(reports: readonly RepoCloneReport[], git: RepoGit = repoGit): Promise<RepoOutcome[]> {
  const out: RepoOutcome[] = [];
  for (const r of reports) {
    const status: RepoOutcome['status'] =
      r.status === 'cloned' || r.status === 'updated' ? r.status : r.reason === REPO_CLONE_SKIPPED ? 'skipped' : 'failed';
    const o: RepoOutcome = { repository: r.repository, path: r.path, status, reason: r.reason };
    if (status === 'cloned' || status === 'updated') {
      try {
        const b = await git(r.path, ['rev-parse', '--abbrev-ref', 'HEAD']);
        const name = b.stdout.trim();
        // A branch name is repository-controlled text: only a plain one is kept.
        if (b.code === 0 && name !== 'HEAD' && SAFE_BRANCH.test(name)) o.branch = name;
      } catch {
        // the branch is a nicety
      }
    }
    out.push(o);
  }
  return out;
}

/** The "Repositories" section of session.md; '' when there are no outcomes. */
export function repoSection(outcomes: readonly RepoOutcome[]): string {
  if (outcomes.length === 0) return '';
  const lines = ['## Repositories', '', 'The project\'s linked GitHub repositories, as the launch actually cloned them. Work in these paths; do not clone them again.', ''];
  for (const o of outcomes) {
    const detail = o.status === 'failed' || o.status === 'skipped' ? `${o.status}${plain(o.reason) ? `: ${plain(o.reason)}` : ''}` : o.status === 'updated' ? 'updated (existing clone, fetched only)' : 'cloned';
    lines.push(`- \`${o.path}\`: ${o.repository}, ${detail}${o.branch ? `, branch \`${o.branch}\`` : ''}`);
  }
  return lines.join('\n');
}

/** The one system-prompt line; '' when no clone succeeded. Failures are named so the agent does not re-clone blindly. */
export function repoPromptLine(outcomes: readonly RepoOutcome[]): string {
  const ok = outcomes.filter(repoUsable);
  if (ok.length === 0) return '';
  let line = `Linked GitHub repositories are cloned under /repos: ${ok.map((o) => o.path).join(', ')}. See session.md.`;
  const bad = outcomes.filter((o) => !repoUsable(o));
  if (bad.length > 0) line += ` Not cloned (do not retry blindly): ${bad.map((o) => o.repository).join(', ')}; see session.md for why.`;
  return line;
}
