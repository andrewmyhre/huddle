/**
 * IMM-3256: the editor's search. Each step card and container label of the flow is a place a query can match, keyed as
 * the graph marks it (`step:<id>` on a card, `row:<id>` on a container's top label), in the order they are drawn: a
 * container's label, its steps, then a for-each's body. Matching ignores case and accents and finds a substring.
 */
import { bodyOf, fieldsOf, forEachSource, isWorkflowStep, modeOf, untilOf, type Flow, type ForEach, type Row, type StepNode } from './flow';
import { callFormView } from './serverFlow';

/** IMM-3256: the key a step card carries for the search. */
export const stepKey = (id: string) => `step:${id}`;
/** IMM-3256: the key a container's top label carries for the search. */
export const rowKey = (id: string) => `row:${id}`;

/** IMM-3256: text folded for matching: accents taken off (NFD, then the combining marks dropped), lower-cased. */
export const fold = (s: string): string => s.normalize('NFD').replace(/\p{M}/gu, '').toLowerCase();

/** IMM-3256: a called workflow's name by its id, when known. */
export type CalleeName = (workflowId: string) => string | undefined;

/** IMM-3256: a step's searchable words: its name, prompt (a gate's message), outputs, fields and called workflow. */
function stepText(step: StepNode, callee: CalleeName): string[] {
	const out = [step.title, step.prompt];
	for (const o of step.outcomes) if (o.label) out.push(o.label);
	for (const f of fieldsOf(step)) {
		out.push(f.label);
		for (const s of f.fields ?? []) out.push(s.label);
	}
	if (isWorkflowStep(step) && step.callWorkflowId) out.push(callee(step.callWorkflowId) ?? '');
	return out;
}

/** IMM-3256: a container's label words: a for-each's list and name (and a call form's workflow), a Repeat's until, a group's mode. */
function rowText(flow: Flow, row: Row, fe: ForEach | undefined, callee: CalleeName): string[] {
	if (fe) {
		const out = ['For each', fe.name, forEachSource(flow, row)?.field.label ?? ''];
		if (fe.workflowId) out.push(callee(fe.workflowId) ?? '');
		return out;
	}
	if (row.repeat) return ['Repeat until', untilOf(row)?.label ?? ''];
	if (row.steps.length > 1) return [`${modeOf(row) === 'parallel' ? 'Parallel' : 'Sequential'} group`];
	return [];
}

/**
 * IMM-3256: the keys of everything that matches `query`, in drawn order; none for an empty query. A for-each's call form
 * loaded as its one Workflow step is drawn as the for-each's call card, so it matches as the for-each (callFormView).
 */
export function searchFlow(flow: Flow, query: string, callee: CalleeName = () => undefined): string[] {
	const q = fold(query.trim());
	if (q === '') return [];
	const hits: string[] = [];
	const has = (words: string[]) => words.some((w) => w !== '' && fold(w).includes(q));
	const walk = (rows: Row[]) => {
		for (const row of rows) {
			const fe = row.forEach ? callFormView({ ...row, forEach: row.forEach }).forEach : undefined;
			if (has(rowText(flow, row, fe, callee))) hits.push(rowKey(row.id));
			for (const s of row.steps) if (has(stepText(s, callee))) hits.push(stepKey(s.id));
			if (fe) walk(bodyOf(fe));
		}
	};
	walk(flow.rows);
	return hits;
}
