import ProjectFiles from './ProjectFiles.svelte';
import { readFileSync } from 'node:fs';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { listProjectFiles, type ProjectFileEntry } from '$lib/api';

const slug = 'research';

// The compact, responsive file browser (IMM-2564): glyph buttons, names that never wrap, the two-line layout.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listProjectFiles: vi.fn() };
});
const listMock = vi.mocked(listProjectFiles);
const fetchMock = vi.fn<typeof fetch>();
vi.stubGlobal('fetch', fetchMock);

const entry = (name: string, kind: ProjectFileEntry['kind'], size = 1): ProjectFileEntry => ({ name, kind, size, mod_time: '2026-11-19T10:00:00Z' });
const res = (status: number, body: unknown = null) => new Response(body === null ? null : JSON.stringify(body), { status });
const css = readFileSync('src/lib/components/ProjectFiles.svelte', 'utf8').split('<style>')[1];
const rule = (selector: string, within: string = css) => {
	const m = within.match(new RegExp(`${selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}\\s*\\{([^}]*)\\}`));
	return m ? m[1] : '';
};
const container = (maxWidth: number) => css.split(`@container files (max-width: ${maxWidth}px) {`)[1]?.split(/\n\t@container|\n\}/)[0] ?? '';

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue({ path: '', truncated: false, entries: [entry('a-very-long-file-name.txt', 'file', 2048), entry('docs', 'dir')] });
});
afterEach(cleanup);

async function ready() {
	render(ProjectFiles, { props: { projectID: 'p-1', slug, path: '' } });
	return screen.findByRole('list', { name: 'Files' });
}

describe('glyph buttons', () => {
	it('every row action is a glyph with an accessible name and a tooltip, and no visible word', async () => {
		const list = await ready();
		const [folder, file] = within(list).getAllByRole('listitem');
		for (const [li, name, labels] of [
			[file, 'a-very-long-file-name.txt', [`Download ${'a-very-long-file-name.txt'}`, 'Rename or move a-very-long-file-name.txt', 'Delete a-very-long-file-name.txt']],
			[folder, 'docs', ['Download docs as zip', 'Rename or move docs', 'Delete docs']]
		] as const) {
			for (const label of labels) {
				const el = within(li).getByRole(label.startsWith('Download a') ? 'link' : 'button', { name: label });
				expect(el.getAttribute('aria-label'), `${name}: ${label}`).toBe(label);
				expect(el.getAttribute('title'), `${name}: ${label}`).toBe(label);
				expect(el.querySelector('svg[aria-hidden="true"]')).not.toBeNull();
				expect((el.textContent ?? '').trim()).toBe('');
			}
		}
	});

	it('a folder has a Download button that asks the zip preflight for the folder, then offers the zip route', async () => {
		fetchMock.mockResolvedValue(res(200, { files: 3, dirs: 0, bytes: 10, skipped: 0, exceeded: false, max_bytes: 100, max_entries: 100 }));
		const list = await ready();
		await fireEvent.click(within(within(list).getAllByRole('listitem')[0]).getByRole('button', { name: 'Download docs as zip' }));
		const dlg = await screen.findByRole('dialog');
		expect(String(fetchMock.mock.calls[0][0])).toBe('/api/v1/projects/p-1/files/zip/preflight?path=docs');
		const zip = await within(dlg).findByRole('link', { name: 'Download zip' });
		expect(zip.getAttribute('href')).toBe('/api/v1/projects/p-1/files/zip?path=docs');
	});

	it('a folder that is over the limit says so and offers no download', async () => {
		fetchMock.mockResolvedValue(res(200, { files: 9, dirs: 0, bytes: 10, skipped: 0, exceeded: true, max_bytes: 100, max_entries: 100 }));
		const list = await ready();
		await fireEvent.click(within(within(list).getAllByRole('listitem')[0]).getByRole('button', { name: 'Download docs as zip' }));
		const dlg = await screen.findByRole('dialog');
		expect((await within(dlg).findByRole('alert')).textContent).toContain('too big for one zip');
		expect(within(dlg).queryByRole('link', { name: 'Download zip' })).toBeNull();
	});

	it('a busy broker says so, not a broken download', async () => {
		fetchMock.mockResolvedValue(res(503, { title: 'busy' }));
		const list = await ready();
		await fireEvent.click(within(within(list).getAllByRole('listitem')[0]).getByRole('button', { name: 'Download docs as zip' }));
		const dlg = await screen.findByRole('dialog');
		expect((await within(dlg).findByRole('alert')).textContent).toContain('busy');
		expect(within(dlg).queryByRole('link', { name: 'Download zip' })).toBeNull();
	});

	it('the toolbar button still zips the whole folder, not the clicked event', async () => {
		fetchMock.mockResolvedValue(res(200, { files: 1, dirs: 0, bytes: 1, skipped: 0, exceeded: false, max_bytes: 5, max_entries: 5 }));
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Download all as zip' }));
		await screen.findByRole('dialog');
		expect(String(fetchMock.mock.calls[0][0])).toContain('path=.');
	});
});

describe('names, tiers and the two-line layout (CSS text)', () => {
	it('a name never wraps: nowrap, with an ellipsis as the last resort, and no break-anywhere', () => {
		const label = rule('.label');
		expect(label).toMatch(/white-space:\s*nowrap/);
		expect(label).toMatch(/text-overflow:\s*ellipsis/);
		expect(rule('.name')).not.toMatch(/overflow-wrap|word-break/);
	});

	it('size and date give way before names: the date goes at 720px, the size at 600px', () => {
		expect(rule('.meta time', container(720))).toMatch(/display:\s*none/);
		expect(rule('.meta', container(600))).toMatch(/display:\s*none/);
	});

	it('at 520px and below each row is two lines: the name alone on the first, size, date and buttons under it, nothing hidden', () => {
		const c = container(520);
		expect(rule('.entries li', c)).toMatch(/grid-template-columns:\s*44px minmax\(0, 1fr\) auto/);
		expect(rule('.name', c)).toMatch(/grid-row:\s*1/);
		expect(rule('.name', c)).toMatch(/grid-column:\s*2 \/ -1/);
		expect(rule('.actions', c)).toMatch(/grid-row:\s*2/);
		expect(rule('.meta time', c)).toMatch(/display:\s*inline/);
		expect(rule('.meta time', c)).toMatch(/grid-row:\s*2/);
	});

	it('the font is smaller at that width, and the rows answer to the pane (a container), not the window', () => {
		expect(rule('.entries', container(520))).toMatch(/font-size:\s*0\.875rem/);
		expect(rule('.files')).toMatch(/container:\s*files \/ inline-size/);
		expect(css).not.toMatch(/@media \(max-width: 640px\)/);
	});
});
