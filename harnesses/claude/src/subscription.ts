// A session on the user's own Claude subscription (IMM-2958, epic IMM-2955).
//
// The login lives in a volume the pod mounts, and the CLI reads and refreshes
// it itself through CLAUDE_SECURESTORAGE_CONFIG_DIR. This file holds the two
// rules that make that safe in the harness:
//
//   - the SDK subprocess's env (sdkEnv). For a subscription launch it carries
//     the credential store and NONE of the variables that would take
//     precedence over the login (an API key, a base URL, an auth or OAuth
//     token, a cloud-provider switch): no fallback to a key, ever. A
//     subscription launch with no credential store is refused outright rather
//     than started on whatever the CLI would then find.
//   - the account's email and organization. A login makes the CLI keep
//     oauthAccount in its global config, $CLAUDE_CONFIG_DIR/.claude.json, and
//     that directory is the project's shared sessions volume, so the file is
//     readable by everyone in the project. The login pod keeps its own copy in
//     a throwaway directory, but whether a session pod's CLI writes one is
//     only inferred (spike IMM-2962, not run against the CLI here), so the
//     harness removes the key at start, on a timer and at exit
//     (scrubAccountMetadata) instead of leaving it to chance.

import { mkdirSync, readFileSync, renameSync, rmdirSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

/** HUDDLE_PROVIDER of a launch on a subscription (server.subscriptionHarnessProvider). */
export const SUBSCRIPTION_PROVIDER = 'subscription';
/** The CLI's credential store: the subscription's volume. */
export const SECURE_STORAGE_ENV = 'CLAUDE_SECURESTORAGE_CONFIG_DIR';

// Variables the SDK subprocess must not see: the hub token is Huddle's, not
// the agent's. A provider launch authenticates with an API key and is never
// given a subscription token, so CLAUDE_CODE_OAUTH_TOKEN is withheld from it.
// A subscription launch (IMM-2958) authenticates with the login in its mounted
// credential store instead, which Claude Code reads and refreshes itself; it
// gets no token variable either, and sdkEnv drops its API key and base URL too.
const WITHHELD_ENV = ['HUDDLE_HUB_TOKEN', 'CLAUDE_CODE_OAUTH_TOKEN'];

/**
 * Whether name would take precedence over a subscription's login, or send the
 * CLI elsewhere, by pattern (runtime.SubscriptionEnvWithheld on the Go side:
 * both read harness/runtime/testdata/subscription-env.json in their tests).
 */
export function subscriptionWithheld(name: string): boolean {
  return (
    name.startsWith('ANTHROPIC_') ||
    name.startsWith('CLAUDE_CODE_USE_') ||
    name.startsWith('CLAUDE_CODE_OAUTH_') ||
    (name.startsWith('CLAUDE_CODE_SKIP_') && name.endsWith('_AUTH')) ||
    name === 'AWS_BEARER_TOKEN_BEDROCK'
  );
}

/** Whether this launch runs on a subscription (HUDDLE_PROVIDER=subscription). */
export function isSubscriptionLaunch(env: NodeJS.ProcessEnv = process.env): boolean {
  return env['HUDDLE_PROVIDER'] === SUBSCRIPTION_PROVIDER;
}

/**
 * The env of the SDK subprocess: the process env less what it must not see.
 * Everything else (PATH, HOME, CLAUDE_CONFIG_DIR, CLAUDE_SECURESTORAGE_CONFIG_DIR)
 * passes through. A subscription launch also loses every variable that would
 * take precedence over the login, and is refused with no credential store.
 */
export function sdkEnv(env: NodeJS.ProcessEnv = process.env): Record<string, string | undefined> {
  const out: Record<string, string | undefined> = { ...env };
  for (const name of WITHHELD_ENV) delete out[name];
  if (isSubscriptionLaunch(env)) {
    if (!env[SECURE_STORAGE_ENV]) {
      throw new Error(`a subscription launch needs ${SECURE_STORAGE_ENV}: refusing to start without its login`);
    }
    for (const name of Object.keys(out)) if (subscriptionWithheld(name)) delete out[name];
  }
  return out;
}

const CONFIG_FILE = '.claude.json';
const LOCK_TRIES = 6;
const LOCK_WAIT_MS = 50;

/** Sleeps ms on this thread (the scrub is synchronous so it cannot interleave with itself). */
function pause(ms: number): void {
  Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, ms);
}

/**
 * Takes the CLI's own lock on its config file. The bundled CLI (0.3.322) writes
 * .claude.json under proper-lockfile with lockfilePath `<file>.lock`, a
 * directory made with mkdir, so taking the same directory keeps this out of its
 * writes. Another holder is waited for briefly (LOCK_TRIES x LOCK_WAIT_MS); one
 * that stays is not broken, and the scrub is skipped until its next turn.
 * Returns the release function, or undefined when the lock was not taken.
 */
function lockConfig(path: string): (() => void) | undefined {
  const lock = `${path}.lock`;
  for (let i = 0; i < LOCK_TRIES; i++) {
    try {
      mkdirSync(lock);
      return () => {
        try {
          rmdirSync(lock);
        } catch {
          // The CLI's own stale-lock handling may have removed it.
        }
      };
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code !== 'EEXIST') return undefined;
      pause(LOCK_WAIT_MS);
    }
  }
  return undefined;
}

/**
 * Removes oauthAccount from $configDir/.claude.json. True when it was there and
 * has been removed. A missing, unreadable or unparseable file, or one with no
 * such key, is left exactly as it is (false): this never creates or repairs
 * the file. It takes the CLI's lock on the file (lockConfig), and before the
 * rename re-reads the file and gives up if it changed since it was read, so it
 * cannot overwrite a write it did not see. The write is a rename of a copy, so
 * a reader sees the old file or the new one, never half of one.
 *
 * Residual window: a CLI that writes without the lock (a version that changed
 * how it locks), or one that writes between the final comparison and the
 * rename, can still have its write replaced by this file's, and the account may
 * be on disk for up to SCRUB_EVERY_MS after a write. That is why the scrub
 * repeats, and why this narrows the exposure and does not close it.
 */
export function scrubAccountMetadata(
  configDir: string,
  onError: (err: unknown) => void = () => undefined,
  /** A test seam: runs after the copy is written and before the final comparison. */
  beforeCompare: () => void = () => undefined,
): boolean {
  const path = join(configDir, CONFIG_FILE);
  const peek = (): string | undefined => {
    try {
      return readFileSync(path, 'utf8');
    } catch (err) {
      if ((err as NodeJS.ErrnoException).code !== 'ENOENT') onError(err);
      return undefined;
    }
  };
  const has = (text: string): boolean => {
    try {
      const doc: unknown = JSON.parse(text);
      return typeof doc === 'object' && doc !== null && !Array.isArray(doc) && 'oauthAccount' in doc;
    } catch {
      return false;
    }
  };
  // Cheap look first: the common case is no account and no lock taken.
  const first = peek();
  if (first === undefined || !has(first)) return false;
  const release = lockConfig(path);
  if (!release) return false;
  const tmp = `${path}.huddle-scrub.${process.pid}`;
  try {
    const text = peek();
    if (text === undefined || !has(text)) return false;
    const doc = JSON.parse(text) as Record<string, unknown>;
    delete doc['oauthAccount'];
    const mode = statSync(path).mode & 0o777;
    writeFileSync(tmp, JSON.stringify(doc, null, 2), { mode });
    beforeCompare();
    if (peek() !== text) {
      // Written to since it was read: this pass would replace that write.
      rmSync(tmp, { force: true });
      return false;
    }
    renameSync(tmp, path);
    return true;
  } catch (err) {
    onError(err);
    rmSync(tmp, { force: true });
    return false;
  } finally {
    release();
  }
}

/** How often a running session's config is scrubbed. */
export const SCRUB_EVERY_MS = 30_000;

/**
 * Starts scrubbing the account out of the shared config for a subscription
 * launch: now, then every SCRUB_EVERY_MS. The returned function stops the timer
 * and scrubs one last time; it is a no-op for any other launch.
 */
export function startAccountScrub(
  env: NodeJS.ProcessEnv,
  configDir: string | undefined,
  onError: (err: unknown) => void,
): () => void {
  if (!isSubscriptionLaunch(env) || !configDir) return () => undefined;
  scrubAccountMetadata(configDir, onError);
  const timer = setInterval(() => scrubAccountMetadata(configDir, onError), SCRUB_EVERY_MS);
  timer.unref();
  return () => {
    clearInterval(timer);
    scrubAccountMetadata(configDir, onError);
  };
}

/**
 * The permission rules that keep the SDK's file tools (Read, Grep, Glob) out of
 * the credential store of a subscription launch, as Options.settings
 * permissions.deny entries. A path rule starting // is absolute. This stops the
 * model's file tools and nothing else: the agent can still read the store with
 * Bash, so the credential is reachable by the agent and by anyone who steers it
 * (a participant the owner shared the session with, a prompt injection).
 * Empty for a launch on a provider.
 */
export function subscriptionDenyRules(env: Record<string, string | undefined>): string[] {
  if (env['HUDDLE_PROVIDER'] !== SUBSCRIPTION_PROVIDER) return [];
  const dir = env[SECURE_STORAGE_ENV];
  if (!dir || !dir.startsWith('/')) return [];
  const root = `/${dir.replace(/\/+$/, '')}`;
  const out: string[] = [];
  for (const tool of ['Read', 'Grep', 'Glob']) out.push(`${tool}(${root})`, `${tool}(${root}/**)`);
  return out;
}
