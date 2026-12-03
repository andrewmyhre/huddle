import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import Page from './+page.svelte';
import { listSubscriptions } from '$lib/api/subscriptions';
import { getMySettings } from '$lib/api';

vi.mock('$lib/api/subscriptions', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listSubscriptions: vi.fn() };
});
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMySettings: vi.fn(), patchMySettings: vi.fn() };
});

beforeEach(() => {
	vi.mocked(listSubscriptions).mockReset().mockResolvedValue([]);
	vi.mocked(getMySettings).mockReset().mockResolvedValue({ launch_on_subscription: false } as never);
});

describe('/account/subscriptions (IMM-2957)', () => {
	it('has the Subscriptions section and the Add button', async () => {
		render(Page);
		expect(screen.getByRole('heading', { level: 1, name: 'Account' })).toBeTruthy();
		expect(await screen.findByRole('heading', { name: 'Subscriptions' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Add Claude subscription' })).toBeTruthy();
		expect(listSubscriptions).toHaveBeenCalled();
		expect(await screen.findByLabelText('Launch my sessions on my subscription by default')).toBeTruthy();
	});
});
