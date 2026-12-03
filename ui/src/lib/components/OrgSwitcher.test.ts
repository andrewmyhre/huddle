import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { readFileSync } from 'node:fs';
import { render, screen, waitFor, fireEvent, within } from '@testing-library/svelte';

vi.mock('$app/state', () => ({ page: { url: new URL('https://huddle.test/') } }));
const nav = vi.hoisted(() => ({ goto: vi.fn() }));
vi.mock('$app/navigation', () => ({ goto: nav.goto }));
const api = vi.hoisted(() => ({ getMe: vi.fn(), listOrganizations: vi.fn(), listUsers: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({ ...((await importOriginal()) as object), getMe: api.getMe, listOrganizations: api.listOrganizations, listUsers: api.listUsers }));

import ShellHarness from '$lib/testing/ShellHarness.svelte';
import { page } from '$app/state';
import { orgSelection, STORAGE_PREFIX } from '$lib/orgSelection.svelte';
import { userDirectory } from '$lib/userDirectory.svelte';
import { orgNotice } from '$lib/orgNotice.svelte';
import { writeLastSession } from '$lib/lastSession';
import type { Me, Organization } from '$lib/api';

const org = (id: string, slug: string, name: string): Organization => ({ id, slug, name, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' });
const acme = org('a', 'acme', 'Acme');
const bolt = org('b', 'bolt', 'Bolt');
const me = (multi: boolean): Me => ({ id: 'u-1', name: 'A', email: '', avatar: '', roles: [], multiple_organizations: multi });

beforeEach(() => {
	localStorage.clear();
	orgSelection.clear();
	userDirectory.clear();
	api.listUsers.mockReset().mockResolvedValue([]);
	nav.goto.mockReset();
	orgNotice.clear();
	api.getMe.mockReset().mockResolvedValue(me(true));
	api.listOrganizations.mockReset().mockResolvedValue([acme, bolt]);
});
afterEach(() => {
	page.url = new URL('https://huddle.test/') as unknown as typeof page.url;
});

// The menu's entries: the links, and the Sessions button (IMM-2600).
const links = () => Array.from(document.querySelectorAll('.shell-nav a')).map((a) => a.textContent?.trim());

describe('the organization switcher in the main menu (IMM-2599)', () => {
	it('is the first item of the menu, a button naming the organization with aria-haspopup', async () => {
		api.listOrganizations.mockResolvedValue([acme]);
		render(ShellHarness);
		const b = await screen.findByRole('button', { name: /Acme/ });
		expect(b.getAttribute('aria-haspopup')).toBe('menu');
		expect(b.getAttribute('aria-expanded')).toBe('false');
		expect(screen.getByRole('navigation', { name: 'Main' }).firstElementChild?.contains(b)).toBe(true);
		expect(links()).toContain('Sessions');
	});

	it('with several organizations and none chosen, offers the choice and hides Sessions and Projects', async () => {
		render(ShellHarness);
		const b = await screen.findByRole('button', { name: /Choose organization/ });
		await waitFor(() => expect(b.getAttribute('aria-expanded')).toBe('true'));
		expect(screen.getAllByRole('menuitemradio').map((i) => i.textContent)).toEqual(['Acme', 'Bolt']);
		// The org-scoped popout entry is hidden; the Sessions page link (IMM-2847) is for every signed-in user.
		expect(screen.queryByRole('button', { name: 'Sessions' })).toBeNull();
		expect(links()).not.toContain('Projects');
	});

	it('choosing one selects it, remembers it, shows Sessions and Projects, and closes with Escape handling', async () => {
		render(ShellHarness);
		await screen.findByRole('button', { name: /Choose organization/ });
		await fireEvent.click(await screen.findByRole('menuitemradio', { name: /Bolt/ }));
		expect(await screen.findByRole('button', { name: /Bolt/ })).toBeTruthy();
		expect(localStorage.getItem(STORAGE_PREFIX + 'u-1')).toBe('b');
		expect(links()).toEqual(expect.arrayContaining(['Sessions', 'Projects']));
		expect(screen.queryByRole('menu')).toBeNull();
	});

	it('Escape closes the list and returns focus to the button', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		render(ShellHarness);
		const b = await screen.findByRole('button', { name: /Acme/ });
		await fireEvent.click(b);
		const checked = await screen.findByRole('menuitemradio', { name: /Acme/ });
		expect(checked.getAttribute('aria-checked')).toBe('true');
		await fireEvent.keyDown(screen.getByRole('menu'), { key: 'Escape' });
		expect(screen.queryByRole('menu')).toBeNull();
		expect(document.activeElement).toBe(b);
	});

	it('lists Create organization', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		expect(screen.getByRole('menuitem', { name: 'Create organization' }).getAttribute('href')).toBe('/orgs');
	});

	it('switches to the organization an organization page names', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		page.url = new URL('https://huddle.test/orgs/bolt/providers') as unknown as typeof page.url;
		render(ShellHarness);
		expect(await screen.findByRole('button', { name: /Bolt/ })).toBeTruthy();
	});

	it('takes a dropped stored choice back to the chooser', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'gone');
		render(ShellHarness);
		expect(await screen.findByRole('button', { name: /Choose organization/ })).toBeTruthy();
	});

	it('leaves the page of the old organization for the new one\'s when the choice contradicts it', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'b');
		page.url = new URL('https://huddle.test/orgs/bolt') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Bolt/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: /Acme/ }));
		expect(nav.goto).toHaveBeenCalledWith('/orgs/acme');
	});

	it('stays on the page when the chosen organization is the one the page names', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'b');
		page.url = new URL('https://huddle.test/orgs/bolt') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Bolt/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).not.toHaveBeenCalled();
	});

	it('keeps the stored choice and the menu items when the organizations cannot be fetched', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		api.listOrganizations.mockReset().mockRejectedValue(new Error('503'));
		render(ShellHarness);
		expect(await screen.findByRole('link', { name: 'Projects' })).toBeTruthy();
		expect(localStorage.getItem(STORAGE_PREFIX + 'u-1')).toBe('a');
		expect(orgSelection.failed).toBe(true);
	});

	it('goes to / when another organization is chosen with a session open, and stays when the same one is', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		page.url = new URL('https://huddle.test/?session=s1') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Acme' }));
		expect(nav.goto).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).toHaveBeenCalledWith('/');
	});

	it("goes straight to the chosen organization's remembered session, not through / (IMM-2861)", async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		writeLastSession('u-1', 'b', { session: 's-bolt', project: 'p' });
		writeLastSession('u-1', 'a', { session: 's-acme', project: 'p' });
		page.url = new URL('https://huddle.test/?session=s-acme') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).toHaveBeenCalledTimes(1);
		expect(nav.goto).toHaveBeenCalledWith('/?session=s-bolt');
	});

	it("from / a switch goes to the chosen organization's remembered session, and stays when it has none (IMM-2861)", async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		page.url = new URL('https://huddle.test/') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).not.toHaveBeenCalled();
		writeLastSession('u-1', 'a', { session: 's-acme', project: 'p' });
		await fireEvent.click(screen.getByRole('button', { name: /Bolt/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Acme' }));
		expect(nav.goto).toHaveBeenCalledWith('/?session=s-acme');
	});

	it('keeps the New session form and the project page rule when a session is remembered (IMM-2861, IMM-2796)', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		writeLastSession('u-1', 'b', { session: 's-bolt', project: 'p' });
		page.url = new URL('https://huddle.test/?new=1') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).not.toHaveBeenCalled();
		page.url = new URL('https://huddle.test/projects/ops?org=bolt') as unknown as typeof page.url;
		await fireEvent.click(screen.getByRole('button', { name: /Bolt/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Acme' }));
		expect(nav.goto).toHaveBeenCalledWith('/projects');
	});

	it("lands on lastSession of the chosen organization only, never another user's or organization's (IMM-2861)", async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		writeLastSession('u-2', 'b', { session: 's-other-user', project: 'p' });
		writeLastSession('u-1', 'a', { session: 's-acme', project: 'p' });
		page.url = new URL('https://huddle.test/?session=s-acme') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).toHaveBeenCalledWith('/');
	});

	it("lands on /projects from a project's page after a switch, and stays when the same organization is chosen (IMM-2796)", async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		page.url = new URL('https://huddle.test/projects/ops?org=acme&tab=files') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Acme' }));
		expect(nav.goto).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).toHaveBeenCalledTimes(1);
		expect(nav.goto).toHaveBeenCalledWith('/projects');
		expect(orgSelection.selected?.slug).toBe('bolt');
		// The switcher's own choice is not an implicit change: no notice.
		expect(orgNotice.message).toBeNull();
	});

	it('stays on the project list after a switch (it is the landing)', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		page.url = new URL('https://huddle.test/projects') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Acme/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Bolt' }));
		expect(nav.goto).not.toHaveBeenCalled();
	});

	it("lands on the new organization's Sessions view from another organization's session path", async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'b');
		page.url = new URL('https://huddle.test/bolt/web/activity/s1') as unknown as typeof page.url;
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Bolt/ }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: 'Acme' }));
		expect(nav.goto).toHaveBeenCalledWith('/');
	});

	it('says so, in the status region, when the organization changes implicitly (a link or another organization\'s session), and closes', async () => {
		localStorage.setItem(STORAGE_PREFIX + 'u-1', 'a');
		render(ShellHarness);
		await screen.findByRole('button', { name: /Acme/ });
		orgSelection.selectBySlug('bolt');
		const toast = await screen.findByTestId('org-toast');
		expect(toast.textContent).toContain('Switched to Bolt');
		expect(toast.closest('[role="status"]')).toBeTruthy();
		await fireEvent.click(within(toast).getByRole('button', { name: 'Close the notice' }));
		expect(screen.queryByTestId('org-toast')).toBeNull();
	});

	it('offers Create organization to a user in none, and shows no Sessions or Projects', async () => {
		api.listOrganizations.mockResolvedValue([]);
		render(ShellHarness);
		expect((await screen.findByRole('link', { name: 'Create organization' })).getAttribute('href')).toBe('/orgs');
		// The org-scoped popout entry is hidden; the Sessions page link (IMM-2847) is for every signed-in user.
		expect(screen.queryByRole('button', { name: 'Sessions' })).toBeNull();
	});
});

describe('the switcher in the left pane (IMM-2599, IMM-2938)', () => {
	const css = readFileSync('src/app.css', 'utf8');
	it('is as tall as the other entries: .org-button has the touch size as its minimum height', () => {
		expect(css).toMatch(/\.org-button \{[^}]*min-height: var\(--touch\);/);
		expect(css).toMatch(/\.org-switcher \{[^}]*margin-bottom: var\(--space-s\);/);
	});
});

describe('the switcher with a personal organization (IMM-2737)', () => {
	const mine: Organization = { ...org('m', 'u-0123456789ab', 'Whatever I renamed it'), personal: true, created_by: 'u-1' };
	const theirs: Organization = { ...org('t', 'u-ffffffffffff', 'Personal'), personal: true, created_by: 'u-2' };

	it('lists Personal first, a divider, the team organizations by name, then a shared personal one as "<owner>\'s projects"', async () => {
		api.listOrganizations.mockResolvedValue([mine, theirs, bolt, acme]);
		api.listUsers.mockResolvedValue([{ subject: 'u-2', name: 'Bo Stone' }]);
		render(ShellHarness);
		const button = await screen.findByRole('button', { name: /Personal/ });
		expect(button.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.click(button);
		await waitFor(() => expect(screen.getAllByRole('menuitemradio').map((i) => i.textContent)).toEqual(['Personal', 'Acme', 'Bolt', "Bo Stone's projects"]));
		// Dividers between the groups, in the menu's order.
		const kinds = Array.from(screen.getByRole('menu').children).map((c) => c.tagName + ':' + (c.textContent ?? '').trim());
		expect(kinds).toEqual(['BUTTON:Personal', 'HR:', 'BUTTON:Acme', 'BUTTON:Bolt', 'HR:', "BUTTON:Bo Stone's projects", 'A:Create organization']);
		expect(api.listUsers).toHaveBeenCalledWith(undefined, ['u-2']);
	});

	it('shows the flag, not the name: a renamed personal organization is still Personal and a team named Personal is not special', async () => {
		api.listOrganizations.mockResolvedValue([mine, org('x', 'x', 'Personal')]);
		render(ShellHarness);
		const button = await screen.findByRole('button', { name: /Personal/ });
		await fireEvent.click(button);
		const items = screen.getAllByRole('menuitemradio');
		expect(items.map((i) => i.textContent)).toEqual(['Personal', 'Personal']);
		expect(items[0].getAttribute('aria-checked')).toBe('true');
		expect(items[1].getAttribute('aria-checked')).toBe('false');
		expect(screen.queryByText('Whatever I renamed it')).toBeNull();
	});

	it("falls back to the owner's subject until the directory answers", async () => {
		api.listOrganizations.mockResolvedValue([mine, theirs]);
		api.listUsers.mockReturnValue(new Promise(() => {}));
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Personal/ }));
		expect(screen.getAllByRole('menuitemradio').map((i) => i.textContent)).toEqual(['Personal', "u-2's projects"]);
	});

	it('every menu item is a 44px target and the divider is not an item', async () => {
		const css = readFileSync('src/app.css', 'utf8');
		expect(css).toMatch(/\.org-list button,\s*\.org-list a \{[^}]*min-height: var\(--touch\)/);
		expect(css).toContain('.org-list .org-divider');
		api.listOrganizations.mockResolvedValue([mine, bolt]);
		render(ShellHarness);
		await fireEvent.click(await screen.findByRole('button', { name: /Personal/ }));
		expect(screen.getAllByRole('menuitemradio')).toHaveLength(2);
	});
});
