import { describe, expect, it } from 'vitest';
import { parseVolumeMounts, volumePromptLine } from './volumeMounts.js';

// IMM-3182: the volumes HUDDLE_VOLUME_MOUNTS names, read defensively, and the system prompt line.
describe('parseVolumeMounts', () => {
  it('keeps plain /mnt/<folder> mounts with a name, each path once', () => {
    const raw = JSON.stringify([
      { name: 'data', path: '/mnt/data', read_only: false },
      { name: 'cache', path: '/mnt/cache', read_only: true },
      { name: 'again', path: '/mnt/data' },
      { name: 'etc', path: '/etc' },
      { name: 'root', path: '/mnt/' },
      { name: 'deep', path: '/mnt/a/b' },
      { name: 'up', path: '/mnt/..' },
      { name: 'dot', path: '/mnt/.hidden' },
      { name: '', path: '/mnt/noname' },
      { path: '/mnt/x' },
      'junk',
    ]);
    const got = parseVolumeMounts(raw);
    expect(got.mounts).toEqual([
      { name: 'data', path: '/mnt/data', readOnly: false },
      { name: 'cache', path: '/mnt/cache', readOnly: true },
    ]);
    expect(got.ignored).toEqual(['again', 'etc', 'root', 'deep', 'up', 'dot', '(entry)', '(entry)', '(entry)']);
  });

  it('mounts nothing when unset, empty, or not a list', () => {
    expect(parseVolumeMounts(undefined)).toEqual({ mounts: [], ignored: [] });
    expect(parseVolumeMounts('  ')).toEqual({ mounts: [], ignored: [] });
    expect(parseVolumeMounts('{nope').mounts).toEqual([]);
    expect(parseVolumeMounts('{"name":"a"}')).toEqual({ mounts: [], ignored: ['(the whole value)'] });
  });
});

describe('volumePromptLine', () => {
  it('names each path and says which are read-only', () => {
    expect(
      volumePromptLine([
        { name: 'a', path: '/mnt/a', readOnly: false },
        { name: 'b', path: '/mnt/b', readOnly: true },
      ]),
    ).toBe('Project volumes are mounted: /mnt/a, /mnt/b (read-only). They persist across sessions of the project. See session.md.');
  });

  it('is empty with no mounts', () => {
    expect(volumePromptLine([])).toBe('');
  });
});
