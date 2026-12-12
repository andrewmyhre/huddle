import { allRows, isParallel, rowEntry, rowsIn, scopeOfRow, scopeOfStep, thenChoices, thenValue, type Flow, type Scope, type Then } from './flow';

/**
 * IMM-3251: where an output dragged from its node (or picked by a tap, on a touch screen) may go. Pure: FlowGraph
 * finds what is under the pointer (a step's card, a for-each, a scope's End node) and asks here what that sets.
 *
 * A target is one of the output's choices (flow.ts thenChoices): a row entry of the step's scope, later ones as jumps
 * and earlier ones (its own row's too) as loops back, or the scope's End. Dropping on the step the output would go to
 * anyway (its default next) resets it to Next. Anything else is refused with a short reason: a step inside a group or a
 * Repeat (only its first step is a target), a parallel group's step (its steps start together), or another scope.
 */
export type ConnectTarget = { step: string } | { row: string } | { end: Scope };

export type ConnectResult = { then: Then } | { problem: string };

export const IN_GROUP_HINT = 'Not allowed: inside a group. Drop on its first step.';
export const IN_REPEAT_HINT = 'Not allowed: inside a Repeat. Drop on its first step.';
export const PARALLEL_HINT = 'Not allowed: a parallel group’s steps start together.';
export const OTHER_SCOPE_HINT = 'Not allowed: another scope. An output stays in its own flow or body.';
export const NO_TARGET_HINT = 'Not allowed here.';

/** IMM-3251: the key FlowGraph marks a target with: a step's or a for-each's id, or `end:` and the scope's (top: empty). */
export const connectKey = (t: ConnectTarget): string => ('step' in t ? t.step : 'row' in t ? t.row : `end:${t.end ?? ''}`);

/**
 * IMM-3251: the keys of what a step's `next` enters: the next step of its sequential group, else the next row's entry
 * (its step, a group's or a Repeat's first step, every step of a parallel group, or a for-each). None after the last row:
 * End is set as End.
 */
export function nextKeys(flow: Flow, stepId: string): Set<string> {
	const scope = scopeOfStep(flow, stepId);
	const rows = scope === undefined ? undefined : rowsIn(flow.rows, scope);
	if (!rows) return new Set();
	const at = rows.findIndex((r) => r.steps.some((s) => s.id === stepId));
	const row = rows[at];
	const i = row.steps.findIndex((s) => s.id === stepId);
	if (!row.forEach && !isParallel(row) && i < row.steps.length - 1) return new Set([row.steps[i + 1].id]);
	const next = rows[at + 1];
	if (!next) return new Set();
	if (next.forEach) return new Set([next.id]);
	if (isParallel(next)) return new Set(next.steps.map((s) => s.id));
	return next.steps.length > 0 ? new Set([next.steps[0].id]) : new Set();
}

/** IMM-3251: what dropping a step's output on a target sets, or why it may not (see the doc above). */
export function connectThen(flow: Flow, stepId: string, target: ConnectTarget): ConnectResult {
	const scope = scopeOfStep(flow, stepId);
	const choices = thenChoices(flow, stepId);
	if (scope === undefined || choices.length === 0) return { problem: NO_TARGET_HINT };
	if ('end' in target) return target.end === scope ? { then: 'end' } : { problem: OTHER_SCOPE_HINT };
	// A group's or a Repeat's frame (not one of its cards) is the group: its first step, or a parallel group's steps.
	if ('row' in target) {
		const framed = allRows(flow.rows).find((r) => r.id === target.row);
		if (framed && !framed.forEach) {
			if (scopeOfRow(flow, framed.id) !== scope) return { problem: OTHER_SCOPE_HINT };
			if (isParallel(framed)) return framed.steps.some((s) => nextKeys(flow, stepId).has(s.id)) ? { then: 'next' } : { problem: PARALLEL_HINT };
			return framed.steps.length > 0 ? connectThen(flow, stepId, { step: framed.steps[0].id }) : { problem: NO_TARGET_HINT };
		}
	}
	const id = 'step' in target ? target.step : target.row;
	const there = 'step' in target ? scopeOfStep(flow, id) : scopeOfRow(flow, id);
	if (there === undefined) return { problem: NO_TARGET_HINT };
	if (there !== scope) return { problem: OTHER_SCOPE_HINT };
	if (nextKeys(flow, stepId).has(id)) return { then: 'next' };
	const row = allRows(flow.rows).find((r) => ('row' in target ? r.id === id : r.steps.some((s) => s.id === id)));
	if (!row) return { problem: NO_TARGET_HINT };
	if (isParallel(row)) return { problem: PARALLEL_HINT };
	if (rowEntry(row) !== id) return { problem: row.repeat ? IN_REPEAT_HINT : IN_GROUP_HINT };
	const choice = choices.find((c) => c.value === thenValue({ step: id }));
	return choice ? { then: choice.then } : { problem: NO_TARGET_HINT };
}

/** IMM-3251: a target in words, for the announcement after a reconnect: "goes to Ship", "ends the run". */
export function goesTo(flow: Flow, stepId: string, then: Then): string {
	if (then === 'next') return 'goes to the next step';
	if (then === 'end') return scopeOfStep(flow, stepId) === null ? 'ends the run' : 'finishes the item';
	const c = thenChoices(flow, stepId).find((x) => x.value === thenValue(then));
	const name = c?.name ?? '';
	return 'loop' in then ? `goes back to ${name}` : `goes to ${name}`;
}
