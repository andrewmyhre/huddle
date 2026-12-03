import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import Page from './+page.svelte';
import { listMcpServers } from '$lib/api/personalMcp';
import { listPersonalTokens } from '$lib/api';

const state = vi.hoisted(() => ({ search: '' }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$app/state', () => ({
	page: {
		get url() {
			return new URL('http://x/account' + state.search);
		}
	}
}));
vi.mock('$lib/api/personalMcp', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listMcpServers: vi.fn() };
});

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listPersonalTokens: vi.fn() };
});

beforeEach(() => {
	vi.clearAllMocks();
	vi.mocked(listPersonalTokens).mockResolvedValue([]);
	state.search = '';
	vi.mocked(listMcpServers).mockResolvedValue([]);
});

describe('/account (IMM-2750)', () => {
	it('has a heading and the Connections section', async () => {
		render(Page);
		expect(screen.getByRole('heading', { level: 1, name: 'Account' })).toBeTruthy();
		expect(await screen.findByRole('heading', { name: 'Connections' })).toBeTruthy();
	});

	it('is Connections only: the tokens are their own page now (IMM-2941)', async () => {
		render(Page);
		await screen.findByRole('heading', { name: 'Connections' });
		expect(screen.queryByRole('heading', { name: 'Tokens' })).toBeNull();
		expect(listPersonalTokens).not.toHaveBeenCalled();
	});

	it('shows where a personal sign-in ended and then drops it from the address', async () => {
		state.search = '?mcp_result=connected&mcp_server=my_wiki';
		render(Page);
		expect(await screen.findByText(/Connected my_wiki\./)).toBeTruthy();
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/account', { replaceState: true }));
	});
});
