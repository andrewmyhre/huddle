import { getActivityCounts, listActivity, type ActivityListCounts, type ActivityQuery, type ActivityStatus } from '$lib/api';
import { statusesFor, UPDATED_WINDOWS, updatedSince, type Chip } from '$lib/activity';
import { listingFeed, type ListingFeed } from '$lib/listingFeed';
import { createLivePoller } from '$lib/livePoller';
import { FAILED_WINDOW_MS, endedWithoutStop, failedSince, type DashboardSession } from '$lib/sessions';
import type { Poller } from '$lib/activity';

/**
 * The sessions pane's own list (IMM-2947, step H of IMM-2937). The shared `sessionsController` feeds the badges, the
 * palette and the tab title, and holds only the caller's own open sessions, so the pane cannot filter it to reach the
 * team's sessions or the stopped history: those are not in it. This list asks the server instead, with the pane's
 * scope, state and updated window, and keeps its own copy.
 *
 * What it reads, for a spec (`paneReads`):
 * - the open sessions (running, queued, idle) in one read of up to PANE_OPEN, which the state filter narrows;
 * - the ended ones (failed, interrupted, stopped) in pages, PANE_PAGE more per "Show more". With no state filter that
 *   is the failed and interrupted sessions of the last 24 hours that nobody moved to History, as the list always
 *   showed; with a state filter it is whatever the filter names, in the updated window and with no 24 hour cut.
 * The states only the live view knows (waiting, lost, stopping) are stored as running or idle, so the server cannot
 * filter on them: the page filters the open read for them (sessionFilters.passes).
 *
 * It is read again on each listing signal (listingFeed), so nothing polls. The per-state counts the state menu shows
 * are the server's (GET /api/v1/activity?counts=true), read only while the menu's panel is open.
 */

/** The open read's size: the listing's largest page. The open sessions of one person rarely come near it. */
export const PANE_OPEN = 200;
/** How many ended sessions each "Show more" adds. */
export const PANE_PAGE = 50;
/** The listing's largest page, which a longer ended list is read in pieces of. */
const MAX_PAGE = 200;

/** What the pane lists, in the terms the server answers: the filters resolved to ids and the state set. */
export type PaneSpec = {
	/** True for Mine (the default scope), false for everyone the caller may read. */
	mine: boolean;
	/** The state filter, or null for none (open sessions and the recent failed ones). */
	chips: ReadonlySet<Chip> | null;
	orgID: string;
	projectID: string;
	model: string;
	/** An UPDATED_WINDOWS value; empty for any time. */
	updated: string;
};

const OPEN: readonly ActivityStatus[] = ['running', 'queued', 'idle'];
const ENDED: readonly ActivityStatus[] = ['failed', 'interrupted', 'stopped'];

/** The filters every read of a spec shares: scope, organization, project, model. */
function baseQuery(spec: PaneSpec): ActivityQuery {
	return {
		...(spec.mine ? { mine: true } : {}),
		...(spec.orgID ? { organization_id: spec.orgID } : {}),
		...(spec.projectID ? { project_id: spec.projectID } : {}),
		...(spec.model ? { model: spec.model } : {})
	};
}

/**
 * The reads a spec asks for at `now`, with `endedWanted` ended sessions: the open read (or null when the state filter
 * names no open status) and the pages of the ended read (none when it names no ended one). Pure, so each term of the
 * query is tested on its own.
 */
export function paneReads(spec: PaneSpec, now: number, endedWanted: number): { open: ActivityQuery | null; ended: ActivityQuery[] } {
	const base = baseQuery(spec);
	const since = updatedSince(spec.updated, now);
	// No state filter: the open sessions, and the failed or interrupted ones of the last day that nobody moved to History.
	const statuses: readonly ActivityStatus[] = spec.chips === null ? [...OPEN, 'failed', 'interrupted'] : statusesFor(spec.chips);
	const open = statuses.filter((s) => OPEN.includes(s));
	const ended = statuses.filter((s) => ENDED.includes(s));
	const out: { open: ActivityQuery | null; ended: ActivityQuery[] } = { open: null, ended: [] };
	if (open.length > 0) out.open = { ...base, status: open, ...(since ? { updated_since: since } : {}), limit: PANE_OPEN };
	if (ended.length > 0) {
		let from = since;
		const q: ActivityQuery = { ...base, status: ended };
		if (spec.chips === null) {
			q.dismissed = 'false';
			// The later of the day's window and the person's own.
			const day = failedSince(now);
			from = since && Date.parse(since) > Date.parse(day) ? since : day;
		}
		if (from) q.updated_since = from;
		for (let offset = 0; offset < endedWanted; offset += MAX_PAGE) out.ended.push({ ...q, limit: Math.min(MAX_PAGE, endedWanted - offset), offset });
	}
	return out;
}

/** The filters of a spec that the counts read takes: everything but the state. */
export function paneCountsQuery(spec: PaneSpec, now: number): Omit<ActivityQuery, 'status' | 'session_id' | 'limit' | 'offset' | 'counts'> {
	const since = updatedSince(spec.updated, now);
	return { ...baseQuery(spec), ...(since ? { updated_since: since } : {}) };
}

/** The state of the spec as a string, so a change of any term is one comparison. */
const specKey = (s: PaneSpec) => JSON.stringify([s.mine, s.chips ? [...s.chips].sort() : null, s.orgID, s.projectID, s.model, s.updated]);

export class SessionsPaneList {
	/** Every session the last read gave, open ones first; the page sorts them. */
	rows: DashboardSession[] = $state([]);
	/** The first answer to the current spec has arrived. */
	loaded = $state(false);
	/** Why the last read failed; the rows stay and the next read tries again. */
	error: string | null = $state(null);
	/** The open read came back full: older open sessions may exist that it does not show. */
	capped = $state(false);
	/** The ended read came back full: more history may be read with `more`. */
	hasMore = $state(false);
	/** A "Show more" is being read. */
	loadingMore = $state(false);
	/** The server's counts per state, while they are wanted; null before the first answer. */
	counts: ActivityListCounts | null = $state(null);

	private spec: PaneSpec | null = null;
	private key = '';
	// The key the held rows were read for: a read of another spec is never "only events".
	private heldKey = '';
	private endedWanted = PANE_PAGE;
	private wantCounts = false;
	private readonly poller: Poller;
	private expiryTimer: ReturnType<typeof setTimeout> | null = null;
	private destroyed = false;

	constructor(
		private readonly fetcher: typeof listActivity = listActivity,
		private readonly countsFetcher: typeof getActivityCounts = getActivityCounts,
		feed: ListingFeed = listingFeed
	) {
		this.poller = createLivePoller(
			async (run) => {
				const spec = this.spec;
				if (!spec) return;
				const key = this.key;
				const now = Date.now();
				const reads = paneReads(spec, now, this.endedWanted);
				// A run that only stored events cannot end or fail a session, so the ended read is skipped and the ended rows
				// held are kept (as the shared list does, IMM-2831). A new spec reads everything.
				const eventsOnly = run.reason === 'events' && this.loaded && this.heldKey === key;
				try {
					const [open, ended, counts] = await Promise.all([
						reads.open ? this.fetcher(undefined, reads.open, { signal: run.signal }) : Promise.resolve([]),
						eventsOnly
							? Promise.resolve(this.rows.filter(endedWithoutStopOrStopped))
							: Promise.all(reads.ended.map((q) => this.fetcher(undefined, q, { signal: run.signal }))).then((pages) => pages.flat()),
						// The counts are a hint on the menu, read on a listing change and when the panel opens, not on an events-only signal (a run
						// that only stored events changes no stored status, and each read costs two queries): a read of them that fails leaves the last ones and does not fail the list.
						this.wantCounts && !eventsOnly ? this.countsFetcher(undefined, paneCountsQuery(spec, now), { signal: run.signal }).catch(() => this.counts) : Promise.resolve(this.counts)
					]);
					if (!run.active() || key !== this.key) return;
					// An id once: a session that changed between the reads can be in both, and ended pages read in parallel by
					// offset can overlap when updated_at shifts. The rows are a keyed list, which a repeated key breaks.
					const seen = new Set<string>();
					this.rows = [...open, ...ended].filter((r) => !seen.has(r.id) && !!seen.add(r.id));
					this.capped = reads.open !== null && open.length >= PANE_OPEN;
					this.hasMore = reads.ended.length > 0 && ended.length >= this.endedWanted;
					this.counts = counts;
					this.heldKey = key;
					this.loaded = true;
					this.loadingMore = false;
					this.error = null;
					this.armExpiry(spec);
				} catch (e) {
					if (!run.active()) return;
					this.error = 'Could not refresh the sessions. Retrying.';
					this.loaded = true;
					this.loadingMore = false;
					throw e;
				}
			},
			{
				feed,
				onEnded: () => {
					this.error = 'Signed out. Sign in again to see your sessions.';
					this.loaded = true;
				}
			}
		);
	}

	/**
	 * Say what to list. A change of anything starts a new list (its first page, read now); the rows held stay on show
	 * until the new answer arrives, so the pane does not flash empty. null holds the list (a slug still being looked
	 * up must not read everything).
	 */
	configure(spec: PaneSpec | null) {
		const key = spec ? specKey(spec) : '';
		if (key === this.key) return;
		this.key = key;
		this.spec = spec;
		this.endedWanted = PANE_PAGE;
		this.loadingMore = false;
		if (!spec) return;
		// The rows held are of another spec: until the answer, the list is not "loaded" for this one.
		this.loaded = false;
		this.hasMore = false;
		this.poller.now();
	}

	/** Whether the per-state counts are wanted (the filter panel is open). Turning them on reads them now. */
	setWantCounts(on: boolean) {
		if (on === this.wantCounts) return;
		this.wantCounts = on;
		if (on && this.spec) this.poller.now();
	}

	/** Ask for PANE_PAGE more of the ended history. The flag clears when the read that includes them ends. */
	more() {
		if (!this.hasMore || this.loadingMore || !this.spec) return;
		this.loadingMore = true;
		this.endedWanted += PANE_PAGE;
		this.poller.now();
	}

	/** Read now (after a session was started, stopped or deleted). */
	refresh() {
		this.poller.now();
	}

	start() {
		this.poller.start();
	}

	destroy() {
		this.destroyed = true;
		if (this.expiryTimer) clearTimeout(this.expiryTimer);
		this.expiryTimer = null;
		this.poller.stop();
	}

	/** The row for an id, if the list holds it. */
	rowOf(id: string): DashboardSession | null {
		return this.rows.find((r) => r.id === id) ?? null;
	}

	// A row leaves an updated window (and a failed one the day's) with no signal: one read is set for the oldest held
	// row's edge and re-armed after each read. It fires once per row that ages out; it is not a poll.
	private armExpiry(spec: PaneSpec) {
		if (this.expiryTimer) clearTimeout(this.expiryTimer);
		this.expiryTimer = null;
		if (this.destroyed) return;
		const window = UPDATED_WINDOWS.find((w) => w.value === spec.updated)?.ms ?? 0;
		let at = Infinity;
		for (const r of this.rows) {
			const t = Date.parse(r.updated_at);
			if (Number.isNaN(t)) continue;
			const ms = [window, spec.chips === null && endedWithoutStop(r) ? FAILED_WINDOW_MS : 0].filter((m) => m > 0);
			if (ms.length > 0) at = Math.min(at, t + Math.min(...ms));
		}
		if (!Number.isFinite(at)) return;
		// A little after the edge, so the server's own cut-off has passed; a timer cannot wait past 2^31 ms.
		const wait = Math.min(Math.max(at - Date.now(), 0) + 1000, 2 ** 31 - 1);
		this.expiryTimer = setTimeout(() => {
			this.expiryTimer = null;
			this.poller.now();
		}, wait);
	}
}

const endedWithoutStopOrStopped = (r: DashboardSession) => r.status === 'failed' || r.status === 'interrupted' || r.status === 'stopped';
