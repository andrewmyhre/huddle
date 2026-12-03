import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MIN_LIVED_MS, createListingFeed, LISTING_STREAM_URL } from '$lib/listingFeed';
import { sourceFactory } from '$lib/testing/fakeEventSource';

beforeEach(() => vi.useFakeTimers());
afterEach(() => vi.useRealTimers());

function doc(state = 'visible') {
	let fn: (() => void) | null = null;
	return {
		visibilityState: state,
		addEventListener: (_: 'visibilitychange', l: () => void) => (fn = l),
		removeEventListener: () => (fn = null),
		fire(next: string) {
			this.visibilityState = next;
			fn?.();
		}
	};
}

describe('the listing feed (IMM-2649)', () => {
	it('opens one stream for any number of subscribers, closes it with the last, and signals each of them', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc() });
		const a = vi.fn();
		const b = vi.fn();
		const offA = feed.subscribe(a);
		const offB = feed.subscribe(b);
		expect(f.made).toHaveLength(1);
		expect(f.made[0].url).toBe(LISTING_STREAM_URL);
		f.last.listing();
		expect([a.mock.calls.length, b.mock.calls.length]).toEqual([1, 1]);
		offA();
		expect(f.last.closed).toBe(false);
		f.last.listing();
		expect([a.mock.calls.length, b.mock.calls.length]).toEqual([1, 2]);
		offB();
		expect(f.last.closed).toBe(true);
	});

	it('is live once the stream has spoken, and not while it reconnects or is closed', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc() });
		const lives: boolean[] = [];
		const off = feed.subscribe(() => {}, (l) => lives.push(l));
		expect(feed.live()).toBe(false);
		f.last.listing();
		expect(feed.live()).toBe(true);
		vi.advanceTimersByTime(MIN_LIVED_MS);
		f.last.drop(); // the server ends a stream every few minutes
		expect(feed.live()).toBe(false);
		f.last.listing();
		expect(feed.live()).toBe(true);
		expect(lives).toEqual([true, false, true]);
		off();
		expect(feed.live()).toBe(false);
	});

	it('reopens at once after a stream that was up has ended, and signals on its first listing', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc(), retryMs: 1000 });
		const signal = vi.fn();
		feed.subscribe(signal);
		f.last.listing();
		vi.advanceTimersByTime(5 * 60_000); // the server's five minutes
		f.last.drop();
		expect(f.made).toHaveLength(2); // no wait, no fallback
		expect(f.made[0].closed).toBe(true);
		signal.mockClear();
		f.last.listing(); // the read for whatever changed meanwhile
		expect(signal).toHaveBeenCalledTimes(1);
	});

	it('backs off, not at once, after a stream that dropped within seconds or never came up', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc(), retryMs: 1000 });
		feed.subscribe(() => {});
		f.last.drop(); // never spoke
		expect(f.made).toHaveLength(1);
		vi.advanceTimersByTime(1000);
		expect(f.made).toHaveLength(2);
		f.last.listing();
		vi.advanceTimersByTime(MIN_LIVED_MS - 1);
		f.last.drop(); // spoke, then dropped too soon: a loop must not run hot
		expect(f.made).toHaveLength(2);
		vi.advanceTimersByTime(1000);
		expect(f.made).toHaveLength(3);
	});

	it('keeps the stream open for a hidden-tab subscriber, and closes it when the last one leaves', () => {
		const f = sourceFactory();
		let visibility = 'visible';
		const listeners: Array<() => void> = [];
		const d = { get visibilityState() { return visibility; }, addEventListener: (_: string, l: () => void) => listeners.push(l), removeEventListener() {} };
		const feed = createListingFeed({ create: f.create, doc: d as never });
		const offA = feed.subscribe(() => {});
		const offB = feed.subscribe(() => {}, undefined, { whileHidden: true });
		visibility = 'hidden';
		listeners.forEach((l) => l());
		expect(f.last.closed).toBe(false);
		offB();
		expect(f.last.closed).toBe(true);
		offA();
	});

	it('reopens with a doubling delay when the browser gives up, and signals on the first listing after', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc(), retryMs: 1000, maxRetryMs: 3000 });
		const signal = vi.fn();
		feed.subscribe(signal);
		f.last.listing();
		f.last.giveUp();
		expect(f.made).toHaveLength(1);
		vi.advanceTimersByTime(999);
		expect(f.made).toHaveLength(1);
		vi.advanceTimersByTime(1);
		expect(f.made).toHaveLength(2);
		f.last.giveUp();
		vi.advanceTimersByTime(1999);
		expect(f.made).toHaveLength(2);
		vi.advanceTimersByTime(1);
		expect(f.made).toHaveLength(3);
		f.last.giveUp();
		vi.advanceTimersByTime(3000); // capped, not 4000
		expect(f.made).toHaveLength(4);
		signal.mockClear();
		f.last.listing();
		expect(signal).toHaveBeenCalledTimes(1);
		expect(feed.live()).toBe(true);
	});

	it('tells a subscriber when the server ends the stream for good, and not for a retryable error', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc(), retryMs: 1000 });
		const ended = vi.fn();
		feed.subscribe(() => {}, undefined, { onEnded: ended });
		f.last.listing();
		f.last.frame({ reason: 'unauthorized', retry: true });
		expect(ended).not.toHaveBeenCalled();
		vi.advanceTimersByTime(1000);
		f.last.listing();
		f.last.frame({ reason: 'unauthorized', retry: false });
		expect(ended).toHaveBeenCalledTimes(1);
	});

	it('does not reopen after a final error frame, but does after a retryable one', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc(), retryMs: 1000 });
		feed.subscribe(() => {});
		f.last.listing();
		f.last.frame({ reason: 'unauthorized', retry: true });
		vi.advanceTimersByTime(1000);
		expect(f.made).toHaveLength(2);
		f.last.listing();
		f.last.frame({ reason: 'unauthorized', retry: false });
		vi.advanceTimersByTime(120_000);
		expect(f.made).toHaveLength(2);
		expect(feed.live()).toBe(false);
	});

	it('closes while the tab is hidden and reopens when it shows', () => {
		const f = sourceFactory();
		const d = doc();
		const feed = createListingFeed({ create: f.create, doc: d });
		feed.subscribe(() => {});
		f.last.listing();
		d.fire('hidden');
		expect(f.made[0].closed).toBe(true);
		expect(feed.live()).toBe(false);
		d.fire('visible');
		expect(f.made).toHaveLength(2);
	});

	it('opens nothing without EventSource, and stays not live', () => {
		const feed = createListingFeed({ create: () => undefined as never, doc: doc() });
		const off = feed.subscribe(() => {});
		expect(feed.live()).toBe(false);
		off();
	});

	it('passes the reason of each listing event, and reads an odd one as structure', () => {
		const f = sourceFactory();
		const feed = createListingFeed({ create: f.create, doc: doc() });
		const got: string[] = [];
		feed.subscribe((r) => got.push(r));
		f.last.listing('events');
		f.last.listing('structure');
		// A frame with no data, or data that is not JSON, reads everything.
		(f.last as unknown as { emit: (t: string, d?: string) => void }).emit('listing');
		(f.last as unknown as { emit: (t: string, d?: string) => void }).emit('listing', 'not json');
		expect(got).toEqual(['events', 'structure', 'structure', 'structure']);
	});
});
