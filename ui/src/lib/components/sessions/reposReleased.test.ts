import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import { getSession, listSessionEvents, listSessionPage, listRequests, type Session } from '$lib/api';
import { SessionController } from './sessionController.svelte';
import { newConv } from './sessionState';
import SessionThread from './SessionThread.svelte';

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listSessionPage: vi.fn(), listProjectProviders: vi.fn(), getSession: vi.fn(), listSessionEvents: vi.fn(), listRequests: vi.fn() };
});

// IMM-3136: a session whose repository workspace the retention sweep released says so.

const conv = { id: 'c-1', title: 'T', status: 'idle', provider_name: 'Kit', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;

beforeEach(() => {
	vi.useFakeTimers();
	vi.stubGlobal(
		'ResizeObserver',
		class {
			observe() {}
			disconnect() {}
		}
	);
	vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockResolvedValue({ requests: [], truncated: false });
	vi.mocked(getSession).mockResolvedValue({ session: conv, messages: [], view: { roots: [] } } as never);
	vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
});
afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.resetAllMocks();
	vi.unstubAllGlobals();
});

async function mount(session: Session) {
	const ctrl = new SessionController('p');
	ctrl.session = newConv(session as never);
	render(SessionThread, { ctrl, s: ctrl.session! });
	await vi.advanceTimersByTimeAsync(0);
}

describe('the released repository workspace note', () => {
	it('says the work is lost and a resume clones afresh', async () => {
		await mount({ ...conv, repos_released_at: '2026-01-02T00:00:00Z' } as Session);
		const note = screen.getByTestId('repos-released').textContent ?? '';
		expect(note).toContain('released');
		expect(note).toContain('not pushed is lost');
		expect(note).toContain('fresh clone');
	});

	it('is absent when the workspace was not released', async () => {
		await mount(conv);
		expect(screen.queryByTestId('repos-released')).toBeNull();
	});
});
