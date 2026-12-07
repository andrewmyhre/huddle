// IMM-3085 (spike): where the packaged harness finds the SDK's native CLI.
//
// From node_modules the SDK finds its own binary through import.meta.url. A
// single-file build (Bun compile, Node SEA) has no node_modules beside it, so
// the packaged harness names the binary itself: HUDDLE_CLAUDE_CLI, else a
// file called `claude` beside an executable called `huddle-harness`. Anywhere
// else this returns undefined and the SDK resolves its binary as before.

import { existsSync } from 'node:fs';
import { basename, dirname, join } from 'node:path';

export const CLAUDE_CLI_ENV = 'HUDDLE_CLAUDE_CLI';

export function packagedCli(env: NodeJS.ProcessEnv = process.env, execPath: string = process.execPath): string | undefined {
  const fromEnv = env[CLAUDE_CLI_ENV];
  if (fromEnv) return fromEnv;
  if (basename(execPath) !== 'huddle-harness') return undefined;
  const beside = join(dirname(execPath), 'claude');
  return existsSync(beside) ? beside : undefined;
}
