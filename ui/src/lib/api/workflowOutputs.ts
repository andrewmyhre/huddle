import { nameFromLabel } from './outputFields';
import type { ValueOption } from '$lib/workflowValues';

/**
 * Workflow outputs (IMM-3177): how the Outputs form names an output and words a type (the sources it offers are `availableValues` in `$lib/workflowValues`). The server
 * decides what is valid; this builds the choices from the steps it already read so a person picks, never types, a path.
 */

/** A step's name as a path segment, as the server writes it: lowercase, each run of other characters is "_". */
export function stepSlug(name: string): string {
	return name
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, '_')
		.replace(/^_+|_+$/g, '');
}

/** The words for a field type in the form. */
export const TYPE_WORDS: Record<string, string> = {
	text: 'text',
	number: 'number',
	yes_no: 'yes or no',
	text_list: 'list of text',
	object_list: 'list of objects'
};

/** A name for a new output made from its label, one no other output has. */
export function outputName(label: string, taken: Set<string>): string {
	const base = nameFromLabel(label);
	if (!taken.has(base)) return base;
	for (let i = 2; ; i++) {
		const n = `${base.slice(0, 40 - `_${i}`.length)}_${i}`;
		if (!taken.has(n)) return n;
	}
}

/**
 * IMM-3246: the rules both Outputs forms share (the classic page's `WorkflowOutputs` and the new editor's panel) until
 * the classic page is deleted: the server's limits (server/workflow_outputs.go cleanWorkflowOutputs), why one output
 * may not be saved, and the PATCH body.
 */
export const MAX_WORKFLOW_OUTPUTS = 20;
export const MAX_OUTPUT_NAME = 40;
export const MAX_OUTPUT_LABEL = 100;
export const MAX_OUTPUT_DESCRIPTION = 500;
const OUTPUT_NAME = /^[a-z][a-z0-9_]{0,39}$/;

/** Whether a name is one an output may take (the server's rule). */
export const isOutputName = (name: string): boolean => OUTPUT_NAME.test(name);

/** IMM-3246: one output as a form holds it: the name it will be saved under, its label and its source path. */
export interface OutputCheck {
	name: string;
	label: string;
	from: string;
}

/**
 * IMM-3246: what stops an output being saved, in words; null when it is fine. `others` are the names the other outputs
 * will be saved under. `known` says whether its source is still one the form offers; left out, any source is.
 */
export function outputProblem(o: OutputCheck, others: string[], known?: (from: string) => boolean): string | null {
	if (o.from === '') return 'Choose where this output is taken from.';
	if (known && !known(o.from)) return 'Its source no longer exists: choose another.';
	if (o.label.trim() === '') return 'Give it a label.';
	if (!isOutputName(o.name)) return 'The name must be a lowercase letter, then lowercase letters, digits or underscores (at most 40).';
	if (others.includes(o.name)) return `Another output is already called ${o.name}.`;
	return null;
}

/**
 * IMM-3246: the PATCH's `outputs`, the whole list in order. `typeOf` gives the type the form shows for a source (and the row's index, IMM-3249), sent so
 * an out-of-date form is refused (docs/workflows.md, *Workflow outputs*); none is sent when it gives nothing.
 */
export function outputsBody(list: (OutputCheck & { description: string })[], typeOf: (from: string, index: number) => string | undefined): { name: string; label: string; description: string; from: string; type?: string }[] {
	return list.map((o, i) => {
		const type = typeOf(o.from, i);
		return { name: o.name, label: o.label.trim(), description: o.description.trim(), from: o.from, ...(type ? { type } : {}) };
	});
}

/** IMM-3249: the field an approval gate's output always has, the person's comment (server/workflow_gates.go graphFields). */
export const GATE_COMMENT_FIELD = 'comment';

/**
 * IMM-3249: the output sources with each approval gate's comment added after its answer, as the server accepts it
 * (outputSource reads a gate's fields with the comment). `isGate` says whether the step with this slug is a gate; a
 * step whose answer is not offered (a body step, an ambiguous name) gets none either.
 */
export function withGateComments(options: ValueOption[], isGate: (slug: string) => boolean): ValueOption[] {
	const out: ValueOption[] = [];
	for (const o of options) {
		out.push(o);
		const m = /^steps\.([a-z0-9_]+)\.answer$/.exec(o.path);
		if (!m || !isGate(m[1])) continue;
		const path = `steps.${m[1]}.output.${GATE_COMMENT_FIELD}`;
		if (!options.some((x) => x.path === path)) out.push({ path, group: o.group, label: 'Comment', type: 'text', source: 'step' });
	}
	return out;
}
