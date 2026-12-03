import FileViewer from './FileViewer.svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import { FRAME_SLOW_MS, VIEW_CAP_BYTES } from '$lib/files';
import { projectFilesHref } from '$lib/routing';

// The file viewer (IMM-2430, IMM-2687). Content is untrusted: these tests pin that none of it
// becomes DOM in the app's document, and the sandbox literals of the view frame.

const fetchMock = vi.fn<typeof fetch>();
vi.stubGlobal('fetch', fetchMock);

const bytes = (s: string) => new TextEncoder().encode(s);
const ok = (body: BodyInit, total?: number, status = 206) =>
	new Response(body, { status, headers: total === undefined ? {} : { 'Content-Range': `bytes 0-0/${total}` } });

function show(name: string, path = name) {
	return render(FileViewer, { props: { projectID: 'p-1', path, name, link: projectFilesHref({ slug: 'research' }, { path: path.split('/').slice(0, -1).join('/'), file: path }) } });
}

/** The text pre, once it is there (the section is a region too, so the role alone is ambiguous). */
const text = (name: string) => screen.findByRole('region', { name: new RegExp(`^(Contents|Source) of ${name.replace(/[.]/g, '\\.')}$`) });
/** The source of a framed file (txt, md, html): press Show source, then find the pre. */
const source = async (name: string) => {
	await fireEvent.click(await screen.findByRole('button', { name: 'Show source' }));
	return text(name);
};
const statusText = (re: RegExp | string) => screen.findByText(re, { selector: '[role="status"]' });

beforeEach(() => {
	vi.clearAllMocks();
});
afterEach(cleanup);

describe('text', () => {
	it('is fetched with a Range for the cap plus one byte and shown as source text in a pre', async () => {
		fetchMock.mockResolvedValue(ok(bytes('line one\nline two'), 17));
		show('notes.txt', 'docs/notes.txt');
		const pre = await source('notes.txt');
		expect(pre.tagName).toBe('PRE');
		expect(pre.textContent).toBe('line one\nline two');
		const [url, init] = fetchMock.mock.calls[0];
		expect(url).toBe('/api/v1/projects/p-1/files/content?path=docs%2Fnotes.txt');
		expect((init?.headers as Record<string, string>).Range).toBe(`bytes=0-${VIEW_CAP_BYTES}`);
	});

	it('shows <script> and <img onerror> as inert text: no element is made from the content', async () => {
		const evil = '<script>window.__pwned = 1</script><img src=x onerror="window.__pwned = 2"><svg onload="window.__pwned=3"></svg>';
		fetchMock.mockResolvedValue(ok(bytes(evil), evil.length));
		const { container } = show('x.txt');
		const pre = await source('x.txt');
		expect(pre.textContent).toBe(evil);
		expect(pre.children).toHaveLength(0);
		expect(container.querySelector('script, img, svg')).toBeNull();
		expect((window as unknown as { __pwned?: number }).__pwned).toBeUndefined();
	});

	it('an svg is shown as source text, never as a frame or image', async () => {
		const src = '<svg onload="alert(1)"><script>alert(2)</script></svg>';
		fetchMock.mockResolvedValue(ok(bytes(src), src.length));
		const { container } = show('logo.svg');
		const pre = await screen.findByRole('region', { name: 'Contents of logo.svg' });
		expect(pre.textContent).toBe(src);
		expect(container.querySelector('iframe, img, object, embed, svg')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Show source' })).toBeNull();
		expect(screen.queryByRole('link', { name: 'Open full page' })).toBeNull();
	});

	it('an empty file (the Range cannot be satisfied) says it is empty', async () => {
		fetchMock.mockResolvedValue(new Response('', { status: 416 }));
		show('empty.txt');
		await statusText('This file is empty.');
	});

	it('a 200 with no Range honoured and a small body is shown', async () => {
		fetchMock.mockResolvedValue(new Response('whole', { status: 200 }));
		show('a.txt');
		expect((await source('a.txt')).textContent).toBe('whole');
	});
});

describe('the size cap', () => {
	it('a file over the cap (by Content-Range) is offered as a download, its body not shown', async () => {
		const big = VIEW_CAP_BYTES + 1;
		fetchMock.mockResolvedValue(ok(new Uint8Array(VIEW_CAP_BYTES + 1).fill(65), big));
		show('big.log');
		await statusText('This file is too large to show here. (1.0 MB)');
		expect(document.querySelector('pre')).toBeNull();
		const links = screen.getAllByRole('link', { name: 'Download big.log' });
		expect(links.map((l) => l.getAttribute('href'))).toEqual(Array(2).fill('/api/v1/projects/p-1/files/download?path=big.log'));
	});

	it('a file exactly at the cap is shown', async () => {
		fetchMock.mockResolvedValue(ok(new Uint8Array(VIEW_CAP_BYTES).fill(65), VIEW_CAP_BYTES));
		show('edge.txt');
		expect((await source('edge.txt')).textContent).toHaveLength(VIEW_CAP_BYTES);
	});

	// An endless body in 64 KiB chunks: it only ends if the reader cancels it.
	function endless(headers: Record<string, string>) {
		const state = { pulled: 0, cancelled: false };
		const stream = new ReadableStream<Uint8Array>({
			pull(c) {
				state.pulled += 65536;
				c.enqueue(new Uint8Array(65536).fill(65));
			},
			cancel() {
				state.cancelled = true;
			}
		});
		return { state, res: new Response(stream, { status: 200, headers }) };
	}

	it.each([
		['a 200 announcing more than the cap', { 'Content-Length': String(VIEW_CAP_BYTES * 5) }, '5.0 MB'],
		['a chunked 200 with no length at all', {}, '1.1 MB']
	])('%s is cancelled once cap+1 bytes have arrived', async (_n, headers, shown) => {
		const { state, res } = endless(headers);
		fetchMock.mockResolvedValue(res);
		show('huge.txt');
		await statusText(`This file is too large to show here. (${shown})`);
		expect(state.cancelled).toBe(true);
		// cap+1 bytes need 17 chunks of 64 KiB; the stream is not pulled far past that.
		expect(state.pulled).toBeGreaterThan(VIEW_CAP_BYTES);
		expect(state.pulled).toBeLessThanOrEqual(VIEW_CAP_BYTES + 4 * 65536);
		expect(document.querySelector('pre')).toBeNull();
	});

	it('a Content-Range that understates a body over the cap is still too large', async () => {
		fetchMock.mockResolvedValue(ok(new Uint8Array(VIEW_CAP_BYTES + 1).fill(65), 5));
		show('liar.txt');
		await statusText(/too large/);
		expect(document.querySelector('pre')).toBeNull();
	});

	it('a 200 with no length and a small body is shown', async () => {
		fetchMock.mockResolvedValue(new Response(new ReadableStream({ start(c) { c.enqueue(bytes('a')); c.enqueue(bytes('b')); c.close(); } }), { status: 200 }));
		show('s.txt');
		expect((await source('s.txt')).textContent).toBe('ab');
	});
});

describe('binary', () => {
	it('a NUL byte near the start is offered as a download', async () => {
		fetchMock.mockResolvedValue(ok(new Uint8Array([0x50, 0x4b, 0, 3, 4]), 5));
		show('data.bin');
		await statusText(/not text/);
		expect(document.querySelector('pre')).toBeNull();
	});

	it('bytes that are not valid UTF-8 are binary', async () => {
		fetchMock.mockResolvedValue(ok(new Uint8Array([0x61, 0xff, 0xfe, 0x62]), 4));
		show('latin.txt');
		await statusText(/not text/);
	});
});

describe('the view frame (IMM-2687)', () => {
	const frameOf = async (title: string) => (await screen.findByTitle(title)) as HTMLIFrameElement;

	it('pins the sandbox: allow-scripts allow-popups, and never allow-same-origin', async () => {
		const { container } = show('README.md');
		const frame = await frameOf('Rendered README.md');
		expect(frame.tagName).toBe('IFRAME');
		expect(frame.getAttribute('sandbox')).toBe('allow-scripts allow-popups');
		expect(frame.getAttribute('sandbox')).not.toContain('allow-same-origin');
		expect(frame.getAttribute('referrerpolicy')).toBe('no-referrer');
		// Not a srcdoc: the page is the server's, served with its own CSP sandbox.
		expect(frame.hasAttribute('srcdoc')).toBe(false);
		expect(container.querySelectorAll('iframe')).toHaveLength(1);
	});

	it.each([
		['README.md', 'docs/README.md', '/files/p-1/docs/README.md?view=1'],
		['notes.markdown', 'notes.markdown', '/files/p-1/notes.markdown?view=1'],
		['report.html', 'out/my report.html', '/files/p-1/out/my%20report.html?view=1'],
		['old.HTM', 'old.HTM', '/files/p-1/old.HTM?view=1']
	])('%s goes straight to the frame, src %s, with no fetch of its bytes', async (name, path, src) => {
		show(name, path);
		const frame = await frameOf(`Rendered ${name}`);
		expect(frame.getAttribute('src')).toBe(src);
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('a text file is read first, then shown in the frame with the same src form', async () => {
		fetchMock.mockResolvedValue(ok(bytes('plain words'), 11));
		show('notes.txt', 'docs/notes.txt');
		const frame = await frameOf('Rendered notes.txt');
		expect(frame.getAttribute('src')).toBe('/files/p-1/docs/notes.txt?view=1');
		expect(frame.getAttribute('sandbox')).toBe('allow-scripts allow-popups');
		expect(fetchMock).toHaveBeenCalledTimes(1);
	});

	it('nothing of the file reaches the app document', async () => {
		const { container } = show('evil.html');
		await frameOf('Rendered evil.html');
		expect(container.querySelector('script, img, h1')).toBeNull();
	});

	it('Open full page is the ?view=1 link in a new tab', async () => {
		show('README.md', 'docs/README.md');
		await frameOf('Rendered README.md');
		const a = screen.getByRole('link', { name: 'Open full page' });
		expect(a.getAttribute('href')).toBe('/files/p-1/docs/README.md?view=1');
		expect(a.getAttribute('target')).toBe('_blank');
		expect(a.getAttribute('rel')).toBe('noopener noreferrer');
	});

	it('Show source swaps the frame for the raw text, fetched then, and Show rendered brings the frame back', async () => {
		const md = '# Title\n\n<script>alert(1)</script>';
		fetchMock.mockResolvedValue(ok(bytes(md), md.length));
		const { container } = show('README.md');
		await frameOf('Rendered README.md');
		expect(fetchMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Show source' }));
		const pre = await text('README.md');
		expect(pre.textContent).toBe(md);
		expect(container.querySelector('iframe')).toBeNull();
		expect(container.querySelector('script')).toBeNull();
		expect(screen.getByRole('button', { name: 'Show rendered' }).getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(screen.getByRole('button', { name: 'Show rendered' }));
		await frameOf('Rendered README.md');
		// The source is kept: showing it again does not read the file a second time.
		await fireEvent.click(screen.getByRole('button', { name: 'Show source' }));
		await text('README.md');
		expect(fetchMock).toHaveBeenCalledTimes(1);
	});

	it('Show source says so when the source is too large or not text', async () => {
		fetchMock.mockResolvedValue(ok(new Uint8Array(VIEW_CAP_BYTES + 1).fill(65), VIEW_CAP_BYTES + 1));
		show('big.html');
		await fireEvent.click(await screen.findByRole('button', { name: 'Show source' }));
		await statusText('The source is too large to show here. (1.0 MB)');
		cleanup();
		fetchMock.mockResolvedValue(ok(new Uint8Array([0x61, 0, 0x62]), 3));
		show('bin.html');
		await fireEvent.click(await screen.findByRole('button', { name: 'Show source' }));
		await statusText('This file is not text, so its source cannot be shown here.');
	});

	it('Show source says so when the read fails', async () => {
		fetchMock.mockResolvedValue(new Response('{}', { status: 404 }));
		show('gone.md');
		await fireEvent.click(await screen.findByRole('button', { name: 'Show source' }));
		await statusText('There is no such file.');
	});

	describe('Copy link', () => {
		it('copies the project Files link, not the ?view=1 link, for a framed file', async () => {
			const writeText = vi.fn().mockResolvedValue(undefined);
			vi.stubGlobal('navigator', { clipboard: { writeText } });
			show('README.md', 'docs/sub dir/README.md');
			await frameOf('Rendered README.md');
			await fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
			expect(writeText).toHaveBeenCalledWith(window.location.origin + '/projects/research?tab=files&path=docs%2Fsub%20dir&file=docs%2Fsub%20dir%2FREADME.md');
		});
	});

	it.each([
		['d.xml'], ['t.csv'], ['c.yaml'], ['u.weird']
	])('%s (a text type the server now sends as text/plain) is framed after the read', async (name) => {
		fetchMock.mockResolvedValue(ok(bytes('a,b'), 3));
		show(name, `docs/${name}`);
		const frame = await frameOf(`Rendered ${name}`);
		expect(frame.getAttribute('src')).toBe(`/files/p-1/docs/${name}?view=1`);
	});

	it.each([['a.zip'], ['a.wasm']])('%s, a type the server refuses, stays on the source view with no frame', async (name) => {
		fetchMock.mockResolvedValue(ok(bytes('text-ish'), 8));
		const { container } = show(name);
		await screen.findByRole('region', { name: `Contents of ${name}` });
		expect(container.querySelector('iframe')).toBeNull();
		expect(screen.queryByRole('link', { name: 'Open full page' })).toBeNull();
	});

	it.each([
		['a binary file', new Uint8Array([0x61, 0, 0x62]), 3, 'x.txt'],
		['a file over the cap', new Uint8Array(VIEW_CAP_BYTES + 1).fill(65), VIEW_CAP_BYTES + 1, 'big.txt']
	])('Copy link for %s is the same project Files link', async (_n, body, total, name) => {
		const writeText = vi.fn().mockResolvedValue(undefined);
		vi.stubGlobal('navigator', { clipboard: { writeText } });
		fetchMock.mockResolvedValue(ok(body, total));
		show(name, `docs/${name}`);
		await statusText(/too large|not text/);
		await fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
		expect(writeText).toHaveBeenCalledWith(window.location.origin + `/projects/research?tab=files&path=docs&file=docs%2F${name}`);
	});

	describe('a load the frame cannot report', () => {
		beforeEach(() => vi.useFakeTimers());
		afterEach(() => vi.useRealTimers());

		it('after FRAME_SLOW_MS without a load, says so and links the page in its own tab', async () => {
			show('README.md', 'docs/README.md');
			await frameOf('Rendered README.md');
			expect(screen.queryByText(/taking a long time/)).toBeNull();
			await vi.advanceTimersByTimeAsync(FRAME_SLOW_MS - 1);
			expect(screen.queryByText(/taking a long time/)).toBeNull();
			await vi.advanceTimersByTimeAsync(1);
			const note = screen.getByText(/taking a long time/);
			expect(note.getAttribute('role')).toBe('status');
			const link = screen.getByRole('link', { name: 'Open the page in its own tab' });
			expect(link.getAttribute('href')).toBe('/files/p-1/docs/README.md?view=1');
			expect(link.getAttribute('target')).toBe('_blank');
			// A 44px target on a phone: the rule lives on the note's class.
			expect(note.classList.contains('slow')).toBe(true);
		});

		it('a frame that loads in time never shows the note', async () => {
			show('README.md');
			const frame = await frameOf('Rendered README.md');
			await fireEvent.load(frame);
			await vi.advanceTimersByTimeAsync(FRAME_SLOW_MS * 2);
			expect(screen.queryByText(/taking a long time/)).toBeNull();
		});

		it('a late load clears the note', async () => {
			show('README.md');
			const frame = await frameOf('Rendered README.md');
			await vi.advanceTimersByTimeAsync(FRAME_SLOW_MS);
			expect(screen.getByText(/taking a long time/)).toBeTruthy();
			await fireEvent.load(frame);
			expect(screen.queryByText(/taking a long time/)).toBeNull();
		});

		it('leaving the viewer stops the timer', async () => {
			const clear = vi.spyOn(globalThis, 'clearTimeout');
			const { unmount } = show('README.md');
			await frameOf('Rendered README.md');
			clear.mockClear();
			unmount();
			expect(clear).toHaveBeenCalled();
			// And the 15s deadline passing afterwards changes nothing (no throw, no stray state).
			await vi.advanceTimersByTimeAsync(FRAME_SLOW_MS);
			clear.mockRestore();
		});
	});
});

describe('images and pdf', () => {
	it('an image is an img on the content route, with no fetch', async () => {
		const { container } = show('pic.PNG', 'a/pic.PNG');
		const img = container.querySelector('img') as HTMLImageElement;
		expect(img.getAttribute('src')).toBe('/api/v1/projects/p-1/files/content?path=a%2Fpic.PNG');
		expect(img.getAttribute('alt')).toBe('pic.PNG');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('an image that does not draw falls back to a download', async () => {
		const { container } = show('pic.png');
		await fireEvent.error(container.querySelector('img') as HTMLImageElement);
		await statusText(/could not be drawn/);
		expect(container.querySelector('img')).toBeNull();
	});

	it('a PDF is offered as a download without a fetch', async () => {
		show('paper.pdf');
		await statusText(/PDF/);
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('an svg named like an image is NOT an img (viewKind: text)', async () => {
		fetchMock.mockResolvedValue(ok(bytes('<svg/>'), 6));
		const { container } = show('x.svg');
		await screen.findByRole('region', { name: 'Contents of x.svg' });
		expect(container.querySelector('img')).toBeNull();
	});
});

describe('a file left before its read ends', () => {
	it('ignores the slow answer for the earlier file', async () => {
		let release!: (r: Response) => void;
		fetchMock.mockImplementationOnce(() => new Promise<Response>((r) => (release = r)));
		const { rerender } = show('old.txt');
		fetchMock.mockResolvedValue(ok(bytes('new body'), 8));
		await rerender({ projectID: 'p-1', path: 'new.txt', name: 'new.txt' });
		expect((await source('new.txt')).textContent).toBe('new body');
		release(ok(bytes('stale body'), 10));
		await new Promise((r) => setTimeout(r, 30));
		expect(document.querySelector('pre')?.textContent).toBe('new body');
	});
});

describe('superseded reads', () => {
	it('the earlier file\'s request is aborted when another file opens', async () => {
		fetchMock.mockImplementationOnce(() => new Promise<Response>(() => {}));
		const { rerender } = show('old.txt');
		const first = fetchMock.mock.calls[0][1]?.signal as AbortSignal;
		expect(first.aborted).toBe(false);
		fetchMock.mockResolvedValue(ok(bytes('n'), 1));
		await rerender({ projectID: 'p-1', path: 'new.txt', name: 'new.txt' });
		await source('new.txt');
		expect(first.aborted).toBe(true);
	});

	it('leaving the viewer aborts the read', async () => {
		fetchMock.mockImplementationOnce(() => new Promise<Response>(() => {}));
		const { unmount } = show('old.txt');
		const sig = fetchMock.mock.calls[0][1]?.signal as AbortSignal;
		unmount();
		expect(sig.aborted).toBe(true);
	});
});

describe('actions', () => {
	beforeEach(() => {
		fetchMock.mockResolvedValue(ok(bytes('hi'), 2));
	});

	it('Download links the download route', async () => {
		show('a b.txt');
		await source('a b.txt');
		const a = screen.getByRole('link', { name: 'Download a b.txt' });
		expect(a.getAttribute('href')).toBe('/api/v1/projects/p-1/files/download?path=a%20b.txt');
		expect(a.hasAttribute('download')).toBe(true);
	});

	it('Copy link writes the absolute project Files link and says so', async () => {
		const writeText = vi.fn().mockResolvedValue(undefined);
		vi.stubGlobal('navigator', { clipboard: { writeText } });
		show('a b.svg', 'docs/sub dir/a b.svg');
		await screen.findByRole('region', { name: 'Contents of a b.svg' });
		await fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
		expect(writeText).toHaveBeenCalledWith(window.location.origin + '/projects/research?tab=files&path=docs%2Fsub%20dir&file=docs%2Fsub%20dir%2Fa%20b.svg');
		expect((await screen.findByText('Link copied.')).getAttribute('role')).toBe('status');
	});

	it('Copy link says so when the clipboard refuses', async () => {
		vi.stubGlobal('navigator', { clipboard: { writeText: vi.fn().mockRejectedValue(new Error('denied')) } });
		show('a.txt');
		await source('a.txt');
		await fireEvent.click(screen.getByRole('button', { name: 'Copy link' }));
		expect((await screen.findByRole('alert')).textContent).toContain('Could not copy');
	});
});

describe('states', () => {
	it('starts as a loading status', () => {
		fetchMock.mockReturnValue(new Promise(() => {}));
		show('a.txt');
		expect(screen.getByRole('status').textContent).toBe('Loading file…');
	});

	it.each([
		[503, 'Files are not available yet.', 'status'],
		[404, 'There is no such file.', 'alert'],
		[403, "You do not have access to this project's files.", 'alert']
	])('%i is %s', async (status, text, role) => {
		fetchMock.mockResolvedValue(new Response('{}', { status }));
		show('a.txt');
		const el = await screen.findByText(text);
		expect(el.getAttribute('role')).toBe(role);
	});

	it('another failure shows the problem text, and Try again reads again', async () => {
		fetchMock.mockResolvedValueOnce(new Response(JSON.stringify({ title: 'Bad Gateway', detail: 'the files service failed' }), { status: 502 }));
		show('a.txt');
		expect((await screen.findByRole('alert')).textContent).toContain('files service failed');
		fetchMock.mockResolvedValue(ok(bytes('ok now'), 6));
		await fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
		expect((await source('a.txt')).textContent).toBe('ok now');
		expect(fetchMock).toHaveBeenCalledTimes(2);
	});

	it('a failure with no problem body gets the generic text', async () => {
		fetchMock.mockResolvedValue(new Response('boom', { status: 500 }));
		show('a.txt');
		expect((await screen.findByRole('alert')).textContent).toBe('Could not load the file. Please try again.');
	});
});
