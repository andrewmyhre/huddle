import ProjectFiles from './ProjectFiles.svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { listProjectFiles, type ProjectFileEntry } from '$lib/api';
import { MAX_UPLOAD_BYTES } from '$lib/filesManage';

// Managing files from the Files tab (IMM-2431): every action and every error.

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
const big = (name: string, size: number) => Object.defineProperty(new File(['x'], name), 'size', { value: size });

describe('upload', () => {
	it('sends the File as the body to the open folder, then refreshes the list', async () => {
		fetchMock.mockResolvedValue(res(201, {}));
		const { container } = await ready({ path: 'docs' });
		const f = new File(['hello'], 'new one.txt');
		await pick(container, f);
		await waitFor(() => expect(screen.getByRole('status', { name: '' }).textContent).toContain('Uploaded 1 file'));
		expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/content?path=docs%2Fnew%20one.txt']);
		expect(fetchMock.mock.calls[0][1]?.body).toBe(f);
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('shows a busy message while the request is in flight and disables the actions', async () => {
		let finish!: (r: Response) => void;
		fetchMock.mockReturnValue(new Promise((r) => (finish = r)));
		const { container } = await ready();
		await pick(container, new File(['x'], 'slow.txt'));
		expect(await screen.findByText(/Uploading slow\.txt/)).toBeTruthy();
		expect((screen.getByRole('button', { name: 'Upload' }) as HTMLButtonElement).disabled).toBe(true);
		finish(res(201, {}));
		await waitFor(() => expect(screen.queryByText(/Uploading/)).toBeNull());
	});

	it('refuses a file over 25 MiB with a clear message and sends nothing', async () => {
		const { container } = await ready();
		await pick(container, big('huge.bin', MAX_UPLOAD_BYTES + 1));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('huge.bin');
		expect(alert.textContent).toContain('is 25 MB, over the 25 MB limit'); // the page's own message, with the size
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it('uploads a file of exactly 25 MiB', async () => {
		fetchMock.mockResolvedValue(res(201, {}));
		const { container } = await ready();
		await pick(container, big('edge.bin', MAX_UPLOAD_BYTES));
		await waitFor(() => expect(fetchMock).toHaveBeenCalledOnce());
	});

	it('on 409 offers Replace or Cancel; Replace PUTs with overwrite=true', async () => {
		fetchMock.mockResolvedValueOnce(res(409, { detail: 'exists' })).mockResolvedValueOnce(res(200, {}));
		const { container } = await ready();
		await pick(container, new File(['x'], 'a.txt'));
		const d = await screen.findByRole('dialog', { name: 'Replace a.txt?' });
		await fireEvent.click(within(d).getByRole('button', { name: 'Replace' }));
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/content?path=a.txt', 'PUT /api/v1/projects/p-1/files/content?path=a.txt&overwrite=true']));
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
	});

	it('Cancel on the replace prompt sends no PUT and does not refresh', async () => {
		fetchMock.mockResolvedValueOnce(res(409));
		const { container } = await ready();
		await pick(container, new File(['x'], 'a.txt'));
		await fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
		expect(fetchMock).toHaveBeenCalledOnce();
		expect(listMock).toHaveBeenCalledOnce();
	});

	it('Escape on the replace prompt cancels it', async () => {
		fetchMock.mockResolvedValueOnce(res(409));
		const { container } = await ready();
		await pick(container, new File(['x'], 'a.txt'));
		await fireEvent.keyDown(await screen.findByRole('dialog'), { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
		expect(fetchMock).toHaveBeenCalledOnce();
	});

	it.each([
		[403, /do not have permission/],
		[413, /25 MB/],
		[422, /not accepted/],
		[404, /no longer exists/]
	])('a %i is said in words', async (status, text) => {
		fetchMock.mockResolvedValue(res(status));
		const { container } = await ready();
		await pick(container, new File(['x'], 'z.txt'));
		expect((await screen.findByRole('alert')).textContent).toMatch(text);
		expect(screen.queryByRole('button', { name: 'Retry' })).toBeNull();
	});

	it('a 503 with Retry-After says how long and offers Retry, which sends it again', async () => {
		fetchMock.mockResolvedValueOnce(res(503, null, { 'Retry-After': '3' })).mockResolvedValueOnce(res(201, {}));
		const { container } = await ready();
		await pick(container, new File(['x'], 'z.txt'));
		expect((await screen.findByRole('alert')).textContent).toContain('in 3 seconds');
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await waitFor(() => expect(fetchMock).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
	});

	it('uploads several files in turn and stops at the first failure', async () => {
		fetchMock.mockResolvedValueOnce(res(201, {})).mockResolvedValueOnce(res(403));
		const { container } = await ready();
		await pick(container, new File(['1'], '1.txt'), new File(['2'], '2.txt'), new File(['3'], '3.txt'));
		await screen.findByRole('alert');
		expect(fetchMock).toHaveBeenCalledTimes(2);
	});

	it('dropping files on the list uploads them', async () => {
		fetchMock.mockResolvedValue(res(201, {}));
		const { container } = await ready();
		const f = new File(['d'], 'dropped.txt');
		await fireEvent.drop(container.querySelector('.files')!, { dataTransfer: { files: [f], types: ['Files'] } });
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/content?path=dropped.txt']));
	});
});

describe('drop target', () => {
	it('marks the list while files are dragged over and unmarks on leave', async () => {
		const { container } = await ready();
		const files = container.querySelector('.files')!;
		await fireEvent.dragOver(files, { dataTransfer: { types: ['Files'] } });
		expect(files.classList.contains('dragging')).toBe(true);
		await fireEvent.dragLeave(files);
		expect(files.classList.contains('dragging')).toBe(false);
		await fireEvent.dragOver(files, { dataTransfer: { types: ['text/plain'] } });
		expect(files.classList.contains('dragging')).toBe(false);
	});

	it('a drop while an upload is running is ignored', async () => {
		let finish!: (r: Response) => void;
		fetchMock.mockReturnValue(new Promise((r) => (finish = r)));
		const { container } = await ready();
		await pick(container, new File(['x'], 'first.txt'));
		await screen.findByText(/Uploading first\.txt/);
		await fireEvent.drop(container.querySelector('.files')!, { dataTransfer: { files: [new File(['y'], 'second.txt')], types: ['Files'] } });
		expect(fetchMock).toHaveBeenCalledOnce();
		finish(res(201, {}));
		await waitFor(() => expect(screen.queryByText(/Uploading/)).toBeNull());
	});
});

describe('new folder', () => {
	async function open() {
		const r = await ready({ path: 'docs' });
		await fireEvent.click(screen.getByRole('button', { name: 'New folder' }));
		return { ...r, d: dialog() };
	}

	it('creates it in the open folder and refreshes', async () => {
		fetchMock.mockResolvedValue(res(200, {}));
		const { d } = await open();
		const input = within(d).getByLabelText(/Folder name/) as HTMLInputElement;
		await waitFor(() => expect(document.activeElement).toBe(input));
		await fireEvent.input(input, { target: { value: 'sub' } });
		await fireEvent.click(within(d).getByRole('button', { name: 'Create' }));
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/mkdir?path=docs%2Fsub']));
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('a name with a slash is refused in the dialog without a request', async () => {
		const { d } = await open();
		await fireEvent.input(within(d).getByLabelText(/Folder name/), { target: { value: 'a/b' } });
		await fireEvent.click(within(d).getByRole('button', { name: 'Create' }));
		expect(within(d).getByRole('alert').textContent).toContain('slash');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it.each([
		[403, /permission/],
		[409, /already in use/],
		[503, /not available/]
	])('a %i keeps the dialog open with the reason', async (status, text) => {
		fetchMock.mockResolvedValue(res(status));
		const { d } = await open();
		await fireEvent.input(within(d).getByLabelText(/Folder name/), { target: { value: 'sub' } });
		await fireEvent.click(within(d).getByRole('button', { name: 'Create' }));
		await waitFor(() => expect(within(dialog()).getByRole('alert').textContent).toMatch(text));
	});

	it('Cancel closes it without a request', async () => {
		const { d } = await open();
		await fireEvent.click(within(d).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('dialog')).toBeNull();
		expect(fetchMock).not.toHaveBeenCalled();
	});
});

describe('rename and move', () => {
	async function open(name = 'a.txt') {
		const r = await ready();
		await fireEvent.click(screen.getByRole('button', { name: `Rename or move ${name}` }));
		return { ...r, d: dialog() };
	}

	it('prefills the current path; changing it moves within the project, then refreshes', async () => {
		fetchMock.mockResolvedValue(res(204));
		const { d } = await open();
		const input = within(d).getByLabelText(/New path/) as HTMLInputElement;
		expect(input.value).toBe('a.txt');
		await fireEvent.input(input, { target: { value: 'docs/b c.txt' } });
		await fireEvent.click(within(d).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/move?from=a.txt&to=docs%2Fb%20c.txt']));
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('an unchanged path, an empty one and a .. one are refused locally', async () => {
		const { d } = await open();
		const input = within(d).getByLabelText(/New path/);
		const go = () => fireEvent.click(within(d).getByRole('button', { name: 'Move' }));
		await go();
		expect(within(d).getByRole('alert').textContent).toContain('already is');
		await fireEvent.input(input, { target: { value: '  ' } });
		await go();
		expect(within(d).getByRole('alert').textContent).toContain('Enter a path');
		await fireEvent.input(input, { target: { value: '../x' } });
		await go();
		expect(within(d).getByRole('alert').textContent).toContain('inside the project');
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it.each([
		[409, /already in use/],
		[404, /no longer exists/],
		[403, /permission/]
	])('a %i is shown in the dialog', async (status, text) => {
		fetchMock.mockResolvedValue(res(status));
		const { d } = await open();
		await fireEvent.input(within(d).getByLabelText(/New path/), { target: { value: 'b.txt' } });
		await fireEvent.click(within(d).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(within(dialog()).getByRole('alert').textContent).toMatch(text));
	});

	it('works for a folder', async () => {
		fetchMock.mockResolvedValue(res(204));
		const { d } = await open('docs');
		await fireEvent.input(within(d).getByLabelText(/New path/), { target: { value: 'notes' } });
		await fireEvent.click(within(d).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(calls()).toEqual(['POST /api/v1/projects/p-1/files/move?from=docs&to=notes']));
	});
});

describe('delete', () => {
	it('confirms naming the file, then deletes without recursive and refreshes', async () => {
		fetchMock.mockResolvedValue(res(204));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete a.txt' }));
		const d = dialog();
		expect(d.getAttribute('aria-labelledby')).toBeTruthy();
		expect(within(d).getByRole('heading').textContent).toBe('Delete a.txt?');
		expect(fetchMock).not.toHaveBeenCalled();
		await fireEvent.click(within(d).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(calls()).toEqual(['DELETE /api/v1/projects/p-1/files/entry?path=a.txt']));
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});

	it('a folder says everything in it goes and deletes recursively', async () => {
		fetchMock.mockResolvedValue(res(204));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete docs' }));
		expect(dialog().textContent).toContain('everything in it');
		await fireEvent.click(within(dialog()).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(calls()).toEqual(['DELETE /api/v1/projects/p-1/files/entry?path=docs&recursive=true']));
	});

	it('Cancel (the first focus) deletes nothing', async () => {
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete a.txt' }));
		const cancel = within(dialog()).getByRole('button', { name: 'Cancel' });
		await waitFor(() => expect(document.activeElement).toBe(cancel));
		await fireEvent.click(cancel);
		expect(screen.queryByRole('dialog')).toBeNull();
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it.each([
		[403, /permission/],
		[409, /not empty|already in use/],
		[503, /not available/]
	])('a %i is shown and the dialog stays', async (status, text) => {
		fetchMock.mockResolvedValue(res(status));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete a.txt' }));
		await fireEvent.click(within(dialog()).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(within(dialog()).getByRole('alert').textContent).toMatch(text));
		expect(listMock).toHaveBeenCalledOnce();
	});
});

describe('zip download', () => {
	const pre = (o: object = {}) => ({ files: 2, dirs: 1, bytes: 2048, skipped: 0, exceeded: false, max_bytes: 536870912, max_entries: 10000, ...o });

	it('with a selection, preflights the selected paths and offers the zip link with the count and size', async () => {
		fetchMock.mockResolvedValue(res(200, pre()));
		await ready({ path: 'docs' });
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select a.txt' }));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select docs' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Download 2 selected as zip' }));
		const d = await screen.findByRole('dialog', { name: 'Download as zip' });
		await waitFor(() => expect(within(d).getByRole('status').textContent).toContain('2 files, 1 folder, 2.0 KB'));
		expect(calls()).toEqual(['GET /api/v1/projects/p-1/files/zip/preflight?path=docs%2Fa.txt&path=docs%2Fdocs']);
		const link = within(d).getByRole('link', { name: 'Download zip' });
		expect(link.getAttribute('href')).toBe('/api/v1/projects/p-1/files/zip?path=docs%2Fa.txt&path=docs%2Fdocs');
		await fireEvent.click(link);
		expect(screen.queryByRole('dialog')).toBeNull();
	});

	it('with no selection at the root it asks for the whole project with "."', async () => {
		fetchMock.mockResolvedValue(res(200, pre()));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		await screen.findByRole('link', { name: 'Download zip' });
		expect(calls()).toEqual(['GET /api/v1/projects/p-1/files/zip/preflight?path=.']);
	});

	it('with no selection in a folder it asks for that folder', async () => {
		fetchMock.mockResolvedValue(res(200, pre()));
		await ready({ path: 'docs' });
		await fireEvent.click(screen.getByRole('button', { name: 'Download this folder as zip' }));
		await screen.findByRole('link', { name: 'Download zip' });
		expect(calls()).toEqual(['GET /api/v1/projects/p-1/files/zip/preflight?path=docs']);
	});

	it('exceeded explains the cap and offers no download', async () => {
		fetchMock.mockResolvedValue(res(200, pre({ exceeded: true, max_bytes: 536870912, max_entries: 10000 })));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		const alert = await within(dialog()).findByRole('alert');
		expect(alert.textContent).toContain('too big');
		expect(alert.textContent).toContain('512 MB');
		expect(alert.textContent).toContain('10000 files and folders');
		expect(within(dialog()).queryByRole('link')).toBeNull();
	});

	it('notes skipped links', async () => {
		fetchMock.mockResolvedValue(res(200, pre({ skipped: 3 })));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		await waitFor(() => expect(within(dialog()).getByRole('status').textContent).toContain('3 links or special files will be left out'));
	});

	it.each([
		[403, /permission/],
		[503, /not available/],
		[404, /no longer exists/]
	])('a preflight %i is shown with no download link', async (status, text) => {
		fetchMock.mockResolvedValue(res(status));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		expect((await within(dialog()).findByRole('alert')).textContent).toMatch(text);
		expect(within(dialog()).queryByRole('link')).toBeNull();
	});

	it('Select all selects every file and folder, and again clears', async () => {
		await ready();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select all' }));
		expect(screen.getByRole('button', { name: 'Download 2 selected as zip' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select all' }));
		expect(screen.getByRole('button', { name: 'Download all as zip' })).toBeTruthy();
	});

	it('moving to another folder clears the selection', async () => {
		const { rerender } = await ready();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Select a.txt' }));
		expect(screen.getByRole('button', { name: 'Download 1 selected as zip' })).toBeTruthy();
		await rerender({ path: 'docs' });
		await waitFor(() => expect(screen.getByRole('button', { name: 'Download this folder as zip' })).toBeTruthy());
	});

	it('symlinks and other entries have no checkbox or actions', async () => {
		listMock.mockResolvedValue(listing([entry('ln', 'symlink'), entry('dev', 'other')]));
		await ready();
		expect(screen.queryAllByRole('checkbox', { name: /^Select (ln|dev)/ })).toHaveLength(0);
		expect(screen.queryByRole('button', { name: /Delete ln/ })).toBeNull();
	});
});

describe('dialog accessibility', () => {
	it('is modal and labelled, traps Tab in both directions, restores focus, and makes the page inert', async () => {
		await ready();
		const opener = screen.getByRole('button', { name: 'New folder' });
		opener.focus();
		await fireEvent.click(opener);
		const d = dialog();
		expect(d.getAttribute('aria-modal')).toBe('true');
		expect(within(d).getByRole('heading', { name: 'New folder' }).id).toBe(d.getAttribute('aria-labelledby'));
		const input = within(d).getByLabelText(/Folder name/);
		const create = within(d).getByRole('button', { name: 'Create' });
		await waitFor(() => expect(document.activeElement).toBe(input));
		expect((document.body.firstElementChild as HTMLElement).inert).toBe(true);
		create.focus();
		await fireEvent.keyDown(create, { key: 'Tab' });
		expect(document.activeElement).toBe(input);
		await fireEvent.keyDown(input, { key: 'Tab', shiftKey: true });
		expect(document.activeElement).toBe(create);
		await fireEvent.keyDown(d, { key: 'Escape' });
		expect(screen.queryByRole('dialog')).toBeNull();
		expect((document.body.firstElementChild as HTMLElement).inert).toBe(false);
		expect(document.activeElement).toBe(opener);
	});

	it('toolbar buttons and row actions are labelled per item', async () => {
		await ready();
		for (const n of ['Rename or move a.txt', 'Delete a.txt', 'Rename or move docs', 'Delete docs']) expect(screen.getByRole('button', { name: n })).toBeTruthy();
	});
});

describe('the toolbar shows only on a loaded listing', () => {
	it('not when the listing failed', async () => {
		listMock.mockRejectedValue(Object.assign(new Error('x'), {}));
		const { unmount } = show();
		await screen.findByRole('alert');
		expect(screen.queryByRole('toolbar')).toBeNull();
		unmount();
	});

	it('an empty folder still has Upload', async () => {
		listMock.mockResolvedValue(listing([]));
		show();
		await screen.findByText('No files yet.');
		expect(screen.getByRole('button', { name: 'Upload' })).toBeTruthy();
	});
});
