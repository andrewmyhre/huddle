import { describe, expect, it, vi } from 'vitest';
import { AttachmentTray, MAX_FILES, MAX_FILE_BYTES, MAX_MESSAGE_BYTES, safeName, uploadFailure } from './attachmentTray.svelte';

function file(name: string, size = 10, type = 'text/plain'): File {
	const f = new File(['x'], name, { type });
	Object.defineProperty(f, 'size', { value: size });
	return f;
}

type Call = { url: string; init: RequestInit };

/** A fetch that answers per call and records them; `gate` holds uploads until released. */
function harness(answer: (c: Call) => Response | Promise<Response> = () => new Response('{}', { status: 201 })) {
	const calls: Call[] = [];
	const fetch = vi.fn(async (url: string, init: RequestInit) => {
		const c = { url, init };
		calls.push(c);
		return answer(c);
	});
	let n = 0;
	const revoked: string[] = [];
	const tray = new AttachmentTray('p-1', {
		fetch: fetch as unknown as typeof globalThis.fetch,
		uuid: () => `id${++n}`,
		createObjectURL: (f) => `blob:${f.name}`,
		revokeObjectURL: (u) => revoked.push(u)
	});
	return { tray, calls, revoked };
}

const settle = () => new Promise((r) => setTimeout(r, 0));

describe('AttachmentTray (IMM-2433)', () => {
	it('uploads at pick time to chat_attachments/<uuid>/<name> with parents=true, as a POST of the file', async () => {
		const { tray, calls } = harness();
		const f = file('notes.txt');
		tray.add([f]);
		expect(tray.items[0].status).toBe('uploading');
		expect(calls).toHaveLength(1);
		expect(calls[0].url).toBe('/api/v1/projects/p-1/files/content?path=chat_attachments%2Fid1%2Fnotes.txt&parents=true');
		expect(calls[0].init.method).toBe('POST');
		expect(calls[0].init.body).toBe(f);
		await settle();
		expect(tray.items[0].status).toBe('done');
		expect(tray.body()).toEqual([{ project_path: 'chat_attachments/id1/notes.txt' }]);
	});

	it('body() names only the files that finished', async () => {
		const { tray } = harness((c) => (c.url.includes('bad') ? new Response('{}', { status: 500 }) : new Response('{}', { status: 201 })));
		tray.add([file('ok.txt'), file('bad.txt')]);
		await settle();
		expect(tray.body().map((b) => b.project_path)).toEqual(['chat_attachments/id1/ok.txt']);
	});

	it('holds Send while an upload is in flight, and says why', async () => {
		let release!: () => void;
		const { tray } = harness(() => new Promise((r) => (release = () => r(new Response('{}', { status: 201 })))));
		tray.add([file('a.txt')]);
		expect(tray.busy).toBe(true);
		expect(tray.uploading).toBe(1);
		expect(tray.hold).toBe('Waiting for 1 upload to finish.');
		release();
		await settle();
		expect(tray.busy).toBe(false);
		expect(tray.hold).toBeNull();
	});

	it('holds Send on a failed upload until it is retried or removed', async () => {
		let status = 500;
		const { tray, calls } = harness(() => new Response('{}', { status }));
		tray.add([file('a.txt')]);
		await settle();
		expect(tray.items[0].status).toBe('error');
		expect(tray.busy).toBe(true);
		expect(tray.hold).toBe('Retry or remove the file that did not upload.');
		status = 201;
		tray.retry('id1');
		expect(tray.items[0].status).toBe('uploading');
		await settle();
		expect(tray.items[0].status).toBe('done');
		// A retry goes to a fresh folder.
		expect(calls[1].url).toContain('chat_attachments%2Fid2%2Fa.txt');
		expect(tray.body()).toEqual([{ project_path: 'chat_attachments/id2/a.txt' }]);
	});

	it('retry does nothing for a file that did not fail', async () => {
		const { tray, calls } = harness();
		tray.add([file('a.txt')]);
		await settle();
		tray.retry('id1');
		expect(calls).toHaveLength(1);
	});

	it('words a 503 calmly and a network failure as a connection problem', async () => {
		const { tray } = harness(() => new Response('{}', { status: 503 }));
		tray.add([file('a.txt')]);
		await settle();
		expect(tray.items[0].error).toBe('File storage is not available right now. Please try again in a moment.');
		const down = new AttachmentTray('p', {
			fetch: (async () => {
				throw new TypeError('offline');
			}) as unknown as typeof globalThis.fetch,
			uuid: () => 'u'
		});
		down.add([file('b.txt')]);
		await settle();
		expect(down.items[0].error).toBe('The upload failed. Check your connection and try again.');
	});

	it('uploadFailure maps the statuses, preferring the problem text for others', () => {
		expect(uploadFailure(503)).toContain('not available');
		expect(uploadFailure(413)).toContain('too large');
		expect(uploadFailure(403)).toContain('permission');
		expect(uploadFailure(408)).toContain('stalled');
		expect(uploadFailure(422, { detail: 'bad name' } as never)).toBe('bad name');
		expect(uploadFailure(500)).toBe('The upload failed. Please try again.');
	});

	it('refuses a file over 20 MiB, with the size and the limit, and uploads nothing for it', () => {
		const { tray, calls } = harness();
		tray.add([file('big.bin', MAX_FILE_BYTES + 1)]);
		expect(tray.items).toHaveLength(0);
		expect(calls).toHaveLength(0);
		expect(tray.notice).toBe('"big.bin" is 20.1 MiB, over the 20 MiB limit for one file.');
	});

	it('takes a file of exactly 20 MiB', () => {
		const { tray } = harness();
		tray.add([file('edge.bin', MAX_FILE_BYTES)]);
		expect(tray.items).toHaveLength(1);
		expect(tray.notice).toBeNull();
	});

	it('refuses the file that would take a message past 32 MiB, and keeps the earlier ones', () => {
		const { tray } = harness();
		tray.add([file('a', MAX_FILE_BYTES), file('b', MAX_MESSAGE_BYTES - MAX_FILE_BYTES + 1)]);
		expect(tray.items.map((i) => i.name)).toEqual(['a']);
		expect(tray.notice).toContain('"b" was not added');
		expect(tray.notice).toContain('32 MiB of files in all');
		// Exactly 32 MiB in all is fine.
		const ok = harness().tray;
		ok.add([file('a', MAX_FILE_BYTES), file('b', MAX_MESSAGE_BYTES - MAX_FILE_BYTES)]);
		expect(ok.items).toHaveLength(2);
	});

	it('counts the files already pending against the message total', () => {
		const { tray } = harness();
		tray.add([file('a', MAX_FILE_BYTES)]);
		tray.add([file('b', MAX_MESSAGE_BYTES - MAX_FILE_BYTES + 1)]);
		expect(tray.items).toHaveLength(1);
	});

	it('takes at most 20 files', () => {
		const { tray } = harness();
		tray.add(Array.from({ length: MAX_FILES + 1 }, (_, i) => file(`f${i}`, 1)));
		expect(tray.items).toHaveLength(MAX_FILES);
		expect(tray.notice).toContain('at most 20 files');
	});

	it('refuses a name over 255 bytes', () => {
		const { tray } = harness();
		tray.add([file('é'.repeat(128), 1)]);
		expect(tray.items).toHaveLength(0);
		expect(tray.notice).toContain('over 255 bytes');
	});

	it('safeName strips path separators and control characters, and never returns an empty or dot name', () => {
		expect(safeName('a/b\\c\nd.txt')).toBe('a_b_c_d.txt');
		expect(safeName('  ')).toBe('file');
		expect(safeName('..')).toBe('file');
	});

	it('shows an image preview by object URL and revokes it on remove', async () => {
		const { tray, revoked } = harness();
		tray.add([file('p.png', 5, 'image/png'), file('t.txt')]);
		expect(tray.items[0].preview).toBe('blob:p.png');
		expect(tray.items[1].preview).toBeNull();
		await settle();
		tray.remove('id1');
		expect(revoked).toEqual(['blob:p.png']);
	});

	it('revokes every preview on destroy and on clear', () => {
		const a = harness();
		a.tray.add([file('p.png', 5, 'image/png')]);
		a.tray.destroy();
		expect(a.revoked).toEqual(['blob:p.png']);
		const b = harness();
		b.tray.add([file('q.png', 5, 'image/png')]);
		b.tray.clear();
		expect(b.revoked).toEqual(['blob:q.png']);
	});

	it('ignores adds after destroy', () => {
		const { tray, calls } = harness();
		tray.destroy();
		tray.add([file('a.txt')]);
		expect(calls).toHaveLength(0);
	});

	it('remove deletes the staged folder, best effort', async () => {
		const { tray, calls } = harness();
		tray.add([file('a.txt')]);
		await settle();
		tray.remove('id1');
		expect(tray.items).toHaveLength(0);
		await settle();
		const del = calls[1];
		expect(del.init.method).toBe('DELETE');
		expect(del.url).toBe('/api/v1/projects/p-1/files/entry?path=chat_attachments%2Fid1&recursive=true');
	});

	it('remove of a failed file deletes nothing, since nothing was stored', async () => {
		const { tray, calls } = harness(() => new Response('{}', { status: 500 }));
		tray.add([file('a.txt')]);
		await settle();
		tray.remove('id1');
		await settle();
		expect(calls).toHaveLength(1);
	});

	it('a file removed mid-upload that lands anyway is deleted when it does', async () => {
		let release!: () => void;
		const { tray, calls } = harness((c) =>
			c.init.method === 'POST' ? new Promise((r) => (release = () => r(new Response('{}', { status: 201 })))) : new Response(null, { status: 204 })
		);
		tray.add([file('a.txt')]);
		tray.remove('id1');
		expect(calls).toHaveLength(1);
		release();
		await settle();
		expect(calls[1]?.init.method).toBe('DELETE');
	});

	it('a failed delete is swallowed', async () => {
		const { tray } = harness((c) => {
			if (c.init.method === 'DELETE') throw new TypeError('offline');
			return new Response('{}', { status: 201 });
		});
		tray.add([file('a.txt')]);
		await settle();
		expect(() => tray.remove('id1')).not.toThrow();
		await settle();
	});

	it('clear (a sent message) deletes nothing: the files now belong to the message', async () => {
		const { tray, calls } = harness();
		tray.add([file('a.txt')]);
		await settle();
		tray.clear();
		await settle();
		expect(tray.items).toHaveLength(0);
		expect(calls.map((c) => c.init.method)).toEqual(['POST']);
	});

	it('discard removes every pending file and its staged copy', async () => {
		const { tray, calls } = harness();
		tray.add([file('a.txt'), file('b.txt')]);
		await settle();
		tray.discard();
		await settle();
		expect(tray.items).toHaveLength(0);
		expect(calls.filter((c) => c.init.method === 'DELETE')).toHaveLength(2);
	});

	it('clears the notice when the last file goes', async () => {
		const { tray } = harness();
		tray.add([file('big', MAX_FILE_BYTES + 1), file('a.txt')]);
		expect(tray.notice).not.toBeNull();
		tray.remove('id1');
		expect(tray.notice).toBeNull();
	});

	it('aborts the request of a file removed mid-upload', async () => {
		let signal: AbortSignal | null | undefined;
		const { tray } = harness((c) => {
			signal = c.init.signal;
			return new Promise<Response>(() => {});
		});
		tray.add([file('a.txt')]);
		expect(signal?.aborted).toBe(false);
		tray.remove('id1');
		expect(signal?.aborted).toBe(true);
	});

	it('releases previews of every pending file on destroy, not just the first', () => {
		const { tray, revoked } = harness();
		tray.add([file('a.png', 1, 'image/png'), file('b.png', 1, 'image/png')]);
		tray.destroy();
		expect(revoked).toEqual(['blob:a.png', 'blob:b.png']);
	});

	it('refuses an empty file with text, and attaches the others', () => {
		const { tray, calls } = harness();
		tray.add([file('empty.txt', 0), file('ok.txt')]);
		expect(tray.items.map((i) => i.name)).toEqual(['ok.txt']);
		expect(calls).toHaveLength(1);
		expect(tray.notice).toBe('"empty.txt" is empty, and the server does not take empty files.');
	});

	it('notes dropped folders and still attaches the files', () => {
		const { tray } = harness();
		tray.add([file('ok.txt')], 2);
		expect(tray.items).toHaveLength(1);
		expect(tray.notice).toBe('Folders cannot be attached; drop files.');
		const none = harness().tray;
		none.add([], 1);
		expect(none.notice).toBe('Folders cannot be attached; drop files.');
	});

	it('destroy aborts uploads in flight and deletes a folder that landed before the cut', async () => {
		let signal: AbortSignal | null | undefined;
		const { tray, calls } = harness((c) => {
			if (c.init.method === 'DELETE') return new Response(null, { status: 204 });
			signal = c.init.signal;
			return new Promise<Response>((_, rej) => c.init.signal!.addEventListener('abort', () => rej(new DOMException('x', 'AbortError'))));
		});
		tray.add([file('a.txt')]);
		tray.destroy();
		expect(signal?.aborted).toBe(true);
		await settle();
		expect(calls.map((c) => c.init.method)).toEqual(['POST', 'DELETE']);
		expect(calls[1].url).toContain('chat_attachments%2Fid1');
	});

	it('a removed file whose upload is cut also gets its folder deleted', async () => {
		const { tray, calls } = harness((c) =>
			c.init.method === 'DELETE'
				? new Response(null, { status: 204 })
				: new Promise<Response>((_, rej) => c.init.signal!.addEventListener('abort', () => rej(new DOMException('x', 'AbortError'))))
		);
		tray.add([file('a.txt')]);
		tray.remove('id1');
		await settle();
		expect(calls.map((c) => c.init.method)).toEqual(['POST', 'DELETE']);
	});
});
