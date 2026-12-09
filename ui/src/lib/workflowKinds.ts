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
 */
export const kindOf = (s: Pick<WorkflowStep, 'kind'>): StepKind => s.kind ?? 'prompt';

/** The kinds a person can add, in the order the add menu lists them. */
export const ADDABLE_KINDS: { kind: StepKind; label: string }[] = [
	{ kind: 'prompt', label: 'Prompt' },
	{ kind: 'join', label: 'Join' },
	{ kind: 'sub_workflow', label: 'Sub-workflow' },
	{ kind: 'for_each', label: 'For each' }
];

export const kindLabel = (k: StepKind): string => ADDABLE_KINDS.find((x) => x.kind === k)?.label ?? 'Step';

/** Kinds that call another workflow. */
export const callsWorkflow = (k: StepKind) => k === 'sub_workflow' || k === 'for_each';
/** Kinds that declare answers (a join and a for-each have Any only; the server refuses answers on them). */
export const takesAnswers = (k: StepKind) => k === 'prompt' || k === 'sub_workflow';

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
