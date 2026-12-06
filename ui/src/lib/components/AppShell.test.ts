import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { readdirSync, readFileSync } from 'node:fs';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { tick } from 'svelte';

const fake = vi.hoisted(() => ({ route: null as null | { page: { url: URL }; goto: (to: string) => Promise<void>; reset: (h: string) => void } }));
vi.mock('$app/state', async () => ({ page: (await import('$lib/testing/fakePage.svelte')).fakeRoute.page }));
vi.mock('$app/navigation', async () => {
	const { fakeRoute } = await import('$lib/testing/fakePage.svelte');
	return {
		goto: vi.fn((to: string, opts?: { replaceState?: boolean }) => fakeRoute.goto(to, opts)),
		beforeNavigate: vi.fn(),
		afterNavigate: vi.fn(),
		invalidate: vi.fn(),
		invalidateAll: vi.fn()
	};
});
const api = vi.hoisted(() => ({ getMe: vi.fn(), listOrganizations: vi.fn(), listUsers: vi.fn(), listSessionInvitations: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({ ...((await importOriginal()) as object), ...api }));

import Shell from '$lib/testing/ShellHarness.svelte';
import ShellRoute from '$lib/testing/ShellRoute.svelte';
import BarTitleHost from '$lib/testing/BarTitleHost.svelte';
import LeftPaneHost from '$lib/testing/LeftPaneHost.svelte';
import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { goto } from '$app/navigation';
import { shell, SHELL_KEY, RAIL_WIDTH, LEFT_DEFAULT_WIDTH } from '$lib/shell.svelte';
import { leftPane } from '$lib/leftPane.svelte';
import { registerGoTo, openGoTo } from '$lib/goTo';
import { orgSelection } from '$lib/orgSelection.svelte';
import { NARROW_QUERY, narrow } from '$lib/narrow.svelte';
import { dropSessions } from '$lib/sessionsStore.svelte';
import { setSharedListingFeed, type ListingFeed, type ListingReason } from '$lib/listingFeed';
import { orgNotice } from '$lib/orgNotice.svelte';
import type { Me } from '$lib/api';

void fake;

const me = (roles: Me['roles'] = []): Me => ({ id: 'u-1', name: 'Ada Lovelace', email: 'ada@example.com', avatar: '', roles, multiple_organizations: false }) as Me;
const admin = me([{ role: 'Admin', domain: 'global' }]);
const acme = { id: 'o-1', slug: 'acme', name: 'Acme', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' };

function viewport(phone: boolean) {
	vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY && phone, addEventListener: () => {}, removeEventListener: () => {} }));
}

beforeEach(() => {
	localStorage.clear();
	shell.load();
	shell.showPane('main');
	leftPane.clear();
	orgSelection.clear();
	viewport(false);
	fakeRoute.reset('https://huddle.test/projects');
	vi.mocked(goto).mockClear();
	api.getMe.mockReset().mockResolvedValue(me());
	api.listOrganizations.mockReset().mockResolvedValue([acme]);
	api.listUsers.mockReset().mockResolvedValue([]);
	api.listSessionInvitations.mockReset().mockResolvedValue([]);
});
afterEach(() => {
	cleanup();
	dropSessions();
	orgNotice.clear();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
	narrow.watch();
});

const left = () => screen.getByTestId('left-pane');
const mainPane = () => screen.getByTestId('main-pane');
const divider = () => screen.getByTestId('shell-divider');
const widthVar = () => (document.querySelector('.shell') as HTMLElement).style.getPropertyValue('--left-w');
const stored = () => JSON.parse(localStorage.getItem(SHELL_KEY) ?? 'null');
const ready = () => screen.findByTestId('shell-footer');

describe('the two panes (IMM-2938)', () => {
	it('draws the page in the main pane and the navigation in the left pane', async () => {
		render(Shell);
		await ready();
		expect(within(mainPane()).getByText('The page')).toBeTruthy();
		expect(within(left()).queryByText('The page')).toBeNull();
		const nav = within(left()).getByRole('navigation', { name: 'Main' });
		expect(within(nav).getByRole('link', { name: 'Organizations' }).getAttribute('href')).toBe('/orgs');
	});

	it('is 420px wide to begin with, and the page has the rest', async () => {
		render(Shell);
		await ready();
		expect(widthVar()).toBe('420px');
		expect(divider().getAttribute('aria-valuenow')).toBe('420');
		expect(divider().getAttribute('role')).toBe('separator');
	});

	// "Every existing page still renders in the new shell, and nothing is unreachable."
	it('has a link to every route family, and a test of that list fails when a route directory is added', async () => {
		api.getMe.mockResolvedValue(admin);
		render(Shell);
		await ready();
		const hrefs = Array.from(left().querySelectorAll('a')).map((a) => a.getAttribute('href'));
		expect(hrefs).toEqual(expect.arrayContaining(['/', '/projects', '/orgs', '/settings', '/account']));
		const known = ['[...path]', 'account', 'activity', 'admin', 'orgs', 'projects', 'providers', 'sessions', 'settings'];
		const dirs = readdirSync('src/routes', { withFileTypes: true })
			.filter((d) => d.isDirectory())
			.map((d) => d.name)
			.sort();
		// activity, admin, sessions and providers redirect; [...path] is the not-found page. Every other directory is linked above.
		// settings is the Settings section (/settings, the Admin's), account holds Account > Appearance (the old /settings).
		expect(dirs).toEqual(known);
	});

	it('renders every page route inside the shell, with the navigation beside it', async () => {
		api.getMe.mockResolvedValue(admin);
		vi.stubGlobal('fetch', vi.fn(() => Promise.reject(new Error('offline'))));
		const pages = import.meta.glob(['/src/routes/+page.svelte', '/src/routes/account/+page.svelte', '/src/routes/orgs/+page.svelte', '/src/routes/projects/+page.svelte', '/src/routes/settings/[[tab=settingsTab]]/+page.svelte', '/src/routes/account/appearance/+page.svelte', '/src/routes/account/tokens/+page.svelte'], { eager: true }) as Record<string, { default: never }>;
		expect(Object.keys(pages).sort()).toEqual([
			'/src/routes/+page.svelte',
			'/src/routes/account/+page.svelte',
			'/src/routes/account/appearance/+page.svelte',
			'/src/routes/account/tokens/+page.svelte',
			'/src/routes/orgs/+page.svelte',
			'/src/routes/projects/+page.svelte',
			'/src/routes/settings/[[tab=settingsTab]]/+page.svelte'
		]);
		for (const [file, mod] of Object.entries(pages)) {
			const { unmount } = render(ShellRoute, { route: mod.default });
			await screen.findByTestId('shell-footer');
			// The navigation, or the section's menu (with its Back) for a page that belongs to a section (IMM-2941).
			expect(within(left()).queryByRole('navigation', { name: 'Main' }) ?? within(left()).queryByTestId('section-menu'), file).toBeTruthy();
			expect(mainPane().querySelector('.content')!.childElementCount, file).toBeGreaterThan(0);
			unmount();
		}
	});

	it('marks the page that is open', async () => {
		fakeRoute.reset('https://huddle.test/orgs/acme');
		render(Shell);
		await ready();
		expect(within(left()).getByRole('link', { name: 'Organizations' }).getAttribute('aria-current')).toBe('page');
		expect(within(within(left()).getByRole('navigation', { name: 'Main' })).getByRole('link', { name: 'Account' }).getAttribute('aria-current')).toBeNull();
	});
});

describe('the footer', () => {
	it('has the avatar on the left, which opens the popout (IMM-2940), then the gear and the magnifier on the right', async () => {
		render(Shell);
		const footer = (await screen.findByTestId('shell-footer')) as HTMLElement;
		const kids = Array.from(footer.children).map((c) => c.getAttribute('aria-label') ?? c.tagName);
		expect(kids).toEqual(['DIV', 'SPAN', 'Settings', 'Go to']);
		const avatar = within(footer).getByRole('button', { name: 'Account menu' });
		expect(avatar.getAttribute('aria-expanded')).toBe('false');
		// The avatar shows the initials of the signed-in user.
		expect(avatar.textContent).toContain('AL');
		expect(footer.closest('aside')).toBe(left());
	});

	it('sends the gear to the Settings section for a global Admin and to Account > Appearance for everyone else (IMM-2941)', async () => {
		const { unmount } = render(Shell);
		const plain = await within(await screen.findByTestId('shell-footer')).findByRole('link', { name: 'Settings' });
		expect(plain.getAttribute('href')).toBe('/account/appearance');
		unmount();
		api.getMe.mockResolvedValue(admin);
		render(Shell);
		// The footer is drawn once /me has answered, so the Admin role is known when it appears.
		expect(within(await screen.findByTestId('shell-footer')).getByRole('link', { name: 'Settings' }).getAttribute('href')).toBe('/settings');
	});

	it('has a go-to button that asks the registry, which a later step fills', async () => {
		render(Shell);
		const button = await screen.findByTestId('go-to');
		// Registered after the palette's own, which the shell's services put there, so this one is called.
		const opened = vi.fn();
		const stop = registerGoTo(opened);
		expect(button.getAttribute('aria-label')).toBe('Go to');
		await fireEvent.click(button);
		expect(opened).toHaveBeenCalledTimes(1);
		stop();
	});

	it('is absent while signed out, and stays under a registered left pane', async () => {
		api.getMe.mockResolvedValue(null);
		const { unmount } = render(Shell);
		await waitFor(() => expect(api.getMe).toHaveBeenCalled());
		await tick();
		expect(screen.queryByTestId('shell-footer')).toBeNull();
		unmount();
		api.getMe.mockResolvedValue(me());
		render(LeftPaneHost, { first: true });
		expect(await screen.findByTestId('shell-footer')).toBeTruthy();
		expect(within(left()).getByTestId('first-list')).toBeTruthy();
	});
});

describe('go to (the quick switcher, IMM-2942)', () => {
	it('opens the existing palette from the footer button and from Ctrl+K, and Escape closes it', async () => {
		render(Shell);
		await fireEvent.click(await screen.findByTestId('go-to'));
		const dialog = await screen.findByRole('dialog', { name: 'Go to' });
		await fireEvent.keyDown(within(dialog).getByRole('combobox'), { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull());
		await fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
		expect(await screen.findByRole('dialog', { name: 'Go to' })).toBeTruthy();
	});
});

describe('the go-to registry', () => {
	it('says whether anything opened, and a removed handler is gone', () => {
		expect(openGoTo()).toBe(false);
		const fn = vi.fn();
		const stop = registerGoTo(fn);
		expect(openGoTo()).toBe(true);
		expect(fn).toHaveBeenCalledTimes(1);
		stop();
		expect(openGoTo()).toBe(false);
	});

	it('sends Ctrl+K to whatever registered last, not to the shell\'s own palette', async () => {
		render(Shell);
		await ready();
		const later = vi.fn();
		const stop = registerGoTo(later);
		await fireEvent.keyDown(window, { key: 'k', ctrlKey: true });
		expect(later).toHaveBeenCalledTimes(1);
		expect(screen.queryByRole('dialog', { name: 'Go to' })).toBeNull();
		stop();
	});

	it('lets a later registration win, and the earlier one removing itself leave the later one alone', () => {
		const a = vi.fn();
		const b = vi.fn();
		const stopA = registerGoTo(a);
		const stopB = registerGoTo(b);
		stopA();
		openGoTo();
		expect(b).toHaveBeenCalledTimes(1);
		expect(a).not.toHaveBeenCalled();
		stopB();
	});
});

describe('the left pane registry', () => {
	it('replaces the navigation with what a page registers and gives it back when the page goes', async () => {
		const { rerender } = render(LeftPaneHost, { first: false });
		await ready();
		expect(within(left()).getByRole('navigation', { name: 'Main' })).toBeTruthy();
		await rerender({ first: true });
		await tick();
		expect(within(left()).getByTestId('first-list')).toBeTruthy();
		expect(within(left()).queryByRole('navigation', { name: 'Main' })).toBeNull();
		expect(left().getAttribute('aria-label')).toBe('First list');
		await rerender({ first: false });
		await tick();
		expect(within(left()).getByRole('navigation', { name: 'Main' })).toBeTruthy();
		expect(within(left()).queryByTestId('first-list')).toBeNull();
		expect(left().getAttribute('aria-label')).toBe('Sidebar');
	});

	it('lets a page\'s registration beat a section\'s even when the section registered last', async () => {
		const { rerender } = render(LeftPaneHost, { first: true, second: true, secondLevel: 'section' });
		await ready();
		expect(within(left()).getByTestId('first-list')).toBeTruthy();
		expect(within(left()).queryByTestId('second-list')).toBeNull();
		await rerender({ first: false, second: true, secondLevel: 'section' });
		await tick();
		expect(within(left()).getByTestId('second-list')).toBeTruthy();
	});

	it('shows the newest of two registrations, and the older one returns when it goes', async () => {
		const { rerender } = render(LeftPaneHost, { first: true, second: true });
		await ready();
		expect(within(left()).getByTestId('second-list')).toBeTruthy();
		expect(within(left()).queryByTestId('first-list')).toBeNull();
		await rerender({ first: true, second: false });
		await tick();
		expect(within(left()).getByTestId('first-list')).toBeTruthy();
		expect(within(left()).queryByTestId('second-list')).toBeNull();
	});
});

describe('the Sessions entry badge', () => {
	it('draws no badge without invitations', async () => {
		render(Shell);
		await ready();
		expect(screen.queryByTestId('invitations-badge')).toBeNull();
	});
});

describe('the divider', () => {
	const drag = async (from: number, to: number) => {
		await fireEvent.pointerDown(divider(), { clientX: from, pointerId: 1 });
		await fireEvent.pointerMove(divider(), { clientX: to, pointerId: 1 });
	};

	it('drags the width, shows it as it goes and keeps it only when the drag ends', async () => {
		render(Shell);
		await ready();
		await drag(420, 500);
		expect(widthVar()).toBe('500px');
		expect(divider().getAttribute('aria-valuenow')).toBe('500');
		expect(localStorage.getItem(SHELL_KEY)).toBeNull();
		await fireEvent.pointerUp(divider(), { clientX: 500, pointerId: 1 });
		expect(stored()).toEqual({ width: 500, collapsed: false });
		// Moving after the drag ended changes nothing.
		await fireEvent.pointerMove(divider(), { clientX: 300, pointerId: 1 });
		expect(widthVar()).toBe('500px');
	});

	it('cancels the browser\'s own drag and selection on pointer down', async () => {
		render(Shell);
		await ready();
		// fireEvent returns false when a handler called preventDefault.
		expect(await fireEvent.pointerDown(divider(), { clientX: 420, pointerId: 1 })).toBe(false);
	});

	it('puts the pane back when the pointer is cancelled mid-drag, and stores nothing', async () => {
		render(Shell);
		await ready();
		await drag(420, 500);
		expect(widthVar()).toBe('500px');
		// The browser took the pointer for a native drag: pointercancel arrives with clientX 0, which is not a drop.
		await fireEvent.pointerCancel(divider(), { clientX: 0, pointerId: 1 });
		expect(widthVar()).toBe('420px');
		expect(shell.collapsed).toBe(false);
		expect(localStorage.getItem(SHELL_KEY)).toBeNull();
		// The drag is over: later moves do nothing.
		await fireEvent.pointerMove(divider(), { clientX: 300, pointerId: 1 });
		expect(widthVar()).toBe('420px');
	});

	it('puts the rail back too when a drag out of it is cancelled', async () => {
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 380, collapsed: true }));
		render(Shell);
		await screen.findByTestId('shell-rail');
		await drag(52, 400);
		expect(widthVar()).toBe('400px');
		await fireEvent.pointerCancel(divider(), { clientX: 0, pointerId: 1 });
		expect(widthVar()).toBe(`${RAIL_WIDTH}px`);
		expect(shell.collapsed).toBe(true);
		expect(shell.width).toBe(380);
	});

	it('marks the shell as dragging only while a drag lasts, so nothing is selected under it', async () => {
		render(Shell);
		await ready();
		const root = document.querySelector('.shell')!;
		await fireEvent.pointerDown(divider(), { clientX: 420, pointerId: 1 });
		expect(root.classList.contains('dragging')).toBe(true);
		await fireEvent.pointerUp(divider(), { clientX: 420, pointerId: 1 });
		expect(root.classList.contains('dragging')).toBe(false);
		await fireEvent.pointerDown(divider(), { clientX: 420, pointerId: 1 });
		await fireEvent.pointerCancel(divider(), { pointerId: 1 });
		expect(root.classList.contains('dragging')).toBe(false);
	});

	it('stops at the maximum width, 560px', async () => {
		render(Shell);
		await ready();
		await drag(420, 5000);
		expect(widthVar()).toBe('560px');
		await fireEvent.pointerUp(divider(), { clientX: 5000, pointerId: 1 });
		expect(stored().width).toBe(560);
		expect(divider().getAttribute('aria-valuemax')).toBe('560');
	});

	it('stops at 60% of a narrow window', async () => {
		vi.stubGlobal('innerWidth', 800);
		render(Shell);
		await ready();
		await fireEvent(window, new Event('resize'));
		await drag(420, 5000);
		expect(widthVar()).toBe('480px');
	});

	it('snaps to a rail of 52px when dragged below 240px, with the rail\'s glyphs and no footer', async () => {
		render(Shell);
		await ready();
		await drag(420, 200);
		expect(widthVar()).toBe(`${RAIL_WIDTH}px`);
		await fireEvent.pointerUp(divider(), { clientX: 200, pointerId: 1 });
		expect(stored()).toEqual({ width: 420, collapsed: true });
		const rail = screen.getByTestId('shell-rail');
		const glyphs = within(rail).getAllByRole('link').map((a) => [a.getAttribute('aria-label'), a.getAttribute('href')]);
		expect(glyphs).toEqual([
			['Sessions', '/'],
			['Settings', '/account/appearance'],
			['Account', '/account']
		]);
		expect(within(rail).getByRole('button', { name: 'Expand the sidebar' })).toBeTruthy();
		expect(screen.queryByTestId('shell-footer')).toBeNull();
		expect(screen.queryByTestId('left-body')).toBeNull();
	});

	it('does not snap at 240px', async () => {
		render(Shell);
		await ready();
		await drag(420, 240);
		await fireEvent.pointerUp(divider(), { clientX: 240, pointerId: 1 });
		expect(widthVar()).toBe('240px');
		expect(screen.queryByTestId('shell-rail')).toBeNull();
	});

	it('opens again by dragging the divider out, at the dragged width', async () => {
		render(Shell);
		await ready();
		await drag(420, 100);
		await fireEvent.pointerUp(divider(), { clientX: 100, pointerId: 1 });
		expect(screen.getByTestId('shell-rail')).toBeTruthy();
		// The rail is 52px wide: a drag of 300px from it is a 352px pane.
		await fireEvent.pointerDown(divider(), { clientX: 52, pointerId: 1 });
		await fireEvent.pointerUp(divider(), { clientX: 352, pointerId: 1 });
		expect(screen.queryByTestId('shell-rail')).toBeNull();
		expect(widthVar()).toBe('352px');
		expect(stored()).toEqual({ width: 352, collapsed: false });
	});

	it('opens again with the rail\'s chevron, at the width it had', async () => {
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 380, collapsed: true }));
		render(Shell);
		await fireEvent.click(await screen.findByTestId('shell-expand'));
		expect(screen.queryByTestId('shell-rail')).toBeNull();
		expect(widthVar()).toBe('380px');
		expect(stored()).toEqual({ width: 380, collapsed: false });
	});

	it('is moved by the arrow keys, Home and End', async () => {
		render(Shell);
		await ready();
		await fireEvent.keyDown(divider(), { key: 'ArrowLeft' });
		expect(widthVar()).toBe(`${LEFT_DEFAULT_WIDTH - 16}px`);
		await fireEvent.keyDown(divider(), { key: 'ArrowRight', shiftKey: true });
		expect(widthVar()).toBe(`${LEFT_DEFAULT_WIDTH - 16 + 48}px`);
		await fireEvent.keyDown(divider(), { key: 'End' });
		expect(widthVar()).toBe('560px');
		await fireEvent.keyDown(divider(), { key: 'ArrowLeft' });
		await fireEvent.keyDown(divider(), { key: 'Home' });
		expect(widthVar()).toBe(`${RAIL_WIDTH}px`);
		expect(divider().getAttribute('aria-valuenow')).toBe(String(RAIL_WIDTH));
		// From the rail, the right arrow opens the pane at the width it had.
		await fireEvent.keyDown(divider(), { key: 'ArrowRight' });
		expect(widthVar()).toBe('544px');
		expect(await fireEvent.keyDown(divider(), { key: 'a' })).toBe(true);
	});

	it('snaps to the rail when the left arrow takes it below 240px, and the arrow does nothing more there', async () => {
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 245, collapsed: false }));
		render(Shell);
		await ready();
		await fireEvent.keyDown(divider(), { key: 'ArrowLeft' });
		expect(widthVar()).toBe(`${RAIL_WIDTH}px`);
		await fireEvent.keyDown(divider(), { key: 'ArrowLeft' });
		expect(widthVar()).toBe(`${RAIL_WIDTH}px`);
	});

	it('is kept per browser: a new mount starts at the stored width and rail state', async () => {
		const first = render(Shell);
		await ready();
		await drag(420, 480);
		await fireEvent.pointerUp(divider(), { clientX: 480, pointerId: 1 });
		first.unmount();
		shell.width = 100;
		render(Shell);
		await ready();
		expect(widthVar()).toBe('480px');
	});

	it('sends the gear to the Settings section in the rail too', async () => {
		api.getMe.mockResolvedValue(admin);
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 420, collapsed: true }));
		render(Shell);
		await waitFor(() => expect(within(screen.getByTestId('shell-rail')).getByRole('link', { name: 'Settings' }).getAttribute('href')).toBe('/settings'));
	});

	it('marks Account, not Settings, in the rail on Account > Appearance, where the gear leads a non-Admin (IMM-2941)', async () => {
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 420, collapsed: true }));
		fakeRoute.reset('https://huddle.test/account/appearance');
		render(Shell);
		const rail = await screen.findByTestId('shell-rail');
		await waitFor(() => expect(within(rail).getAllByRole('link')).toHaveLength(3));
		const current = within(rail).getAllByRole('link').filter((a) => a.getAttribute('aria-current') === 'page').map((a) => a.getAttribute('aria-label'));
		expect(current).toEqual(['Account']);
	});

	it('shows only Sessions in the rail while signed out', async () => {
		api.getMe.mockResolvedValue(null);
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 420, collapsed: true }));
		render(Shell);
		await waitFor(() => expect(api.getMe).toHaveBeenCalled());
		await tick();
		expect(within(screen.getByTestId('shell-rail')).getAllByRole('link').map((a) => a.getAttribute('aria-label'))).toEqual(['Sessions']);
	});

	it('marks the open page in the rail', async () => {
		fakeRoute.reset('https://huddle.test/account');
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 420, collapsed: true }));
		render(Shell);
		const rail = await screen.findByTestId('shell-rail');
		await waitFor(() => expect(within(rail).getByRole('link', { name: 'Account' }).getAttribute('aria-current')).toBe('page'));
		expect(within(rail).getByRole('link', { name: 'Sessions' }).getAttribute('aria-current')).toBeNull();
	});
});

describe('a phone (760px and under): one pane at a time', () => {
	beforeEach(() => viewport(true));

	it('starts on the left pane at the bare Sessions address, with no divider and the main pane hidden', async () => {
		fakeRoute.reset('https://huddle.test/');
		render(Shell);
		await ready();
		expect(shell.pane).toBe('left');
		expect(left().hidden).toBe(false);
		expect(mainPane().hidden).toBe(true);
		expect(screen.queryByTestId('shell-divider')).toBeNull();
	});

	it('starts on the main pane when the address names a page', async () => {
		render(Shell);
		await screen.findByTestId('shell-show-left');
		expect(shell.pane).toBe('main');
		expect(left().hidden).toBe(true);
		expect(mainPane().hidden).toBe(false);
		expect(within(mainPane()).getByText('The page')).toBeTruthy();
	});

	it('starts on the main pane at an address with a query, such as an open session', async () => {
		fakeRoute.reset('https://huddle.test/?session=s1');
		render(Shell);
		await screen.findByTestId('shell-show-left');
		expect(shell.pane).toBe('main');
	});

	it('shows the left pane with the Menu button and the main pane with the close button', async () => {
		render(Shell);
		await fireEvent.click(await screen.findByRole('button', { name: 'Open menu' }));
		expect(shell.pane).toBe('left');
		expect(left().hidden).toBe(false);
		expect(mainPane().hidden).toBe(true);
		await fireEvent.click(await screen.findByRole('button', { name: 'Close menu' }));
		expect(shell.pane).toBe('main');
		expect(left().hidden).toBe(true);
	});

	// IMM-3065: the menu button and the page's title share one row, and the button closes the menu too.
	describe('the phone bar and the side-menu control (IMM-3065)', () => {
		// Only one pane shows on a phone, so the other's control is hidden from the accessibility tree: find both by id.
		const opener = () => screen.getByTestId('shell-show-left');
		const closer = () => screen.getByTestId('shell-close-left');

		it('puts the title in the same bar as the menu button, after it, and draws no title row without one', async () => {
			const { rerender } = render(BarTitleHost, { title: true });
			await screen.findByTestId('shell-show-left');
			const bar = screen.getByTestId('phone-bar');
			expect(Array.from(bar.children).map((c) => c.getAttribute('data-testid'))).toEqual(['shell-show-left', 'phone-title']);
			expect(within(screen.getByTestId('phone-title')).getByTestId('host-title').textContent).toBe('A very long session name');
			await rerender({ title: false });
			expect(screen.queryByTestId('phone-title')).toBeNull();
			expect(Array.from(bar.children).map((c) => c.getAttribute('data-testid'))).toEqual(['shell-show-left']);
		});

		it('lets the title take the rest of the row and shrink, so a long one is cut and not wrapped', () => {
			const src = readFileSync('src/lib/components/AppShell.svelte', 'utf8');
			const rule = /\.phone-title \{([^}]*)\}/.exec(src)?.[1] ?? '';
			expect(rule).toMatch(/flex:\s*1 1 0/);
			expect(rule).toMatch(/min-width:\s*0/);
		});

		it('draws the side-menu glyph, not the hamburger, on the opener and the closer', async () => {
			render(Shell);
			await screen.findByTestId('shell-show-left');
			for (const b of [opener(), closer()]) {
				const svg = b.querySelector('svg')!;
				expect(svg.getAttribute('data-testid')).toBe('side-menu-icon');
				expect(svg.querySelector('rect')).not.toBeNull();
				expect(svg.getAttribute('stroke')).toBe('currentColor');
				expect(svg.innerHTML).not.toContain('M4 7h16');
			}
		});

		it('toggles aria-expanded on the opener with the pane, and the closer is expanded and sits at the top right of the menu', async () => {
			render(Shell);
			await screen.findByTestId('shell-show-left');
			expect(screen.getByRole('button', { name: 'Open menu' }).getAttribute('aria-expanded')).toBe('false');
			await fireEvent.click(opener());
			expect(opener().getAttribute('aria-expanded')).toBe('true');
			expect(screen.getByRole('button', { name: 'Close menu' })).toBe(closer());
			expect(closer().getAttribute('aria-expanded')).toBe('true');
			expect(left().hidden).toBe(false);
			// The closer is the first thing in the menu pane, pushed to the right edge.
			expect(left().firstElementChild).toBe(closer());
			const src = readFileSync('src/lib/components/AppShell.svelte', 'utf8');
			expect(/\.shell\.phone \.phone-close \{([^}]*)\}/.exec(src)?.[1]).toMatch(/align-self:\s*flex-end/);
			await fireEvent.click(closer());
			expect(shell.pane).toBe('main');
			expect(opener().getAttribute('aria-expanded')).toBe('false');
		});

		it('moves focus to the closer when the menu opens, and back to the opener when it closes', async () => {
			render(Shell);
			await screen.findByTestId('shell-show-left');
			await fireEvent.click(opener());
			await waitFor(() => expect(document.activeElement).toBe(closer()));
			await fireEvent.click(closer());
			await waitFor(() => expect(document.activeElement).toBe(opener()));
		});

		it('returns focus to the opener when Escape closes the menu', async () => {
			render(Shell);
			await screen.findByTestId('shell-show-left');
			await fireEvent.click(opener());
			await waitFor(() => expect(document.activeElement).toBe(closer()));
			await fireEvent.keyDown(closer(), { key: 'Escape' });
			expect(shell.pane).toBe('main');
			await waitFor(() => expect(document.activeElement).toBe(opener()));
		});

		it('does not take focus when the shell flips the pane itself', async () => {
			render(Shell);
			await screen.findByTestId('shell-show-left');
			shell.showPane('left');
			await waitFor(() => expect(left().hidden).toBe(false));
			expect(document.activeElement).not.toBe(closer());
		});
	});

	it('follows shell.showPane, which pages use', async () => {
		render(Shell);
		await screen.findByTestId('shell-show-left');
		shell.showPane('left');
		await waitFor(() => expect(left().hidden).toBe(false));
		shell.showPane('main');
		await waitFor(() => expect(mainPane().hidden).toBe(false));
	});

	it('keeps the page mounted while the list shows', async () => {
		render(Shell);
		await screen.findByTestId('shell-show-left');
		const page = within(mainPane()).getByText('The page');
		shell.showPane('left');
		await waitFor(() => expect(mainPane().hidden).toBe(true));
		expect(mainPane().contains(page)).toBe(true);
	});

	it('shows the page a followed link leads to, also when it is the page already open', async () => {
		fakeRoute.reset('https://huddle.test/orgs');
		render(Shell);
		await screen.findByTestId('shell-show-left');
		shell.showPane('left');
		const link = await screen.findByRole('link', { name: 'Organizations' });
		// The router takes the click at the document, after the shell's handler has seen it (a handler on the link itself
		// would run first, and a click a row took for itself is not a visit).
		const route = (e: Event) => e.preventDefault();
		document.addEventListener('click', route);
		try {
			await fireEvent.click(link);
		} finally {
			document.removeEventListener('click', route);
		}
		expect(shell.pane).toBe('main');
	});

	it('stays put when only the query changes, as a filter kept in the URL does', async () => {
		fakeRoute.reset('https://huddle.test/?session=s1');
		render(Shell);
		await screen.findByTestId('shell-show-left');
		shell.showPane('left');
		await fakeRoute.goto('/?session=s1&q=abc');
		await tick();
		await tick();
		expect(shell.pane).toBe('left');
	});

	it('shows the main pane when another session is chosen', async () => {
		fakeRoute.reset('https://huddle.test/?session=s1');
		render(Shell);
		await screen.findByTestId('shell-show-left');
		shell.showPane('left');
		await fakeRoute.goto('/?session=s2');
		await tick();
		await tick();
		expect(shell.pane).toBe('main');
	});

	it('lets a page that chose a pane itself keep it: showPane after the address changed wins', async () => {
		render(Shell);
		await screen.findByTestId('shell-show-left');
		await fakeRoute.goto('/?session=s9');
		shell.showPane('left');
		await tick();
		await tick();
		expect(shell.pane).toBe('left');
	});

	it('shows the main pane when the address changes, as goto does', async () => {
		render(Shell);
		await screen.findByTestId('shell-show-left');
		shell.showPane('left');
		await tick();
		await fakeRoute.goto('/?session=s2');
		await tick();
		expect(shell.pane).toBe('main');
	});

	it('returns to the page on Escape in the left pane, unless something there took the key', async () => {
		render(Shell);
		await screen.findByTestId('shell-show-left');
		shell.showPane('left');
		const link = await screen.findByRole('link', { name: 'Organizations' });
		const taken = new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true });
		taken.preventDefault();
		link.dispatchEvent(taken);
		expect(shell.pane).toBe('left');
		await fireEvent.keyDown(link, { key: 'Escape' });
		expect(shell.pane).toBe('main');
	});

	it('has 44px tap targets: the bar, the close button and the footer', () => {
		const shellCss = readFileSync('src/lib/components/AppShell.svelte', 'utf8');
		expect(shellCss).toMatch(/\.menu-button \{[^}]*min-height: var\(--touch\)/);
		expect(shellCss).toMatch(/\.phone-close \{[^}]*min-height: var\(--touch\)/);
		const footer = readFileSync('src/lib/components/ShellFooter.svelte', 'utf8');
		expect(footer).toMatch(/\.foot-button \{[^}]*min-width: var\(--touch, 44px\)/);
		expect(readFileSync('src/app.css', 'utf8')).toMatch(/--touch: 44px/);
	});

	it('does not leave the rail on a phone, even with the rail stored', async () => {
		localStorage.setItem(SHELL_KEY, JSON.stringify({ width: 420, collapsed: true }));
		render(Shell);
		await screen.findByTestId('shell-show-left');
		expect(screen.queryByTestId('shell-rail')).toBeNull();
		shell.showPane('left');
		expect(await screen.findByTestId('left-body')).toBeTruthy();
	});
});

describe('the shell\'s services', () => {
	it('retries a failed organization fetch on the next navigation, then shows the switcher (IMM-2599)', async () => {
		localStorage.setItem('huddle.organization.u-1', 'o-1');
		api.listOrganizations.mockReset().mockRejectedValue(new Error('503'));
		render(Shell);
		await ready();
		await waitFor(() => expect(orgSelection.failed).toBe(true));
		expect(screen.queryByRole('button', { name: /Acme/ })).toBeNull();
		api.listOrganizations.mockResolvedValue([acme]);
		await fakeRoute.goto('/account');
		expect(await screen.findByRole('button', { name: /Acme/ })).toBeTruthy();
		expect(orgSelection.failed).toBe(false);
		expect(api.listOrganizations).toHaveBeenCalledTimes(2);
	});
});

// The invitation toast (IMM-2609) and the organization notice (IMM-2796) outlived the old menu: the services draw them.
describe('the toasts', () => {
	function liveFeed() {
		const subs = new Set<(r: ListingReason) => void>();
		const feed: ListingFeed = {
			live: () => true,
			subscribe: (onSignal, onLive) => {
				subs.add(onSignal);
				onLive?.(true);
				return () => subs.delete(onSignal);
			}
		};
		setSharedListingFeed(feed);
		return { emit: (r: ListingReason = 'structure') => subs.forEach((f) => f(r)) };
	}

	it('says who invited the user, and View goes home (from another page) where the invitation is answered', async () => {
		localStorage.setItem('huddle.organization.u-1', 'o-1');
		const stream = liveFeed();
		render(Shell);
		await ready();
		await waitFor(() => expect(api.listSessionInvitations).toHaveBeenCalled());
		api.listSessionInvitations.mockResolvedValue([
			{ session_id: 'i-1', title: 'Fresh invite', project: { id: 'p-1', slug: 'web', name: 'Web' }, organization: acme, invited_by: 'u-2', invited_at: '2026-11-20T10:00:00Z', participant_count: 2 }
		]);
		stream.emit();
		const toast = await screen.findByTestId('invitation-toast');
		await waitFor(() => expect(toast.textContent).toContain('invited you to Fresh invite'));
		// The shell's services feed the Sessions entry's badge.
		const named = within(left()).getByRole('link', { name: 'Sessions, 1 invitation' });
		expect(named.getAttribute('href')).toBe('/');
		expect(within(named).getByTestId('invitations-badge').textContent).toBe('1');
		// And on the rail's Sessions glyph.
		shell.collapse();
		const glyph = await within(await screen.findByTestId('shell-rail')).findByRole('link', { name: 'Sessions, 1 invitation' });
		expect(within(glyph).getByTestId('invitations-badge').textContent).toBe('1');
		shell.expand();
		await screen.findByTestId('left-body');
		await fireEvent.click(within(toast).getByRole('button', { name: 'View' }));
		// This test's page is not the home page, so View goes there.
		expect(goto).toHaveBeenCalledWith('/');
		await waitFor(() => expect(toast.textContent).not.toContain('Fresh invite'));
	});

	it('View on the home page brings the list forward and leaves the open session selected', async () => {
		fakeRoute.reset('https://huddle.test/?session=s1');
		viewport(true);
		localStorage.setItem('huddle.organization.u-1', 'o-1');
		const stream = liveFeed();
		render(Shell);
		await ready();
		await waitFor(() => expect(api.listSessionInvitations).toHaveBeenCalled());
		api.listSessionInvitations.mockResolvedValue([
			{ session_id: 'i-1', title: 'Fresh invite', project: { id: 'p-1', slug: 'web', name: 'Web' }, organization: acme, invited_by: 'u-2', invited_at: '2026-11-20T10:00:00Z', participant_count: 2 }
		]);
		stream.emit();
		const toast = await screen.findByTestId('invitation-toast');
		expect(shell.pane).toBe('main');
		await fireEvent.click(within(toast).getByRole('button', { name: 'View' }));
		expect(shell.pane).toBe('left');
		expect(goto).not.toHaveBeenCalled();
		expect(fakeRoute.href).toBe('https://huddle.test/?session=s1');
	});

	it('shows the organization notice and closes it', async () => {
		render(Shell);
		await ready();
		orgNotice.show('Switched to Acme');
		const toast = await screen.findByTestId('org-toast');
		expect(toast.textContent).toContain('Switched to Acme');
		await fireEvent.click(within(toast).getByRole('button', { name: 'Close the notice' }));
		expect(screen.queryByTestId('org-toast')).toBeNull();
	});
});

describe('why there is no user (a page waiting on the organizations reads it)', () => {
	it('is signed-out when /me says nobody, me-failed when /me fails, and cleared once the organizations load', async () => {
		api.getMe.mockResolvedValue(null);
		render(Shell);
		await waitFor(() => expect(orgSelection.noUser).toBe('signed-out'));
		cleanup();
		orgSelection.clear();
		api.getMe.mockRejectedValue(new Error('503'));
		render(Shell);
		await waitFor(() => expect(orgSelection.noUser).toBe('me-failed'));
		cleanup();
		orgSelection.markSignedOut();
		api.getMe.mockReset().mockResolvedValue(me());
		render(Shell);
		await waitFor(() => expect(orgSelection.loaded).toBe(true));
		expect(orgSelection.noUser).toBeNull();
	});
});
