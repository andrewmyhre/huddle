import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { getSession, listRequests, listSessionEvents, listSessionEventsBefore, listSessionPage, type LabEvent, type Session } from '$lib/api';
import { SessionController, STREAM_BATCH_MAX, STREAM_BATCH_MS } from './sessionController.svelte';
import { LIVE_EVENTS_CAP, LIVE_EVENTS_SLACK, trimHeld } from './sessionState';

// IMM-2823: a session left open on a live stream holds a bounded number of events, and the stream applies them in batches.

vi.mock('$lib/api', async (importOriginal) => {
	const original = await importOriginal<typeof import('$lib/api')>();
	return { ...original, listSessionPage: vi.fn(), listProjectProviders: vi.fn(), getSession: vi.fn(), listSessionEvents: vi.fn(), listSessionEventsBefore: vi.fn(), listRequests: vi.fn() };
});

class FakeES {
	static all: FakeES[] = [];
	closed = false;
	private ls = new Map<string, ((ev: Event) => void)[]>();
	constructor(public url: string) {
		FakeES.all.push(this);
	}
	addEventListener(t: string, f: (ev: Event) => void) {
		this.ls.set(t, [...(this.ls.get(t) ?? []), f]);
	}
	close() {
		this.closed = true;
	}
	fire(t: string, ev: Event) {
		for (const f of this.ls.get(t) ?? []) f(ev);
	}
	send(seq: number) {
		this.fire('message', new MessageEvent('message', { data: JSON.stringify({ seq, kind: 'tool_started', event: {}, received_at: 't' }) }));
	}
	frame(t: 'end' | 'skipped', data: unknown) {
		this.fire(t, new MessageEvent(t, { data: JSON.stringify(data) }));
	}
}
const cur = () => FakeES.all[FakeES.all.length - 1];
const tick = (ms = 0) => vi.advanceTimersByTimeAsync(ms);
const conv = { id: 'a', title: 'a', status: 'running', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session;
const ev = (seq: number) => ({ seq, kind: 'message', received_at: '2026-01-01T00:00:00Z', event: {} }) as unknown as LabEvent;
const evs = (from: number, to: number) => Array.from({ length: to - from + 1 }, (_, i) => ev(from + i));

beforeEach(() => {
	vi.useFakeTimers();
	FakeES.all = [];
	vi.stubGlobal('EventSource', FakeES);
	vi.mocked(getSession).mockReset().mockResolvedValue({ session: { ...conv, last_seq: 3 }, messages: [], view: { roots: [] } } as never);
	vi.mocked(listSessionEventsBefore).mockReset().mockResolvedValue({ events: evs(1, 3), next_after_seq: 3, has_more: false, has_older: false } as never);
	vi.mocked(listSessionEvents).mockReset().mockResolvedValue({ events: [], next_after_seq: 3 } as never);
	vi.mocked(listSessionPage).mockReset().mockResolvedValue({ sessions: [] } as never);
	vi.mocked(listRequests).mockReset().mockResolvedValue({ requests: [] } as never);
});
afterEach(() => {
	vi.unstubAllGlobals();
	vi.useRealTimers();
});

async function openLive() {
	const ctrl = new SessionController('p');
	ctrl.openSession(conv);
	await tick();
	return ctrl;
}
/** Stream seqs from..to as one backlog, applied by the batch timer. */
async function stream(from: number, to: number) {
	for (let q = from; q <= to; q++) cur().send(q);
	await tick(STREAM_BATCH_MS);
}

describe('trimHeld (IMM-2823)', () => {
	it('keeps up to eventCap + LIVE_EVENTS_SLACK, then drops the oldest down to eventCap and says older exist', () => {
		const s = { events: evs(1, LIVE_EVENTS_CAP + LIVE_EVENTS_SLACK), eventCap: LIVE_EVENTS_CAP, hasOlder: false, windowStart: 1 };
		expect(trimHeld(s)).toBe(0);
		expect(s.events).toHaveLength(LIVE_EVENTS_CAP + LIVE_EVENTS_SLACK);
		expect(s.hasOlder).toBe(false);
		s.events.push(ev(LIVE_EVENTS_CAP + LIVE_EVENTS_SLACK + 1));
		expect(trimHeld(s)).toBe(LIVE_EVENTS_SLACK + 1);
		expect(s.events).toHaveLength(LIVE_EVENTS_CAP);
		expect(s.events[0].seq).toBe(LIVE_EVENTS_SLACK + 2);
		expect(s.events[s.events.length - 1].seq).toBe(LIVE_EVENTS_CAP + LIVE_EVENTS_SLACK + 1);
		expect(s.hasOlder).toBe(true);
		// What scrolling up brings back from before it is history, not news.
		expect(s.windowStart).toBe(LIVE_EVENTS_SLACK + 2);
	});

	it('the bound is 1000 events (one opening stretch) with 500 of slack', () => {
		expect(LIVE_EVENTS_CAP).toBe(1000);
		expect(LIVE_EVENTS_SLACK).toBe(500);
	});
});

describe('a session streaming for a day holds a bounded number of events (IMM-2823)', () => {
	it('a day of streamed events leaves at most cap + slack held, the newest kept and the rest older history', async () => {
		const ctrl = await openLive();
		// 20,000 events, in backlogs of 1,000, as a phone waking every so often would get them.
		for (let from = 4; from < 20004; from += 1000) await stream(from, from + 999);
		const s = ctrl.session!;
		expect(s.events.length).toBeLessThanOrEqual(LIVE_EVENTS_CAP + LIVE_EVENTS_SLACK);
		expect(s.events.length).toBeGreaterThanOrEqual(LIVE_EVENTS_CAP);
		expect(s.events[s.events.length - 1].seq).toBe(20003);
		expect(s.afterSeq).toBe(20003);
		// Still in order and contiguous: nothing dropped from the middle.
		expect(s.events.every((e, i) => i === 0 || e.seq === s.events[i - 1].seq + 1)).toBe(true);
		expect(s.hasOlder).toBe(true);
		ctrl.destroy();
	});

	it('a stretch the reader loaded by scrolling up survives the next arrivals (up to the slack)', async () => {
		const ctrl = await openLive();
		await stream(4, 2600);
		const s = ctrl.session!;
		const oldest = s.events[0].seq;
		vi.mocked(listSessionEventsBefore).mockResolvedValueOnce({ events: evs(oldest - 1000, oldest - 1), next_after_seq: oldest - 1, has_older: true } as never);
		await ctrl.loadOlder();
		expect(s.events[0].seq).toBe(oldest - 1000);
		await stream(2601, 2700);
		expect(s.events[0].seq).toBe(oldest - 1000);
		expect(s.events[s.events.length - 1].seq).toBe(2700);
		ctrl.destroy();
	});
});

describe('loading older history while the stream trims (IMM-2823)', () => {
	it('a trim during the read discards the page and reads again from the new oldest, so no gap is left', async () => {
		const ctrl = await openLive();
		await stream(4, 1600);
		const s = ctrl.session!;
		const first = s.events[0].seq;
		expect(s.hasOlder).toBe(true);
		let release!: () => void;
		let now = 0;
		vi.mocked(listSessionEventsBefore)
			.mockImplementationOnce(() => new Promise((r) => (release = () => r({ events: evs(1, first - 1), next_after_seq: first - 1, has_older: false } as never))))
			.mockImplementationOnce(async () => ({ events: evs(now - 1000, now - 1), next_after_seq: now - 1, has_older: true }) as never);
		const loading = ctrl.loadOlder();
		// The stream runs past the slack while the read is out: the oldest held go.
		await stream(1601, 2200);
		now = s.events[0].seq;
		expect(now).toBeGreaterThan(first);
		release();
		await loading;
		const calls = vi.mocked(listSessionEventsBefore).mock.calls;
		expect(calls[calls.length - 2][3]).toBe(first);
		expect(calls[calls.length - 1][3]).toBe(now);
		expect(s.events[0].seq).toBe(now - 1000);
		expect(s.events.every((e, i) => i === 0 || e.seq === s.events[i - 1].seq + 1)).toBe(true);
		expect(s.hasOlder).toBe(true);
		ctrl.destroy();
	});

	it('trimmed under both reads: nothing is prepended and older history is still offered', async () => {
		const ctrl = await openLive();
		await stream(4, 1600);
		const s = ctrl.session!;
		const releases: (() => void)[] = [];
		vi.mocked(listSessionEventsBefore).mockImplementation(
			() => new Promise((r) => releases.push(() => r({ events: evs(1, 600), next_after_seq: 600, has_older: false } as never)))
		);
		const loading = ctrl.loadOlder();
		await stream(1601, 2200);
		releases.shift()!();
		await tick();
		await stream(2201, 2800);
		const held = s.events[0].seq;
		releases.shift()!();
		await loading;
		expect(releases).toHaveLength(0);
		expect(s.events[0].seq).toBe(held);
		expect(s.events.every((e, i) => i === 0 || e.seq === s.events[i - 1].seq + 1)).toBe(true);
		expect(s.hasOlder).toBe(true);
		expect(s.loadingOlder).toBe(false);
		ctrl.destroy();
	});
});

describe('streamed events are applied in batches (IMM-2823)', () => {
	it('events wait for the batch timer and then land together', async () => {
		const ctrl = await openLive();
		cur().send(4);
		cur().send(5);
		cur().send(6);
		await tick(STREAM_BATCH_MS - 1);
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual([1, 2, 3]);
		await tick(1);
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual([1, 2, 3, 4, 5, 6]);
		ctrl.destroy();
	});

	it('a batch of STREAM_BATCH_MAX is applied at once, without waiting', async () => {
		const ctrl = await openLive();
		for (let q = 4; q < 4 + STREAM_BATCH_MAX; q++) cur().send(q);
		expect(ctrl.session!.events).toHaveLength(3 + STREAM_BATCH_MAX);
		expect(STREAM_BATCH_MAX).toBe(500);
		ctrl.destroy();
	});

	it('a skipped frame applies the batch first, so the events before it are kept', async () => {
		const ctrl = await openLive();
		cur().send(4);
		cur().frame('skipped', { seq: 5 });
		cur().send(6);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual([1, 2, 3, 4, 6]);
		ctrl.destroy();
	});

	it('an end frame applies the batch at once', async () => {
		const ctrl = await openLive();
		cur().send(4);
		cur().frame('end', { status: 'idle' });
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual([1, 2, 3, 4]);
		ctrl.destroy();
	});

	it('switching sessions mid-batch does not carry the first session\'s events into the second', async () => {
		vi.mocked(getSession).mockImplementation(async (_c, _p, id) => ({ session: { ...conv, id, last_seq: 3 }, messages: [], view: { roots: [] } }) as never);
		const ctrl = await openLive();
		cur().send(100);
		ctrl.openSession({ ...conv, id: 'b' } as Session);
		await tick();
		expect(ctrl.session!.id).toBe('b');
		cur().send(4);
		await tick(STREAM_BATCH_MS);
		expect(ctrl.session!.events.map((e) => e.seq)).toEqual([1, 2, 3, 4]);
		ctrl.destroy();
	});

	it('closing the session drops the unapplied batch and its timer', async () => {
		const ctrl = await openLive();
		const s = ctrl.session!;
		cur().send(4);
		ctrl.closeSession();
		expect(vi.getTimerCount()).toBe(0);
		await tick(STREAM_BATCH_MS);
		expect(s.events.map((e) => e.seq)).toEqual([1, 2, 3]);
		ctrl.destroy();
	});
});
