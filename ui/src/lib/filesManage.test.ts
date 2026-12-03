import { describe, expect, it, vi } from 'vitest';
import { ApiError } from '$lib/api';
import { FileActionError, MAX_UPLOAD_BYTES, actionErrorText, deleteProjectEntry, destinationPath, makeProjectFolder, moveProjectFile, nameProblem, splitPath, uploadProjectFile, zipPreflight, zipUrl } from './filesManage';

const ok = (status = 200, body: unknown = null, headers: Record<string, string> = {}) =>
	vi.fn<typeof fetch>().mockResolvedValue(new Response(body === null ? null : JSON.stringify(body), { status, headers }));
const file = (size: number) => new File([new Uint8Array(Math.min(size, 10))], 'a b.txt') as File & { size: number };
const sized = (size: number) => Object.defineProperty(file(0), 'size', { value: size });

describe('uploadProjectFile', () => {
	it('POSTs the File itself as the body, with the path encoded', async () => {
		const f = ok(201);
		const blob = file(5);
		await uploadProjectFile('p-1', 'docs/a b.txt', blob, { fetch: f });
		const [url, init] = f.mock.calls[0];
		expect(url).toBe('/api/v1/projects/p-1/files/content?path=docs%2Fa%20b.txt');
		expect(init?.method).toBe('POST');
		expect(init?.body).toBe(blob); // the File, not a read copy: the browser streams it
	});

	it('replace is a PUT with overwrite=true', async () => {
		const f = ok(200);
		await uploadProjectFile('p-1', 'x', file(1), { fetch: f, replace: true });
		expect(f.mock.calls[0][0]).toBe('/api/v1/projects/p-1/files/content?path=x&overwrite=true');
		expect(f.mock.calls[0][1]?.method).toBe('PUT');
	});

	it('refuses a file over 25 MiB before sending anything, and allows exactly 25 MiB', async () => {
		const f = ok(201);
		await expect(uploadProjectFile('p', 'x', sized(MAX_UPLOAD_BYTES + 1), { fetch: f })).rejects.toMatchObject({ status: 413 });
		expect(f).not.toHaveBeenCalled();
		await uploadProjectFile('p', 'x', sized(MAX_UPLOAD_BYTES), { fetch: f });
		expect(f).toHaveBeenCalledOnce();
	});

	it('throws the status, the problem and Retry-After', async () => {
		const f = ok(503, { detail: 'busy' }, { 'Retry-After': '7' });
		const e = await uploadProjectFile('p', 'x', file(1), { fetch: f }).catch((x) => x);
		expect(e).toBeInstanceOf(FileActionError);
		expect(e.status).toBe(503);
		expect(e.problem.detail).toBe('busy');
		expect(e.retryAfter).toBe(7);
	});

	it('survives a non-JSON error body and a missing or zero Retry-After', async () => {
		const f = vi.fn<typeof fetch>().mockResolvedValue(new Response('<html>', { status: 502, headers: { 'Retry-After': '0' } }));
		const e = await uploadProjectFile('p', 'x', file(1), { fetch: f }).catch((x) => x);
		expect(e.status).toBe(502);
		expect(e.problem).toBeUndefined();
		expect(e.retryAfter).toBeNull();
	});
});

describe('the other calls', () => {
	it('mkdir, move and delete use their routes and methods', async () => {
		const f = ok(204);
		await makeProjectFolder('p', 'a/new dir', { fetch: f });
		await moveProjectFile('p', 'a/x', 'b/y z', { fetch: f });
		await deleteProjectEntry('p', 'a', true, { fetch: f });
		await deleteProjectEntry('p', 'a/f', false, { fetch: f });
		expect(f.mock.calls.map((c) => [c[0], c[1]?.method])).toEqual([
			['/api/v1/projects/p/files/mkdir?path=a%2Fnew%20dir', 'POST'],
			['/api/v1/projects/p/files/move?from=a%2Fx&to=b%2Fy%20z', 'POST'],
			['/api/v1/projects/p/files/entry?path=a&recursive=true', 'DELETE'],
			['/api/v1/projects/p/files/entry?path=a%2Ff', 'DELETE']
		]);
	});

	it('a failed call throws with its status', async () => {
		await expect(moveProjectFile('p', 'a', 'b', { fetch: ok(409) })).rejects.toMatchObject({ status: 409 });
		await expect(deleteProjectEntry('p', 'a', false, { fetch: ok(403) })).rejects.toMatchObject({ status: 403 });
		await expect(makeProjectFolder('p', 'a', { fetch: ok(422) })).rejects.toMatchObject({ status: 422 });
	});

	it('preflight repeats path, returns the body (also when exceeded), and the zip URL repeats path', async () => {
		const body = { files: 2, dirs: 1, bytes: 10, skipped: 0, exceeded: true, max_bytes: 5, max_entries: 3 };
		const f = ok(200, body);
		expect(await zipPreflight('p', ['a b', '.'], { fetch: f })).toEqual(body);
		expect(f.mock.calls[0][0]).toBe('/api/v1/projects/p/files/zip/preflight?path=a%20b&path=.');
		expect(zipUrl('p', ['a b', 'c'])).toBe('/api/v1/projects/p/files/zip?path=a%20b&path=c');
		await expect(zipPreflight('p', ['x'], { fetch: ok(413) })).rejects.toMatchObject({ status: 413 });
	});
});

describe('names and paths', () => {
	it('splitPath', () => {
		expect(splitPath('a/b/c')).toEqual({ dir: 'a/b', name: 'c' });
		expect(splitPath('c')).toEqual({ dir: '', name: 'c' });
	});
	it('nameProblem rejects empty, slashes and dots', () => {
		expect(nameProblem('ok name')).toBe('');
		for (const bad of ['', '  ', 'a/b', 'a\\b', '.', '..']) expect(nameProblem(bad)).not.toBe('');
	});
	it('destinationPath trims slashes and refuses escapes', () => {
		expect(destinationPath(' a/b ')).toEqual({ path: 'a/b' });
		for (const bad of ['', '/a', 'a/', ' / ', 'a//b', 'a/./b', '../x', 'a/..', 'a\\b']) expect(destinationPath(bad)).toHaveProperty('error');
	});
});

describe('actionErrorText', () => {
	const e = (s: number, ra: number | null = null) => new FileActionError(s, 'x', undefined, ra);
	it('has its own sentence per status', () => {
		const texts = [403, 404, 409, 413, 422, 503, 500].map((s) => actionErrorText(e(s), 'do it'));
		expect(new Set(texts).size).toBe(7);
		expect(texts[0]).toContain('permission');
		expect(texts[2]).toContain('already in use');
		expect(texts[3]).toContain('25 MB');
	});
	it('503 says how long to wait, singular and plural, or a default', () => {
		expect(actionErrorText(e(503, 1), 'x')).toContain('in 1 second.');
		expect(actionErrorText(e(503, 5), 'x')).toContain('in 5 seconds.');
		expect(actionErrorText(e(503), 'x')).toContain('shortly');
	});
	it('a non-API error is generic', () => {
		expect(actionErrorText(new Error('boom'), 'do it')).toBe('Could not do it. Please try again.');
		expect(actionErrorText(new ApiError(500), 'do it')).toBe('Could not do it. Please try again.');
	});
});
