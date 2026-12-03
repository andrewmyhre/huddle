import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import { sessionStream } from '$lib/agentEvent';
import { ApiError, listProjectFiles, type SessionMessage, type ProjectFileEntry } from '$lib/api';
import { deleteProjectEntry, moveProjectFile } from '$lib/filesManage';
import { phone } from '$lib/phone.svelte';
import { attachmentFiles } from '$lib/attachmentFiles.svelte';

// The attachment menu of the session log (IMM-2434): Open, Open folder, Move, Delete,
// and the log following the file (docs/sessions.md, "Keeping the log in sync").

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
vi.mock('$lib/filesManage', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/filesManage')>();
	return { ...original, moveProjectFile: vi.fn(), deleteProjectEntry: vi.fn() };
});
const list = vi.mocked(listProjectFiles);
const move = vi.mocked(moveProjectFile);
const del = vi.mocked(deleteProjectEntry);

const slug = 'research';
let n = 0;
let pid = 'p-0';
const file = (name: string): ProjectFileEntry => ({ name, kind: 'file', size: 1, mod_time: '2026-11-19T00:00:00Z' });
/** The project's folders as a mutable fixture; an absent folder is a 404. */
let tree: Record<string, string[]> = {};
const serve = () =>
	list.mockImplementation(async (_c, _p, folder = '') => {
		if (!(folder in tree)) throw new ApiError(404, 'GET', undefined);
		return { path: folder, truncated: false, entries: tree[folder].map(file) };
	});

const message = (paths: string[]): SessionMessage =>
	({
		n: 1,
		message: 'see these',
		prompt_id: 'p',
		turn_id: 't',
		sent_at: '2026-11-19T00:00:00Z',
		completed_at: '2026-11-19T00:00:30Z',
		success: true,
		created_by: 'u',
		queued: false,
		consumed_at: null,
		fresh: false,
		attachments: paths.map((p) => ({ project_path: p, name: p.slice(p.lastIndexOf('/') + 1), media_type: 'text/plain', sniffed_media_type: 'text/plain', size_bytes: 1 }))
	}) as unknown as SessionMessage;

function show(paths: string[], extra: Record<string, unknown> = {}) {
	return render(SessionStream, {
		entries: sessionStream([message(paths)], [], false),
		projectFiles: { projectID: pid, slug, ...extra }
	});
}

// Polled as one step: a row swaps its chip for the plain name when its file goes (IMM-2848), so the element found
// by text can be detached by the time it is asked for its row.
const row = (name: string) =>
	waitFor(() => {
		const li = screen.getByText(name).closest('li');
		if (!li) throw new Error(`no row for ${name}`);
		return li as HTMLElement;
	});
const trigger = (name: string) => screen.findByRole('button', { name: `Actions for ${name}` });
async function openMenu(name: string) {
	await fireEvent.click(await trigger(name));
	return screen.findByRole('menu');
}

beforeEach(() => {
	vi.clearAllMocks();
	pid = `p-${++n}`;
	tree = { 'chat_attachments/u1': ['a.txt'] };
	serve();
	phone.current = false;
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

describe('a log without the project files', () => {
	it('counts the attachments and draws each as a plain chip, with no menu and no file lookup (IMM-2848)', () => {
		const { container } = render(SessionStream, { entries: sessionStream([message(['d/a.txt'])], [], false) });
		expect(container.textContent).toContain('1 attachment');
		const chips = within(screen.getByRole('list', { name: 'Attached files' })).getAllByTestId('attachment-chip');
		expect(chips).toHaveLength(1);
		expect(chips[0].tagName).toBe('SPAN');
		expect(chips[0].textContent).toContain('a.txt');
		expect(screen.queryByRole('button', { name: /Actions for/ })).toBeNull();
		expect(list).not.toHaveBeenCalled();
	});
});

describe('the sync state of a row', () => {
	it('checks, then offers the menu for a file that is there', async () => {
		let release: () => void = () => {};
		const held = new Promise<void>((r) => (release = r));
		list.mockImplementation(async () => {
			await held;
			return { path: '', truncated: false, entries: [file('a.txt')] };
		});
		show(['chat_attachments/u1/a.txt']);
		const li = await row('a.txt');
		expect(li.dataset.state).toBe('checking');
		expect(within(li).getByRole('status').textContent).toBe('Checking…');
		expect(within(li).queryByRole('button')).toBeNull();
		release();
		await waitFor(() => expect(li.dataset.state).toBe('present'));
		expect(list).toHaveBeenCalledWith(undefined, pid, 'chat_attachments/u1');
		expect(await trigger('a.txt')).toBeTruthy();
	});

	it('says moved or deleted, with no menu, for a file that is gone (moved elsewhere, say in the Files tab)', async () => {
		tree = { 'chat_attachments/u1': ['other.txt'] };
		show(['chat_attachments/u1/a.txt']);
		const li = await row('a.txt');
		await waitFor(() => expect(li.dataset.state).toBe('missing'));
		expect(within(li).getByRole('status').textContent).toBe('Moved or deleted');
		expect(within(li).queryByRole('button')).toBeNull();
	});

	it('treats a folder that is gone as missing', async () => {
		tree = {};
		show(['chat_attachments/u1/a.txt']);
		await waitFor(async () => expect((await row('a.txt')).dataset.state).toBe('missing'));
	});

	it('keeps Open and Open folder, but not Move or Delete, when the files cannot be read', async () => {
		list.mockRejectedValue(new ApiError(403, 'GET', undefined));
		show(['chat_attachments/u1/a.txt']);
		const menu = await openMenu('a.txt');
		expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Open', 'Open folder']);
		expect((await row('a.txt')).dataset.state).toBe('unknown');
	});

	it('asks once for two attachments in one folder', async () => {
		tree = { d: ['a.txt', 'b.txt'] };
		show(['d/a.txt', 'd/b.txt']);
		await waitFor(async () => expect((await row('b.txt')).dataset.state).toBe('present'));
		expect(list).toHaveBeenCalledTimes(1);
	});
});

describe('Open and Open folder', () => {
	it('Open is the project Files tab at the file, in the same tab', async () => {
		show(['chat_attachments/u1/a.txt']);
		const open = within(await openMenu('a.txt')).getByRole('menuitem', { name: 'Open' });
		expect(open.getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=chat_attachments%2Fu1&file=chat_attachments%2Fu1%2Fa.txt`);
		expect(open.getAttribute('target')).toBeNull();
	});

	it('Open is the same project Files link on a phone: one link form, no content link, no new tab', async () => {
		vi.stubGlobal('matchMedia', () => ({ matches: true, addEventListener() {}, removeEventListener() {} }));
		show(['chat_attachments/u1/a.txt']);
		const open = within(await openMenu('a.txt')).getByRole('menuitem', { name: 'Open' });
		expect(open.getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=chat_attachments%2Fu1&file=chat_attachments%2Fu1%2Fa.txt`);
		expect(open.getAttribute('target')).toBeNull();
	});

	it('names the project\'s organization in both links when it is known', async () => {
		show(['chat_attachments/u1/a.txt'], { organization: 'acme' });
		const menu = await openMenu('a.txt');
		expect(within(menu).getByRole('menuitem', { name: 'Open' }).getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=chat_attachments%2Fu1&file=chat_attachments%2Fu1%2Fa.txt&org=acme`);
		expect(within(menu).getByRole('menuitem', { name: 'Open folder' }).getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=chat_attachments%2Fu1&org=acme`);
	});

	it('Open folder is the project Files tab at the folder', async () => {
		show(['chat_attachments/u1/a.txt']);
		const folder = within(await openMenu('a.txt')).getByRole('menuitem', { name: 'Open folder' });
		expect(folder.getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=chat_attachments%2Fu1`);
	});

	it('Open folder for a file in the root is the tab at its root', async () => {
		tree = { '': ['r.txt'] };
		show(['r.txt']);
		expect(within(await openMenu('r.txt')).getByRole('menuitem', { name: 'Open folder' }).getAttribute('href')).toBe(`/projects/${slug}?tab=files`);
	});
});

describe('Move', () => {
	async function startMove() {
		show(['chat_attachments/u1/a.txt']);
		const menu = await openMenu('a.txt');
		await fireEvent.click(within(menu).getByRole('menuitem', { name: 'Move…' }));
		const form = await screen.findByRole('form', { name: 'Move a.txt' });
		return { form, input: within(form).getByLabelText('New path') as HTMLInputElement };
	}

	it('moves the file, then the row follows it', async () => {
		move.mockImplementation(async () => {
			tree = { 'chat_attachments/u1': [], docs: ['b.txt'] };
		});
		const { form, input } = await startMove();
		expect(input.value).toBe('chat_attachments/u1/a.txt');
		expect(document.activeElement).toBe(input);
		await fireEvent.input(input, { target: { value: 'docs/b.txt' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(move).toHaveBeenCalledWith(pid, 'chat_attachments/u1/a.txt', 'docs/b.txt', { signal: expect.any(AbortSignal) }));
		const li = await row('b.txt');
		await waitFor(() => expect(li.dataset.how).toBe('moved'));
		expect(li.dataset.state).toBe('present');
		expect(li.textContent).toContain('Moved to docs/b.txt');
		expect(screen.queryByRole('form')).toBeNull();
		// the menu now acts on the new path
		expect(within(await openMenu('b.txt')).getByRole('menuitem', { name: 'Open folder' }).getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=docs`);
	});

	it('refuses a bad path without calling the API', async () => {
		const { form, input } = await startMove();
		await fireEvent.input(input, { target: { value: 'docs/' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		expect((await within(form).findByRole('alert')).textContent).toContain('slash');
		expect(move).not.toHaveBeenCalled();
	});

	it('a 404 on move re-checks the row to missing', async () => {
		const { form, input } = await startMove();
		await fireEvent.input(input, { target: { value: 'docs/b.txt' } });
		tree = { 'chat_attachments/u1': [] };
		move.mockRejectedValueOnce(new ApiError(404, 'POST', undefined));
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		await waitFor(async () => expect((await row('a.txt')).dataset.state).toBe('missing'));
	});

	it('says why a move failed and keeps the form: no permission, a file in the way', async () => {
		const { form, input } = await startMove();
		await fireEvent.input(input, { target: { value: 'docs/b.txt' } });
		move.mockRejectedValueOnce(new ApiError(403, 'POST', undefined));
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		expect((await within(form).findByRole('alert')).textContent).toBe('You do not have permission to move a.txt.');
		move.mockRejectedValueOnce(new ApiError(409, 'POST', undefined));
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(within(form).getByRole('alert').textContent).toContain('that name is already in use'));
		expect((await row('a.txt')).dataset.state).toBe('present');
	});

	it('Cancel closes the form and returns focus to the menu button', async () => {
		const { form } = await startMove();
		await fireEvent.click(within(form).getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Actions for a.txt' })));
		expect(move).not.toHaveBeenCalled();
	});
});

describe('focus after an action', () => {
	it('after a move, focus is on the row menu button', async () => {
		move.mockImplementation(async () => {
			tree = { 'chat_attachments/u1': [], docs: ['b.txt'] };
		});
		show(['chat_attachments/u1/a.txt']);
		await fireEvent.click(within(await openMenu('a.txt')).getByRole('menuitem', { name: 'Move…' }));
		const form = await screen.findByRole('form', { name: 'Move a.txt' });
		await fireEvent.input(within(form).getByLabelText('New path'), { target: { value: 'docs/b.txt' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Actions for b.txt' })));
	});

	it('after a delete, focus is on the row status text, not the page', async () => {
		del.mockImplementation(async () => {
			tree = { 'chat_attachments/u1': [] };
		});
		show(['chat_attachments/u1/a.txt']);
		await fireEvent.click(within(await openMenu('a.txt')).getByRole('menuitem', { name: 'Delete…' }));
		await fireEvent.click(within(await screen.findByRole('group', { name: 'Delete a.txt' })).getByRole('button', { name: 'Delete' }));
		const li = await row('a.txt');
		await waitFor(() => expect(document.activeElement).toBe(within(li).getByRole('status')));
		expect(within(li).getByRole('status').textContent).toBe('Deleted');
	});

	it('does not take focus from somewhere else when a file goes', async () => {
		show(['chat_attachments/u1/a.txt']);
		const li = await row('a.txt');
		await waitFor(() => expect(li.dataset.state).toBe('present'));
		const other = document.createElement('button');
		document.body.append(other);
		other.focus();
		tree = { 'chat_attachments/u1': [] };
		attachmentFiles.refresh();
		await waitFor(() => expect(li.dataset.state).toBe('missing'));
		await new Promise((r) => setTimeout(r, 10));
		expect(document.activeElement).toBe(other);
		other.remove();
	});
});

describe('a folder as the attachment path', () => {
	it('offers only Open folder, at the path itself', async () => {
		tree = { chat_attachments: ['u1'] };
		list.mockImplementation(async () => ({ path: 'chat_attachments', truncated: false, entries: [{ name: 'u1', kind: 'dir', size: 0, mod_time: '2026-11-19T00:00:00Z' }] }));
		show(['chat_attachments/u1']);
		const menu = await openMenu('u1');
		expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Open folder']);
		expect(within(menu).getByRole('menuitem').getAttribute('href')).toBe(`/projects/${slug}?tab=files&path=chat_attachments%2Fu1`);
	});
});

describe('calls stop with the row', () => {
	it('aborts a move in flight when the row goes', async () => {
		let sig: AbortSignal | undefined;
		move.mockImplementation((_p, _f, _t, o) => {
			sig = o?.signal;
			return new Promise(() => {});
		});
		const r = show(['chat_attachments/u1/a.txt']);
		await fireEvent.click(within(await openMenu('a.txt')).getByRole('menuitem', { name: 'Move…' }));
		const form = await screen.findByRole('form', { name: 'Move a.txt' });
		await fireEvent.input(within(form).getByLabelText('New path'), { target: { value: 'docs/b.txt' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Move' }));
		await waitFor(() => expect(sig).toBeDefined());
		expect(sig!.aborted).toBe(false);
		r.unmount();
		expect(sig!.aborted).toBe(true);
	});
});

describe('Delete', () => {
	async function startDelete() {
		show(['chat_attachments/u1/a.txt']);
		const menu = await openMenu('a.txt');
		await fireEvent.click(within(menu).getByRole('menuitem', { name: 'Delete…' }));
		return screen.findByRole('group', { name: 'Delete a.txt' });
	}

	it('asks first, with Cancel focused, and deletes nothing until confirmed', async () => {
		const g = await startDelete();
		expect(document.activeElement).toBe(within(g).getByRole('button', { name: 'Cancel' }));
		expect(del).not.toHaveBeenCalled();
		await fireEvent.click(within(g).getByRole('button', { name: 'Cancel' }));
		expect(del).not.toHaveBeenCalled();
		expect(screen.queryByRole('group', { name: 'Delete a.txt' })).toBeNull();
	});

	it('deletes the file, then the row says Deleted and has no menu', async () => {
		del.mockImplementation(async () => {
			tree = { 'chat_attachments/u1': [] };
		});
		const g = await startDelete();
		await fireEvent.click(within(g).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(del).toHaveBeenCalledWith(pid, 'chat_attachments/u1/a.txt', false, { signal: expect.any(AbortSignal) }));
		const li = await row('a.txt');
		await waitFor(() => expect(li.dataset.how).toBe('deleted'));
		expect(li.dataset.state).toBe('missing');
		expect(within(li).getByRole('status').textContent).toBe('Deleted');
		expect(within(li).queryByRole('button')).toBeNull();
	});

	it('says why a delete failed and leaves the row alone', async () => {
		const g = await startDelete();
		del.mockRejectedValueOnce(new ApiError(403, 'DELETE', undefined));
		await fireEvent.click(within(g).getByRole('button', { name: 'Delete' }));
		expect((await within(g).findByRole('alert')).textContent).toBe('You do not have permission to delete a.txt.');
		expect((await row('a.txt')).dataset.state).toBe('present');
	});

	it('a 404 on delete refreshes the row to missing', async () => {
		const g = await startDelete();
		tree = { 'chat_attachments/u1': [] };
		del.mockRejectedValueOnce(new ApiError(404, 'DELETE', undefined));
		await fireEvent.click(within(g).getByRole('button', { name: 'Delete' }));
		await waitFor(async () => expect((await row('a.txt')).dataset.state).toBe('missing'));
	});
});

describe('the menu button pattern', () => {
	it('draws the dropdown as attach-menu, never the bare menu class the app sidebar owns (IMM-2834)', async () => {
		show(['chat_attachments/u1/a.txt']);
		const menu = await openMenu('a.txt');
		expect(menu.classList.contains('attach-menu')).toBe(true);
		expect(menu.classList.contains('menu')).toBe(false);
	});

	it('names its state and its menu, and opens and closes with the button', async () => {
		show(['chat_attachments/u1/a.txt']);
		const b = await trigger('a.txt');
		expect(b.getAttribute('aria-haspopup')).toBe('menu');
		expect(b.getAttribute('aria-expanded')).toBe('false');
		expect(b.hasAttribute('aria-controls')).toBe(false);
		await fireEvent.click(b);
		const menu = await screen.findByRole('menu');
		// a click (and so Enter and Space) lands on the first item, as the APG says
		await waitFor(() => expect(document.activeElement).toBe(within(menu).getAllByRole('menuitem')[0]));
		expect(b.getAttribute('aria-expanded')).toBe('true');
		expect(b.getAttribute('aria-controls')).toBe(menu.id);
		expect(within(menu).getAllByRole('menuitem').map((i) => i.textContent)).toEqual(['Open', 'Open folder', 'Move…', 'Delete…']);
		await fireEvent.click(b);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('ArrowDown opens it on the first item, ArrowUp on the last', async () => {
		show(['chat_attachments/u1/a.txt']);
		const b = await trigger('a.txt');
		await fireEvent.keyDown(b, { key: 'ArrowDown' });
		const first = (await screen.findAllByRole('menuitem'))[0];
		await waitFor(() => expect(document.activeElement).toBe(first));
		await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
		await fireEvent.keyDown(b, { key: 'ArrowUp' });
		const all = await screen.findAllByRole('menuitem');
		await waitFor(() => expect(document.activeElement).toBe(all[all.length - 1]));
	});

	it('arrows move and wrap, Home and End jump', async () => {
		show(['chat_attachments/u1/a.txt']);
		await fireEvent.keyDown(await trigger('a.txt'), { key: 'ArrowDown' });
		const menu = await screen.findByRole('menu');
		const items = within(menu).getAllByRole('menuitem');
		await waitFor(() => expect(document.activeElement).toBe(items[0]));
		await fireEvent.keyDown(menu, { key: 'ArrowDown' });
		expect(document.activeElement).toBe(items[1]);
		await fireEvent.keyDown(menu, { key: 'ArrowUp' });
		await fireEvent.keyDown(menu, { key: 'ArrowUp' });
		expect(document.activeElement).toBe(items[3]);
		await fireEvent.keyDown(menu, { key: 'ArrowDown' });
		expect(document.activeElement).toBe(items[0]);
		await fireEvent.keyDown(menu, { key: 'End' });
		expect(document.activeElement).toBe(items[3]);
		await fireEvent.keyDown(menu, { key: 'Home' });
		expect(document.activeElement).toBe(items[0]);
	});

	it('Escape closes it and returns focus to the button; Tab closes it', async () => {
		show(['chat_attachments/u1/a.txt']);
		const b = await trigger('a.txt');
		await fireEvent.keyDown(b, { key: 'ArrowDown' });
		await fireEvent.keyDown(await screen.findByRole('menu'), { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(b);
		await fireEvent.click(b);
		await fireEvent.keyDown(await screen.findByRole('menu'), { key: 'Tab' });
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('a press outside closes it, a press inside does not', async () => {
		show(['chat_attachments/u1/a.txt']);
		const menu = await openMenu('a.txt');
		await fireEvent.pointerDown(menu);
		expect(screen.queryByRole('menu')).not.toBeNull();
		await fireEvent.pointerDown(document.body);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('pressing the button while the menu is open closes it once, and the click does not reopen it', async () => {
		show(['chat_attachments/u1/a.txt']);
		const b = await trigger('a.txt');
		await openMenu('a.txt');
		await fireEvent.pointerDown(b);
		expect(screen.queryByRole('menu')).not.toBeNull();
		await fireEvent.click(b);
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('a slow earlier check does not overwrite a later one', async () => {
		let release: () => void = () => {};
		const held = new Promise<void>((r) => (release = r));
		let calls = 0;
		list.mockImplementation(async () => {
			if (++calls === 1) {
				await held;
				return { path: '', truncated: false, entries: [file('a.txt')] };
			}
			return { path: '', truncated: false, entries: [] };
		});
		show(['chat_attachments/u1/a.txt']);
		const li = await row('a.txt');
		attachmentFiles.refresh();
		await waitFor(() => expect(li.dataset.state).toBe('missing'));
		release();
		await new Promise((r) => setTimeout(r, 20));
		expect(li.dataset.state).toBe('missing');
	});

	it('every control is at least 44px by its rule', () => {
		const css = import.meta.glob('./AttachmentMenu.svelte', { query: '?raw', eager: true, import: 'default' });
		const src = Object.values(css)[0] as string;
		expect(src).toMatch(/\.trigger,\s*\.attach-menu a,\s*\.attach-menu button\s*\{[^}]*min-height: var\(--touch, 44px\);[^}]*min-width: var\(--touch, 44px\)/);
		expect(src).toMatch(/\.panel input \{[^}]*min-height: var\(--touch, 44px\)/);
		expect(src).toMatch(/\.buttons \.button \{[^}]*min-height: var\(--touch, 44px\)/);
	});
});
