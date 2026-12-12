import type { CardRun } from './runGraph';
import { allRows, canRoute, canRouteAny, hasNamedOutcome, rowEntry, rowsIn, scopeOfStep, steps, thenTarget, type Flow, type Scope, type StepNode, type Then } from './flow';

/**
 * IMM-3238: the branches the editor draws, one per outcome, answer or step's own (Any) route whose target is not the
 * default next. Pure: where each goes, which side it runs down and in which lane; FlowGraph measures the cards and
 * draws them. A forward jump runs down the right of its scope, a loop back up the left, and End is a marker at the row.
 */
export type BranchKind = 'forward' | 'back' | 'end';

export interface Branch {
	/** The route's key: `<step id>:<outcome id>`, or `<step id>:any` for the step's own route (see routeKey). */
	key: string;
	stepId: string;
	/** Null for the step's own (Any) route. */
	outcomeId: string | null;
	/** The outcome or answer name it is labelled with; "Any" for the own route beside named outcomes, else empty. */
	label: string;
	kind: BranchKind;
	/** The target entry (a step id, or a for-each's row id); null for End. */
	target: string | null;
	/** The row holding the target, whose box the connector points at; null for End. */
	targetRow: string | null;
	scope: Scope;
	/** Its step's row index in the scope, and the target's (End: the same). */
	from: number;
	to: number;
	/** Its lane on its side of the scope, 0 nearest the cards (End: 0). */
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
				const to = target === null ? from : rows.findIndex((r) => rowEntry(r) === target);
				// A target no longer in the scope draws nothing (fixTargets drops it on the next edit).
				if (to < 0) return;
				out.push({ key: routeKey(step.id, outcomeId), stepId: step.id, outcomeId, label, kind, target, targetRow: target === null ? null : rows[to].id, scope, from, to, lane: 0 });
			};
			if (canRoute(flow, step.id)) for (const o of step.outcomes) if (o.label !== null) add(o.id, o.label.trim() || 'Unnamed', o.then);
			if (canRouteAny(flow, step.id)) add(null, hasNamedOutcome(step) ? 'Any' : '', step.then);
		}
	}
	return assignLanes(out);
}

/**
 * IMM-3238: lanes per scope and side, so connectors never share a stretch of line: shortest spans first, each in the
 * lowest lane none of whose spans it touches (rows at both ends count, so two connectors into one card stay apart).
 */
export function assignLanes(list: Branch[]): Branch[] {
	const lanes = new Map<string, [number, number][][]>();
	const order = list
		.map((b, i) => ({ b, i }))
		.filter(({ b }) => b.kind !== 'end')
		.sort((x, y) => Math.abs(x.b.to - x.b.from) - Math.abs(y.b.to - y.b.from) || Math.min(x.b.from, x.b.to) - Math.min(y.b.from, y.b.to) || x.i - y.i);
	const out = list.map((b) => ({ ...b, lane: 0 }));
	for (const { b, i } of order) {
		const side = `${b.scope ?? ''}|${b.kind}`;
		const taken = lanes.get(side) ?? [];
		const lo = Math.min(b.from, b.to);
		const hi = Math.max(b.from, b.to);
		let lane = taken.findIndex((spans) => spans.every(([a, z]) => hi < a || lo > z));
		if (lane < 0) lane = taken.push([]) - 1;
		taken[lane].push([lo, hi]);
		lanes.set(side, taken);
		out[i].lane = lane;
	}
	return out;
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
