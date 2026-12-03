import { describe, expect, it, vi } from 'vitest';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import type { Organization, Project } from '$lib/api';
import { buildEntries, filterEntries, isMacPlatform, isPaletteShortcut, type PaletteInput } from './commandPalette';

const org = (id: string, slug: string, name: string): Organization => ({ id, slug, name, created_at: '', updated_at: '' }) as Organization;
const proj = (id: string, name: string, orgID: string, orgSlug: string): Project => ({ id, name, slug: name.toLowerCase(), organization_id: orgID, organization_slug: orgSlug }) as Project;
const acme = org('o-1', 'acme', 'Acme');
const bolt = org('o-2', 'bolt', 'Bolt');
const PAGES = [
	{ label: 'Sessions', href: '/' },
	{ label: 'Settings', href: '/settings' },
	{ label: 'Hidden', href: '/hidden', visible: false },
	{ label: 'Admin', href: '/admin', group: 'Admin' }
];

const input = (o: Partial<PaletteInput> = {}): PaletteInput => ({
	sessions: [
		row({ id: 's-old', title: 'Old chat', updated_at: '2026-11-20T10:01:00Z' }),
		row({ id: 's-new', title: 'Newest chat', state: 'waiting', updated_at: '2026-11-20T10:09:00Z' }),
		row({ id: 's-bolt', title: 'Bolt work', organization: { id: 'o-2', slug: 'bolt', name: 'Bolt' }, project: { id: 'p-9', slug: 'ops', name: 'Ops' }, status: 'idle', state: 'idle', updated_at: '2026-11-20T10:05:00Z' })
	],
	projects: [proj('p-2', 'Zeta', 'o-1', 'acme'), proj('p-1', 'Alpha', 'o-2', 'bolt')],
	organizations: [bolt, acme],
	pages: PAGES,
	userID: 'u-1',
	ownerName: (s) => s,
	...o
});
const keys = (es: { key: string }[]) => es.map((e) => e.key);

describe('buildEntries order (IMM-2800)', () => {
	it('lists sessions of every organization newest first, then projects, organizations and the visible pages', () => {
		const es = buildEntries(input());
		expect(keys(es)).toEqual([
			'session:s-new', 'session:s-bolt', 'session:s-old',
			'project:p-1', 'project:p-2',
			'org:o-1', 'org:o-2',
			'page:/', 'page:/settings', 'page:/admin'
		]);
	});

	it('puts the most recent session first and marks it recent', () => {
		const es = buildEntries(input());
		expect(es[0]).toMatchObject({ key: 'session:s-new', recent: true });
		expect(es.filter((e) => e.recent)).toHaveLength(1);
	});

	it('has no most-recent session without sessions', () => {
		const es = buildEntries(input({ sessions: [] }));
		expect(es.some((e) => e.recent)).toBe(false);
		expect(es[0].kind).toBe('project');
	});

	it('names the project and, with several organizations, the organization of a session; its state and href', () => {
		const e = buildEntries(input()).find((x) => x.key === 'session:s-bolt')!;
		expect(e).toMatchObject({ label: 'Bolt work', detail: 'Ops · Bolt', href: '/?session=s-bolt', organizationID: 'o-2', state: 'idle' });
		expect(buildEntries(input()).find((x) => x.key === 'session:s-new')!.state).toBe('needs-input');
	});

	it('leaves the organization out of the detail with a single organization', () => {
		const e = buildEntries(input({ organizations: [acme] })).find((x) => x.key === 'session:s-bolt')!;
		expect(e.detail).toBe('Ops');
	});

	it('takes the pages from the menu entries, dropping the hidden ones', () => {
		const pages = buildEntries(input()).filter((e) => e.kind === 'page');
		expect(pages.map((p) => p.label)).toEqual(['Sessions', 'Settings', 'Admin']);
		expect(pages[2].detail).toBe('Admin');
	});

	it('links a project with its organization and an organization to its page', () => {
		const es = buildEntries(input());
		expect(es.find((e) => e.key === 'project:p-1')).toMatchObject({ href: '/projects/alpha?org=bolt', organizationID: 'o-2', detail: 'Bolt' });
		expect(es.find((e) => e.key === 'org:o-1')).toMatchObject({ href: '/orgs/acme', organizationID: 'o-1' });
		expect(es.find((e) => e.key === 'page:/')!.organizationID).toBeUndefined();
	});
});

describe('filterEntries', () => {
	const all = buildEntries(input());

	it('returns everything for an empty or blank query, keeping the most-recent mark', () => {
		expect(filterEntries(all, '')).toHaveLength(all.length);
		expect(filterEntries(all, '   ')[0].recent).toBe(true);
	});

	it('matches case-insensitively on the name', () => {
		expect(keys(filterEntries(all, 'ALPHA'))).toEqual(['project:p-1']);
	});

	it('requires every word, in any order, across name and context', () => {
		expect(keys(filterEntries(all, 'ops bolt'))).toEqual(['session:s-bolt']);
		expect(keys(filterEntries(all, 'bolt ops'))).toEqual(['session:s-bolt']);
		expect(filterEntries(all, 'ops nothing')).toEqual([]);
	});

	it('matches a session by its state text and a row by its kind', () => {
		expect(keys(filterEntries(all, 'needs input'))).toEqual(['session:s-new']);
		expect(keys(filterEntries(all, 'organization')).sort()).toEqual(['org:o-1', 'org:o-2']);
	});

	it('puts rows whose own name matches ahead of rows only their context matches', () => {
		// "bolt" names the organization row and the Bolt-detail rows; the name matches come first.
		const ks = keys(filterEntries(all, 'bolt'));
		expect(ks.slice(0, 2)).toEqual(['session:s-bolt', 'org:o-2']);
		expect(ks.slice(2)).toEqual(['project:p-1']);
	});

	it('keeps the group order among rows of the same standing', () => {
		// Every row's name has an "e" in it or not; among own-name matches, sessions come before projects before organizations.
		const ks = filterEntries(all, 'a').map((e) => e.kind);
		const order = ['session', 'project', 'org', 'page'];
		const own = filterEntries(all, 'a').filter((e) => e.label.toLowerCase().includes('a'));
		expect(own.map((e) => order.indexOf(e.kind))).toEqual(own.map((e) => order.indexOf(e.kind)).sort((x, y) => x - y));
		expect(ks.length).toBeGreaterThan(3);
	});

	it('drops the most-recent mark once something is typed', () => {
		expect(filterEntries(all, 'newest')[0].recent).toBeFalsy();
	});
});

describe('isPaletteShortcut', () => {
	const k = (o: object) => ({ key: 'k', metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, repeat: false, ...o });
	it('is Ctrl-K, either case of the letter, off a Mac', () => {
		expect(isPaletteShortcut(k({ ctrlKey: true }), false)).toBe(true);
		expect(isPaletteShortcut(k({ ctrlKey: true, key: 'K' }), false)).toBe(true);
	});
	it('is Cmd-K only, on a Mac: Ctrl-K is kill-line there', () => {
		expect(isPaletteShortcut(k({ metaKey: true }), true)).toBe(true);
		expect(isPaletteShortcut(k({ ctrlKey: true }), true)).toBe(false);
		expect(isPaletteShortcut(k({ ctrlKey: true, metaKey: true }), true)).toBe(false);
	});
	it('is not Meta-K off a Mac', () => {
		expect(isPaletteShortcut(k({ metaKey: true }), false)).toBe(false);
		expect(isPaletteShortcut(k({ ctrlKey: true, metaKey: true }), false)).toBe(false);
	});
	it('is not a bare k, another key, or a chord with Shift or Alt', () => {
		expect(isPaletteShortcut(k({}), false)).toBe(false);
		expect(isPaletteShortcut(k({ ctrlKey: true, key: 'j' }), false)).toBe(false);
		expect(isPaletteShortcut(k({ ctrlKey: true, shiftKey: true }), false)).toBe(false);
		expect(isPaletteShortcut(k({ metaKey: true, altKey: true }), true)).toBe(false);
	});
	it('ignores a held key', () => {
		expect(isPaletteShortcut(k({ ctrlKey: true, repeat: true }), false)).toBe(false);
		expect(isPaletteShortcut(k({ metaKey: true, repeat: true }), true)).toBe(false);
	});
	it('reads the platform from navigator', () => {
		const spy = vi.spyOn(navigator, 'platform', 'get');
		spy.mockReturnValue('MacIntel');
		expect(isMacPlatform()).toBe(true);
		for (const p of ['iPhone', 'iPad']) {
			spy.mockReturnValue(p);
			expect(isMacPlatform(), p).toBe(true);
		}
		spy.mockReturnValue('Linux x86_64');
		expect(isMacPlatform()).toBe(false);
		spy.mockRestore();
	});
});
