// The session's git branch, reported to the server (IMM-2952).
//
// The agent's workspace can change branch without any event the harness
// sees as a workspace change (git switch, git checkout -b), so the branch is
// read again after every tool call and turn as well as at start and on a
// WorkspaceChanged. A BranchReport is sent only when the branch differs from
// the one last sent, so a quiet session sends nothing and a busy one sends
// one message per change.

import { create } from '@bufbuild/protobuf';
import { BranchReportSchema, type AgentEvent, type BranchReport } from './gen/huddle/harness/v1/harness_pb.js';
import { execFile } from 'node:child_process';
import type { Git } from './worktree.js';

/** How long one branch read may take before it is abandoned (git killed). */
export const BRANCH_READ_TIMEOUT_MS = 5000;

/**
 * Git for branch reads: like worktree.ts's realGit but with a timeout that kills the process and REJECTS. A hung
 * git (a stuck NFS mount, a lock) must not look like "no branch": that would clear a real branch on the server.
 * The watcher treats a rejection as "could not read", reports it and leaves the last sent branch alone.
 */
export function branchGit(timeoutMs: number = BRANCH_READ_TIMEOUT_MS): Git {
  return (cwd, args) =>
    new Promise((resolve, reject) => {
      execFile(
        'git',
        ['-c', 'safe.directory=*', ...args],
        { cwd, timeout: timeoutMs, killSignal: 'SIGKILL', maxBuffer: 1024 * 1024, env: { ...process.env, GIT_TERMINAL_PROMPT: '0' } },
        (err, stdout, stderr) => {
          if (!err) return resolve({ code: 0, stdout: String(stdout), stderr: String(stderr) });
          const e = err as NodeJS.ErrnoException & { killed?: boolean; signal?: string };
          if (e.killed || e.signal === 'SIGKILL') return reject(new Error(`git ${args[0]} timed out after ${timeoutMs}ms`));
          resolve({ code: typeof e.code === 'number' ? e.code : null, stdout: String(stdout), stderr: String(stderr) || err.message });
        },
      );
    });
}

const REF_PREFIX = 'refs/heads/';

/**
 * The branch HEAD is on in dir, or '' when there is none worth reporting: not
 * a repository (or no git binary), an unborn branch (no commit yet, where
 * symbolic-ref still names the branch it will become) or a detached HEAD.
 * Never throws: none of those is an error.
 */
export async function readBranch(dir: string, git: Git = branchGit()): Promise<string> {
  const head = await git(dir, ['rev-parse', '--verify', '--quiet', 'HEAD']);
  if (head.code !== 0) return '';
  const ref = await git(dir, ['symbolic-ref', '--quiet', 'HEAD']);
  if (ref.code !== 0) return '';
  const name = ref.stdout.trim();
  return name.startsWith(REF_PREFIX) ? name.slice(REF_PREFIX.length) : '';
}

/** The agent events after which the branch may have changed. */
export function mayChangeBranch(ev: AgentEvent): boolean {
  const k = ev.kind.case;
  return k === 'toolFinished' || k === 'turnCompleted' || k === 'workspaceChanged';
}

export interface BranchWatcherOptions {
  git?: Git;
  /** Sends the report; false when there is no live stream, which leaves the branch unsent so the next check retries. */
  send: (r: BranchReport) => boolean;
  onError?: (err: Error) => void;
  /** A read that takes longer than this is abandoned (default BRANCH_READ_TIMEOUT_MS); a Git that never settles cannot hold a check. */
  timeoutMs?: number;
}

export class BranchWatcher {
  private cwd: string;
  private last: string | undefined;
  private running: Promise<void> | undefined;
  private again = false;

  constructor(
    workdir: string,
    private readonly opts: BranchWatcherOptions,
  ) {
    this.cwd = workdir;
  }

  /** True once a report (even an empty one) has reached a live stream. */
  get reported(): boolean {
    return this.last !== undefined;
  }

  /** Where the agent works now (a WorkspaceChanged cwd). */
  setCwd(dir: string): void {
    this.cwd = dir;
  }

  /** Feed every event the runner emits: reads the branch after the ones that can change it. */
  observe(ev: AgentEvent): void {
    if (ev.kind.case === 'workspaceChanged' && ev.kind.value.cwd !== '') this.setCwd(ev.kind.value.cwd);
    if (mayChangeBranch(ev)) void this.check();
  }

  /**
   * Read the branch and send it if it changed since the last send. A check
   * that arrives while one is reading runs once more after it, so the last
   * word is always from a read that started after the last trigger.
   */
  check(): Promise<void> {
    if (this.running) {
      this.again = true;
      return this.running;
    }
    this.running = (async () => {
      try {
        do {
          this.again = false;
          await this.once();
        } while (this.again);
      } finally {
        this.running = undefined;
      }
    })();
    return this.running;
  }

  /** The read, or a rejection when it has not settled in time: the check then ends and the next trigger tries again. */
  private withDeadline<T>(read: Promise<T>): Promise<T> {
    const ms = this.opts.timeoutMs ?? BRANCH_READ_TIMEOUT_MS;
    let timer: NodeJS.Timeout | undefined;
    const late = new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error(`branch read timed out after ${ms}ms`)), ms);
    });
    // The abandoned read may still reject later: that is not news.
    read.catch(() => undefined);
    return Promise.race([read, late]).finally(() => clearTimeout(timer));
  }

  /**
   * The runner's event sink with the watcher on the side: sends the event on, then observes it. The sink comes
   * first, so a branch read can never delay an event.
   */
  tap(sink: (ev: AgentEvent) => void): (ev: AgentEvent) => void {
    return (ev) => {
      sink(ev);
      this.observe(ev);
    };
  }

  /**
   * The start report: checks until a report has reached a live stream (the stream may not be up yet), giving up
   * after `attempts` tries. Never awaited by the session's start: it runs beside it, so a slow or hung git can
   * only delay the branch, never the session.
   */
  async reportAtStart(stopping: () => boolean, attempts = 50, waitMs = 100): Promise<void> {
    for (let i = 0; i < attempts && !stopping(); i++) {
      await this.check();
      if (this.reported) return;
      await new Promise((r) => setTimeout(r, waitMs));
    }
  }

  private async once(): Promise<void> {
    try {
      const branch = await this.withDeadline(readBranch(this.cwd, this.opts.git));
      if (branch === this.last) return;
      if (this.opts.send(create(BranchReportSchema, { branch }))) this.last = branch;
    } catch (err) {
      this.opts.onError?.(err instanceof Error ? err : new Error(String(err)));
    }
  }
}
