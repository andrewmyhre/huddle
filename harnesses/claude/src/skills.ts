// The session's skills, placed where the SDK discovers them (IMM-2879, part
// of IMM-2875).
//
// The launch config lists the session's resolved skills in HUDDLE_SKILLS: a
// JSON array of {id, name, sha256}, no bytes. For each the harness asks the
// server for the bundle with a SkillFetch on its own hub stream (the way the
// MCP proxy reaches the server, so no credential is in the pod), checks the
// bundle's canonical content hash against the launched sha256, and unpacks
// it. Nothing is trusted from the server: the zip is parsed here with its own
// caps, every path is checked again (a path that could leave the skill's
// folder, a link, a case clash), and a skill that fails any step is skipped,
// logged and reported in SkillsLoaded; it never ends the session.
//
// Where: probes/skills-discovery measured it against the real CLI. With
// settingSources [] (which the runner needs: it keeps a settings.json from
// adding hooks) a skill in $CLAUDE_CONFIG_DIR/skills is NOT found; with
// settingSources ['user'] it is, and so would a settings.json be. A local
// plugin is found with settingSources [], and `skills: []` still hides it. So
// the folders go into a plugin of their own, $CLAUDE_CONFIG_DIR/huddle-skills,
// passed as Options.plugins, and the SDK names its skills `huddle:<name>`.
//
// The folder is rebuilt at every harness start (a create or a resume): the
// old one is removed first, so a skill that was switched off or deleted is
// gone, and the new one is built beside it and renamed into place. Files are
// read-only (0444, directories 0555): a guard against an edit by mistake, not
// a sandbox, since the agent runs as the same user.

import { chmodSync, existsSync, lstatSync, mkdirSync, readdirSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import { createHash, randomUUID } from 'node:crypto';
import { homedir } from 'node:os';
import { dirname, join, resolve, sep } from 'node:path';
import { crc32, inflateRawSync } from 'node:zlib';
import { create } from '@bufbuild/protobuf';
import { SkillErrorKind, SkillFetchSchema, SkillSkippedSchema, SkillsLoadedSchema, type SkillBundle, type SkillFetch, type SkillsLoaded } from './gen/huddle/harness/v1/harness_pb.js';

/** The launch variable listing the session's skills: a JSON array of {id, name, sha256}. */
export const SKILLS_ENV = 'HUDDLE_SKILLS';

/** The plugin's name; the SDK shows its skills as `huddle:<name>`. */
export const SKILLS_PLUGIN_NAME = 'huddle';
/** The plugin's folder under the Claude config dir. */
export const SKILLS_DIR_NAME = 'huddle-skills';

// The caps skills/bundle.go enforces at upload, repeated so a server that is
// wrong still cannot make the harness write more.
export const MAX_BUNDLE_BYTES = 8 << 20;
export const MAX_FILE_BYTES = 2 << 20;
export const MAX_SKILL_MD_BYTES = 256 << 10;
export const MAX_FILES = 200;
export const MAX_PATH_BYTES = 255;
/** The most skills one launch may list; more are ignored (the server's own set is far smaller). */
export const MAX_LAUNCH_SKILLS = 64;

/** How long one fetch may take, the wait for a live stream included. */
export const FETCH_TIMEOUT_MS = 30_000;
/** How long the whole load may take; the skills it has not finished are skipped. */
export const LOAD_BUDGET_MS = 90_000;
/** Fetches in flight at once; the server answers at most 4 per session. */
export const FETCH_CONCURRENCY = 3;

const NAME_RE = /^[a-z0-9]+(-[a-z0-9]+)*$/;
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;
const SHA_RE = /^[0-9a-f]{64}$/;

/** One skill of the launch set. */
export interface LaunchSkill {
  id: string;
  name: string;
  /** The canonical content hash, 64 lower-case hex characters. */
  sha256: string;
}

/**
 * HUDDLE_SKILLS: the valid, distinct entries. Unset, empty, not JSON or not an
 * array is none. An entry that is not an object with a UUID id, a skill name
 * (lower-case letters, digits and single hyphens, at most 64) and a 64-digit
 * lower-case sha256, or whose name repeats an earlier one, is passed to
 * onIgnored (the id when it has one, else its index) and skipped.
 */
export function parseSkills(raw: string | undefined, onIgnored: (what: string) => void = () => undefined): LaunchSkill[] {
  if (raw === undefined || raw.trim() === '') return [];
  let value: unknown;
  try {
    value = JSON.parse(raw);
  } catch {
    onIgnored('(the whole value)');
    return [];
  }
  if (!Array.isArray(value)) {
    onIgnored('(the whole value)');
    return [];
  }
  const out: LaunchSkill[] = [];
  const names = new Set<string>();
  const ids = new Set<string>();
  value.forEach((e: unknown, i) => {
    const o = typeof e === 'object' && e !== null && !Array.isArray(e) ? (e as Record<string, unknown>) : undefined;
    const id = o?.['id'];
    const name = o?.['name'];
    const sha256 = o?.['sha256'];
    const label = typeof id === 'string' && id.length <= 64 ? id : `#${i}`;
    if (
      typeof id !== 'string' ||
      typeof name !== 'string' ||
      typeof sha256 !== 'string' ||
      !UUID_RE.test(id) ||
      name.length === 0 ||
      name.length > 64 ||
      !NAME_RE.test(name) ||
      !SHA_RE.test(sha256) ||
      names.has(name) ||
      ids.has(id) ||
      out.length >= MAX_LAUNCH_SKILLS
    ) {
      onIgnored(label);
      return;
    }
    names.add(name);
    ids.add(id);
    out.push({ id, name, sha256 });
  });
  return out;
}

/**
 * The sha256 of a skill's files in canonical form, as skills/bundle.go's
 * contentHash: paths sorted bytewise, and for each the path length, the path,
 * the content length and the content, the lengths as 8-byte big-endian.
 */
export function contentHash(files: ReadonlyMap<string, Uint8Array>): string {
  // Go's sort.Strings orders by bytes (UTF-8), not by UTF-16 code unit.
  const names = [...files.keys()].map((n) => Buffer.from(n, 'utf8')).sort(Buffer.compare);
  const h = createHash('sha256');
  const len = Buffer.alloc(8);
  for (const nameBytes of names) {
    const content = files.get(nameBytes.toString('utf8')) as Uint8Array;
    len.writeBigUInt64BE(BigInt(nameBytes.length));
    h.update(len);
    h.update(nameBytes);
    len.writeBigUInt64BE(BigInt(content.length));
    h.update(len);
    h.update(content);
  }
  return h.digest('hex');
}

/** Why a skill was skipped (SkillSkipped.reason). */
export type SkipReason = 'fetch_failed' | 'hash_mismatch' | 'invalid_bundle' | 'unsafe_bundle' | 'write_failed';

/** A skill that could not be placed; the message is for the log, never for the wire. */
export class SkillError extends Error {
  constructor(
    readonly reason: SkipReason,
    message: string,
  ) {
    super(message);
    this.name = 'SkillError';
  }
}

/** A path as skills/bundle.go's checkPath takes it: relative, clean, no `..`, no backslash or NUL, valid UTF-8. */
export function checkBundlePath(name: string): string | undefined {
  if (name === '') return 'an entry has an empty name';
  if (/[\\\0]/.test(name)) return 'a path has a backslash or NUL';
  if (name.startsWith('/')) return 'a path is absolute';
  if (/^[A-Za-z]:/.test(name)) return 'a path has a drive letter';
  if (Buffer.byteLength(name, 'utf8') > MAX_PATH_BYTES) return `a path is longer than ${MAX_PATH_BYTES} bytes`;
  for (const seg of name.split('/')) {
    if (seg === '' || seg === '.' || seg === '..') return 'a path has an empty, . or .. segment';
  }
  return undefined;
}

const SIG_EOCD = 0x06054b50;
const SIG_CD = 0x02014b50;
const SIG_LOCAL = 0x04034b50;

/**
 * The files of a skill bundle (the zip the server stores: no wrapping folder,
 * SKILL.md at its root), by path. It reads the central directory, supports
 * stored and deflated entries, and refuses, with a SkillError, anything the
 * server's own parser would not have stored: encryption, zip64, links and
 * other non-regular entries, an unsafe or duplicate path, a path that is both
 * a file and a directory, two paths that differ only in case, more files or
 * bytes than the caps, a size or checksum that does not match, and no SKILL.md.
 * Directory entries are skipped. The inflated size is bounded by the entry's
 * declared size, so a zip bomb never grows past the caps.
 */
export function unzipBundle(zip: Uint8Array): Map<string, Buffer> {
  const bad = (m: string): never => {
    throw new SkillError('invalid_bundle', m);
  };
  const unsafe = (m: string): never => {
    throw new SkillError('unsafe_bundle', m);
  };
  if (zip.length === 0) bad('the bundle is empty');
  if (zip.length > MAX_BUNDLE_BYTES) unsafe(`the bundle is larger than ${MAX_BUNDLE_BYTES} bytes`);
  const buf = Buffer.from(zip.buffer, zip.byteOffset, zip.byteLength);
  // The end-of-central-directory record: the last 22 bytes, or before a comment of up to 65535.
  let eocd = -1;
  for (let i = buf.length - 22; i >= Math.max(0, buf.length - 22 - 0xffff); i--) {
    if (buf.readUInt32LE(i) === SIG_EOCD) {
      eocd = i;
      break;
    }
  }
  if (eocd < 0) bad('not a zip: no end of central directory');
  const disk = buf.readUInt16LE(eocd + 4);
  const cdDisk = buf.readUInt16LE(eocd + 6);
  const entriesHere = buf.readUInt16LE(eocd + 8);
  const entries = buf.readUInt16LE(eocd + 10);
  const cdSize = buf.readUInt32LE(eocd + 12);
  const cdOffset = buf.readUInt32LE(eocd + 16);
  if (disk !== 0 || cdDisk !== 0 || entriesHere !== entries) bad('a split zip');
  if (entries === 0xffff || cdSize === 0xffffffff || cdOffset === 0xffffffff) bad('zip64 is not supported');
  if (cdOffset + cdSize > eocd) bad('the central directory is out of bounds');

  const files = new Map<string, Buffer>();
  const folded = new Map<string, string>();
  const dirs = new Set<string>();
  let total = 0;
  let pos = cdOffset;
  for (let n = 0; n < entries; n++) {
    if (pos + 46 > cdOffset + cdSize || buf.readUInt32LE(pos) !== SIG_CD) bad('a central directory entry is damaged');
    const madeBy = buf.readUInt16LE(pos + 4);
    const flags = buf.readUInt16LE(pos + 8);
    const method = buf.readUInt16LE(pos + 10);
    const crc = buf.readUInt32LE(pos + 16);
    const csize = buf.readUInt32LE(pos + 20);
    const usize = buf.readUInt32LE(pos + 24);
    const nameLen = buf.readUInt16LE(pos + 28);
    const extraLen = buf.readUInt16LE(pos + 30);
    const commentLen = buf.readUInt16LE(pos + 32);
    const external = buf.readUInt32LE(pos + 38);
    const localOff = buf.readUInt32LE(pos + 42);
    const next = pos + 46 + nameLen + extraLen + commentLen;
    if (next > cdOffset + cdSize) bad('a central directory entry is out of bounds');
    let name: string;
    try {
      name = new TextDecoder('utf-8', { fatal: true }).decode(buf.subarray(pos + 46, pos + 46 + nameLen));
    } catch {
      return unsafe('a path is not valid UTF-8');
    }
    pos = next;

    const isDir = name.endsWith('/');
    const problem = checkBundlePath(isDir ? name.slice(0, -1) : name);
    if (problem !== undefined) unsafe(`${JSON.stringify(name)}: ${problem}`);
    // The Unix mode sits in the high 16 bits when the zip was made on Unix (host 3).
    if (madeBy >> 8 === 3) {
      const type = (external >>> 16) & 0o170000;
      if (type !== 0 && type !== (isDir ? 0o040000 : 0o100000)) unsafe(`${JSON.stringify(name)} is not a regular file (links and devices are refused)`);
    }
    if (isDir) {
      dirs.add(name.slice(0, -1));
      continue;
    }
    if ((flags & 0x1) !== 0 || (flags & 0x40) !== 0) bad(`${JSON.stringify(name)} is encrypted`);
    if (method !== 0 && method !== 8) bad(`${JSON.stringify(name)} uses an unsupported compression method`);
    if (csize === 0xffffffff || usize === 0xffffffff) bad('zip64 is not supported');
    if (files.size >= MAX_FILES) unsafe(`more than ${MAX_FILES} files`);
    if (files.has(name)) unsafe(`${JSON.stringify(name)} appears twice`);
    const key = name.toLowerCase();
    const other = folded.get(key);
    if (other !== undefined) unsafe(`${JSON.stringify(name)} and ${JSON.stringify(other)} differ only in case`);
    folded.set(key, name);
    const limit = name === 'SKILL.md' ? MAX_SKILL_MD_BYTES : MAX_FILE_BYTES;
    if (usize > limit) unsafe(`${JSON.stringify(name)} is larger than ${limit} bytes`);
    total += usize;
    if (total > MAX_BUNDLE_BYTES) unsafe(`the files total more than ${MAX_BUNDLE_BYTES} bytes`);

    // The local header says where the data starts (its name and extra lengths may differ from the directory's).
    if (localOff + 30 > cdOffset || buf.readUInt32LE(localOff) !== SIG_LOCAL) bad(`${JSON.stringify(name)}: the local header is damaged`);
    const start = localOff + 30 + buf.readUInt16LE(localOff + 26) + buf.readUInt16LE(localOff + 28);
    if (start + csize > cdOffset) bad(`${JSON.stringify(name)}: the data is out of bounds`);
    const raw = buf.subarray(start, start + csize);
    let data: Buffer;
    if (method === 0) {
      data = Buffer.from(raw);
    } else {
      try {
        // One byte over the declared size: a longer stream is caught below, never fully inflated.
        data = inflateRawSync(raw, { maxOutputLength: usize + 1 });
      } catch {
        return bad(`${JSON.stringify(name)} does not inflate`);
      }
    }
    if (data.length !== usize) bad(`${JSON.stringify(name)}: the size does not match the directory`);
    if (crc32(data) !== crc) bad(`${JSON.stringify(name)}: the checksum does not match`);
    files.set(name, data);
  }
  // A path that is a directory prefix of another path and also a file, as checkConflicts does.
  for (const name of files.keys()) {
    for (let i = 0; i < name.length; i++) {
      if (name[i] === '/' && files.has(name.slice(0, i))) unsafe(`${JSON.stringify(name.slice(0, i))} is both a file and a directory`);
    }
  }
  for (const d of dirs) if (files.has(d)) unsafe(`${JSON.stringify(d)} is both a file and a directory`);
  if (!files.has('SKILL.md')) bad('no SKILL.md at the bundle root');
  return files;
}

/** Make a directory tree writable, then remove it. A link is removed, never followed. */
export function removeTree(path: string): void {
  let st;
  try {
    st = lstatSync(path);
  } catch {
    return;
  }
  if (st.isDirectory()) {
    chmodSync(path, 0o700);
    for (const e of readdirSync(path)) removeTree(join(path, e));
  }
  rmSync(path, { recursive: true, force: true });
}

/**
 * Write one skill's files under dir/<name>, read-only. Each destination is
 * resolved and must stay inside the skill's folder, whatever the path says; a
 * file is created exclusively, so nothing already there is followed or
 * overwritten.
 */
export function writeSkill(dir: string, name: string, files: ReadonlyMap<string, Buffer>): void {
  const base = resolve(dir, name);
  if (resolve(dir) !== dirname(base)) throw new SkillError('unsafe_bundle', `the skill name ${JSON.stringify(name)} leaves the skills folder`);
  const dirsMade: string[] = [];
  const ensureDir = (d: string): void => {
    if (existsSync(d)) return;
    ensureDir(dirname(d));
    mkdirSync(d, { mode: 0o700 });
    dirsMade.push(d);
  };
  // Every destination is checked before anything is written.
  const targets = new Map<string, Buffer>();
  for (const [rel, data] of files) {
    const target = resolve(base, rel);
    if (!target.startsWith(base + sep)) throw new SkillError('unsafe_bundle', `${JSON.stringify(rel)} leaves the skill's folder`);
    targets.set(target, data);
  }
  ensureDir(base);
  for (const [target, data] of targets) {
    ensureDir(dirname(target));
    writeFileSync(target, data, { flag: 'wx', mode: 0o444 });
    chmodSync(target, 0o444);
  }
  // Deepest first, so a directory is locked only after its contents.
  for (const d of dirsMade.reverse()) chmodSync(d, 0o555);
}

/** The result of loading the launch's skills. */
export interface SkillsResult {
  /** The plugin folder to pass as Options.plugins, undefined when no skill was placed. */
  pluginDir: string | undefined;
  loaded: string[];
  skipped: { id: string; name: string; reason: SkipReason }[];
}

/** The Claude config dir: CLAUDE_CONFIG_DIR, else the SDK's default under the home directory. */
export function claudeConfigDir(env: Record<string, string | undefined> = process.env): string {
  return env['CLAUDE_CONFIG_DIR'] || join(env['HOME'] || homedir(), '.claude');
}

/** The skills plugin's folder under the Claude config dir. */
export function skillsPluginDir(configDir: string): string {
  return join(configDir, SKILLS_DIR_NAME);
}

/** Asks the server for one skill's bundle. */
export interface SkillFetcher {
  fetch(skillId: string): Promise<SkillBundle>;
}

/**
 * The pending SkillFetch requests. A request ends once: by the server's
 * answer, by its timeout, or by failAll. It is sent when the hub stream is
 * live; until then it is retried every RETRY_MS, since the stream is dialled
 * in the background and the first fetch can come before it is up.
 */
export class SkillBroker implements SkillFetcher {
  private readonly pending = new Map<string, { resolve: (b: SkillBundle) => void; reject: (e: Error) => void; timer: NodeJS.Timeout }>();

  constructor(
    private readonly send: (req: SkillFetch) => boolean,
    private readonly timeoutMs = FETCH_TIMEOUT_MS,
    private readonly retryMs = 100,
  ) {}

  fetch(skillId: string): Promise<SkillBundle> {
    const requestId = randomUUID();
    return new Promise<SkillBundle>((resolvePromise, reject) => {
      const deadline = Date.now() + this.timeoutMs;
      const timer = setTimeout(() => {
        this.pending.delete(requestId);
        reject(new Error('no answer in time'));
      }, this.timeoutMs);
      timer.unref?.();
      this.pending.set(requestId, { resolve: resolvePromise, reject, timer });
      const attempt = (): void => {
        if (!this.pending.has(requestId)) return;
        if (this.send(create(SkillFetchSchema, { requestId, skillId }))) return;
        if (Date.now() >= deadline) return; // the timer rejects
        const t = setTimeout(attempt, this.retryMs);
        t.unref?.();
      };
      attempt();
    });
  }

  /** The server's answer. An unknown request id (a late answer) is dropped. */
  resolve(b: SkillBundle): void {
    const p = this.pending.get(b.requestId);
    if (!p) return;
    this.pending.delete(b.requestId);
    clearTimeout(p.timer);
    p.resolve(b);
  }

  /** Fail every pending fetch: the run is ending. */
  failAll(): void {
    for (const [id, p] of this.pending) {
      this.pending.delete(id);
      clearTimeout(p.timer);
      p.reject(new Error('the run ended'));
    }
  }
}

/** The fixed words of SkillErrorKind, for the log. */
function kindName(k: SkillErrorKind): string {
  return SkillErrorKind[k] ?? String(k);
}

/**
 * Fetch, verify and place one skill under dir. Throws a SkillError.
 */
async function placeSkill(fetcher: SkillFetcher, skill: LaunchSkill, dir: string): Promise<void> {
  let answer: SkillBundle;
  try {
    answer = await fetcher.fetch(skill.id);
  } catch (e) {
    throw new SkillError('fetch_failed', e instanceof Error ? e.message : String(e));
  }
  if (answer.skillId !== skill.id) throw new SkillError('fetch_failed', 'the answer is for another skill');
  if (answer.error !== '' || answer.errorKind !== SkillErrorKind.UNSPECIFIED) {
    throw new SkillError('fetch_failed', `the server refused (${kindName(answer.errorKind)})`);
  }
  const files = unzipBundle(answer.bundle);
  const digest = contentHash(files);
  if (digest !== skill.sha256) {
    throw new SkillError('hash_mismatch', `the bundle hashes to ${digest}, the launch listed ${skill.sha256}`);
  }
  // The server's own digest, when it sends one, must agree with the content it sent.
  if (answer.sha256.length > 0 && Buffer.from(answer.sha256).toString('hex') !== digest) {
    throw new SkillError('hash_mismatch', 'the digest the server sent is not the bundle content hash');
  }
  try {
    writeSkill(dir, skill.name, files);
  } catch (e) {
    if (e instanceof SkillError) throw e;
    throw new SkillError('write_failed', e instanceof Error ? e.message : String(e));
  }
}

export interface LoadOptions {
  /** The Claude config dir (see claudeConfigDir). */
  configDir: string;
  fetcher: SkillFetcher;
  /** A line for the log: names, fixed reasons and the harness's own error text, never bundle bytes. */
  log: (line: string) => void;
  concurrency?: number;
  budgetMs?: number;
  now?: () => number;
}

/**
 * Place the launch's skills in the plugin folder under configDir. The folder
 * is removed first, so no skill of an earlier start survives, then the
 * skills are fetched (a few at a time) into a fresh one that is renamed into
 * place. Each failure is logged and recorded, and the rest go on; this never
 * throws. With no skills the folder is simply removed.
 */
export async function loadSkills(skills: readonly LaunchSkill[], opts: LoadOptions): Promise<SkillsResult> {
  const plugin = skillsPluginDir(opts.configDir);
  const result: SkillsResult = { pluginDir: undefined, loaded: [], skipped: [] };
  try {
    removeTree(plugin);
  } catch (e) {
    // A folder that cannot be removed may hold a stale skill: place none.
    opts.log(`skills: the old skills folder could not be removed: ${errText(e)}`);
    for (const s of skills) result.skipped.push({ id: s.id, name: s.name, reason: 'write_failed' });
    return result;
  }
  if (skills.length === 0) return result;

  const staging = `${plugin}.tmp-${process.pid}-${randomUUID().slice(0, 8)}`;
  const skillsDir = join(staging, 'skills');
  const now = opts.now ?? Date.now;
  const deadline = now() + (opts.budgetMs ?? LOAD_BUDGET_MS);
  const placed = new Set<string>();
  try {
    mkdirSync(skillsDir, { recursive: true, mode: 0o700 });
    mkdirSync(join(staging, '.claude-plugin'), { mode: 0o700 });
    writeFileSync(join(staging, '.claude-plugin', 'plugin.json'), JSON.stringify({ name: SKILLS_PLUGIN_NAME, version: '1.0.0', description: "This session's Huddle skills" }) + '\n', { mode: 0o444 });
  } catch (e) {
    opts.log(`skills: the skills folder could not be made: ${errText(e)}`);
    for (const s of skills) result.skipped.push({ id: s.id, name: s.name, reason: 'write_failed' });
    safeRemove(staging, opts.log);
    return result;
  }

  const queue = [...skills];
  const worker = async (): Promise<void> => {
    for (let s = queue.shift(); s !== undefined; s = queue.shift()) {
      try {
        if (now() >= deadline) throw new SkillError('fetch_failed', 'the time allowed for loading skills ran out');
        await placeSkill(opts.fetcher, s, skillsDir);
        placed.add(s.name);
      } catch (e) {
        const reason: SkipReason = e instanceof SkillError ? e.reason : 'write_failed';
        opts.log(`skills: skipped ${s.name} (${s.id}): ${reason}: ${errText(e)}`);
        result.skipped.push({ id: s.id, name: s.name, reason });
        // A half-written folder of the failed skill must not stay.
        try {
          removeTree(join(skillsDir, s.name));
        } catch (re) {
          opts.log(`skills: could not remove the partial ${s.name}: ${errText(re)}`);
        }
      }
    }
  };
  await Promise.all(Array.from({ length: Math.max(1, opts.concurrency ?? FETCH_CONCURRENCY) }, worker));

  if (placed.size === 0) {
    safeRemove(staging, opts.log);
    return result;
  }
  try {
    // The skills folder is locked last, then the whole plugin moves into place.
    chmodSync(skillsDir, 0o555);
    chmodSync(join(staging, '.claude-plugin'), 0o555);
    chmodSync(staging, 0o555);
    renameSync(staging, plugin);
  } catch (e) {
    opts.log(`skills: could not put the skills folder in place: ${errText(e)}`);
    safeRemove(staging, opts.log);
    result.skipped = skills.map((s) => ({ id: s.id, name: s.name, reason: 'write_failed' as const }));
    return result;
  }
  // The order of the launch list, not of whichever fetch finished first.
  result.loaded = skills.filter((s) => placed.has(s.name)).map((s) => s.name);
  result.skipped.sort((a, b) => skills.findIndex((s) => s.id === a.id) - skills.findIndex((s) => s.id === b.id));
  result.pluginDir = plugin;
  return result;
}

function safeRemove(path: string, log: (line: string) => void): void {
  try {
    removeTree(path);
  } catch (e) {
    log(`skills: could not remove ${path}: ${errText(e)}`);
  }
}

function errText(e: unknown): string {
  return e instanceof Error ? e.message : String(e);
}

/** The SkillsLoaded message for a result. */
export function skillsLoadedMessage(r: SkillsResult): SkillsLoaded {
  return create(SkillsLoadedSchema, {
    loaded: r.loaded,
    skipped: r.skipped.map((k) => create(SkillSkippedSchema, { skillId: k.id, name: k.name, reason: k.reason })),
  });
}
