import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import { getSession, getMySettings, listSessionEvents, listSessionEventsBefore, listSessionPage, listRequests, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';

// IMM-2927: the session view passes the saved Timestamps switch into the stream, so a row shows its time only when on.

vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	getSession: vi.fn(),
	listSessionEvents: vi.fn(),
	listSessionEventsBefore: vi.fn(),
	listRequests: vi.fn(),
	getMySettings: vi.fn()
}));

const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
const msg = (seq: number, text: string) => ({ seq, kind: 'message', received_at: `2026-01-01T00:00:0${seq}Z`, event: { agent_event: { agent_id: 'a', message: { text } } } });
const events = [msg(1, 'one'), msg(2, 'two')];

beforeEach(() => {
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockResolvedValue({ requests: [], truncated: false });
	vi.mocked(listSessionEventsBefore).mockResolvedValue({ events: [], next_after_seq: 0, has_older: false } as never);
	vi.stubGlobal('IntersectionObserver', class { observe() {} unobserve() {} disconnect() {} });
});
afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

async function renderWith(timestamps: boolean | undefined) {
	vi.mocked(getMySettings).mockResolvedValue({ display: { messages: true, thoughts: true, tool_uses: true, hooks: false, timestamps } } as never);
	vi.mocked(getSession).mockResolvedValue({ session: { ...conv, last_seq: 2 }, messages: [], view: { roots: [] } } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 2 } as never);
	vi.mocked(listSessionEventsBefore).mockResolvedValueOnce({ events, next_after_seq: 2, has_more: false, has_older: false } as never);
	const ctrl = new SessionController('p');
	ctrl.openSession(conv);
	await vi.waitFor(() => expect(ctrl.session?.events.length).toBe(2));
	const view = render(SessionThread, { ctrl, s: ctrl.session! });
	await vi.waitFor(() => expect(view.container.querySelectorAll('li.entry').length).toBe(2));
	return { ctrl, container: view.container };
}

describe('the session stream shows times only when the Timestamps switch is on (IMM-2927)', () => {
	it('hides every row time by default, for a user who never chose', async () => {
		const { ctrl, container } = await renderWith(undefined);
		expect(container.querySelectorAll('time.at')).toHaveLength(0);
		ctrl.destroy();
	});

	it('shows the time on each row when the saved switch is on', async () => {
		const { ctrl, container } = await renderWith(true);
		await vi.waitFor(() => expect(container.querySelectorAll('time.at')).toHaveLength(2));
		ctrl.destroy();
	});
});
