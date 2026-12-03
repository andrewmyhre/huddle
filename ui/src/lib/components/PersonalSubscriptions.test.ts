import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import PersonalSubscriptions from './PersonalSubscriptions.svelte';
import { ApiError } from '$lib/api';
import {
	deleteSubscription,
	listSubscriptions,
	logoutSubscription,
	patchSubscription,
	type ClaudeSubscription
} from '$lib/api/subscriptions';

vi.mock('$lib/api/subscriptions', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listSubscriptions: vi.fn(),
		patchSubscription: vi.fn(),
		deleteSubscription: vi.fn(),
		logoutSubscription: vi.fn(),
		createSubscription: vi.fn(),
		startSubscriptionLogin: vi.fn(),
		cancelSubscriptionLogin: vi.fn()
	};
});

const base = {
	account_email: null,
	account_org: null,
	created_at: '2026-12-01T00:00:00Z',
	is_default: false,
	last_login_at: null,
	last_used_at: null,
	login_error_at: null,
	login_started_at: null
};
const work = { ...base, id: 'a', name: 'Work', status: 'active', is_default: true, account_email: 'me@work.example', account_org: 'Acme' } as ClaudeSubscription;
const spare = { ...base, id: 'b', name: null, status: 'pending_login' } as ClaudeSubscription;
const out = { ...base, id: 'c', name: 'Old', status: 'signed_out' } as ClaudeSubscription;
const bad = { ...base, id: 'd', name: 'Broken', status: 'error' } as ClaudeSubscription;

const list = vi.mocked(listSubscriptions);
const patch = vi.mocked(patchSubscription);
const del = vi.mocked(deleteSubscription);
const logout = vi.mocked(logoutSubscription);

function row(name: string): HTMLElement {
	return screen.getByText(name).closest('li') as HTMLElement;
}

beforeEach(() => {
	vi.clearAllMocks();
	list.mockResolvedValue([work, spare, out, bad]);
});

describe('Account > Subscriptions (IMM-2957)', () => {
	it('says Private to you and lists each subscription with name, account, status and default', async () => {
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		expect(screen.getByText('Private to you')).toBeTruthy();
		const w = row('Work');
		expect(within(w).getByText(/Signed in/)).toBeTruthy();
		expect(within(w).getByText('Default')).toBeTruthy();
		expect(within(w).getByText('me@work.example · Acme')).toBeTruthy();
		expect(within(row('Unnamed subscription')).getByText(/Not signed in yet/)).toBeTruthy();
		expect(within(row('Old')).getByText(/Signed out/)).toBeTruthy();
		expect(within(row('Broken')).getByText(/Sign-in failed/)).toBeTruthy();
		expect(screen.queryAllByText('Default')).toHaveLength(1);
	});

	it('offers the actions each state allows', async () => {
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		const names = (li: HTMLElement) => within(li).getAllByRole('button').map((b) => b.textContent);
		expect(names(row('Work'))).toEqual(['Sign in again', 'Rename', 'Sign out', 'Delete']);
		expect(names(row('Old'))).toEqual(['Sign in', 'Make default', 'Rename', 'Delete']);
	});

	it('says there are none, and reports a failed load', async () => {
		list.mockResolvedValueOnce([]);
		const { unmount } = render(PersonalSubscriptions);
		expect(await screen.findByText('No subscriptions yet.')).toBeTruthy();
		unmount();
		list.mockRejectedValueOnce(new Error('x'));
		render(PersonalSubscriptions);
		expect((await screen.findByRole('alert')).textContent).toBe('Could not load subscriptions. Please try again.');
	});

	it('makes one the default and reloads', async () => {
		patch.mockResolvedValue(old());
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		await fireEvent.click(within(row('Old')).getByRole('button', { name: 'Make default' }));
		await waitFor(() => expect(patch).toHaveBeenCalledWith(undefined, 'c', { is_default: true }));
		await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
	});

	it('renames with the trimmed value, and an empty one clears the name', async () => {
		patch.mockResolvedValue(old());
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		await fireEvent.click(within(row('Work')).getByRole('button', { name: 'Rename' }));
		const input = screen.getByLabelText('Name (empty clears it)') as HTMLInputElement;
		expect(input.value).toBe('Work');
		await fireEvent.input(input, { target: { value: ' Main ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patch).toHaveBeenCalledWith(undefined, 'a', { name: 'Main' }));
		await fireEvent.click(within(row('Work')).getByRole('button', { name: 'Rename' }));
		await fireEvent.input(screen.getByLabelText('Name (empty clears it)'), { target: { value: '' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patch).toHaveBeenLastCalledWith(undefined, 'a', { name: '' }));
	});

	it('shows the server reason when a rename is refused', async () => {
		patch.mockRejectedValue(new ApiError(409, 'x', { detail: 'you already have a subscription named that' } as never));
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		await fireEvent.click(within(row('Work')).getByRole('button', { name: 'Rename' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((await screen.findByRole('alert')).textContent).toBe('you already have a subscription named that');
	});

	it('asks before signing out and before deleting, and cancel does nothing', async () => {
		logout.mockResolvedValue({ status: 'signed_out', account_email: '', account_org: '' });
		del.mockResolvedValue(undefined);
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		await fireEvent.click(within(row('Work')).getByRole('button', { name: 'Sign out' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Cancel' }));
		expect(logout).not.toHaveBeenCalled();
		await fireEvent.click(within(row('Work')).getByRole('button', { name: 'Sign out' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Sign out' }));
		await waitFor(() => expect(logout).toHaveBeenCalledWith(undefined, 'a'));
		await fireEvent.click(within(row('Old')).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(del).not.toHaveBeenCalled();
		await fireEvent.click(within(row('Old')).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(del).toHaveBeenCalledWith(undefined, 'c'));
	});

	it('opens the sign-in dialog to add, and to sign in again on an existing one', async () => {
		render(PersonalSubscriptions);
		await screen.findByText('Work');
		await fireEvent.click(screen.getByRole('button', { name: 'Add Claude subscription' }));
		expect(screen.getByRole('alertdialog', { name: 'Add Claude subscription' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		await fireEvent.click(within(row('Old')).getByRole('button', { name: 'Sign in' }));
		expect(screen.getByRole('alertdialog', { name: 'Sign in with Claude again' })).toBeTruthy();
		expect(screen.queryByLabelText('Name (optional)')).toBeNull();
	});

	function old() {
		return out;
	}
});
