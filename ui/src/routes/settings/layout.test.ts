import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';

const route = vi.hoisted(() => ({ page: { params: {} as { tab?: string } } }));
vi.mock('$app/state', () => route);
const nav = vi.hoisted(() => ({ goto: vi.fn() }));
vi.mock('$app/navigation', () => nav);
vi.mock('$lib/api', async (importOriginal) => ({ ...((await importOriginal()) as object), getMe: vi.fn() }));

import Layout from './+layout.svelte';
import Host from '$lib/testing/PaneOutlet.svelte';
import { getMe } from '$lib/api';
import { leftPane } from '$lib/leftPane.svelte';
import { user } from '$lib/testing/orgFixtures';

const globalAdmin = user([{ role: 'Admin', domain: 'global' }]);
const child = createRawSnippet(() => ({ render: () => '<p>the page</p>' }));

beforeEach(() => {
	leftPane.clear();
	route.page.params = {};
	nav.goto.mockReset();
	vi.mocked(getMe).mockReset().mockResolvedValue(globalAdmin);
});
afterEach(cleanup);

const menu = () => screen.getByRole('navigation', { name: 'Settings sections' });
const names = () => within(menu()).getAllByRole('link').map((a) => a.textContent);

describe('the Settings layout (IMM-2941)', () => {
	it('shows the page and, in the left pane, the Settings menu with Back above it', async () => {
		render(Host, { layout: Layout, children: child });
		expect(screen.getByText('the page')).toBeTruthy();
		expect(await within(menu()).findByRole('link', { name: 'Tokens' })).toBeTruthy();
		expect(within(menu()).getByRole('button', { name: /Back/ })).toBeTruthy();
		expect(names()).toEqual(['Organizations', 'Users', 'Images', 'MCP Servers', 'Skills', 'Providers', 'Integrations', 'Tokens', 'Profiles', 'Permissions', 'Directory', 'Protected namespaces', 'Activity']);
	});

	it('marks Organizations for the bare address and the section the path names otherwise', async () => {
		const cur = () => within(menu()).getAllByRole('link').filter((a) => a.getAttribute('aria-current') === 'page').map((a) => a.textContent);
		render(Host, { layout: Layout, children: child });
		expect(cur()).toEqual(['Organizations']);
		cleanup();
		route.page.params = { tab: 'mcp-servers' };
		render(Host, { layout: Layout, children: child });
		expect(cur()).toEqual(['MCP Servers']);
	});

	it('leaves Tokens out for a caller who may not manage install tokens, and when /me fails', async () => {
		vi.mocked(getMe).mockResolvedValue(user([{ role: 'Organization Admin', domain: 'org:o1' }]));
		render(Host, { layout: Layout, children: child });
		await vi.waitFor(() => expect(getMe).toHaveBeenCalled());
		await Promise.resolve();
		expect(names()).not.toContain('Tokens');
		cleanup();
		vi.mocked(getMe).mockRejectedValue(new Error('503'));
		render(Host, { layout: Layout, children: child });
		await vi.waitFor(() => expect(getMe).toHaveBeenCalledTimes(2));
		expect(names()).not.toContain('Tokens');
		expect(names()).toContain('Users');
	});

	it('registers as a section menu, so a page that registers its own list wins over it', () => {
		render(Host, { layout: Layout, children: child });
		expect(leftPane.current?.level).toBe('section');
	});

	it('goes back to Sessions on Back and on Escape', async () => {
		render(Host, { layout: Layout, children: child });
		await fireEvent.click(within(menu()).getByRole('button', { name: /Back/ }));
		expect(nav.goto).toHaveBeenLastCalledWith('/');
		nav.goto.mockClear();
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
		expect(nav.goto).toHaveBeenCalledWith('/');
	});
});
