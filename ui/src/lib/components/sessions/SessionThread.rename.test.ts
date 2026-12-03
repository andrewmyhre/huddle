import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import type { Session } from '$lib/api';
import { ApiError } from '$lib/api';
import { newConv } from './sessionState';
import { SessionController } from './sessionController.svelte';
import SessionTitle from './SessionTitle.svelte';

const renameSession = vi.hoisted(() => vi.fn());
vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, renameSession, listSessionPage: vi.fn(), listProjectProviders: vi.fn(), getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn() };
});

// IMM-2610: what a rename does to the open session.

const conv = { id: 'c-1', created_by: 'me-1', title: 'My session', status: 'idle', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;

// The title lives in the page bar (IMM-2668), which hands it the controller's rename; who may rename is decided by the page
// (dashboard.test.ts), so it is a prop here.
function open(props: { canRename?: boolean } = { canRename: true }) {
	const ctrl = new SessionController('p');
	ctrl.session = newConv(conv) as never;
	render(SessionTitle, { title: conv.title, canRename: !!props.canRename, save: ctrl.rename });
	return ctrl;
}

afterEach(() => {
	cleanup();
	renameSession.mockReset();
});

const pencil = () => screen.queryByRole('button', { name: /^Rename session/ });

describe('renaming the open session (IMM-2610)', () => {
	it('shows the new title at once, and tells the page', async () => {
		renameSession.mockResolvedValue({ ...conv, title: 'Renamed' });
		const ctrl = open();
		const renamed = vi.fn();
		ctrl.onRenamed = renamed;
		await fireEvent.click(pencil()!);
		const field = screen.getByRole('textbox', { name: 'Session title' });
		await fireEvent.input(field, { target: { value: 'Renamed' } });
		await fireEvent.keyDown(field, { key: 'Enter' });
		await waitFor(() => expect(renameSession).toHaveBeenCalled());
		expect(renameSession).toHaveBeenCalledWith(undefined, 'p', 'c-1', 'Renamed');
		expect(ctrl.session?.session.title).toBe('Renamed');
		expect(renamed).toHaveBeenCalledOnce();
		ctrl.destroy();
	});

	it('keeps the old title and says why when the server refuses', async () => {
		renameSession.mockRejectedValue(new ApiError(403, 'PATCH x'));
		const ctrl = open();
		const renamed = vi.fn();
		ctrl.onRenamed = renamed;
		await fireEvent.click(pencil()!);
		const field = screen.getByRole('textbox', { name: 'Session title' });
		await fireEvent.input(field, { target: { value: 'Renamed' } });
		await fireEvent.keyDown(field, { key: 'Enter' });
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to do that.');
		expect(ctrl.session?.session.title).toBe('My session');
		expect(renamed).not.toHaveBeenCalled();
		ctrl.destroy();
	});
});
