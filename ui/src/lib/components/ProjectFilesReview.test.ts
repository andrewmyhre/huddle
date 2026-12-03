import ProjectFiles from './ProjectFiles.svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { listProjectFiles, type ProjectFileEntry } from '$lib/api';
import { MAX_UPLOAD_BYTES } from '$lib/filesManage';

// Review fixes on the managing UI (IMM-2431).

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
const listMock = vi.mocked(listProjectFiles);
const fetchMock = vi.fn<typeof fetch>();
vi.stubGlobal('fetch', fetchMock);

const slug = 'research';
const entry = (name: string, kind: ProjectFileEntry['kind'], size = 0): ProjectFileEntry => ({ name, kind, size, mod_time: '2026-11-19T10:00:00Z' });
const listing = (entries: ProjectFileEntry[]) => ({ path: '', truncated: false, entries });

function show(o: Record<string, unknown> = {}) {
	return render(ProjectFiles, { props: { projectID: 'p-1', slug, path: '', ...o } });
}
const res = (status: number, body: unknown = null, headers: Record<string, string> = {}) => new Response(body === null ? null : JSON.stringify(body), { status, headers });
const calls = () => fetchMock.mock.calls.map((c) => `${c[1]?.method ?? 'GET'} ${String(c[0])}`);
const dialog = () => screen.getByRole('dialog');

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue(listing([entry('a.txt', 'file', 10), entry('docs', 'dir')]));
});
afterEach(cleanup);

async function ready(o: Record<string, unknown> = {}) {
	const r = show(o);
	await screen.findByRole('list', { name: /Files/ });
	return r;
}
const picker = (c: HTMLElement) => c.querySelector('input[type="file"]') as HTMLInputElement;
const pick = (c: HTMLElement, ...files: File[]) => fireEvent.change(picker(c), { target: { files } });

const pre = { files: 1, dirs: 0, bytes: 1, skipped: 0, exceeded: false, max_bytes: 5, max_entries: 5 };
const wait = () => new Promise((r) => setTimeout(r, 20));

describe('selection', () => {
	it('a delete drops the name from the selection, so the next zip does not name it', async () => {
		fetchMock.mockResolvedValueOnce(res(204));
		await ready();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select a.txt' }));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select docs' }));
		listMock.mockResolvedValue(listing([entry('docs', 'dir')]));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete a.txt' }));
		await fireEvent.click(within(dialog()).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(screen.getByRole('button', { name: 'Download 1 selected as zip' })).toBeTruthy());
		fetchMock.mockResolvedValue(res(200, pre));
		await fireEvent.click(screen.getByRole('button', { name: 'Download 1 selected as zip' }));
		await screen.findByRole('link', { name: 'Download zip' });
		expect(calls().at(-1)).toBe('GET /api/v1/projects/p-1/files/zip/preflight?path=docs');
	});
});

describe('the size check can be cancelled', () => {
	it('Close aborts the request and a late answer opens nothing', async () => {
		let signal: AbortSignal | null | undefined;
		let finish!: (r: Response) => void;
		fetchMock.mockImplementation((_u, init) => {
			signal = init?.signal;
			return new Promise((r) => (finish = r));
		});
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		const d = await screen.findByRole('dialog');
		expect(within(d).getByText('Checking the size…')).toBeTruthy();
		await fireEvent.click(within(d).getByRole('button', { name: 'Close' }));
		expect(screen.queryByRole('dialog')).toBeNull();
		expect(signal?.aborted).toBe(true);
		finish(res(200, pre));
		await wait();
		expect(screen.queryByRole('dialog')).toBeNull();
	});

	it('Escape does the same', async () => {
		let signal: AbortSignal | null | undefined;
		fetchMock.mockImplementation((_u, init) => {
			signal = init?.signal;
			return new Promise(() => {});
		});
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		await fireEvent.keyDown(await screen.findByRole('dialog'), { key: 'Escape' });
		expect(screen.queryByRole('dialog')).toBeNull();
		expect(signal?.aborted).toBe(true);
	});
});

describe('leaving the page', () => {
	it('aborts the upload in flight', async () => {
		let signal: AbortSignal | null | undefined;
		fetchMock.mockImplementation((_u, init) => {
			signal = init?.signal;
			return new Promise(() => {});
		});
		const { container, unmount } = await ready();
		await pick(container, new File(['x'], 'a.bin'));
		await waitFor(() => expect(signal).toBeTruthy());
		expect(signal?.aborted).toBe(false);
		unmount();
		expect(signal?.aborted).toBe(true);
	});

	it('resolves a pending Replace prompt as cancelled: no PUT follows', async () => {
		fetchMock.mockResolvedValueOnce(res(409));
		const { container, unmount } = await ready();
		await pick(container, new File(['x'], 'a.txt'));
		await screen.findByRole('dialog', { name: 'Replace a.txt?' });
		unmount();
		await wait();
		expect(fetchMock).toHaveBeenCalledOnce();
	});
});

describe('dropped folders', () => {
	const dropItems = (items: { folder: boolean; file?: File }[]) => ({
		items: items.map((i) => ({ kind: 'file', webkitGetAsEntry: () => ({ isDirectory: i.folder }), getAsFile: () => i.file ?? null })),
		types: ['Files'],
		files: []
	});

	it('get their own message and the other files still upload', async () => {
		fetchMock.mockResolvedValue(res(201, {}));
		const { container } = await ready();
		await fireEvent.drop(container.querySelector('.files')!, { dataTransfer: dropItems([{ folder: true }, { folder: false, file: new File(['x'], 'ok.txt') }]) });
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/content?path=ok.txt']));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('Folders cannot be uploaded yet; drop files.'));
	});

	it('only a folder: says so and sends nothing', async () => {
		const { container } = await ready();
		await fireEvent.drop(container.querySelector('.files')!, { dataTransfer: dropItems([{ folder: true }]) });
		expect((await screen.findByRole('alert')).textContent).toContain('Folders cannot be uploaded yet');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('without the items API a size-0, type-less, extension-less File is a folder; an empty .txt is not', async () => {
		fetchMock.mockResolvedValue(res(201, {}));
		const { container } = await ready();
		await fireEvent.drop(container.querySelector('.files')!, { dataTransfer: { types: ['Files'], files: [new File([], 'somedir'), new File([], 'empty.txt')] } });
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/content?path=empty.txt']));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('Folders cannot be uploaded yet'));
	});
});

describe('names that are folders, and focus', () => {
	it('a rename target with a leading or trailing slash is refused, not stripped', async () => {
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Rename or move a.txt' }));
		const d = dialog();
		for (const v of ['/b.txt', 'b.txt/']) {
			await fireEvent.input(within(d).getByLabelText(/New path/), { target: { value: v } });
			await fireEvent.click(within(d).getByRole('button', { name: 'Move' }));
			expect(within(d).getByRole('alert').textContent).toContain('slash');
		}
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('uploading a name that is a folder here says so without a request', async () => {
		const { container } = await ready();
		await pick(container, new File(['x'], 'docs'));
		expect((await screen.findByRole('alert')).textContent).toContain('docs is a folder here');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('Replace answered with 409 (a folder) gives a clear message', async () => {
		fetchMock.mockResolvedValueOnce(res(409)).mockResolvedValueOnce(res(409));
		const { container } = await ready();
		await pick(container, new File(['x'], 'new.txt'));
		await fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Replace' }));
		expect((await screen.findByRole('alert')).textContent).toContain('is a folder here, so it cannot be replaced');
	});

	it('the replace prompt says the name exists, file or folder', async () => {
		fetchMock.mockResolvedValueOnce(res(409));
		const { container } = await ready();
		await pick(container, new File(['x'], 'new.txt'));
		expect((await screen.findByRole('dialog')).textContent).toContain('already exists in this folder');
	});

	it('focus returns to the opener when it is still there, else to the Files heading', async () => {
		fetchMock.mockResolvedValue(res(204));
		await ready();
		const opener = screen.getByRole('button', { name: 'New folder' });
		opener.focus();
		await fireEvent.click(opener);
		await fireEvent.click(within(dialog()).getByRole('button', { name: 'Cancel' }));
		expect(document.activeElement).toBe(opener);
		listMock.mockResolvedValue(listing([entry('docs', 'dir')])); // the delete's reload: a.txt is gone, so the opener goes with it
		await fireEvent.click(screen.getByRole('button', { name: 'Delete a.txt' }));
		await fireEvent.click(within(dialog()).getByRole('button', { name: 'Delete' }));
		// The list is merged in place (IMM-2563), so the toolbar stays and focus is never dropped to the page.
		await waitFor(() => expect(screen.queryByRole('button', { name: 'Delete a.txt' })).toBeNull());
		expect(document.activeElement).not.toBe(document.body);
		expect(document.body.contains(document.activeElement)).toBe(true);
	});

	it('a detached opener sends focus to the Files heading', async () => {
		await ready();
		const opener = screen.getByRole('button', { name: 'New folder' });
		opener.focus();
		await fireEvent.click(opener);
		opener.remove();
		await fireEvent.click(within(dialog()).getByRole('button', { name: 'Cancel' }));
		expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Files' }));
	});
});

describe('stale answers and the replace request', () => {
	it('a first size check answering late does not fill the second dialog', async () => {
		const pending: ((r: Response) => void)[] = [];
		fetchMock.mockImplementation(() => new Promise((r) => pending.push(r)));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		await fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Close' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		await screen.findByText('Checking the size…');
		pending[0](res(200, { ...pre, files: 99 }));
		await wait();
		expect(screen.getByText('Checking the size…')).toBeTruthy();
		pending[1](res(200, pre));
		await waitFor(() => expect(within(dialog()).getByRole('status').textContent).toContain('1 file,'));
	});

	it('the Replace request carries the abort signal too', async () => {
		let signal: AbortSignal | null | undefined;
		fetchMock.mockResolvedValueOnce(res(409)).mockImplementationOnce((_u, init) => {
			signal = init?.signal;
			return new Promise(() => {});
		});
		const { container, unmount } = await ready();
		await pick(container, new File(['x'], 'a.txt'));
		await fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Replace' }));
		await waitFor(() => expect(signal).toBeTruthy());
		unmount();
		expect(signal?.aborted).toBe(true);
	});
});
