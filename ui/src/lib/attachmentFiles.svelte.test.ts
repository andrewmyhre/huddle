import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError, listProjectFiles, type ProjectFileEntry } from '$lib/api';
import { AttachmentFiles, CACHE_MAX_FOLDERS, ERROR_TTL_MS, LISTING_TTL_MS, MAX_CONCURRENT_LISTS } from './attachmentFiles.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
const list = vi.mocked(listProjectFiles);

const file = (name: string): ProjectFileEntry => ({ name, kind: 'file', size: 1, mod_time: '2026-11-19T00:00:00Z' });
const folders = (m: Record<string, string[]>) =>
	list.mockImplementation(async (_c, _p, folder = '') => {
		if (!(folder in m)) throw new ApiError(404, 'GET', undefined);
		return { path: folder, truncated: false, entries: m[folder].map(file) };
	});

beforeEach(() => vi.clearAllMocks());

describe('AttachmentFiles.resolve (IMM-2434)', () => {
	it('is present where the file is, missing where it is not, unknown when the files cannot be read', async () => {
		folders({ d: ['a.txt'] });
		const f = new AttachmentFiles();
		expect(await f.resolve(undefined, 'p', 'd/a.txt')).toEqual({ state: 'present', path: 'd/a.txt', how: undefined });
		expect((await f.resolve(undefined, 'p', 'd/gone.txt')).state).toBe('missing');
		expect((await f.resolve(undefined, 'p', 'nofolder/a.txt')).state).toBe('missing');
		list.mockRejectedValue(new ApiError(503, 'GET', undefined));
		const g = new AttachmentFiles();
		expect((await g.resolve(undefined, 'p', 'd/a.txt')).state).toBe('unknown');
	});

	it('asks once per folder within the ttl and again after it or a refresh', async () => {
		folders({ d: ['a.txt', 'b.txt'] });
		let t = 1000;
		const f = new AttachmentFiles(() => t);
		await f.resolve(undefined, 'p', 'd/a.txt');
		await f.resolve(undefined, 'p', 'd/b.txt');
		expect(list).toHaveBeenCalledTimes(1);
		await f.resolve(undefined, 'q', 'd/a.txt');
		expect(list).toHaveBeenCalledTimes(2);
		t += LISTING_TTL_MS - 1;
		await f.resolve(undefined, 'p', 'd/a.txt');
		expect(list).toHaveBeenCalledTimes(2);
		t += 1;
		await f.resolve(undefined, 'p', 'd/a.txt');
		expect(list).toHaveBeenCalledTimes(3);
		f.refresh();
		await f.resolve(undefined, 'p', 'd/a.txt');
		expect(list).toHaveBeenCalledTimes(4);
	});

	it('follows a move made from the log, and says moved', async () => {
		folders({ d: ['a.txt'], e: [] });
		const f = new AttachmentFiles();
		await f.resolve(undefined, 'p', 'd/a.txt');
		folders({ d: [], e: ['a.txt'] });
		f.moved('p', 'd/a.txt', 'e/a.txt');
		expect(await f.resolve(undefined, 'p', 'd/a.txt')).toEqual({ state: 'present', path: 'e/a.txt', how: 'moved' });
	});

	it('follows a chain of moves, but not a loop forever', async () => {
		folders({ a: [], b: [], c: ['x'] });
		const f = new AttachmentFiles();
		f.moved('p', 'a/x', 'b/x');
		f.moved('p', 'b/x', 'c/x');
		expect(await f.resolve(undefined, 'p', 'a/x')).toEqual({ state: 'present', path: 'c/x', how: 'moved' });
		folders({ a: [], b: [] });
		const g = new AttachmentFiles();
		g.moved('p', 'a/x', 'b/x');
		g.moved('p', 'b/x', 'a/x');
		const r = await g.resolve(undefined, 'p', 'a/x');
		expect(r.state).toBe('missing');
	});

	it('prefers a file at the sent path over an old redirect from it', async () => {
		folders({ d: ['a.txt'] });
		const f = new AttachmentFiles();
		f.moved('p', 'd/a.txt', 'e/a.txt');
		expect(await f.resolve(undefined, 'p', 'd/a.txt')).toEqual({ state: 'present', path: 'd/a.txt', how: undefined });
	});

	it('says deleted for a file deleted from the log, and moved-or-deleted (no how) for one that went elsewhere', async () => {
		folders({ d: [] });
		const f = new AttachmentFiles();
		f.deleted('p', 'd/a.txt');
		expect(await f.resolve(undefined, 'p', 'd/a.txt')).toEqual({ state: 'missing', path: 'd/a.txt', how: 'deleted' });
		expect(await f.resolve(undefined, 'p', 'd/b.txt')).toEqual({ state: 'missing', path: 'd/b.txt', how: undefined });
		// per project
		expect((await f.resolve(undefined, 'q', 'd/a.txt')).how).toBeUndefined();
	});

	it('a move onto a path that was deleted earlier forgets the delete', async () => {
		folders({ d: [], e: [] });
		const f = new AttachmentFiles();
		f.deleted('p', 'e/a.txt');
		f.moved('p', 'd/a.txt', 'e/a.txt');
		// the moved file at e/a.txt is gone again (removed elsewhere): the log cannot say deleted
		expect(await f.resolve(undefined, 'p', 'd/a.txt')).toEqual({ state: 'missing', path: 'e/a.txt', how: 'moved' });
	});

	it('a delete or move bumps the version so rows resolve again', () => {
		const f = new AttachmentFiles();
		const v = f.version;
		f.deleted('p', 'x');
		expect(f.version).toBe(v + 1);
		f.moved('p', 'x', 'y');
		expect(f.version).toBe(v + 2);
	});
});

describe('request volume (IMM-2434)', () => {
	it('after a move only the old and the new folder are listed again', async () => {
		folders({ a: ['x'], b: [], c: ['y'] });
		const f = new AttachmentFiles();
		for (const p of ['a/x', 'b/z', 'c/y']) await f.resolve(undefined, 'p', p);
		expect(list).toHaveBeenCalledTimes(3);
		f.moved('p', 'a/x', 'b/x');
		for (const p of ['a/x', 'b/z', 'c/y']) await f.resolve(undefined, 'p', p);
		const asked = list.mock.calls.slice(3).map((c) => c[2]).sort();
		expect(asked).toEqual(['a', 'b']);
	});

	it('after a delete only that folder is listed again, and another project is untouched', async () => {
		folders({ a: ['x'], c: ['y'] });
		const f = new AttachmentFiles();
		await f.resolve(undefined, 'p', 'a/x');
		await f.resolve(undefined, 'p', 'c/y');
		await f.resolve(undefined, 'q', 'a/x');
		f.deleted('p', 'a/x');
		await f.resolve(undefined, 'p', 'a/x');
		await f.resolve(undefined, 'p', 'c/y');
		await f.resolve(undefined, 'q', 'a/x');
		expect(list).toHaveBeenCalledTimes(4);
	});

	it('keeps a failed listing for a short while only, but a 404 for the full time', async () => {
		let t = 0;
		const f = new AttachmentFiles(() => t);
		list.mockRejectedValue(new ApiError(503, 'GET', undefined));
		await f.resolve(undefined, 'p', 'a/x');
		t += ERROR_TTL_MS - 1;
		await f.resolve(undefined, 'p', 'a/x');
		expect(list).toHaveBeenCalledTimes(1);
		t += 1;
		list.mockResolvedValue({ path: 'a', truncated: false, entries: [file('x')] });
		expect((await f.resolve(undefined, 'p', 'a/x')).state).toBe('present');
		expect(list).toHaveBeenCalledTimes(2);
		list.mockRejectedValue(new ApiError(404, 'GET', undefined));
		await f.resolve(undefined, 'p', 'n/x');
		t += ERROR_TTL_MS + 1;
		await f.resolve(undefined, 'p', 'n/x');
		expect(list).toHaveBeenCalledTimes(3);
	});

	it('keeps at most the last-used folders', async () => {
		folders(Object.fromEntries(Array.from({ length: CACHE_MAX_FOLDERS + 1 }, (_, i) => [`d${i}`, ['x']])));
		const f = new AttachmentFiles();
		for (let i = 0; i < CACHE_MAX_FOLDERS; i++) await f.resolve(undefined, 'p', `d${i}/x`);
		await f.resolve(undefined, 'p', 'd0/x'); // d0 used again: d1 is now the oldest
		await f.resolve(undefined, 'p', `d${CACHE_MAX_FOLDERS}/x`);
		expect(list).toHaveBeenCalledTimes(CACHE_MAX_FOLDERS + 1);
		await f.resolve(undefined, 'p', 'd0/x');
		expect(list).toHaveBeenCalledTimes(CACHE_MAX_FOLDERS + 1);
		await f.resolve(undefined, 'p', 'd1/x');
		expect(list).toHaveBeenCalledTimes(CACHE_MAX_FOLDERS + 2);
	});

	it('runs at most four listings at once and finishes them all', async () => {
		let running = 0;
		let peak = 0;
		const gates: (() => void)[] = [];
		list.mockImplementation(async (_c, _p, folder = '') => {
			running++;
			peak = Math.max(peak, running);
			await new Promise<void>((r) => gates.push(r));
			running--;
			return { path: folder, truncated: false, entries: [file('x')] };
		});
		const f = new AttachmentFiles();
		const all = Promise.all(Array.from({ length: 10 }, (_, i) => f.resolve(undefined, 'p', `d${i}/x`)));
		await vi.waitFor(() => expect(gates.length).toBe(MAX_CONCURRENT_LISTS));
		expect(peak).toBe(MAX_CONCURRENT_LISTS);
		while (gates.length) {
			gates.shift()!();
			await new Promise((r) => setTimeout(r, 0));
		}
		const done = await all;
		expect(done.every((r) => r.state === 'present')).toBe(true);
		expect(peak).toBe(MAX_CONCURRENT_LISTS);
		expect(list).toHaveBeenCalledTimes(10);
	});

	it('reuses a listing still in flight even after the ttl has passed', async () => {
		let t = 0;
		let release: () => void = () => {};
		list.mockImplementation(async (_c, _p, folder = '') => {
			await new Promise<void>((r) => (release = r));
			return { path: folder, truncated: false, entries: [file('x')] };
		});
		const f = new AttachmentFiles(() => t);
		const first = f.resolve(undefined, 'p', 'd/x');
		await vi.waitFor(() => expect(list).toHaveBeenCalledTimes(1));
		t += LISTING_TTL_MS + 1;
		const second = f.resolve(undefined, 'p', 'd/x');
		release();
		await Promise.all([first, second]);
		expect(list).toHaveBeenCalledTimes(1);
	});

	it('a late arrival waits for a slot when four are running', async () => {
		let running = 0;
		let peak = 0;
		const gates: (() => void)[] = [];
		list.mockImplementation(async (_c, _p, folder = '') => {
			running++;
			peak = Math.max(peak, running);
			await new Promise<void>((r) => gates.push(r));
			running--;
			return { path: folder, truncated: false, entries: [file('x')] };
		});
		const f = new AttachmentFiles();
		const early = Array.from({ length: 6 }, (_, i) => f.resolve(undefined, 'p', `d${i}/x`));
		await vi.waitFor(() => expect(gates.length).toBe(4));
		gates.shift()!(); // one finishes, a waiter takes its slot
		await vi.waitFor(() => expect(gates.length).toBe(4));
		const late = f.resolve(undefined, 'p', 'late/x');
		await new Promise((r) => setTimeout(r, 5));
		expect(peak).toBe(4);
		while (gates.length || running) {
			gates.shift()?.();
			await new Promise((r) => setTimeout(r, 0));
		}
		await Promise.all([...early, late]);
		expect(peak).toBe(4);
	});
});
