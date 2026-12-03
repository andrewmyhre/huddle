import { agentEventOf, permissionResolutions } from '$lib/agentEvent';
import type { LabAgent, LabEvent, LabView } from '$lib/api';

/**
 * Which permission requests (and tool calls) are stale (IMM-2588): shown by the
 * stream as if the agent were still waiting, though nothing holds them. Pure,
 * from what the UI already has: the stored events, the live view's held
 * requests and agent states, and time between events.
 *
 * The rule has two halves. A request the live view still holds is never stale,
 * so Allow and Deny are never taken from a request the owner can answer. A
 * request that is not held, has no resolution and whose agent is known to be
 * gone, or that something later proves is not coming back, is stale.
 * Anything not known is not stale: a view not read yet, a reconnect with no
 * view, a request that has only just arrived.
 */
export type StaleCtx = {
	/** The live view; null when the session is not in flight, or the poll has no view yet. */
	view: LabView | null | undefined;
	/** The session is in flight on the server (`live(s)`): a null view then means "not known yet", not "ended". */
	live: boolean;
	/** The first read has settled; before it nothing is known. */
	loaded: boolean;
	/** The session is gone (404). */
	gone?: boolean;
	/** The oldest seq of the stretch the session opened on: a request older than it is history, never news. */
	windowStart?: number;
};

/** What the line says when a request is no longer held. */
export const STALE_AGENT_STOPPED = 'agent stopped';
export const STALE_LOST = 'lost contact';
export const STALE_NO_LONGER_WAITING = 'no longer waiting';

/**
 * How much later another event must be, with nothing else to go on, before an
 * unheld request is taken as not coming back: the live view and the events
 * are read in separate requests, so a request can be in the events a moment
 * before it is in the view.
 */
export const GRACE_MS = 30_000;

/** The agent states from which an agent does not come back. */
const GONE_STATES = new Set(['STOPPED', 'FAILED', 'LOST']);

function stateOf(a: Pick<LabAgent, 'state'>): string {
	return a.state.replace(/^AGENT_STATE_/, '');
}

function findAgent(view: LabView, id: string): LabAgent | undefined {
	const walk = (as: LabAgent[]): LabAgent | undefined => {
		for (const a of as) {
			if (a.id === id) return a;
			const r = walk(a.children ?? []);
			if (r) return r;
		}
		return undefined;
	};
	return walk(view.roots ?? []);
}

/** Every request id the view holds, however it is answered (an answered one still waits for the harness). */
function heldIDs(view: LabView | null | undefined): Set<string> {
	const out = new Set<string>();
	const walk = (as: LabAgent[]) => {
		for (const a of as) {
			for (const p of a.permission_requests ?? []) out.add(p.request_id);
			walk(a.children ?? []);
		}
	};
	walk(view?.roots ?? []);
	return out;
}

type Why = { reason: string; certain: boolean } | null;

/**
 * Why an agent can no longer be holding anything, or null when it may be.
 * `certain` is false for an agent the view does not list: a sub-agent swept
 * after it ended (IMM-2531's collection), or one the view has not caught up
 * with yet, which the caller tells apart by evidence in the events.
 */
function goneWhy(agentID: string | undefined, ctx: StaleCtx): Why {
	if (ctx.gone) return { reason: STALE_AGENT_STOPPED, certain: true };
	const view = ctx.view;
	if (!view) {
		// In flight with no view is a launch or a reconnect: unknown. Not in flight: it ended.
		return ctx.live ? null : { reason: STALE_AGENT_STOPPED, certain: true };
	}
	if (view.lost) return { reason: STALE_LOST, certain: true };
	if (!agentID) return null;
	const a = findAgent(view, agentID);
	if (!a) return { reason: STALE_AGENT_STOPPED, certain: false };
	if (a.terminal || GONE_STATES.has(stateOf(a))) return { reason: STALE_AGENT_STOPPED, certain: true };
	return null;
}

type Seen = { seq: number; at: number; agent: string; kind: string };

/** A later event that proves the request is not coming back: its agent went on, or time passed. */
function superseded(r: Seen, seen: Seen[], newest: number, ctx: StaleCtx): boolean {
	if (ctx.windowStart !== undefined && ctx.windowStart > 0 && r.seq < ctx.windowStart) return true;
	for (const s of seen) {
		if (s.seq <= r.seq) continue;
		// Requests arrive in bursts and the view lags the events: only other kinds of event count.
		if (s.kind === 'permission_requested' || s.kind === 'question_asked') continue;
		if (s.agent === r.agent) return true;
	}
	return newest - r.at >= GRACE_MS;
}

function seenOf(events: LabEvent[]): { seen: Seen[]; newest: number } {
	const seen: Seen[] = events.map((e) => ({
		seq: e.seq,
		at: Date.parse(e.received_at),
		agent: agentEventOf(e)?.agent_id ?? '',
		kind: e.kind
	}));
	const newest = seen.reduce((m, s) => (Number.isNaN(s.at) ? m : Math.max(m, s.at)), 0);
	return { seen, newest };
}

/**
 * The permission requests in `events` that are stale, by request id, with the
 * reason in words for the one line that replaces the card.
 */
export function staleRequests(events: LabEvent[], ctx: StaleCtx): Map<string, string> {
	const out = new Map<string, string>();
	if (!ctx.loaded) return out;
	const resolved = permissionResolutions(events);
	const held = heldIDs(ctx.view);
	const { seen, newest } = seenOf(events);
	const bySeq = new Map(seen.map((s) => [s.seq, s]));
	for (const e of events) {
		const r = agentEventOf(e)?.permission_requested;
		const id = r?.request_id;
		if (!id || resolved.has(id) || held.has(id)) continue;
		const me = bySeq.get(e.seq)!;
		const why = goneWhy(me.agent, ctx);
		if (why && (why.certain || superseded(me, seen, newest, ctx))) {
			out.set(id, why.reason);
		} else if (!why && ctx.view && superseded(me, seen, newest, ctx)) {
			// Its agent is up and the view does not hold the request: it was answered or dropped without a record.
			out.set(id, STALE_NO_LONGER_WAITING);
		}
	}
	return out;
}

/**
 * The tool calls that started and never finished whose agent is gone, by call
 * id, with the reason: nothing will finish them.
 */
export function staleToolCalls(events: LabEvent[], ctx: StaleCtx): Map<string, string> {
	const out = new Map<string, string>();
	if (!ctx.loaded) return out;
	const finished = new Set<string>();
	for (const e of events) {
		const f = agentEventOf(e)?.tool_finished;
		if (f?.tool_call_id) finished.add(f.tool_call_id);
	}
	const { seen, newest } = seenOf(events);
	const bySeq = new Map(seen.map((s) => [s.seq, s]));
	for (const e of events) {
		const t = agentEventOf(e)?.tool_started;
		const id = t?.tool_call_id;
		if (!id || finished.has(id)) continue;
		const me = bySeq.get(e.seq)!;
		const why = goneWhy(me.agent, ctx);
		if (why && (why.certain || superseded(me, seen, newest, ctx))) out.set(id, why.reason);
	}
	return out;
}
