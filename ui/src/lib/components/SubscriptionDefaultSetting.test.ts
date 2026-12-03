import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { cleanup, render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import SubscriptionDefaultSetting from './SubscriptionDefaultSetting.svelte';
import { ApiError, getMySettings, patchMySettings } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMySettings: vi.fn(), patchMySettings: vi.fn() };
});

// The personal default switch (IMM-2959).

const get = vi.mocked(getMySettings);
const patch = vi.mocked(patchMySettings);
const LABEL = 'Launch my sessions on my subscription by default';
const box = () => screen.getByLabelText(LABEL) as HTMLInputElement;

beforeEach(() => {
	get.mockReset().mockResolvedValue({ launch_on_subscription: false } as never);
	patch.mockReset();
});
afterEach(cleanup);

describe('Launch my sessions on my subscription by default', () => {
	it('shows the stored value, off for a user who never chose', async () => {
		render(SubscriptionDefaultSetting);
		await waitFor(() => expect(box().disabled).toBe(false));
		expect(box().checked).toBe(false);
	});

	it('shows it on when it is stored on', async () => {
		get.mockResolvedValue({ launch_on_subscription: true } as never);
		render(SubscriptionDefaultSetting);
		await waitFor(() => expect(box().checked).toBe(true));
	});

	it('saves exactly that field on a change, and shows what the server stored', async () => {
		patch.mockResolvedValue({ launch_on_subscription: true } as never);
		render(SubscriptionDefaultSetting);
		await waitFor(() => expect(box().disabled).toBe(false));
		await fireEvent.click(box());
		expect(patch).toHaveBeenCalledWith(undefined, { launch_on_subscription: true });
		await waitFor(() => expect(box().checked).toBe(true));
	});

	it('shows the stored value again and says so when the save fails', async () => {
		patch.mockRejectedValue(new ApiError(500, 'PATCH'));
		render(SubscriptionDefaultSetting);
		await waitFor(() => expect(box().disabled).toBe(false));
		await fireEvent.click(box());
		expect((await screen.findByRole('alert')).textContent).toContain('Could not save');
		expect(box().checked).toBe(false);
	});

	it('stays disabled and says so when the setting cannot be read', async () => {
		get.mockRejectedValue(new ApiError(500, 'GET'));
		render(SubscriptionDefaultSetting);
		expect((await screen.findByRole('alert')).textContent).toContain('Could not load');
		expect(box().disabled).toBe(true);
	});
});
