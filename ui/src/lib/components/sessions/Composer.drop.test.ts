import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import Composer from './Composer.svelte';
import { AttachmentTray } from './attachmentTray.svelte';

afterEach(cleanup);

function mount(extra: Record<string, unknown> = {}) {
	const tray = new AttachmentTray('p1', { fetch: vi.fn(() => new Promise<Response>(() => {})) as never, uuid: (() => { let n = 0; return () => `u${++n}`; })() });
	const add = vi.spyOn(tray, 'add');
	render(Composer, { props: { label: 'Msg', value: '', actionLabel: 'Send', onaction: vi.fn(), tray, ...extra } });
	return { tray, add, box: screen.getByTestId('composer') };
}
const file = (n = 'a.txt') => new File(['x'], n, { type: 'text/plain' });
function dt(over: Record<string, unknown>) {
	return { types: ['Files'], files: [], items: [], dropEffect: 'none', ...over };
}
function drag(type: string, el: Element, data: unknown) {
	return fireEvent(el, Object.assign(new Event(type, { bubbles: true, cancelable: true }), { dataTransfer: data }));
}
const fileItem = (f: File, entry?: unknown) => ({ kind: 'file', getAsFile: () => f, webkitGetAsEntry: () => entry ?? null });

describe('Composer drop and paste (IMM-2717)', () => {
	it('a dropped file goes through tray.add, the picker path, and shows in the tray', async () => {
		const { add, tray, box } = mount();
		const f = file();
		await drag('drop', box, dt({ files: [f], items: [fileItem(f)] }));
		await waitFor(() => expect(add).toHaveBeenCalledTimes(1));
		expect(add.mock.calls[0][0]).toEqual([f]);
		expect(tray.items.map((i) => i.name)).toEqual(['a.txt']);
	});

	it('shows the drop target while a file drag is over, hides it on leave', async () => {
		const { box } = mount();
		await drag('dragenter', box, dt({}));
		expect(screen.getByText('Drop files to attach')).toBeTruthy();
		await drag('dragleave', box, dt({}));
		expect(screen.queryByText('Drop files to attach')).toBeNull();
	});

	it('ignores a text drag: no target, not prevented', async () => {
		const { box, add } = mount();
		const d = dt({ types: ['text/plain'] });
		await drag('dragenter', box, d);
		expect(screen.queryByText('Drop files to attach')).toBeNull();
		const ev = Object.assign(new Event('drop', { bubbles: true, cancelable: true }), { dataTransfer: d });
		box.dispatchEvent(ev);
		expect(ev.defaultPrevented).toBe(false);
		expect(add).not.toHaveBeenCalled();
	});

	it('does nothing when locked, disabled or without a tray, and shows no target', async () => {
		for (const extra of [{ attachLocked: true }, { disabled: true }]) {
			const { box, add } = mount(extra);
			const f = file();
			await drag('dragenter', box, dt({}));
			expect(screen.queryByText('Drop files to attach')).toBeNull();
			await drag('drop', box, dt({ files: [f], items: [fileItem(f)] }));
			expect(add).not.toHaveBeenCalled();
			cleanup();
		}
		render(Composer, { props: { label: 'Msg', value: '', actionLabel: 'Send', onaction: vi.fn() } });
		const box = screen.getByTestId('composer');
		await drag('dragenter', box, dt({}));
		expect(screen.queryByText('Drop files to attach')).toBeNull();
	});

	it('a file drop elsewhere on the page is default-prevented, a text drop is not', () => {
		mount();
		const over = Object.assign(new Event('dragover', { bubbles: true, cancelable: true }), { dataTransfer: dt({}) });
		document.body.dispatchEvent(over);
		expect(over.defaultPrevented).toBe(true);
		const drop = Object.assign(new Event('drop', { bubbles: true, cancelable: true }), { dataTransfer: dt({}) });
		document.body.dispatchEvent(drop);
		expect(drop.defaultPrevented).toBe(true);
		const text = Object.assign(new Event('drop', { bubbles: true, cancelable: true }), { dataTransfer: dt({ types: ['text/plain'] }) });
		document.body.dispatchEvent(text);
		expect(text.defaultPrevented).toBe(false);
	});

	it('pasting a file attaches it and swallows the paste; pasting text does not', async () => {
		const { add } = mount();
		const ta = screen.getByRole('textbox', { name: 'Msg' });
		const f = file('shot.png');
		const ev = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { items: [fileItem(f)], getData: () => '' } });
		ta.dispatchEvent(ev);
		expect(add).toHaveBeenCalledWith([f]);
		expect(ev.defaultPrevented).toBe(true);
		const t = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), {
			clipboardData: { items: [{ kind: 'string', getAsFile: () => null }], getData: () => '' }
		});
		ta.dispatchEvent(t);
		expect(t.defaultPrevented).toBe(false);
		expect(add).toHaveBeenCalledTimes(1);
	});

	it('a copied web image (the picture and its <img> markup, no text) attaches; markup with no picture or with text does not (IMM-2951)', () => {
		const { add } = mount();
		const ta = screen.getByRole('textbox', { name: 'Msg' });
		const png = new File(['x'], 'copy.png', { type: 'image/png' });
		const paste = (types: string[], items: unknown[], html: string) => {
			const ev = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { types, items, getData: (t: string) => (t === 'text/html' ? html : '') } });
			ta.dispatchEvent(ev);
			return ev;
		};
		const img = paste(['text/html', 'Files'], [fileItem(png)], '<img src="https://x/a.png">');
		expect(add).toHaveBeenCalledWith([png]);
		expect(img.defaultPrevented).toBe(true);
		// A spreadsheet: markup, a picture of the cells, no <img> tag in the markup the text came from.
		paste(['text/html', 'Files'], [fileItem(png)], '<table><tr><td>1</td></tr></table>');
		// A picture that is not an image file.
		paste(['text/html', 'Files'], [fileItem(file('a.txt'))], '<img src="x">');
		// Words in the markup are text the person meant: not taken for a picture (the editor reads them), whatever tag wraps them.
		paste(['text/html', 'Files'], [fileItem(png)], '<p>Caption text here</p><img src="x">');
		paste(['text/html', 'Files'], [fileItem(png)], '<img src="x"><span>caption</span>');
		expect(add).toHaveBeenCalledTimes(1);
		// Markup scaffolding around only a picture (a browser adds meta, comments and blank paragraphs) is still the picture.
		const wrapped = paste(['text/html', 'Files'], [fileItem(png)], '<meta charset="utf-8"><!--StartFragment--><p>&nbsp; </p><img src="x"><!--EndFragment-->');
		expect(wrapped.defaultPrevented).toBe(true);
		expect(add).toHaveBeenCalledTimes(2);
		// Text beside it is the thing meant.
		paste(['text/html', 'text/plain', 'Files'], [fileItem(png)], '<img src="x">');
		// Each of those was the editor's to read (it may or may not prevent the default itself): only the picture-only ones reached the tray.
		expect(add).toHaveBeenCalledTimes(2);
	});

	it('paste is ignored when locked', () => {
		const { add } = mount({ attachLocked: true });
		const ta = screen.getByRole('textbox', { name: 'Msg' });
		ta.dispatchEvent(Object.assign(new Event('paste', { bubbles: true, cancelable: true }), { clipboardData: { items: [fileItem(file())], getData: () => '' } }));
		expect(add).not.toHaveBeenCalled();
	});

	it('a dropped folder is opened for its files; an unreadable one gives the folders notice', async () => {
		const inner = file('in.txt');
		const dir = (kids: unknown[], fail = false) => ({
			isFile: false,
			isDirectory: true,
			createReader: () => {
				let done = false;
				return {
					readEntries: (ok: (e: unknown[]) => void, err: (e: unknown) => void) => {
						if (fail) return err(new Error('x'));
						ok(done ? [] : kids);
						done = true;
					}
				};
			}
		});
		const leaf = { isFile: true, isDirectory: false, file: (ok: (f: File) => void) => ok(inner) };
		const { box, add } = mount();
		await drag('drop', box, dt({ items: [fileItem(file('d'), dir([leaf]))] }));
		await waitFor(() => expect(add).toHaveBeenCalledWith([inner], 0));
		await drag('drop', box, dt({ items: [fileItem(file('e'), dir([], true))] }));
		await waitFor(() => expect(add).toHaveBeenLastCalledWith([], 1));
	});

	it('an empty folder counts as a folder that cannot be attached', async () => {
		const empty = { isFile: false, isDirectory: true, createReader: () => ({ readEntries: (ok: (e: unknown[]) => void) => ok([]) }) };
		const { box, add } = mount();
		await drag('drop', box, dt({ items: [fileItem(file('e'), empty)] }));
		await waitFor(() => expect(add).toHaveBeenCalledWith([], 1));
	});

	it('a send that locks the tray while a folder is being read drops the files', async () => {
		let finish: (e: unknown[]) => void = () => {};
		const slow = { isFile: false, isDirectory: true, createReader: () => ({ readEntries: (ok: (e: unknown[]) => void) => (finish = ok) }) };
		const tray = new AttachmentTray('p1', { fetch: vi.fn(() => new Promise<Response>(() => {})) as never });
		const add = vi.spyOn(tray, 'add');
		const view = render(Composer, { props: { label: 'Msg', value: '', actionLabel: 'Send', onaction: vi.fn(), tray } });
		await drag('drop', screen.getByTestId('composer'), dt({ items: [fileItem(file('d'), slow)] }));
		await view.rerender({ attachLocked: true });
		finish([]);
		await new Promise((r) => setTimeout(r, 20));
		expect(add).not.toHaveBeenCalled();
	});

	it('pasting a mixed clipboard (text beside an image) is left to the browser', () => {
		const { add } = mount();
		const ta = screen.getByRole('textbox', { name: 'Msg' });
		const ev = Object.assign(new Event('paste', { bubbles: true, cancelable: true }), {
			clipboardData: { types: ['text/plain', 'text/html', 'Files'], items: [fileItem(file('cells.png'))], getData: () => '' }
		});
		ta.dispatchEvent(ev);
		expect(add).not.toHaveBeenCalled();
		expect(ev.defaultPrevented).toBe(false);
	});

	it('a folder over the cap is cut at 200 files with a notice; nested folders are read', async () => {
		const leaf = (n: string) => ({ isFile: true, isDirectory: false, file: (ok: (f: File) => void) => ok(file(n)) });
		const dir = (kids: unknown[]) => ({
			isFile: false,
			isDirectory: true,
			createReader: () => {
				let done = false;
				return { readEntries: (ok: (e: unknown[]) => void) => { ok(done ? [] : kids); done = true; } };
			}
		});
		const { box, add, tray } = mount();
		const big = dir(Array.from({ length: 250 }, (_, i) => leaf(`f${i}`)));
		await drag('drop', box, dt({ items: [fileItem(file('big'), big)] }));
		await waitFor(() => expect(add).toHaveBeenCalledTimes(1));
		expect((add.mock.calls[0][0] as File[]).length).toBe(200);
		expect(tray.notice).toContain('Only the first 200 files in the folder were read');
		await drag('drop', box, dt({ items: [fileItem(file('n'), dir([dir([dir([leaf('deep.txt')])])]))] }));
		await waitFor(() => expect(add).toHaveBeenCalledTimes(2));
		expect((add.mock.calls[1][0] as File[]).map((f) => f.name)).toEqual(['deep.txt']);
	});

	it('a composer disabled while a folder is being read drops the files', async () => {
		let finish: (e: unknown[]) => void = () => {};
		const slow = { isFile: false, isDirectory: true, createReader: () => ({ readEntries: (ok: (e: unknown[]) => void) => (finish = ok) }) };
		const tray = new AttachmentTray('p1', { fetch: vi.fn(() => new Promise<Response>(() => {})) as never });
		const add = vi.spyOn(tray, 'add');
		const view = render(Composer, { props: { label: 'Msg', value: '', actionLabel: 'Send', onaction: vi.fn(), tray } });
		await drag('drop', screen.getByTestId('composer'), dt({ items: [fileItem(file('d'), slow)] }));
		await view.rerender({ disabled: true });
		finish([]);
		await new Promise((r) => setTimeout(r, 20));
		expect(add).not.toHaveBeenCalled();
	});
});
