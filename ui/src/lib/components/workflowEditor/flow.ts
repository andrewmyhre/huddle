/**
 * The new workflow editor's graph model (IMM-3184). Nothing has a position:
 * the flow is Start, then rows in order, and a row of more than one step is a
 * group whose steps sit side by side. Where a step sits in that structure
 * decides where it is drawn, so the graph lays itself out.
 */
/**
 * One output node of a step: a name and a type. A step's output nodes together
 * are the structured output handed to its agent (the server's OutputField,
 * IMM-3176: text, number, and list as a list of text).
 */
export type OutputType = 'text' | 'number' | 'list';

export interface OutputFieldDraft {
	id: string;
	label: string;
	type: OutputType;
}

export const OUTPUT_TYPES: { value: OutputType; label: string; mark: string }[] = [
	{ value: 'text', label: 'Text', mark: 'Aa' },
	{ value: 'number', label: 'Number', mark: '#' },
	{ value: 'list', label: 'List', mark: '[ ]' }
];

/**
 * One way a step can end, with the fields it hands on then (IMM-3196). The agent picks exactly one outcome per run.
 * A step with no named outcome has one implicit outcome (label null) holding its fields.
 */
export interface Outcome {
	id: string;
	/** Null for the implicit outcome; '' while a new one is being named. */
	label: string | null;
	fields: OutputFieldDraft[];
	/**
	 * Set when the outcome is one of the step's answers on the server (IMM-3197): loaded as one, or saved as one.
	 * tidyOutcomes never makes it implicit, so a saved answer called Done keeps its id and its condition.
	 */
	saved?: boolean;
}

/** The name an implicit outcome takes when a second outcome is added (IMM-3196). */
export const DONE = 'Done';

export interface StepNode {
	id: string;
	title: string;
	prompt: string;
	/**
	 * Its outcomes (IMM-3196): none by default, when a step just does its task and succeeds or fails; one implicit
	 * outcome (label null) when it only has fields; or named outcomes, one of which the agent picks.
	 */
	outcomes: Outcome[];
	/**
	 * IMM-3230: set on an approval gate, which waits for a person. Its prompt is the message they see, its outcomes are
	 * its answers (always named, never empty, with no fields of their own: the server refuses a gate field that names an
	 * answer), `showOutputs` the earlier outputs shown beside the message and `gateFields` the values the person may fill
	 * in, whatever they answer. Unset is a prompt step.
	 */
	kind?: 'approval';
	showOutputs?: string[];
	gateFields?: OutputFieldDraft[];
}

export type StepChange = Partial<Pick<StepNode, 'title' | 'prompt' | 'outcomes' | 'showOutputs' | 'gateFields'>>;

/** IMM-3230: whether a step is an approval gate. */
export const isGate = (step: StepNode): boolean => step.kind === 'approval';

/** IMM-3230: the answers a new gate starts with, as the classic editor's. */
export const GATE_ANSWERS = ['Approve', 'Request changes'];

/** IMM-3230: the server's cap on a gate's shown outputs (maxShowOutputs, server/workflow_gates.go). */
export const MAX_SHOW_OUTPUTS = 10;

/** IMM-3230: the name a gate's output already uses for the person's comment, so no field of a gate may take it. */
export const GATE_COMMENT = 'comment';

/** How a group runs its steps: side by side at once, or one after another. */
export type GroupMode = 'parallel' | 'sequential';
/** When a parallel group lets the flow continue (its fan-in). */
export type WaitFor = 'all_succeed' | 'all_finish' | 'first';

export const WAIT_FOR: { value: WaitFor; label: string }[] = [
	{ value: 'all_succeed', label: 'All succeed' },
	{ value: 'all_finish', label: 'All finish' },
	{ value: 'first', label: 'First to finish' }
];

export interface Row {
	id: string;
	steps: StepNode[];
	/** Only matters once the row is a group. Parallel when unset. */
	mode?: GroupMode;
	/** Only matters for a parallel group. All succeed when unset. */
	waitFor?: WaitFor;
	/**
	 * Set on a for-each container: it runs a picked workflow once per item of a step's list output, up to
	 * `concurrency` items at a time (the server allows 1 to 4). It has no steps of its own (IMM-3191): the called
	 * workflow is edited on its own page, and the container only shows it, so it reads as nested.
	 */
	forEach?: ForEach;
	/**
	 * Set on a Repeat container (IMM-3194): its steps run in sequence, again and again, until the last step picks the
	 * outcome named here. The engine lets a step run 3 times in all in a run (a fourth fails the run), so the loop goes
	 * round at most 3 times: the first pass and 2 repeats. It never holds a group, a for-each or another repeat.
	 */
	repeat?: Repeat;
}

export interface Repeat {
	/** The last step's named outcome that leaves the loop, or null until one is picked (IMM-3194). */
	untilOutcomeId: string | null;
}

/** IMM-3194: the engine's cap on one step's executions in a run (maxStepExecutions, server/workflow_engine.go). */
export const MAX_REPEATS = 3;

export interface ForEach {
	/** The step and the list output it fans out over. */
	stepId: string;
	fieldId: string;
	concurrency: number;
	/** The workflow run once per item, null until one is picked (IMM-3191). */
	workflowId: string | null;
	/** Each input of the called workflow mapped to a template; the item is {{item}} (IMM-3191). */
	inputMap: Record<string, string>;
	/** Its name as a server step (IMM-3191): unique among the workflow's steps, like a step's title. */
	name: string;
}

/** The template that hands a for-each's item to the called workflow (IMM-3191). */
export const ITEM = '{{item}}';

export const MAX_CONCURRENCY = 4;

export type RowChange = Partial<Pick<Row, 'mode' | 'waitFor' | 'forEach' | 'repeat'>>;

export const modeOf = (r: Row): GroupMode => r.mode ?? 'parallel';
export const waitForOf = (r: Row): WaitFor => r.waitFor ?? 'all_succeed';

export interface Flow {
	rows: Row[];
}

/** Where a dragged step lands: beside a step (joining its group), or as a row of its own before a row (null: at the end). */
export type DropTarget = { kind: 'beside'; stepId: string; side: 'before' | 'after' } | { kind: 'row'; before: string | null };

/** IMM-3193: a row with under 2 steps is no group, so it carries no mode or rule, as a reload would build it. */
function ungroup(r: Row): Row {
	if (r.steps.length >= 2 || (r.mode === undefined && r.waitFor === undefined)) return r;
	const { mode: _mode, waitFor: _waitFor, ...rest } = r;
	return rest;
}

/** Rows left with no steps go, except a for-each, which never has steps (IMM-3191); rows left under 2 steps lose their group settings (IMM-3193). */
const prune = (rows: Row[]) => rows.filter((r) => r.steps.length > 0 || r.forEach).map(ungroup);

/** A step's title when it has none. */
export const UNTITLED = 'Untitled step';

/** The flow for a workflow with no steps yet: a placeholder first step after Start. */
export function emptyFlow(): Flow {
	return { rows: [{ id: 'row-1', steps: [{ id: 'step-1', title: 'First step', prompt: '', outcomes: [] }] }] };
}

/** Every step, in flow order. */
export function steps(flow: Flow): StepNode[] {
	return flow.rows.flatMap((r) => r.steps);
}

function nextId(flow: Flow, prefix: 'row' | 'step'): string {
	const ids = prefix === 'row' ? flow.rows.map((r) => r.id) : steps(flow).map((s) => s.id);
	const n = Math.max(0, ...ids.map((id) => Number(id.slice(prefix.length + 1)) || 0));
	return `${prefix}-${n + 1}`;
}

/** The flow with one step's fields changed. */
export function updateStep(flow: Flow, id: string, change: StepChange): Flow {
	return { rows: flow.rows.map((r) => ({ ...r, steps: r.steps.map((s) => (s.id === id ? { ...s, ...change } : s)) })) };
}

/** The flow with one row's group settings changed. */
export function updateRow(flow: Flow, id: string, change: RowChange): Flow {
	return { rows: flow.rows.map((r) => (r.id === id ? { ...r, ...change } : r)) };
}

/** The flow without one step; a row left empty goes too. */
export function deleteStep(flow: Flow, id: string): Flow {
	return { rows: prune(flow.rows.map((r) => ({ ...r, steps: r.steps.filter((s) => s.id !== id) }))) };
}

/**
 * The flow with a new placeholder step as its last row. Its title is one no
 * other step has (New step, New step 2, ...), because the server refuses two
 * steps of one workflow with the same name (IMM-3189).
 */
export function addStep(flow: Flow): Flow {
	const step: StepNode = { id: nextId(flow, 'step'), title: freeTitle(flow, 'New step'), prompt: '', outcomes: [] };
	return { rows: [...flow.rows, { id: nextId(flow, 'row'), steps: [step] }] };
}

/** A title no step of the flow has: the base, then the base with 2, 3, ... (IMM-3189). */
function freeTitle(flow: Flow, base: string): string {
	const taken = new Set(steps(flow).map((s) => s.title.trim().toLowerCase()));
	let title = base;
	for (let i = 2; taken.has(title.toLowerCase()); i++) title = `${base} ${i}`;
	return title;
}

/**
 * IMM-3230: the flow with a new approval gate as its last row, titled Approval (or Approval 2, ...), with no message
 * yet and the answers Approve and Request changes.
 */
export function addApproval(flow: Flow): Flow {
	const step: StepNode = {
		id: nextId(flow, 'step'),
		title: freeTitle(flow, 'Approval'),
		prompt: '',
		kind: 'approval',
		outcomes: GATE_ANSWERS.map((label) => newOutcome(label)),
		showOutputs: [],
		gateFields: []
	};
	return { rows: [...flow.rows, { id: nextId(flow, 'row'), steps: [step] }] };
}

/**
 * The flow with a step moved to a target. Beside a step it joins that step's
 * group; into a row of its own it leaves its group (or moves). A row it leaves
 * empty goes, and a move that changes nothing returns the same structure.
 */
export function moveStep(flow: Flow, id: string, target: DropTarget): Flow {
	const from = flow.rows.findIndex((r) => r.steps.some((s) => s.id === id));
	if (from < 0) return flow;
	if (target.kind === 'beside' && target.stepId === id) return flow;
	const step = flow.rows[from].steps.find((s) => s.id === id)!;
	// A row the step leaves empty goes.
	const emptied = flow.rows[from].steps.length === 1;
	// IMM-3193: group settings are settled once the final rows are built (prune, ungroup), so a step put back beside its sibling keeps them.
	const rows = flow.rows.map((r, i) => (i === from ? { ...r, steps: r.steps.filter((s) => s.id !== id) } : r));

	if (target.kind === 'beside') {
		const at = rows.findIndex((r) => r.steps.some((s) => s.id === target.stepId));
		if (at < 0) return flow;
		const row = rows[at];
		const i = row.steps.findIndex((s) => s.id === target.stepId) + (target.side === 'after' ? 1 : 0);
		const steps2 = [...row.steps.slice(0, i), step, ...row.steps.slice(i)];
		// IMM-3194: a step that lands last in a Repeat with no until picked takes its first named outcome, as addRepeat does.
		const first = step.outcomes.find((o) => o.label !== null);
		const pick = row.repeat && !untilOf({ ...row, steps: steps2 }) && steps2[steps2.length - 1] === step && first;
		rows[at] = { ...row, steps: steps2, ...(pick ? { repeat: { untilOutcomeId: first.id } } : {}) };
		return { rows: prune(rows) };
	}

	// Its own row: keep the old row's id when the step leaves it empty, so the move reads as the same row moving.
	let at = target.before === null ? rows.length : rows.findIndex((r) => r.id === target.before);
	if (at < 0) return flow;
	const kept = rows.filter((r, i) => !(i === from && emptied) && (r.steps.length > 0 || r.forEach)).map(ungroup);
	if (emptied && from < at) at -= 1;
	const id2 = emptied ? flow.rows[from].id : nextId(flow, 'row');
	kept.splice(at, 0, { id: id2, steps: [step] });
	return { rows: kept };
}

let fieldSeq = 0;
/** A new output node: no name yet, text. */
export function newField(): OutputFieldDraft {
	return { id: `field-${++fieldSeq}`, label: '', type: 'text' };
}

let outcomeSeq = 0;
/** A new outcome: no fields yet, and named '' until it is named (IMM-3196). */
export function newOutcome(label: string | null = ''): Outcome {
	return { id: `outcome-${++outcomeSeq}`, label, fields: [] };
}

/** Every field of a step, outcome by outcome (IMM-3196); a gate's are its shared ones (IMM-3230). */
export const fieldsOf = (step: StepNode): OutputFieldDraft[] => [...(step.gateFields ?? []), ...step.outcomes.flatMap((o) => o.fields)];

/** Whether a step has a named outcome, so more than the implicit one (IMM-3196). */
export const hasNamedOutcome = (step: StepNode): boolean => step.outcomes.some((o) => o.label !== null);

/**
 * Outcomes as they settle after an edit (IMM-3196): a lone outcome named Done (the name the implicit one took) with
 * fields is implicit again, and an implicit outcome with no fields goes, leaving the step with no outputs. A lone Done
 * with no fields stays named, so an outcome just named Done on a step with no outputs does not vanish. A saved answer
 * stays named whatever it is called (IMM-3197): made implicit, the next save would remove it and its condition.
 */
export function tidyOutcomes(outcomes: Outcome[]): Outcome[] {
	if (outcomes.length !== 1) return outcomes;
	const [o] = outcomes;
	const done = !o.saved && o.label !== null && o.label.trim().toLowerCase() === DONE.toLowerCase();
	const lone = done && o.fields.length > 0 ? { ...o, label: null } : o;
	if (lone.label === null && lone.fields.length === 0) return [];
	return lone === o ? outcomes : [lone];
}

/**
 * Outcomes with a new, unnamed one at the end (IMM-3196). An implicit outcome becomes a named Done first, so the step
 * then has two to pick from; a step with none gets just the new one to name. Keeps every id.
 */
export function addOutcome(outcomes: Outcome[], added: Outcome = newOutcome()): Outcome[] {
	if (outcomes.length === 0) return [added];
	return [...outcomes.map((o) => (o.label === null ? { ...o, label: DONE } : o)), added];
}

/** Outcomes with a field added to one outcome (null: the last, or a new implicit one when there are none) (IMM-3196). */
export function addField(outcomes: Outcome[], outcomeId: string | null, field: OutputFieldDraft = newField()): Outcome[] {
	if (outcomes.length === 0) return [{ ...newOutcome(null), fields: [field] }];
	const id = outcomeId ?? outcomes[outcomes.length - 1].id;
	return outcomes.map((o) => (o.id === id ? { ...o, fields: [...o.fields, field] } : o));
}

/**
 * The step and output a for-each fans out over, and the outcome holding it, or null when either is gone or the output
 * is no longer a list. The outcome may be a named one (loaded so, or made before IMM-3191 ruled it out): see forEachWarning.
 */
export function forEachSource(flow: Flow, row: Row): { step: StepNode; field: OutputFieldDraft; outcome: Outcome } | null {
	if (!row.forEach) return null;
	const step = steps(flow).find((s) => s.id === row.forEach!.stepId);
	// A list field in any of the step's outcomes (IMM-3196).
	const outcome = step?.outcomes.find((o) => o.fields.some((f) => f.id === row.forEach!.fieldId));
	const field = outcome?.fields.find((f) => f.id === row.forEach!.fieldId);
	return step && outcome && field && field.type === 'list' ? { step, field, outcome } : null;
}

/**
 * Why a for-each cannot run as it is, or null (IMM-3191): its list is a field of a named outcome, so it is missing at
 * run time whenever another outcome is chosen, and the container (linked by Any) runs whatever was chosen.
 */
export function forEachWarning(flow: Flow, row: Row): string | null {
	const source = forEachSource(flow, row);
	if (!source || source.outcome.label === null) return null;
	return `“${source.field.label.trim() || 'This list'}” only exists when “${source.outcome.label.trim() || 'an unnamed outcome'}” is chosen.`;
}

/** Whether a for-each may run over a step's field (IMM-3191): a list of the implicit outcome, there whatever happens. */
export const canForEach = (step: StepNode, fieldId: string): boolean =>
	step.outcomes.some((o) => o.label === null && o.fields.some((f) => f.id === fieldId && f.type === 'list'));

/** Every name a step or a for-each of the flow holds, lower-cased: the server's step names are unique ignoring case. */
const takenNames = (flow: Flow) => new Set([...steps(flow).map((s) => s.title.trim()), ...flow.rows.flatMap((r) => (r.forEach ? [r.forEach.name] : []))].map((n) => n.toLowerCase()));

/** A name no step or for-each holds: the base, or the base with 2, 3, ... (cut to the server's 100 characters). */
function uniqueName(base: string, taken: Set<string>): string {
	const cut = (n: string, suffix: string) => Array.from(n).slice(0, 100 - Array.from(suffix).length).join('').trimEnd() + suffix;
	let name = cut(base, '');
	for (let i = 2; taken.has(name.toLowerCase()); i++) name = cut(base, ` ${i}`);
	return name;
}

/**
 * The flow with a for-each over a step's list output, as a container right after the step's row with no workflow
 * picked yet (IMM-3191). One per output: asking again changes nothing.
 */
export function addForEach(flow: Flow, stepId: string, fieldId: string): Flow {
	if (flow.rows.some((r) => r.forEach?.stepId === stepId && r.forEach.fieldId === fieldId)) return flow;
	const at = flow.rows.findIndex((r) => r.steps.some((s) => s.id === stepId));
	if (at < 0) return flow;
	const step = flow.rows[at].steps.find((s) => s.id === stepId)!;
	// IMM-3191: only over a list every run of the step has.
	if (!canForEach(step, fieldId)) return flow;
	const field = fieldsOf(step).find((f) => f.id === fieldId);
	const name = uniqueName(`For each ${field?.label.trim() || 'item'}`, takenNames(flow));
	const row: Row = { id: nextId(flow, 'row'), steps: [], forEach: { stepId, fieldId, concurrency: 1, workflowId: null, inputMap: {}, name } };
	return { rows: [...flow.rows.slice(0, at + 1), row, ...flow.rows.slice(at + 1)] };
}

/** The flow without a for-each (IMM-3191: it holds no steps, so nothing stays behind). */
export function removeForEach(flow: Flow, rowId: string): Flow {
	return { rows: flow.rows.filter((r) => r.id !== rowId) };
}

/** A workflow a for-each may call, as much of it as picking needs (IMM-3191). */
export interface Callee {
	id: string;
	inputs?: { name: string }[] | null;
}

/**
 * A for-each calling a picked workflow (IMM-3191). Every input is text, so a workflow with a single input takes the
 * item there; with none or several the mapping starts empty, to be filled in the classic editor for now.
 */
export function pickWorkflow(fe: ForEach, w: Callee): ForEach {
	const inputs = w.inputs ?? [];
	return { ...fe, workflowId: w.id, inputMap: inputs.length === 1 ? { [inputs[0].name]: ITEM } : {} };
}

/** The called workflow's inputs the for-each does not map yet (IMM-3191). */
export function unmappedInputs(fe: ForEach, w: Callee): string[] {
	return (w.inputs ?? []).map((i) => i.name).filter((n) => !(n in fe.inputMap));
}

/**
 * Whether a step may be wrapped in a new Repeat (IMM-3194): only a step alone in a plain row. A step in a group (a
 * repeat holds steps in sequence only) or already in a repeat (the cap counts across the outer loop's passes) may not.
 */
export function canRepeat(flow: Flow, stepId: string): boolean {
	const row = flow.rows.find((r) => r.steps.some((s) => s.id === stepId));
	return !!row && !row.repeat && !row.forEach && row.steps.length === 1;
}

/**
 * The flow with a step's row made a Repeat container (IMM-3194). The until starts as the step's first named outcome
 * when it has any, else unset until outcomes are given. Unchanged when the step may not repeat (see canRepeat).
 */
export function addRepeat(flow: Flow, stepId: string): Flow {
	if (!canRepeat(flow, stepId)) return flow;
	const row = flow.rows.find((r) => r.steps.some((s) => s.id === stepId))!;
	const first = row.steps[0].outcomes.find((o) => o.label !== null);
	return updateRow(flow, row.id, { repeat: { untilOutcomeId: first?.id ?? null } });
}

/** The change that takes a Repeat container's steps out of it (IMM-3194): one step a plain row, several a sequential group. */
export const unrepeat = (row: Row): RowChange => ({ repeat: undefined, ...(row.steps.length > 1 ? { mode: 'sequential' as const } : {}) });

/** The last step of a Repeat container, whose outcome ends the loop (IMM-3194). */
export const repeatLast = (row: Row): StepNode | undefined => row.steps[row.steps.length - 1];

/** The named outcomes a Repeat may wait for: the last step's (IMM-3194). */
export const untilChoices = (row: Row): Outcome[] => repeatLast(row)?.outcomes.filter((o) => o.label !== null) ?? [];

/** The outcome a Repeat waits for, or null when none is picked or it is no longer one of the last step's (IMM-3194). */
export function untilOf(row: Row): Outcome | null {
	const id = row.repeat?.untilOutcomeId;
	return untilChoices(row).find((o) => o.id === id) ?? null;
}

/** IMM-3194: the outcomes the give-outcomes button adds to a Repeat's last step, the first the until. */
export const REPEAT_OUTCOMES = [DONE, 'Try again'];

/**
 * The flow with a Repeat's last step given the named outcomes Done and Try again, and Done picked as the until
 * (IMM-3194). Fields of an implicit outcome stay with Done (as Add an outcome does). Unchanged when the last step has
 * named outcomes already.
 */
export function giveRepeatOutcomes(flow: Flow, rowId: string): Flow {
	const row = flow.rows.find((r) => r.id === rowId);
	const last = row?.repeat ? repeatLast(row) : undefined;
	if (!row || !last || hasNamedOutcome(last)) return flow;
	const done = last.outcomes[0] ? { ...last.outcomes[0], label: DONE } : newOutcome(DONE);
	const outcomes = [done, newOutcome(REPEAT_OUTCOMES[1])];
	return updateRow(updateStep(flow, last.id, { outcomes }), rowId, { repeat: { untilOutcomeId: done.id } });
}

/** IMM-3230: a shown output as the server takes it (cleanShowOutputs): steps.<step>.output, or a field of it. */
const SHOW_OUTPUT = /^steps\.[a-z0-9_]+\.output(\.([A-Za-z_][A-Za-z0-9_-]*|[0-9]+))*$/;

/**
 * IMM-3230: why a path may not be added to a gate's shown outputs, in the person's words, or null. As the server: at
 * most 10, each steps.<step>.output or a field of it (at most 500 characters), none twice.
 */
export function showOutputProblem(shown: string[], path: string): string | null {
	const p = path.trim();
	if (p === '') return 'Pick or type an output to show.';
	if (shown.length >= MAX_SHOW_OUTPUTS) return `A gate shows at most ${MAX_SHOW_OUTPUTS} outputs.`;
	if (Array.from(p).length > 500 || !SHOW_OUTPUT.test(p)) return 'Use an earlier output, such as steps.build.output or steps.build.output.url.';
	if (shown.includes(p)) return 'That output is shown already.';
	return null;
}
