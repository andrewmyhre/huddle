import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import Page from './+page.svelte';
import { listPersonalTokens } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listPersonalTokens: vi.fn() };
});

beforeEach(() => {
	vi.mocked(listPersonalTokens).mockReset().mockResolvedValue([]);
});

describe('/account/tokens (IMM-2871, IMM-2941)', () => {
	it('has the Tokens section and the form that creates a personal token', async () => {
		render(Page);
		expect(screen.getByRole('heading', { level: 1, name: 'Account' })).toBeTruthy();
		expect(await screen.findByRole('heading', { name: 'Tokens' })).toBeTruthy();
		expect(screen.getByRole('form', { name: 'Create a personal token' })).toBeTruthy();
		expect(listPersonalTokens).toHaveBeenCalled();
	});
});
