import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import {
	getSession,
	listSessionEvents,
	listSessionPage,
	listRequests,
	type Session,
	type RequestItem
} from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listRequests: vi.fn()
	};
});

const getMock = vi.mocked(getSession);
const eventsMock = vi.mocked(listSessionEvents);
const listMock = vi.mocked(listSessionPage);
const reqMock = vi.mocked(listRequests);

const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;

function msg(n: number, queued: boolean, text: string) {
	return {
		n,
		message: text,
		queued,
		sent_at: `2026-01-01T00:00:0${n}Z`,
		consumed_at: queued ? null : `2026-01-01T00:00:0${n}Z`,
		completed_at: null,
		turn_id: queued ? '' : 't',
		created_by: 'u',
		attachments: []
	};
}

function item(n: number, over: Partial<RequestItem> = {}): RequestItem {
	return {
		project_id: 'p',
		project_slug: 'p',
		project_name: 'P',
		organization_slug: 'o',
		session_id: 'c-1',
		n,
		sender: 'u',
		prompt: `msg ${n}`,
		provider_id: 'pr',
		provider_name: 'P',
		model: 'm',
		state: 'queued',
		waiting: false,
		can_process_next: false,
		can_redirect: false,
		can_cancel: false,
		can_send_now: false,
		will_interrupt: false,
		position: 1,
		created_at: '2026-01-01T00:00:00Z',
		...over
	};
}

const listing = (requests: RequestItem[]) => ({ requests, truncated: false });

function detail(messages: unknown[]) {
	return { session: conv, messages, view: { roots: [] } } as never;
}

beforeEach(() => {
	vi.useFakeTimers();
	for (const m of [getMock, eventsMock, listMock, reqMock]) m.mockReset();
	listMock.mockResolvedValue({ sessions: [] });
	eventsMock.mockResolvedValue({ events: [], next_after_seq: 0, has_more: false });
	reqMock.mockResolvedValue(listing([]));
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

describe('the queue flags of the open session (IMM-2404)', () => {
	it('reads the requests filtered to the session on open and on every poll', async () => {
		getMock.mockResolvedValue(detail([]));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		expect(reqMock).toHaveBeenCalledTimes(1);
		expect(reqMock).toHaveBeenLastCalledWith(undefined, { session_id: 'c-1' });
		await vi.advanceTimersByTimeAsync(1000);
		expect(reqMock).toHaveBeenCalledTimes(2);
		ctrl.destroy();
	});

	it('exposes the row of a message, and forgets it when the session is closed', async () => {
		getMock.mockResolvedValue(detail([]));
		reqMock.mockResolvedValue(listing([item(2, { can_send_now: true })]));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.requestOf('c-1', 2)?.can_send_now).toBe(true);
		expect(ctrl.requestOf('c-1', 1)).toBeUndefined();
		expect(ctrl.requestOf('other', 2)).toBeUndefined();
		ctrl.closeSession();
		expect(ctrl.requestOf('c-1', 2)).toBeUndefined();
		ctrl.destroy();
	});

	it('a slow or failed queue read neither holds up nor breaks the session poll, and keeps the old flags', async () => {
		getMock.mockResolvedValue(detail([]));
		reqMock.mockResolvedValueOnce(listing([item(2, { can_send_now: true })]));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		reqMock.mockReturnValue(new Promise(() => {}));
		await vi.advanceTimersByTimeAsync(1000);
		expect(getMock).toHaveBeenCalledTimes(2);
		reqMock.mockRejectedValue(new Error('down'));
		await vi.advanceTimersByTimeAsync(1000);
		expect(getMock).toHaveBeenCalledTimes(3);
		expect(ctrl.requestOf('c-1', 2)?.can_send_now).toBe(true);
		ctrl.destroy();
	});

	it('only the latest read writes, and a read that finishes after close is dropped', async () => {
		getMock.mockResolvedValue(detail([]));
		let first!: (v: unknown) => void;
		reqMock.mockReturnValueOnce(new Promise((r) => (first = r)) as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		reqMock.mockResolvedValueOnce(listing([item(2, { can_process_next: true })]));
		await ctrl.reloadRequests();
		first(listing([item(2, { can_send_now: true })]));
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.requestOf('c-1', 2)?.can_process_next).toBe(true);
		expect(ctrl.requestOf('c-1', 2)?.can_send_now).toBe(false);
		let late!: (v: unknown) => void;
		reqMock.mockReturnValueOnce(new Promise((r) => (late = r)) as never);
		void ctrl.reloadRequests();
		ctrl.closeSession();
		late(listing([item(2)]));
		await vi.advanceTimersByTimeAsync(0);
		expect(ctrl.requestOf('c-1', 2)).toBeUndefined();
		ctrl.destroy();
	});
});

describe('the thread shows the actions on queued messages only', () => {
	it('renders the buttons under a queued message whose flags allow them, and not under others', async () => {
		getMock.mockResolvedValue(detail([msg(1, false, 'first one'), msg(2, true, 'second one'), msg(3, true, 'third one')]));
		reqMock.mockResolvedValue(
			listing([
				item(2, { prompt: 'second one', can_process_next: true, can_send_now: true, will_interrupt: true, can_redirect: true }),
				item(3, { prompt: 'third one' })
			])
		);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		render(SessionThread, { ctrl, s: ctrl.session! });
		expect(screen.getByRole('button', { name: 'Process next, request 2: second one' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Send now, request 2: second one' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Redirect, request 2: second one' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: /request 1:/ })).toBeNull();
		expect(screen.queryByRole('button', { name: /request 3:/ })).toBeNull();
		ctrl.destroy();
	});

	it('shows no actions for a message that is no longer queued even if a stale row says so', async () => {
		getMock.mockResolvedValue(detail([msg(2, false, 'second one')]));
		reqMock.mockResolvedValue(listing([item(2, { can_process_next: true })]));
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.advanceTimersByTimeAsync(0);
		render(SessionThread, { ctrl, s: ctrl.session! });
		expect(screen.queryByRole('button', { name: /Process next/ })).toBeNull();
		ctrl.destroy();
	});
});
