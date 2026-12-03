import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import source from './ProjectAttachment.svelte?raw';
import { sessionStream } from '$lib/agentEvent';
import { listProjectFiles, type SessionMessage } from '$lib/api';
import { attachmentFiles } from '$lib/attachmentFiles.svelte';

// Thumbnails and recorded sizes for the log's images (IMM-2852).

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
const list = vi.mocked(listProjectFiles);

const at = '2026-11-19T00:00:00Z';
const message = (attachments: unknown[]): SessionMessage =>
	({ n: 1, message: 'see these', prompt_id: 'p', turn_id: 't', sent_at: at, completed_at: at, success: true, created_by: 'u', queued: false, consumed_at: null, fresh: false, attachments }) as unknown as SessionMessage;
const img = (name: string, media_type: string, extra: Record<string, unknown> = {}) => ({
	project_path: `chat_attachments/u1/${name}`,
	name,
	media_type,
	sniffed_media_type: media_type,
	size_bytes: 4_000_000,
	...extra
});
const show = (attachments: unknown[]) => render(SessionStream, { entries: sessionStream([message(attachments)], [], false), projectFiles: { projectID: 'p-1', slug: 'research' } });
const q = (name: string) => encodeURIComponent(`chat_attachments/u1/${name}`);
const CONTENT = (name: string) => `/api/v1/projects/p-1/files/content?path=${q(name)}`;
const THUMB = (name: string) => `/api/v1/projects/p-1/files/thumb?path=${q(name)}`;
const pic = (c: HTMLElement) => c.querySelector('a.pic') as HTMLAnchorElement;

beforeEach(() => {
	list.mockReset();
	attachmentFiles.refresh();
	list.mockImplementation(async (_c, _p, folder = '') => ({
		path: folder,
		truncated: false,
		entries: ['a.jpg', 'shot.png', 'pic.avif', 'logo.svg', 'anim.gif', 'old.png'].map((name) => ({ name, kind: 'file', size: 9, mod_time: at }))
	}));
});
afterEach(cleanup);

describe('the thumbnail', () => {
	it.each([
		['a.jpg', 'image/jpeg'],
		['shot.png', 'image/png'],
		['anim.gif', 'image/gif']
	])('%s is drawn from the thumbnail route, and the link is the original', (name, type) => {
		const { container } = show([img(name, type)]);
		expect(container.querySelector('img')?.getAttribute('src')).toBe(THUMB(name));
		expect(pic(container).getAttribute('href')).toBe(CONTENT(name));
	});

	it('is not asked for an AVIF (the server cannot decode it): the original is drawn', () => {
		const { container } = show([img('pic.avif', 'image/avif')]);
		expect(container.querySelector('img')?.getAttribute('src')).toBe(CONTENT('pic.avif'));
	});

	it('is decided by the extension when the message holds no type', () => {
		const { container } = show([{ project_path: 'a/p.JPG', name: 'p.JPG', size_bytes: 3 }]);
		expect(container.querySelector('img')?.getAttribute('src')).toContain('/files/thumb?path=');
	});

	it('falls back to the original when the thumbnail fails, then to the chip when that fails too', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		await fireEvent.error(container.querySelector('img') as HTMLImageElement);
		expect(container.querySelector('img')?.getAttribute('src')).toBe(CONTENT('a.jpg'));
		expect(screen.queryByTestId('attachment-chip')).toBeNull();
		await fireEvent.error(container.querySelector('img') as HTMLImageElement);
		expect(container.querySelector('img')).toBeNull();
		expect(screen.getByTestId('attachment-chip').textContent).toContain('a.jpg');
	});

	it('is never asked for an SVG, which is a chip', () => {
		const { container } = show([img('logo.svg', 'image/svg+xml')]);
		expect(container.querySelector('img')).toBeNull();
		expect(container.innerHTML).not.toContain('files/thumb');
	});
});

describe('the box from the recorded size', () => {
	const style = (c: HTMLElement) => pic(c).getAttribute('style');

	it('has the picture\'s shape when the message recorded its width and height', () => {
		const { container } = show([img('shot.png', 'image/png', { width: 1080, height: 1920 })]);
		expect(pic(container).classList.contains('sized')).toBe(true);
		expect(style(container)).toBe('--w: 1080; --h: 1920;');
	});

	it('falls back to the fixed box when the size is absent (an old message)', () => {
		const { container } = show([img('shot.png', 'image/png')]);
		expect(pic(container).classList.contains('sized')).toBe(false);
		expect(pic(container).getAttribute('style')).toBeNull();
	});

	it.each([
		['only a width', { width: 100 }],
		['only a height', { height: 100 }],
		['zero', { width: 0, height: 0 }],
		['a negative side', { width: -4, height: 10 }],
		['a fraction', { width: 10.5, height: 10 }],
		['a string', { width: '10', height: '10' }],
		['null', { width: null, height: null }],
		['an absurd side', { width: 10_000_000, height: 10 }]
	])('falls back to the fixed box for %s (nothing is put in a style)', (_n, extra) => {
		const { container } = show([img('shot.png', 'image/png', extra)]);
		expect(pic(container).classList.contains('sized')).toBe(false);
		expect(pic(container).getAttribute('style')).toBeNull();
	});

	it('is styled from the numbers alone: as wide as the column but no wider than 24rem or 70vh of height, its height from aspect-ratio', () => {
		const css = source.slice(source.indexOf('<style>'));
		const block = css.slice(css.indexOf('.pic.sized {')).split('}')[0];
		expect(block).toMatch(/width: min\(100%, calc\(min\(24rem, 70vh\) \* var\(--w\) \/ var\(--h\)\)\);/);
		expect(block).toMatch(/height: auto;/);
		expect(block).toMatch(/aspect-ratio: var\(--w\) \/ var\(--h\);/);
		// the fixed box is still what an unsized one gets
		expect(css).toMatch(/\n\t\theight: min\(15rem, 45vh\);/);
	});
});

describe('the overlay', () => {
	it('opens the original in a dialog on a plain tap, instead of leaving for a new tab', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		expect(screen.queryByRole('dialog')).toBeNull();
		const notPrevented = await fireEvent.click(pic(container));
		expect(notPrevented).toBe(false); // preventDefault: no navigation
		const dialog = screen.getByRole('dialog', { name: 'a.jpg' });
		expect(dialog.querySelector('img')?.getAttribute('src')).toBe(CONTENT('a.jpg'));
		expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close' }));
	});

	it('is dismissed by Close, by Escape and by a tap on the scrim, and focus returns to the image link', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		for (const dismiss of [
			() => fireEvent.click(screen.getByRole('button', { name: 'Close' })),
			() => fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' }),
			() => fireEvent.click(screen.getByTestId('lightbox-scrim'))
		]) {
			pic(container).focus();
			await fireEvent.click(pic(container));
			expect(screen.getByRole('dialog')).toBeTruthy();
			await dismiss();
			await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
			expect(document.activeElement).toBe(pic(container));
		}
	});

	it('makes the page behind inert while it is open, and not after', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		await fireEvent.click(pic(container));
		expect(document.querySelectorAll('[inert]').length).toBeGreaterThan(0);
		expect(document.body.style.overflow).toBe('hidden');
		await fireEvent.click(screen.getByRole('button', { name: 'Close' }));
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
		expect(document.querySelectorAll('[inert]').length).toBe(0);
		expect(document.body.style.overflow).not.toBe('hidden');
	});

	it.each([
		['ctrl', { ctrlKey: true }],
		['meta', { metaKey: true }],
		['shift', { shiftKey: true }],
		['middle button', { button: 1 }]
	])('leaves a %s click to the browser (the link opens a new tab)', async (_n, init) => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		const notPrevented = await fireEvent.click(pic(container), init);
		expect(notPrevented).toBe(true);
		expect(screen.queryByRole('dialog')).toBeNull();
	});

	it('shows the original even when the thumbnail is what the thread drew', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		expect(container.querySelector('a.pic img')?.getAttribute('src')).toBe(THUMB('a.jpg'));
		await fireEvent.click(pic(container));
		expect(screen.getByRole('dialog').querySelector('img')?.getAttribute('src')).toBe(CONTENT('a.jpg'));
	});

	it('goes when the file is deleted while it is open (nothing is left to show)', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		await fireEvent.click(pic(container));
		expect(screen.getByRole('dialog')).toBeTruthy();
		list.mockImplementation(async () => ({ path: '', truncated: false, entries: [] }));
		attachmentFiles.refresh();
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
		await screen.findByText('Moved or deleted');
	});

	it('says so, and keeps its Close, when the original will not load', async () => {
		const { container } = show([img('a.jpg', 'image/jpeg')]);
		await fireEvent.click(pic(container));
		await fireEvent.error(screen.getByRole('dialog').querySelector('img') as HTMLImageElement);
		expect(screen.getByRole('alert').textContent).toContain('could not be loaded');
		expect(screen.getByRole('dialog').querySelector('img')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Close' }));
		await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
	});
});
