/**
 * The new workflow editor's graph model (IMM-3184). Nothing has a position:
 * the flow is Start, then rows in order, and a row of more than one step is a
 * group whose steps sit side by side. Where a step sits in that structure
 * decides where it is drawn, so the graph lays itself out.
 */
/**
 * One output node of a step: a name and a type. A step's output nodes together
 * are the structured output handed to its agent (the server's OutputField,
 * IMM-3176: text, number, yes/no and IMM-3245 an object, each optionally a list, IMM-3274).
 */
import type { CalleeInput } from './inputMap';

export type OutputType = 'text' | 'number' | 'yes_no' | 'object';

/** IMM-3245: what a field of an object may be: one level, so no object inside (server validFieldType). */
export type SubFieldType = Exclude<OutputType, 'object'>;

/** IMM-3245: one field of an object, or of each object of a list of objects (the server's OutputSubField). */
export interface SubFieldDraft {
	id: string;
	label: string;
	type: SubFieldType;
	/** IMM-3274: a list of its type (the server's `list: true`). Unset is not a list. */
	list?: boolean;
	/** What the agent reads about it ('' or unset for none). */
	description?: string;
	/** The name it was saved under, kept when its label changes so references do not break. Unset until saved. */
	name?: string;
}

export interface OutputFieldDraft {
	id: string;
	label: string;
	type: OutputType;
	/** IMM-3274: a list of its type (the server's `list: true`): a list of text, of numbers, of yes/no values or of objects. Unset is not a list. */
	list?: boolean;
	/**
	 * IMM-3234: promoted to a workflow variable (the server's `variable: true`, IMM-3233): later steps read it as
	 * `{{name}}`. A step that yields promotes nothing (setYield and the toggle refuse the pair).
	 */
	variable?: boolean;
	/**
	 * IMM-3234: the name it saves under, pinned once it is a variable (on load, on promote and on a rename), so the
	 * variable's name follows its label and undo brings an old name back. Unset: the saved name, else one from the label.
	 */
	name?: string;
	/**
	 * IMM-3245: what the agent reads about the field (the server's `description`, at most 500 characters). Unset keeps
	 * the saved field's; '' clears it.
	 */
	description?: string;
	/** IMM-3245: an object's fields (each item's, for a list of objects). Kept through a change of type, so changing back restores them. */
	fields?: SubFieldDraft[];
}

/**
 * The field types, with the glyph a field shows (IMM-3245: Yes/no `y/n` and Object `{ }`). A list shows its glyph in
 * brackets (`[Aa]`, `[{ }]`): see typeMark. `short` is the toolbar's word when the label is too long for it.
 */
export const OUTPUT_TYPES: { value: OutputType; label: string; mark: string; short?: string }[] = [
	{ value: 'text', label: 'Text', mark: 'Aa' },
	{ value: 'number', label: 'Number', mark: '#' },
	{ value: 'yes_no', label: 'Yes/no', mark: 'y/n' },
	{ value: 'object', label: 'Object', mark: '{ }' }
];

/** IMM-3245: the types a field of an object may take (IMM-3274: each may be a list). */
export const SUB_FIELD_TYPES = OUTPUT_TYPES.filter((t): t is (typeof OUTPUT_TYPES)[number] & { value: SubFieldType } => t.value !== 'object');

/** IMM-3274: the glyph of a type, in brackets for a list: `Aa`, `[Aa]`, `[{ }]`. */
export const typeMark = (type: OutputType, list?: boolean): string => {
	const mark = OUTPUT_TYPES.find((o) => o.value === type)?.mark ?? '';
	return list ? `[${mark}]` : mark;
};

/** IMM-3245: a list of any type is one a for-each may run over (the server's `list: true`). */
export const isListField = (f: { list?: boolean }): boolean => !!f.list;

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
	/**
	 * IMM-3244: a named outcome's answer condition, the text telling the agent when to pick it ('' is none), as loaded
	 * or edited. Unset is never set: a new outcome sends none, so a saved answer keeps what the server holds.
	 */
	condition?: string;
	/** IMM-3237: where the flow goes when this named outcome is picked (see Then). Unset is `next`. */
	then?: Then;
}

/**
 * IMM-3237: where an outcome or answer leads ("then"). On the server each is an output of its step: a named outcome is
 * an answer, whose own links override the step's Any link; the step's own `then` is its Any link, which the implicit
 * outcome (and a step with no outcomes) follows.
 * - `next` (the default): the step's natural successor, the next step in its sequential group, else the next row's
 *   entry (its step, a group's first step or all of a parallel group's, a for-each), else End when it is the last row;
 * - `{ step: id }`: forward to a later row's entry in the same scope (a step id, or a for-each's row id);
 * - `{ loop: id }`: back to an earlier row's entry in the same scope, or to its own row's;
 * - `end`: the run (in a body, the item) ends.
 * A target is a row entry that is one server step: a plain row's step, a sequential group's or a Repeat's first step,
 * or a for-each. A parallel group is no target (that would be a split of the answer).
 *
 * A Repeat container (IMM-3194) stays as it is: "loop the whole block until answer X". Its steps take no `then`, since
 * the Repeat owns their routing (the last step's Any goes back to the first, the until answer leaves). A per-answer
 * loop is the general case: one answer back to an earlier step, the other outcomes going on. A classic workflow loads as
 * a Repeat only when it is exactly that shape (serverFlow rowsOf); "Request changes back to Plan" with Approve going on
 * loads as a `loop` on the gate's answer.
 *
 * Only a step in a plain row or a sequential group takes `then` on its outcomes, and only a plain row's step takes its
 * own (Any) `then`. fixTargets drops a target that has gone, left the scope, or that its step may no longer take.
 */
export type Then = 'next' | 'end' | { step: string } | { loop: string };

/** IMM-3237: the step a target names, or null for next and end. */
export const thenTarget = (t: Then | undefined): string | null => (t === undefined || typeof t === 'string' ? null : 'step' in t ? t.step : t.loop);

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
	kind?: StepKind;
	showOutputs?: string[];
	gateFields?: OutputFieldDraft[];
	/**
	 * IMM-3224: a Workflow step's called workflow (the server's sub_workflow `call_workflow_id`), null until one is
	 * picked. Picked and mapped on the Workflow card (IMM-3227); unset on other kinds.
	 */
	callWorkflowId?: string | null;
	/** IMM-3224: each input of a Workflow step's called workflow mapped to a template (the server's `input_map`). */
	inputMap?: Record<string, string>;
	/**
	 * IMM-3224 (ADR 0006 3.5): each finished execution of this step appends an entry to its for-each's `yields`. Valid
	 * only inside a for-each body: setYield refuses it elsewhere, and a step moved out of every body loses it.
	 */
	yield?: boolean;
	/**
	 * IMM-3237: where the step's Any output leads: the implicit outcome's route, and the fallback of an answer with no
	 * target of its own on the server. Only a plain row's step takes one (see Then); unset is `next`.
	 */
	then?: Then;
	/**
	 * IMM-3243: a prompt step's skill, profile and pod limits (the server's `skill`, `profile`, `memory_limit`,
	 * `memory_request`, `cpu_limit`), edited in its Settings panel. Unset is none of them; a field cleared is ''.
	 */
	settings?: StepSettings;
}

/** IMM-3243: a prompt step's settings; '' is unset (the project default, inherited limits). */
export interface StepSettings {
	skill: string;
	profile: string;
	memory_limit: string;
	memory_request: string;
	cpu_limit: string;
}

export const NO_SETTINGS: StepSettings = { skill: '', profile: '', memory_limit: '', memory_request: '', cpu_limit: '' };

/** IMM-3243: a step's settings, every field present. */
export const settingsOf = (step: StepNode): StepSettings => ({ ...NO_SETTINGS, ...(step.settings ?? {}) });

/** IMM-3224: what a step is: unset a prompt step, an approval gate (IMM-3230), or a Workflow step (the server's sub_workflow). */
export type StepKind = 'approval' | 'workflow';

export type StepChange = Partial<Pick<StepNode, 'title' | 'prompt' | 'outcomes' | 'showOutputs' | 'gateFields' | 'callWorkflowId' | 'inputMap' | 'then' | 'settings'>>;

/** IMM-3230: whether a step is an approval gate. */
export const isGate = (step: StepNode): boolean => step.kind === 'approval';

/** IMM-3224: whether a step is a Workflow step, which runs another workflow and waits for it. */
export const isWorkflowStep = (step: StepNode): boolean => step.kind === 'workflow';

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
	 * Set on a for-each container: it runs its body once per item of a step's list output, up to `concurrency` items at
	 * a time (the server allows 1 to 4). It has no steps of its own: its body holds them (IMM-3224), or in the call form
	 * it runs a picked workflow, edited on its own page (IMM-3191).
	 */
	forEach?: ForEach;
	/**
	 * Set on a Repeat container (IMM-3194): its steps run in sequence, again and again, until the last step picks the
	 * outcome named here. The engine lets a step run 3 times in all in a run (a fourth fails the run), so the loop goes
	 * round at most 3 times: the first pass and 2 repeats. It never holds a group, a for-each or another repeat.
	 */
	repeat?: Repeat;
	/**
	 * IMM-3228 (ADR 0006 3.5): a parallel group in a for-each body whose hidden join yields: each time the join finishes,
	 * its branch summary joins the for-each's `yields`. Only matters while the row is a parallel group in a body.
	 */
	joinYield?: boolean;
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
	/**
	 * The call form (IMM-3191, ADR 0006 3.6): the workflow run once per item, null until one is picked. Shown as a body
	 * holding one Workflow step; a step added to that body moves the call onto a real Workflow step first (openBody).
	 * IMM-3225 and IMM-3226 load and save it as such a body; folded back (asCallForm), it saves here, as the server holds it.
	 */
	workflowId: string | null;
	/** Each input of the called workflow mapped to a template; the item is {{item}} (IMM-3191). */
	inputMap: Record<string, string>;
	/** Its name as a server step (IMM-3191): unique among the workflow's steps, like a step's title. */
	name: string;
	/**
	 * IMM-3224 (ADR 0006): the inline body, run once per item: rows of the same kinds as the top level, nested for-each
	 * included. Unset is empty. Never holds a row while `workflowId` is set.
	 */
	body?: Row[];
	/**
	 * IMM-3228 (ADR 0006 3.5): a nested for-each (one in another's body) that yields: each time it finishes, its own
	 * output joins the outer for-each's `yields`. Never set at the top level.
	 */
	yield?: boolean;
	/**
	 * IMM-3234: its list is read by the variable's bare name (`list_path: name`, IMM-3233) rather than as
	 * steps.<step>.output.<field>; kept as loaded while the field stays a variable.
	 */
	byVariable?: boolean;
}

/** IMM-3224: a for-each's body rows; unset is empty. */
export const bodyOf = (fe: ForEach): Row[] => fe.body ?? [];

/**
 * IMM-3224: where a row sits: null at the top level, else the row id of the for-each whose body holds it. Each scope
 * runs on its own: links stay inside it (ADR 0006 3.2).
 */
export type Scope = string | null;

/**
 * IMM-3224: how deep for-each bodies may nest. Each item of a body runs as a child run a level deeper, runs nest at most
 * 5 levels (maxRunDepth, server/workflow_childruns.go), and the server refuses a write past 4 bodies (422, `checkStepScope`, IMM-3240; ADR 0006 3.9);
 * a Workflow step in the deepest body takes the fifth level.
 * IMM-3249: the editor counts a for-each as a level even while its body is empty (canAddForEach, rowBodyDepth), so it
 * refuses an empty for-each in the deepest body that the server accepts (its bodyHeight counts only body steps). Kept
 * stricter on purpose: such a for-each could never hold a step.
 */
export const MAX_BODY_DEPTH = 4;

/** IMM-3224: the hint when a drop would nest bodies too deep. */
export const DEPTH_HINT = `For-each bodies nest at most ${MAX_BODY_DEPTH} deep: each item runs a level deeper, and runs nest at most 5 levels.`;

/** IMM-3228 (ADR 0006 3.5): what the yield mark on a card means. */
export const YIELD_HINT = 'Adds this step’s output to the for-each’s yields';

/** IMM-3224: the hint when a for-each is dropped into its own body. */
export const OWN_BODY_HINT = 'A for-each can’t go into its own body.';

/** The template that hands a for-each's item to the called workflow (IMM-3191). */
export const ITEM = '{{item}}';

export const MAX_CONCURRENCY = 4;

export type RowChange = Partial<Pick<Row, 'mode' | 'waitFor' | 'forEach' | 'repeat' | 'joinYield'>>;

export const modeOf = (r: Row): GroupMode => r.mode ?? 'parallel';
export const waitForOf = (r: Row): WaitFor => r.waitFor ?? 'all_succeed';

export interface Flow {
	rows: Row[];
}

/**
 * Where a dragged step lands: beside a step (joining its group), or as a row of its own before a row (null: at the end)
 * of a scope (IMM-3224: a for-each's body by its row id; unset or null, the top level). A dragged container only lands
 * as a row.
 */
export type DropTarget = { kind: 'beside'; stepId: string; side: 'before' | 'after' } | { kind: 'row'; before: string | null; scope?: Scope; section?: string };
// IMM-3277: `section` on a top-level row target is the key of the section whose first row `before` is, when the drop is
// below that section's label: the row joins that section as its first row. Without it the row joins the section above.

/** IMM-3193: a row with under 2 steps is no group, so it carries no mode or rule, as a reload would build it. */
function ungroup(r: Row): Row {
	// IMM-3228: a row that is no group has no join, so nothing of it can yield.
	if (r.steps.length >= 2 || (r.mode === undefined && r.waitFor === undefined && r.joinYield === undefined)) return r;
	const { mode: _mode, waitFor: _waitFor, joinYield: _joinYield, ...rest } = r;
	return rest;
}

/**
 * Rows left with no steps go, except a for-each, which never has steps (IMM-3191); rows left under 2 steps lose their
 * group settings (IMM-3193). IMM-3224: the same in every body, and a for-each keeps an empty body (it shows a drop target).
 */
const prune = (rows: Row[]): Row[] => rows.filter((r) => r.steps.length > 0 || r.forEach).map((r) => ungroup(r.forEach?.body ? { ...r, forEach: { ...r.forEach, body: prune(r.forEach.body) } } : r));

/** IMM-3224: every row at every depth, in flow order: each for-each's body right after it. */
export function allRows(rows: Row[]): Row[] {
	return rows.flatMap((r) => [r, ...(r.forEach ? allRows(bodyOf(r.forEach)) : [])]);
}

/** IMM-3224: every row at every depth through `f`, a body's rows before the for-each holding them. */
function mapRows(rows: Row[], f: (r: Row) => Row): Row[] {
	return rows.map((r) => f(r.forEach?.body ? { ...r, forEach: { ...r.forEach, body: mapRows(r.forEach.body, f) } } : r));
}

/** IMM-3224: the rows of one scope, or undefined when no for-each has that row id. */
export function rowsIn(rows: Row[], scope: Scope): Row[] | undefined {
	if (scope === null) return rows;
	const fe = allRows(rows).find((r) => r.id === scope)?.forEach;
	return fe ? bodyOf(fe) : undefined;
}

/** IMM-3224: the rows with one scope's rows replaced by `f` of them. */
function withRowsIn(rows: Row[], scope: Scope, f: (rows: Row[]) => Row[]): Row[] {
	if (scope === null) return f(rows);
	return rows.map((r) => {
		if (!r.forEach) return r;
		if (r.id === scope) return { ...r, forEach: { ...r.forEach, body: f(bodyOf(r.forEach)) } };
		return r.forEach.body ? { ...r, forEach: { ...r.forEach, body: withRowsIn(r.forEach.body, scope, f) } } : r;
	});
}

/** IMM-3224: the first row at any depth `match` takes, with its scope, that scope's rows and its index there. */
function locate(rows: Row[], match: (r: Row) => boolean, scope: Scope = null): { scope: Scope; rows: Row[]; index: number } | undefined {
	for (let i = 0; i < rows.length; i++) {
		const r = rows[i];
		if (match(r)) return { scope, rows, index: i };
		const inner = r.forEach && locate(bodyOf(r.forEach), match, r.id);
		if (inner) return inner;
	}
	return undefined;
}

/** IMM-3224: the scope a row sits in, or undefined when the flow has no such row. */
export const scopeOfRow = (flow: Flow, rowId: string): Scope | undefined => locate(flow.rows, (r) => r.id === rowId)?.scope;

/** IMM-3224: the scope a step sits in, or undefined when the flow has no such step. */
export const scopeOfStep = (flow: Flow, stepId: string): Scope | undefined => locate(flow.rows, (r) => r.steps.some((s) => s.id === stepId))?.scope;

/** IMM-3224: how many bodies hold a scope: 0 the top level, 1 a top-level for-each's body, and so on (-1: no such scope). */
export function scopeDepth(flow: Flow, scope: Scope): number {
	let depth = 0;
	for (let s: Scope | undefined = scope; s !== null; s = scopeOfRow(flow, s), depth++) if (s === undefined) return -1;
	return depth;
}

/** IMM-3224: how many bodies nest inside a row, itself included: 0 for any row but a for-each. */
export function rowBodyDepth(row: Row): number {
	return row.forEach ? 1 + Math.max(0, ...bodyOf(row.forEach).map(rowBodyDepth)) : 0;
}

/** IMM-3224: a step without the yield flag. */
function dropYield(step: StepNode): StepNode {
	if (step.yield === undefined) return step;
	const { yield: _yield, ...rest } = step;
	return rest;
}

/**
 * IMM-3224: a row's own steps without the yield flag, for a row leaving every body (its for-each bodies keep theirs).
 * IMM-3228: nor does its join or the for-each itself yield any more.
 */
function withoutYield(row: Row): Row {
	let r = row.steps.some((s) => s.yield !== undefined) ? { ...row, steps: row.steps.map(dropYield) } : row;
	if (r.joinYield !== undefined) {
		const { joinYield: _joinYield, ...rest } = r;
		r = rest;
	}
	if (r.forEach?.yield !== undefined) {
		const { yield: _yield, ...fe } = r.forEach;
		r = { ...r, forEach: fe };
	}
	return r;
}

/** A step's title when it has none. */
export const UNTITLED = 'Untitled step';

/** The flow for a workflow with no steps yet: a placeholder first step after Start. */
export function emptyFlow(): Flow {
	return { rows: [{ id: 'row-1', steps: [{ id: 'step-1', title: 'First step', prompt: '', outcomes: [] }] }] };
}

/** Every step, in flow order. */
export function steps(flow: Flow): StepNode[] {
	// IMM-3224: bodies included, each right after its for-each.
	return allRows(flow.rows).flatMap((r) => r.steps);
}

/**
 * IMM-3225 (ADR 0006 3.6): the editor id of the Workflow step a call-form for-each's body is loaded as, by the
 * for-each's row id. It is no server step, so `Ids.steps` has no entry for it: while it is all the body holds, a save
 * writes it back as the for-each's own `call_workflow_id` and `input_map` (asCallForm).
 */
export const callKey = (rowId: string) => `${rowId}:call`;

function nextId(flow: Flow, prefix: 'row' | 'step'): string {
	// IMM-3224: ids are unique at every depth.
	const ids = prefix === 'row' ? allRows(flow.rows).map((r) => r.id) : steps(flow).map((s) => s.id);
	const n = Math.max(0, ...ids.map((id) => Number(id.slice(prefix.length + 1)) || 0));
	return `${prefix}-${n + 1}`;
}

/** The flow with one step's fields changed. */
export function updateStep(flow: Flow, id: string, change: StepChange): Flow {
	return { rows: mapRows(flow.rows, (r) => ({ ...r, steps: r.steps.map((s) => (s.id === id ? { ...s, ...change } : s)) })) };
}

/** The flow with one row's group settings changed (IMM-3224: at any depth). */
export function updateRow(flow: Flow, id: string, change: RowChange): Flow {
	return { rows: mapRows(flow.rows, (r) => (r.id === id ? { ...r, ...change } : r)) };
}

/** The flow without one step; a row left empty goes too (IMM-3224: at any depth). */
export function deleteStep(flow: Flow, id: string): Flow {
	// IMM-3237: an outcome that led to it goes to the next step instead, in the same edit (one undo brings both back).
	return fixTargets({ rows: prune(mapRows(flow.rows, (r) => ({ ...r, steps: r.steps.filter((s) => s.id !== id) }))) });
}

/**
 * IMM-3224 (ADR 0006 3.6): the flow with a call-form for-each's call moved into its body as one yielding Workflow
 * step, so the body can take more. Any other scope is left as it is.
 */
export function openBody(flow: Flow, scope: Scope): Flow {
	if (scope === null) return flow;
	const fe = allRows(flow.rows).find((r) => r.id === scope)?.forEach;
	if (!fe?.workflowId || bodyOf(fe).length > 0) return flow;
	// IMM-3228: named callKey (when free) like the call step a load makes, so a save writes it in the IMM-3226 order.
	const key = callKey(scope);
	const id = steps(flow).some((s) => s.id === key) ? nextId(flow, 'step') : key;
	const step: StepNode = { id, title: freeTitle(flow, 'Workflow step'), prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: fe.workflowId, inputMap: fe.inputMap, yield: true };
	return updateRow(flow, scope, { forEach: { ...fe, workflowId: null, inputMap: {}, body: [{ id: nextId(flow, 'row'), steps: [step] }] } });
}

/** IMM-3224: the flow with a step as a new last row of a scope (a call-form body opened first), or unchanged when there is no such scope. */
function addRow(flow: Flow, scope: Scope, make: (flow: Flow) => StepNode): Flow {
	const base = openBody(flow, scope);
	if (!rowsIn(base.rows, scope)) return flow;
	const row: Row = { id: nextId(base, 'row'), steps: [make(base)] };
	return { rows: withRowsIn(base.rows, scope, (rows) => [...rows, row]) };
}

/**
 * The flow with a new placeholder step as its last row. Its title is one no
 * other step has (New step, New step 2, ...), because the server refuses two
 * steps of one workflow with the same name (IMM-3189).
 */
export function addStep(flow: Flow, scope: Scope = null): Flow {
	return addRow(flow, scope, (f) => ({ id: nextId(f, 'step'), title: freeTitle(f, 'New step'), prompt: '', outcomes: [] }));
}

/** IMM-3224: the flow with a new Workflow step as the last row of a scope, titled Workflow step (or 2, ...), with no workflow picked. */
export function addWorkflowStep(flow: Flow, scope: Scope = null): Flow {
	return addRow(flow, scope, (f) => ({ id: nextId(f, 'step'), title: freeTitle(f, 'Workflow step'), prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: null, inputMap: {} }));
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
export function addApproval(flow: Flow, scope: Scope = null): Flow {
	return addRow(flow, scope, (f) => ({
		id: nextId(f, 'step'),
		title: freeTitle(f, 'Approval'),
		prompt: '',
		kind: 'approval',
		outcomes: GATE_ANSWERS.map((label) => newOutcome(label)),
		showOutputs: [],
		gateFields: []
	}));
}

/** IMM-3252: what a step card can be switched to: a regular (prompt) step, an approval gate, or a Workflow step. */
export type CardKind = 'prompt' | StepKind;

/** IMM-3252: a step's card kind; unset is a regular (prompt) step. */
export const cardKindOf = (step: StepNode): CardKind => step.kind ?? 'prompt';

/** IMM-3252: the type selector's choices, in its order: the short label on the card and the menu's words. */
export const CARD_KINDS: { value: CardKind; label: string; menu: string }[] = [
	{ value: 'prompt', label: 'Step', menu: 'Regular step' },
	{ value: 'approval', label: 'Approval', menu: 'Approval gate' },
	{ value: 'workflow', label: 'Workflow', menu: 'Workflow step' }
];

/**
 * IMM-3252: the flow with one step switched to another kind, under the same editor id (so selection, undo and the run
 * view follow it; the save replaces the server step, whose kind is fixed at create: see planSave). Kept where the new
 * kind has it: the title, yield and place; the prompt between a prompt step and a gate (its message); the named
 * outcomes, answers and Workflow answers as one another (ids, labels and targets), and fields where the kind takes
 * them: a gate's shared fields gather every outcome's fields, and a gate's fields go back onto a prompt step's first
 * answer (a prompt step with answers has no shared fields). Dropped: settings (prompt only), the call and mapping
 * (Workflow only), shown outputs (gate only), and every field on a Workflow step (the server refuses them there). A
 * gate needs an answer, so one made from a step with none starts with Approve and Request changes; a gate has no Any
 * route of its own, so a step's own target goes onto each answer that has none. A Repeat whose until is gone takes the
 * step's first answer, as addRepeat does. Unchanged for an unknown step or the kind it is already.
 */
export function switchKind(flow: Flow, stepId: string, to: CardKind): Flow {
	const step = steps(flow).find((s) => s.id === stepId);
	if (!step || cardKindOf(step) === to) return flow;
	const from = cardKindOf(step);
	const named = step.outcomes.filter((o) => o.label !== null).map((o) => ({ ...o, fields: [] as OutputFieldDraft[] }));
	const base = { id: step.id, title: step.title, ...(step.yield ? { yield: true } : {}) };
	const own = step.then !== undefined && step.then !== 'next' ? { then: step.then } : {};
	let next: StepNode;
	if (to === 'approval') {
		const answers = named.length > 0 ? named : GATE_ANSWERS.map((label) => newOutcome(label));
		const routed = own.then ? answers.map((o) => (o.then ? o : { ...o, then: own.then })) : answers;
		next = { ...base, prompt: from === 'prompt' ? step.prompt : '', kind: 'approval', outcomes: routed, showOutputs: [], gateFields: fieldsOf(step) };
	} else if (to === 'workflow') {
		next = { ...base, prompt: '', outcomes: named, kind: 'workflow', callWorkflowId: null, inputMap: {}, ...own };
	} else {
		const shared = step.gateFields ?? [];
		const outcomes = shared.length === 0 ? named : named.length > 0 ? named.map((o, i) => (i === 0 ? { ...o, fields: shared } : o)) : [{ ...newOutcome(null), fields: shared }];
		next = { ...base, prompt: from === 'approval' ? step.prompt : '', outcomes, ...own };
	}
	let rows = mapRows(flow.rows, (r) => (r.steps.some((s) => s.id === stepId) ? { ...r, steps: r.steps.map((s) => (s.id === stepId ? next : s)) } : r));
	const row = allRows(rows).find((r) => r.steps.some((s) => s.id === stepId))!;
	const first = next.outcomes.find((o) => o.label !== null);
	if (row.repeat && repeatLast(row)?.id === stepId && !untilOf(row)) rows = mapRows(rows, (r) => (r.id === row.id ? { ...r, repeat: { untilOutcomeId: first?.id ?? null } } : r));
	return fixTargets({ rows });
}

/**
 * IMM-3224: why a step or a row may not move to a target, in the person's words, or null. A for-each never goes into
 * its own body, and bodies nest at most MAX_BODY_DEPTH deep. A step can always move: only a for-each adds a level.
 */
export function moveProblem(flow: Flow, moved: { rowId: string } | { stepId: string }, target: DropTarget): string | null {
	if (!('rowId' in moved)) return null;
	const row = allRows(flow.rows).find((r) => r.id === moved.rowId);
	if (!row) return null;
	const scope = target.kind === 'row' ? (target.scope ?? null) : scopeOfStep(flow, target.stepId);
	if (scope === undefined) return null;
	if (scope !== null && allRows([row]).some((r) => r.id === scope)) return OWN_BODY_HINT;
	return scopeDepth(flow, scope) + rowBodyDepth(row) > MAX_BODY_DEPTH ? DEPTH_HINT : null;
}

/**
 * The flow with a step moved to a target. Beside a step it joins that step's
 * group; into a row of its own it leaves its group (or moves). A row it leaves
 * empty goes, and a move that changes nothing returns the same structure.
 */
export function moveStep(flow: Flow, id: string, target: DropTarget): Flow {
	const from = locate(flow.rows, (r) => r.steps.some((s) => s.id === id));
	if (!from) return flow;
	if (target.kind === 'beside' && target.stepId === id) return flow;
	// IMM-3224: the scope it lands in, at any depth; a call-form body is opened to take it.
	const to = target.kind === 'beside' ? scopeOfStep(flow, target.stepId) : (target.scope ?? null);
	if (to === undefined || !rowsIn(flow.rows, to)) return flow;
	const base = openBody(flow, to);
	const src = from.rows[from.index];
	const moved = src.steps.find((s) => s.id === id)!;
	// IMM-3224: yield is for body steps only.
	const step = to === null ? dropYield(moved) : moved;
	// A row the step leaves empty goes.
	const emptied = src.steps.length === 1;
	// IMM-3193: group settings are settled once the final rows are built (prune, ungroup), so a step put back beside its sibling keeps them.
	let rows = withRowsIn(base.rows, from.scope, (rs) => rs.map((r) => (r.id === src.id ? { ...r, steps: r.steps.filter((s) => s.id !== id) } : r)));

	if (target.kind === 'beside') {
		let found = false;
		rows = withRowsIn(rows, to, (rs) =>
			rs.map((row) => {
				const i0 = row.steps.findIndex((s) => s.id === target.stepId);
				if (i0 < 0) return row;
				found = true;
				const i = i0 + (target.side === 'after' ? 1 : 0);
				const steps2 = [...row.steps.slice(0, i), step, ...row.steps.slice(i)];
				// IMM-3194: a step that lands last in a Repeat with no until picked takes its first named outcome, as addRepeat does.
				const first = step.outcomes.find((o) => o.label !== null);
				const pick = row.repeat && !untilOf({ ...row, steps: steps2 }) && steps2[steps2.length - 1] === step && first;
				return { ...row, steps: steps2, ...(pick ? { repeat: { untilOutcomeId: first.id } } : {}) };
			})
		);
		return found ? { rows: prune(rows) } : flow;
	}

	// Its own row: keep the old row's id when the step leaves it empty, so the move reads as the same row moving.
	const into = rowsIn(rows, to)!;
	const back = emptied && target.before === src.id;
	if (back && to !== from.scope) return flow;
	if (target.before !== null && !back && !into.some((r) => r.id === target.before)) return flow;
	const id2 = emptied ? src.id : nextId(base, 'row');
	rows = withRowsIn(rows, from.scope, (rs) => rs.filter((r) => !(r.id === src.id && emptied)));
	rows = withRowsIn(rows, to, (rs) => {
		const at = back ? from.index : target.before === null ? rs.length : rs.findIndex((r) => r.id === target.before);
		return [...rs.slice(0, at), { id: id2, steps: [step] }, ...rs.slice(at)];
	});
	return { rows: prune(rows) };
}

/**
 * IMM-3224: the flow with a whole row (a step's row, a group, a Repeat or a for-each with its body) moved to a row
 * target at any depth. Unchanged when it would not move or moveProblem refuses it. Its steps lose yield at the top level.
 */
export function moveRow(flow: Flow, rowId: string, target: DropTarget): Flow {
	if (target.kind !== 'row' || target.before === rowId || moveProblem(flow, { rowId }, target)) return flow;
	const from = locate(flow.rows, (r) => r.id === rowId);
	const to = target.scope ?? null;
	if (!from || !rowsIn(flow.rows, to)) return flow;
	const base = openBody(flow, to);
	const row = to === null ? withoutYield(from.rows[from.index]) : from.rows[from.index];
	let rows = withRowsIn(base.rows, from.scope, (rs) => rs.filter((r) => r.id !== rowId));
	const into = rowsIn(rows, to)!;
	const at = target.before === null ? into.length : into.findIndex((r) => r.id === target.before);
	if (at < 0) return flow;
	rows = withRowsIn(rows, to, (rs) => [...rs.slice(0, at), row, ...rs.slice(at)]);
	return { rows: prune(rows) };
}

/** IMM-3224: whether a step may yield: only in a for-each body (ADR 0006 3.5). */
export const canYield = (flow: Flow, stepId: string): boolean => {
	const scope = scopeOfStep(flow, stepId);
	return scope !== undefined && scope !== null;
};

/** IMM-3234: whether a step promotes one of its fields to a variable. */
export const promotes = (step: StepNode): boolean => fieldsOf(step).some((f) => f.variable === true);

/**
 * IMM-3224: the flow with a step's yield flag set or cleared; setting it outside a body changes nothing. IMM-3234: nor
 * on a step that promotes a variable (the server refuses the pair).
 */
export function setYield(flow: Flow, stepId: string, on: boolean): Flow {
	if (on && !canYield(flow, stepId)) return flow;
	if (on && steps(flow).some((s) => s.id === stepId && promotes(s))) return flow;
	return { rows: mapRows(flow.rows, (r) => ({ ...r, steps: r.steps.map((s) => (s.id !== stepId ? s : on ? { ...s, yield: true } : dropYield(s))) })) };
}

/**
 * IMM-3228 (ADR 0006 3.5): the flow with a row's yield set or cleared: a nested for-each's own, or a parallel group's
 * join. Setting it at the top level, or on a row that is neither, changes nothing.
 */
export function setRowYield(flow: Flow, rowId: string, on: boolean): Flow {
	const row = allRows(flow.rows).find((r) => r.id === rowId);
	if (!row) return flow;
	const scope = scopeOfRow(flow, rowId);
	if (on && (scope === undefined || scope === null)) return flow;
	if (row.forEach) {
		if ((row.forEach.yield === true) === on) return flow;
		const { yield: _yield, ...fe } = row.forEach;
		return updateRow(flow, rowId, { forEach: on ? { ...fe, yield: true } : fe });
	}
	if (on && !isParallel(row)) return flow;
	if ((row.joinYield === true) === on) return flow;
	return { rows: mapRows(flow.rows, (r) => (r.id !== rowId ? r : on ? { ...r, joinYield: true } : withoutJoinYield(r))) };
}

/** IMM-3228: a row without its join's yield. */
function withoutJoinYield(r: Row): Row {
	const { joinYield: _joinYield, ...rest } = r;
	return rest;
}

/** IMM-3228: whether a row is a parallel group, which has a join (a for-each and a Repeat have none of their own). */
export const isParallel = (r: Row): boolean => !r.forEach && !r.repeat && r.steps.length > 1 && modeOf(r) === 'parallel';

/**
 * IMM-3228 (ADR 0006 3.6): the flow with a call-form for-each's call no longer yielding: its call becomes a Workflow
 * step in its body (openBody) that does not yield, so it saves as a body. A body holding just the one yielding
 * Workflow step a call form loads as (a folded call form) has that step's yield cleared. Anything else is unchanged.
 */
export function unyieldCall(flow: Flow, rowId: string): Flow {
	const fe = allRows(flow.rows).find((r) => r.id === rowId)?.forEach;
	if (!fe) return flow;
	const base = fe.workflowId && bodyOf(fe).length === 0 ? openBody(flow, rowId) : flow;
	const body = rowsIn(base.rows, rowId) ?? [];
	const only = body.length === 1 && !body[0].forEach && body[0].steps.length === 1 ? body[0].steps[0] : undefined;
	return only && isWorkflowStep(only) && only.yield ? setYield(base, only.id, false) : flow;
}

/**
 * IMM-3228 (ADR 0006 3.5): the names of what yields in a for-each's own body, in flow order: each yielding step, nested
 * for-each and parallel group's join (as Join, or Join 2 for the body's second parallel group). A nested body's yields are its own for-each's, not listed.
 */
export function yieldNames(fe: ForEach): string[] {
	const out: string[] = [];
	const groups = bodyOf(fe).filter(isParallel);
	for (const r of bodyOf(fe)) {
		if (r.forEach) {
			if (r.forEach.yield) out.push(r.forEach.name.trim() || 'For each');
			continue;
		}
		for (const s of r.steps) if (s.yield) out.push(s.title.trim() || UNTITLED);
		if (isParallel(r) && r.joinYield) out.push(groups.length === 1 ? 'Join' : `Join ${groups.indexOf(r) + 1}`);
	}
	return out;
}

let fieldSeq = 0;
/** A new output node: no name yet, text. */
export function newField(): OutputFieldDraft {
	return { id: `field-${++fieldSeq}`, label: '', type: 'text' };
}

/** IMM-3245: a new field of a list of objects, text, named '' until it is named. */
export function newSubField(): SubFieldDraft {
	return { id: `sub-${++fieldSeq}`, label: '', type: 'text' };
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
	return step && outcome && field && isListField(field) ? { step, field, outcome } : null;
}

/**
 * Why a for-each cannot run as it is, or null (IMM-3191): its list is a field of a named outcome, so it is missing at
 * run time whenever another outcome is chosen, and the container (linked by Any) runs whatever was chosen.
 */
export function forEachWarning(flow: Flow, row: Row): string | null {
	const source = forEachSource(flow, row);
	if (!source || source.outcome.label === null) return null;
	return `“${source.field.label.trim() || 'This list'}” only exists when “${source.outcome.label.trim() || 'an unnamed output'}” is chosen.`;
}

/** Whether a for-each may run over a step's field (IMM-3191): a list of the implicit outcome, there whatever happens. */
export const canForEach = (step: StepNode, fieldId: string): boolean =>
	step.outcomes.some((o) => o.label === null && o.fields.some((f) => f.id === fieldId && isListField(f)));

/** Every name a step or a for-each of the flow holds, lower-cased: the server's step names are unique ignoring case. */
const takenNames = (flow: Flow) => new Set([...steps(flow).map((s) => s.title.trim()), ...allRows(flow.rows).flatMap((r) => (r.forEach ? [r.forEach.name] : []))].map((n) => n.toLowerCase()));

/** A name no step or for-each holds: the base, or the base with 2, 3, ... (cut to the server's 100 characters). */
function uniqueName(base: string, taken: Set<string>): string {
	const cut = (n: string, suffix: string) => Array.from(n).slice(0, 100 - Array.from(suffix).length).join('').trimEnd() + suffix;
	let name = cut(base, '');
	for (let i = 2; taken.has(name.toLowerCase()); i++) name = cut(base, ` ${i}`);
	return name;
}

/**
 * The flow with a for-each over a step's list output, as a container right after the step's row with no workflow
 * picked yet (IMM-3191). One per output: asking again changes nothing. IMM-3224: in the step's own scope, and not
 * when that would nest bodies past MAX_BODY_DEPTH (see canAddForEach).
 */
export function addForEach(flow: Flow, stepId: string, fieldId: string): Flow {
	if (allRows(flow.rows).some((r) => r.forEach?.stepId === stepId && r.forEach.fieldId === fieldId)) return flow;
	const from = locate(flow.rows, (r) => r.steps.some((s) => s.id === stepId));
	if (!from || !canAddForEach(flow, stepId)) return flow;
	const step = from.rows[from.index].steps.find((s) => s.id === stepId)!;
	// IMM-3191: only over a list every run of the step has.
	if (!canForEach(step, fieldId)) return flow;
	const field = fieldsOf(step).find((f) => f.id === fieldId);
	const name = uniqueName(`For each ${field?.label.trim() || 'item'}`, takenNames(flow));
	const row: Row = { id: nextId(flow, 'row'), steps: [], forEach: { stepId, fieldId, concurrency: 1, workflowId: null, inputMap: {}, name } };
	const at = from.index;
	return { rows: withRowsIn(flow.rows, from.scope, (rs) => [...rs.slice(0, at + 1), row, ...rs.slice(at + 1)]) };
}

/** IMM-3224: whether a for-each may be made beside a step: its body would be one level deeper than the step's scope. */
export function canAddForEach(flow: Flow, stepId: string): boolean {
	const scope = scopeOfStep(flow, stepId);
	return scope !== undefined && scopeDepth(flow, scope) + 1 <= MAX_BODY_DEPTH;
}

/** The flow without a for-each, at any depth (IMM-3224: its body goes with it; undo brings both back). */
export function removeForEach(flow: Flow, rowId: string): Flow {
	const from = locate(flow.rows, (r) => r.id === rowId);
	if (!from) return flow;
	return { rows: withRowsIn(flow.rows, from.scope, (rs) => rs.filter((r) => r.id !== rowId)) };
}

/** A workflow a for-each or a Workflow step may call, as much of it as picking and mapping need (IMM-3191, IMM-3227). */
export interface Callee {
	id: string;
	inputs?: CalleeInput[] | null;
}

/**
 * IMM-3227: the mapping a newly picked callee starts with. In a for-each body (or a call-form for-each) every input is
 * text, so a workflow with a single input takes the item there (IMM-3191); otherwise the mapping starts empty, filled
 * in on the card.
 */
export function startMap(w: Callee, inBody: boolean): Record<string, string> {
	const inputs = w.inputs ?? [];
	return inBody && inputs.length === 1 ? { [inputs[0].name]: ITEM } : {};
}

/** A for-each calling a picked workflow (IMM-3191), its mapping started as startMap does. */
export function pickWorkflow(fe: ForEach, w: Callee): ForEach {
	return { ...fe, workflowId: w.id, inputMap: startMap(w, true) };
}

/**
 * Whether a step may be wrapped in a new Repeat (IMM-3194): only a step alone in a plain row. A step in a group (a
 * repeat holds steps in sequence only) or already in a repeat (the cap counts across the outer loop's passes) may not.
 */
export function canRepeat(flow: Flow, stepId: string): boolean {
	// IMM-3224: at any depth, and a Workflow step too.
	const row = allRows(flow.rows).find((r) => r.steps.some((s) => s.id === stepId));
	return !!row && !row.repeat && !row.forEach && row.steps.length === 1;
}

/**
 * The flow with a step's row made a Repeat container (IMM-3194). The until starts as the step's first named outcome
 * when it has any, else unset until outcomes are given. Unchanged when the step may not repeat (see canRepeat).
 */
export function addRepeat(flow: Flow, stepId: string): Flow {
	if (!canRepeat(flow, stepId)) return flow;
	const row = allRows(flow.rows).find((r) => r.steps.some((s) => s.id === stepId))!;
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
	const row = allRows(flow.rows).find((r) => r.id === rowId);
	const last = row?.repeat ? repeatLast(row) : undefined;
	if (!row || !last || hasNamedOutcome(last)) return flow;
	const done = last.outcomes[0] ? { ...last.outcomes[0], label: DONE } : newOutcome(DONE);
	const outcomes = [done, newOutcome(REPEAT_OUTCOMES[1])];
	return updateRow(updateStep(flow, last.id, { outcomes }), rowId, { repeat: { untilOutcomeId: done.id } });
}

/** IMM-3230: a shown output as the server takes it (cleanShowOutputs): steps.<step>.output, or a field of it. */
const SHOW_OUTPUT = /^steps\.[a-z0-9_]+\.output(\.([A-Za-z_][A-Za-z0-9_-]*|[0-9]+))*$/;
/** IMM-3234: or a variable's bare name (IMM-3233): an input-style name that is not reserved. */
const SHOW_VARIABLE = /^[a-z][a-z0-9_]{0,39}$/;
const RESERVED_NAMES = ['item', 'item_index', 'steps'];

/**
 * IMM-3230: why a path may not be added to a gate's shown outputs, in the person's words, or null. As the server: at
 * most 10, each steps.<step>.output or a field of it (at most 500 characters), none twice.
 */
export function showOutputProblem(shown: string[], path: string): string | null {
	const p = path.trim();
	if (p === '') return 'Pick or type an output to show.';
	if (shown.length >= MAX_SHOW_OUTPUTS) return `A gate shows at most ${MAX_SHOW_OUTPUTS} outputs.`;
	const variable = SHOW_VARIABLE.test(p) && !RESERVED_NAMES.includes(p);
	if (Array.from(p).length > 500 || (!SHOW_OUTPUT.test(p) && !variable)) return 'Use an earlier output, such as steps.build.output or steps.build.output.url.';
	if (shown.includes(p)) return 'That output is shown already.';
	return null;
}

/**
 * IMM-3237: the server step a row is entered by, when it is one: a plain row's step, a sequential group's or a
 * Repeat's first step, or a for-each (its row id). Null for a parallel group, entered by all its steps at once.
 */
export function rowEntry(r: Row): string | null {
	if (r.forEach) return r.id;
	if (r.steps.length === 0) return null;
	return r.repeat || r.steps.length === 1 || modeOf(r) === 'sequential' ? r.steps[0].id : null;
}

/** IMM-3237: whether a step's named outcomes may take a target: one in a plain row or a sequential group (see Then). */
function routable(r: Row): boolean {
	return !r.forEach && !r.repeat && (r.steps.length === 1 || modeOf(r) === 'sequential');
}

/** IMM-3237: whether a step's named outcomes may each lead somewhere of their own (see Then). */
export function canRoute(flow: Flow, stepId: string): boolean {
	const row = allRows(flow.rows).find((r) => r.steps.some((s) => s.id === stepId));
	return !!row && routable(row);
}

/** IMM-3237: whether a step's own (Any) output may lead somewhere other than next: only a plain row's step. */
export function canRouteAny(flow: Flow, stepId: string): boolean {
	const row = allRows(flow.rows).find((r) => r.steps.some((s) => s.id === stepId));
	// IMM-3250: nor a gate's: the server offers no Any for a gate (every answer is listed), so it has no node to start from.
	return !!row && routable(row) && row.steps.length === 1 && !row.steps.some((s) => s.id === stepId && isGate(s));
}

/** IMM-3237: one choice of a "then" select: its value as the select holds it, its words, and the target it is. */
export interface ThenChoice {
	value: string;
	label: string;
	then: Then;
	/** IMM-3238: the target's own words (a step's title, a for-each's name), for a step target. */
	name?: string;
	/** IMM-3276: set on a for-each body's End choice, which finishes the item rather than ending the run. */
	body?: boolean;
}

/** IMM-3250: a Repeat's last step's routing, which the Repeat owns: its first step (id and words) and the until answer. */
export interface RepeatRoute {
	first: string;
	name: string;
	until: string | null;
}

/** IMM-3237: a target as a select's value: next, end, or `to:<id>` (forward or back alike: the position decides). */
export const thenValue = (t: Then | undefined): string => thenTarget(t) === null ? ((t as 'next' | 'end' | undefined) ?? 'next') : `to:${thenTarget(t)}`;

/** IMM-3237: a target's words, for a reader and the select. */
function targetName(flow: Flow, id: string): string {
	const row = allRows(flow.rows).find((r) => r.id === id);
	if (row?.forEach) return row.forEach.name.trim() || 'For each';
	return steps(flow).find((s) => s.id === id)?.title.trim() || UNTITLED;
}

/**
 * IMM-3237: what an outcome of a step may lead to: Next, End, then each row entry of the step's scope in order, later
 * ones as forward targets and earlier ones (its own row included) as loops back. None when the step may not route.
 */
export function thenChoices(flow: Flow, stepId: string): ThenChoice[] {
	const scope = scopeOfStep(flow, stepId);
	const rows = scope === undefined ? undefined : rowsIn(flow.rows, scope);
	if (!rows || !canRoute(flow, stepId)) return [];
	const at = rows.findIndex((r) => r.steps.some((s) => s.id === stepId));
	const out: ThenChoice[] = [
		{ value: 'next', label: 'Next', then: 'next' },
		{ value: 'end', label: scope === null ? 'End' : 'Item done', then: 'end', ...(scope === null ? {} : { body: true }) }
	];
	rows.forEach((r, i) => {
		const id = rowEntry(r);
		if (id === null) return;
		const then: Then = i > at ? { step: id } : { loop: id };
		const name = targetName(flow, id);
		out.push({ value: thenValue(then), label: i > at ? `Go to ${name}` : `Back to ${name}`, then, name });
	});
	return out;
}

/** IMM-3237: the target a select value names for a step, or undefined when it is none of its choices. */
export const parseThen = (flow: Flow, stepId: string, value: string): Then | undefined => thenChoices(flow, stepId).find((c) => c.value === value)?.then;

/**
 * IMM-3237: the flow with one outcome's target set (null: the step's own Any target), `next` stored as unset. Unchanged
 * when the step may not take it, or the target is not one of its choices.
 */
export function setThen(flow: Flow, stepId: string, outcomeId: string | null, then: Then): Flow {
	const step = steps(flow).find((s) => s.id === stepId);
	if (!step || (outcomeId === null ? !canRouteAny(flow, stepId) : !canRoute(flow, stepId))) return flow;
	if (!thenChoices(flow, stepId).some((c) => thenValue(c.then) === thenValue(then))) return flow;
	const set = <T extends { then?: Then }>(x: T): T => {
		const { then: _then, ...rest } = x;
		return (then === 'next' ? rest : { ...rest, then }) as T;
	};
	// The step whole, not updateStep: a merge would keep the old target when `next` drops it.
	if (outcomeId === null) return { rows: mapRows(flow.rows, (r) => ({ ...r, steps: r.steps.map((s) => (s.id === stepId ? set(s) : s)) })) };
	if (!step.outcomes.some((o) => o.id === outcomeId && o.label !== null)) return flow;
	return updateStep(flow, stepId, { outcomes: step.outcomes.map((o) => (o.id === outcomeId ? set(o) : o)) });
}

/**
 * IMM-3237: the flow with every target made true to where things now are: one whose step has gone, or is no longer a
 * row entry of the step's scope, falls back to next; forward and back are named again by position (a move may turn
 * one into the other); a step that may no longer route (now in a parallel group or a Repeat) loses its targets, and
 * only a plain row's step keeps its own. The same flow when nothing changes, so an edit's undo entry holds both.
 */
export function fixTargets(flow: Flow): Flow {
	let changed = false;
	const fix = (rows: Row[]): Row[] =>
		rows.map((r, at) => {
			const entries = new Map(rows.flatMap((x, i) => (rowEntry(x) === null ? [] : [[rowEntry(x)!, i] as const])));
			const may = routable(r);
			const fixed = (t: Then | undefined, ok: boolean): Then | undefined => {
				const id = thenTarget(t);
				if (t === undefined || t === 'next') return undefined;
				if (!ok) return undefined;
				if (id === null) return t;
				const i = entries.get(id);
				if (i === undefined) return undefined;
				const want: Then = i > at ? { step: id } : { loop: id };
				return thenValue(want) === thenValue(t) && ('step' in want) === ('step' in (t as object)) ? t : want;
			};
			const stepsNow = r.steps.map((s) => {
				const own = fixed(s.then, may && r.steps.length === 1);
				const outcomes = s.outcomes.map((o) => {
					const t = fixed(o.then, may && o.label !== null);
					if (t === o.then) return o;
					changed = true;
					const { then: _then, ...rest } = o;
					return t === undefined ? rest : { ...rest, then: t };
				});
				const outsSame = outcomes.every((o, i) => o === s.outcomes[i]);
				if (own === s.then && outsSame) return s;
				changed = true;
				const { then: _then, ...rest } = s;
				return { ...rest, outcomes: outsSame ? s.outcomes : outcomes, ...(own === undefined ? {} : { then: own }) };
			});
			const same = stepsNow.every((s, i) => s === r.steps[i]);
			const body = r.forEach?.body ? fix(r.forEach.body) : undefined;
			const bodySame = !body || body.every((b, i) => b === r.forEach!.body![i]);
			if (same && bodySame) return r;
			return { ...r, steps: same ? r.steps : stepsNow, ...(bodySame ? {} : { forEach: { ...r.forEach!, body } }) };
		});
	const rows = fix(flow.rows);
	return changed ? { rows } : flow;
}
