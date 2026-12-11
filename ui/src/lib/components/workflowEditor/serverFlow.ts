import { ApiError } from '$lib/api';
import { outputsProblem, previewNames, toFields, type FieldRow, type OutputField } from '$lib/api/outputFields';
import { workflowLinkErrorText, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';
import { ANY_ANSWER, workflowStepErrorText, type AnswerInput, type StepFields, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { forEachSource, forEachWarning, steps as flowSteps, type Flow, type Outcome, type OutputType, type Row, type StepNode } from './flow';

/**
 * Loading and saving the new editor's flow (IMM-3189). The server keeps steps
 * in order and links between their outputs; the editor keeps rows. For now the
 * editor draws and saves only a plain sequence: prompt steps, each step's Any
 * output linked to the next one. A step's named outcomes are its declared
 * answers, each with its own fields (IMM-3197); the answers have no links of
 * their own, so every outcome follows Any to the next row. The last step's Any
 * is left unlinked, which the server treats as the end of the run (an explicit
 * End link found there on load is kept: it means the same).
 *
 * A for-each container is a `for_each` step in the row order (IMM-3191), with the Any links of any row. It calls a
 * workflow (`call_workflow_id`, `input_map`) over `list_path`, `steps.<source step name as a slug>.output.<field>`,
 * which names a list field of an earlier step; a rename of that step changes the path, and the next save writes it.
 *
 * The pure parts: `fromServer` (server state to a flow, or a read-only flow
 * when it is not a sequence) and `planSave` (a flow and the last saved state to
 * a list of operations). `applyPlan` runs the operations, keeping the saved
 * state and the id maps up to date after each one, so a failure part way leaves
 * them true to the server and a retry plans only what is left.
 */

/** What the server holds, as last read or written: steps in order, and every link. */
export interface Saved {
	steps: WorkflowStep[];
	links: WorkflowStepLink[];
}

/**
 * Editor step id to server step id, output tab id to its saved field name (kept once saved: later steps read it), and
 * named outcome id to its server answer id (IMM-3197: kept across renames, so links and conditions stay with it).
 */
export interface Ids {
	steps: Map<string, string>;
	fields: Map<string, string>;
	answers: Map<string, string>;
}

const FROM_SERVER: Partial<Record<OutputField['type'], OutputType>> = {
	text: 'text',
	number: 'number',
	text_list: 'list'
};
const TO_SERVER: Record<OutputType, OutputField['type']> = {
	text: 'text',
	number: 'number',
	list: 'text_list'
};

const kindOf = (s: WorkflowStep) => s.kind ?? 'prompt';
const fieldsOf = (s: WorkflowStep | undefined): OutputField[] => s?.output_fields ?? [];
const savedFieldId = (stepId: string, name: string) => `saved-${stepId}-${name}`;
const answersOf = (s: WorkflowStep | undefined) => s?.answers ?? [];

/**
 * One character lowercased as Go's unicode.ToLower does (IMM-3191): one code point to one. JS lowercases a whole
 * string with full case mapping, where İ becomes i plus a combining dot and Σ depends on its neighbours; the simple
 * mapping Go uses is the first code point of the character's own lowercase.
 */
const lowerRune = (c: string) => String.fromCodePoint(c.toLowerCase().codePointAt(0) ?? c.codePointAt(0)!);

/** A step's name as the server reads it in a path (IMM-3191, server stepSlugOf): lowercase, other runs become _. */
export const slugOf = (name: string) =>
	Array.from(name, lowerRune)
		.join('')
		.replace(/[^a-z0-9]+/g, '_')
		.replace(/^_+|_+$/g, '');

/** The list path of a list field of a step (IMM-3191). */
export const listPathOf = (stepName: string, field: string) => `steps.${slugOf(stepName.trim())}.output.${field}`;

const LIST_PATH = /^steps\.([a-z0-9_]+)\.output\.([A-Za-z_][A-Za-z0-9_-]*)$/;

/**
 * The step and list field a for_each step's list path names (IMM-3191): a prompt step among `before`, the only step of
 * `all` with that slug, and one of its list fields. Null for any other shape, which the new editor does not draw.
 * A named outcome's field (answer_id) loads too, so the container can say why it cannot run and saving pauses.
 */
function listSource(s: WorkflowStep, before: WorkflowStep[], all: WorkflowStep[]): { step: WorkflowStep; field: OutputField } | null {
	const m = LIST_PATH.exec(s.list_path ?? '');
	if (!m) return null;
	const named = all.filter((x) => slugOf(x.name) === m[1]);
	if (named.length !== 1 || !before.includes(named[0]) || kindOf(named[0]) !== 'prompt') return null;
	const field = fieldsOf(named[0]).find((f) => f.name === m[2] && f.type === 'text_list');
	return field ? { step: named[0], field } : null;
}

/**
 * Whether a step's fields fit the editor's outcomes (IMM-3197): with no answers, every field is shared (the implicit
 * outcome); with answers, every field names one of them (named outcomes). Answers and shared fields together do not fit.
 */
function outcomesFit(s: WorkflowStep): boolean {
	const answers = new Set(answersOf(s).map((a) => a.id));
	return answers.size === 0 ? fieldsOf(s).every((f) => !f.answer_id) : fieldsOf(s).every((f) => f.answer_id !== undefined && answers.has(f.answer_id));
}

/**
 * The save journal (IMM-3197). Going from the implicit outcome to named ones takes two writes: the answers, then the
 * fields naming the new answers' ids. Between them the server holds answers and shared fields, which loads read-only.
 * So before the first write the editor records, by server step id, the answer label each stored field will belong to,
 * and drops the entry once a write of that step's fields lands. A load that finds a step half way, with an entry that
 * matches it, takes the recorded assignment and saves it.
 */
export type Journal = Record<string, Record<string, string>>;

export interface SaveJournal {
	read(): Journal;
	write(stepId: string, fields: Record<string, string>): void;
	clear(stepId: string): void;
	/** Drops every entry but these steps' (stale or unmatched ones). */
	keep(stepIds: string[]): void;
}

const isJournal = (v: unknown): v is Journal =>
	typeof v === 'object' &&
	v !== null &&
	!Array.isArray(v) &&
	Object.values(v).every((e) => typeof e === 'object' && e !== null && !Array.isArray(e) && Object.values(e).every((l) => typeof l === 'string'));

/** The save journal of one workflow in this browser's storage (IMM-3197). A best effort: storage that fails is no journal. */
export function storedJournal(workflowId: string, storage?: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>): SaveJournal {
	// IMM-3197: reading localStorage throws when the browser blocks site storage; null is no journal.
	const area = () => {
		try {
			return storage ?? globalThis.localStorage ?? null;
		} catch {
			return null;
		}
	};
	const key = `huddle.workflowEditor.saveJournal.${workflowId}`;
	const read = (): Journal => {
		try {
			const v: unknown = JSON.parse(area()?.getItem(key) ?? '{}');
			return isJournal(v) ? v : {};
		} catch {
			return {};
		}
	};
	const store = (j: Journal) => {
		try {
			if (Object.keys(j).length === 0) area()?.removeItem(key);
			else area()?.setItem(key, JSON.stringify(j));
		} catch {
			// Full or blocked: a reload part way then loads read-only, as with no journal.
		}
	};
	return {
		read,
		write: (stepId, fields) => store({ ...read(), [stepId]: fields }),
		clear: (stepId) => {
			const j = read();
			if (!(stepId in j)) return;
			delete j[stepId];
			store(j);
		},
		keep: (stepIds) => store(Object.fromEntries(Object.entries(read()).filter(([k]) => stepIds.includes(k))))
	};
}

/**
 * A step's journal entry when it is half way from the implicit outcome to named ones (IMM-3197): it has answers and
 * only shared fields, the entry names exactly its fields, and every label it gives is one of its answers. Else null.
 */
function resumable(s: WorkflowStep, journal: Journal | undefined): Record<string, string> | null {
	const entry = journal?.[s.id];
	const fields = fieldsOf(s);
	if (!entry || answersOf(s).length === 0 || fields.length === 0 || fields.some((f) => f.answer_id)) return null;
	const names = Object.keys(entry);
	if (names.length !== fields.length || fields.some((f) => !names.includes(f.name))) return null;
	const labels = new Set(answersOf(s).map((a) => a.label.toLowerCase()));
	return names.every((n) => labels.has(entry[n].toLowerCase())) ? entry : null;
}

/**
 * The steps in the order the new editor draws them, or null when the graph is
 * not a plain sequence: every step a prompt step whose answers and fields fit
 * the editor's outcomes, outputs it can show and no visual group (or a for_each
 * step over an earlier step's list field, IMM-3191), and Any links
 * that walk from the first step (by position) through every step once, with no
 * split, join or loop. An answer with links of its own (a branch) is not drawn
 * yet (IMM-3197). A step half way to named outcomes fits when the journal has a matching entry for it.
 */
export function chainOf(steps: WorkflowStep[], links: WorkflowStepLink[], journal?: Journal): WorkflowStep[] | null {
	const ordered = [...steps].sort((a, b) => a.position - b.position);
	// A step in a visual group (group_id) is not drawn by the new editor yet, so it is read-only too (IMM-3189).
	const plain = (s: WorkflowStep) =>
		!s.group_id &&
		(kindOf(s) === 'for_each'
			? answersOf(s).length === 0 && fieldsOf(s).length === 0
			: kindOf(s) === 'prompt' && (outcomesFit(s) || resumable(s, journal) !== null) && fieldsOf(s).every((f) => FROM_SERVER[f.type]));
	if (!ordered.every(plain)) return null;
	const byId = new Map(ordered.map((s) => [s.id, s]));
	const next = new Map<string, string | null>();
	for (const l of links) {
		if (l.answer_id || !byId.has(l.from_step_id) || next.has(l.from_step_id)) return null;
		next.set(l.from_step_id, l.to_step_id);
	}
	const chain: WorkflowStep[] = [];
	for (let at: string | null = ordered[0]?.id ?? null; at !== null; at = next.get(at) ?? null) {
		const s = byId.get(at);
		if (!s || chain.includes(s)) return null;
		chain.push(s);
	}
	if (chain.length !== ordered.length) return null;
	// A for_each reads a list field of a step before it (IMM-3191).
	return chain.every((s, i) => kindOf(s) !== 'for_each' || listSource(s, chain.slice(0, i), ordered) !== null) ? chain : null;
}

/**
 * The flow for what the server holds. `editable` is false when it is not a
 * plain sequence: the flow then shows its steps in position order, with the
 * outputs it can show, for reading only.
 *
 * `resumed` are the server ids of steps loaded from their journal entry (IMM-3197): half way to named outcomes, with
 * the second write still to do, so the flow is unsaved as loaded. Other entries are stale or unmatched.
 */
export function fromServer(
	steps: WorkflowStep[],
	links: WorkflowStepLink[],
	journal?: Journal
): { flow: Flow; ids: Ids; editable: boolean; resumed: string[] } {
	const chain = chainOf(steps, links, journal);
	const shown = chain ?? [...steps].sort((a, b) => a.position - b.position);
	const ids: Ids = { steps: new Map(), fields: new Map(), answers: new Map() };
	const resumed: string[] = [];
	const rows = shown.map((s, i): Row => {
		const source = chain !== null && kindOf(s) === 'for_each' ? listSource(s, chain.slice(0, i), shown) : null;
		if (source) {
			// A for-each container (IMM-3191), keyed by its row id; the mapping is kept as the server has it.
			const id = `row-${i + 1}`;
			ids.steps.set(id, s.id);
			const forEach = {
				stepId: source.step.id,
				fieldId: savedFieldId(source.step.id, source.field.name),
				concurrency: s.concurrency || 1,
				workflowId: s.call_workflow_id ?? null,
				inputMap: { ...(s.input_map ?? {}) },
				name: s.name
			};
			return { id, steps: [], forEach };
		}
		ids.steps.set(s.id, s.id);
		const drafts = (fs: OutputField[]) =>
			fs
				.filter((f) => FROM_SERVER[f.type])
				.map((f) => {
					const id = savedFieldId(s.id, f.name);
					ids.fields.set(id, f.name);
					return { id, label: f.label, type: FROM_SERVER[f.type]! };
				});
		let outcomes: Outcome[];
		const entry = chain !== null && !outcomesFit(s) ? resumable(s, journal) : null;
		if (entry) resumed.push(s.id);
		if (answersOf(s).length > 0 && (outcomesFit(s) || entry)) {
			// Its answers as named outcomes in order, each with its own fields (IMM-3197): by answer_id, or by the
			// journal's labels for a step half way. Conditions stay on the server, unshown.
			const mine = (f: OutputField, a: { id: string; label: string }) => (entry ? entry[f.name].toLowerCase() === a.label.toLowerCase() : f.answer_id === a.id);
			outcomes = answersOf(s).map((a) => {
				const id = `saved-answer-${a.id}`;
				ids.answers.set(id, a.id);
				return { id, label: a.label, fields: drafts(fieldsOf(s).filter((f) => mine(f, a))), saved: true };
			});
		} else {
			// Its fields as the implicit outcome (IMM-3196); a step whose answers do not fit is read-only and shows them so.
			const output = drafts(fieldsOf(s));
			outcomes = output.length > 0 ? [{ id: `saved-${s.id}-outcome`, label: null, fields: output }] : [];
		}
		const step: StepNode = { id: s.id, title: s.name, prompt: s.prompt ?? '', outcomes };
		return { id: `row-${i + 1}`, steps: [step] };
	});
	return { flow: { rows }, ids, editable: chain !== null, resumed };
}

/**
 * The flow with each named outcome that is now one of its step's answers marked saved (IMM-3197), so tidyOutcomes
 * keeps it named. Call it after a save, even one that failed part way. The same flow when nothing changes.
 */
export function markSaved(flow: Flow, ids: Ids): Flow {
	const now = (o: Outcome) => !o.saved && o.label !== null && ids.answers.has(o.id);
	if (!flowSteps(flow).some((s) => s.outcomes.some(now))) return flow;
	return {
		rows: flow.rows.map((r) => ({ ...r, steps: r.steps.map((s) => (s.outcomes.some(now) ? { ...s, outcomes: s.outcomes.map((o) => (now(o) ? { ...o, saved: true } : o)) } : s)) }))
	};
}

/**
 * Forgets the server ids of editor steps the flow no longer has (IMM-3189).
 * Call it on every edit: a new step can reuse a deleted step's editor id
 * before the save runs, and must be created afresh, not patched onto the
 * deleted step's server row (which the next save then removes).
 */
export function forgetGone(flow: Flow, ids: Ids): void {
	// A for-each is keyed by its row id (IMM-3191).
	const present = new Set([...flowSteps(flow).map((s) => s.id), ...flow.rows.flatMap((r) => (r.forEach ? [r.id] : []))]);
	for (const k of [...ids.steps.keys()]) if (!present.has(k)) ids.steps.delete(k);
}

type Body = Partial<Pick<StepFields, 'name' | 'kind' | 'prompt' | 'output_fields' | 'answers' | 'call_workflow_id' | 'input_map' | 'list_path' | 'concurrency'>>;

/**
 * A step's patch. With `answers` in the body, `answerKeys` names the outcome each answer is, in order, so its id is
 * recorded once the server returns it. `answerFor` gives a field (by its index in `output_fields`) the id of an answer
 * that is new in this plan, known only once an earlier patch has made it (IMM-3197). `journal` is written to the save
 * journal before the patch: the first of two writes, it leaves answers and shared fields until the second lands.
 */
type Patch = {
	op: 'patch';
	stepId: string;
	body: Body;
	fieldNames: [string, string][];
	answerKeys?: string[];
	answerFor?: [number, string][];
	journal?: Record<string, string>;
};

/** One write. Steps are named by editor id (a step created earlier in the same plan has no server id until then). */
export type Op =
	| { op: 'remove'; serverId: string }
	| {
			op: 'create';
			stepId: string;
			body: Body & { name: string };
			fieldNames: [string, string][];
	  }
	| Patch
	| { op: 'move'; stepId: string; position: number }
	| { op: 'link'; stepId: string; to: string }
	| { op: 'unlink'; linkId: string };

export type Plan = { ops: Op[] } | { problem: string };

export const GROUPS_NOT_SAVED = "Groups aren't saved yet";

const MAX_ANSWER = 50;
/** The server's cap on a step's answers (IMM-3197), so on its named outcomes. */
const MAX_ANSWERS = 20;

/** What a step's outcomes save as (IMM-3197): its answers (named outcomes, in order), its fields, and each tab's field name. */
interface Output {
	answers: AnswerInput[];
	/** The outcome each answer is, aligned with `answers`. */
	answerKeys: string[];
	fields: OutputField[];
	/** The label of the outcome each field is in, aligned with `fields` (null: the implicit outcome). */
	labels: (string | null)[];
	names: [string, string][];
	/** Fields of an answer with no id yet: index in `fields` to the outcome. */
	pending: [number, string][];
}

/**
 * The output declaration of a step, or a problem in the person's words. The implicit outcome's fields are shared (no
 * answer_id, IMM-3196); a named outcome is an answer, kept by its id when it has one on the server, and its fields
 * name that answer (IMM-3197). Saving pauses while an outcome is being named: left out, an implicit outcome just made
 * Done by Add outcome would be saved as an answer, then reverted if the naming is cancelled. Conditions are never
 * sent, so the server keeps those set in the classic editor.
 */
function outputOf(step: StepNode, saved: WorkflowStep | undefined, ids: Ids): Output | { problem: string } {
	const stored = new Set(answersOf(saved).map((a) => a.id));
	const answerId = (o: Outcome) => {
		const id = ids.answers.get(o.id);
		return id !== undefined && stored.has(id) ? id : undefined;
	};
	// The server counts before it checks any label (IMM-3197).
	if (step.outcomes.filter((o) => o.label !== null).length > MAX_ANSWERS) return { problem: `A step has at most ${MAX_ANSWERS} outcomes. Remove one to save.` };
	const outcomes: Outcome[] = [];
	for (const o of step.outcomes) {
		const label = o.label?.trim();
		// The server's checks on an answer, in its order (IMM-3197): blank, over 50 characters, a NUL character, Any.
		if (label === '') return { problem: 'Name every outcome to save.' };
		if (label !== undefined && Array.from(label).length > MAX_ANSWER) return { problem: `Outcome names are at most ${MAX_ANSWER} characters. Shorten “${label}” to save.` };
		if (label !== undefined && label.includes('\u0000')) return { problem: "An outcome name can't contain a NUL character. Rename it to save." };
		if (label !== undefined && label.toLowerCase() === ANY_ANSWER.toLowerCase()) return { problem: `An outcome can't be called ${ANY_ANSWER}. Rename it to save.` };
		outcomes.push(o);
	}
	const named = outcomes.filter((o) => o.label !== null);
	const drafts = outcomes.flatMap((o) => o.fields.map((d) => ({ d, o })));
	const savedFields = fieldsOf(saved);
	const rows: FieldRow[] = drafts.map(({ d, o }, key) => {
		const name = ids.fields.get(d.id);
		const kept = name === undefined ? undefined : savedFields.find((f) => f.name === name);
		const answer = o.label === null ? undefined : answerId(o);
		// A saved field keeps its description; its answer is the outcome it sits in now.
		return {
			key,
			name: name ?? '',
			saved: name !== undefined,
			label: d.label,
			type: TO_SERVER[d.type],
			description: kept?.description ?? '',
			fields: [],
			...(answer ? { answer_id: answer } : {})
		};
	});
	const problem = outputsProblem(rows);
	if (problem) return { problem };
	const names = previewNames(rows);
	const pending: [number, string][] = [];
	let at = 0;
	drafts.forEach(({ o }, i) => {
		if (!names[i]) return;
		if (o.label !== null && !answerId(o)) pending.push([at, o.id]);
		at++;
	});
	return {
		answers: named.map((o) => {
			const id = answerId(o);
			const label = o.label!.trim();
			return id ? { id, label } : { label };
		}),
		answerKeys: named.map((o) => o.id),
		fields: toFields(rows),
		labels: drafts.flatMap(({ o }, i) => (names[i] ? [o.label === null ? null : o.label.trim()] : [])),
		names: drafts.flatMap(({ d }, i): [string, string][] => (names[i] ? [[d.id, names[i]]] : [])),
		pending
	};
}

/** Whether the answers to send are the step's own, as they are, in order (IMM-3197). */
const sameAnswers = (want: AnswerInput[], have: WorkflowStep['answers']) =>
	want.length === (have ?? []).length && want.every((a, i) => a.id === have![i].id && a.label === have![i].label);

/** Whether two input mappings hold the same entries (IMM-3191). */
const sameMap = (a: Record<string, string>, b: Record<string, string>) => {
	const norm = (m: Record<string, string>) => JSON.stringify(Object.entries(m).sort(([x], [y]) => (x < y ? -1 : x > y ? 1 : 0)));
	return norm(a) === norm(b);
};

/** One thing the server holds as a step, in row order (IMM-3191): a step, or a for-each container keyed by its row id. */
type Unit = { id: string; title: string; step?: StepNode; row?: Row };

/**
 * What a for-each saves as (IMM-3191), or a problem in the person's words. `units` is the row order and `names` each
 * field id's name as this plan saves it (filled for the steps before it).
 */
function forEachOf(flow: Flow, row: Row, units: Unit[], names: Map<string, string>): { list_path: string } | { problem: string } {
	const source = forEachSource(flow, row);
	if (!source) return { problem: `“${row.forEach!.name}” has lost its list. Remove it to save.` };
	// IMM-3191: a named outcome's list is missing at run time whenever another outcome is chosen.
	const warning = forEachWarning(flow, row);
	if (warning) return { problem: `${warning} Remove “${row.forEach!.name}” to save.` };
	const at = units.findIndex((u) => u.id === row.id);
	if (units.findIndex((u) => u.id === source.step.id) > at) return { problem: `“${row.forEach!.name}” must come after “${source.step.title.trim()}”, whose list it runs over. Move it back to save.` };
	const title = source.step.title.trim();
	const slug = slugOf(title);
	if (slug === '') return { problem: `Give “${title}” a name with a letter or a digit: a for-each reads its list by that name.` };
	const same = units.find((u) => u.id !== source.step.id && slugOf(u.title.trim()) === slug);
	if (same) return { problem: `“${title}” and “${same.title.trim()}” read the same in a for-each's list. Rename one to save.` };
	const field = names.get(source.field.id);
	if (!field) return { problem: 'Name the list a for-each runs over to save.' };
	return { list_path: listPathOf(title, field) };
}

const sameFields = (a: OutputField[], b: OutputField[]) => {
	const norm = (fs: OutputField[]) => JSON.stringify(fs.map((f) => [f.name, f.label, f.type, f.description ?? '', f.answer_id ?? '']));
	return norm(a) === norm(b);
};

/**
 * The writes that make the server hold the flow: removes, field changes,
 * creates, moves, then links, in that order (a removed step frees its name
 * before another takes it, and a create appends, so moves come after). Or a
 * problem to show instead, when the flow cannot be saved as it is.
 */
export function planSave(flow: Flow, saved: Saved, ids: Ids): Plan {
	if (flow.rows.some((r) => r.steps.length > 1)) return { problem: GROUPS_NOT_SAVED };
	const order: Unit[] = flow.rows.flatMap((r): Unit[] => (r.forEach ? [{ id: r.id, title: r.forEach.name, row: r }] : r.steps.map((s) => ({ id: s.id, title: s.title, step: s }))));
	const seen = new Map<string, string>();
	for (const s of order) {
		const name = s.title.trim();
		if (name === '') return { problem: 'Give every step a name to save.' };
		const key = name.toLowerCase();
		if (seen.has(key)) return { problem: `Two steps are called “${name}”. Rename one to save.` };
		seen.set(key, name);
	}

	const byServerId = new Map(saved.steps.map((s) => [s.id, s]));
	const kept = new Set(order.map((s) => ids.steps.get(s.id)).filter((id): id is string => id !== undefined && byServerId.has(id)));
	const removes: Op[] = saved.steps.filter((s) => !kept.has(s.id)).map((s) => ({ op: 'remove', serverId: s.id }));
	const patches: Patch[] = [];
	const creates: Op[] = [];
	// Writes that wait for an earlier one (IMM-3197): a created step's answers, and fields naming a new answer.
	const after: Patch[] = [];
	// Each field's name as this plan saves it, for the list paths of the for-eaches after it (IMM-3191).
	const fieldNames = new Map<string, string>();

	for (const u of order) {
		const serverId = ids.steps.get(u.id);
		const before = serverId ? byServerId.get(serverId) : undefined;
		if (u.row) {
			// A for_each step (IMM-3191): its list, how many at once, and the workflow it calls with its mapping.
			const fe = u.row.forEach!;
			const want = forEachOf(flow, u.row, order, fieldNames);
			if ('problem' in want) return want;
			const name = fe.name.trim();
			if (!before) {
				const body: Body & { name: string } = { name, kind: 'for_each', list_path: want.list_path, concurrency: fe.concurrency };
				if (fe.workflowId) body.call_workflow_id = fe.workflowId;
				if (Object.keys(fe.inputMap).length > 0) body.input_map = fe.inputMap;
				creates.push({ op: 'create', stepId: u.id, body, fieldNames: [] });
				continue;
			}
			const body: Body = {};
			if (name !== before.name) body.name = name;
			if (want.list_path !== (before.list_path ?? '')) body.list_path = want.list_path;
			if (fe.concurrency !== (before.concurrency || 1)) body.concurrency = fe.concurrency;
			if (fe.workflowId !== (before.call_workflow_id ?? null)) body.call_workflow_id = fe.workflowId;
			if (!sameMap(fe.inputMap, before.input_map ?? {})) body.input_map = fe.inputMap;
			if (Object.keys(body).length > 0) patches.push({ op: 'patch', stepId: u.id, body, fieldNames: [] });
			continue;
		}
		const s = u.step!;
		const out = outputOf(s, before, ids);
		if ('problem' in out) return out;
		for (const [k, v] of out.names) fieldNames.set(k, v);
		const name = s.title.trim();
		if (!before) {
			const body: Body & { name: string } = {
				name,
				kind: 'prompt',
				prompt: s.prompt
			};
			// A step is created with no answer ids (IMM-3195): with named outcomes, its answers and then its fields follow.
			if (out.answers.length === 0) {
				if (out.fields.length > 0) body.output_fields = out.fields;
				creates.push({ op: 'create', stepId: s.id, body, fieldNames: out.names });
				continue;
			}
			creates.push({ op: 'create', stepId: s.id, body, fieldNames: [] });
			after.push({ op: 'patch', stepId: s.id, body: { answers: out.answers }, fieldNames: [], answerKeys: out.answerKeys });
			if (out.fields.length > 0) after.push({ op: 'patch', stepId: s.id, body: { output_fields: out.fields }, fieldNames: out.names, answerFor: out.pending });
			continue;
		}
		const body: Body = {};
		if (name !== before.name) body.name = name;
		if (s.prompt !== (before.prompt ?? '')) body.prompt = s.prompt;
		const answersChange = !sameAnswers(out.answers, before.answers);
		// The fields the answers write leaves: an answer removed takes its fields with it (IMM-3195).
		const keptIds = new Set(out.answers.flatMap((a) => (a.id ? [a.id] : [])));
		const left = answersChange ? fieldsOf(before).filter((f) => !f.answer_id || keptIds.has(f.answer_id)) : fieldsOf(before);
		const fieldsChange = out.pending.length > 0 || !sameFields(out.fields, left);
		if (answersChange) {
			body.answers = out.answers;
		}
		// Fields naming a new answer wait for its id: a second patch after this one (IMM-3197).
		const split = fieldsChange && out.pending.length > 0;
		if (fieldsChange && !split) body.output_fields = out.fields;
		// Until the second write lands the server holds answers and the step's shared fields: journal what it will do to them.
		const shared = new Set(left.filter((f) => !f.answer_id).map((f) => f.name));
		const entry = split ? Object.fromEntries(out.fields.flatMap((f, i): [string, string][] => (shared.has(f.name) && out.labels[i] !== null ? [[f.name, out.labels[i]!]] : []))) : {};
		if (Object.keys(body).length > 0)
			patches.push({
				op: 'patch',
				stepId: s.id,
				body,
				fieldNames: split ? [] : out.names,
				...(answersChange ? { answerKeys: out.answerKeys } : {}),
				...(Object.keys(entry).length > 0 ? { journal: entry } : {})
			});
		if (split) after.push({ op: 'patch', stepId: s.id, body: { output_fields: out.fields }, fieldNames: out.names, answerFor: out.pending });
	}

	// The server's order once the removes and creates are done (a create appends), moved step by step into the flow's.
	const toEditor = new Map(order.flatMap((s) => (ids.steps.has(s.id) ? [[ids.steps.get(s.id)!, s.id] as const] : [])));
	const current = saved.steps.filter((s) => kept.has(s.id)).map((s) => toEditor.get(s.id)!);
	current.push(...creates.map((c) => (c as Extract<Op, { op: 'create' }>).stepId));
	const moves: Op[] = [];
	order.forEach((s, i) => {
		if (current[i] === s.id) return;
		current.splice(current.indexOf(s.id), 1);
		current.splice(i, 0, s.id);
		moves.push({ op: 'move', stepId: s.id, position: i });
	});

	// Each step's Any goes to the next row's step; the last one's is left unlinked (an End link there stays: it means the same).
	const anyLinks = saved.links.filter((l) => l.answer_id === null && kept.has(l.from_step_id) && (l.to_step_id === null || kept.has(l.to_step_id)));
	const links: Op[] = [];
	order.forEach((s, i) => {
		const serverId = ids.steps.get(s.id);
		const from = serverId && kept.has(serverId) ? anyLinks.filter((l) => l.from_step_id === serverId) : [];
		const next = order[i + 1];
		if (next) {
			const to = ids.steps.get(next.id);
			if (!(from.length === 1 && to !== undefined && from[0].to_step_id === to)) links.push({ op: 'link', stepId: s.id, to: next.id });
		} else {
			for (const l of from) if (l.to_step_id !== null) links.push({ op: 'unlink', linkId: l.id });
		}
	});

	return { ops: [...removes, ...renameOrder(patches, saved, kept, ids, seen), ...creates, ...after, ...moves, ...links] };
}

const MAX_STEP_NAME = 100;
const runes = (s: string) => Array.from(s).length;

/**
 * The patches in an order the server takes (IMM-3189). Step names are unique
 * ignoring case, so a rename to a name another kept step still holds must wait
 * until that step gives it up. Patches go in flow order, each as soon as the
 * name it takes is free; what is left is a cycle (a swap, say), broken by first
 * giving one step a temporary name no step holds, which frees its old name.
 * Removed steps are gone by then, so their names are free.
 */
function renameOrder(patches: Patch[], saved: Saved, kept: Set<string>, ids: Ids, wanted: Map<string, string>): Op[] {
	// Lower-cased name to the server step holding it, as the patches so far leave it.
	const held = new Map(saved.steps.filter((s) => kept.has(s.id)).map((s) => [s.name.toLowerCase(), s.id]));
	const free = (name: string, serverId: string) => (held.get(name.toLowerCase()) ?? serverId) === serverId;
	const rename = (serverId: string, from: string, to: string) => {
		if (held.get(from.toLowerCase()) === serverId) held.delete(from.toLowerCase());
		held.set(to.toLowerCase(), serverId);
	};
	const current = new Map(saved.steps.map((s) => [s.id, s.name]));
	const out: Op[] = [];
	let pending = patches;
	while (pending.length > 0) {
		const left: typeof pending = [];
		for (const p of pending) {
			const serverId = ids.steps.get(p.stepId)!;
			if (p.body.name !== undefined && !free(p.body.name, serverId)) {
				left.push(p);
				continue;
			}
			if (p.body.name !== undefined) {
				rename(serverId, current.get(serverId)!, p.body.name);
				current.set(serverId, p.body.name);
			}
			out.push(p);
		}
		if (left.length === pending.length) {
			// A cycle: park the first step on a temporary name, cut to the server's limit and unique ignoring case.
			const p = left[0];
			const serverId = ids.steps.get(p.stepId)!;
			const taken = (n: string) => held.has(n.toLowerCase()) || wanted.has(n.toLowerCase());
			let temp = '';
			for (let n = 1; temp === '' || taken(temp); n++) {
				const suffix = n === 1 ? ' (saving)' : ` (saving ${n})`;
				temp = Array.from(p.body.name!).slice(0, MAX_STEP_NAME - runes(suffix)).join('').trimEnd() + suffix;
			}
			out.push({ op: 'patch', stepId: p.stepId, body: { name: temp }, fieldNames: [] });
			rename(serverId, current.get(serverId)!, temp);
			current.set(serverId, temp);
		}
		pending = left;
	}
	return out;
}

/** A patch's body with the ids of answers made earlier in the plan filled in (IMM-3197). */
function withAnswerIds(o: Patch, ids: Ids): Body {
	if (!o.answerFor || o.answerFor.length === 0) return o.body;
	const fields = [...o.body.output_fields!];
	for (const [i, key] of o.answerFor) {
		const id = ids.answers.get(key);
		if (!id) throw new SaveFailed('Something went wrong. Please try again.');
		fields[i] = { ...fields[i], answer_id: id };
	}
	return { ...o.body, output_fields: fields };
}

/** A write that failed, with what to tell the person. */
export class SaveFailed extends Error {}

const gone = (e: unknown) => e instanceof ApiError && e.status === 404;

/**
 * Runs a plan's writes in order, updating `saved` and `ids` after each, and
 * stops at the first failure with a SaveFailed in the person's words. A remove
 * of something already gone counts as done. With a journal, a patch's entry is
 * written before it, and a step's entry goes once its fields are written (IMM-3197).
 */
export async function applyPlan(
	ops: Op[],
	saved: Saved,
	ids: Ids,
	stepsApi: WorkflowStepsRegistry,
	linksApi: WorkflowLinksRegistry,
	journal?: SaveJournal
): Promise<void> {
	const serverId = (stepId: string) => {
		const id = ids.steps.get(stepId);
		if (!id) throw new SaveFailed('Something went wrong. Please try again.');
		return id;
	};
	const replace = (step: WorkflowStep) => (saved.steps = saved.steps.map((s) => (s.id === step.id ? step : s)));
	for (const o of ops) {
		try {
			switch (o.op) {
				case 'remove':
					try {
						await stepsApi.remove(o.serverId);
					} catch (e) {
						if (!gone(e)) throw e;
					}
					saved.steps = saved.steps.filter((s) => s.id !== o.serverId);
					journal?.clear(o.serverId);
					saved.links = saved.links.filter((l) => l.from_step_id !== o.serverId && l.to_step_id !== o.serverId);
					for (const [k, v] of ids.steps) if (v === o.serverId) ids.steps.delete(k);
					break;
				case 'create': {
					const step = await stepsApi.create(o.body);
					saved.steps = [...saved.steps, step];
					ids.steps.set(o.stepId, step.id);
					for (const [k, v] of o.fieldNames) ids.fields.set(k, v);
					break;
				}
				case 'patch': {
					if (o.journal) journal?.write(serverId(o.stepId), o.journal);
					const step = await stepsApi.patch(serverId(o.stepId), withAnswerIds(o, ids));
					replace(step);
					if (o.body.output_fields) journal?.clear(step.id);
					for (const [k, v] of o.fieldNames) ids.fields.set(k, v);
					// Each outcome's answer id, found by its label (unique ignoring case), new ones included (IMM-3197).
					o.answerKeys?.forEach((key, i) => {
						const label = o.body.answers![i].label.toLowerCase();
						const answer = answersOf(step).find((a) => a.label.toLowerCase() === label);
						if (answer) ids.answers.set(key, answer.id);
					});
					break;
				}
				case 'move': {
					const step = await stepsApi.patch(serverId(o.stepId), {
						position: o.position
					});
					const rest = saved.steps.filter((s) => s.id !== step.id);
					saved.steps = [...rest.slice(0, o.position), step, ...rest.slice(o.position)];
					break;
				}
				case 'link': {
					const from = serverId(o.stepId);
					const link = await linksApi.set(from, null, serverId(o.to));
					saved.links = [...saved.links.filter((l) => !(l.from_step_id === from && l.answer_id === null)), link];
					break;
				}
				case 'unlink':
					try {
						await linksApi.remove(o.linkId);
					} catch (e) {
						if (!gone(e)) throw e;
					}
					saved.links = saved.links.filter((l) => l.id !== o.linkId);
					break;
			}
		} catch (e) {
			if (e instanceof SaveFailed) throw e;
			throw new SaveFailed(o.op === 'link' || o.op === 'unlink' ? workflowLinkErrorText(e) : workflowStepErrorText(e));
		}
	}
}
