import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, fireEvent } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import Page from './+page.svelte';
import { listMcpServers } from '$lib/api/personalMcp';
import { listPersonalTokens, getMe } from '$lib/api';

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
	return { ...actual, listPersonalTokens: vi.fn(), getMe: vi.fn() };
});

beforeEach(() => {
	vi.clearAllMocks();
	vi.mocked(listPersonalTokens).mockResolvedValue([]);
	vi.mocked(getMe).mockResolvedValue({ id: 'g-1234', name: 'Robin', email: 'r@x', avatar: '', roles: [], multiple_organizations: false } as never);
	state.search = '';
	vi.mocked(listMcpServers).mockResolvedValue([]);
});

describe('/account user id (IMM-3063)', () => {
	it('shows the signed-in id as a labelled code element', async () => {
		render(Page);
		const code = await screen.findByText('g-1234');
		expect(code.tagName).toBe('CODE');
		expect(screen.getByLabelText('User id').textContent).toBe('g-1234');
	});

	it('Copy writes the id to the clipboard', async () => {
		const writeText = vi.fn(async () => {});
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		render(Page);
		await screen.findByText('g-1234');
		await fireEvent.click(screen.getByRole('button', { name: 'Copy user id' }));
		expect(writeText).toHaveBeenCalledWith('g-1234');
		expect((await screen.findByRole('status')).textContent).toBe('Copied');
	});

	it('a refused clipboard selects the id instead', async () => {
		Object.defineProperty(navigator, 'clipboard', { value: { writeText: vi.fn(async () => { throw new Error('no'); }) }, configurable: true });
		render(Page);
		await screen.findByText('g-1234');
		await fireEvent.click(screen.getByRole('button', { name: 'Copy user id' }));
		await waitFor(() => expect(window.getSelection()?.toString()).toBe('g-1234'));
		expect(screen.getByRole('status').textContent).toMatch(/Could not copy/);
	});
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
