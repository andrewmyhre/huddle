import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { ApiError, restartSession, stopSession, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv, restartBlocker, stopBlocker } from './sessionState';
import ContextDialog from './ContextDialog.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, restartSession: vi.fn(), stopSession: vi.fn() };
});

const restartMock = restartSession as ReturnType<typeof vi.fn>;
const stopMock = stopSession as ReturnType<typeof vi.fn>;

function conv(status: string, extra: Partial<Session> = {}): Session {
	return { id: 'c1', title: 'My session', status, provider_name: 'P', model: 'm', permission_mode: 'ask', updated_at: '2026-01-01T00:00:00Z', ...extra } as unknown as Session;
}

function open(c: Session, view: unknown = null, messages: unknown[] = []) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv(c);
	ctrl.session.view = view as never;
	ctrl.session.messages = messages as never;
	return ctrl;
}

const liveView = { roots: [], lost: false };
const show = (ctrl: SessionController) => render(ContextDialog, { open: true, ctrl, s: ctrl.session! });

beforeEach(() => {
	restartMock.mockReset();
	stopMock.mockReset();
});
afterEach(() => cleanup());

describe('Restart and Stop in the context dialog (IMM-2910)', () => {
	it('both are offered for a live idle session, with and without settings_changed', () => {
		for (const changed of [false, true]) {
			const ctrl = open(conv('idle', { settings_changed: changed }), liveView);
			show(ctrl);
			expect(screen.getByTestId('restart-button').hasAttribute('disabled')).toBe(false);
			expect(screen.getByRole('button', { name: 'Stop My session' }).hasAttribute('disabled')).toBe(false);
			expect(screen.queryByTestId('restart-blocker')).toBeNull();
			expect(screen.queryByTestId('stop-blocker')).toBeNull();
			cleanup();
		}
	});

	it('Restart on an idle session sends one request and applies the answer', async () => {
		restartMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = open(conv('idle'), liveView);
		show(ctrl);
		await fireEvent.click(screen.getByTestId('restart-button'));
		await waitFor(() => expect(restartMock).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(ctrl.session!.view).toBeNull());
	});

	it('Restart asks first while a turn runs, and Keep running sends nothing', async () => {
		restartMock.mockResolvedValue({ session: conv('idle'), messages: [], view: null });
		const ctrl = open(conv('running'), liveView, [{ turn_id: 't1', queued: false, completed_at: null }]);
		show(ctrl);
		await fireEvent.click(screen.getByTestId('restart-button'));
		expect(screen.getByRole('group', { name: 'Restart this session?' })).toBeTruthy();
		await fireEvent.click(screen.getByTestId('restart-keep'));
		expect(restartMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByTestId('restart-button'));
		await fireEvent.click(screen.getByTestId('restart-yes'));
		await waitFor(() => expect(restartMock).toHaveBeenCalledTimes(1));
	});

	it('a refused Restart shows the error in the dialog', async () => {
		restartMock.mockRejectedValue(new ApiError(403, 'POST', { title: 'Forbidden' } as never));
		const ctrl = open(conv('idle'), liveView);
		show(ctrl);
		await fireEvent.click(screen.getByTestId('restart-button'));
		expect((await screen.findByText('You do not have permission to do that.')).getAttribute('role')).toBe('alert');
	});

	it('Stop asks first; Keep sends nothing; Stop sends one request and applies the answer', async () => {
		stopMock.mockResolvedValue({ session: conv('stopped'), messages: [], view: null });
		const ctrl = open(conv('idle'), liveView);
		ctrl.saved = [ctrl.session!.session];
		show(ctrl);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop My session' }));
		expect(screen.getByRole('group', { name: 'Stop My session?' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Keep My session' }));
		expect(stopMock).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Stop My session' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop My session' }));
		await waitFor(() => expect(stopMock).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(ctrl.session!.session.status).toBe('stopped'));
	});

	it('a Stop the server refuses shows why in the dialog', async () => {
		stopMock.mockRejectedValue(new ApiError(500, 'POST', { title: 'Boom' } as never));
		const ctrl = open(conv('running'), liveView);
		show(ctrl);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop My session' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop My session' }));
		const err = await screen.findByTestId('stop-error');
		expect(err.getAttribute('role')).toBe('alert');
		expect(err.textContent).not.toBe('');
	});

	it('both are disabled with a reason for a stopped session, hidden never', () => {
		show(open(conv('stopped')));
		expect(screen.getByTestId('restart-disabled').hasAttribute('disabled')).toBe(true);
		expect(screen.getByTestId('stop-disabled').hasAttribute('disabled')).toBe(true);
		expect(screen.getByTestId('restart-blocker').textContent).toContain('Resume it');
		expect(screen.getByTestId('stop-blocker').textContent).toBe('This session is already stopped.');
		expect(screen.queryByTestId('restart-button')).toBeNull();
	});

	it('a failed session says why Stop and Restart do not apply', () => {
		show(open(conv('failed')));
		expect(screen.getByTestId('stop-blocker').textContent).toContain('has failed');
		expect(screen.getByTestId('restart-blocker').textContent).toBe('This session has failed and cannot be restarted.');
	});

	it('a dormant idle or interrupted session can be stopped, and its Restart says the next message starts it', async () => {
		for (const status of ['idle', 'interrupted']) {
			stopMock.mockReset().mockResolvedValue({ session: conv('stopped'), messages: [], view: null });
			const ctrl = open(conv(status));
			show(ctrl);
			expect(screen.queryByTestId('stop-blocker')).toBeNull();
			expect(screen.getByTestId('restart-blocker').textContent).toBe('Not running. Your next message starts it with the current settings.');
			expect(screen.getByTestId('restart-disabled').hasAttribute('disabled')).toBe(true);
			await fireEvent.click(screen.getByRole('button', { name: 'Stop My session' }));
			await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop My session' }));
			await waitFor(() => expect(stopMock).toHaveBeenCalledTimes(1));
			cleanup();
		}
	});

	it('each Restart reason reads for its state', () => {
		expect(restartBlocker(open(conv('stopped')).session)).toContain('Resume it');
		expect(restartBlocker(open(conv('stopped', { single_reply: true })).session)).toBe('This session is stopped and takes no more messages.');
		expect(restartBlocker(open(conv('running', { single_reply: true }), liveView).session)).toBe('A single-reply session has nothing to restart.');
		expect(restartBlocker(open(conv('interrupted')).session)).toContain('Your next message starts it');
		expect(restartBlocker(open(conv('failed')).session)).toContain('has failed');
		const gone = open(conv('idle'));
		gone.session!.gone = true;
		expect(restartBlocker(gone.session)).toBe('This session is no longer available.');
		expect(stopBlocker(gone.session)).toBe('This session is no longer available.');
	});

	it('Restart is hidden while the Stop question shows, and returns on Keep', async () => {
		const ctrl = open(conv('idle'), liveView);
		show(ctrl);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop My session' }));
		expect(screen.queryByTestId('restart-button')).toBeNull();
		expect(screen.queryByTestId('restart-disabled')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Keep My session' }));
		expect(screen.getByTestId('restart-button')).toBeTruthy();
	});

	it('after a confirmed Stop the dialog stays open, focus is in it, and Stop reads as already stopped', async () => {
		stopMock.mockResolvedValue({ session: conv('stopped'), messages: [], view: null });
		const ctrl = open(conv('idle'), liveView);
		show(ctrl);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop My session' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Yes, stop My session' }));
		await waitFor(() => expect(screen.getByTestId('stop-blocker').textContent).toBe('This session is already stopped.'));
		const dialog = screen.getByRole('dialog');
		expect(document.activeElement).toBe(dialog);
		expect(screen.getByTestId('stop-disabled').hasAttribute('disabled')).toBe(true);
	});

	it('a single-reply session cannot restart, and says so', () => {
		show(open(conv('running', { single_reply: true }), liveView));
		expect(screen.getByTestId('restart-disabled').hasAttribute('disabled')).toBe(true);
		expect(screen.getByTestId('restart-blocker').textContent).toContain('single-reply');
		expect(screen.getByRole('button', { name: 'Stop My session' })).toBeTruthy();
	});

	it('the blockers are null exactly when the action applies', () => {
		expect(restartBlocker(open(conv('idle'), liveView).session)).toBeNull();
		expect(restartBlocker(open(conv('stopped')).session)).not.toBeNull();
		expect(stopBlocker(open(conv('running'), liveView).session)).toBeNull();
		expect(stopBlocker(open(conv('idle')).session)).toBeNull();
		expect(stopBlocker(open(conv('stopped')).session)).not.toBeNull();
		expect(stopBlocker(null)).not.toBeNull();
		expect(restartBlocker(null)).not.toBeNull();
	});
});
