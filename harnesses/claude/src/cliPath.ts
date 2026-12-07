// IMM-3085 (spike): where the packaged harness finds the SDK's native CLI.
//
// From node_modules the SDK finds its own binary through import.meta.url. A
// single-file build (Bun compile, Node SEA) has no node_modules beside it, so
// the packaged harness names the binary itself: HUDDLE_CLAUDE_CLI, else a
// file called `claude` beside an executable called `huddle-harness`. Anywhere
// else this returns undefined and the SDK resolves its binary as before.
//
// Whatever is named is spawned with the harness's credentials, so it is
// validated and never silently replaced: a bad value throws CliPathError.

import { existsSync, realpathSync, statSync } from 'node:fs';
import { basename, dirname, isAbsolute, join, resolve, sep } from 'node:path';

export const CLAUDE_CLI_ENV = 'HUDDLE_CLAUDE_CLI';

// The read-only emptyDir the init container fills (epic IMM-3084). The env
// override must resolve under it, so a toolbox image cannot point the harness
// at a binary of its own.
export const HARNESS_PREFIX = '/harness/';

export class CliPathError extends Error {}

function under(real: string, dir: string): boolean {
  const base = dir.endsWith(sep) ? dir.slice(0, -1) : dir;
  return real.startsWith(base + sep);
}

function realOf(label: string, path: string): string {
  try {
    return realpathSync(path);
  } catch {
    throw new CliPathError(`${label} ${path} does not exist or cannot be resolved`);
  }
}

function requireExecutableFile(label: string, real: string): void {
  const st = statSync(real);
  if (!st.isFile()) throw new CliPathError(`${label} ${real} is not a regular file`);
  if ((st.mode & 0o111) === 0) throw new CliPathError(`${label} ${real} is not executable`);
}

export function packagedCli(
  env: NodeJS.ProcessEnv = process.env,
  execPath: string = process.execPath,
  prefix: string = HARNESS_PREFIX,
): string | undefined {
  const fromEnv = env[CLAUDE_CLI_ENV];
  if (fromEnv) {
    const label = CLAUDE_CLI_ENV;
    if (!isAbsolute(fromEnv)) throw new CliPathError(`${label} must be an absolute path, got ${fromEnv}`);
    const real = realOf(label, fromEnv);
    const root = existsSync(prefix) ? realpathSync(prefix) : resolve(prefix);
    if (!under(real, root)) throw new CliPathError(`${label} ${fromEnv} resolves to ${real}, outside ${prefix}`);
    requireExecutableFile(label, real);
    return real;
  }
  if (basename(execPath) !== 'huddle-harness') return undefined;
  const realDir = dirname(realOf('executable', execPath));
  const beside = join(realDir, 'claude');
  if (!existsSync(beside)) return undefined;
  const real = realOf('claude beside huddle-harness', beside);
  if (!under(real, realDir)) throw new CliPathError(`claude beside huddle-harness resolves to ${real}, outside ${realDir}`);
  requireExecutableFile('claude beside huddle-harness', real);
  return real;
}
