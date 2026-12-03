import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { createListingFeed } from '$lib/listingFeed';
import { createLivePoller } from '$lib/livePoller';
import { sourceFactory } from '$lib/testing/fakeEventSource';

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

const hidden = { visibilityState: 'visible', addEventListener() {}, removeEventListener() {} };

function rig() {
	const f = sourceFactory();
	const feed = createListingFeed({ create: f.create, doc: hidden, retryMs: 5000 });
	const reads: number[] = [];
	let n = 0;
	let hold: (() => void) | null = null;
	let fail = false;
	const poller = createLivePoller(
		async () => {
			reads.push(++n);
			if (hold) await new Promise<void>((r) => (hold = r));
			if (fail) throw new Error('down');
		},
		{ retryMs: 1000, feed }
	);
	return {
		f,
		feed,
		reads,
		poller,
		holdReads: () => (hold = () => {}),
		release: () => {
			const h = hold;
			hold = null;
			h?.();
		},
		failReads: (v: boolean) => (fail = v)
	};
}

describe('the live poller (IMM-2649)', () => {
	it('reads once at start, then only on a signal: no timed read while the stream is live', async () => {
		const r = rig();
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(1);
		r.f.last.listing(); // the first listing after connecting is a signal too
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(2);
		await vi.advanceTimersByTimeAsync(60_000 - 1);
		expect(r.reads).toHaveLength(2);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(3);
		r.poller.stop();
	});

	it('makes no read while the stream is down: the reconnect signal reads', async () => {
		const r = rig();
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(1);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.reads).toHaveLength(1);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(2);
		r.f.last.drop();
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.reads).toHaveLength(2);
		r.poller.stop();
	});

	it('a signal during a read is read once after it, not by aborting it', async () => {
		const r = rig();
		r.holdReads();
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(1);
		r.f.last.listing();
		r.f.last.listing();
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(1);
		r.release();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(2); // one more read, for the three signals
		r.release();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(2);
		r.poller.stop();
	});

	it('retries a failed read after a backoff even while the stream is live', async () => {
		const r = rig();
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		const base = r.reads.length;
		r.failReads(true);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(base + 1);
		await vi.advanceTimersByTimeAsync(1999);
		expect(r.reads).toHaveLength(base + 1);
		await vi.advanceTimersByTimeAsync(1);
		expect(r.reads).toHaveLength(base + 2);
		await vi.advanceTimersByTimeAsync(3999); // doubled
		expect(r.reads).toHaveLength(base + 2);
		await vi.advanceTimersByTimeAsync(1);
		expect(r.reads).toHaveLength(base + 3);
		r.poller.stop();
	});

	it('now() reads at once; stop() reads no more and closes the stream', async () => {
		const r = rig();
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		const base = r.reads.length;
		r.poller.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(base + 1);
		r.poller.stop();
		expect(r.poller.running()).toBe(false);
		expect(r.f.last.closed).toBe(true);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.reads).toHaveLength(base + 1);
		r.poller.now(); // not running: nothing
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(base + 1);
	});

	it('makes no timed read however long a live stream is quiet', async () => {
		const r = rig();
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(2);
		await vi.advanceTimersByTimeAsync(60 * 60_000);
		expect(r.reads).toHaveLength(2);
		r.poller.stop();
	});

	it('does not retry a failed read while the stream is down; the reconnect reads', async () => {
		const r = rig();
		r.failReads(true);
		r.poller.start();
		await vi.advanceTimersByTimeAsync(0);
		await vi.advanceTimersByTimeAsync(10 * 60_000);
		expect(r.reads).toHaveLength(1);
		r.failReads(false);
		r.f.last.listing();
		await vi.advanceTimersByTimeAsync(0);
		expect(r.reads).toHaveLength(2);
		r.poller.stop();
	});

	it('tells each read why it runs, and structure wins over events when both arrive during one read', async () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: hidden });
		const reasons: (string | undefined)[] = [];
		let hold: (() => void) | null = null;
		const poller = createLivePoller(
			async (run) => {
				reasons.push(run.reason);
				if (hold) await new Promise<void>((res) => (hold = res));
			},
			{ feed }
		);
		poller.start();
		await vi.advanceTimersByTimeAsync(0);
		f.last.listing('events');
		await vi.advanceTimersByTimeAsync(0);
		hold = () => {};
		f.last.listing('structure');
		await vi.advanceTimersByTimeAsync(0);
		f.last.listing('events');
		f.last.listing('structure');
		f.last.listing('events');
		const h = hold as () => void;
		hold = null;
		h();
		await vi.advanceTimersByTimeAsync(0);
		expect(reasons).toEqual(['start', 'events', 'structure', 'structure']);
		poller.now();
		await vi.advanceTimersByTimeAsync(0);
		expect(reasons[reasons.length - 1]).toBe('now');
		poller.stop();
	});
});
