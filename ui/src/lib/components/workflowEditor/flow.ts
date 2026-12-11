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

export interface StepNode {
	id: string;
	title: string;
	prompt: string;
	/** Its output nodes, or null: by default a step just does its task and succeeds or fails. */
	output: OutputFieldDraft[] | null;
}

export type StepChange = Partial<Pick<StepNode, 'title' | 'prompt' | 'output'>>;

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
	/** Only matters for a parallel group (and a for-each). All succeed when unset. */
	waitFor?: WaitFor;
	/**
	 * Set on a for-each container: its steps run once per item of a step's list
	 * output, up to `concurrency` items at a time (the server allows 1 to 4). A
	 * for-each stays when its last step leaves it, as an empty body to drop into.
	 */
	forEach?: ForEach;
}

export interface ForEach {
	/** The step and the list output it fans out over. */
	stepId: string;
	fieldId: string;
	concurrency: number;
}

export const MAX_CONCURRENCY = 4;

export type RowChange = Partial<Pick<Row, 'mode' | 'waitFor' | 'forEach'>>;

export const modeOf = (r: Row): GroupMode => r.mode ?? 'parallel';
export const waitForOf = (r: Row): WaitFor => r.waitFor ?? 'all_succeed';

export interface Flow {
	rows: Row[];
}

/**
 * Where a dragged step lands: beside a step (joining its group or for-each), as a row of its own before a row (null:
 * at the end), or into an empty for-each.
 */
export type DropTarget =
	| { kind: 'beside'; stepId: string; side: 'before' | 'after' }
	| { kind: 'row'; before: string | null }
	| { kind: 'into'; rowId: string };

/** Rows left with no steps go, except a for-each, which keeps its place as something to drop into. */
const prune = (rows: Row[]) => rows.filter((r) => r.steps.length > 0 || r.forEach);

/** A step's title when it has none. */
export const UNTITLED = 'Untitled step';

/** The flow for a workflow with no steps yet: a placeholder first step after Start. */
export function emptyFlow(): Flow {
	return { rows: [{ id: 'row-1', steps: [{ id: 'step-1', title: 'First step', prompt: '', output: null }] }] };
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
	const taken = new Set(steps(flow).map((s) => s.title.trim().toLowerCase()));
	let title = 'New step';
	for (let i = 2; taken.has(title.toLowerCase()); i++) title = `New step ${i}`;
	const step: StepNode = { id: nextId(flow, 'step'), title, prompt: '', output: null };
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
	// A row the step leaves empty goes (a for-each stays).
	const emptied = flow.rows[from].steps.length === 1 && !flow.rows[from].forEach;
	const rows = flow.rows.map((r, i) => (i === from ? { ...r, steps: r.steps.filter((s) => s.id !== id) } : r));

	if (target.kind === 'beside') {
		const at = rows.findIndex((r) => r.steps.some((s) => s.id === target.stepId));
		if (at < 0) return flow;
		const row = rows[at];
		const i = row.steps.findIndex((s) => s.id === target.stepId) + (target.side === 'after' ? 1 : 0);
		rows[at] = { ...row, steps: [...row.steps.slice(0, i), step, ...row.steps.slice(i)] };
		return { rows: prune(rows) };
	}

	if (target.kind === 'into') {
		const at = rows.findIndex((r) => r.id === target.rowId);
		if (at < 0 || !rows[at].forEach) return flow;
		rows[at] = { ...rows[at], steps: [...rows[at].steps, step] };
		return { rows: prune(rows) };
	}

	// Its own row: keep the old row's id when the step leaves it empty, so the move reads as the same row moving.
	let at = target.before === null ? rows.length : rows.findIndex((r) => r.id === target.before);
	if (at < 0) return flow;
	const kept = rows.filter((r, i) => !(i === from && emptied) && (r.steps.length > 0 || r.forEach));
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

/** The step and output a for-each fans out over, or null when either is gone or the output is no longer a list. */
export function forEachSource(flow: Flow, row: Row): { step: StepNode; field: OutputFieldDraft } | null {
	if (!row.forEach) return null;
	const step = steps(flow).find((s) => s.id === row.forEach!.stepId);
	const field = step?.output?.find((f) => f.id === row.forEach!.fieldId);
	return step && field && field.type === 'list' ? { step, field } : null;
}

/**
 * The flow with a for-each over a step's list output, as an empty container
 * right after the step's row. One per output: asking again changes nothing.
 */
export function addForEach(flow: Flow, stepId: string, fieldId: string): Flow {
	if (flow.rows.some((r) => r.forEach?.stepId === stepId && r.forEach.fieldId === fieldId)) return flow;
	const at = flow.rows.findIndex((r) => r.steps.some((s) => s.id === stepId));
	if (at < 0) return flow;
	const row: Row = { id: nextId(flow, 'row'), steps: [], forEach: { stepId, fieldId, concurrency: 1 } };
	return { rows: [...flow.rows.slice(0, at + 1), row, ...flow.rows.slice(at + 1)] };
}

/** The flow without a for-each: its steps stay where it was, in order (a sequential group when several, as they ran in the body). */
export function removeForEach(flow: Flow, rowId: string): Flow {
	return { rows: prune(flow.rows.map((r) => (r.id === rowId ? { id: r.id, steps: r.steps, mode: 'sequential' as const } : r))) };
}
