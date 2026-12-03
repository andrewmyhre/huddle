import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, within, waitFor } from '@testing-library/svelte';

vi.mock('$app/navigation', () => ({ goto: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({ ...((await importOriginal()) as object), getMe: vi.fn() }));

import Host from '$lib/testing/PaneOutlet.svelte';
import Probe from '$lib/testing/ProjectsMenuProbe.svelte';
import { getMe } from '$lib/api';
import { leftPane } from '$lib/leftPane.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import { acme, acmeOwner } from '$lib/testing/orgFixtures';

beforeEach(() => {
	leftPane.clear();
	orgSelection.clear();
	vi.mocked(getMe).mockReset().mockResolvedValue(acmeOwner);
});
afterEach(cleanup);

describe('the project pages in the Organizations section (IMM-2941)', () => {
	it('show the selected organization\'s menu with Projects the open entry', async () => {
		orgSelection.load('u-1', [acme]);
		render(Host, { layout: Probe, children: (() => {}) as never });
		const menu = await screen.findByRole('navigation', { name: 'Organization sections' });
		await waitFor(() => expect(within(menu).getAllByRole('link').length).toBeGreaterThan(2));
		expect(within(menu).getAllByRole('link').filter((a) => a.getAttribute('aria-current') === 'page').map((a) => a.textContent)).toEqual(['Projects']);
		expect(within(menu).getByRole('link', { name: 'Projects' }).getAttribute('href')).toBe('/orgs/acme/projects');
		expect(within(menu).getByRole('button', { name: /Back/ })).toBeTruthy();
	});

	it('show no menu without a selected organization, so the default navigation stays', () => {
		render(Host, { layout: Probe, children: (() => {}) as never });
		expect(screen.queryByRole('navigation', { name: 'Organization sections' })).toBeNull();
		expect(leftPane.current).toBeNull();
	});

	it('is still a menu of Details and Projects when /me cannot be read', async () => {
		vi.mocked(getMe).mockRejectedValue(new Error('503'));
		orgSelection.load('u-1', [acme]);
		render(Host, { layout: Probe, children: (() => {}) as never });
		const menu = await screen.findByRole('navigation', { name: 'Organization sections' });
		expect(within(menu).getAllByRole('link').map((a) => a.textContent)).toEqual(['Details', 'Projects']);
	});
});
