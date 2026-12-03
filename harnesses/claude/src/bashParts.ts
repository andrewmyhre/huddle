import { realpathSync } from 'node:fs';
import { isAbsolute, join, normalize, sep } from 'node:path';

/**
 * Compound Bash commands by parts (IMM-2580, owner decision 2026-11-21).
 *
 * A command joined with `&&`, `||`, `;` or a newline is allowed by project
 * rules only when EVERY part is allowed. runner.ts's bashAllowedByRules does
 * the matching; this file holds the two pieces that do not depend on rules:
 * cutting the command and judging a `cd` part. Huddle's server has a twin
 * (server/compoundrules.go) and server/testdata/rule_gate.json holds the
 * shared cases that keep the two equal.
 *
 * Quotes are deliberately not parsed. The command is cut at every literal
 * separator, quoted or not, and each piece must then pass the single-command
 * rule match, which refuses `| & ; $ ( ) { } < > \` and a backtick
 * anywhere. A pipe, substitution, redirect, subshell, background `&` or
 * escape in the command therefore leaves some part unmatched, and the whole
 * command is asked about. Cutting inside a quote only makes a part stricter
 * than the shell's own view of it.
 */

/** `&&` and `||` are tried before the single characters they contain. */
const COMPOUND_SPLIT = /&&|\|\||;|\r\n|\n|\r/;

/** The command's non-empty, trimmed parts. */
export function splitCompound(command: string): string[] {
  return command
    .split(COMPOUND_SPLIT)
    .map((p) => p.trim())
    .filter((p) => p !== '');
}

const CD_PART = /^cd[ \t]+(\S+)$/;
const CD_REFUSED = /[;&|`$<>(){}\\\n\r'"~*?[\]!#]/;

/**
 * The path a part names when it is a plain `cd <path>`: one word, no option
 * (`-`, `-P`), no home, glob, quote, variable or other shell syntax.
 */
export function cdTarget(part: string): string | undefined {
  const m = CD_PART.exec(part);
  const arg = m?.[1];
  if (arg === undefined || arg.startsWith('-') || CD_REFUSED.test(arg) || !dotsOk(arg) || !cdpathFree(arg)) return undefined;
  return arg;
}

/**
 * Whether the shell can skip its CDPATH lookup for arg: an absolute path, or
 * one whose first component is `.` or `..`. A bare name (`cd sub`) is looked
 * up in CDPATH first, and the harness cannot know what the shell has set
 * (IMM-2580 review), so it is never judged.
 */
function cdpathFree(arg: string): boolean {
  return arg.startsWith('/') || arg === '.' || arg === '..' || arg.startsWith('./') || arg.startsWith('../');
}

/**
 * Whether a part starts with a variable assignment (`PATH=/x ls`,
 * `CDPATH=/ cd x`): it changes what the rest of the part does, so it is never
 * matched by a rule and never offered one.
 */
export function startsWithAssignment(part: string): boolean {
  return (part.split(/\s+/)[0] ?? '').includes('=');
}

/**
 * Refuse a `..` anywhere but the start of a relative path. A `..` after a
 * name is resolved by the shell through that name, which may be a symlink,
 * and a lexical clean would then disagree with where the shell ends up.
 */
function dotsOk(arg: string): boolean {
  let leading = !arg.startsWith('/');
  for (const c of arg.split('/')) {
    if (c === '..') {
      if (!leading) return false;
    } else if (c !== '' && c !== '.') {
      leading = false;
    }
  }
  return true;
}

/**
 * The real directory a `cd` to arg reaches from cur (a real path), when it
 * is workdir or inside it; undefined otherwise. A relative arg needs cur, the
 * directory the shell is in for this call, and is refused without it. The path is cleaned,
 * symlinks are resolved, and a `..` or a link that leaves workdir is
 * refused, as is a target that does not exist. A bare relative name is
 * resolved from cur with no CDPATH lookup (the harness's shell sets none).
 */
export function cdInside(workdir: string, cur: string | undefined, arg: string): string | undefined {
  try {
    const root = realpathSync(workdir);
    if (!isAbsolute(arg) && cur === undefined) return undefined;
    const target = isAbsolute(arg) ? normalize(arg) : join(cur as string, arg);
    const real = realpathSync(target);
    const base = root.endsWith(sep) ? root : root + sep;
    return real === root || real.startsWith(base) ? real : undefined;
  } catch {
    return undefined;
  }
}
