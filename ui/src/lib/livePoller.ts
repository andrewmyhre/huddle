import { POLL_MAX_MS, POLL_MS, type Poller, type PollRun } from '$lib/activity';
import { listingFeed, type ListingFeed } from '$lib/listingFeed';

export interface LivePollerOptions {
	/** The first wait after a failed read while the stream is up; it doubles per failure in a row, up to POLL_MAX_MS. */
	retryMs?: number;
	/** Keep the stream open while the tab is hidden, because this list follows it there (the tab title). */
	whileHidden?: boolean;
	/** Called when the stream is ended for good (access withdrawn): nothing will signal again until the page reloads. */
	onEnded?: () => void;
	feed?: ListingFeed;
}

/**
 * A Poller (createPoller's interface) whose reads are driven by the listing stream only (IMM-2649, IMM-2831):
 * - start() reads at once, then reads again on each stream signal, the first one after every (re)connect included,
 *   so a change made while the stream was down is read. No read is ever made on a timer to "check".
 * - While the stream is down nothing is read: the feed reconnects with a backoff and its first signal reads.
 * - A signal that arrives while a read is in flight is remembered and read once that read ends, so a busy run does
 *   not starve a list by aborting each read; now() (a person's action) does abort and restart.
 * - A read that FAILED while the stream is up is retried after a backoff (that is a retry, not a poll: it stops at the
 *   first success). While the stream is down it is not retried; the reconnect's signal reads.
 */
export function createLivePoller(tick: (run: PollRun) => Promise<void>, o: LivePollerOptions = {}): Poller {
	const retryMs = o.retryMs ?? POLL_MS;
	const feed = o.feed ?? listingFeed;
	let timer: ReturnType<typeof setTimeout> | null = null;
	let generation = 0;
	let on = false;
	let failures = 0;
	let dirty = false;
	let dirtyReason: 'structure' | 'events' = 'events';
	let inFlight: AbortController | null = null;
	let unsubscribe: (() => void) | null = null;

	const clearTimer = () => {
		if (timer) clearTimeout(timer);
		timer = null;
	};
	const schedule = (gen: number, failed: boolean) => {
		clearTimer();
		if (failed && feed.live()) timer = setTimeout(() => run(gen, 'timer'), Math.min(retryMs * 2 ** failures, POLL_MAX_MS));
	};
	const run = async (gen: number, reason: PollRun['reason']) => {
		timer = null;
		const active = () => on && gen === generation;
		if (!active()) return;
		dirty = false;
		const controller = new AbortController();
		inFlight = controller;
		let failed = false;
		try {
			await tick({ active, signal: controller.signal, reason });
		} catch {
			failed = true;
		}
		if (inFlight === controller) inFlight = null;
		if (!active()) return;
		failures = failed ? failures + 1 : 0;
		if (dirty && !failed) {
			run(gen, dirtyReason);
			return;
		}
		schedule(gen, failed);
	};
	const cancel = () => {
		clearTimer();
		inFlight?.abort();
		inFlight = null;
	};
	const signal = (reason: 'structure' | 'events') => {
		if (!on) return;
		if (inFlight) {
			// Structure wins over events when both arrive during one read.
			dirtyReason = dirty && dirtyReason === 'structure' ? 'structure' : reason;
			dirty = true;
			return;
		}
		clearTimer();
		failures = 0;
		run(generation, reason);
	};
	return {
		start() {
			if (on) return;
			on = true;
			failures = 0;
			dirty = false;
			unsubscribe = feed.subscribe(signal, undefined, { whileHidden: o.whileHidden, onEnded: o.onEnded });
			run(++generation, 'start');
		},
		stop() {
			on = false;
			generation++;
			cancel();
			unsubscribe?.();
			unsubscribe = null;
		},
		now() {
			if (!on) return;
			generation++;
			cancel();
			failures = 0;
			run(generation, 'now');
		},
		running: () => on
	};
}
