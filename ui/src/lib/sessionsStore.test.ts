import { afterEach, describe, expect, it, vi } from 'vitest';

const api = vi.hoisted(() => ({ listActivity: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), ...api }));

import { acquireSessions, dropSessions, newSessionAsk, releaseSessions } from './sessionsStore.svelte';
import { POLL_MS } from '$lib/activity';

afterEach(() => {
	dropSessions();
	vi.useRealTimers();
	api.listActivity.mockReset();
});

describe('the shared sessions controller (IMM-2600)', () => {
	it('hands every consumer the same controller, and does not poll until one starts it', () => {
		api.listActivity.mockResolvedValue([]);
		const a = acquireSessions();
		const b = acquireSessions();
		expect(b).toBe(a);
		expect(api.listActivity).not.toHaveBeenCalled();
		a.start();
		b.start();
		// Two starts, two reads (the open set and the ended ones), not four.
		expect(api.listActivity).toHaveBeenCalledTimes(2);
		releaseSessions();
		releaseSessions();
	});

	it('keeps polling while any holder remains, and stops with the last release', async () => {
		vi.useFakeTimers({ shouldAdvanceTime: true });
		api.listActivity.mockResolvedValue([]);
		acquireSessions().start();
		acquireSessions();
		await vi.advanceTimersByTimeAsync(10);
		releaseSessions();
		const before = api.listActivity.mock.calls.length;
		await vi.advanceTimersByTimeAsync(POLL_MS + 100);
		expect(api.listActivity.mock.calls.length).toBeGreaterThan(before);
		releaseSessions();
		const after = api.listActivity.mock.calls.length;
		await vi.advanceTimersByTimeAsync(POLL_MS * 3);
		expect(api.listActivity.mock.calls.length).toBe(after);
	});

	it('builds a fresh controller after the last release, since a destroyed one cannot restart', () => {
		api.listActivity.mockResolvedValue([]);
		const first = acquireSessions();
		releaseSessions();
		const second = acquireSessions();
		expect(second).not.toBe(first);
		releaseSessions();
	});

	it('ignores a release nobody holds', () => {
		releaseSessions();
		const c = acquireSessions();
		expect(acquireSessions()).toBe(c);
		releaseSessions();
		releaseSessions();
	});

	it('drops the controller for everyone on sign out', () => {
		const a = acquireSessions();
		acquireSessions();
		dropSessions();
		expect(acquireSessions()).not.toBe(a);
		releaseSessions();
	});

	it('keeps an ask pending until the page acts, and a sign-out forgets it', () => {
		newSessionAsk.pending = false;
		newSessionAsk.pending = true;
		dropSessions();
		expect(newSessionAsk.pending).toBe(false);
	});
});
