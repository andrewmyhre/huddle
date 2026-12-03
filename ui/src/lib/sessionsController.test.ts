import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { ApiError, type ActivityQuery } from '$lib/api';
import { inv } from '$lib/testing/invitationFixtures';
import { sessionRow as row } from '$lib/testing/sessionFixtures';

const api = vi.hoisted(() => ({ stopSession: vi.fn(), dismissSession: vi.fn(), createApiClient: vi.fn(), joinSession: vi.fn(), dismissInvitation: vi.fn(), listSessionInvitations: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({
	...(await importOriginal<typeof import('$lib/api')>()),
	stopSession: api.stopSession,
	dismissSession: api.dismissSession,
	createApiClient: api.createApiClient,
	joinSession: api.joinSession,
	dismissInvitation: api.dismissInvitation,
	listSessionInvitations: api.listSessionInvitations
}));

import { ARRIVAL_MS, SIGNED_OUT, SessionsController } from './sessionsController.svelte';
import { inFailedWindow } from '$lib/sessions';
import { POLL_MS } from '$lib/activity';
import { controlFeed } from '$lib/testing/tickFeed';

beforeEach(() => {
	// A fixed clock a little after the fixtures' updated_at, so the failed window (IMM-2647) is not a function of today.
	vi.useFakeTimers({ now: Date.parse('2026-11-20T12:00:00Z') });
	api.stopSession.mockReset();
	api.dismissSession.mockReset();
	api.createApiClient.mockReset();
	api.joinSession.mockReset();
	api.dismissInvitation.mockReset();
	api.listSessionInvitations.mockReset().mockResolvedValue([]);
});
afterEach(() => vi.useRealTimers());

type Fetcher = NonNullable<ConstructorParameters<typeof SessionsController>[0]>;
const flush = () => vi.advanceTimersByTimeAsync(0);

/**
 * The list poll is two reads (IMM-2618): the sessions with a run, and the failed and interrupted ones not dismissed.
 * `open` answers every read but the second, so its call count is one per poll as before; `ended` answers the second
 * and has none by default.
 */
type Read = (client: unknown, q: ActivityQuery, opts: unknown) => Promise<unknown>;
function polls(open: Read | ReturnType<typeof vi.fn>, ended: Read | ReturnType<typeof vi.fn> = vi.fn().mockResolvedValue([])): Fetcher {
	const o = open as Read;
	const e = ended as Read;
	return vi.fn((client: unknown, q: ActivityQuery = {}, opts: unknown) =>
		q.dismissed === 'false' && q.status?.includes('failed') && !q.session_id ? e(client, q, opts) : o(client, q, opts)
	) as unknown as Fetcher;
}

describe('SessionsController polling', () => {
	it('asks for the open statuses only and sorts what comes back', async () => {
		const fetcher = vi.fn().mockResolvedValue([
			row({ id: 'idle', status: 'idle', state: 'idle' }),
			row({ id: 'need', state: 'waiting', waiting: true }),
			row({ id: 'ended', status: 'stopped', state: 'stopped' })
		]);
		const c = new SessionsController(polls(fetcher));
		c.start();
		await flush();
		expect(fetcher.mock.calls[0][1]).toMatchObject({ status: ['running', 'queued', 'idle'], limit: 200 });
		expect(c.rows.map((r) => r.id)).toEqual(['need', 'idle']);
		expect(c.loaded).toBe(true);
		expect(c.error).toBeNull();
		c.destroy();
	});

	it('polls again every POLL_MS and shows the new rows', async () => {
		const fetcher = vi.fn().mockResolvedValueOnce([row({ id: 'a' })]).mockResolvedValue([row({ id: 'a' }), row({ id: 'b' })]);
		const c = new SessionsController(polls(fetcher));
		c.start();
		await flush();
		expect(c.rows).toHaveLength(1);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(fetcher).toHaveBeenCalledTimes(2);
		expect(c.rows).toHaveLength(2);
		c.destroy();
	});

	it('retries a failed read after a doubled wait while the stream is up, then reads on signals only', async () => {
		const fetcher = vi.fn().mockRejectedValueOnce(new Error('503')).mockResolvedValue([row({ id: 'a' })]);
		const k = controlFeed();
		const c = new SessionsController(polls(fetcher), undefined, k.feed);
		c.start();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(POLL_MS + 100);
		// One failure in a row: the wait is doubled, so the retry is not due yet.
		expect(fetcher).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(fetcher).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(fetcher).toHaveBeenCalledTimes(2); // no timed read after the retry succeeded
		c.destroy();
	});

	it('keeps the rows on a failed poll, says so, and recovers', async () => {
		const fetcher = vi.fn().mockResolvedValueOnce([row({ id: 'a' })]).mockRejectedValueOnce(new Error('503')).mockResolvedValue([row({ id: 'a' })]);
		const c = new SessionsController(polls(fetcher));
		c.start();
		await flush();
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(c.rows.map((r) => r.id)).toEqual(['a']);
		expect(c.error).toMatch(/Could not refresh/);
		await vi.advanceTimersByTimeAsync(POLL_MS * 2);
		expect(c.error).toBeNull();
		c.destroy();
	});

	it('shows loaded (with the error) when the very first poll fails', async () => {
		const c = new SessionsController(vi.fn().mockRejectedValue(new Error('503')));
		c.start();
		await flush();
		expect(c.loaded).toBe(true);
		expect(c.error).not.toBeNull();
		expect(c.rows).toEqual([]);
		c.destroy();
	});

	it('stops polling, and writes nothing, once destroyed', async () => {
		let resolve: (v: unknown) => void = () => {};
		const fetcher = vi.fn().mockReturnValue(new Promise((r) => (resolve = r)));
		const c = new SessionsController(polls(fetcher));
		c.start();
		await flush();
		c.destroy();
		resolve([row({ id: 'late' })]);
		await vi.advanceTimersByTimeAsync(POLL_MS * 3);
		expect(c.rows).toEqual([]);
		expect(fetcher).toHaveBeenCalledTimes(1);
	});
});

describe('SessionsController find', () => {
	it('looks one id up across every status, and remembers it was looked up', async () => {
		const ended = row({ id: 'e', status: 'stopped', state: 'stopped' });
		const fetcher = vi.fn().mockResolvedValue([ended]);
		const c = new SessionsController(polls(fetcher));
		await c.find('e');
		expect(fetcher.mock.calls[0][1]).toMatchObject({ session_id: 'e', limit: 1 });
		expect(fetcher.mock.calls[0][1].status).toEqual(['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped']);
		expect(c.rowOf('e')).toEqual(ended);
		expect(c.lookedUp).toBe('e');
		c.destroy();
	});

	it('forgets an earlier find when a later one fails', async () => {
		const c = new SessionsController(vi.fn().mockResolvedValueOnce([row({ id: 'a', status: 'stopped', state: 'stopped' })]).mockRejectedValueOnce(new Error('x')));
		await c.find('a');
		expect(c.found?.id).toBe('a');
		await c.find('b');
		expect(c.found).toBeNull();
		c.destroy();
	});

	it('finds nothing for an id the caller cannot read, and for a failed look-up', async () => {
		const c = new SessionsController(vi.fn().mockResolvedValueOnce([]).mockRejectedValueOnce(new Error('x')));
		await c.find('a');
		expect(c.rowOf('a')).toBeNull();
		expect(c.lookedUp).toBe('a');
		await c.find('b');
		expect(c.rowOf('b')).toBeNull();
		expect(c.lookedUp).toBe('b');
		c.destroy();
	});
});

/** Make the tab hidden or visible and tell the page. */
function setVisibility(state: 'hidden' | 'visible') {
	Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => state });
	document.dispatchEvent(new Event('visibilitychange'));
}
afterEach(() => setVisibility('visible'));

describe('SessionsController and a hidden tab (IMM-2538)', () => {
	it('stops polling while the tab is hidden, and polls at once when it shows again', async () => {
		const fetcher = vi.fn().mockResolvedValue([row({ id: 'a' })]);
		const c = new SessionsController(polls(fetcher));
		c.start();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(1);
		setVisibility('hidden');
		await vi.advanceTimersByTimeAsync(POLL_MS * 5);
		expect(fetcher).toHaveBeenCalledTimes(1);
		setVisibility('visible');
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(fetcher).toHaveBeenCalledTimes(3);
		c.destroy();
	});

	it('does not restart polling for a destroyed page, and lets go of the listener', async () => {
		const fetcher = vi.fn().mockResolvedValue([]);
		const c = new SessionsController(polls(fetcher));
		c.start();
		await flush();
		c.destroy();
		setVisibility('hidden');
		setVisibility('visible');
		await vi.advanceTimersByTimeAsync(POLL_MS * 3);
		expect(fetcher).toHaveBeenCalledTimes(1);
	});
});

describe('SessionsController title read while hidden (IMM-2577, IMM-2831)', () => {
	it('reads only the watched session on a signal while hidden, updates its row, and returns to the list read when visible', async () => {
		const fetcher = vi.fn().mockResolvedValue([row({ id: 'a', status: 'running', state: 'running' })]);
		const k = controlFeed();
		const c = new SessionsController(polls(fetcher), undefined, k.feed);
		c.watch('a');
		c.start();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(1);
		setVisibility('hidden');
		await flush();
		// The hidden read is that one session, not the list.
		expect(fetcher).toHaveBeenCalledTimes(2);
		expect(fetcher.mock.calls[1][1]).toMatchObject({ session_id: 'a', limit: 1 });
		fetcher.mockResolvedValue([row({ id: 'a', status: 'running', state: 'waiting', waiting: true })]);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(fetcher).toHaveBeenCalledTimes(2); // no timer
		k.signal();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(3);
		expect(c.rowOf('a')?.state).toBe('waiting');
		setVisibility('visible');
		await flush();
		const afterShow = fetcher.mock.calls.length;
		expect(fetcher.mock.calls[afterShow - 1][1]).toMatchObject({ limit: 200 });
		k.signal();
		await flush();
		expect(fetcher.mock.calls.slice(afterShow).every((c) => (c[1] as { limit: number }).limit === 200)).toBe(true);
		c.destroy();
	});

	it('reads nothing hidden with nothing watched, nor once unwatched or destroyed, and an ended session leaves the open list', async () => {
		const fetcher = vi.fn().mockResolvedValue([row({ id: 'a' })]);
		const k = controlFeed();
		const c = new SessionsController(polls(fetcher), undefined, k.feed);
		c.start();
		await flush();
		setVisibility('hidden');
		await flush();
		k.signal();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(1);
		c.watch('a');
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(2);
		fetcher.mockResolvedValue([row({ id: 'a', status: 'stopped', state: 'stopped' })]);
		k.signal();
		await flush();
		expect(c.rows.some((r) => r.id === 'a')).toBe(false);
		expect(c.rowOf('a')?.state).toBe('stopped');
		c.watch('');
		k.signal();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(3);
		c.watch('a');
		c.destroy();
		k.signal();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(4);
	});
});

describe('SessionsController capped (IMM-2538)', () => {
	const many = (n: number) => Array.from({ length: n }, (_, i) => row({ id: `r${i}` }));

	it('is true when the page came back full, false one row short', async () => {
		const full = new SessionsController(vi.fn().mockResolvedValue(many(200)));
		full.start();
		await flush();
		expect(full.capped).toBe(true);
		full.destroy();
		const short = new SessionsController(vi.fn().mockResolvedValue(many(199)));
		short.start();
		await flush();
		expect(short.capped).toBe(false);
		short.destroy();
	});
});

describe('SessionsController and failed or interrupted sessions (IMM-2618)', () => {
	const failed = (id = 'f') => row({ id, status: 'failed', state: 'failed', detail: 'OOMKilled exit 137' });
	const interrupted = (id = 'i') => row({ id, status: 'interrupted', state: 'interrupted' });

	it('reads the ended ones that are not dismissed as a second read, and lists both kinds', async () => {
		const open = vi.fn().mockResolvedValue([row({ id: 'a', status: 'idle', state: 'idle' })]);
		const ended = vi.fn().mockResolvedValue([failed(), interrupted()]);
		const c = new SessionsController(polls(open, ended));
		c.start();
		await flush();
		expect(open.mock.calls[0][1]).toEqual({ status: ['running', 'queued', 'idle'], mine: true, limit: 200 });
		expect(ended.mock.calls[0][1]).toEqual({ status: ['failed', 'interrupted'], dismissed: 'false', mine: true, updated_since: '2026-11-19T12:00:00.000Z', limit: 200 });
		expect(c.rows.map((r) => r.id)).toEqual(['a', 'i', 'f']);
		c.destroy();
	});

	it('keeps them on every poll, and drops one the server no longer lists', async () => {
		const ended = vi.fn().mockResolvedValue([failed()]);
		const c = new SessionsController(polls(vi.fn().mockResolvedValue([]), ended));
		c.start();
		await flush();
		await vi.advanceTimersByTimeAsync(POLL_MS * 2);
		expect(ended).toHaveBeenCalledTimes(3);
		expect(c.rows.map((r) => r.id)).toEqual(['f']);
		ended.mockResolvedValue([]);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(c.rows).toEqual([]);
		c.destroy();
	});

	it('fails the whole poll, keeping the rows, when only the ended read fails', async () => {
		const ended = vi.fn().mockResolvedValueOnce([failed()]).mockRejectedValue(new Error('503'));
		const c = new SessionsController(polls(vi.fn().mockResolvedValue([]), ended));
		c.start();
		await flush();
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(c.error).toMatch(/Could not refresh/);
		expect(c.rows.map((r) => r.id)).toEqual(['f']);
		c.destroy();
	});

	it('is capped when either read came back full', async () => {
		const many = Array.from({ length: 200 }, (_, i) => failed(`f${i}`));
		const c = new SessionsController(polls(vi.fn().mockResolvedValue([]), vi.fn().mockResolvedValue(many)));
		c.start();
		await flush();
		expect(c.capped).toBe(true);
		c.destroy();
	});

	describe('the 24 hour window (IMM-2647)', () => {
		it('asks for failed and interrupted sessions updated in the last 24 hours, from the clock at each poll', async () => {
			const ended = vi.fn().mockResolvedValue([]);
			const c = new SessionsController(polls(vi.fn().mockResolvedValue([]), ended));
			c.start();
			await flush();
			expect(ended.mock.calls[0][1].updated_since).toBe('2026-11-19T12:00:00.000Z');
			await vi.advanceTimersByTimeAsync(POLL_MS);
			expect(ended.mock.calls[1][1].updated_since).toBe(new Date(Date.now() - 24 * 3600_000).toISOString());
			c.destroy();
		});

		it('lists the failure from 1 hour ago and not the one from 25 hours ago, as a server that honours the bound would', async () => {
			const recent = row({ id: 'recent', status: 'failed', state: 'failed', updated_at: '2026-11-20T11:00:00Z' });
			const old = row({ id: 'old', status: 'failed', state: 'failed', updated_at: '2026-11-19T11:00:00Z' });
			const ended = vi.fn(async (_c: unknown, q: ActivityQuery) => [recent, old].filter((r) => Date.parse(r.updated_at) >= Date.parse(q.updated_since!)));
			const c = new SessionsController(polls(vi.fn().mockResolvedValue([]), ended));
			c.start();
			await flush();
			expect(c.rows.map((r) => r.id)).toEqual(['recent']);
			c.destroy();
		});

		it('does not put an old failed session into the list from the hidden-tab read either', async () => {
			const old = row({ id: 'old', status: 'failed', state: 'failed', updated_at: '2026-11-19T11:00:00Z' });
			const c = new SessionsController(polls(vi.fn().mockResolvedValue([old]), vi.fn().mockResolvedValue([])));
			c.watch('old');
			c.start();
			await flush();
			setVisibility('hidden');
			await vi.advanceTimersByTimeAsync(30_000);
			expect(c.rows).toEqual([]);
			expect(c.found?.id).toBe('old');
			c.destroy();
		});

		it('keeps a failed session that has just been updated, and an open one however old', () => {
			const now = Date.parse('2026-11-20T12:00:00Z');
			expect(inFailedWindow({ status: 'failed', updated_at: '2026-11-19T12:00:01Z' }, now)).toBe(true);
			expect(inFailedWindow({ status: 'interrupted', updated_at: '2026-11-19T11:59:59Z' }, now)).toBe(false);
			expect(inFailedWindow({ status: 'idle', updated_at: '2026-01-01T00:00:00Z' }, now)).toBe(true);
			expect(inFailedWindow({ status: 'failed', updated_at: 'garbage' }, now)).toBe(false);
		});
	});

	it('does not put a dismissed session back when the hidden-tab read asks for it', async () => {
		const open = vi.fn().mockResolvedValue([]);
		const ended = vi.fn().mockResolvedValue([failed()]);
		const c = new SessionsController(polls(open, ended));
		c.watch('f');
		c.start();
		await flush();
		expect(c.rows.map((r) => r.id)).toEqual(['f']);
		ended.mockResolvedValue([]);
		open.mockResolvedValue([]);
		setVisibility('hidden');
		await vi.advanceTimersByTimeAsync(30_000);
		expect(open.mock.calls.at(-1)![1]).toMatchObject({ session_id: 'f', dismissed: 'false' });
		expect(c.rows).toEqual([]);
		c.destroy();
	});
});

describe('SessionsController asks for my sessions only (IMM-2603)', () => {
	it('sends mine on both list reads, so the server cuts the page to sessions I started or joined', async () => {
		const fetcher = vi.fn().mockResolvedValue([]);
		const c = new SessionsController(fetcher as unknown as Fetcher);
		c.start();
		await flush();
		const queries = fetcher.mock.calls.map((x) => x[1] as ActivityQuery);
		expect(queries).toHaveLength(2);
		expect(queries.every((q) => q.mine === true)).toBe(true);
		c.destroy();
	});

	it('sends mine on the hidden-tab title read', async () => {
		const fetcher = vi.fn().mockResolvedValue([row({ id: 'a' })]);
		const c = new SessionsController(polls(fetcher));
		c.watch('a');
		c.start();
		await flush();
		setVisibility('hidden');
		await flush();
		const title = fetcher.mock.calls.find((x) => (x[1] as ActivityQuery).session_id === 'a');
		expect((title?.[1] as ActivityQuery).mine).toBe(true);
		c.destroy();
	});

	it('does not send mine when it looks a session up by id, so a link to one that is not mine still opens', async () => {
		const fetcher = vi.fn().mockResolvedValue([row({ id: 'x', status: 'stopped', state: 'stopped' })]);
		const c = new SessionsController(polls(fetcher));
		await c.find('x');
		expect((fetcher.mock.calls[0][1] as ActivityQuery).mine).toBeUndefined();
		expect(c.rowOf('x')?.id).toBe('x');
		c.destroy();
	});
});

describe('SessionsController invitations (IMM-2609)', () => {
	type InvFetcher = NonNullable<ConstructorParameters<typeof SessionsController>[1]>;
	const ids = (c: SessionsController) => c.invitations.map((i) => i.session_id);
	const make = (invs: ReturnType<typeof inv>[][]) => {
		const f = vi.fn();
		invs.forEach((x) => f.mockResolvedValueOnce(x));
		f.mockResolvedValue(invs[invs.length - 1]);
		return f;
	};
	const sessions = () => vi.fn().mockResolvedValue([]);

	it('reads the invitations with the first poll, and again every POLL_MS', async () => {
		const f = make([[inv('a')], [inv('b'), inv('a')]]);
		const c = new SessionsController(polls(sessions()), f as unknown as InvFetcher);
		c.start();
		await flush();
		expect(ids(c)).toEqual(['a']);
		expect(c.invitationsLoaded).toBe(true);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(ids(c)).toEqual(['b', 'a']);
		c.destroy();
	});

	it('counts only what arrives after the first read as an arrival, and clears them', async () => {
		const f = make([[inv('a')], [inv('b'), inv('a')], [inv('b'), inv('a')]]);
		const c = new SessionsController(polls(sessions()), f as unknown as InvFetcher);
		c.start();
		await flush();
		expect(c.arrived).toEqual([]);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(c.arrived.map((i) => i.session_id)).toEqual(['b']);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(c.arrived).toHaveLength(1);
		c.clearArrived();
		expect(c.arrived).toEqual([]);
		c.destroy();
	});

	it('keeps what it has when a read fails, and does not call that a sessions error', async () => {
		const f = vi.fn().mockResolvedValueOnce([inv('a')]).mockRejectedValue(new Error('offline'));
		const c = new SessionsController(polls(sessions()), f as unknown as InvFetcher);
		c.start();
		await flush();
		await vi.advanceTimersByTimeAsync(POLL_MS * 2);
		expect(ids(c)).toEqual(['a']);
		expect(c.error).toBeNull();
		c.destroy();
	});

	it('follows the stream while the tab is hidden, with no timer, and again once it shows', async () => {
		const f = make([[inv('a')]]);
		const k = controlFeed();
		const c = new SessionsController(polls(sessions()), f as unknown as InvFetcher, k.feed);
		c.start();
		await flush();
		expect(f).toHaveBeenCalledTimes(1);
		setVisibility('hidden');
		await flush();
		const hiddenFrom = f.mock.calls.length;
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(f.mock.calls.length).toBe(hiddenFrom); // no slow poll
		k.signal();
		await flush();
		expect(f.mock.calls.length).toBe(hiddenFrom + 1);
		setVisibility('visible');
		await flush();
		const shown = f.mock.calls.length;
		k.signal();
		await flush();
		expect(f.mock.calls.length).toBe(shown + 1);
		c.destroy();
		k.signal();
		await vi.advanceTimersByTimeAsync(30_000 * 2);
		expect(f.mock.calls.length).toBe(shown + 1);
		expect(k.subscribers()).toBe(0);
	});

	it('joins through the invitation organization client, drops the card now (not when the next read answers) and reads again', async () => {
		const a = inv('a');
		const f = make([[a, inv('b')]]);
		const fetcher = sessions();
		const c = new SessionsController(polls(fetcher), f as unknown as InvFetcher);
		c.start();
		await flush();
		api.createApiClient.mockReturnValue('client-acme');
		api.joinSession.mockResolvedValue(undefined);
		// The read that follows the join is still out: the card must already be gone.
		f.mockReturnValue(new Promise(() => {}));
		const before = fetcher.mock.calls.length;
		const reads = f.mock.calls.length;
		expect(await c.join(a)).toBe(true);
		expect(api.createApiClient).toHaveBeenCalledWith({ organization: 'acme' });
		expect(api.joinSession).toHaveBeenCalledWith('client-acme', 'p-1', 'a');
		expect(ids(c)).toEqual(['b']);
		await flush();
		expect(fetcher.mock.calls.length).toBeGreaterThan(before);
		expect(f.mock.calls.length).toBeGreaterThan(reads);
		expect(c.joiningIDs).toEqual([]);
		c.destroy();
	});

	it('declines through the dismiss route, and a second press while one is in flight sends one request', async () => {
		const a = inv('a');
		const c = new SessionsController(polls(sessions()), make([[a]]) as unknown as InvFetcher);
		c.start();
		await flush();
		let release: () => void = () => {};
		// Only the first call is pending; a call the guard fails to stop resolves at once and trips an assertion.
		api.dismissInvitation.mockReturnValueOnce(new Promise<void>((r) => (release = r))).mockResolvedValue(undefined);
		(c as unknown as { invitationFetcher: () => Promise<unknown[]> }).invitationFetcher = async () => [];
		const first = c.decline(a);
		expect(c.declineIDs).toEqual(['a']);
		expect(await c.decline(a)).toBe(false);
		expect(c.declineIDs).toEqual(['a']);
		expect(api.dismissInvitation).toHaveBeenCalledTimes(1);
		release();
		expect(await first).toBe(true);
		expect(ids(c)).toEqual([]);
		expect(c.declineIDs).toEqual([]);
		c.destroy();
	});

	it('refuses a Join while a Dismiss of the same invitation is out, and the other way round', async () => {
		const a = inv('a');
		const c = new SessionsController(polls(sessions()), make([[a]]) as unknown as InvFetcher);
		c.start();
		await flush();
		(c as unknown as { invitationFetcher: () => Promise<unknown[]> }).invitationFetcher = async () => [];
		let release: () => void = () => {};
		api.dismissInvitation.mockReturnValueOnce(new Promise<void>((r) => (release = r))).mockResolvedValue(undefined);
		api.joinSession.mockResolvedValue(undefined);
		const first = c.decline(a);
		expect(await c.join(a)).toBe(false);
		expect(api.joinSession).not.toHaveBeenCalled();
		release();
		await first;
		const b = inv('b');
		c.invitations = [b];
		let releaseJoin: () => void = () => {};
		api.joinSession.mockReset().mockReturnValueOnce(new Promise<void>((r) => (releaseJoin = r))).mockResolvedValue(undefined);
		api.dismissInvitation.mockReset().mockResolvedValue(undefined);
		const j = c.join(b);
		expect(await c.decline(b)).toBe(false);
		expect(api.dismissInvitation).not.toHaveBeenCalled();
		releaseJoin();
		await j;
		c.destroy();
	});

	it('drops an arrival after the toast window, the organization it is in making no difference, and one the server no longer lists', async () => {
		const f = make([[inv('a')], [inv('b'), inv('c'), inv('a')], [inv('b'), inv('a')]]);
		const c = new SessionsController(polls(sessions()), f as unknown as InvFetcher);
		c.start();
		await flush();
		await vi.advanceTimersByTimeAsync(POLL_MS);
		expect(c.arrived.map((i) => i.session_id)).toEqual(['b', 'c']);
		await vi.advanceTimersByTimeAsync(POLL_MS);
		// c was cancelled before the next read: it is no longer announced.
		expect(c.arrived.map((i) => i.session_id)).toEqual(['b']);
		await vi.advanceTimersByTimeAsync(ARRIVAL_MS);
		expect(c.arrived).toEqual([]);
		c.destroy();
	});

	it('says why a Join failed and keeps the card, but a 409 means it is no longer open and drops it', async () => {
		const c = new SessionsController(polls(sessions()), make([[inv('a'), inv('b')]]) as unknown as InvFetcher);
		c.start();
		await flush();
		api.joinSession.mockRejectedValueOnce(new Error('boom'));
		expect(await c.join(c.invitations[0])).toBe(false);
		expect(c.invitationErrors['a']).toBe('Could not join the session. Try again.');
		expect(ids(c)).toEqual(['a', 'b']);
		api.joinSession.mockRejectedValueOnce(new ApiError(409, 'POST', undefined));
		expect(await c.join(c.invitations[1])).toBe(false);
		expect(c.invitationErrors['b']).toBe('This invitation is no longer open.');
		expect(ids(c)).toEqual(['a']);
		api.dismissInvitation.mockRejectedValueOnce(new ApiError(403, 'POST', undefined));
		await c.decline(c.invitations[0]);
		expect(c.invitationErrors['a']).toBe('You cannot answer this invitation.');
		c.destroy();
	});
});

describe('SessionsController on listing signals (IMM-2831)', () => {
	it('on an events signal reads only the open set and keeps the ended rows; a structure signal reads both', async () => {
		const subs: Array<(r: 'structure' | 'events') => void> = [];
		const signal = (r: 'structure' | 'events') => subs.forEach((f) => f(r));
		const feed = { live: () => true, subscribe: (s: (typeof subs)[0]) => (subs.push(s), () => {}) };
		const failed = row({ id: 'f', status: 'failed', state: 'failed' });
		const fetcher = vi.fn(async (_c: unknown, q: ActivityQuery = {}) => (q.status?.includes('failed') ? [failed] : [row({ id: 'o' })]));
		const c = new SessionsController(fetcher as unknown as Fetcher, undefined, feed);
		c.start();
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(2);
		signal('events');
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(3);
		expect(fetcher.mock.calls[2][1]?.status).toEqual(['running', 'queued', 'idle']);
		expect(c.rows.map((r) => r.id).sort()).toEqual(['f', 'o']);
		signal('structure');
		await flush();
		expect(fetcher).toHaveBeenCalledTimes(5);
		c.destroy();
	});
});

describe('SessionsController after the stream is over (IMM-2831)', () => {
	it('says it is signed out, not "Retrying", once the server ends the stream for good, and reads nothing more', async () => {
		const ends: Array<() => void> = [];
		const k = controlFeed();
		const feed = { ...k.feed, subscribe: (s: Parameters<typeof k.feed.subscribe>[0], l?: Parameters<typeof k.feed.subscribe>[1], o?: Parameters<typeof k.feed.subscribe>[2]) => (o?.onEnded && ends.push(o.onEnded), k.feed.subscribe(s, l, o)) };
		const fetcher = vi.fn().mockResolvedValue([row({ id: 'a' })]);
		const c = new SessionsController(polls(fetcher), undefined, feed);
		c.start();
		await flush();
		expect(c.error).toBeNull();
		ends.forEach((f) => f());
		expect(c.error).toBe(SIGNED_OUT);
		expect(c.error).not.toMatch(/Retrying/);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(fetcher).toHaveBeenCalledTimes(1);
		c.destroy();
	});
});

describe('SessionsController failed-window expiry (IMM-2831)', () => {
	it('reads again just after a held failed row passes 24 hours, and the row drops', async () => {
		const k = controlFeed();
		// Updated 23 h 59 min 30 s before the fixed clock: it leaves the window in 30 s.
		const updated_at = new Date(Date.now() - 24 * 3600_000 + 30_000).toISOString();
		const failed = row({ id: 'f', status: 'failed', state: 'failed', updated_at });
		let ended = [failed];
		const fetcher = vi.fn(async (_c: unknown, q: ActivityQuery = {}) => (q.status?.includes('failed') ? ended : []));
		const c = new SessionsController(fetcher as unknown as Fetcher, undefined, k.feed);
		c.start();
		await flush();
		expect(c.rows.map((r) => r.id)).toEqual(['f']);
		const before = fetcher.mock.calls.length;
		await vi.advanceTimersByTimeAsync(30_000);
		expect(fetcher.mock.calls.length).toBe(before); // not at the edge itself: a second later
		ended = [];
		await vi.advanceTimersByTimeAsync(2000);
		expect(fetcher.mock.calls.length).toBe(before + 2);
		expect(c.rows).toEqual([]);
		c.destroy();
	});
});
