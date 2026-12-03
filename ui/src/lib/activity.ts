import type { ActivitySession, ActivityStatus, ActivitySubAgent } from '$lib/api';

/**
 * The Activity dashboard's model (IMM-2154, mockup v5 in
 * the agreed Activity dashboard mockup): the states and their labels, the
 * filter chips, grouping under organization and project headings, sub-agent
 * nesting, time in state, and the poll loop. Kept out of the components so
 * each rule is tested on its own.
 */

/** Every state a row can show: a session's (ActivitySession.state) or a sub-agent's, which adds done. */
export type RowState = ActivitySession['state'] | ActivitySubAgent['state'];

/**
 * The label each state reads as. The label is always shown beside the
 * coloured dot, so colour is never the only cue. The tone is TONE_VAR.
 */
export const STATE_LABELS: Record<RowState, string> = {
	running: 'Running',
	starting: 'Starting',
	queued: 'Queued',
	waiting: 'Waiting for input',
	stopping: 'Stopping',
	idle: 'Idle',
	lost: 'Not responding',
	stopped: 'Stopped',
	failed: 'Failed',
	interrupted: 'Interrupted',
	done: 'Done'
};

/**
 * The CSS variable each state's tone is read from (app.css defines them).
 * Every component that colours a state sets it with
 * `style:--tone={TONE_VAR[state]}`, so a new state or a retone is one edit here.
 */
export const TONE_VAR: Record<RowState, string> = {
	running: 'var(--tone-green)',
	starting: 'var(--tone-gray)',
	queued: 'var(--tone-teal)',
	waiting: 'var(--tone-amber)',
	stopping: 'var(--tone-orange)',
	idle: 'var(--tone-blue)',
	lost: 'var(--tone-pink)',
	stopped: 'var(--tone-gray)',
	failed: 'var(--tone-red)',
	interrupted: 'var(--tone-purple)',
	done: 'var(--tone-teal)'
};

/**
 * The marker drawn beside a state's label: a diamond for Not responding
 * (IMM-2157, mockup v5), so a harness that missed its heartbeats stands out
 * by shape as well as tone; a square for Stopping (IMM-2263); a dot for every
 * other state. The shape is in
 * CSS, keyed on data-marker, on the rows, the chips and the panel's pill.
 */
export function stateMarker(state: RowState): 'diamond' | 'square' | 'dot' {
	if (state === 'stopping') return 'square';
	return state === 'lost' ? 'diamond' : 'dot';
}

/** The listing's largest page: the chips filter only what was fetched, and a full page means it was cut short. */
export const ACTIVITY_LIST_PAGE = 200;

/** The filter chips, in the mockup's order. */
export const CHIPS = ['running', 'queued', 'waiting', 'stopping', 'idle', 'lost', 'stopped', 'failed', 'interrupted'] as const;
export type Chip = (typeof CHIPS)[number];

/** The live states: the chips pressed by default. Ended sessions are off until asked for. */
export const LIVE_CHIPS: readonly Chip[] = ['running', 'queued', 'waiting', 'stopping', 'idle', 'lost'];

/**
 * The stored statuses to ask the server for, so the chips' sessions are in
 * the page. A waiting or lost session is running or idle in storage
 * (docs/activity.md), so those chips need both. A stopping session is stored
 * running or idle too. A queued session (waiting for a provider slot,
 * IMM-2413) is stored queued, and its root can roll up to any of the same
 * states, so those chips ask for queued as well.
 */
export function statusesFor(chips: ReadonlySet<Chip>): ActivityStatus[] {
	const want = new Set<ActivityStatus>();
	for (const c of chips) {
		// Running, waiting, stopping and lost can come from a sub-agent
		// (rollUp), so a root that is stored idle can belong to any of them.
		if (c === 'running' || c === 'waiting' || c === 'stopping' || c === 'lost') {
			want.add('running');
			want.add('queued');
			want.add('idle');
		} else want.add(c);
	}
	// A fixed order, so the same chips always send the same query.
	return (['running', 'queued', 'idle', 'failed', 'interrupted', 'stopped'] as const).filter((s) => want.has(s));
}

/**
 * Whether a session passes the chips. The Waiting chip matches attention, an
 * open request anywhere in the tree, so a running session whose sub-agent
 * waits (mockup sample c8) is found too. waiting, attention and lost are not
 * server filters, so this runs over the fetched page only.
 */
export function passesChips(s: ActivitySession, chips: ReadonlySet<Chip>): boolean {
	const state = rollUp(s).state;
	// A session still starting (IMM-2722) has no chip of its own: it is a running one that has not connected yet.
	if (chips.has((state === 'starting' ? 'running' : state) as Chip)) return true;
	return chips.has('waiting') && s.attention;
}

/**
 * The order a live session's state is rolled up in: the first state any agent
 * in the tree is in wins. rollUp ranks by position here, so a new state that
 * can come from any agent is one entry in this list (plus its STATE_LABELS,
 * STATE_ICONS and TONE_VAR entries), not a new branch.
 */
export const ROLLUP_ORDER = ['lost', 'stopping', 'waiting', 'running', 'queued', 'idle'] as const;

/** A sub-agent's state as a row shows it: waiting whenever it holds an open request. */
const agentState = (a: ActivitySubAgent): ActivitySubAgent['state'] => (a.waiting ? 'waiting' : a.state);

/**
 * The state a session shows (IMM-2233, the agreed phone-cards mockup): the
 * highest across the root agent and every sub-agent, in the order lost,
 * stopping, waiting, running, queued, idle (a stopping session's open prompts can no
 * longer be answered, so stopping beats waiting). A finished session (stopped, failed, interrupted)
 * keeps the root's state. When a sub-agent sets the state the detail names
 * it: "name: command" for a waiting one that has a request, else its name,
 * or its id when the name is empty, and `since` is that sub-agent's
 * state_since (the session's own otherwise). A running or idle result carries no
 * detail of a sub-agent; it keeps the root's only when the root is in that
 * state itself.
 */
export function rollUp(s: ActivitySession): { state: ActivitySession['state'] | ActivitySubAgent['state']; detail: string; since: string } {
	const order: readonly string[] = ROLLUP_ORDER;
	if (!order.includes(s.state)) return { state: s.state, detail: s.detail, since: s.state_since };
	const rank = (st: string) => {
		const i = order.indexOf(st);
		return i < 0 ? order.length : i;
	};
	let best: { state: RowState; detail: string; since: string } = { state: s.state, detail: s.detail, since: s.state_since };
	for (const a of s.sub_agents) {
		const st = agentState(a);
		if (rank(st) < rank(best.state)) {
			best = { state: st, detail: st === 'waiting' && a.detail ? `${a.name || a.id}: ${a.detail}` : a.name || a.id, since: a.state_since };
		}
	}
	if (best.state === 'running' || best.state === 'queued' || best.state === 'idle') best.detail = s.state === best.state ? s.detail : '';
	return best;
}

/** The order the sub-agent chip's colour is picked in: the card's order, then failed, idle and done. */
export const SUB_ORDER = ['lost', 'stopping', 'waiting', 'running', 'failed', 'idle', 'done'] as const;

/** The highest state among a card's sub-agents, for the chip's colour; done when there are none. */
export function subsState(subs: readonly ActivitySubAgent[]): ActivitySubAgent['state'] {
	const order: readonly string[] = SUB_ORDER;
	let best: ActivitySubAgent['state'] = 'done';
	for (const a of subs) {
		const st = agentState(a);
		if (order.indexOf(st) < order.indexOf(best)) best = st;
	}
	return best;
}

/** The chip's words, for its aria-label and title: "3 sub-agents, 1 waiting, 2 done". */
export function subSummary(subs: readonly ActivitySubAgent[]): string {
	const counts = new Map<string, number>();
	for (const a of subs) counts.set(agentState(a), (counts.get(agentState(a)) ?? 0) + 1);
	const parts = SUB_ORDER.filter((st) => counts.has(st)).map((st) => `${counts.get(st)} ${st === 'lost' ? 'not responding' : st}`);
	return `${subs.length} sub-agent${subs.length === 1 ? '' : 's'}${parts.length ? ', ' + parts.join(', ') : ''}`;
}

/**
 * A card's headline: the session's title when set, else the model (see
 * sessionLabel) with who started it, which the card shows dimmed after " · ".
 */
export function headline(s: Pick<ActivitySession, 'title' | 'model' | 'provider_name'>, who: string): { text: string; who: string } {
	const title = s.title.trim();
	if (title) return { text: title, who: '' };
	return { text: sessionLabel(s).model, who };
}

/** One agent row under a session: the sub-agent and how deep it sits (1 is a child of the root agent). */
export type SubAgentRow = { agent: ActivitySubAgent; depth: number };

/**
 * A session's sub-agents in the order they nest: each under its parent,
 * siblings in the order the API lists them (start order). The API already
 * lists them depth first; this does not rely on it for the nesting. An agent
 * whose parent is not listed is a child of the root agent.
 */
export function subAgentRows(agents: readonly ActivitySubAgent[]): SubAgentRow[] {
	const ids = new Set(agents.map((a) => a.id));
	const children = new Map<string, ActivitySubAgent[]>();
	const top: ActivitySubAgent[] = [];
	for (const a of agents) {
		if (a.parent_id !== a.id && ids.has(a.parent_id)) {
			const list = children.get(a.parent_id) ?? [];
			list.push(a);
			children.set(a.parent_id, list);
		} else top.push(a);
	}
	const out: SubAgentRow[] = [];
	const seen = new Set<string>();
	const visit = (a: ActivitySubAgent, depth: number) => {
		if (seen.has(a.id)) return; // a cycle in a bad view: show each agent once
		seen.add(a.id);
		out.push({ agent: a, depth });
		for (const c of children.get(a.id) ?? []) visit(c, depth + 1);
	};
	for (const a of top) visit(a, 1);
	// Agents only reachable through a cycle still get a row.
	for (const a of agents) visit(a, 1);
	return out;
}

/** One project heading and its sessions, newest first (the API's order). */
export type ProjectGroup = {
	key: string;
	project: ActivitySession['project'];
	organization: ActivitySession['organization'];
	sessions: ActivitySession[];
};

/** One organization heading and its projects; with one organization there is a single group with no heading. */
export type OrganizationGroup = {
	key: string;
	organization: ActivitySession['organization'] | null;
	projects: ProjectGroup[];
};

const byName = <T extends { name: string; slug: string }>(a: T, b: T) =>
	a.name.localeCompare(b.name) || a.slug.localeCompare(b.slug);

/**
 * Group sessions under project headings, and under organization headings
 * first only when the instance has several organizations (/me's
 * multiple_organizations). Headings are sorted by name, so they stay put
 * while the rows under them re-sort as sessions change; the rows keep the
 * API's newest-first order. A project is keyed by its id: a slug is unique
 * only within its organization.
 */
export function groupSessions(sessions: readonly ActivitySession[], multiOrg: boolean): OrganizationGroup[] {
	const orgs = new Map<string, OrganizationGroup>();
	const projects = new Map<string, ProjectGroup>();
	for (const s of sessions) {
		const orgKey = multiOrg ? s.organization.id : '';
		let og = orgs.get(orgKey);
		if (!og) {
			og = { key: orgKey || 'all', organization: multiOrg ? s.organization : null, projects: [] };
			orgs.set(orgKey, og);
		}
		let pg = projects.get(s.project.id);
		if (!pg) {
			pg = { key: s.project.id, project: s.project, organization: s.organization, sessions: [] };
			projects.set(s.project.id, pg);
			og.projects.push(pg);
		}
		pg.sessions.push(s);
	}
	const out = [...orgs.values()];
	for (const og of out) og.projects.sort((a, b) => byName(a.project, b.project));
	out.sort((a, b) => (a.organization && b.organization ? byName(a.organization, b.organization) : 0));
	return out;
}

/** Whether a session counts as live in its heading's count: starting, running, waiting, stopping, idle or not responding. */
export function isLive(s: ActivitySession): boolean {
	const state = rollUp(s).state;
	return state === 'starting' || (LIVE_CHIPS as readonly string[]).includes(state);
}

/**
 * Time in state, short: 45s, 12m, 3h, 2d. Whole units, rounded down. A
 * moment in the future (the server's clock ahead of this one) reads 0s.
 */
export function formatSince(since: string, now: number): string {
	const t = Date.parse(since);
	if (Number.isNaN(t)) return '';
	const s = Math.max(0, Math.floor((now - t) / 1000));
	if (s < 60) return `${s}s`;
	const m = Math.floor(s / 60);
	if (m < 60) return `${m}m`;
	const h = Math.floor(m / 60);
	if (h < 24) return `${h}h`;
	return `${Math.floor(h / 24)}d`;
}

/** When a card was last active: "just now" inside ten seconds, else "2m ago". */
export function lastActive(updatedAt: string, now: number): string {
	const t = Date.parse(updatedAt);
	if (Number.isNaN(t)) return '';
	return now - t < 10_000 ? 'just now' : `${formatSince(updatedAt, now)} ago`;
}

/**
 * What a session row is labelled by (IMM-2211): the model it runs, with the
 * provider beside it. The row does not show the session's title (it is
 * still in the API and the side panel). A session with no model reads as its
 * provider; with neither, "Unknown model".
 */
export function sessionLabel(s: Pick<ActivitySession, 'model' | 'provider_name'>): { model: string; provider: string } {
	const model = s.model.trim();
	const provider = s.provider_name.trim();
	if (model) return { model, provider };
	return { model: provider || 'Unknown model', provider: '' };
}

/** The Updated filter's choices, as how far back to look. */
export const UPDATED_WINDOWS = [
	{ value: '', label: 'Any time', ms: 0 },
	{ value: '1h', label: 'Last hour', ms: 3_600_000 },
	{ value: '24h', label: 'Last 24 hours', ms: 86_400_000 },
	{ value: '7d', label: 'Last 7 days', ms: 7 * 86_400_000 }
] as const;

/** updated_since for an Updated choice, or undefined for any time. */
export function updatedSince(value: string, now: number): string | undefined {
	const w = UPDATED_WINDOWS.find((x) => x.value === value);
	return w && w.ms > 0 ? new Date(now - w.ms).toISOString() : undefined;
}

/**
 * Whether a session's updated_at is at or after an Updated choice's start.
 * Compared as instants, not strings: the API writes RFC 3339 with trimmed
 * fractional seconds, and an offset would sort wrong as text.
 */
export function updatedWithin(updatedAt: string, value: string, now: number): boolean {
	const since = updatedSince(value, now);
	if (!since) return true;
	const t = Date.parse(updatedAt);
	return !Number.isNaN(t) && t >= Date.parse(since);
}

/**
 * The page's filters, as kept in the URL (IMM-2156) so a filtered view can
 * be shared and back and forward step through filter changes. An empty
 * string is "any".
 */
export type ActivityFilters = {
	chips: Set<Chip>;
	orgID: string;
	projectID: string;
	model: string;
	updated: string;
};

/**
 * The query parameter each filter is kept in. `state` is the pressed chips,
 * comma separated: absent means the default (the live chips), present and
 * empty means none.
 */
export const FILTER_PARAMS = {
	chips: 'state',
	orgID: 'organization',
	projectID: 'project',
	model: 'model',
	updated: 'updated'
} as const;

const isChip = (v: string): v is Chip => (CHIPS as readonly string[]).includes(v);

/**
 * The filters a URL's query asks for. Anything it does not name is the
 * default; a chip or an Updated choice the page does not know is dropped,
 * so a hand-edited or old link still opens.
 */
export function parseFilters(q: URLSearchParams): ActivityFilters {
	const raw = q.get(FILTER_PARAMS.chips);
	const named = (raw ?? '')
		.split(',')
		.map((c) => c.trim())
		.filter((c) => c !== '');
	const known = named.filter(isChip);
	// Absent, or naming only chips the page does not know (an old or
	// mistyped link), is the default; present and empty is none.
	const chips = raw === null || (named.length > 0 && known.length === 0) ? new Set<Chip>(LIVE_CHIPS) : new Set<Chip>(known);
	const updated = q.get(FILTER_PARAMS.updated) ?? '';
	return {
		chips,
		orgID: q.get(FILTER_PARAMS.orgID) ?? '',
		projectID: q.get(FILTER_PARAMS.projectID) ?? '',
		model: q.get(FILTER_PARAMS.model) ?? '',
		updated: UPDATED_WINDOWS.some((w) => w.value === updated) ? updated : ''
	};
}

/**
 * The query string for filters, without the "?": defaults are left out, so
 * the unfiltered page is plain /sessions, and the chips are written in the
 * chips' own order, so the same filters always give the same URL.
 */
export function filtersQuery(f: ActivityFilters): string {
	const q = new URLSearchParams();
	const live = new Set<Chip>(LIVE_CHIPS);
	const isDefault = f.chips.size === live.size && [...f.chips].every((c) => live.has(c));
	if (!isDefault) q.set(FILTER_PARAMS.chips, CHIPS.filter((c) => f.chips.has(c)).join(','));
	if (f.orgID) q.set(FILTER_PARAMS.orgID, f.orgID);
	if (f.projectID) q.set(FILTER_PARAMS.projectID, f.projectID);
	if (f.model) q.set(FILTER_PARAMS.model, f.model);
	if (f.updated) q.set(FILTER_PARAMS.updated, f.updated);
	return q.toString();
}

/** The longest model the listing accepts (server/activity.go); a longer one in a link is dropped. */
export const MAX_MODEL = 200;

const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** Whether a value is a uuid, the only form the listing takes for organization_id and project_id. */
export function isUUID(v: string): boolean {
	return UUID.test(v);
}

/**
 * What an organization or project filter from the URL names. The listing
 * takes only ids, but a link may carry a slug (the form the UI's paths
 * use), so a slug is looked up in what the page knows:
 *
 * - `none`: no filter.
 * - `ok`: `id` is the one to send: the value itself when it is a uuid or an id the page knows, else the slug's id.
 * - `pending`: a slug, and the lists are not in yet; send nothing until they are.
 * - `unknown`: a slug nothing is called (or a list that failed), so the filter is dropped.
 * - `ambiguous`: a project slug used in several organizations, with no organization to choose.
 */
export type RefResolution =
	| { state: 'none' }
	| { state: 'ok'; id: string }
	| { state: 'pending' | 'unknown' | 'ambiguous' };

export function resolveRef(raw: string, items: readonly { id: string; slug: string }[], loaded: boolean): RefResolution {
	if (!raw) return { state: 'none' };
	// An id the page knows, or any uuid: the listing decides about one it
	// has not seen (a project with no session yet, or one the lists missed).
	if (isUUID(raw) || items.some((i) => i.id === raw)) return { state: 'ok', id: raw };
	const hits = items.filter((i) => i.slug === raw);
	if (hits.length === 1) return { state: 'ok', id: hits[0].id };
	if (hits.length > 1) return { state: 'ambiguous' };
	return { state: loaded ? 'unknown' : 'pending' };
}

/** How often the page polls the listing: within the issue's 2-3 seconds. */
export const POLL_MS = 2500;

/** How often a page's clock moves on between reads, so a time in a state keeps counting (no request is made). */
export const CLOCK_MS = 1000;

/** The longest wait between polls while they keep failing. */
export const POLL_MAX_MS = 30_000;

/** A poll loop: start, stop, and restart now (after a filter change). */
export type Poller = { start: () => void; stop: () => void; now: () => void; running: () => boolean };

/** What one run is given: whether its answer is still wanted, and a signal aborted once it is not. */
export type PollRun = {
	active: () => boolean;
	signal: AbortSignal;
	/**
	 * Why this read runs (IMM-2649, livePoller): `events` when the listing stream said only that a run stored events,
	 * so a read that events cannot change (invitations, the queue) may skip. Any other reason reads everything.
	 */
	reason?: 'start' | 'now' | 'timer' | 'structure' | 'events';
};

/**
 * Run `tick` now and then `ms` after each run ends. Runs never overlap:
 * now() and stop() abort the run in flight (its signal fires and `active()`
 * reads false, so its answer is dropped) before the next one starts, so
 * leaving the page leaks no timer and no request. The browser may still
 * report an aborted request open for a moment.
 * A run that throws counts as a failure: the wait doubles with each failure
 * in a row, up to `maxMs`, and is back to `ms` after a success.
 */
export function createPoller(
	tick: (run: PollRun) => Promise<void>,
	ms: number = POLL_MS,
	maxMs: number = POLL_MAX_MS
): Poller {
	let timer: ReturnType<typeof setTimeout> | null = null;
	let generation = 0;
	let on = false;
	let failures = 0;
	let inFlight: AbortController | null = null;
	const run = async (gen: number) => {
		timer = null;
		const active = () => on && gen === generation;
		if (!active()) return;
		const controller = new AbortController();
		inFlight = controller;
		let failed = false;
		try {
			await tick({ active, signal: controller.signal });
		} catch {
			// The tick shows its own errors; a failed poll is retried, later each time.
			failed = true;
		}
		if (inFlight === controller) inFlight = null;
		if (!active()) return;
		failures = failed ? failures + 1 : 0;
		timer = setTimeout(() => run(gen), Math.min(ms * 2 ** failures, maxMs));
	};
	const cancel = () => {
		if (timer) clearTimeout(timer);
		timer = null;
		inFlight?.abort();
		inFlight = null;
	};
	return {
		start() {
			if (on) return;
			on = true;
			failures = 0;
			run(++generation);
		},
		stop() {
			on = false;
			generation++;
			cancel();
		},
		now() {
			if (!on) return;
			generation++;
			cancel();
			failures = 0;
			run(generation);
		},
		running: () => on
	};
}
