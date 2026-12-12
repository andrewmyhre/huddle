import { outputName, outputProblem, outputsBody, withGateComments } from '$lib/api/workflowOutputs';
import type { GraphWarning } from '$lib/api/workflowLinks';
import type { WorkflowDeclaredOutput, WorkflowDeclaredOutputIn } from '$lib/api/workflows';
import { outputValues, type ValueOption } from '$lib/workflowValues';
import { isGate, isWorkflowStep, UNTITLED, type Flow, type Row } from './flow';
import { labelFromName } from './inputs';
import { stepValues } from './prompts';
import { slugOf } from './serverFlow';

/**
 * IMM-3246: the workflow's declared outputs (IMM-3177) as the new editor holds them: the panel under the inputs edits
 * them, undo and redo step through them with the flow and the inputs, and the save queue sends the whole list through
 * the workflow PATCH when it differs from what the server holds. The rules are the classic form's, shared through
 * `$lib/api/workflowOutputs`. The name is the identifier shown, as an input's is; the label the server needs is set
 * from it on a rename (a label set in the classic form is kept until then).
 */
export interface OutputDraft {
	/** The editor's own key for the row (a name may clash while being edited). */
	id: string;
	name: string;
	label: string;
	description: string;
	/** The source path, `steps.<step>.output.<field>` or `steps.<step>.answer`; '' until one is chosen. */
	from: string;
}

let seq = 0;
const nextId = () => `output-${++seq}`;

export function fromServerOutputs(list: WorkflowDeclaredOutput[] | null | undefined): OutputDraft[] {
	return (list ?? []).map((o) => ({ id: nextId(), name: o.name, label: o.label, description: o.description ?? '', from: o.from }));
}

/** IMM-3246: a new output, named `output` (or `output_2` and on, one no other output has), with no source yet. */
export function newOutput(outputs: OutputDraft[]): OutputDraft {
	const name = outputName('output', new Set(outputs.map((o) => o.name)));
	return { id: nextId(), name, label: labelFromName(name), description: '', from: '' };
}

/** IMM-3246: what the server would hold, for telling whether a save has anything to send (ids left out). */
export const outputsKey = (list: OutputDraft[]): string => JSON.stringify(list.map((o) => [o.name, o.label.trim(), o.description.trim(), o.from]));

/** IMM-3246: the id of the stand-in step outputSources puts after the top-level rows. */
const PROBE = 'imm-3246-probe';

/**
 * IMM-3246: what an output may be taken from: each top-level step's answer and declared fields, a for-each's counts,
 * and a Workflow step's called workflow's outputs (`callees`, by workflow id, when read). The values a stand-in step
 * after the last top-level row sees (stepValues), so the same slugs, saved field names and ambiguous names left out.
 * Never a step in a for-each body (IMM-3240: outputs read the top scope), a whole output, a body for-each's yields
 * (the server offers its counts only), an input or a variable. IMM-3249: an approval gate's comment too.
 */
export function outputSources(flow: Flow, savedName: (fieldId: string) => string | undefined, callees?: Map<string, WorkflowDeclaredOutput[]>): ValueOption[] {
	const probe: Row = { id: `${PROBE}-row`, steps: [{ id: PROBE, title: PROBE, prompt: '', outcomes: [] }] };
	// IMM-3249: an approval gate's comment is a source too.
	const gates = new Set(flow.rows.flatMap((r) => (r.forEach ? [] : r.steps.filter(isGate).map((s) => slugOf(s.title.trim() || UNTITLED)))));
	const options = withGateComments(
		outputValues(stepValues({ rows: [...flow.rows, probe] }, PROBE, [], savedName)).filter((o) => !/\.output\.yields$/.test(o.path)),
		(slug) => gates.has(slug)
	);
	if (!callees) return options;
	const out: ValueOption[] = [];
	for (const o of options) {
		out.push(o);
		const m = /^steps\.([a-z0-9_]+)\.answer$/.exec(o.path);
		const step = m && workflowStepOf(flow, m[1]);
		const outs = step?.callWorkflowId ? callees.get(step.callWorkflowId) : undefined;
		for (const c of outs ?? []) out.push({ path: `steps.${m![1]}.output.${c.name}`, group: o.group, label: c.label, type: c.type as ValueOption['type'], source: 'step' });
	}
	return out;
}

/** IMM-3246: the top-level Workflow step whose name is this slug, if one is. */
function workflowStepOf(flow: Flow, slug: string) {
	return flow.rows.flatMap((r) => r.steps).find((s) => isWorkflowStep(s) && slugOf(s.title.trim() || UNTITLED) === slug);
}

/**
 * IMM-3246: whether an output's source is one the editor can't check yet: a field of a top-level Workflow step whose
 * called workflow's outputs are not read. It is not flagged; the server checks it on save.
 */
function unchecked(flow: Flow, from: string, callees?: Map<string, WorkflowDeclaredOutput[]>): boolean {
	const m = /^steps\.([a-z0-9_]+)\.output\.[^.]+$/.exec(from);
	const step = m && workflowStepOf(flow, m[1]);
	return !!step && (!step.callWorkflowId || !callees?.has(step.callWorkflowId));
}

/** IMM-3246: each output's problem (the shared rules), or null, in order. */
export function outputProblems(flow: Flow, outputs: OutputDraft[], sources: ValueOption[], callees?: Map<string, WorkflowDeclaredOutput[]>): (string | null)[] {
	const known = (from: string) => sources.some((o) => o.path === from) || unchecked(flow, from, callees);
	return outputs.map((o, i) =>
		outputProblem(
			o,
			outputs.flatMap((x, j) => (j === i ? [] : [x.name])),
			known
		)
	);
}

/** IMM-3246: the PATCH's `outputs`: each with the type the editor shows for its source, when it knows it. */
export function toServerOutputs(outputs: OutputDraft[], sources: ValueOption[]): WorkflowDeclaredOutputIn[] {
	return outputsBody(outputs, (from) => sources.find((o) => o.path === from)?.type);
}

/**
 * IMM-3246: the server's `missing_output_source` warning for an output, while it still says the same: its name and
 * the source it names are the output's (a new source or name makes it stale). '' for none.
 */
export function outputWarning(warnings: GraphWarning[], o: OutputDraft): string {
	return warnings.find((w) => w.kind === 'missing_output_source' && w.message.includes(`output "${o.name}"`) && w.message.includes(`"${o.from}"`))?.message ?? '';
}

/** IMM-3249: the slug each top-level step and for-each saves under, by its id (a body step is never a source). */
function topSlugs(flow: Flow): Map<string, string> {
	const out = new Map<string, string>();
	for (const r of flow.rows) {
		if (r.forEach) out.set(r.id, slugOf(r.forEach.name.trim()));
		else for (const s of r.steps) out.set(s.id, slugOf(s.title.trim() || UNTITLED));
	}
	return out;
}

/**
 * IMM-3249: the outputs after an edit from `before` to `after`: a source on a top-level step or for-each whose name
 * changed (`steps.<old>...`) follows it to `steps.<new>...`, as an input rename rewrites the prompts. Only a rename
 * that is unambiguous: one step had the old slug, none has it now and one has the new. The same list when none moves.
 */
export function renameOutputSources(outputs: OutputDraft[], before: Flow, after: Flow): OutputDraft[] {
	if (outputs.length === 0 || before === after) return outputs;
	const was = topSlugs(before);
	const now = topSlugs(after);
	const count = (m: Map<string, string>, slug: string) => [...m.values()].filter((v) => v === slug).length;
	const moves = new Map<string, string>();
	for (const [id, from] of was) {
		const to = now.get(id);
		if (!to || !from || to === from) continue;
		if (count(was, from) === 1 && count(now, from) === 0 && count(now, to) === 1) moves.set(from, to);
	}
	if (moves.size === 0) return outputs;
	let moved = false;
	const next = outputs.map((o) => {
		const m = /^steps\.([a-z0-9_]+)(\..+)$/.exec(o.from);
		const to = m ? moves.get(m[1]) : undefined;
		if (!m || !to) return o;
		moved = true;
		return { ...o, from: `steps.${to}${m[2]}` };
	});
	return moved ? next : outputs;
}
