import ProjectFiles from './ProjectFiles.svelte';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { listProjectFiles, type ProjectFileEntry, type ProjectFileListing } from '$lib/api';

const slug = 'research';
import { openFilesStream } from '$lib/filesStream';

// Live listing (IMM-2563): the server pushes the folder's listing and it is merged by name,
// so a row that did not change keeps its DOM node and nothing flashes.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
vi.mock('$lib/filesStream', () => ({ openFilesStream: vi.fn() }));
const listMock = vi.mocked(listProjectFiles);
const streamMock = vi.mocked(openFilesStream);
const fetchMock = vi.fn<typeof fetch>();
vi.stubGlobal('fetch', fetchMock);

const entry = (name: string, kind: ProjectFileEntry['kind'] = 'file', size = 1): ProjectFileEntry => ({ name, kind, size, mod_time: '2026-11-19T10:00:00Z' });
const listing = (...entries: ProjectFileEntry[]): ProjectFileListing => ({ path: '', truncated: false, entries });

let push: (l: ProjectFileListing) => void;
let gone: () => void;
let stale: (v: boolean) => void;
let reloadAsk: () => void;
let closed: ReturnType<typeof vi.fn>;

beforeEach(() => {
	vi.clearAllMocks();
	closed = vi.fn();
	streamMock.mockImplementation((_id, _path, o) => {
		push = o.onListing;
		gone = o.onGone;
		stale = o.onStale!;
		reloadAsk = o.reload!;
		return closed as unknown as () => void;
	});
});
afterEach(cleanup);

async function show(path = '') {
	const r = render(ProjectFiles, { props: { projectID: 'p-1', slug, path } });
	await screen.findByRole('list', { name: /Files/ });
	await waitFor(() => expect(streamMock).toHaveBeenCalled());
	return r;
}
const row = (name: string) => screen.getByRole('link', { name: new RegExp(`^${name}`) }).closest('li') as HTMLElement;

describe('live updates', () => {
	it('subscribes to the open folder of the project, and closes when the page goes', async () => {
		listMock.mockResolvedValue({ ...listing(entry('a.txt')), path: 'docs' });
		const { unmount } = await show('docs');
		expect(streamMock.mock.calls[0][0]).toBe('p-1');
		expect(streamMock.mock.calls[0][1]).toBe('docs');
		expect(closed).not.toHaveBeenCalled();
		unmount();
		expect(closed).toHaveBeenCalled();
	});

	it('a pushed change keeps the rows that did not change as the same DOM nodes', async () => {
		listMock.mockResolvedValue(listing(entry('a.txt'), entry('b.txt'), entry('docs', 'dir')));
		await show();
		const [a, b, docs] = [row('a.txt'), row('b.txt'), row('docs')];
		// c.txt arrives (sorted between), b.txt grows, a.txt is untouched
		push(listing(entry('a.txt'), entry('b.txt', 'file', 99), entry('c.txt'), entry('docs', 'dir')));
		await screen.findByRole('link', { name: /^c\.txt/ });
		expect(row('a.txt')).toBe(a);
		expect(row('b.txt')).toBe(b);
		expect(row('docs')).toBe(docs);
		expect(within(row('b.txt')).getByText(/99 B/)).toBeTruthy();
	});

	it('a row that is removed goes, and the others stay the same nodes', async () => {
		listMock.mockResolvedValue(listing(entry('a.txt'), entry('b.txt')));
		await show();
		const b = row('b.txt');
		push(listing(entry('b.txt')));
		await waitFor(() => expect(screen.queryByRole('link', { name: /^a\.txt/ })).toBeNull());
		expect(row('b.txt')).toBe(b);
	});

	it('a new row inserted before others does not hand them another row\'s node', async () => {
		listMock.mockResolvedValue(listing(entry('b.txt'), entry('c.txt')));
		await show();
		const [b, c] = [row('b.txt'), row('c.txt')];
		push(listing(entry('a.txt'), entry('b.txt'), entry('c.txt')));
		await screen.findByRole('link', { name: /^a\.txt/ });
		expect(row('b.txt')).toBe(b);
		expect(row('c.txt')).toBe(c);
	});

	it('an identical push renders nothing again: no loading state, same list node', async () => {
		listMock.mockResolvedValue(listing(entry('a.txt')));
		await show();
		const ul = screen.getByRole('list', { name: 'Files' });
		const a = row('a.txt');
		push(listing(entry('a.txt')));
		expect(screen.queryByText(/Loading files/)).toBeNull();
		expect(screen.getByRole('list', { name: 'Files' })).toBe(ul);
		expect(row('a.txt')).toBe(a);
	});

	it('the reload after an action (a delete) merges: the other rows stay the same nodes, no loading state', async () => {
		fetchMock.mockResolvedValue(new Response(null, { status: 204 }));
		listMock.mockResolvedValue(listing(entry('a.txt'), entry('b.txt')));
		await show();
		const b = row('b.txt');
		listMock.mockResolvedValue(listing(entry('b.txt')));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete a.txt' }));
		await fireEvent.click(within(await screen.findByRole('dialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(screen.queryByRole('link', { name: /^a\.txt/ })).toBeNull());
		expect(listMock).toHaveBeenCalledTimes(2);
		expect(screen.queryByText(/Loading files/)).toBeNull();
		expect(row('b.txt')).toBe(b);
	});

	it('says quietly when live updates are down, asks a reload that merges, and drops the note when they are back', async () => {
		listMock.mockResolvedValue(listing(entry('a.txt')));
		await show();
		const a = row('a.txt');
		stale(true);
		expect((await screen.findByText(/Live updates are paused/)).getAttribute('role')).toBe('status');
		listMock.mockResolvedValue(listing(entry('a.txt'), entry('b.txt')));
		reloadAsk();
		await screen.findByRole('link', { name: /^b\.txt/ });
		expect(row('a.txt')).toBe(a);
		stale(false);
		await waitFor(() => expect(screen.queryByText(/Live updates are paused/)).toBeNull());
	});

	it('a folder that is gone shows the missing state', async () => {
		listMock.mockResolvedValue(listing(entry('a.txt')));
		await show();
		gone();
		await waitFor(() => expect(screen.queryByRole('list', { name: 'Files' })).toBeNull());
	});
});
