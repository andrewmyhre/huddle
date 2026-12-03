import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { render, screen, fireEvent, within, cleanup, waitFor } from '@testing-library/svelte';
import SessionsList from './SessionsList.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import { ApiError, deleteSession, deleteSessions, type ActivitySession } from '$lib/api';

// Delete queued (IMM-2449), now offered by the sessions pane's list (IMM-2947): shown for a project only when the
// caller may delete there and the project has queued sessions among the rows; a confirmation with the count; the call clears the
// project's queue and the page is told to read again.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, deleteSessions: vi.fn(), deleteSession: vi.fn(), listUsers: vi.fn(async () => []) };
});
const deleteMock = deleteSessions as ReturnType<typeof vi.fn>;
const deleteOneMock = deleteSession as ReturnType<typeof vi.fn>;

const controller = { loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
/** The pane's list over `sessions`, with the props Delete queued reads. */
const renderList = (extra: Record<string, unknown> = {}) => render(SessionsList, { controller, rows: sessions, loaded: true, invites: [], onjoined: () => {}, ...extra });
const org = { id: 'o', slug: 'acme', name: 'Acme' };
const project = { id: 'p', slug: 'acme-app', name: 'acme-app' };
const other = { id: 'q', slug: 'other', name: 'other' };

function session(id: string, status: ActivitySession['status'], p = project): ActivitySession {
	return {
		id,
		organization: org,
		project: p,
		title: id,
		status,
		state: status,
		waiting: false,
		attention: false,
		lost: false,
		detail: '',
		provider_name: 'Anthropic',
		model: 'm',
		created_by: 'token:acme-app',
		created_at: '2026-11-19T11:00:00Z',
		updated_at: '2026-11-19T11:00:00Z',
		state_since: '2026-11-19T11:00:00Z',
		sub_agents: []
	};
}

// `other` has a running and an idle session and nothing queued; `project` has two queued (one strip entry for both).
const sessions = [session('a', 'queued'), session('b', 'queued'), session('c', 'running'), session('d', 'running', other), session('e', 'idle', other)];

beforeEach(() => {
	vi.stubGlobal('matchMedia', (q: string) => ({ matches: false, media: q, addEventListener: () => {}, removeEventListener: () => {} }));
});
afterEach(() => {
	cleanup();
	vi.clearAllMocks();
	vi.unstubAllGlobals();
});

function section(name: string) {
	return within(screen.getByTestId('queued-strip')).getByText(name).closest('li') as HTMLElement;
}

/** A bulk answer: the dry run's when dry_run is asked, else the delete's. */
function answering(matched: number, out: Partial<{ deleted: number; skipped: number; stopped_ids: string[]; has_more: boolean }> = {}) {
	deleteMock.mockImplementation(async (_c, _p, _s, opts: { dryRun?: boolean; limit?: number } = {}) =>
		opts.dryRun
			? { matched, deleted: 0, skipped: 0, stopped_ids: [], has_more: matched > (opts.limit ?? 100) }
			: { matched, deleted: Math.min(matched, opts.limit ?? 100), skipped: 0, stopped_ids: [], has_more: matched > (opts.limit ?? 100), ...out }
	);
}

describe('Delete queued (IMM-2449)', () => {
	it('shows only where the caller may delete and the project has queued sessions', () => {
		renderList({ canDelete: (p: string) => p === 'p' || p === 'q' });
		expect(within(section('acme-app')).getByRole('button', { name: 'Delete queued' })).toBeTruthy();
		// `other` has no queued session among the rows, so it is not in the strip at all.
		expect(within(screen.getByTestId('queued-strip')).queryByText('other')).toBeNull();
		cleanup();
		renderList({ canDelete: () => false });
		expect(screen.queryByRole('button', { name: /Delete queued/ })).toBeNull();
		cleanup();
		renderList();
		expect(screen.queryByRole('button', { name: /Delete queued/ })).toBeNull();
	});

	it("names the server's count, not the page's, and deletes exactly that many", async () => {
		// The page shows 2 queued; the project has 7.
		answering(7);
		const ondeleted = vi.fn();
		renderList({ canDelete: () => true, ondeleted });
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Delete queued sessions?' });
		expect(deleteMock).toHaveBeenCalledTimes(1);
		expect(deleteMock).toHaveBeenLastCalledWith(undefined, 'p', ['queued'], { dryRun: true, limit: 100 });
		expect(dialog.textContent).toContain('Delete 7 queued sessions in acme-app?');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete 7 queued sessions' }));
		await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Deleted 7 queued sessions.'));
		// The delete is limited to the number named.
		expect(deleteMock).toHaveBeenLastCalledWith(undefined, 'p', ['queued'], { limit: 7 });
		expect(ondeleted).toHaveBeenCalledTimes(1);
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('past the bound says the oldest 100 of how many, and that more remain', async () => {
		answering(140);
		renderList({ canDelete: () => true });
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		const dialog = await screen.findByRole('alertdialog');
		expect(dialog.textContent).toContain('Delete the oldest 100 of 140 queued sessions in acme-app?');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete 100 queued sessions' }));
		await waitFor(() => expect(screen.getByRole('status').textContent).toContain('Deleted 100 queued sessions.'));
		expect(deleteMock).toHaveBeenLastCalledWith(undefined, 'p', ['queued'], { limit: 100 });
		expect(screen.getByRole('status').textContent).toContain('More are queued');
	});

	it('says what was left in place, and deletes the ones it stopped by id', async () => {
		answering(4, { deleted: 2, skipped: 2, stopped_ids: ['s-1'] });
		deleteOneMock.mockResolvedValue(undefined);
		const ondeleted = vi.fn();
		renderList({ canDelete: () => true, ondeleted });
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete 4 queued sessions' }));
		await waitFor(() => expect(screen.getByRole('status').textContent).toContain('Deleted 2 queued sessions.'));
		const status = screen.getByRole('status').textContent ?? '';
		expect(status).toContain('1 could not be deleted yet (in flight on another server');
		expect(status).toContain('1 session stopped but not deleted in time');
		await fireEvent.click(screen.getByRole('button', { name: 'Delete the 1 stopped session' }));
		await waitFor(() => expect(screen.getByRole('status').textContent).toBe('Deleted 1 stopped session.'));
		expect(deleteOneMock).toHaveBeenCalledWith(undefined, 'p', 's-1');
		expect(screen.queryByRole('button', { name: /stopped session/ })).toBeNull();
		expect(ondeleted).toHaveBeenCalledTimes(2);
	});

	it('with nothing queued now says so and asks nothing', async () => {
		answering(0);
		renderList({ canDelete: () => true });
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		await waitFor(() => expect(screen.getByRole('status').textContent).toBe('No sessions are queued in acme-app now.'));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteMock).toHaveBeenCalledTimes(1);
	});

	it('Cancel deletes nothing, and a 403 says why', async () => {
		answering(2);
		renderList({ canDelete: () => true });
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		await fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteMock).toHaveBeenCalledTimes(1);
		expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Delete queued' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		await fireEvent.keyDown(await screen.findByRole('alertdialog'), { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		// Two dry runs, and no delete (a delete would carry no dryRun).
		expect(deleteMock.mock.calls.every((c) => (c[3] as { dryRun?: boolean }).dryRun === true)).toBe(true);
		deleteMock.mockRejectedValue(new ApiError(403, 'DELETE /api/v1/projects/p/sessions'));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete queued' }));
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('You do not have permission'));
	});
});
