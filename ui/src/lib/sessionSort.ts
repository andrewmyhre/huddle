import { sessionState, waitingOnBackground, type DashboardSession, type SessionState } from '$lib/sessions';

/**
 * How the Sessions accordion orders the rows inside each attention tier (IMM-2860, IMM-2918). Last update is newest first, Name is
 * A to Z, Auto groups by what needs the person: needs input, working, idle with unread, idle; each group newest first.
 */
export type SessionSort = 'updated' | 'name' | 'auto';
export const SESSION_SORTS: readonly SessionSort[] = ['auto', 'updated', 'name'];
export const SESSION_SORT_LABELS: Record<SessionSort, string> = { auto: 'Auto', updated: 'Last update', name: 'Name' };
export const DEFAULT_SESSION_SORT: SessionSort = 'auto';

/** The choice is remembered per viewer in this browser, as the organization choice is (orgSelection.svelte.ts). */
export const SORT_KEY_PREFIX = 'huddle.sessions.sort.';

const valid = (v: unknown): v is SessionSort => v === 'auto' || v === 'updated' || v === 'name';

/** The remembered sort of a viewer, or null: none stored, no viewer yet, or the store is blocked. */
export function storedSessionSort(userID: string | null): SessionSort | null {
	if (!userID) return null;
	try {
		const v = localStorage.getItem(SORT_KEY_PREFIX + userID);
		return valid(v) ? v : null;
	} catch {
		return null;
	}
}

/** Remember a viewer's sort. A blocked store just does not remember. */
export function storeSessionSort(userID: string | null, sort: SessionSort): void {
	if (!userID) return;
	try {
		localStorage.setItem(SORT_KEY_PREFIX + userID, sort);
	} catch {
		/* blocked store: the choice lasts until the page is left */
	}
}

/** Auto's groups: needs input, working (a starting one is working too), idle with unread, idle, then the ended ones. */
const AUTO_RANK: Record<SessionState, number> = { 'needs-input': 0, working: 1, starting: 1, unread: 2, idle: 3, interrupted: 4, failed: 5, stopped: 6 };

const at = (s: DashboardSession) => {
	const t = Date.parse(s.updated_at);
	return Number.isNaN(t) ? 0 : t;
};
const byID = (a: DashboardSession, b: DashboardSession) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0);

/** Auto's group of a session: an idle one waiting on background tasks (IMM-2926) is in the working group. */
const autoRank = (s: DashboardSession) => AUTO_RANK[waitingOnBackground(s) ? 'working' : sessionState(s)];

/** Sort `rows` (no grouping, no filtering) by `sort`. Ties fall to the id so the order never flickers. */
export function sortBy(rows: readonly DashboardSession[], sort: SessionSort): DashboardSession[] {
	const name = (s: DashboardSession) => (s.title || 'Untitled').toLocaleLowerCase();
	const cmp =
		sort === 'name'
			? (a: DashboardSession, b: DashboardSession) => name(a).localeCompare(name(b)) || at(b) - at(a) || byID(a, b)
			: sort === 'updated'
				? (a: DashboardSession, b: DashboardSession) => at(b) - at(a) || byID(a, b)
				: (a: DashboardSession, b: DashboardSession) => autoRank(a) - autoRank(b) || at(b) - at(a) || byID(a, b);
	return [...rows].sort(cmp);
}

/**
 * Attention tiers (IMM-2918): a session that needs the person, then a running one, then everything else. An idle
 * session that is waiting on background tasks (IMM-2926) is a running one: it has work in hand and will wake itself.
 */
const ATTENTION: Record<SessionState, number> = { 'needs-input': 0, working: 1, starting: 1, unread: 2, idle: 2, interrupted: 2, failed: 2, stopped: 2 };

/**
 * The listed sessions as one flat list (IMM-2918, replacing the per-organization groups). Whatever the chosen sort, a
 * session that needs the person comes first across every organization, then a running one, then the rest; inside a
 * tier the chosen sort applies, and its own tie-break (the id) keeps the order stable. It keeps every row it is given:
 * what the pane lists (open sessions, the recent failed ones, stopped history) is the server's answer (IMM-2947).
 */
export function orderSessions(rows: readonly DashboardSession[], sort: SessionSort): DashboardSession[] {
	const tier = new Map<DashboardSession, number>();
	for (const r of rows) tier.set(r, ATTENTION[waitingOnBackground(r) ? 'working' : sessionState(r)]);
	const order = new Map(sortBy(rows, sort).map((r, i) => [r, i] as const));
	return [...rows].sort((a, b) => tier.get(a)! - tier.get(b)! || order.get(a)! - order.get(b)!);
}
