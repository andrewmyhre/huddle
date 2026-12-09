import type { WorkflowStepLink } from '$lib/api/workflowLinks';

/** The picker value for End. A step id is a uuid, so it cannot clash. */
export const END = 'end';
/** The most links one output may hold (ADR 0005 4.2). */
export const MAX_LINKS = 10;

/** The links of one output, in the order the server returned them. */
export const linksOfOutput = (links: WorkflowStepLink[], stepID: string, answerID: string | null): WorkflowStepLink[] => links.filter((l) => l.from_step_id === stepID && (l.answer_id ?? null) === answerID);

/** The picker values of an output's links: a step id each, or End. */
export const targetValues = (links: WorkflowStepLink[]): string[] => links.map((l) => l.to_step_id ?? END);

/** One write the editors make to change an output's targets. */
export type LinkOp = { op: 'set'; to: string | null } | { op: 'add'; to: string } | { op: 'remove'; id: string };

/**
 * The writes that take an output from the links it has to the targets picked (ADR 0005 4.2). End excludes step
 * links, so picking End alone is one replace. A change with nothing left of the old links starts with a replace (one
 * atomic write, no gap where the output follows Any); otherwise the dropped links are removed one by one, each by its
 * own id, and the new targets are added.
 */
export function planTargets(current: WorkflowStepLink[], picked: string[]): LinkOp[] {
	const want = [...new Set(picked)];
	const have = new Set(targetValues(current));
	if (want.length === 0) return current.map((l) => ({ op: 'remove', id: l.id }));
	if (want.includes(END)) return have.size === 1 && have.has(END) ? [] : [{ op: 'set', to: null }];
	const keep = want.filter((t) => have.has(t));
	const fresh = want.filter((t) => !have.has(t));
	const ops: LinkOp[] = current.filter((l) => !want.includes(l.to_step_id ?? END)).map((l) => ({ op: 'remove', id: l.id }));
	if (keep.length === 0 && fresh.length > 0) {
		const [first, ...rest] = fresh;
		return [{ op: 'set', to: first }, ...rest.map((to): LinkOp => ({ op: 'add', to }))];
	}
	const adds = fresh.map((to): LinkOp => ({ op: 'add', to }));
	// Adds first, so a failed add leaves the old branches intact; removes first only when adding first would pass the 10-link cap.
	return current.length + fresh.length > MAX_LINKS ? [...ops, ...adds] : [...adds, ...ops];
}
