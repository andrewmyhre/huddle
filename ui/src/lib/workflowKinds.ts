import type { PromptSuggestion } from '$lib/promptPlaceholders';
import type { StepKind, WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowDeclaredInput } from '$lib/api/workflows';

/**
 * The step kinds the editors draw (IMM-3169, ADR 0005 section 4.1). A step with no `kind` (an older run's snapshot,
 * a test fixture) is a prompt step.
 *
 *   prompt        sends a prompt in its own session; declared answers plus Any
 *   join          waits for the branches of a parallel split; Any only
 *   sub_workflow  runs another workflow as one step; declared answers (matched by label) plus Any
 *   for_each      runs another workflow once per item of a list; Any only
 *   approval      waits for a person to answer (IMM-3179); declared answers (at least one) plus Any
 */
export const kindOf = (s: { kind?: StepKind }): StepKind => s.kind ?? 'prompt';

/** The kinds a person can add, in the order the add menu lists them. */
export const ADDABLE_KINDS: { kind: StepKind; label: string }[] = [
	{ kind: 'prompt', label: 'Prompt' },
	{ kind: 'join', label: 'Join' },
	{ kind: 'sub_workflow', label: 'Sub-workflow' },
	{ kind: 'for_each', label: 'For each' },
	{ kind: 'approval', label: 'Approval' }
];

export const kindLabel = (k: StepKind): string => ADDABLE_KINDS.find((x) => x.kind === k)?.label ?? 'Step';

/** Kinds that call another workflow. */
export const callsWorkflow = (k: StepKind) => k === 'sub_workflow' || k === 'for_each';
/** Kinds that declare answers (a join and a for-each have Any only; the server refuses answers on them). */
export const takesAnswers = (k: StepKind) => k === 'prompt' || k === 'sub_workflow' || k === 'approval';

/** The answers a new approval step starts with: the server needs at least one, and these two are what most gates want. */
export const DEFAULT_GATE_ANSWERS = ['Approve', 'Request changes'];

/** Kinds whose `prompt` is the text a person reads (an approval gate's message) or an agent is sent. */
export const hasPrompt = (k: StepKind) => k === 'prompt' || k === 'approval';

export const CONCURRENCY_MIN = 1;
export const CONCURRENCY_MAX = 4;

/** A step's name as the engine writes it in `steps.<step>.…`: lowercase, runs of other characters become `_`, trimmed of `_`. */
export const stepSlug = (name: string): string =>
	name
		.toLowerCase()
		.replace(/[^a-z0-9]+/g, '_')
		.replace(/^_+|_+$/g, '');

/**
 * The seam for IMM-3178 (typed pickers): the values a mapping field or list path may refer to. Today these are text
 * suggestions (the workflow's inputs, then the answer and whole output of every other step); the typed, filtered menus
 * of IMM-3178 replace this one function and the fields that call it, nothing else.
 */
export function referenceSuggestions(inputs: WorkflowDeclaredInput[] | undefined, steps: Pick<WorkflowStep, 'id' | 'name'>[], selfID?: string): PromptSuggestion[] {
	const out: PromptSuggestion[] = (inputs ?? []).map((i) => ({ name: i.name, label: i.label, description: i.description || undefined, kind: 'input' }));
	for (const s of steps) {
		if (s.id === selfID) continue;
		const slug = stepSlug(s.name);
		if (slug === '') continue;
		out.push({ name: `steps.${slug}.answer`, label: `${s.name}: answer`, kind: 'step' });
		out.push({ name: `steps.${slug}.output`, label: `${s.name}: output`, kind: 'step' });
	}
	return out;
}

/** Bare list paths (no braces) for a for-each: the output of every other step. */
export const listPathOptions = (steps: Pick<WorkflowStep, 'id' | 'name'>[], selfID?: string): string[] =>
	steps.filter((s) => s.id !== selfID && stepSlug(s.name) !== '').map((s) => `steps.${stepSlug(s.name)}.output`);

/** One line saying what a call step does, for its card and the list. */
export function callSummary(s: Pick<WorkflowStep, 'kind' | 'list_path' | 'concurrency' | 'call_workflow_id'>, calleeName: string | undefined): string {
	const target = calleeName ?? (s.call_workflow_id ? 'a workflow' : 'no workflow chosen');
	if (kindOf(s) === 'for_each') {
		const list = s.list_path ? s.list_path : 'no list chosen';
		return `Runs ${target} for each item of ${list}, ${s.concurrency ?? 1} at a time.`;
	}
	return `Runs ${target}.`;
}

/** One earlier output a gate may show: the path sent to the server and what a person calls it. */
export interface ShownOutputOption {
	path: string;
	label: string;
}

/**
 * The earlier outputs an approval gate can show (IMM-3179): for every other step, its whole output and each field it
 * declares. Picked from a list, never typed.
 */
export function showOutputOptions(steps: Pick<WorkflowStep, 'id' | 'name' | 'output_fields'>[], selfID?: string): ShownOutputOption[] {
	const out: ShownOutputOption[] = [];
	for (const s of steps) {
		const slug = stepSlug(s.name);
		if (s.id === selfID || slug === '') continue;
		out.push({ path: `steps.${slug}.output`, label: `${s.name}: everything it returned` });
		for (const f of s.output_fields ?? []) out.push({ path: `steps.${slug}.output.${f.name}`, label: `${s.name}: ${f.label}` });
	}
	return out;
}

/** One line saying what an approval gate asks, for its card and the list. */
export function gateSummary(s: Pick<WorkflowStep, 'prompt' | 'answers'>): string {
	const msg = (s.prompt ?? '').trim();
	const answers = (s.answers ?? []).map((a) => a.label).join(', ');
	return `${msg || 'No message yet.'}${answers ? ` Answers: ${answers}.` : ''}`;
}
