import { ApiError, createApiClient, dismissInvitation, joinSession, listSessionInvitations, problemText, listActivity, type ApiClient, type SessionInvitation } from '$lib/api';
import { type Poller } from '$lib/activity';
import { listingFeed, type ListingFeed } from '$lib/listingFeed';
import { createLivePoller } from '$lib/livePoller';
import { newArrivals } from '$lib/invitations';
import { endedWithoutStop, FAILED_WINDOW_MS, failedSince, inFailedWindow, isListed, isOpen, sortSessions, type DashboardSession } from '$lib/sessions';

/**
 * The list, the title poll and History ask for the caller's own sessions only (IMM-2603): the ones they started or
 * joined. The filter is the server's (`mine`, docs/participants.md), so a page is a page of them. `find` does not,
 * so a link to a session that is not theirs still opens it.
 */

/** The listing's largest page; a dashboard of open sessions does not page. */
/** How many rows each read asks for; at it the list may be cut short (`capped`). */
export const SESSIONS_CAP = 200;
const LIMIT = SESSIONS_CAP;

/**
 * How often a hidden tab reads its one watched session, for the tab title (IMM-2577). The full list is not read
 * meanwhile (IMM-2538); this is one row, so a phone that locks its screen costs one small request per interval.
 */
/** How long an arrival is news (IMM-2609): the toast's window. An arrival older than this is dropped, whatever organization it is in. */
/** What the list says once the stream has ended for good: no retry is coming. */
export const SIGNED_OUT = 'Signed out. Sign in again to see your sessions.';

export const ARRIVAL_MS = 10_000;


/**
 * The state of the Sessions dashboard (IMM-2496): the open sessions across the
 * caller's organizations, read again whenever the listing stream signals a
 * change (IMM-2649; a slow poll covers a stream that is down, and a hidden tab
 * is not read at all), and the Stop of a row. The components read its fields; it
 * holds no markup.
 */
export class SessionsController {
	/** The open sessions, in the panel's order. */
	rows: DashboardSession[] = $state([]);
	/** The list is full: older sessions may exist that it does not show (IMM-2538). */
	capped = $state(false);
	/** The first answer has arrived. */
	loaded = $state(false);
	/** Why the last poll failed; the rows stay, and the next poll tries again. */
	error: string | null = $state(null);
	/** A session that is not open (ended), found by id because the URL names it. */
	found: DashboardSession | null = $state(null);
	/** The id `find` last finished looking for, found or not. */
	lookedUp = $state('');
	/** The id whose last `find` failed for a reason that says nothing about the session (not a 404): it may still exist. */
	lookupFailed = $state('');

	/** The caller's open invitations, newest first (IMM-2609). Read on each listing signal, and on a slow poll while the tab is hidden. */
	invitations: SessionInvitation[] = $state([]);
	/** The first read of invitations has answered. */
	invitationsLoaded = $state(false);
	/** Invitations that arrived since the toast was last cleared; only ever those that appear after the first read. */
	arrived: SessionInvitation[] = $state([]);
	/** Session ids whose Join is being sent. */
	joiningIDs: string[] = $state([]);
	/** Session ids whose Dismiss of an invitation is being sent. */
	declineIDs: string[] = $state([]);
	/** Why a Join or Dismiss of an invitation failed, by session id. */
	invitationErrors: Record<string, string> = $state({});

	private readonly poller: Poller;
	// Reads the invitations (IMM-2609) with the list; while the tab is hidden the slow one does, so the title keeps up.
	private readonly invPoller: Poller;
	private readonly invSlowPoller: Poller;
	// Reads only the watched session while the tab is hidden, so the tab title keeps up (IMM-2577).
	private readonly titlePoller: Poller;
	private watched = '';
	// A look-up in flight when the page goes writes nothing; the poll needs no flag, since stop() makes run.active() false.
	private destroyed = false;

	constructor(
		private readonly fetcher: typeof listActivity = listActivity,
		private readonly invitationFetcher: typeof listSessionInvitations = listSessionInvitations,
		feed: ListingFeed = listingFeed
	) {
		const readInvitations = async (run: { active: () => boolean; signal: AbortSignal; reason?: string }) => {
			// A run that only stored events cannot change an invitation (IMM-2649).
			if (run.reason === 'events') return;
			const next = await this.invitationFetcher(undefined, { signal: run.signal });
			if (!run.active()) return;
			// The first answer is what was already there: only later ones are news.
			if (this.invitationsLoaded) {
				const fresh = newArrivals(this.invitations, next);
				if (fresh.length > 0) {
					this.arrived = [...this.arrived, ...fresh];
					for (const f of fresh) this.expireArrival(f.session_id);
				}
			}
			// An arrival the server no longer lists (cancelled, answered elsewhere) is not announced.
			const listed = new Set(next.map((i) => i.session_id));
			this.arrived = this.arrived.filter((i) => listed.has(i.session_id));
			this.invitations = next;
			this.invitationsLoaded = true;
		};
		this.invPoller = createLivePoller(readInvitations, { feed });
		this.invSlowPoller = createLivePoller(readInvitations, { feed, whileHidden: true });
		this.poller = createLivePoller(async (run) => {
			try {
				// Two reads, so the busy open set keeps its own fast query (docs/activity.md): the sessions with a run, and the
				// failed and interrupted ones nobody has moved to History (IMM-2618).
				// A run that only stored events cannot end or fail a session, so on an `events` signal the ended read is skipped
				// and the ended rows already held are kept (IMM-2831). Any other reason reads both.
				const eventsOnly = run.reason === 'events' && this.loaded;
				const [open, ended] = await Promise.all([
					this.fetcher(undefined, { status: ['running', 'queued', 'idle'], mine: true, limit: LIMIT }, { signal: run.signal }),
					eventsOnly
						? Promise.resolve(this.rows.filter((r) => r.status === 'failed' || r.status === 'interrupted'))
						: this.fetcher(undefined, { status: ['failed', 'interrupted'], dismissed: 'false', mine: true, updated_since: failedSince(), limit: LIMIT }, { signal: run.signal })
				]);
				if (!run.active()) return;
				// A session that changed between the two reads can be in both: it is kept once.
				const seen = new Set(open.map((r) => r.id));
				this.rows = sortSessions([...open, ...ended.filter((r) => !seen.has(r.id))]);
				if (!eventsOnly) this.capped = open.length >= LIMIT || ended.length >= LIMIT;
				this.loaded = true;
				this.error = null;
				this.armExpiry();
			} catch (e) {
				if (!run.active()) return;
				this.error = 'Could not refresh the sessions. Retrying.';
				this.loaded = true;
				throw e;
			}
		}, {
			feed,
			// The server ended the stream for good (a 401): nothing will read again, so say it and stop saying "Retrying".
			onEnded: () => {
				this.error = SIGNED_OUT;
				this.loaded = true;
			}
		});
		this.titlePoller = createLivePoller(async (run) => {
			const id = this.watched;
			if (!id) return;
			// Not a dismissed one: a failed session a person moved to History is not in the list, and is not put back.
			const [row] = await this.fetcher(undefined, { session_id: id, status: ['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped'], dismissed: 'false', mine: true, limit: 1 }, { signal: run.signal });
			if (!run.active()) return;
			const rest = this.rows.filter((r) => r.id !== id);
			if (row && isListed(row) && inFailedWindow(row)) {
				this.rows = sortSessions([...rest, row]);
				this.found = this.found?.id === id ? null : this.found;
			} else {
				// It was stopped, dismissed or is gone: the list no longer holds it, and `found` says what it became.
				this.rows = rest;
				this.found = row ?? (this.found?.id === id ? this.found : null);
			}
		}, { feed, whileHidden: true });
	}

	// The one-shot read for the failed window (IMM-2831): a failed row leaves the list FAILED_WINDOW_MS after its last
	// update, with no write to signal it. It is set to the oldest held row's expiry and re-armed after each read; it is
	// not a poll, since it fires once per row that ages out.
	private expiryTimer: ReturnType<typeof setTimeout> | null = null;
	private armExpiry() {
		if (this.expiryTimer) clearTimeout(this.expiryTimer);
		this.expiryTimer = null;
		if (this.destroyed) return;
		let at = Infinity;
		for (const r of this.rows) {
			if (!endedWithoutStop(r)) continue;
			const t = Date.parse(r.updated_at);
			if (t + FAILED_WINDOW_MS < at) at = t + FAILED_WINDOW_MS;
		}
		if (!Number.isFinite(at)) return;
		// A little after the edge, so the server's own cut-off has passed; a timer cannot wait past 2^31 ms.
		const wait = Math.min(Math.max(at - Date.now(), 0) + 1000, 2 ** 31 - 1);
		this.expiryTimer = setTimeout(() => {
			this.expiryTimer = null;
			this.poller.now();
		}, wait);
	}

	/** The session whose row the tab title follows while the tab is hidden; empty for none. */
	watch(id: string) {
		this.watched = id;
		if (!id) this.titlePoller.stop();
		else if (typeof document !== 'undefined' && document.visibilityState === 'hidden' && !this.destroyed) {
			this.titlePoller.stop();
			this.titlePoller.start();
		}
	}

	start() {
		this.poller.start();
		if (typeof document === 'undefined' || document.visibilityState !== 'hidden') this.invPoller.start();
		else this.invSlowPoller.start();
		if (typeof document !== 'undefined') document.addEventListener('visibilitychange', this.onVisibility);
	}

	// A hidden tab is not read: polling stops while it is hidden, and one poll runs the moment it shows again
	// (IMM-2538). A phone that locks its screen would otherwise poll all night.
	private readonly onVisibility = () => {
		if (document.visibilityState === 'hidden') {
			this.poller.stop();
			this.invPoller.stop();
			this.invSlowPoller.start();
			if (this.watched) this.titlePoller.start();
		} else {
			this.titlePoller.stop();
			this.invSlowPoller.stop();
			this.poller.start();
			this.invPoller.start();
		}
	};

	/** Read the list now (after a session was started or stopped). */
	refresh() {
		this.poller.now();
		this.invPoller.now();
	}

	destroy() {
		this.destroyed = true;
		if (this.expiryTimer) clearTimeout(this.expiryTimer);
		this.expiryTimer = null;
		this.titlePoller.stop();
		if (typeof document !== 'undefined') document.removeEventListener('visibilitychange', this.onVisibility);
		this.poller.stop();
		this.invPoller.stop();
		this.invSlowPoller.stop();
		for (const t of this.arrivalTimers) clearTimeout(t);
		this.arrivalTimers.clear();
	}

	/** The row for an id: an open one from the list, else the ended one `find` fetched. */
	rowOf(id: string): DashboardSession | null {
		return this.rows.find((r) => r.id === id) ?? (this.found?.id === id ? this.found : null);
	}

	/** Look up a session the list does not hold (it ended, or it is not open): all statuses, one id. */
	async find(id: string): Promise<void> {
		try {
			const [row] = await this.fetcher(undefined, { session_id: id, status: ['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped'], limit: 1 });
			if (!this.destroyed) {
				this.found = row ?? null;
				this.lookupFailed = '';
			}
		} catch (e) {
			if (!this.destroyed) {
				this.found = null;
				// A 404 is an answer; anything else (offline, 5xx) is not one.
				this.lookupFailed = e instanceof ApiError && e.status === 404 ? '' : id;
			}
		}
		if (!this.destroyed) this.lookedUp = id;
	}

	private arrivalTimers = new Set<ReturnType<typeof setTimeout>>();

	// An arrival is dropped ARRIVAL_MS after it came, in any organization, so switching organization later does not announce it.
	private expireArrival(id: string) {
		const t = setTimeout(() => {
			this.arrivalTimers.delete(t);
			this.arrived = this.arrived.filter((i) => i.session_id !== id);
		}, ARRIVAL_MS);
		this.arrivalTimers.add(t);
	}

	/** Forget the arrivals the toast showed. */
	clearArrived() {
		this.arrived = [];
	}

	private dropInvitation(id: string) {
		this.invitations = this.invitations.filter((i) => i.session_id !== id);
		this.arrived = this.arrived.filter((i) => i.session_id !== id);
	}

	/**
	 * Join an invitation (IMM-2609): the server makes the caller a participant, the invitation leaves the list now, and
	 * the session list is read again so it shows in My sessions. Answers whether it worked, so the caller can open the
	 * session. A 409 means there is no open invitation any more (it was cancelled, or joined elsewhere): it leaves the
	 * list and says so. A second call for the same one while one is in flight does nothing.
	 */
	async join(inv: SessionInvitation, client: ApiClient = createApiClient({ organization: inv.organization.slug })): Promise<boolean> {
		return this.answer(inv, client, joinSession, this.joiningIDs, (ids) => (this.joiningIDs = ids), 'join');
	}

	/** Decline an invitation (IMM-2609): it leaves the list now and does not come back. Same rules as `join`. */
	async decline(inv: SessionInvitation, client: ApiClient = createApiClient({ organization: inv.organization.slug })): Promise<boolean> {
		return this.answer(inv, client, dismissInvitation, this.declineIDs, (ids) => (this.declineIDs = ids), 'dismiss');
	}

	private async answer(
		inv: SessionInvitation,
		client: ApiClient,
		call: typeof joinSession,
		busy: string[],
		setBusy: (ids: string[]) => void,
		verb: 'join' | 'dismiss'
	): Promise<boolean> {
		const id = inv.session_id;
		// Either answer in flight blocks the other: one invitation gets one answer.
		if (this.joiningIDs.includes(id) || this.declineIDs.includes(id)) return false;
		setBusy([...busy, id]);
		this.invitationErrors = Object.fromEntries(Object.entries(this.invitationErrors).filter(([k]) => k !== id));
		try {
			await call(client, inv.project.id, id);
			this.dropInvitation(id);
			this.refresh();
			return true;
		} catch (e) {
			if (e instanceof ApiError && e.status === 409) this.dropInvitation(id);
			this.invitationErrors = { ...this.invitationErrors, [id]: invitationFailureText(e, verb) };
			return false;
		} finally {
			setBusy((verb === 'join' ? this.joiningIDs : this.declineIDs).filter((x) => x !== id));
		}
	}

}

/** What a failed Dismiss says: a 409 means the session changed under the person, so the next poll shows what it is now. */
export function dismissFailureText(e: unknown): string {
	if (e instanceof ApiError && e.status === 409) return 'This session changed, so it cannot be dismissed now.';
	if (e instanceof ApiError && (e.status === 403 || e.status === 404)) return 'You cannot dismiss this session.';
	return 'Could not dismiss the session. Try again.';
}

/** What a failed Join or Dismiss of an invitation says. */
export function invitationFailureText(e: unknown, verb: 'join' | 'dismiss'): string {
	if (e instanceof ApiError && e.status === 409) return 'This invitation is no longer open.';
	if (e instanceof ApiError && (e.status === 403 || e.status === 404)) return 'You cannot answer this invitation.';
	return verb === 'join' ? 'Could not join the session. Try again.' : 'Could not dismiss the invitation. Try again.';
}

/** What a failed resume says: the server's own reason for a 409 (failed, single-reply), a short line otherwise. */
export function resumeFailureText(e: unknown): string {
	if (e instanceof ApiError && e.status === 409) return problemText(e.problem) || 'This session cannot be resumed.';
	if (e instanceof ApiError && (e.status === 403 || e.status === 404)) return 'You cannot resume this session.';
	return 'Could not resume the session. Try again.';
}
