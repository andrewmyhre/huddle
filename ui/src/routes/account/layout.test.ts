import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';

const route = vi.hoisted(() => ({ page: { url: new URL('https://huddle.test/account') } }));
vi.mock('$app/state', () => route);
const nav = vi.hoisted(() => ({ goto: vi.fn() }));
vi.mock('$app/navigation', () => nav);

import Layout from './+layout.svelte';
import Host from '$lib/testing/PaneOutlet.svelte';
import { leftPane } from '$lib/leftPane.svelte';

const child = createRawSnippet(() => ({ render: () => '<p>the page</p>' }));

beforeEach(() => {
	leftPane.clear();
	nav.goto.mockReset();
	route.page.url = new URL('https://huddle.test/account');
});
afterEach(cleanup);

const menu = () => screen.getByRole('navigation', { name: 'Account sections' });

describe('the Account layout (IMM-2941)', () => {
	it('shows the page and, in the left pane, Back above Connections, Subscriptions, Tokens, Appearance and Activity', () => {
		render(Host, { layout: Layout, children: child });
		expect(screen.getByText('the page')).toBeTruthy();
		expect(within(menu()).getByRole('button', { name: /Back/ })).toBeTruthy();
		expect(within(menu()).getAllByRole('link').map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
			['Connections', '/account'],
			['Subscriptions', '/account/subscriptions'],
			['Tokens', '/account/tokens'],
			['Appearance', '/account/appearance'],
			['Activity', '/']
		]);
	});

	it('marks the entry the path names', () => {
		route.page.url = new URL('https://huddle.test/account/appearance');
		render(Host, { layout: Layout, children: child });
		expect(within(menu()).getAllByRole('link').filter((a) => a.getAttribute('aria-current') === 'page').map((a) => a.textContent)).toEqual(['Appearance']);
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
