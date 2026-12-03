import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type { ActivityQuery } from '$lib/api';
import { createListingFeed } from '$lib/listingFeed';
import { sourceFactory } from '$lib/testing/fakeEventSource';
import { inv } from '$lib/testing/invitationFixtures';
import { sessionRow as row } from '$lib/testing/sessionFixtures';
import { ARRIVAL_MS, SessionsController } from './sessionsController.svelte';
import type { DashboardSession } from '$lib/sessions';

// The sessions list on the listing stream (IMM-2649): no timed requests while the stream is up, a change shows on the
// next signal, and a stream that is down reads nothing until it reconnects.

beforeEach(() => {
	vi.useFakeTimers({ now: Date.parse('2026-11-20T12:00:00Z') });
});
afterEach(() => {
	vi.useRealTimers();
});

const flush = () => vi.advanceTimersByTimeAsync(0);
const visible = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };

function rig() {
	const src = sourceFactory();
	const feed = createListingFeed({ create: src.create, doc: visible });
	let open: DashboardSession[] = [];
	let ended: DashboardSession[] = [];
	let invitations = [] as ReturnType<typeof inv>[];
	const queries: ActivityQuery[] = [];
	const fetcher = vi.fn(async (_c: unknown, q: ActivityQuery = {}) => {
		queries.push(q);
		return q.dismissed === 'false' && q.status?.includes('failed') && !q.session_id ? ended : open;
	});
	const invFetcher = vi.fn(async () => invitations);
	const c = new SessionsController(fetcher as never, invFetcher as never, feed);
	return {
		src,
		c,
		fetcher,
		invFetcher,
		queries,
		set: (o: DashboardSession[], e: DashboardSession[] = []) => {
			open = o;
			ended = e;
		},
		setInvitations: (i: ReturnType<typeof inv>[]) => (invitations = i),
		requests: () => fetcher.mock.calls.length + invFetcher.mock.calls.length
	};
}

describe('the sessions list on the listing stream', () => {
	it('makes no timed requests while the stream is up', async () => {
		const r = rig();
		r.set([row({ id: 'a' })]);
		r.c.start();
		await flush();
		r.src.last.listing();
		await flush();
		const settled = r.requests();
		expect(settled).toBeGreaterThan(0);
		await vi.advanceTimersByTimeAsync(60 * 60_000);
		expect(r.requests()).toBe(settled); // an hour of quiet: no request
		r.c.destroy();
	});

	it('skips the invitations read when a run only stored events, and reads them for a change of structure', async () => {
		const r = rig();
		r.c.start();
		await flush();
		r.src.last.listing();
		await flush();
		const inv0 = r.invFetcher.mock.calls.length;
		const list0 = r.fetcher.mock.calls.length;
		r.src.last.listing('events');
		await flush();
		expect(r.fetcher.mock.calls.length).toBeGreaterThan(list0);
		expect(r.invFetcher.mock.calls.length).toBe(inv0);
		r.src.last.listing('structure');
		await flush();
		expect(r.invFetcher.mock.calls.length).toBe(inv0 + 1);
		r.c.destroy();
	});

	it('shows a new, an ended and a renamed session on the next signal, without a poll', async () => {
		const r = rig();
		r.set([row({ id: 'a', title: 'First' })]);
		r.c.start();
		await flush();
		r.src.last.listing();
		await flush();
		expect(r.c.rows.map((x) => x.id)).toEqual(['a']);
		const before = r.requests();

		// New.
		r.set([row({ id: 'a', title: 'First' }), row({ id: 'b', title: 'Second' })]);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.c.rows.map((x) => x.id).sort()).toEqual(['a']); // nothing without a signal
		expect(r.requests()).toBe(before);
		r.src.last.listing();
		await flush();
		expect(r.c.rows.map((x) => x.id).sort()).toEqual(['a', 'b']);

		// Renamed.
		r.set([row({ id: 'a', title: 'First, renamed' }), row({ id: 'b', title: 'Second' })]);
		r.src.last.listing();
		await flush();
		expect(r.c.rows.find((x) => x.id === 'a')?.title).toBe('First, renamed');

		// Ended: a stopped session leaves the open list.
		r.set([row({ id: 'b', title: 'Second' })]);
		r.src.last.listing();
		await flush();
		expect(r.c.rows.map((x) => x.id)).toEqual(['b']);
		r.c.destroy();
	});

	it('keeps the failed window and the mine filter on each signal read', async () => {
		const r = rig();
		r.set([], [row({ id: 'f', status: 'failed', state: 'failed' })]);
		r.c.start();
		await flush();
		r.src.last.listing();
		await flush();
		expect(r.c.rows.map((x) => x.id)).toEqual(['f']);
		const failed = r.queries.filter((q) => q.dismissed === 'false');
		expect(failed.length).toBeGreaterThan(1);
		for (const q of failed) expect(q).toMatchObject({ status: ['failed', 'interrupted'], mine: true, limit: 200 });
		expect(failed.every((q) => Boolean(q.updated_since))).toBe(true);
		r.c.destroy();
	});

	it('announces an invitation that arrives on a signal, once, and drops it after its window', async () => {
		const r = rig();
		r.c.start();
		await flush();
		r.src.last.listing();
		await flush();
		expect(r.c.invitationsLoaded).toBe(true);
		expect(r.c.arrived).toHaveLength(0);
		r.setInvitations([inv('c-1')]);
		r.src.last.listing();
		await flush();
		expect(r.c.invitations.map((i) => i.session_id)).toEqual(['c-1']);
		expect(r.c.arrived.map((i) => i.session_id)).toEqual(['c-1']);
		r.src.last.listing(); // the same invitation again is not news
		await flush();
		expect(r.c.arrived).toHaveLength(1);
		await vi.advanceTimersByTimeAsync(ARRIVAL_MS);
		expect(r.c.arrived).toHaveLength(0);
		r.c.destroy();
	});

	it('reads nothing while the stream is down and once when it reconnects', async () => {
		const r = rig();
		r.set([row({ id: 'a' })]);
		r.c.start();
		await flush();
		const first = r.requests();
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.requests()).toBe(first); // no fallback poll
		r.set([row({ id: 'a' }), row({ id: 'b' })]);
		r.src.last.listing(); // the first event of a (re)connect is a signal
		await flush();
		expect(r.c.rows.map((x) => x.id).sort()).toEqual(['a', 'b']);
		r.src.last.drop();
		const up = r.requests();
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.requests()).toBe(up);
		r.c.destroy();
	});

	it('reads once when the oldest failed row leaves the 24 h window, and not before', async () => {
		const r = rig();
		const updated = new Date(Date.now() - 23 * 3600_000).toISOString();
		r.set([], [row({ id: 'f', status: 'failed', state: 'failed', updated_at: updated })]);
		r.c.start();
		await flush();
		r.src.last.listing();
		await flush();
		expect(r.c.rows.map((x) => x.id)).toEqual(['f']);
		const before = r.fetcher.mock.calls.length;
		await vi.advanceTimersByTimeAsync(3600_000 - 2000); // an hour less two seconds: just inside
		expect(r.fetcher.mock.calls.length).toBe(before);
		r.set([], []); // the server has dropped it by now
		await vi.advanceTimersByTimeAsync(3000);
		expect(r.fetcher.mock.calls.length).toBe(before + 2); // the one read: open set and ended set
		expect(r.c.rows).toEqual([]);
		await vi.advanceTimersByTimeAsync(10 * 60 * 60_000);
		expect(r.fetcher.mock.calls.length).toBe(before + 2); // nothing re-armed with no failed row held
		r.c.destroy();
	});
});
