// The project volumes the session's pod mounts (IMM-3182), as the server lists
// them in HUDDLE_VOLUME_MOUNTS: a JSON list of {name, path, read_only}. They
// only add a line to the system prompt; the server shows them in the session.

export const VOLUME_MOUNTS_ENV = 'HUDDLE_VOLUME_MOUNTS';

/** Where project volumes are mounted: /mnt/<folder>. */
export const MOUNTS_ROOT = '/mnt';

export type VolumeMount = { name: string; path: string; readOnly: boolean };

/**
 * The mounts in raw, read defensively (IMM-3182): only entries with a name
 * and a plain /mnt/<folder> path are kept, each path once; the rest are named
 * in ignored. An unset, empty or unreadable value mounts nothing.
 */
export function parseVolumeMounts(raw: string | undefined): { mounts: VolumeMount[]; ignored: string[] } {
  const out = { mounts: [] as VolumeMount[], ignored: [] as string[] };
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
    const name = (e as { name?: unknown })?.name;
    const path = (e as { path?: unknown })?.path;
    const ro = (e as { read_only?: unknown })?.read_only;
    const folder = typeof path === 'string' && path.startsWith(MOUNTS_ROOT + '/') ? path.slice(MOUNTS_ROOT.length + 1) : '';
    const ok =
      typeof name === 'string' && name.trim() !== '' && folder !== '' && /^[A-Za-z0-9_][A-Za-z0-9._-]*$/.test(folder) && !folder.includes('..') &&
      !seen.has(path as string);
    if (!ok) {
      out.ignored.push(typeof name === 'string' && name.trim() !== '' ? name : '(entry)');
      continue;
    }
    seen.add(path as string);
    out.mounts.push({ name: name as string, path: path as string, readOnly: ro === true });
  }
  return out;
}

/** The one system-prompt line (IMM-3182); '' when nothing is mounted. */
export function volumePromptLine(mounts: readonly VolumeMount[]): string {
  if (mounts.length === 0) return '';
  const paths = mounts.map((m) => (m.readOnly ? `${m.path} (read-only)` : m.path)).join(', ');
  return `Project volumes are mounted: ${paths}. They persist across sessions of the project. See session.md.`;
}
