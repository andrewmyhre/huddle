import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import SessionStream from './SessionStream.svelte';
import source from './ProjectAttachment.svelte?raw';
import { sessionStream } from '$lib/agentEvent';
import { listProjectFiles, type SessionMessage } from '$lib/api';
import { attachmentFiles } from '$lib/attachmentFiles.svelte';

// Attachments in the thread (IMM-2848): an image inline, any other file as a chip with an icon, name and size.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
const list = vi.mocked(listProjectFiles);

const at = '2026-11-19T00:00:00Z';
const message = (attachments: unknown[]): SessionMessage =>
	({ n: 1, message: 'see these', prompt_id: 'p', turn_id: 't', sent_at: at, completed_at: at, success: true, created_by: 'u', queued: false, consumed_at: null, fresh: false, attachments }) as unknown as SessionMessage;
const proj = (name: string, media_type: string, size_bytes: number) => ({ project_path: `chat_attachments/u1/${name}`, name, media_type, sniffed_media_type: media_type, size_bytes });

const show = (attachments: unknown[], projectFiles = { projectID: 'p-1', slug: 'research' }) =>
	render(SessionStream, { entries: sessionStream([message(attachments)], [], false), projectFiles });

beforeEach(() => {
	list.mockReset();
	attachmentFiles.refresh();
	list.mockImplementation(async (_c, _p, folder = '') => ({
		path: folder,
		truncated: false,
		entries: [
			{ name: 'shot.png', kind: 'file', size: 68, mod_time: at },
			{ name: 'spec.pdf', kind: 'file', size: 2_500_000, mod_time: at },
			{ name: 'notes.txt', kind: 'file', size: 12, mod_time: at },
			{ name: 'src.zip', kind: 'file', size: 9, mod_time: at },
			{ name: 'blob.bin', kind: 'file', size: 9, mod_time: at }
		]
	}));
});
afterEach(cleanup);

const URL_OF = (name: string) => `/api/v1/projects/p-1/files/content?path=${encodeURIComponent(`chat_attachments/u1/${name}`)}`;
const THUMB_OF = (name: string) => `/api/v1/projects/p-1/files/thumb?path=${encodeURIComponent(`chat_attachments/u1/${name}`)}`;
/** The browser failing every URL the <img> tries, thumbnail first and then the original, until it gives up. */
async function failImage(container: HTMLElement) {
	for (let i = 0; i < 3; i++) {
		const img = container.querySelector('img');
		if (img) await fireEvent.error(img);
	}
}

describe('an image attachment', () => {
	it('is an <img> on the thumbnail route, fitted to the width, and the link goes to the original', async () => {
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		const img = container.querySelector('img') as HTMLImageElement;
		expect(img.getAttribute('src')).toBe(THUMB_OF('shot.png'));
		expect(img.getAttribute('alt')).toBe('shot.png');
		const link = screen.getByRole('link', { name: 'Open shot.png full size' });
		expect(link.getAttribute('href')).toBe(URL_OF('shot.png'));
		expect(link.getAttribute('target')).toBe('_blank');
		expect(link.contains(img)).toBe(true);
		expect(screen.queryByTestId('attachment-chip')).toBeNull();
		// the name and size sit under it
		expect(container.querySelector('.cap')?.textContent).toContain('68 B');
	});

	it('falls back to the chip when the image will not load', async () => {
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		await failImage(container);
		expect(container.querySelector('img')).toBeNull();
		expect(screen.getByTestId('attachment-chip').textContent).toContain('shot.png');
	});

	it('draws the <img> again when the broken file is moved to a readable path (IMM-2850)', async () => {
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		await failImage(container);
		expect(container.querySelector('img')).toBeNull();
		list.mockImplementation(async (_c, _p, folder = '') => ({
			path: folder,
			truncated: false,
			entries: folder === 'docs' ? [{ name: 'shot.png', kind: 'file', size: 68, mod_time: at }] : []
		}));
		attachmentFiles.moved('p-1', 'chat_attachments/u1/shot.png', 'docs/shot.png');
		await waitFor(() => expect(container.querySelector('img')).toBeTruthy());
		expect(container.querySelector('img')?.getAttribute('src')).toBe('/api/v1/projects/p-1/files/thumb?path=docs%2Fshot.png');
	});

	it('draws the <img> again when the broken file goes and comes back at the same path (IMM-2850)', async () => {
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		const present = list.getMockImplementation()!;
		await failImage(container);
		list.mockImplementation(async () => ({ path: '', truncated: false, entries: [] }));
		attachmentFiles.refresh();
		await screen.findByText('Moved or deleted');
		list.mockImplementation(present);
		attachmentFiles.refresh();
		await waitFor(() => expect(container.querySelector('img')).toBeTruthy());
	});

	it('stays a chip while the same URL keeps failing (a re-check does not retry it)', async () => {
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		await failImage(container);
		attachmentFiles.refresh();
		await waitFor(() => expect(list.mock.calls.length).toBeGreaterThan(1));
		expect(container.querySelector('img')).toBeNull();
	});

	it('is a chip, not an <img>, once its file is gone', async () => {
		list.mockImplementation(async () => ({ path: '', truncated: false, entries: [] }));
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		await waitFor(() => expect(container.querySelector('img')).toBeNull());
		expect(screen.getByText('Moved or deleted')).toBeTruthy();
	});

	it('is decided by the extension when the message holds no type', () => {
		const { container } = show([{ project_path: 'a/p.JPG', name: 'p.JPG', size_bytes: 3 }]);
		expect(container.querySelector('img')).toBeTruthy();
	});

	it('is never an <img> for an SVG (it runs script), only a chip', () => {
		const { container } = show([proj('logo.svg', 'image/svg+xml', 30)]);
		expect(container.querySelector('img')).toBeNull();
		expect(screen.getByTestId('attachment-chip').getAttribute('data-kind')).toBe('text');
	});
});

describe('the image box (IMM-2851)', () => {
	it('is one box, marked and styled with a fixed size, so the image loading cannot move the thread', () => {
		const { container } = show([proj('shot.png', 'image/png', 68)]);
		expect(container.querySelector('a.pic')).toBeTruthy();
		const css = source.slice(source.indexOf('<style>'));
		const block = (sel: string) => css.slice(css.lastIndexOf(sel + ' {')).split('}')[0];
		const box = css.split('\n\t.pic {')[2].split('}')[0];
		expect(box).toMatch(/\n\t\twidth: 100%;/);
		expect(css).toMatch(/\.att\.shot \{[^}]*grid-template-columns: minmax\(0, 20rem\);/);
		expect(box).toMatch(/\n\t\theight: min\(15rem, 45vh\);/);
		const img = block('.pic img');
		expect(img).toMatch(/width: 100%;/);
		expect(img).toMatch(/height: 100%;/);
		expect(img).toMatch(/object-fit: contain;/);
		expect(img).not.toMatch(/max-height|height: auto/);
	});
});

describe('another file', () => {
	it.each([
		['spec.pdf', 'application/pdf', 2_500_000, 'pdf', '2.4 MB'],
		['notes.txt', 'text/plain', 12, 'text', '12 B'],
		['src.zip', 'application/zip', 9, 'archive', '9 B'],
		['blob.bin', 'application/octet-stream', 9, 'other', '9 B']
	])('%s is a chip with the %s icon, its name and size, linking to the file', async (name, type, size, kind, sizeText) => {
		const { container } = show([proj(name, type, size)]);
		const chip = await screen.findByRole('link', { name: new RegExp(`^Open ${name.replace('.', '\\.')}`) });
		expect(chip.getAttribute('data-testid')).toBe('attachment-chip');
		expect(chip.getAttribute('data-kind')).toBe(kind);
		expect(chip.querySelector('svg.ficon')?.getAttribute('data-kind')).toBe(kind);
		expect(chip.textContent).toContain(name);
		expect(chip.textContent).toContain(sizeText);
		expect(chip.getAttribute('href')).toBe(URL_OF(name));
		expect(container.querySelector('img')).toBeNull();
		// the menu is still there
		expect(await screen.findByRole('button', { name: `Actions for ${name}` })).toBeTruthy();
	});

	it('shows an attachment fetched by URL as a plain chip with no link and no menu', () => {
		show([{ url: 'https://x.example/files/report.pdf', name: 'report.pdf', media_type: 'application/pdf', size_bytes: 1024 }]);
		const chip = screen.getByTestId('attachment-chip');
		expect(chip.tagName).toBe('SPAN');
		expect(chip.textContent).toContain('report.pdf');
		expect(chip.textContent).toContain('1.0 KB');
		expect(screen.queryByRole('button', { name: /Actions for/ })).toBeNull();
		expect(list).not.toHaveBeenCalled();
	});

	it('names an attachment with no name by its path or URL', () => {
		show([{ url: 'https://x.example/a/b.csv', media_type: 'text/csv', size_bytes: 1 }, { size_bytes: 1 }]);
		const chips = screen.getAllByTestId('attachment-chip').map((c) => c.textContent);
		expect(chips[0]).toContain('b.csv');
		expect(chips[1]).toContain('attachment');
	});
});

describe('a thread with several', () => {
	it('lists each in order, an image and a PDF', async () => {
		show([proj('shot.png', 'image/png', 68), proj('spec.pdf', 'application/pdf', 2_500_000)]);
		const ul = screen.getByRole('list', { name: 'Attached files' });
		expect(within(ul).getAllByRole('listitem')).toHaveLength(2);
		expect(within(ul).getAllByRole('listitem').map((li) => li.getAttribute('data-kind'))).toEqual(['image', 'pdf']);
	});

	it('draws nothing for a message without attachments', () => {
		show([]);
		expect(screen.queryByRole('list', { name: 'Attached files' })).toBeNull();
	});
});
