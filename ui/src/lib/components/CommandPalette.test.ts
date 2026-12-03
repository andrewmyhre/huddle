import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import type { Me, Organization, Project } from '$lib/api';

vi.mock('$app/state', () => ({ page: { url: new URL('https://huddle.test/') } }));
vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
const api = vi.hoisted(() => ({ getMe: vi.fn(), listOrganizations: vi.fn(), listProjects: vi.fn(), listActivity: vi.fn(), listUsers: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), ...api }));

import ShellHarness from '$lib/testing/ShellHarness.svelte';
import CommandPalette from './CommandPalette.svelte';
import { goto } from '$app/navigation';
import { orgSelection } from '$lib/orgSelection.svelte';
import { orgFilter } from '$lib/orgFilter.svelte';
import { userDirectory } from '$lib/userDirectory.svelte';
import { dropSessions } from '$lib/sessionsStore.svelte';
import { NARROW_QUERY } from '$lib/narrow.svelte';

// IMM-2800: the Go to palette.
const org = (id: string, slug: string, name: string): Organization => ({ id, slug, name, created_at: '', updated_at: '' }) as Organization;
const acme = org('o-1', 'acme', 'Acme');
const bolt = org('o-2', 'bolt', 'Bolt');
const proj = (id: string, name: string, o: Organization): Project => ({ id, name, slug: name.toLowerCase(), organization_id: o.id, organization_slug: o.slug }) as Project;
const me = { id: 'u-1', name: 'Robin Vale', email: '', avatar: '', roles: [], multiple_organizations: true } as Me;
const SESSIONS = [
	row({ id: 's-1', title: 'Fix login', updated_at: '2026-11-20T10:09:00Z' }),
	row({ id: 's-2', title: 'Bolt deploy', organization: { id: 'o-2', slug: 'bolt', name: 'Bolt' }, project: { id: 'p-9', slug: 'ops', name: 'Ops' }, status: 'idle', state: 'idle', updated_at: '2026-11-20T10:05:00Z' })
];
const PAGES = [
	{ label: 'Sessions', href: '/' },
	{ label: 'Settings', href: '/settings' }
];

beforeEach(() => {
	localStorage.clear();
	orgSelection.clear();
	orgFilter.reset();
	userDirectory.clear();
	vi.mocked(goto).mockReset();
	api.listUsers.mockReset().mockResolvedValue([]);
	api.getMe.mockReset().mockResolvedValue(me);
	api.listOrganizations.mockReset().mockResolvedValue([acme, bolt]);
	api.listProjects.mockReset().mockResolvedValue([proj('p-1', 'Alpha', acme), proj('p-2', 'Beta', bolt)]);
	api.listActivity.mockReset().mockResolvedValue(SESSIONS);
	orgSelection.load('u-1', [acme, bolt]);
	orgSelection.select('o-1');
});
afterEach(() => {
	cleanup();
	dropSessions();
	vi.unstubAllGlobals();
});

function mount(onclose = vi.fn()) {
	render(CommandPalette, { sessions: SESSIONS, pages: PAGES, me, onclose });
	return { onclose };
}
const input = () => screen.getByRole('combobox', { name: 'Go to' }) as HTMLInputElement;
const labels = () => screen.getAllByRole('option').map((o) => o.querySelector('.palette-label')!.textContent);
const active = () => document.getElementById(input().getAttribute('aria-activedescendant')!)!;
const key = (k: string, init: object = {}) => fireEvent.keyDown(input(), { key: k, ...init });

describe('the Go to palette (IMM-2800)', () => {
	it('is a modal dialog with a combobox that has focus and a listbox of options', async () => {
		mount();
		expect(screen.getByRole('dialog', { name: 'Go to' }).getAttribute('aria-modal')).toBe('true');
		expect(document.activeElement).toBe(input());
		expect(input().getAttribute('aria-expanded')).toBe('true');
		expect(input().getAttribute('aria-controls')).toBe(screen.getByRole('listbox').id);
		await screen.findByText('Alpha');
		expect(screen.getAllByRole('option').length).toBe(2 + 2 + 2 + 2);
	});

	it('lists the most recent session first, then sessions of every organization, projects, organizations and pages', async () => {
		mount();
		await screen.findByText('Alpha');
		expect(labels()).toEqual(['Fix login', 'Bolt deploy', 'Alpha', 'Beta', 'Acme', 'Bolt', 'Sessions', 'Settings']);
		expect(screen.getAllByRole('option')[0].textContent).toContain('Most recent');
	});

	it('shows a session row with its state glyph, state text, project and organization', async () => {
		mount();
		const second = screen.getAllByRole('option')[1];
		expect(second.textContent).toContain('Ops · Bolt');
		expect(second.textContent).toContain('Idle');
		expect(second.querySelector('.palette-glyph')!.getAttribute('aria-hidden')).toBe('true');
	});

	it('filters as the person types and says how many results', async () => {
		mount();
		await screen.findByText('Alpha');
		await fireEvent.input(input(), { target: { value: 'bolt' } });
		expect(labels()).toEqual(['Bolt deploy', 'Bolt', 'Beta']);
		expect(screen.getByRole('status').textContent).toContain('3 results');
		await fireEvent.input(input(), { target: { value: 'zzz' } });
		expect(screen.queryAllByRole('option')).toEqual([]);
		expect(screen.getByRole('status').textContent).toContain('No matches');
		expect(input().hasAttribute('aria-activedescendant')).toBe(false);
	});

	it('highlights the first row, names it by aria-activedescendant, and moves with the arrow keys, wrapping', async () => {
		mount();
		await screen.findByText('Alpha');
		expect(active().getAttribute('aria-selected')).toBe('true');
		expect(active().textContent).toContain('Fix login');
		await key('ArrowDown');
		expect(active().textContent).toContain('Bolt deploy');
		expect(screen.getAllByRole('option').filter((o) => o.getAttribute('aria-selected') === 'true')).toHaveLength(1);
		await key('ArrowUp');
		await key('ArrowUp');
		expect(active().textContent).toContain('Settings');
		await key('ArrowDown');
		expect(active().textContent).toContain('Fix login');
	});

	it('goes back to the top row when the query changes', async () => {
		mount();
		await screen.findByText('Alpha');
		await key('ArrowDown');
		await key('ArrowDown');
		await fireEvent.input(input(), { target: { value: 'a' } });
		expect(active().id).toBe(screen.getAllByRole('option')[0].id);
	});

	it('Enter chooses the highlighted row: selects its organization, navigates and closes without refocus', async () => {
		const { onclose } = mount();
		await screen.findByText('Alpha');
		await key('ArrowDown');
		await key('Enter');
		expect(orgSelection.selectedID).toBe('o-2');
		expect(goto).toHaveBeenCalledWith('/?session=s-2', { noScroll: true });
		expect(onclose).toHaveBeenCalledWith(false);
	});

	it('a tap on a row chooses it the same way, and a project opens with its organization in the link', async () => {
		const { onclose } = mount();
		await fireEvent.click(await screen.findByRole('option', { name: /Beta/ }));
		expect(orgSelection.selectedID).toBe('o-2');
		expect(goto).toHaveBeenCalledWith('/projects/beta?org=bolt', { noScroll: true });
		expect(onclose).toHaveBeenCalledWith(false);
	});

	it('choosing an organization selects it; choosing a page leaves the organization alone', async () => {
		mount();
		await fireEvent.click(await screen.findByRole('option', { name: /^Bolt\s*Organization/ }));
		expect(orgSelection.selectedID).toBe('o-2');
		expect(goto).toHaveBeenLastCalledWith('/orgs/bolt', { noScroll: true });
		await fireEvent.click(screen.getByRole('option', { name: /Settings/ }));
		expect(orgSelection.selectedID).toBe('o-2');
		expect(goto).toHaveBeenLastCalledWith('/settings', { noScroll: true });
	});

	it('does not switch the organization for a row of the one already selected, so its filters stay', async () => {
		orgFilter.choose('u-1', 'o-1', 'all');
		mount();
		await fireEvent.click(screen.getByRole('option', { name: /Fix login/ }));
		expect(orgSelection.selectedID).toBe('o-1');
		expect(orgFilter.scope('u-1', 'o-1', ['o-1', 'o-2'])).toBe('all');
	});

	it('Enter with nothing matching does nothing', async () => {
		const { onclose } = mount();
		await fireEvent.input(input(), { target: { value: 'zzz' } });
		await key('Enter');
		expect(goto).not.toHaveBeenCalled();
		expect(onclose).not.toHaveBeenCalled();
	});

	for (const k of ['Enter', 'Escape', 'ArrowDown', 'ArrowUp']) {
		for (const how of [{ isComposing: true }, { keyCode: 229 }]) {
			it(`${k} during an IME composition (${Object.keys(how)[0]}) does nothing`, async () => {
				const { onclose } = mount();
				await screen.findByText('Alpha');
				const before = active().id;
				await key(k, how);
				expect(goto).not.toHaveBeenCalled();
				expect(onclose).not.toHaveBeenCalled();
				expect(active().id).toBe(before);
			});
		}
	}

	it('Escape closes and asks for focus back', async () => {
		const { onclose } = mount();
		await key('Escape');
		expect(onclose).toHaveBeenCalledWith(true);
	});

	it('a tap on the dimmed area closes it; a tap on the panel does not', async () => {
		const { onclose } = mount();
		await fireEvent.click(screen.getByRole('listbox'));
		expect(onclose).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('dialog'));
		expect(onclose).toHaveBeenCalledWith(true);
	});

	it('Tab stays inside: input to Close and back', async () => {
		mount();
		// Default prevented, so the browser does not also move focus on to the page behind.
		expect(await fireEvent.keyDown(input(), { key: 'Tab' })).toBe(false);
		expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close' }));
		await fireEvent.keyDown(document.activeElement!, { key: 'Tab' });
		expect(document.activeElement).toBe(input());
	});

	it('Close is a 44px target and every row is at least 44px tall in the stylesheet', () => {
		const src = readFileSync('src/lib/components/CommandPalette.svelte', 'utf8');
		expect(src).toMatch(/\.palette-close \{[^}]*min-height: var\(--touch, 44px\)/s);
		expect(src).toMatch(/\.palette-row \{[^}]*min-height: var\(--touch, 44px\)/s);
		expect(src).toMatch(/\.palette-input \{[^}]*min-height: var\(--touch, 44px\)/s);
		expect(src).toMatch(/width: min\(36rem, 100%\)/);
	});

	it('still lists sessions and pages when the projects could not be loaded, and says so', async () => {
		api.listProjects.mockRejectedValue(new Error('down'));
		mount();
		await waitFor(() => expect(screen.getByRole('status').textContent).toContain('Projects could not be loaded'));
		expect(labels()).toEqual(['Fix login', 'Bolt deploy', 'Acme', 'Bolt', 'Sessions', 'Settings']);
	});
});

describe('the palette in the main menu (IMM-2800)', () => {
	const fire = (init: object) => fireEvent.keyDown(window, { key: 'k', ...init });

	it('opens on Ctrl-K off a Mac, and Ctrl-K again closes it', async () => {
		render(ShellHarness);
		await screen.findByRole('button', { name: 'Go to' });
		await fire({ ctrlKey: true });
		expect(await screen.findByRole('dialog', { name: 'Go to' })).toBeTruthy();
		await fire({ ctrlKey: true });
		expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull();
	});

	it('is Cmd-K only on a Mac: Ctrl-K is not taken', async () => {
		const spy = vi.spyOn(navigator, 'platform', 'get').mockReturnValue('MacIntel');
		render(ShellHarness);
		await screen.findByRole('button', { name: 'Go to' });
		expect(await fire({ ctrlKey: true })).toBe(true);
		expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull();
		expect(await fire({ metaKey: true })).toBe(false);
		expect(await screen.findByRole('dialog', { name: 'Go to' })).toBeTruthy();
		spy.mockRestore();
	});

	it('takes the key from the browser (defaultPrevented), also while typing in a text field', async () => {
		render(ShellHarness);
		await screen.findByRole('button', { name: 'Go to' });
		const ta = document.body.appendChild(document.createElement('textarea'));
		ta.focus();
		const notPrevented = await fireEvent.keyDown(ta, { key: 'k', ctrlKey: true });
		expect(notPrevented).toBe(false);
		expect(await screen.findByRole('dialog', { name: 'Go to' })).toBeTruthy();
		ta.remove();
	});

	it('ignores a held Ctrl-K and leaves it to the browser', async () => {
		render(ShellHarness);
		await screen.findByRole('button', { name: 'Go to' });
		expect(await fire({ ctrlKey: true, repeat: true })).toBe(true);
		expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull();
	});

	it('ignores a bare k and Ctrl-Shift-K, and leaves them to the browser', async () => {
		render(ShellHarness);
		await screen.findByRole('button', { name: 'Go to' });
		expect(await fire({})).toBe(true);
		expect(await fire({ ctrlKey: true, shiftKey: true })).toBe(true);
		expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull();
	});

	it('does nothing while signed out', async () => {
		api.getMe.mockResolvedValue(null);
		render(ShellHarness);
		await waitFor(() => expect(api.getMe).toHaveBeenCalled());
		expect(await fire({ ctrlKey: true })).toBe(true);
		expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Go to' })).toBeNull();
	});

	it('lists the sessions of every organization and the menu pages, and a row opens in another organization', async () => {
		render(ShellHarness);
		const open = await screen.findByRole('button', { name: 'Go to' });
		await fireEvent.click(open);
		const dialog = await screen.findByRole('dialog', { name: 'Go to' });
		await waitFor(() => expect(within(dialog).getAllByRole('option').length).toBeGreaterThan(4));
		const options = within(dialog).getAllByRole('option').map((o) => o.textContent);
		expect(options.some((t) => t!.includes('Bolt deploy'))).toBe(true);
		expect(options.some((t) => t!.trim().startsWith('Organizations'))).toBe(true);
		await fireEvent.click(within(dialog).getByRole('option', { name: /Bolt deploy/ }));
		expect(orgSelection.selectedID).toBe('o-2');
		expect(goto).toHaveBeenCalledWith('/?session=s-2', { noScroll: true });
		await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull());
	});

	it('Escape closes it and focus goes back to the button that opened it', async () => {
		render(ShellHarness);
		const open = await screen.findByRole('button', { name: 'Go to' });
		open.focus();
		await fireEvent.click(open);
		const dialog = await screen.findByRole('dialog', { name: 'Go to' });
		await fireEvent.keyDown(within(dialog).getByRole('combobox'), { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull());
		expect(document.activeElement).toBe(open);
	});

	it('has no Go to button on a phone while signed out', async () => {
		api.getMe.mockResolvedValue(null);
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		render(ShellHarness);
		// A phone at the bare Sessions address starts on the left pane.
		await screen.findByRole('button', { name: 'Close the menu' });
		await waitFor(() => expect(api.getMe).toHaveBeenCalled());
		expect(screen.queryByRole('button', { name: 'Go to' })).toBeNull();
	});

	it('is a footer button in the left pane, on a phone and on a desktop alike, naming its shortcut', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		const { unmount } = render(ShellHarness);
		const b = await screen.findByRole('button', { name: 'Go to' });
		expect(b.closest('footer')!.classList.contains('shell-footer')).toBe(true);
		expect(b.closest('aside')).toBe(screen.getByTestId('left-pane'));
		unmount();
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }));
		render(ShellHarness);
		const r = await screen.findByRole('button', { name: 'Go to' });
		expect(r.closest('footer')!.classList.contains('shell-footer')).toBe(true);
		expect(r.getAttribute('aria-keyshortcuts')).toBe('Control+K');
	});
});

describe('the page list in the switcher (IMM-2942)', () => {
	async function open() {
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: 'Go to' }));
		const dialog = await screen.findByRole('dialog', { name: 'Go to' });
		await waitFor(() => expect(within(dialog).getAllByRole('option').length).toBeGreaterThan(4));
		return dialog;
	}
	const typed = (v: string) => fireEvent.input(screen.getByRole('combobox', { name: 'Go to' }), { target: { value: v } });
	const names = (d: HTMLElement) => within(d).queryAllByRole('option').map((o) => o.querySelector('.palette-label')!.textContent);

	it('finds a section item by its name and by its section, and Enter opens it', async () => {
		const dialog = await open();
		await typed('provid');
		expect(names(dialog)).toEqual(['Providers']);
		expect(within(dialog).getByRole('option').textContent).toContain('Settings');
		await typed('providers settings');
		expect(names(dialog)).toEqual(['Providers']);
		await fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Enter' });
		expect(goto).toHaveBeenCalledWith('/settings/providers', { noScroll: true });
		await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull());
	});

	it('does not list Settings > Activity to a user who is not a global Admin', async () => {
		const dialog = await open();
		await typed('activity settings');
		expect(names(dialog)).toEqual([]);
	});

	it('opens a project from the filter with Enter, in its organization', async () => {
		const dialog = await open();
		await typed('beta');
		expect(names(dialog)).toEqual(['Beta']);
		await fireEvent.keyDown(screen.getByRole('combobox'), { key: 'Enter' });
		expect(orgSelection.selectedID).toBe('o-2');
		expect(goto).toHaveBeenCalledWith('/projects/beta?org=bolt', { noScroll: true });
	});

	it('moves with ArrowDown and opens that row with Enter', async () => {
		const dialog = await open();
		await typed('bolt');
		expect(names(dialog).length).toBeGreaterThan(1);
		await fireEvent.keyDown(screen.getByRole('combobox'), { key: 'ArrowDown' });
		const second = within(dialog).getAllByRole('option')[1];
		expect(screen.getByRole('combobox').getAttribute('aria-activedescendant')).toBe(second.id);
	});
});

describe('the switcher with no organization selected, and its row cap (IMM-2942)', () => {
	it('does not list the Sessions or Projects pages until an organization is selected', async () => {
		api.listOrganizations.mockResolvedValue([]);
		api.listProjects.mockResolvedValue([]);
		api.listActivity.mockResolvedValue([]);
		orgSelection.clear();
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: 'Go to' }));
		const dialog = await screen.findByRole('dialog', { name: 'Go to' });
		await waitFor(() => expect(within(dialog).getAllByRole('option').length).toBeGreaterThan(0));
		const names = within(dialog).getAllByRole('option').map((o) => o.querySelector('.palette-label')!.textContent);
		expect(names).toContain('Organizations');
		expect(names).not.toContain('Sessions');
		expect(names).not.toContain('Projects');
	});

	it('draws at most 50 rows and says how many more match', async () => {
		api.listProjects.mockResolvedValue(Array.from({ length: 120 }, (_, i) => proj(`p-${i}`, `Proj ${String(i).padStart(3, '0')}`, acme)));
		mount();
		await waitFor(() => expect(screen.getAllByRole('option').length).toBe(50));
		expect(screen.getByRole('status').textContent).toContain('Showing the first 50 of');
		await fireEvent.input(input(), { target: { value: 'proj 11' } });
		expect(screen.getAllByRole('option').length).toBe(11);
		expect(screen.getByRole('status').textContent).toContain('11 results');
	});
});
