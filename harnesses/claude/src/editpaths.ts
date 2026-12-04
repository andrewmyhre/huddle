// Real paths for Auto-accept edits (IMM-2579).
//
// Huddle decides whether a file edit may run without a prompt, but it cannot
// see this container's filesystem, so it cannot tell that /workspace/link is a
// symlink to /etc. The harness can. For a file-edit call it reports the real
// path the edit would write and the real path of the agent's working
// directory (PermissionRequested.target_real_path and cwd_real_path), and
// Huddle requires the first to be inside the second.
//
// Everything here fails to the empty string, which Huddle reads as "not
// resolved, ask a person": a relative path, a path with a `..` segment, a
// dangling symlink, a target whose parent cannot be read.

import { lstatSync, realpathSync } from 'node:fs';
import { isAbsolute, join, sep } from 'node:path';

/** The tools whose target is a file path Auto-accept edits may approve. */
export const EDIT_TOOLS: ReadonlySet<string> = new Set(['Write', 'Edit', 'MultiEdit', 'NotebookEdit']);

/** The path a file-edit call writes, as the model gave it ('' when it names none). */
export function editTargetPath(toolName: string, input: unknown): string {
  if (!EDIT_TOOLS.has(toolName) || typeof input !== 'object' || input === null) return '';
  const rec = input as Record<string, unknown>;
  const p = toolName === 'NotebookEdit' ? rec['notebook_path'] : rec['file_path'];
  return typeof p === 'string' ? p : '';
}

/**
 * realpath of a path that may not exist yet: the nearest existing ancestor
 * (a symlink counts as existing, even a dangling one) is resolved and the
 * missing remainder is appended. '' when it cannot be resolved.
 */
export function realpathAllowMissing(abs: string): string {
  const parts = abs.split(sep).filter((s) => s !== '' && s !== '.');
  let head: string = sep;
  let i = 0;
  for (; i < parts.length; i++) {
    const next = join(head, parts[i]);
    try {
      lstatSync(next);
    } catch {
      break;
    }
    head = next;
  }
  let real: string;
  try {
    real = realpathSync(head);
  } catch {
    return '';
  }
  return join(real, ...parts.slice(i));
}

/** The two real paths a file-edit call reports, or both '' when it cannot. */
export function resolveEditPaths(toolName: string, input: unknown, cwd: string, roots: readonly string[] = []): { target: string; cwd: string } {
  const none = { target: '', cwd: '' };
  const raw = editTargetPath(toolName, input);
  if (!raw || !cwd || !isAbsolute(raw) || !isAbsolute(cwd)) return none;
  if (raw.split(/[\\/]+/).includes('..')) return none;
  const target = realpathAllowMissing(raw);
  let realCwd = '';
  try {
    realCwd = realpathSync(cwd);
  } catch {
    return none;
  }
  if (!target) return none;
  // IMM-3051: each usable cloned repository is its own workspace. A target whose
  // REAL path is inside one reports that clone as the cwd, so Huddle's inside-the-cwd
  // check passes. A symlink out of a clone resolves outside it and falls through.
  if (!within(target, realCwd)) {
    for (const root of roots) {
      let realRoot = '';
      try {
        realRoot = realpathSync(root);
      } catch {
        continue;
      }
      if (isAbsolute(root) && within(target, realRoot)) return { target, cwd: realRoot };
    }
  }
  return { target, cwd: realCwd };
}

function within(path: string, dir: string): boolean {
  return path === dir || path.startsWith(dir.endsWith(sep) ? dir : dir + sep);
}
