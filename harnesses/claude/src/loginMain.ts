// The harness's login mode (IMM-2961): HUDDLE_HARNESS_MODE=login, set only by
// the kube driver's claude-login launch. It dials the hub like a session
// does, runs the relay (login.ts) instead of an SDK session, sends the
// LoginUrl and one LoginResult, and exits: 0 when the sign-in (or sign-out)
// succeeded, 1 otherwise.

import { packagedCli } from './cliPath.js';
import { createRequire } from 'node:module';
import { create } from '@bufbuild/protobuf';
import type { Transport } from '@connectrpc/connect';
import { LoginResultSchema, SnapshotSchema } from './gen/huddle/harness/v1/harness_pb.js';
import { HubClient } from './hub.js';
import { startLogin, type LoginAction, type LoginOutcome } from './login.js';

export const MODE_ENV = 'HUDDLE_HARNESS_MODE';
export const ACTION_ENV = 'HUDDLE_LOGIN_ACTION';

/**
 * bundledCli is the CLI binary the SDK itself would run on this platform:
 * @anthropic-ai/claude-agent-sdk-linux-<arch>/claude, resolved from the SDK's
 * own package, as the SDK resolves it (glibc first; the image keeps only the
 * glibc build).
 */
export function bundledCli(): string {
  const packaged = packagedCli();
  if (packaged) return packaged;
  const sdk = createRequire(import.meta.url).resolve('@anthropic-ai/claude-agent-sdk');
  const req = createRequire(sdk);
  const arch = process.arch;
  for (const pkg of [`@anthropic-ai/claude-agent-sdk-linux-${arch}`, `@anthropic-ai/claude-agent-sdk-linux-${arch}-musl`]) {
    try {
      return req.resolve(`${pkg}/claude`);
    } catch {
      // try the next
    }
  }
  throw new Error(`no bundled Claude CLI for linux-${arch}`);
}

export interface LoginModeOptions {
  cliPath: string;
  env: NodeJS.ProcessEnv;
  /** Diagnostics to stderr; never given the code. */
  log: (line: string) => void;
  timeoutMs?: number;
  /** Tests inject a transport; default gRPC to HUDDLE_HUB_ADDR. */
  transport?: Transport;
  giveUpMs?: number;
  /** Lets a signal handler cancel the relay. */
  onRelay?: (cancel: (reason: string) => void) => void;
}

/** sendWhenLive retries send every 100ms until it goes or the deadline passes. */
async function sendWhenLive(send: () => boolean, ms: number): Promise<boolean> {
  for (const end = Date.now() + ms; Date.now() < end; ) {
    if (send()) return true;
    await new Promise((r) => setTimeout(r, 100));
  }
  return false;
}

/** runLoginMode runs one relay over the hub and returns the exit code. */
export async function runLoginMode(opts: LoginModeOptions): Promise<number> {
  const env = opts.env;
  const action: LoginAction = env[ACTION_ENV] === 'logout' ? 'logout' : 'login';
  let submit: (code: string) => boolean = () => false;
  const hub = new HubClient({
    addr: env.HUDDLE_HUB_ADDR ?? '',
    token: env.HUDDLE_HUB_TOKEN ?? '',
    launchId: env.HUDDLE_LAUNCH_ID ?? '',
    harnessId: env.HUDDLE_LAUNCH_ID ?? '',
    harnessVersion: '',
    hookNames: [],
    allowedTools: [],
    onPrompt: () => undefined,
    onSnapshotRequest: (r) => create(SnapshotSchema, { requestId: r.requestId }),
    onLoginCode: (c) => {
      // Only whether it was taken is logged.
      if (!submit(c.code)) opts.log('login: a code was refused (malformed, repeated, or not expected yet)');
    },
    transport: opts.transport,
    giveUpMs: opts.giveUpMs,
  });
  const hubDone = hub.run().catch((err: unknown) => {
    opts.log(`login: hub: ${err instanceof Error ? err.message : String(err)}`);
  });
  const relay = startLogin({
    cliPath: opts.cliPath,
    action,
    env,
    log: opts.log,
    timeoutMs: opts.timeoutMs,
    onUrl: (url) => {
      void sendWhenLive(() => hub.sendLoginUrl(url), 30_000).then((sent) => {
        if (!sent) relay.cancel('the sign-in address could not be sent to Huddle');
      });
    },
  });
  submit = relay.submitCode;
  opts.onRelay?.(relay.cancel);
  const outcome: LoginOutcome = await relay.done;
  await sendWhenLive(() => hub.sendLoginResult(create(LoginResultSchema, outcome)), 10_000);
  hub.close();
  await hubDone;
  return outcome.success ? 0 : 1;
}
