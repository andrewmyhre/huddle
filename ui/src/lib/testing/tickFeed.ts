import type { ListingFeed } from '$lib/listingFeed';

/**
 * A listing feed for component tests that were written for a timed poll (IMM-2831). The real feed signals on a server
 * event and no list reads on a timer any more, so this stand-in "signals" every `ms` to each subscriber, which keeps
 * a test that advances a fake clock to see a re-read meaningful. It is never live, and it exists only in tests: the
 * stream's own behaviour is tested with the real feed and a fake EventSource (listingFeed.test.ts, livePoller.test.ts).
 */
let every = 2500;

export function setTickFeedMs(ms: number = 2500) {
	every = ms;
}

export const tickFeed: ListingFeed = {
	live: () => false,
	subscribe(onSignal) {
		const id = setInterval(() => onSignal('structure'), every);
		return () => clearInterval(id);
	}
};

/** A feed a test signals by hand, for the tests that need to see that nothing else reads (IMM-2831). */
export function controlFeed(live = true) {
	const subs = new Set<(r: 'structure' | 'events') => void>();
	const feed: ListingFeed = {
		live: () => live,
		subscribe(onSignal) {
			subs.add(onSignal);
			return () => subs.delete(onSignal);
		}
	};
	return { feed, signal: (r: 'structure' | 'events' = 'structure') => [...subs].forEach((f) => f(r)), subscribers: () => subs.size };
}
