// The login relay (IMM-2961, spike IMM-2962): the harness's login mode runs
// Claude Code's own `claude auth login --claudeai` (or `auth logout`) and
// relays it. The CLI prints an authorize URL, which goes to Huddle as a
// LoginUrl; the user signs in at claude.ai and pastes the code#state shown on
// platform.claude.com/oauth/code/callback, which Huddle sends back as a
// LoginCode and this writes to the CLI's stdin. The PKCE verifier exists only
// in that one CLI process, so the process stays up from the URL to the code.
//
// The CLI keeps the credential in CLAUDE_SECURESTORAGE_CONFIG_DIR, the
// subscription's volume (the kube driver sets it), and the harness never
// reads it. The code is a one-time credential: it is written to the CLI's
// stdin and nowhere else, and it is scrubbed from anything that is reported.

import { spawn, type ChildProcess } from 'node:child_process';

/** What the CLI prints on a completed sign-in (spike IMM-2962, 2.1.322). */
export const LOGIN_SUCCESS_LINE = 'Login successful.';
/** The start of the CLI's failure line, e.g. `Login failed: connect ECONNREFUSED ...`. */
export const LOGIN_FAILED_PREFIX = 'Login failed:';
/** Hosts the authorize URL may be on. */
export const AUTHORIZE_HOSTS = ['claude.com', 'claude.ai'];
/** The code#state the callback page shows: two URL-safe tokens joined by #. */
const CODE_SHAPE = /^[A-Za-z0-9._~-]{1,2048}#[A-Za-z0-9._~-]{1,2048}$/;
/** The relay keeps at most this much of the CLI's output to search. */
const MAX_OUTPUT = 64 * 1024;
/** Default cap on the whole relay; the pod's own deadline is the same. */
export const DEFAULT_TIMEOUT_MS = 10 * 60 * 1000;

export type LoginAction = 'login' | 'logout';

export interface LoginOutcome {
  success: boolean;
  /** A short reason on failure, never the code. */
  error: string;
  accountEmail: string;
  organizationName: string;
}

/**
 * parseAuthorizeUrl finds the authorize URL in the CLI's output so far: the
 * first complete line's https URL on a Claude host whose path is an OAuth
 * authorize endpoint and which carries a state. A URL still being written (no
 * newline after it yet) is not taken.
 */
export function parseAuthorizeUrl(output: string): string | undefined {
  for (const m of output.matchAll(/(https:\/\/\S+)\r?\n/g)) {
    let u: URL;
    try {
      u = new URL(m[1]!);
    } catch {
      continue;
    }
    const host = u.hostname;
    const onClaude = AUTHORIZE_HOSTS.some((h) => host === h || host.endsWith(`.${h}`));
    if (onClaude && u.protocol === 'https:' && u.pathname.endsWith('/oauth/authorize') && u.searchParams.get('state')) {
      return m[1];
    }
  }
  return undefined;
}

/** validCode says whether s has the shape of a code#state. */
export function validCode(s: string): boolean {
  return CODE_SHAPE.test(s);
}

/** scrub replaces every given secret in s. */
export function scrub(s: string, secrets: readonly string[]): string {
  let out = s;
  for (const secret of secrets) if (secret) out = out.split(secret).join('[redacted]');
  return out;
}

/**
 * cliEnv is the env the CLI runs with: the harness's own less the hub token
 * and anything that would make the CLI authenticate some other way than its
 * secure storage (any ANTHROPIC_* variable and CLAUDE_CODE_OAUTH_TOKEN, which
 * the spike found win over a stored login).
 */
export function cliEnv(env: NodeJS.ProcessEnv): Record<string, string> {
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(env)) {
    if (v === undefined) continue;
    if (k === 'HUDDLE_HUB_TOKEN' || k === 'CLAUDE_CODE_OAUTH_TOKEN' || k.startsWith('ANTHROPIC_')) continue;
    out[k] = v;
  }
  return out;
}

export interface LoginOptions {
  /** The CLI binary (the SDK's bundled one; a fake in tests). */
  cliPath: string;
  action: LoginAction;
  /** The harness's env; cliEnv filters it. */
  env: NodeJS.ProcessEnv;
  /** Called once with the authorize URL. */
  onUrl: (url: string) => void;
  /** Diagnostics; never given the code. */
  log: (line: string) => void;
  timeoutMs?: number;
  /** How long `auth status --json` may take after a sign-in. */
  statusTimeoutMs?: number;
}

export interface LoginRelay {
  /** Writes a code#state to the CLI. False when it is malformed, already given, or the relay is not waiting for one. */
  submitCode(code: string): boolean;
  /** Ends the relay: the CLI is killed and done resolves with this failure. */
  cancel(reason: string): void;
  /** How the relay ended; it never rejects. */
  done: Promise<LoginOutcome>;
}

function failure(error: string): LoginOutcome {
  return { success: false, error, accountEmail: '', organizationName: '' };
}

/** startLogin runs one login or logout and relays it. */
export function startLogin(opts: LoginOptions): LoginRelay {
  const env = cliEnv(opts.env);
  const args = opts.action === 'logout' ? ['auth', 'logout'] : ['auth', 'login', '--claudeai'];
  const child = spawn(opts.cliPath, args, { env, stdio: ['pipe', 'pipe', 'pipe'] });
  const secrets: string[] = [];
  let output = '';
  let urlSent = false;
  let codeGiven = false;
  let ended = false;
  let settle: (o: LoginOutcome) => void = () => undefined;
  const done = new Promise<LoginOutcome>((resolve) => (settle = resolve));

  const finish = (o: LoginOutcome): void => {
    if (ended) return;
    ended = true;
    clearTimeout(timer);
    settle({ ...o, error: scrub(o.error, secrets) });
  };
  const kill = (): void => {
    if (child.exitCode === null && child.signalCode === null) child.kill('SIGKILL');
  };

  const timer = setTimeout(() => {
    opts.log('login: timed out');
    finish(failure('the sign-in timed out'));
    kill();
  }, opts.timeoutMs ?? DEFAULT_TIMEOUT_MS);
  timer.unref?.();

  const onData = (chunk: Buffer): void => {
    if (output.length < MAX_OUTPUT) output += chunk.toString('utf8');
    if (!urlSent && opts.action === 'login') {
      const url = parseAuthorizeUrl(output);
      if (url) {
        urlSent = true;
        opts.onUrl(url);
      }
    }
  };
  child.stdout?.on('data', onData);
  child.stderr?.on('data', onData);
  // A write after the CLI has gone fails with EPIPE; the exit reports it.
  child.stdin?.on('error', () => undefined);

  child.on('error', (err) => {
    opts.log(`login: the CLI could not start: ${err.message}`);
    finish(failure('the Claude CLI could not start'));
  });
  child.on('close', (code, signal) => {
    if (ended) return;
    if (opts.action === 'logout') {
      finish(code === 0 ? { success: true, error: '', accountEmail: '', organizationName: '' } : failure(`sign-out failed (exit ${code ?? signal})`));
      return;
    }
    if (code === 0 && output.includes(LOGIN_SUCCESS_LINE)) {
      void accountOf(opts.cliPath, env, opts.statusTimeoutMs ?? 30_000).then((acct) => finish({ success: true, error: '', ...acct }));
      return;
    }
    const line = output.split(/\r?\n/).find((l) => l.includes(LOGIN_FAILED_PREFIX));
    const reason = line ? line.slice(line.indexOf(LOGIN_FAILED_PREFIX)).trim() : `the Claude CLI exited (${code ?? signal}) without signing in`;
    opts.log(`login: ${scrub(reason, secrets)}`);
    finish(failure(reason));
  });

  return {
    submitCode(code: string): boolean {
      if (ended || codeGiven || !urlSent || !validCode(code)) return false;
      codeGiven = true;
      // The whole code, and each half long enough not to match ordinary
      // words (a real code and state are dozens of characters each).
      secrets.push(code, ...code.split('#').filter((p) => p.length >= 8));
      child.stdin?.write(`${code}\n`);
      return true;
    },
    cancel(reason: string): void {
      if (ended) return;
      finish(failure(reason));
      kill();
    },
    done,
  };
}

/**
 * accountOf reads the signed-in account from `claude auth status --json`
 * (email and orgName, both null until the CLI knows them). Anything it cannot
 * read is left empty: the sign-in itself has already succeeded.
 */
export function accountOf(cliPath: string, env: Record<string, string>, timeoutMs: number): Promise<{ accountEmail: string; organizationName: string }> {
  return new Promise((resolve) => {
    const empty = { accountEmail: '', organizationName: '' };
    let out = '';
    let child: ChildProcess;
    try {
      child = spawn(cliPath, ['auth', 'status', '--json'], { env, stdio: ['ignore', 'pipe', 'ignore'] });
    } catch {
      resolve(empty);
      return;
    }
    const timer = setTimeout(() => child.kill('SIGKILL'), timeoutMs);
    timer.unref?.();
    child.stdout?.on('data', (c: Buffer) => {
      if (out.length < MAX_OUTPUT) out += c.toString('utf8');
    });
    child.on('error', () => {
      clearTimeout(timer);
      resolve(empty);
    });
    child.on('close', () => {
      clearTimeout(timer);
      try {
        const s = JSON.parse(out) as { email?: unknown; orgName?: unknown };
        resolve({
          accountEmail: typeof s.email === 'string' ? s.email : '',
          organizationName: typeof s.orgName === 'string' ? s.orgName : '',
        });
      } catch {
        resolve(empty);
      }
    });
  });
}
