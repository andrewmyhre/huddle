// The root layout loads the user's theme on every page (IMM-2710), so a change made on another device shows on the next load.
import { describe, it, expect, vi, afterEach } from 'vitest';
import { render, cleanup, waitFor } from '@testing-library/svelte';
import Layout from '../routes/+layout.svelte';
import { getMySettings } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMySettings: vi.fn(async () => ({ theme: 'dark' })), getMe: vi.fn(async () => null), listOrganizations: vi.fn(async () => []) };
});
afterEach(() => {
	cleanup();
	document.documentElement.removeAttribute('data-theme');
});

describe('+layout.svelte theme', () => {
	it('reads the stored theme and applies it', async () => {
		const snippet = (() => {}) as never;
		render(Layout, { children: snippet });
		await waitFor(() => expect(vi.mocked(getMySettings)).toHaveBeenCalled());
		await waitFor(() => expect(document.documentElement.getAttribute('data-theme')).toBe('dark'));
	});
});
