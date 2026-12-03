import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { getMySettings, patchMySettings, type DisplaySettings } from '$lib/api';
import StreamFilters from './StreamFilters.svelte';

// IMM-2927: the Timestamps switch is a server-side display setting (the same store as the other Show switches),
// so it is read on load, saved with a PATCH, and survives a reload.

vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	getMySettings: vi.fn(),
	patchMySettings: vi.fn()
}));

const stored = (timestamps: boolean): DisplaySettings => ({ messages: true, thoughts: true, tool_uses: true, hooks: false, timestamps });
const box = () => screen.getByRole('checkbox', { name: 'Timestamps' }) as HTMLInputElement;

afterEach(() => {
	cleanup();
	vi.resetAllMocks();
});

describe('the Timestamps switch (IMM-2927)', () => {
	it('is off for a user who has never chosen', async () => {
		vi.mocked(getMySettings).mockResolvedValue({ display: stored(false), theme: 'system', palette: 'soft', updated_at: null } as never);
		render(StreamFilters, { display: null });
		await waitFor(() => expect(getMySettings).toHaveBeenCalled());
		expect(box().checked).toBe(false);
	});

	it('turning it on saves the choice with a PATCH of that one field and shows it checked', async () => {
		vi.mocked(getMySettings).mockResolvedValue({ display: stored(false), theme: 'system', palette: 'soft', updated_at: null } as never);
		vi.mocked(patchMySettings).mockResolvedValue({ display: stored(true), theme: 'system', palette: 'soft', updated_at: '2026-12-01T00:00:00Z' } as never);
		render(StreamFilters, { display: null });
		await waitFor(() => expect(getMySettings).toHaveBeenCalled());
		await fireEvent.click(box());
		await waitFor(() => expect(patchMySettings).toHaveBeenCalledWith(undefined, { display: { timestamps: true } }));
		await waitFor(() => expect(box().checked).toBe(true));
	});

	it('a saved choice survives a reload: a fresh mount reads it back on', async () => {
		vi.mocked(getMySettings).mockResolvedValue({ display: stored(true), theme: 'system', palette: 'soft', updated_at: '2026-12-01T00:00:00Z' } as never);
		render(StreamFilters, { display: null });
		await waitFor(() => expect(box().checked).toBe(true));
	});

	it('a settings read that fails leaves it hidden, with the failure said', async () => {
		vi.mocked(getMySettings).mockRejectedValue(new Error('network down'));
		render(StreamFilters, { display: null });
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('defaults are shown'));
		expect(box().checked).toBe(false);
	});
});
