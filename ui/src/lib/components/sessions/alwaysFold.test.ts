import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import { getSession, getMySettings, listSessionEvents, listSessionEventsBefore, listSessionPage, listRequests, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import SessionThread from './SessionThread.svelte';
import StreamFilters from '$lib/components/StreamFilters.svelte';

// IMM-2592: folding is always on; the old browser preference is gone and a leftover value is harmless.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return {
		...original,
		listSessionPage: vi.fn(),
		listProjectProviders: vi.fn(),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionEventsBefore: vi.fn(),
		listRequests: vi.fn(),
		getMySettings: vi.fn()
	};
});

const KEY = 'huddle.foldToolCalls';
const conv = { id: 'c-1', title: 'T', status: 'running', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
const ev = (seq: number, kind: string, agent_event: object) => ({ seq, kind, received_at: `2026-01-01T00:00:0${seq}Z`, event: { agent_event } });
const call = [
	ev(1, 'permission_requested', { agent_id: 'a', permission_requested: { request_id: 'r1', tool_call_id: 'c1', tool_name: 'Bash', input_json: '{}' } }),
	ev(2, 'permission_resolved', { agent_id: 'a', permission_resolved: { request_id: 'r1', outcome: 'PERMISSION_OUTCOME_ALLOWED', answered_by: 'PERMISSION_ANSWERER_PERSON' } }),
	ev(3, 'tool_started', { agent_id: 'a', tool_started: { tool_call_id: 'c1', name: 'Bash', input_summary: 'ls' } }),
	ev(4, 'tool_finished', { agent_id: 'a', tool_finished: { tool_call_id: 'c1', status: 'TOOL_STATUS_SUCCEEDED' } })
];

beforeEach(() => {
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockResolvedValue({ requests: [], truncated: false });
	vi.mocked(listSessionEventsBefore).mockResolvedValue({ events: [], next_after_seq: 0, has_older: false } as never);
	vi.mocked(getMySettings).mockResolvedValue({ display: { messages: true, thoughts: true, tool_uses: true, hooks: true } } as never);
	vi.stubGlobal('IntersectionObserver', class { observe() {} unobserve() {} disconnect() {} });
});
afterEach(() => {
	cleanup();
	localStorage.clear();
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

describe('the fold is always applied (IMM-2592)', () => {
	it('shows a settled call as one row even when the old preference was stored off', async () => {
		localStorage.setItem(KEY, 'off');
		vi.mocked(getSession).mockResolvedValue({ session: { ...conv, last_seq: 4 }, messages: [], view: { roots: [] } } as never);
		vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 4 } as never);
		vi.mocked(listSessionEventsBefore).mockResolvedValueOnce({ events: call, next_after_seq: 4, has_more: false, has_older: false } as never);
		const ctrl = new SessionController('p');
		ctrl.openSession(conv);
		await vi.waitFor(() => expect(ctrl.session?.events.length).toBe(4));
		render(SessionThread, { ctrl, s: ctrl.session! });
		await vi.waitFor(() => expect(document.querySelectorAll('li.entry[data-kind="tool_call"]').length).toBe(1));
		expect(document.querySelectorAll('li.entry').length).toBe(1);
		ctrl.destroy();
	});
});

describe('the stream filters (IMM-2592)', () => {
	it('offers the four switches and no fold option', async () => {
		render(StreamFilters, { display: null });
		expect(screen.getAllByRole('checkbox').map((c) => c.getAttribute('name'))).toEqual(['messages', 'thoughts', 'tool_uses', 'hooks', 'timestamps']);
		expect(screen.queryByText('One row per tool call')).toBeNull();
	});

	it('drops a leftover preference key on load, and survives a store that throws', async () => {
		localStorage.setItem(KEY, 'off');
		render(StreamFilters, { display: null });
		await vi.waitFor(() => expect(localStorage.getItem(KEY)).toBeNull());
		cleanup();
		vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		render(StreamFilters, { display: null });
		expect(screen.getAllByRole('checkbox')).toHaveLength(5);
	});
});
