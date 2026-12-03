import { readFileSync } from 'node:fs';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { ApiError, cancelTurn, type Session, type SessionMessage } from '$lib/api';
import { SessionController, STOP_GRACE_MS } from './sessionController.svelte';
import { newConv } from './sessionState';
import FollowUpBox from './FollowUpBox.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, cancelTurn: vi.fn() };
});

afterEach(cleanup);

function msg(extra: Partial<SessionMessage>): SessionMessage {
	return { turn_id: 't1', queued: false, completed_at: null, sent_at: '2026-01-01T00:00:00Z', consumed_at: '2026-01-01T00:00:01Z', ...extra } as SessionMessage;
}

/** A follow-up box on a live session; `messages` decides whether a turn runs. */
function box(messages: SessionMessage[]) {
	const ctrl = new SessionController('proj');
	ctrl.session = newConv({ id: 'c1', title: 'c1', status: 'running', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session);
	ctrl.session.view = { roots: [], lost: false } as never;
	ctrl.session.messages = messages;
	render(FollowUpBox, { ctrl, s: ctrl.session });
	return ctrl;
}

describe('Stop in the status line (IMM-2578)', () => {
	it('shows Stop, named Stop, in the status line during a turn, and no Cancel anywhere', () => {
		box([msg({})]);
		const stop = screen.getByRole('button', { name: 'Stop turn' });
		expect(within(screen.getByTestId('status-row')).getByTestId('stop-turn')).toBe(stop);
		expect(stop.querySelector('svg rect')).toBeTruthy();
		expect(stop.textContent?.trim()).toBe('Stop');
		expect(screen.queryByText(/cancel/i)).toBeNull();
		expect(screen.queryByTestId('cancel-turn')).toBeNull();
	});

	it('is absent when no turn runs: a finished turn, or a message still queued', () => {
		box([msg({ completed_at: '2026-01-01T00:00:09Z', success: true, failure: '' })]);
		expect(screen.queryByRole('button', { name: 'Stop turn' })).toBeNull();
		cleanup();
		box([msg({ queued: true })]);
		expect(screen.queryByRole('button', { name: 'Stop turn' })).toBeNull();
	});

	it('cuts the running turn by its id on one press, with no confirmation, as Cancel did', async () => {
		vi.mocked(cancelTurn).mockResolvedValue({} as never);
		box([msg({})]);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop turn' }));
		expect(cancelTurn).toHaveBeenCalledTimes(1);
		expect(vi.mocked(cancelTurn).mock.calls[0].slice(1)).toEqual(['proj', 'c1', 't1']);
		expect(screen.queryByRole('group')).toBeNull();
	});

	it('is disabled and reads Stopping while the cancel is sent, so a second press does nothing', async () => {
		let release!: () => void;
		vi.mocked(cancelTurn).mockClear();
		vi.mocked(cancelTurn).mockReturnValue(new Promise((r) => (release = () => r({} as never))));
		box([msg({})]);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop turn' }));
		const busy = await screen.findByRole('button', { name: 'Stopping…' });
		expect((busy as HTMLButtonElement).disabled).toBe(true);
		await fireEvent.click(busy);
		expect(cancelTurn).toHaveBeenCalledTimes(1);
		release();
	});

	it('names itself Stop turn, adding what the queue will still run, and keeps the visible word Stop inside the name', () => {
		box([msg({}), msg({ turn_id: '', queued: true }), msg({ turn_id: '', queued: true })]);
		const stop = screen.getByRole('button', { name: 'Stop turn (2 queued messages will still run)' });
		expect(stop.textContent?.trim()).toBe('Stop');
		cleanup();
		box([msg({}), msg({ turn_id: '', queued: true })]);
		expect(screen.getByRole('button', { name: 'Stop turn (1 queued message will still run)' })).toBeTruthy();
	});

	it('keeps a 44px minimum target at every width, not only under a phone media query', () => {
		const css = readFileSync('src/lib/components/sessions/StopTurn.svelte', 'utf8');
		const rule = css.match(/\.stop\s*{[^}]*}/)![0];
		expect(rule).toContain('min-width: var(--touch, 44px)');
		expect(rule).toContain('min-height: var(--touch, 44px)');
		// IMM-2586: a phone hides the word and drops the padding, but never the 44px floor.
		const phone = css.slice(css.indexOf('@media'));
		expect(phone).toContain('.word');
		expect(phone).not.toMatch(/min-(width|height)/);
	});

	it('says has, not have, for one queued message', () => {
		box([msg({}), msg({ turn_id: '', queued: true })]);
		expect(screen.getByRole('button', { name: /^Stop turn/ }).getAttribute('title')).toContain('the 1 queued message behind it has run');
	});

	it('says in its title that queued messages still run, and shows a failure as an alert', async () => {
		vi.mocked(cancelTurn).mockRejectedValue(new ApiError(409, { type: 'about:blank', title: 'Conflict', status: 409 } as never));
		box([msg({}), msg({ turn_id: '', queued: true }), msg({ turn_id: '', queued: true })]);
		const stop = screen.getByRole('button', { name: /^Stop turn/ });
		expect(stop.getAttribute('title')).toContain('2 queued messages behind it have run');
		await fireEvent.click(stop);
		expect((await screen.findByRole('alert')).textContent).toBe('That turn had already ended.');
	});
});

describe('Stop feedback lasts as long as the turn (IMM-2590, #321)', () => {
	afterEach(() => vi.useRealTimers());

	/** The turn ends: the next poll reads it completed. */
	const finish = (ctrl: SessionController) => {
		ctrl.session!.messages = [msg({ completed_at: '2026-01-01T00:00:09Z' })];
	};

	it('keeps reading Stopping after the request returns, until the turn has ended', async () => {
		vi.mocked(cancelTurn).mockReset();
		vi.mocked(cancelTurn).mockResolvedValue({} as never);
		box([msg({})]);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop turn' }));
		const busy = await screen.findByRole('button', { name: 'Stopping…' });
		expect((busy as HTMLButtonElement).disabled).toBe(true);
	});

	it('does not read Stopping on the next turn', async () => {
		vi.mocked(cancelTurn).mockReset();
		vi.mocked(cancelTurn).mockResolvedValue({} as never);
		const ctrl = box([msg({})]);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop turn' }));
		await screen.findByRole('button', { name: 'Stopping…' });
		ctrl.session!.messages = [msg({ completed_at: '2026-01-01T00:00:09Z' }), msg({ turn_id: 't2' })];
		expect(await screen.findByRole('button', { name: 'Stop turn' })).toBeTruthy();
	});

	it('lets Stop be pressed again when the turn is still running after the grace period', async () => {
		vi.useFakeTimers();
		vi.mocked(cancelTurn).mockReset();
		vi.mocked(cancelTurn).mockResolvedValue({} as never);
		box([msg({})]);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop turn' }));
		await vi.advanceTimersByTimeAsync(STOP_GRACE_MS - 1000);
		expect(screen.getByRole('button', { name: 'Stopping…' })).toBeTruthy();
		await vi.advanceTimersByTimeAsync(1500);
		expect((screen.getByRole('button', { name: 'Stop turn' }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('drops a failed Stop\'s message once another turn runs, instead of keeping its height', async () => {
		vi.mocked(cancelTurn).mockReset();
		vi.mocked(cancelTurn).mockRejectedValue(new ApiError(409, { type: 'about:blank', title: 'Conflict', status: 409 } as never));
		const ctrl = box([msg({})]);
		await fireEvent.click(screen.getByRole('button', { name: 'Stop turn' }));
		expect((await screen.findByRole('alert')).textContent).toBe('That turn had already ended.');
		finish(ctrl);
		ctrl.session!.messages = [msg({ completed_at: '2026-01-01T00:00:09Z' }), msg({ turn_id: 't2' })];
		await vi.waitFor(() => expect(screen.queryByRole('alert')).toBeNull());
	});
});
