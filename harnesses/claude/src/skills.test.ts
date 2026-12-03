import { chmodSync, existsSync, lstatSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, statSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { crc32, deflateRawSync } from 'node:zlib';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { create } from '@bufbuild/protobuf';
import { SkillBundleSchema, SkillErrorKind, type SkillBundle, type SkillFetch } from './gen/huddle/harness/v1/harness_pb.js';
import {
  claudeConfigDir,
  contentHash,
  loadSkills,
  parseSkills,
  removeTree,
  SkillBroker,
  SkillError,
  skillsLoadedMessage,
  skillsPluginDir,
  unzipBundle,
  writeSkill,
  MAX_FILES,
  MAX_FILE_BYTES,
  MAX_SKILL_MD_BYTES,
  type LaunchSkill,
  type SkillFetcher,
} from './skills.js';

const ID_A = 'aaaaaaaa-aaaa-4aaa-8aaa-000000000001';
const ID_B = 'aaaaaaaa-aaaa-4aaa-8aaa-000000000002';
const ID_C = 'aaaaaaaa-aaaa-4aaa-8aaa-000000000003';
const SHA = 'f'.repeat(64);

// The same bytes the Go side's golden test pins (skills/bundle_test.go,
// TestContentHashGolden): the canonical hash is a stored format.
const GO_GOLDEN = 'f0dedd0aaaa0a13eb34eaf2dab6f3eeed85c2191699861a5dff195075182d4bd';
// Computed by skills/bundle.go's contentHash over the unicode set below (UTF-8 byte order puts U+FFFF before U+10000, UTF-16 order the reverse).
const GO_ORDER_HASH = '2f3110616ecf160c53185ad274345726999eebd57b6d83aa7f57298b5c9b022b';
// A zip written by skills/bundle.go's pack (Go's archive/zip, data descriptors and all) and the hash Go computed for its files.
const GO_ZIP_HASH = '4c838963a7b66c6a7052a2c947248609b292f57972e8c697b9afd68af47ca20d';

const goZip = (): Buffer => readFileSync(new URL('./testdata/skill-bundle.zip', import.meta.url));
const skillMd = (name: string): string => `---\nname: ${name}\ndescription: A test skill\n---\n\nBody of ${name}.\n`;

interface ZipEntry {
  name: string;
  data?: Buffer | string;
  method?: 0 | 8;
  /** Unix mode bits for the external attributes (host 3); 0 is none. */
  mode?: number;
  flags?: number;
  /** Overrides, to build a zip that lies. */
  crc?: number;
  usize?: number;
  csize?: number;
  raw?: Buffer;
}

/** A minimal zip writer for the tests: stored or deflated entries, no data descriptors, and lies on request. */
function buildZip(entries: ZipEntry[], opts: { eocdEntries?: number } = {}): Buffer {
  const locals: Buffer[] = [];
  const centrals: Buffer[] = [];
  let offset = 0;
  for (const e of entries) {
    const name = Buffer.from(e.name, 'utf8');
    const data = Buffer.from(e.data ?? '');
    const method = e.method ?? 8;
    const body = e.raw ?? (method === 8 ? deflateRawSync(data) : data);
    const crc = e.crc ?? crc32(data);
    const usize = e.usize ?? data.length;
    const csize = e.csize ?? body.length;
    const lh = Buffer.alloc(30);
    lh.writeUInt32LE(0x04034b50, 0);
    lh.writeUInt16LE(20, 4);
    lh.writeUInt16LE(e.flags ?? 0, 6);
    lh.writeUInt16LE(method, 8);
    lh.writeUInt32LE(crc, 14);
    lh.writeUInt32LE(csize, 18);
    lh.writeUInt32LE(usize, 22);
    lh.writeUInt16LE(name.length, 26);
    const local = Buffer.concat([lh, name, body]);
    const ch = Buffer.alloc(46);
    ch.writeUInt32LE(0x02014b50, 0);
    ch.writeUInt16LE((3 << 8) | 20, 4);
    ch.writeUInt16LE(20, 6);
    ch.writeUInt16LE(e.flags ?? 0, 8);
    ch.writeUInt16LE(method, 10);
    ch.writeUInt32LE(crc, 16);
    ch.writeUInt32LE(csize, 20);
    ch.writeUInt32LE(usize, 24);
    ch.writeUInt16LE(name.length, 28);
    ch.writeUInt32LE(((e.mode ?? 0) << 16) >>> 0, 38);
    ch.writeUInt32LE(offset, 42);
    centrals.push(Buffer.concat([ch, name]));
    locals.push(local);
    offset += local.length;
  }
  const cd = Buffer.concat(centrals);
  const eocd = Buffer.alloc(22);
  eocd.writeUInt32LE(0x06054b50, 0);
  eocd.writeUInt16LE(opts.eocdEntries ?? entries.length, 8);
  eocd.writeUInt16LE(opts.eocdEntries ?? entries.length, 10);
  eocd.writeUInt32LE(cd.length, 12);
  eocd.writeUInt32LE(offset, 16);
  return Buffer.concat([...locals, cd, eocd]);
}

const REG = 0o100644;
const filesOf = (o: Record<string, string>): Map<string, Buffer> => new Map(Object.entries(o).map(([k, v]) => [k, Buffer.from(v)]));
const zipOf = (o: Record<string, string>): Buffer => buildZip(Object.entries(o).map(([name, data]) => ({ name, data, mode: REG })));

function refusal(fn: () => unknown): SkillError {
  try {
    fn();
  } catch (e) {
    if (e instanceof SkillError) return e;
    throw e;
  }
  throw new Error('expected a SkillError');
}

describe('parseSkills (HUDDLE_SKILLS)', () => {
  const entry = (over: Record<string, unknown> = {}) => ({ id: ID_A, name: 'pdf', sha256: SHA, ...over });

  it('reads the valid entries in order', () => {
    const raw = JSON.stringify([entry(), entry({ id: ID_B, name: 'docx-tools' })]);
    expect(parseSkills(raw)).toEqual([
      { id: ID_A, name: 'pdf', sha256: SHA },
      { id: ID_B, name: 'docx-tools', sha256: SHA },
    ]);
  });

  it('is none when unset, empty, not JSON, or not an array, and says so for the last two', () => {
    const ignored: string[] = [];
    expect(parseSkills(undefined, (w) => ignored.push(w))).toEqual([]);
    expect(parseSkills('  ', (w) => ignored.push(w))).toEqual([]);
    expect(ignored).toEqual([]);
    expect(parseSkills('{nope', (w) => ignored.push(w))).toEqual([]);
    expect(parseSkills('{"id":"x"}', (w) => ignored.push(w))).toEqual([]);
    expect(ignored).toEqual(['(the whole value)', '(the whole value)']);
  });

  it('skips an entry with a bad id, name or digest, and one that repeats a name or id', () => {
    const ignored: string[] = [];
    const raw = JSON.stringify([
      entry({ id: 'not-a-uuid' }),
      entry({ id: ID_B, name: 'Bad_Name' }),
      entry({ id: ID_B, name: '-lead' }),
      entry({ id: ID_B, name: 'a--b' }),
      entry({ id: ID_B, name: 'x'.repeat(65) }),
      entry({ id: ID_B, sha256: 'F'.repeat(64) }),
      entry({ id: ID_B, sha256: 'f'.repeat(63) }),
      entry({ id: ID_B, name: '../etc' }),
      entry({ id: ID_B, name: 7 }),
      'a string',
      null,
      entry(),
      entry({ id: ID_B }), // the name pdf again
      entry({ name: 'other' }), // the id again
    ]);
    expect(parseSkills(raw, (w) => ignored.push(w))).toEqual([{ id: ID_A, name: 'pdf', sha256: SHA }]);
    expect(ignored).toHaveLength(13);
    expect(ignored[0]).toBe('not-a-uuid');
  });

  it('keeps at most 64 skills', () => {
    const many = Array.from({ length: 70 }, (_, i) => ({ id: `aaaaaaaa-aaaa-4aaa-8aaa-${String(i).padStart(12, '0')}`, name: `s${i}`, sha256: SHA }));
    expect(parseSkills(JSON.stringify(many))).toHaveLength(64);
  });
});

describe('contentHash', () => {
  it("equals Go's golden value", () => {
    expect(contentHash(filesOf({ 'SKILL.md': 'hi', 'a/b': 'xyz' }))).toBe(GO_GOLDEN);
  });

  it('does not depend on insertion order', () => {
    expect(contentHash(filesOf({ 'a/b': 'xyz', 'SKILL.md': 'hi' }))).toBe(GO_GOLDEN);
  });

  it('orders paths by UTF-8 bytes, as Go does, not by UTF-16 units', () => {
    const files = filesOf({ '\u{10000}.txt': 'a', '\uffff.txt': 'b', 'SKILL.md': 'c' });
    expect(contentHash(files)).toBe(GO_ORDER_HASH);
  });

  it('changes with a path, a content byte, and the split between them', () => {
    const base = contentHash(filesOf({ 'SKILL.md': 'hi' }));
    expect(contentHash(filesOf({ 'SKILL.md': 'hj' }))).not.toBe(base);
    expect(contentHash(filesOf({ 'SKILL.mx': 'hi' }))).not.toBe(base);
    expect(contentHash(filesOf({ 'a': 'bc' }))).not.toBe(contentHash(filesOf({ 'ab': 'c' })));
  });
});

describe('unzipBundle', () => {
  it("reads the zip skills/bundle.go's pack writes, and its files hash to the digest Go computed", () => {
    const files = unzipBundle(goZip());
    expect([...files.keys()].sort()).toEqual(['SKILL.md', 'ref/deep/a.txt', 'scripts/run.sh', '\u{10000}.txt', '\uffff.txt', 'ünï.md'].sort());
    expect(files.get('scripts/run.sh')?.toString()).toBe('#!/bin/sh\necho hi\n');
    expect(files.get('ref/deep/a.txt')?.length).toBe(5000);
    expect(contentHash(files)).toBe(GO_ZIP_HASH);
  });

  it('reads stored and deflated entries and skips directory entries', () => {
    const zip = buildZip([
      { name: 'SKILL.md', data: skillMd('x'), method: 0, mode: REG },
      { name: 'sub/', mode: 0o040755, method: 0 },
      { name: 'sub/f.txt', data: 'deflated', mode: REG },
    ]);
    expect([...unzipBundle(zip).keys()].sort()).toEqual(['SKILL.md', 'sub/f.txt']);
  });

  it.each([
    ['a parent segment', '../evil.txt'],
    ['a parent segment in the middle', 'a/../../evil.txt'],
    ['an absolute path', '/etc/passwd'],
    ['a backslash', 'a\\b.txt'],
    ['a NUL', 'a\0b.txt'],
    ['a drive letter', 'C:/x.txt'],
    ['a dot segment', './a.txt'],
    ['an empty segment', 'a//b.txt'],
    ['a path past 255 bytes', 'a'.repeat(256)],
  ])('refuses %s as unsafe', (_why, name) => {
    const zip = buildZip([{ name: 'SKILL.md', data: skillMd('x'), mode: REG }, { name, data: 'x', mode: REG }]);
    expect(refusal(() => unzipBundle(zip)).reason).toBe('unsafe_bundle');
  });

  it('refuses a symlink, a device and a directory entry that is not a directory', () => {
    for (const mode of [0o120777, 0o020644, 0o060644, 0o010644]) {
      const zip = buildZip([{ name: 'SKILL.md', data: skillMd('x'), mode: REG }, { name: 'link', data: '/etc/passwd', mode }]);
      expect(refusal(() => unzipBundle(zip)).reason).toBe('unsafe_bundle');
    }
    const asDir = buildZip([{ name: 'SKILL.md', data: skillMd('x'), mode: REG }, { name: 'd/', data: '', mode: 0o120777, method: 0 }]);
    expect(refusal(() => unzipBundle(asDir)).reason).toBe('unsafe_bundle');
  });

  it('refuses two paths that differ only in case, a file that is also a directory, and a repeated path', () => {
    const e = (name: string): ZipEntry => ({ name, data: 'x', mode: REG });
    const skill: ZipEntry = { name: 'SKILL.md', data: skillMd('x'), mode: REG };
    expect(refusal(() => unzipBundle(buildZip([skill, e('A.txt'), e('a.txt')]))).reason).toBe('unsafe_bundle');
    expect(refusal(() => unzipBundle(buildZip([skill, e('a'), e('a/b')]))).reason).toBe('unsafe_bundle');
    const dir = (name: string): ZipEntry => ({ name, data: '', mode: 0o040755, method: 0 });
    expect(refusal(() => unzipBundle(buildZip([skill, dir('a/'), e('a')]))).message).toContain('both a file and a directory');
    expect(unzipBundle(buildZip([skill, dir('a/'), e('a/b')])).has('a/b')).toBe(true);
    expect(refusal(() => unzipBundle(buildZip([skill, e('x.txt'), e('x.txt')]))).reason).toBe('unsafe_bundle');
  });

  it('refuses more than 200 files', () => {
    const entries: ZipEntry[] = [{ name: 'SKILL.md', data: skillMd('x'), mode: REG }];
    for (let i = 0; i < MAX_FILES; i++) entries.push({ name: `f${i}.txt`, data: 'x', mode: REG });
    expect(refusal(() => unzipBundle(buildZip(entries))).reason).toBe('unsafe_bundle');
    entries.pop();
    expect(unzipBundle(buildZip(entries)).size).toBe(MAX_FILES);
  });

  it('refuses a file or a SKILL.md over its cap by the declared size, before inflating', () => {
    const big = Buffer.alloc(MAX_FILE_BYTES + 1, 97);
    expect(refusal(() => unzipBundle(buildZip([{ name: 'SKILL.md', data: skillMd('x'), mode: REG }, { name: 'big.bin', data: big, mode: REG }]))).reason).toBe('unsafe_bundle');
    const md = Buffer.alloc(MAX_SKILL_MD_BYTES + 1, 97);
    expect(refusal(() => unzipBundle(buildZip([{ name: 'SKILL.md', data: md, mode: REG }]))).reason).toBe('unsafe_bundle');
  });

  it('refuses a total over 8 MiB', () => {
    const entries: ZipEntry[] = [{ name: 'SKILL.md', data: skillMd('x'), mode: REG }];
    const chunk = Buffer.alloc(MAX_FILE_BYTES, 98);
    for (let i = 0; i < 5; i++) entries.push({ name: `c${i}.bin`, data: chunk, mode: REG });
    expect(refusal(() => unzipBundle(buildZip(entries))).reason).toBe('unsafe_bundle');
  });

  it('never inflates past the declared size: a stream that lies about it is refused', () => {
    // The directory says 10 bytes; the stream inflates to a megabyte.
    const bomb = deflateRawSync(Buffer.alloc(1 << 20, 0));
    const zip = buildZip([{ name: 'SKILL.md', data: skillMd('x'), mode: REG }, { name: 'bomb.bin', data: Buffer.alloc(10), raw: bomb, usize: 10, crc: 0 }]);
    // Stopped by the bound on the output, not found out afterwards by the size check.
    const err = refusal(() => unzipBundle(zip));
    expect(err.reason).toBe('invalid_bundle');
    expect(err.message).toContain('does not inflate');
  });

  it('refuses a size or checksum that does not match, encryption, an odd method, and a missing SKILL.md', () => {
    const skill: ZipEntry = { name: 'SKILL.md', data: skillMd('x'), mode: REG };
    expect(refusal(() => unzipBundle(buildZip([skill, { name: 'a.txt', data: 'abc', mode: REG, usize: 4 }]))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(buildZip([skill, { name: 'a.txt', data: 'abc', mode: REG, crc: 1 }]))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(buildZip([skill, { name: 'a.txt', data: 'abc', mode: REG, flags: 1 }]))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(buildZip([skill, { name: 'a.txt', data: 'abc', mode: REG, flags: 0x40 }]))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(buildZip([{ name: 'README.md', data: 'x', mode: REG }]))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(buildZip([{ name: 'nested/SKILL.md', data: 'x', mode: REG }, { name: 'z', data: '', mode: REG }]))).reason).toBe('invalid_bundle'); // a SKILL.md only below the root is not at it
  });

  it('refuses what is not a zip, an empty input, a damaged directory and a wrong entry count', () => {
    expect(refusal(() => unzipBundle(new Uint8Array(0))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(Buffer.from('this is not a zip file at all, not even close'))).reason).toBe('invalid_bundle');
    const good = zipOf({ 'SKILL.md': skillMd('x') });
    expect(refusal(() => unzipBundle(good.subarray(0, good.length - 10))).reason).toBe('invalid_bundle');
    expect(refusal(() => unzipBundle(buildZip([{ name: 'SKILL.md', data: 'x', mode: REG }], { eocdEntries: 2 }))).reason).toBe('invalid_bundle');
  });

  it('refuses a bundle over 8 MiB at once', () => {
    expect(refusal(() => unzipBundle(Buffer.alloc((8 << 20) + 1))).reason).toBe('unsafe_bundle');
  });
});

let tmp: string;
beforeEach(() => {
  tmp = mkdtempSync(join(tmpdir(), 'skills-test-'));
});
afterEach(() => {
  removeTree(tmp);
});

describe('writeSkill', () => {
  it('writes the files read-only in read-only directories', () => {
    const dir = join(tmp, 'skills');
    mkdirSync(dir);
    writeSkill(dir, 'pdf', filesOf({ 'SKILL.md': 'hi', 'scripts/run.sh': 'echo' }));
    expect(readFileSync(join(dir, 'pdf', 'scripts', 'run.sh'), 'utf8')).toBe('echo');
    expect(statSync(join(dir, 'pdf', 'SKILL.md')).mode & 0o777).toBe(0o444);
    expect(statSync(join(dir, 'pdf', 'scripts', 'run.sh')).mode & 0o777).toBe(0o444);
    expect(statSync(join(dir, 'pdf')).mode & 0o777).toBe(0o555);
    expect(statSync(join(dir, 'pdf', 'scripts')).mode & 0o777).toBe(0o555);
    // Not writable even by the owner (a root test runner would ignore the bits).
    if (process.getuid?.() !== 0) {
      expect(() => writeFileSync(join(dir, 'pdf', 'SKILL.md'), 'x')).toThrow();
      expect(() => writeFileSync(join(dir, 'pdf', 'new.txt'), 'x')).toThrow();
    }
  });

  it('refuses a path that leaves the skill folder, whatever the caller checked', () => {
    const dir = join(tmp, 'skills');
    mkdirSync(dir);
    for (const rel of ['../escape.txt', 'a/../../escape.txt', '/abs.txt']) {
      expect(refusal(() => writeSkill(dir, 'pdf', filesOf({ 'SKILL.md': 'hi', [rel]: 'x' }))).reason).toBe('unsafe_bundle');
    }
    expect(existsSync(join(dir, 'escape.txt'))).toBe(false);
    expect(existsSync(join(tmp, 'escape.txt'))).toBe(false);
    // Nothing at all was written for the refused skill.
    expect(existsSync(join(dir, 'pdf'))).toBe(false);
    expect(refusal(() => writeSkill(dir, '../pdf', filesOf({ 'SKILL.md': 'hi' }))).reason).toBe('unsafe_bundle');
    expect(refusal(() => writeSkill(dir, 'a/b', filesOf({ 'SKILL.md': 'hi' }))).reason).toBe('unsafe_bundle');
  });

  it('does not follow a link already at the destination', () => {
    const dir = join(tmp, 'skills');
    const outside = join(tmp, 'outside.txt');
    writeFileSync(outside, 'keep');
    mkdirSync(join(dir, 'pdf'), { recursive: true });
    symlinkSync(outside, join(dir, 'pdf', 'SKILL.md'));
    expect(() => writeSkill(dir, 'pdf', filesOf({ 'SKILL.md': 'overwritten' }))).toThrow();
    expect(readFileSync(outside, 'utf8')).toBe('keep');
  });
});

/** A fetcher that answers from a table by skill id. */
function fakeFetcher(table: Record<string, () => Promise<SkillBundle> | SkillBundle>): SkillFetcher & { asked: string[] } {
  const asked: string[] = [];
  return {
    asked,
    fetch: async (id: string) => {
      asked.push(id);
      const f = table[id];
      if (!f) throw new Error('no answer');
      return f();
    },
  };
}
const answer = (id: string, zip: Buffer, sha?: string): SkillBundle =>
  create(SkillBundleSchema, { requestId: 'r', skillId: id, bundle: zip, sha256: sha ? Buffer.from(sha, 'hex') : new Uint8Array(0) });
const zipAndHash = (name: string, extra: Record<string, string> = {}): { zip: Buffer; sha256: string } => {
  const o = { 'SKILL.md': skillMd(name), ...extra };
  return { zip: zipOf(o), sha256: contentHash(filesOf(o)) };
};

describe('loadSkills', () => {
  const log: string[] = [];
  beforeEach(() => {
    log.length = 0;
  });
  const opts = (fetcher: SkillFetcher, extra: Partial<Parameters<typeof loadSkills>[1]> = {}) => ({ configDir: join(tmp, 'config'), fetcher, log: (l: string) => log.push(l), ...extra });

  it('places every skill in a plugin folder, read-only, and reports the names in launch order', async () => {
    const a = zipAndHash('pdf', { 'scripts/run.sh': 'echo' });
    const b = zipAndHash('docx');
    const skills: LaunchSkill[] = [
      { id: ID_A, name: 'pdf', sha256: a.sha256 },
      { id: ID_B, name: 'docx', sha256: b.sha256 },
    ];
    // The second answers first.
    const f = fakeFetcher({ [ID_A]: async () => { await new Promise((r) => setTimeout(r, 30)); return answer(ID_A, a.zip); }, [ID_B]: () => answer(ID_B, b.zip) });
    const r = await loadSkills(skills, opts(f));
    expect(r.loaded).toEqual(['pdf', 'docx']);
    expect(r.skipped).toEqual([]);
    const plugin = skillsPluginDir(join(tmp, 'config'));
    expect(r.pluginDir).toBe(plugin);
    expect(JSON.parse(readFileSync(join(plugin, '.claude-plugin', 'plugin.json'), 'utf8')).name).toBe('huddle');
    expect(readFileSync(join(plugin, 'skills', 'pdf', 'scripts', 'run.sh'), 'utf8')).toBe('echo');
    expect(readFileSync(join(plugin, 'skills', 'docx', 'SKILL.md'), 'utf8')).toBe(skillMd('docx'));
    expect(statSync(join(plugin, 'skills', 'pdf', 'SKILL.md')).mode & 0o777).toBe(0o444);
    expect(statSync(join(plugin, 'skills', 'pdf')).mode & 0o777).toBe(0o555);
    expect(statSync(plugin).mode & 0o777).toBe(0o555);
    // Nothing of the staging folder is left beside it.
    expect(readdirSync(join(tmp, 'config'))).toEqual(['huddle-skills']);
  });

  it('accepts the zip Go wrote against the hash Go computed', async () => {
    const f = fakeFetcher({ [ID_A]: () => answer(ID_A, goZip(), GO_ZIP_HASH) });
    const r = await loadSkills([{ id: ID_A, name: 'pdf', sha256: GO_ZIP_HASH }], opts(f));
    expect(r.loaded).toEqual(['pdf']);
  });

  it('skips a skill whose content does not hash to the launched digest, and loads the rest', async () => {
    const good = zipAndHash('docx');
    const f = fakeFetcher({
      [ID_A]: () => answer(ID_A, zipOf({ 'SKILL.md': skillMd('pdf') })), // not what the launch pinned
      [ID_B]: () => answer(ID_B, good.zip),
    });
    const r = await loadSkills(
      [
        { id: ID_A, name: 'pdf', sha256: SHA },
        { id: ID_B, name: 'docx', sha256: good.sha256 },
      ],
      opts(f),
    );
    expect(r.loaded).toEqual(['docx']);
    expect(r.skipped).toEqual([{ id: ID_A, name: 'pdf', reason: 'hash_mismatch' }]);
    expect(existsSync(join(r.pluginDir as string, 'skills', 'pdf'))).toBe(false);
    expect(log.join('\n')).toContain('skipped pdf');
  });

  it('refuses a digest the server sends that is not the content hash it sent', async () => {
    const a = zipAndHash('pdf');
    const f = fakeFetcher({ [ID_A]: () => answer(ID_A, a.zip, SHA) });
    const r = await loadSkills([{ id: ID_A, name: 'pdf', sha256: a.sha256 }], opts(f));
    expect(r.skipped).toEqual([{ id: ID_A, name: 'pdf', reason: 'hash_mismatch' }]);
  });

  it('skips a skill the server could not give, one that was never answered, and one answered for another id', async () => {
    const f = fakeFetcher({
      [ID_A]: () => create(SkillBundleSchema, { skillId: ID_A, error: 'not available', errorKind: SkillErrorKind.GONE }),
      [ID_C]: () => answer(ID_A, zipOf({ 'SKILL.md': skillMd('x') })),
    });
    const r = await loadSkills(
      [
        { id: ID_A, name: 'gone', sha256: SHA },
        { id: ID_B, name: 'silent', sha256: SHA },
        { id: ID_C, name: 'mixed', sha256: SHA },
      ],
      opts(f),
    );
    expect(r.loaded).toEqual([]);
    expect(r.pluginDir).toBeUndefined();
    expect(r.skipped.map((s) => [s.name, s.reason])).toEqual([
      ['gone', 'fetch_failed'],
      ['silent', 'fetch_failed'],
      ['mixed', 'fetch_failed'],
    ]);
    // Nothing was left behind, not even the staging folder.
    expect(existsSync(join(tmp, 'config')) ? readdirSync(join(tmp, 'config')) : []).toEqual([]);
  });

  it('skips a bundle that is not a zip or holds an unsafe path, with the matching reason', async () => {
    const evil = buildZip([{ name: 'SKILL.md', data: skillMd('x'), mode: REG }, { name: '../../escape', data: 'x', mode: REG }]);
    const f = fakeFetcher({ [ID_A]: () => answer(ID_A, Buffer.from('garbage garbage garbage garbage')), [ID_B]: () => answer(ID_B, evil) });
    const r = await loadSkills(
      [
        { id: ID_A, name: 'junk', sha256: SHA },
        { id: ID_B, name: 'evil', sha256: SHA },
      ],
      opts(f),
    );
    expect(r.skipped.map((s) => s.reason).sort()).toEqual(['invalid_bundle', 'unsafe_bundle']);
    expect(existsSync(join(tmp, 'escape'))).toBe(false);
  });

  it('removes a skill of an earlier start, read-only files and all', async () => {
    const plugin = skillsPluginDir(join(tmp, 'config'));
    const stale = new Map([['SKILL.md', Buffer.from('old')]]);
    mkdirSync(join(plugin, 'skills'), { recursive: true });
    writeSkill(join(plugin, 'skills'), 'old-skill', stale);
    chmodSync(join(plugin, 'skills'), 0o555);
    chmodSync(plugin, 0o555);
    const b = zipAndHash('docx');
    const r = await loadSkills([{ id: ID_B, name: 'docx', sha256: b.sha256 }], opts(fakeFetcher({ [ID_B]: () => answer(ID_B, b.zip) })));
    expect(r.loaded).toEqual(['docx']);
    expect(existsSync(join(plugin, 'skills', 'old-skill'))).toBe(false);
    expect(readdirSync(join(plugin, 'skills'))).toEqual(['docx']);
  });

  it('removes the old folder when the session has no skills now, and places nothing', async () => {
    const plugin = skillsPluginDir(join(tmp, 'config'));
    mkdirSync(join(plugin, 'skills'), { recursive: true });
    writeSkill(join(plugin, 'skills'), 'old-skill', new Map([['SKILL.md', Buffer.from('old')]]));
    const f = fakeFetcher({});
    const r = await loadSkills([], opts(f));
    expect(r).toEqual({ pluginDir: undefined, loaded: [], skipped: [] });
    expect(existsSync(plugin)).toBe(false);
    expect(f.asked).toEqual([]);
  });

  it('removes a link at the plugin path without touching its target', async () => {
    const target = join(tmp, 'precious');
    mkdirSync(target);
    writeFileSync(join(target, 'keep.txt'), 'keep');
    mkdirSync(join(tmp, 'config'));
    symlinkSync(target, skillsPluginDir(join(tmp, 'config')));
    await loadSkills([], opts(fakeFetcher({})));
    expect(lstatSync(skillsPluginDir(join(tmp, 'config')), { throwIfNoEntry: false })).toBeUndefined();
    expect(readFileSync(join(target, 'keep.txt'), 'utf8')).toBe('keep');
  });

  it('skips what the time budget leaves unfetched, without asking', async () => {
    let t = 0;
    const a = zipAndHash('pdf');
    const f = fakeFetcher({ [ID_A]: () => { t += 100; return answer(ID_A, a.zip); } });
    const r = await loadSkills(
      [
        { id: ID_A, name: 'pdf', sha256: a.sha256 },
        { id: ID_B, name: 'late', sha256: SHA },
      ],
      opts(f, { concurrency: 1, budgetMs: 50, now: () => t }),
    );
    expect(r.loaded).toEqual(['pdf']);
    expect(r.skipped).toEqual([{ id: ID_B, name: 'late', reason: 'fetch_failed' }]);
    expect(f.asked).toEqual([ID_A]);
  });

  it('never throws, even when the config dir cannot be written', async () => {
    const blocker = join(tmp, 'file-not-dir');
    writeFileSync(blocker, 'x');
    const a = zipAndHash('pdf');
    const r = await loadSkills([{ id: ID_A, name: 'pdf', sha256: a.sha256 }], { configDir: join(blocker, 'cfg'), fetcher: fakeFetcher({ [ID_A]: () => answer(ID_A, a.zip) }), log: (l) => log.push(l) });
    expect(r.loaded).toEqual([]);
    expect(r.skipped).toEqual([{ id: ID_A, name: 'pdf', reason: 'write_failed' }]);
  });
});

describe('SkillBroker', () => {
  it('sends the request, settles it from the answer by request id, and drops a late or unknown answer', async () => {
    const sent: SkillFetch[] = [];
    const broker = new SkillBroker((r) => (sent.push(r), true), 1000);
    const p = broker.fetch(ID_A);
    expect(sent).toHaveLength(1);
    expect(sent[0]?.skillId).toBe(ID_A);
    broker.resolve(create(SkillBundleSchema, { requestId: 'nobody', skillId: ID_A }));
    broker.resolve(create(SkillBundleSchema, { requestId: sent[0]?.requestId, skillId: ID_A, bundle: new Uint8Array([9]) }));
    await expect(p).resolves.toMatchObject({ skillId: ID_A });
    broker.resolve(create(SkillBundleSchema, { requestId: sent[0]?.requestId })); // already settled
  });

  it('retries a send while there is no stream, then sends once', async () => {
    let up = false;
    const sent: SkillFetch[] = [];
    const broker = new SkillBroker((r) => {
      if (!up) return false;
      sent.push(r);
      return true;
    }, 2000, 5);
    const p = broker.fetch(ID_A);
    await new Promise((r) => setTimeout(r, 30));
    expect(sent).toHaveLength(0);
    up = true;
    await new Promise((r) => setTimeout(r, 30));
    expect(sent).toHaveLength(1);
    broker.resolve(create(SkillBundleSchema, { requestId: sent[0]?.requestId }));
    await p;
    await new Promise((r) => setTimeout(r, 30));
    expect(sent).toHaveLength(1);
  });

  it('fails a request that is not answered in time, even one never sent', async () => {
    const broker = new SkillBroker(() => false, 40, 5);
    await expect(broker.fetch(ID_A)).rejects.toThrow('no answer in time');
  });

  it('fails every pending request when the run ends', async () => {
    const broker = new SkillBroker(() => true, 5000);
    const a = broker.fetch(ID_A);
    const b = broker.fetch(ID_B);
    broker.failAll();
    await expect(a).rejects.toThrow('the run ended');
    await expect(b).rejects.toThrow('the run ended');
  });
});

describe('the report and the config dir', () => {
  it('builds SkillsLoaded from a result', () => {
    const m = skillsLoadedMessage({ pluginDir: '/p', loaded: ['pdf'], skipped: [{ id: ID_B, name: 'docx', reason: 'hash_mismatch' }] });
    expect(m.loaded).toEqual(['pdf']);
    expect(m.skipped).toMatchObject([{ skillId: ID_B, name: 'docx', reason: 'hash_mismatch' }]);
  });

  it('uses CLAUDE_CONFIG_DIR, else the SDK default under HOME', () => {
    expect(claudeConfigDir({ CLAUDE_CONFIG_DIR: '/sessions', HOME: '/home/h' })).toBe('/sessions');
    expect(claudeConfigDir({ HOME: '/home/h' })).toBe('/home/h/.claude');
    expect(claudeConfigDir({ CLAUDE_CONFIG_DIR: '', HOME: '/home/h' })).toBe('/home/h/.claude');
  });
});
