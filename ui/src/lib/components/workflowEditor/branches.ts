import type { CardRun } from './runGraph';
import { allRows, canRoute, canRouteAny, hasNamedOutcome, isGate, rowEntry, rowsIn, scopeOfStep, steps, thenTarget, type Flow, type Row, type Scope, type StepNode, type Then } from './flow';

/**
 * IMM-3238: the branches the editor draws, one per outcome, answer or step's own (Any) route whose target is not the
 * default next. Pure: where each goes, which side it runs down and in which lane; FlowGraph measures the cards and
 * draws them. A forward jump runs down the right of its scope, a loop back up the left, and End is a marker at the row.
 * IMM-3251: End is a node at the bottom of each scope, so a connector to End runs down a lane to it like a jump; every
 * End of a scope shares one lane (a trunk), on whichever side crosses fewer lanes.
 */
export type BranchKind = 'forward' | 'back' | 'end';

/** IMM-3251: the side of its scope a connector runs down: a jump's right, a loop's left, End's either (see sideEnds). */
export type Side = 'right' | 'left';

export interface Branch {
	/** The route's key: `<step id>:<outcome id>`, or `<step id>:any` for the step's own route (see routeKey). */
	key: string;
	stepId: string;
	/** Null for the step's own (Any) route. */
	outcomeId: string | null;
	/** The outcome or answer name it is labelled with; "Other" for the own route beside named outcomes, else empty. */
	label: string;
	kind: BranchKind;
	/** The target entry (a step id, or a for-each's row id); null for End. */
	target: string | null;
	/** The row holding the target, whose box the connector points at; null for End. */
	targetRow: string | null;
	scope: Scope;
	/** Its step's row index in the scope, and the target's (IMM-3251: End's node, one past the last row). */
	from: number;
	to: number;
	/** IMM-3251: the side it runs down (assignLanes sets it). */
	side: Side;
	/** Its lane on its side of the scope, 0 nearest the cards; IMM-3251: a scope's Ends share one. */
	lane: number;
}

/** IMM-3238: the key a route goes by, on its control (`data-route`) and its connector. */
export const routeKey = (stepId: string, outcomeId: string | null): string => `${stepId}:${outcomeId ?? 'any'}`;

/** IMM-3238: what a target is: next (the default), forward, back or End. */
export function thenKind(t: Then | undefined): BranchKind | 'next' {
	if (t === undefined || t === 'next') return 'next';
	if (t === 'end') return 'end';
	return 'step' in t ? 'forward' : 'back';
}

/**
 * IMM-3278: whether a row can go on to the next item of its scope by Next, so the line into that item is drawn. A
 * for-each, a Repeat (its until leaves to Next) and a group always do (a sequential group's last step has no Any route
 * of its own: planSave links it to the next row). A plain row's step does when its own (Any) route is Next, since the
 * engine offers Any as an answer and takes a missing or unknown one as Any (chooseAnswer), or when any named output
 * goes Next. A gate has no Any: only its answers count. So a step whose every route leads to End or elsewhere draws
 * no line suggesting it goes on.
 */
export function fallsThrough(row: Row): boolean {
	if (row.forEach || row.repeat || row.steps.length !== 1) return true;
	const step = row.steps[0];
	if (!isGate(step) && thenKind(step.then) === 'next') return true;
	return step.outcomes.some((o) => o.label !== null && thenKind(o.then) === 'next');
}

/**
 * IMM-3238: every drawn branch of the flow, in flow order, lanes assigned. Only routes the editor can set count (canRoute,
 * canRouteAny): a step in a parallel group or a Repeat has none, so nothing is drawn that the model would not save.
 */
export function branches(flow: Flow): Branch[] {
	const out: Branch[] = [];
	for (const row of allRows(flow.rows)) {
		for (const step of row.steps) {
			const scope = scopeOfStep(flow, step.id);
			const rows = scope === undefined ? undefined : rowsIn(flow.rows, scope);
			if (!rows || scope === undefined) continue;
			const from = rows.findIndex((r) => r.steps.some((s) => s.id === step.id));
			const add = (outcomeId: string | null, label: string, then: Then | undefined) => {
				const kind = thenKind(then);
				if (kind === 'next') return;
				const target = thenTarget(then);
				// IMM-3251: End is the scope's End node, after its last row.
				const to = target === null ? rows.length : rows.findIndex((r) => rowEntry(r) === target);
				// A target no longer in the scope draws nothing (fixTargets drops it on the next edit).
				if (to < 0) return;
				out.push({ key: routeKey(step.id, outcomeId), stepId: step.id, outcomeId, label, kind, target, targetRow: target === null ? null : rows[to].id, scope, from, to, side: kind === 'back' ? 'left' : 'right', lane: 0 });
			};
			if (canRoute(flow, step.id)) for (const o of step.outcomes) if (o.label !== null) add(o.id, o.label.trim() || 'Unnamed', o.then);
			if (canRouteAny(flow, step.id)) add(null, hasNamedOutcome(step) ? 'Other' : '', step.then);
		}
	}
	return assignLanes(out);
}

/** IMM-3251: a route key's step and outcome (null: the step's own route); a step id may hold ':' (callKey), an outcome id not. */
export function parseRoute(key: string): { stepId: string; outcomeId: string | null } {
	const at = key.lastIndexOf(':');
	const o = key.slice(at + 1);
	return { stepId: key.slice(0, at), outcomeId: o === 'any' ? null : o };
}

/**
 * IMM-3238: lanes per scope and side, so connectors never share a stretch of line: shortest spans first, each in the
 * lowest lane none of whose spans it touches (rows at both ends count, so two connectors into one card stay apart).
 * IMM-3251: a scope's Ends are one span (its trunk, from the first of them to the End node) in one lane, on the side
 * whose lanes they cross fewer times (right on a tie); a jump keeps the right and a loop the left.
 */
export function assignLanes(list: Branch[]): Branch[] {
	let out = list.map((b) => ({ ...b, side: (b.kind === 'back' ? 'left' : 'right') as Side, lane: 0 }));
	for (const scope of new Set(out.filter((b) => b.kind === 'end').map((b) => b.scope))) {
		const on = (side: Side) => lanesOf(out.map((b) => (b.kind === 'end' && b.scope === scope ? { ...b, side } : b)));
		const right = on('right');
		const left = on('left');
		out = crossings(left, scope) < crossings(right, scope) ? left : right;
	}
	return lanesOf(out);
}

/** IMM-3251: assignLanes' lanes for the sides already set, a scope's Ends as one span. */
function lanesOf(list: Branch[]): Branch[] {
	type Span = { members: number[]; lo: number; hi: number; first: number; side: string };
	const spans: Span[] = [];
	const trunks = new Map<string, Span>();
	list.forEach((b, i) => {
		const side = `${b.scope ?? ''}|${b.side}`;
		const lo = Math.min(b.from, b.to);
		const hi = Math.max(b.from, b.to);
		const trunk = b.kind === 'end' ? trunks.get(side) : undefined;
		if (trunk) {
			trunk.members.push(i);
			trunk.lo = Math.min(trunk.lo, lo);
			trunk.hi = Math.max(trunk.hi, hi);
			return;
		}
		const span = { members: [i], lo, hi, first: i, side };
		spans.push(span);
		if (b.kind === 'end') trunks.set(side, span);
	});
	spans.sort((x, y) => x.hi - x.lo - (y.hi - y.lo) || x.lo - y.lo || x.first - y.first);
	const lanes = new Map<string, [number, number][][]>();
	const out = list.map((b) => ({ ...b, lane: 0 }));
	for (const span of spans) {
		const taken = lanes.get(span.side) ?? [];
		let lane = taken.findIndex((ss) => ss.every(([a, z]) => span.hi < a || span.lo > z));
		if (lane < 0) lane = taken.push([]) - 1;
		taken[lane].push([span.lo, span.hi]);
		lanes.set(span.side, taken);
		for (const i of span.members) out[i].lane = lane;
	}
	return out;
}

/**
 * IMM-3251: how many times a scope's connectors cross a lane: each run out to its lane, or in from it, at a row that
 * an inner lane on that side runs past (not one where it starts or ends). Ends sharing the trunk never cross it.
 */
function crossings(list: Branch[], scope: Scope): number {
	const mine = list.filter((b) => b.scope === scope);
	let n = 0;
	for (const b of mine) {
		for (const c of mine) {
			if (c === b || c.side !== b.side || c.lane >= b.lane || (b.kind === 'end' && c.kind === 'end')) continue;
			const lo = Math.min(c.from, c.to);
			const hi = Math.max(c.from, c.to);
			for (const r of [b.from, b.to]) if (r > lo && r < hi) n++;
		}
	}
	return n;
}

/**
 * IMM-3238 (run mode): the route a step's latest execution took: the outcome it chose, or null (the own route) for Any
 * or an answer no outcome has; undefined until it has answered. The execution's `answer_id` finds the outcome when it
 * has one and `answerOf` maps outcomes to server answer ids (it survives a rename); otherwise its answer label does.
 * The run's snapshot is the saved workflow, so its labels are the outcomes' names (a rename since sets `changed`).
 */
export function takenRoute(step: StepNode, run: CardRun | undefined, answerOf?: (outcomeId: string) => string | undefined): string | null | undefined {
	const last = run?.last;
	const answer = last?.answer?.trim();
	if (!answer && !last?.answer_id) return undefined;
	if (last?.answer_id && answerOf) {
		const byId = step.outcomes.find((x) => x.label !== null && answerOf(x.id) === last.answer_id);
		if (byId) return byId.id;
	}
	if (!answer) return null;
	const o = step.outcomes.find((x) => x.label !== null && x.label.trim().toLowerCase() === answer.toLowerCase());
	return o ? o.id : null;
}

/** IMM-3238: the route keys taken in a run, by step (see takenRoute). */
export function takenRoutes(flow: Flow, cards: Record<string, CardRun>, answerOf?: (outcomeId: string) => string | undefined): Set<string> {
	const out = new Set<string>();
	for (const s of steps(flow)) {
		const t = takenRoute(s, cards[s.id], answerOf);
		if (t !== undefined) out.add(routeKey(s.id, t));
	}
	return out;
}
