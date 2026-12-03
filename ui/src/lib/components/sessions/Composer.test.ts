import { editorOf, messageField, typeMarkdown } from './editorTestKit';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { createRawSnippet } from 'svelte';
import Composer from './Composer.svelte';
import { enterToSend } from './enterToSend';

afterEach(cleanup);

const options = createRawSnippet(() => ({ render: () => '<input aria-label="Temperature" />' }));

function mount(extra: Record<string, unknown> = {}) {
	const onaction = vi.fn();
	render(Composer, { props: { label: 'Follow-up', value: '', actionLabel: 'Send', onaction, options, ...extra } });
	return { onaction };
}

describe('Composer (IMM-2418)', () => {
	it('has Send and the cog as real buttons, the cog named Options and collapsed', () => {
		mount();
		expect(screen.getByRole('button', { name: 'Send' })).toBeTruthy();
		const cog = screen.getByRole('button', { name: 'Options' });
		expect(cog.getAttribute('aria-expanded')).toBe('false');
		expect(document.getElementById(cog.getAttribute('aria-controls')!)!.hidden).toBe(true);
	});

	it('the cog toggles the panel and aria-expanded', async () => {
		mount();
		const cog = screen.getByRole('button', { name: 'Options' });
		const panel = document.getElementById(cog.getAttribute('aria-controls')!)!;
		await fireEvent.click(cog);
		expect(cog.getAttribute('aria-expanded')).toBe('true');
		expect(panel.hidden).toBe(false);
		await fireEvent.click(cog);
		expect(panel.hidden).toBe(true);
	});

	it('the cog lives in the same box as the editor, before Send', () => {
		mount();
		// The editable element sits in the editor's wrapper, which is the box's child (IMM-2950).
		const ta = messageField('Follow-up').parentElement!;
		const cog = screen.getByRole('button', { name: 'Options' });
		expect(ta.parentElement).toBe(cog.parentElement);
		const send = screen.getByRole('button', { name: 'Send' });
		expect(send.parentElement).toBe(ta.parentElement!.parentElement);
		expect(ta.parentElement!.nextElementSibling).toBe(send);
	});

	it('opens the panel when an option is invalid', async () => {
		mount({ optionsInvalid: true });
		await Promise.resolve();
		const cog = screen.getByRole('button', { name: 'Options' });
		expect(cog.getAttribute('aria-expanded')).toBe('true');
	});

	it('has no cog when options are not offered', () => {
		mount({ showOptions: false });
		expect(screen.queryByRole('button', { name: 'Options' })).toBeNull();
	});

	it('Send runs the action unless disabled, and actionName names it', async () => {
		const { onaction } = mount({ actionName: 'Send message' });
		await fireEvent.click(screen.getByRole('button', { name: 'Send message' }));
		expect(onaction).toHaveBeenCalledOnce();
		cleanup();
		const m2 = mount({ actionDisabled: true });
		await fireEvent.click(screen.getByRole('button', { name: 'Send' }));
		expect(m2.onaction).not.toHaveBeenCalled();
	});
});

describe('Composer keyboard (IMM-2418)', () => {
	afterEach(() => vi.unstubAllGlobals());
	function keyed(canSend = true) {
		const send = vi.fn();
		mount({ onaction: send, onkeydown: (e: KeyboardEvent) => enterToSend(e, canSend, send) });
		return { send, ta: messageField('Follow-up') };
	}

	it('Enter sends and is prevented', async () => {
		vi.stubGlobal('matchMedia', () => ({ matches: false }));
		const { send, ta } = keyed();
		expect(await fireEvent.keyDown(ta, { key: 'Enter' })).toBe(false);
		expect(send).toHaveBeenCalledTimes(1);
	});

	it('Shift+Enter adds a newline: no send, and the editor (not the browser) inserts it', async () => {
		vi.stubGlobal('matchMedia', () => ({ matches: false }));
		const { send, ta } = keyed();
		await typeMarkdown(ta, 'one');
		editorOf(ta).commands.focus('end');
		// ProseMirror prevents the default of a key it handles, so the event reports false: the editor did the newline.
		expect(await fireEvent.keyDown(ta, { key: 'Enter', shiftKey: true })).toBe(false);
		expect(send).not.toHaveBeenCalled();
		expect(editorOf(ta).state.doc.textContent).toBe('one\n');
	});

	it('Enter does not send when enter-to-send is off (a coarse pointer)', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === '(pointer: coarse)' }));
		const { send, ta } = keyed();
		await typeMarkdown(ta, 'one');
		editorOf(ta).commands.focus('end');
		await fireEvent.keyDown(ta, { key: 'Enter' });
		expect(send).not.toHaveBeenCalled();
	});

	it('Enter during IME composition does not send', async () => {
		vi.stubGlobal('matchMedia', () => ({ matches: false }));
		const { send, ta } = keyed();
		await fireEvent.keyDown(ta, { key: 'Enter', isComposing: true });
		await fireEvent.keyDown(ta, { key: 'Enter', keyCode: 229 });
		expect(send).not.toHaveBeenCalled();
	});
});

describe('Composer attachments (IMM-2433)', () => {
	async function withTray(extra: Record<string, unknown> = {}, answer: (init: RequestInit) => Promise<Response> | Response = () => new Response('{}', { status: 201 })) {
		const { AttachmentTray } = await import('./attachmentTray.svelte');
		const fetched: string[] = [];
		const revoked: string[] = [];
		let n = 0;
		const tray = new AttachmentTray('p', {
			fetch: (async (url: string, init: RequestInit) => {
				fetched.push(`${init.method} ${url}`);
				return answer(init);
			}) as unknown as typeof globalThis.fetch,
			uuid: () => `u${++n}`,
			createObjectURL: (f) => `blob:${f.name}`,
			revokeObjectURL: (u) => revoked.push(u)
		});
		const r = mount({ tray, ...extra });
		return { tray, fetched, revoked, ...r };
	}
	const pick = async (files: File[]) => {
		const input = screen.getByTestId('attach-input') as HTMLInputElement;
		await fireEvent.change(input, { target: { files } });
	};

	it('has no paperclip without a tray', () => {
		mount();
		expect(screen.queryByRole('button', { name: 'Attach files' })).toBeNull();
		expect(screen.queryByTestId('attach-input')).toBeNull();
	});

	it('has a labelled paperclip in the field box that opens a multi-file picker', async () => {
		await withTray();
		const clip = screen.getByRole('button', { name: 'Attach files' });
		const ta = messageField('Follow-up');
		expect(clip.parentElement).toBe(ta.parentElement!.parentElement);
		const input = screen.getByTestId('attach-input') as HTMLInputElement;
		expect(input.type).toBe('file');
		expect(input.multiple).toBe(true);
		const click = vi.spyOn(input, 'click');
		await fireEvent.click(clip);
		expect(click).toHaveBeenCalledTimes(1);
	});

	it('disables the paperclip with the field', async () => {
		await withTray({ disabled: true });
		expect((screen.getByRole('button', { name: 'Attach files' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('uploads each picked file at once and shows a thumbnail: an image preview, else a name and size', async () => {
		const { fetched } = await withTray();
		await pick([new File(['png'], 'shot.png', { type: 'image/png' }), new File(['hello'], 'notes.txt', { type: 'text/plain' })]);
		expect(fetched).toEqual([
			'POST /api/v1/projects/p/files/content?path=chat_attachments%2Fu1%2Fshot.png&parents=true',
			'POST /api/v1/projects/p/files/content?path=chat_attachments%2Fu2%2Fnotes.txt&parents=true'
		]);
		const items = within(screen.getByRole('list', { name: 'Attachments' })).getAllByRole('listitem');
		expect(items).toHaveLength(2);
		expect(items[0].querySelector('img')?.getAttribute('src')).toBe('blob:shot.png');
		expect(items[1].querySelector('img')).toBeNull();
		expect(items[1].textContent).toContain('notes.txt');
	});

	it('marks a thumbnail busy while it uploads and announces the state', async () => {
		let release!: () => void;
		await withTray({}, () => new Promise((r) => (release = () => r(new Response('{}', { status: 201 })))));
		await pick([new File(['a'], 'a.txt')]);
		const li = screen.getByRole('listitem');
		expect(li.getAttribute('aria-busy')).toBe('true');
		expect(screen.getByTestId('attach-status').textContent).toBe('Uploading 1 of 1 file.');
		expect(screen.getByTestId('attach-hold').textContent).toBe('Waiting for 1 upload to finish.');
		release();
		await waitFor(() => expect(screen.getByRole('listitem').getAttribute('aria-busy')).toBe('false'));
		expect(screen.getByTestId('attach-status').textContent).toBe('1 file attached.');
		expect(screen.queryByTestId('attach-hold')).toBeNull();
	});

	it('shows a failed upload as an alert naming the file, with Retry and Remove', async () => {
		await withTray({}, () => new Response('{}', { status: 503 }));
		await pick([new File(['a'], 'a.txt')]);
		await waitFor(() => expect(screen.getByRole('alert').textContent).toBe('a.txt: File storage is not available right now. Please try again in a moment.'));
		expect(screen.getByRole('button', { name: 'Retry a.txt' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Remove a.txt' })).toBeTruthy();
		expect(screen.getByTestId('attach-status').textContent).toBe('1 file did not upload.');
		expect(screen.getByTestId('attach-hold').textContent).toBe('Retry or remove the file that did not upload.');
	});

	it('Remove takes the thumbnail out, revokes its preview and deletes the staged copy', async () => {
		const { fetched, revoked } = await withTray();
		await pick([new File(['png'], 'shot.png', { type: 'image/png' })]);
		await waitFor(() => expect(screen.getByRole('listitem').getAttribute('aria-busy')).toBe('false'));
		await fireEvent.click(screen.getByRole('button', { name: 'Remove shot.png' }));
		expect(screen.queryByRole('listitem')).toBeNull();
		expect(revoked).toEqual(['blob:shot.png']);
		await waitFor(() => expect(fetched).toContain('DELETE /api/v1/projects/p/files/entry?path=chat_attachments%2Fu1&recursive=true'));
	});

	it('says why a file was refused', async () => {
		await withTray();
		const big = new File(['x'], 'big.bin');
		Object.defineProperty(big, 'size', { value: 21 * 1024 * 1024 });
		await pick([big]);
		expect(screen.getByRole('alert').textContent).toBe('"big.bin" is 21 MiB, over the 20 MiB limit for one file.');
	});

	it('clears the picker after a pick so the same file can be chosen again', async () => {
		await withTray();
		const input = screen.getByTestId('attach-input') as HTMLInputElement;
		const sets: string[] = [];
		Object.defineProperty(input, 'value', { configurable: true, get: () => '', set: (v: string) => sets.push(v) });
		await pick([new File(['a'], 'a.txt')]);
		expect(sets).toEqual(['']);
	});

	it('the upload status is a polite live region', async () => {
		await withTray();
		const live = screen.getByTestId('attach-status');
		expect(live.getAttribute('role')).toBe('status');
		expect(live.getAttribute('aria-live')).toBe('polite');
	});

	it('locks the paperclip and ignores a pick while a send is in flight', async () => {
		const { tray, fetched } = await withTray({ attachLocked: true });
		expect((screen.getByRole('button', { name: 'Attach files' }) as HTMLButtonElement).disabled).toBe(true);
		await pick([new File(['a'], 'a.txt')]);
		expect(tray.items).toHaveLength(0);
		expect(fetched).toHaveLength(0);
	});
});

describe('Composer on a phone (IMM-2574)', () => {
	it('keeps Send named "Send" with its text in a span the phone hides, and an icon beside it', () => {
		mount();
		const send = screen.getByRole('button', { name: 'Send' });
		expect(send.classList.contains('iconic')).toBe(true);
		expect(send.querySelector('svg.send-icon')).toBeTruthy();
		expect(send.querySelector('span.send-text')?.textContent).toBe('Send');
	});

	it('keeps Sending iconic too, named Sending while the send is in flight', () => {
		mount({ actionLabel: 'Sending…' });
		const sending = screen.getByRole('button', { name: 'Sending…' });
		expect(sending.classList.contains('iconic')).toBe(true);
	});

	it('leaves a Start button as text: it is not made an icon', () => {
		mount({ actionLabel: 'Start' });
		const start = screen.getByRole('button', { name: 'Start' });
		expect(start.classList.contains('iconic')).toBe(false);
	});

	it('keeps the field named "Follow-up" when the visible label is hidden on a phone', () => {
		mount();
		expect(screen.getByRole('textbox', { name: 'Follow-up' })).toBeTruthy();
		expect(document.querySelector('label.lbl')?.textContent).toBe('Follow-up');
	});
});

describe('Composer input-support note (IMM-2718)', () => {
	function trayWith(types: string[]) {
		return {
			items: types.map((type, i) => ({ id: String(i), file: { type }, name: `f${i}`, size: 1, preview: null, path: '', status: 'done', error: null })),
			uploading: 0,
			failed: 0,
			notice: null,
			hold: null,
			add: vi.fn(),
			remove: vi.fn(),
			retry: vi.fn()
		};
	}

	it('notes an image on a model that cannot read images, and says it goes as a file', () => {
		mount({ tray: trayWith(['image/png']), inputSupport: { images: 'no', pdfs: 'unknown' } });
		expect(screen.getByTestId('attach-support-note').textContent).toBe(
			"This model can't read images. The file is sent as a file in the working directory instead."
		);
	});

	it('is silent for a yes, an unknown, a non-image file, and with no support given', () => {
		mount({ tray: trayWith(['image/png']), inputSupport: { images: 'yes', pdfs: 'yes' } });
		expect(screen.queryByTestId('attach-support-note')).toBeNull();
		cleanup();
		mount({ tray: trayWith(['image/png']), inputSupport: { images: 'unknown', pdfs: 'unknown' } });
		expect(screen.queryByTestId('attach-support-note')).toBeNull();
		cleanup();
		mount({ tray: trayWith(['text/plain']), inputSupport: { images: 'no', pdfs: 'no' } });
		expect(screen.queryByTestId('attach-support-note')).toBeNull();
		cleanup();
		mount({ tray: trayWith(['image/png']) });
		expect(screen.queryByTestId('attach-support-note')).toBeNull();
	});

	it('names PDFs separately from images', () => {
		mount({ tray: trayWith(['image/png', 'application/pdf']), inputSupport: { images: 'yes', pdfs: 'no' } });
		expect(screen.getByTestId('attach-support-note').textContent).toBe(
			"This model can't read PDFs. The file is sent as a file in the working directory instead."
		);
	});
});
