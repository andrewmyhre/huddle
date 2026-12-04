// The per-session facts file (IMM-2766). The server renders what THIS session
// can reach (MCP servers, network, secret names) at launch and hands it over
// in HUDDLE_SESSION_CONTEXT, like HUDDLE_AGENT_INSTRUCTIONS: no wire change.
// The root filesystem is read-only, so the file goes to /tmp, and both its
// directory and the image's static docs are listed in the SDK's
// additionalDirectories so the Read tool opens them without a prompt.

import { mkdirSync, renameSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';

/** The launch variable carrying the rendered session.md. Text, never a secret value. */
export const SESSION_CONTEXT_ENV = 'HUDDLE_SESSION_CONTEXT';
/** Where the file is written (agentdocs.SessionDir). */
export const SESSION_DIR = '/tmp/huddle-agent';
/** The static docs the image carries (agentdocs.Dir). */
export const DOCS_DIR = '/usr/share/huddle/agent-docs';
/** The directories the agent may Read beyond its workspace. */
export const READ_DIRS: readonly string[] = [DOCS_DIR, SESSION_DIR];

/**
 * Writes the rendered text to dir/session.md and returns the path, or
 * undefined when there is nothing to write or the write failed (reported, never
 * fatal: a session without the file still works).
 */
export function writeSessionContext(raw: string | undefined, dir: string = SESSION_DIR, onError?: (err: unknown) => void): string | undefined {
  const state = repoState.get(dir) ?? { base: '', section: '' };
  state.base = raw ?? '';
  repoState.set(dir, state);
  return writeFile(dir, onError);
}

// The Repositories section (IMM-3051) is kept per directory and appended to
// every write, so a refresh push (which carries only the server's text) never
// drops it, and it works when the launch text is empty.
const repoState = new Map<string, { base: string; section: string }>();

/** Sets the Repositories section and rewrites session.md at once (atomically). */
export function setRepoSection(section: string, dir: string = SESSION_DIR, onError?: (err: unknown) => void): string | undefined {
  const state = repoState.get(dir) ?? { base: '', section: '' };
  state.section = section;
  repoState.set(dir, state);
  return writeFile(dir, onError);
}

function writeFile(dir: string, onError?: (err: unknown) => void): string | undefined {
  const state = repoState.get(dir);
  const raw = [state?.base.replace(/\n+$/, ''), state?.section].filter((x) => x).join('\n\n');
  if (!raw) return undefined;
  const path = join(dir, 'session.md');
  try {
    mkdirSync(dir, { recursive: true, mode: 0o755 });
    // Temp file then rename, so a reader (the agent's Read, or a later refresh
    // push that reuses this function) never sees half a file.
    const tmp = join(dir, `.session.md.${process.pid}.tmp`);
    writeFileSync(tmp, raw.endsWith('\n') ? raw : raw + '\n', { mode: 0o644 });
    renameSync(tmp, path);
    return path;
  } catch (err) {
    onError?.(err);
    return undefined;
  }
}

/** The most a refresh may carry (agentdocs.MaxSessionContextBytes, harness/hub MaxSessionContextBytes). */
export const MAX_SESSION_CONTEXT_BYTES = 64 << 10;

/**
 * Rewrites session.md from a SessionContext push (IMM-2776), atomically (see
 * writeSessionContext). An empty document or one over the budget is dropped
 * with an error and the file keeps what it had, so a bad push cannot blank or
 * flood the agent's file. Returns the path, or undefined when nothing was written.
 */
export function refreshSessionContext(markdown: string, dir: string = SESSION_DIR, onError?: (err: unknown) => void): string | undefined {
  if (markdown.trim() === '') {
    onError?.(new Error('session context refresh is empty; keeping the file'));
    return undefined;
  }
  if (Buffer.byteLength(markdown, 'utf8') > MAX_SESSION_CONTEXT_BYTES) {
    onError?.(new Error(`session context refresh is over ${MAX_SESSION_CONTEXT_BYTES} bytes; keeping the file`));
    return undefined;
  }
  return writeSessionContext(markdown, dir, onError);
}
