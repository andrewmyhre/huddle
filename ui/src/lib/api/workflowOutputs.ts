import type { WorkflowDeclaredOutput } from './workflows';
import type { WorkflowStep } from './workflowSteps';
import { nameFromLabel } from './outputFields';

/**
 * Workflow outputs (IMM-3177): what the Outputs form offers as a source and how it names an output. The server
 * decides what is valid; this builds the choices from the steps it already read so a person picks, never types, a path.
 */

/** One thing an output can be taken from: a step's field or its answer. */
export interface OutputSource {
	/** The `from` path the server stores: steps.<step>.output.<field> or steps.<step>.answer. */
	from: string;
	step: string;
	label: string;
	type: string;
}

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

/**
 * Every source the steps offer. A prompt step offers its answer and each declared output field; a step with
 * free output offers only its answer (declare the fields to pick inside it). A sub-workflow step offers the
 * called workflow's declared outputs, read by `calleeOutputs`; a for-each step offers its counts.
 * A step whose name another step shares is left out, because its path would be ambiguous.
 */
export function outputSources(steps: WorkflowStep[], calleeOutputs: Record<string, WorkflowDeclaredOutput[]> = {}): OutputSource[] {
	const count = new Map<string, number>();
	for (const s of steps) count.set(stepSlug(s.name), (count.get(stepSlug(s.name)) ?? 0) + 1);
	const out: OutputSource[] = [];
	for (const s of steps) {
		const slug = stepSlug(s.name);
		if (slug === '' || (count.get(slug) ?? 0) > 1 || s.kind === 'join') continue;
		out.push({ from: `steps.${slug}.answer`, step: s.name, label: 'Answer chosen', type: 'text' });
		if (s.kind === 'sub_workflow') {
			for (const o of calleeOutputs[s.call_workflow_id ?? ''] ?? []) out.push({ from: `steps.${slug}.output.${o.name}`, step: s.name, label: o.label, type: o.type });
		} else if (s.kind === 'for_each') {
			for (const c of ['count', 'finished', 'failed', 'skipped']) out.push({ from: `steps.${slug}.output.${c}`, step: s.name, label: `Items ${c === 'count' ? 'in total' : c}`, type: 'number' });
		} else {
			for (const f of s.output_fields ?? []) out.push({ from: `steps.${slug}.output.${f.name}`, step: s.name, label: f.label, type: f.type });
		}
	}
	return out;
}

/** A name for a new output made from its label, one no other output has. */
export function outputName(label: string, taken: Set<string>): string {
	const base = nameFromLabel(label);
	if (!taken.has(base)) return base;
	for (let i = 2; ; i++) {
		const n = `${base.slice(0, 40 - `_${i}`.length)}_${i}`;
		if (!taken.has(n)) return n;
	}
}
