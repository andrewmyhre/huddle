import { ApiError } from '$lib/api';
import { outputsProblem, previewNames, splitType, toFields, type FieldRow, type OutputField } from '$lib/api/outputFields';
import { workflowGroupErrorText, type WorkflowGroup, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
import { workflowLinkErrorText, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';
import { ANY_ANSWER, workflowStepErrorText, type AnswerInput, type StepFields, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { allRows, bodyOf, callKey, forEachSource, rowEntry, thenTarget, isWorkflowStep, forEachWarning, GATE_COMMENT, isGate, MAX_SHOW_OUTPUTS, modeOf, NO_SETTINGS, settingsOf, showOutputProblem, repeatLast, steps as flowSteps, UNTITLED, untilChoices, untilOf, type Flow, type ForEach, type GroupMode, type Outcome, type OutputType, type Row, type SubFieldType, type StepNode, type StepSettings, type Then, type WaitFor, waitForOf } from './flow';
import { templateProblem } from './prompts';
import { conditionProblem, declarationProblem } from './fieldRules';
import { inputMapProblem } from './inputMap';
import { hasSettings, settingsProblem, trimSettings } from './settings';
import { RESERVED_VARIABLES } from './variables';
import type { WorkflowDeclaredInputIn } from '$lib/api/workflows';

/**
 * Loading and saving the new editor's flow (IMM-3189). The server keeps steps
 * in order and links between their outputs; the editor keeps rows. A plain row
 * is a prompt step whose Any output links to the next row. A step's named
 * outcomes are its declared answers, each with its own fields (IMM-3197); the
 * answers have no links of their own (but a Repeat's until, IMM-3194, below),
 * so every outcome follows Any. The last
 * row's Any is left unlinked, which the server treats as the end of the run (an
 * explicit End link found there on load is kept: it means the same).
 *
 * A group row (IMM-3190) is a server step group (`workflow_step_groups`) whose
 * members carry its `group_id`, so a load can tell it from plain rows:
 * - sequential: members chained left to right by Any; the row before links to
 *   the first, the last links to the row after;
 * - parallel: the row before splits its Any to every member, each member's Any
 *   goes to a hidden `join` step the editor owns (after the members, in no
 *   group), and the join's Any goes to the row after. A run starts at the step
 *   at position 0, so a parallel group as the first row gets a second hidden
 *   join at position 0 as its start: a join outside any split passes through at
 *   once (ADR 0005 4.3 rule 4) and its Any splits to the members.
 * Hidden steps are keyed in `Ids.steps` as `join:<row id>` and `start:<row id>`
 * and named `Join: <group label>` and `Start: <group label>` (with a number when
 * a step already has that name). A parallel group's "Continue when" rule
 * (IMM-3193: all succeed, all finish or first to finish) is the `join_rule` of
 * its join, never of its start: a start splits outside any split, so it passes
 * through and a rule there means nothing. A start with a rule other than
 * all_succeed is not one the editor builds, so it loads read-only rather than
 * hide a rule a save would leave behind.
 *
 * A for-each container is a `for_each` step in the row order (IMM-3191), with the Any links of any row. It calls a
 * workflow (`call_workflow_id`, `input_map`) over `list_path`, `steps.<source step name as a slug>.output.<field>`,
 * which names a list field of an earlier step; a rename of that step changes the path, and the next save writes it.
 *
 * A Repeat container (IMM-3194) is no server group: its steps are chained by Any like a sequential group's, and the
 * last step's Any links back to the first, so every outcome but one goes round again. The outcome it repeats until is
 * one of the last step's answers, with a link of its own (ADR 0005 4.2: an answer with links follows only those) to
 * the next row, or an explicit End when it is the last row (unlinked, it would follow Any round the loop). A load
 * knows it by that shape. The engine runs a step at most 3 times a run (ADR 0005 5.6).
 *
 * The pure parts: `fromServer` (server state to a flow, or a read-only flow
 * when it is not one the editor builds) and `planSave` (a flow and the last
 * saved state to a list of operations). `applyPlan` runs the operations,
 * keeping the saved state and the id maps up to date after each one, so a
 * failure part way leaves them true to the server and a retry plans only what
 * is left.
 */

/** What the server holds, as last read or written: steps in order, and every link. */
export interface Saved {
	steps: WorkflowStep[];
	links: WorkflowStepLink[];
	/** The workflow's step groups (IMM-3190); absent is none. */
	groups?: WorkflowGroup[];
}

/**
 * Editor step id to server step id, output tab id to its saved field name (kept once saved: later steps read it), and
 * named outcome id to its server answer id (IMM-3197: kept across renames, so links and conditions stay with it).
 * A parallel group's hidden join steps are in `steps` under `join:<row id>` and `start:<row id>` (IMM-3190).
 */
export interface Ids {
	steps: Map<string, string>;
	fields: Map<string, string>;
	answers: Map<string, string>;
	/** Group row id to its server step group id (IMM-3190). */
	groups: Map<string, string>;
	/**
	 * IMM-3252: editor step id to the server step its type switch replaces, from the replacement's create until the old
	 * step's remove lands, so a retry after a failure in between still removes the old step after the links moved.
	 */
	retired?: Map<string, string>;
	/** IMM-3247: the plain rows loaded from a group of one, whose group a save keeps (absent: none). */
	solo?: Set<string>;
}

// IMM-3274: a server field is a base type and a list flag; the legacy text_list and object_list read as text and object lists.
const KNOWN_TYPES = new Set(['text', 'number', 'yes_no', 'object', 'text_list', 'object_list']);
const draftType = (f: { type: string; list?: boolean }) => splitType(f.type, f.list) as { type: OutputType; list: boolean };
/** IMM-3245: a server field a for-each may run over (the server's not_a_list check). */
const isServerList = (f: { type: string; list?: boolean }) => splitType(f.type, f.list).list;

const kindOf = (s: WorkflowStep) => s.kind ?? 'prompt';
/** IMM-3252: the server kind a step card saves as. */
const serverKindOf = (s: StepNode) => (isGate(s) ? 'approval' : isWorkflowStep(s) ? 'sub_workflow' : 'prompt');
const fieldsOf = (s: WorkflowStep | undefined): OutputField[] => s?.output_fields ?? [];
const savedFieldId = (stepId: string, name: string) => `saved-${stepId}-${name}`;
const answersOf = (s: WorkflowStep | undefined) => s?.answers ?? [];
/** IMM-3230: a step the editor draws as a card: a prompt step or an approval gate (IMM-3225: or a Workflow step, sub_workflow). */
const isCardKind = (s: WorkflowStep) => kindOf(s) === 'prompt' || kindOf(s) === 'approval' || kindOf(s) === 'sub_workflow';
/** IMM-3225: the for-each whose body holds a step, or null at the top level. */
const parentOf = (s: WorkflowStep) => s.parent_step_id ?? null;

// IMM-3225: callKey lives in flow.ts (IMM-3228: openBody names the call step with it too).
export { callKey };

/** IMM-3225: why a workflow whose top level the editor can't draw is read-only, as the page has always said. */
export const TOP_REASON = "This workflow has parts the new editor can't show yet.";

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
/** IMM-3234: a variable's bare name, as a list path may hold it (the input name rule). */
const VARIABLE_NAME = /^[a-z][a-z0-9_]{0,39}$/;

/**
 * The step and list field a for_each step's list path names (IMM-3191): a prompt step among `before`, the only step of
 * `all` with that slug, and one of its list fields. Null for any other shape, which the new editor does not draw.
 * A named outcome's field (answer_id) loads too, so the container can say why it cannot run and saving pauses.
 */
function listSource(s: WorkflowStep, before: WorkflowStep[], all: WorkflowStep[]): { step: WorkflowStep; field: OutputField; byVariable?: boolean } | null {
	// IMM-3234: a bare variable name (IMM-3233): the one prompt step promoting a list of text by that name, among `before`.
	const bare = (s.list_path ?? '').trim();
	if (VARIABLE_NAME.test(bare) && !RESERVED_VARIABLES.includes(bare)) {
		const owners = all.filter((x) => fieldsOf(x).some((f) => f.variable && f.name === bare));
		if (owners.length !== 1 || !before.includes(owners[0]) || kindOf(owners[0]) !== 'prompt') return null;
		const field = fieldsOf(owners[0]).find((f) => f.name === bare && isServerList(f));
		return field ? { step: owners[0], field, byVariable: true } : null;
	}
	const m = LIST_PATH.exec(s.list_path ?? '');
	if (!m) return null;
	const named = all.filter((x) => slugOf(x.name) === m[1]);
	if (named.length !== 1 || !before.includes(named[0]) || kindOf(named[0]) !== 'prompt') return null;
	const field = fieldsOf(named[0]).find((f) => f.name === m[2] && isServerList(f));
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
 * IMM-3199: an input rename is two writes too: the workflow's inputs, then the step prompts rewritten from {{from}} to
 * {{to}}. Before the first the editor records the renames waiting, in order, and clears them once the prompts are
 * written. A load that finds `from` no longer declared and `to` declared rewrites the prompts still saying {{from}}.
 */
export type Rename = { from: string; to: string };

export interface RenameJournal {
	read(): Rename[];
	/** The renames still to finish; none removes the entry. */
	write(renames: Rename[]): void;
}

const isRenames = (v: unknown): v is Rename[] =>
	Array.isArray(v) && v.every((r) => typeof r === 'object' && r !== null && typeof r.from === 'string' && typeof r.to === 'string');

/** The rename journal of one workflow in this browser's storage (IMM-3199), as forgiving as the save journal. */
export function storedRenames(workflowId: string, storage?: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>): RenameJournal {
	const area = () => {
		try {
			return storage ?? globalThis.localStorage ?? null;
		} catch {
			return null;
		}
	};
	const key = `huddle.workflowEditor.renameJournal.${workflowId}`;
	return {
		read() {
			try {
				const v: unknown = JSON.parse(area()?.getItem(key) ?? '[]');
				return isRenames(v) ? v.map((r) => ({ from: r.from, to: r.to })) : [];
			} catch {
				return [];
			}
		},
		write(renames) {
			try {
				if (renames.length === 0) area()?.removeItem(key);
				else area()?.setItem(key, JSON.stringify(renames));
			} catch {
				// Full or blocked: a reload part way leaves the prompts as the server has them.
			}
		}
	};
}

/**
 * IMM-3234: a save that writes the inputs in two parts around the step writes (an input taking a name a saved step
 * still promotes waits for the steps) records the whole list the second part sends before the first, and clears it
 * once the server holds that list. A load that finds it puts it back (resumeInputs), so the second part is finished.
 */
export interface InputsJournal {
	read(): WorkflowDeclaredInputIn[] | null;
	/** The inputs list still to send; null removes the entry. */
	write(list: WorkflowDeclaredInputIn[] | null): void;
}

const isInputs = (v: unknown): v is WorkflowDeclaredInputIn[] =>
	Array.isArray(v) &&
	v.every((i) => typeof i === 'object' && i !== null && typeof i.name === 'string' && typeof i.label === 'string' && (i.required === undefined || typeof i.required === 'boolean') && (i.description === undefined || typeof i.description === 'string'));

/** The deferred inputs journal of one workflow in this browser's storage (IMM-3234), as forgiving as the others. */
export function storedInputs(workflowId: string, storage?: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>): InputsJournal {
	const area = () => {
		try {
			return storage ?? globalThis.localStorage ?? null;
		} catch {
			return null;
		}
	};
	const key = `huddle.workflowEditor.inputsJournal.${workflowId}`;
	return {
		read() {
			try {
				const v: unknown = JSON.parse(area()?.getItem(key) ?? 'null');
				return isInputs(v) ? v.map((i) => ({ name: i.name, label: i.label, required: i.required, description: i.description })) : null;
			} catch {
				return null;
			}
		},
		write(list) {
			try {
				if (list === null) area()?.removeItem(key);
				else area()?.setItem(key, JSON.stringify(list));
			} catch {
				// Full or blocked: a reload part way leaves the inputs as the server has them.
			}
		}
	};
}

/**
 * IMM-3261: a type switch replaces the server step, in writes a reload can interrupt: the old step is retired (renamed
 * `Replaced: <name>`, its variables unpromoted), the replacement made, the links moved, the old step removed. Before the
 * first write the editor records, per switch, the old step's server id and name and the replacement's own writes (its
 * create and the patches after it, with the names, answers and promoted variables it is to have). The entry goes once
 * the old step is removed. A load that finds one half done (resumeSwitches) finishes it.
 */
export interface SwitchEntry {
	/** The server id of the step being replaced. */
	from: string;
	/** Its name before the retire: the replacement takes it (unless the switch renamed it, then the create's name). */
	name: string;
	/** The names of the fields it promoted as variables before the retire unpromoted them, to be promoted again on the replacement. */
	variables: string[];
	/** The replacement's create, then any patches after it; their step is the editor id the create names. */
	ops: Op[];
	/** The exact name the retire gave the old step (`Replaced: <name>` as written); absent when the retire kept its name. */
	retired?: string;
	/** The server id of the replacement, recorded the moment its create lands; absent means the create never landed. */
	created?: string;
}

export interface SwitchJournal {
	/** The workflow it journals: the name of the switch lock (applyPlan takes it when a plan has switches). */
	workflowId?: string;
	read(): SwitchEntry[];
	/** The switches still to finish; none removes the entry. */
	write(entries: SwitchEntry[]): void;
	/** Where there are no Web Locks: a claim on resuming, an owner id with a timestamp; false when another owner holds it unexpired. */
	claim?(owner: string, now: number, ttlMs: number): boolean;
	release?(owner: string): void;
}

const isSwitches = (v: unknown): v is SwitchEntry[] =>
	Array.isArray(v) &&
	v.every(
		(e) =>
			typeof e === 'object' &&
			e !== null &&
			typeof e.from === 'string' &&
			typeof e.name === 'string' &&
			Array.isArray(e.variables) &&
			e.variables.every((n: unknown) => typeof n === 'string') &&
			Array.isArray(e.ops) &&
			e.ops.length > 0 &&
			e.ops[0]?.op === 'create' &&
			e.ops.every((o: unknown) => typeof o === 'object' && o !== null && ((o as Op).op === 'create' || (o as Op).op === 'patch')) &&
			(e.retired === undefined || typeof e.retired === 'string') &&
			(e.created === undefined || typeof e.created === 'string')
	);

/** The switch journal of one workflow in this browser's storage (IMM-3261), as forgiving as the others. */
export function storedSwitches(workflowId: string, storage?: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>): SwitchJournal {
	const area = () => {
		try {
			return storage ?? globalThis.localStorage ?? null;
		} catch {
			return null;
		}
	};
	const key = `huddle.workflowEditor.switchJournal.${workflowId}`;
	const claimKey = `huddle.workflowEditor.switchClaim.${workflowId}`;
	const holder = (): { owner: string; at: number } | null => {
		try {
			const v: unknown = JSON.parse(area()?.getItem(claimKey) ?? 'null');
			return typeof v === 'object' && v !== null && typeof (v as { owner: unknown }).owner === 'string' && typeof (v as { at: unknown }).at === 'number' ? (v as { owner: string; at: number }) : null;
		} catch {
			return null;
		}
	};
	return {
		workflowId,
		claim(owner, now, ttlMs) {
			try {
				const h = holder();
				if (h && h.owner !== owner && now - h.at < ttlMs) return false;
				area()?.setItem(claimKey, JSON.stringify({ owner, at: now }));
				return holder()?.owner === owner;
			} catch {
				return false;
			}
		},
		release(owner) {
			try {
				if (holder()?.owner === owner) area()?.removeItem(claimKey);
			} catch {
				// Blocked: the claim expires.
			}
		},
		read() {
			try {
				const v: unknown = JSON.parse(area()?.getItem(key) ?? '[]');
				return isSwitches(v) ? v : [];
			} catch {
				return [];
			}
		},
		write(entries) {
			try {
				if (entries.length === 0) area()?.removeItem(key);
				else area()?.setItem(key, JSON.stringify(entries));
			} catch {
				// Full or blocked: a reload part way leaves the retired step as the server has it.
			}
		}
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

/** A parallel group's hidden join, and the hidden start of one that is the first row, by row id (IMM-3190). */
export const joinKey = (rowId: string) => `join:${rowId}`;
export const startKey = (rowId: string) => `start:${rowId}`;
const isHiddenKey = (id: string) => id.startsWith('join:') || id.startsWith('start:');

/** One row as loaded (IMM-3190): its steps in order, and for a group its server group, mode and hidden steps. */
export interface LoadedRow {
	steps: WorkflowStep[];
	group?: string;
	mode?: GroupMode;
	join?: WorkflowStep;
	start?: WorkflowStep;
	/** A for-each row's list (IMM-3191, IMM-3190): the earlier step and the list field its list path names. */
	source?: { step: WorkflowStep; field: OutputField; byVariable?: boolean };
	/** A Repeat's until (IMM-3194): the last step's answer whose own link leaves the loop. */
	until?: string;
	/**
	 * IMM-3247: a plain row whose step is the only member of a server group (a group of one): loaded as a plain step, the
	 * group kept by a save until the row's grouping is edited.
	 */
	solo?: string;
	/**
	 * IMM-3237: a plain row's Any when it does not go to the next row: End (unlinked or an End link, with rows after it)
	 * or back to an earlier row's entry (a server step id).
	 */
	exit?: LoadedRoute;
	/** IMM-3237: by step then answer (server ids), where each answer leads, for a step in a plain row or a sequential group. */
	routes?: Record<string, Record<string, LoadedRoute>>;
}

/** IMM-3237: a target as loaded, by server step id (see flow.ts Then). */
export type LoadedRoute = 'next' | 'end' | { step: string } | { loop: string };

/**
 * The rows the new editor draws, or null when the graph is not one it builds. Every visible step is a prompt step
 * whose answers and fields fit the editor's outcomes and outputs it can show (a step half way to named outcomes fits
 * when the journal has a matching entry for it, IMM-3197); no answer has links of its own. From the first step by
 * position, Any links walk through every step once (IMM-3190):
 * - a step in no group is a plain row, followed by its Any targets;
 * - one step in a group of 2 or more is a sequential group: the members chained by Any, in that order;
 * - several targets at once are a parallel group: exactly the members of one group, each linked only to the same join
 *   step (in no group), followed by the join's targets. A join at position 0 splitting to such a group is its start.
 * A for_each step in no group is a for-each row (IMM-3191) when its list path names a list field of a visible step in
 * an earlier row, a group member included: a closed split's steps stay visible to the steps after its join.
 * A step in no group whose Any chain (steps in no group, each linked only to the next) comes back to it is a Repeat
 * (IMM-3194) when the chain's last step has exactly one answer with links of its own: to End, or to the next row's
 * entries. No other answer has links of its own.
 * A group of one, a group around steps that are not one row, a join no group owns, a split or join anywhere else, any
 * other loop or a step left out is read-only.
 * IMM-3225: `steps` and `links` are one scope's (the top level, or one for-each's body: the links from its steps), and
 * the scope starts at its lowest-positioned step. A link to a step of another scope is read-only. `outer` are the steps
 * an outer scope shows before the for-each holding this body, whose lists a for-each here may run over too.
 *
 * IMM-3237 (per-answer targets, see flow.ts Then): the Any walk above still decides the rows. Then:
 * - a plain row whose Any goes back to an earlier row's entry (or its own step) is a loop of that step's own output
 *   (`exit`), and the walk goes on as if its Any ended;
 * - when the walk ends with steps left, it goes on at the lowest-positioned step left, and the row before must be a
 *   plain row, whose Any then ends the run (`exit` end) instead of going to the next row;
 * - an answer of a step in a plain row or a sequential group may have links of its own (`routes`): one End link, one
 *   link to a row entry of the scope (a plain row's step, a sequential group's or a Repeat's first step, a for-each),
 *   or links to exactly the step's natural successors (next, even a split to a parallel group). Any other split of an
 *   answer is read-only, with a reason in `notes`, as is an answer link from a parallel group's step or a Repeat's
 *   (but its until). An answer with no links of its own follows its step's `exit`.
 * Repeat comes first: a chain whose last step's Any goes back to its first, with exactly one answer leaving, is a Repeat.
 *
 * IMM-3247: every read-only shape pushes a reason naming it to `notes`. Two shapes once read-only now load:
 * - a group of one whose step is entered like a plain row's is a plain row (`solo`), its group kept by a save;
 * - the rows are always put in position order (as they must be for a save to move nothing), and each plain row's Any
 *   that no longer goes to the next row becomes its own target (End, forward or back); one that does, but whose next
 *   row is not the one the walk found after it (a merge after a gap), keeps that target too, so a move keeps the link.
 *   Any other row must still lead to the row after it.
 */
export function rowsOf(
	steps: WorkflowStep[],
	links: WorkflowStepLink[],
	journal?: Journal,
	outer: WorkflowStep[] = [],
	all: WorkflowStep[] = steps,
	notes?: string[]
): LoadedRow[] | null {
	const ordered = [...steps].sort((a, b) => a.position - b.position);
	// IMM-3230: an approval gate's fields never name an answer (the server refuses it), so its outputs always fit.
	// IMM-3225: a Workflow step (sub_workflow) has answers to branch on but no fields of its own (the server refuses them).
	const fits = (s: WorkflowStep) =>
		kindOf(s) === 'approval' ? fieldsOf(s).every((f) => !f.answer_id) : kindOf(s) === 'sub_workflow' ? fieldsOf(s).length === 0 : kindOf(s) === 'prompt' && (outcomesFit(s) || resumable(s, journal) !== null);
	const shown = (s: WorkflowStep) => fits(s) && fieldsOf(s).every((f) => KNOWN_TYPES.has(f.type));
	const hidden = (s: WorkflowStep) => kindOf(s) === 'join' && !s.group_id;
	// IMM-3190: a for_each step (IMM-3191) is a row of its own, in no group, with no answers or fields.
	const forEach = (s: WorkflowStep) => kindOf(s) === 'for_each' && !s.group_id && answersOf(s).length === 0 && fieldsOf(s).length === 0;
	// IMM-3247: each read-only shape says why, in `notes`.
	const fail = (note: string): null => {
		notes?.push(note);
		return null;
	};
	const cant = "which the new editor can't show yet.";
	const unshown = ordered.find((s) => !(shown(s) || hidden(s) || forEach(s)));
	if (unshown) {
		const s = unshown;
		const k = kindOf(s);
		if (k === 'join') return fail(`“${s.name}” is a join inside a group, ${cant}`);
		if (k === 'for_each') return fail(`“${s.name}” is a for-each in a group or with outputs of its own, ${cant}`);
		if (!isCardKind(s)) return fail(`“${s.name}” is a kind of step the new editor can't show yet.`);
		if (fits(s)) return fail(`“${s.name}” has an output of a type the new editor can't show yet.`);
		return fail(`“${s.name}” has outputs that don't belong to its answers the way the new editor's outcomes need, ${cant}`);
	}
	const byId = new Map(ordered.map((s) => [s.id, s]));
	const next = new Map<string, WorkflowStep[]>();
	const ends = new Set<string>();
	// IMM-3194: answer links, by step then answer (null: End). Only a Repeat's until may have them.
	const own = new Map<string, Map<string, (WorkflowStep | null)[]>>();
	const otherScope = (id: string) => fail(`“${byId.get(id)!.name}” links to a step in another part of the workflow (into or out of a for-each body), ${cant}`);
	for (const l of links) {
		// IMM-3247: fromServer gives each scope only the links from its own steps, so this is for other callers.
		if (!byId.has(l.from_step_id)) return fail(`A link starts at a step outside this part of the workflow, ${cant}`);
		if (l.answer_id) {
			const to = l.to_step_id === null ? null : byId.get(l.to_step_id);
			if (to === undefined) return otherScope(l.from_step_id);
			const m = own.get(l.from_step_id) ?? new Map<string, (WorkflowStep | null)[]>();
			m.set(l.answer_id, [...(m.get(l.answer_id) ?? []), to]);
			own.set(l.from_step_id, m);
			continue;
		}
		if (l.to_step_id === null) {
			ends.add(l.from_step_id);
			continue;
		}
		const to = byId.get(l.to_step_id);
		if (!to) return otherScope(l.from_step_id);
		next.set(l.from_step_id, [...(next.get(l.from_step_id) ?? []), to]);
	}
	// An End link means the same as none, and never shares an output with a step link.
	for (const id of ends) if (next.has(id)) return fail(`“${byId.get(id)!.name}” both ends the run and goes on to a step, ${cant}`);
	const targets = (s: WorkflowStep) => [...(next.get(s.id) ?? [])].sort((a, b) => a.position - b.position);
	const members = (g: string) => ordered.filter((s) => s.group_id === g);
	const seen = new Set<string>();
	// IMM-3194: steps whose answer links a Repeat accounts for.
	const until = new Set<string>();
	/**
	 * The Repeat starting at a step (IMM-3194), or null: its chain, its until answer and where that leads (none: End).
	 */
	const repeatAt = (head: WorkflowStep): { chain: WorkflowStep[]; answer: string; next: WorkflowStep[] } | null => {
		const chain = [head];
		for (let at = head; ; ) {
			const t = targets(at);
			if (t.length !== 1 || ends.has(at.id)) return null;
			if (t[0] === head) break;
			at = t[0];
			if (at.group_id || !isCardKind(at) || seen.has(at.id) || chain.includes(at)) return null;
			chain.push(at);
		}
		const last = chain[chain.length - 1];
		const outs = [...(own.get(last.id) ?? [])];
		if (outs.length !== 1) return null;
		const [answer, to] = outs[0];
		if (!answersOf(last).some((a) => a.id === answer)) return null;
		if (to.includes(null)) return to.length === 1 ? { chain, answer, next: [] } : null;
		return { chain, answer, next: (to as WorkflowStep[]).sort((a, b) => a.position - b.position) };
	};
	const visit = (s: WorkflowStep) => {
		if (seen.has(s.id)) return false;
		seen.add(s.id);
		return true;
	};
	// IMM-3237: the one server step a loaded row is entered by (flow.ts rowEntry), and whether it is a plain row.
	const entryOf = (r: LoadedRow) => (r.mode === 'parallel' ? null : r.steps[0]);
	const plain = (r: LoadedRow) => !r.source && !r.group && !r.until && r.steps.length === 1 && isCardKind(r.steps[0]);

	const rows: LoadedRow[] = [];
	const first = ordered[0];
	if (!first) return rows;
	// IMM-3247: where the walk went after each row (none: the run ends there), so the rows can be put in position order.
	const after = new Map<LoadedRow, WorkflowStep[]>();
	const again = (s: WorkflowStep) => fail(`“${s.name}” is reached a second time by a loop or a merge, ${cant}`);
	const together = (es: WorkflowStep[]) => fail(`${es.map((e) => `“${e.name}”`).join(', ')} start at once without being exactly one parallel group, ${cant}`);
	let start: WorkflowStep | undefined;
	let entries = [first];
	if (kindOf(first) === 'join') {
		// IMM-3193: the editor never gives a start a rule (see the top of this file).
		if ((first.join_rule ?? 'all_succeed') !== 'all_succeed') return fail(`“${first.name}” starts as a join with a rule of its own, ${cant}`);
		start = first;
		visit(first);
		entries = targets(first);
		if (entries.length < 2) return fail(`“${first.name}” starts as a join that splits to fewer than two steps, ${cant}`);
	}
	for (;;) {
	while (entries.length > 0) {
		const head = entries[0];
		// IMM-3247: a row (not a plain one: its loop is its exit, below) going on to a row entry already placed: a merge
		// or a loop, which only the rows in position order can tell apart (below).
		if (entries.length === 1 && seen.has(head.id) && rows.some((r) => entryOf(r) === head)) break;
		// IMM-3247: a group of one entered alone is a plain row.
		const solo = head.group_id && entries.length === 1 && members(head.group_id).length === 1 ? head.group_id : undefined;
		if (entries.length === 1 && (!head.group_id || solo)) {
			if (kindOf(head) === 'for_each') {
				// IMM-3190: a for-each reads a list field of a visible step in an earlier row, a group's included (IMM-3191).
				// IMM-3225: in a body, or of an outer scope before the for-each holding it (`outer`); a step's slug is unique in `all`.
				if (!visit(head)) return again(head);
				const source = listSource(head, [...outer, ...rows.flatMap((r) => r.steps)], all);
				if (!source) return fail(`“${head.name}” runs over a list the new editor can't find in an earlier step.`);
				const row: LoadedRow = { steps: [head], source };
				rows.push(row);
				entries = targets(head);
				after.set(row, entries);
				continue;
			}
			// Only a join is left here (other kinds are refused above): one no parallel group owns.
			if (!isCardKind(head)) return fail(`“${head.name}” joins branches that no parallel group splits, ${cant}`);
			// IMM-3247: a Repeat is never a group of one: a save would ungroup it.
			const loop = seen.has(head.id) || solo ? null : repeatAt(head);
			if (loop) {
				// IMM-3194: a Repeat, followed by its until's targets.
				const twice = loop.chain.find((s) => !visit(s));
				if (twice) return again(twice);
				until.add(loop.chain[loop.chain.length - 1].id);
				const row: LoadedRow = { steps: loop.chain, until: loop.answer };
				rows.push(row);
				entries = loop.next;
				after.set(row, entries);
				continue;
			}
			if (!visit(head)) return again(head);
			const row: LoadedRow = { steps: [head], ...(solo ? { solo } : {}) };
			rows.push(row);
			entries = targets(head);
			after.set(row, entries);
			// IMM-3237: Any back to an earlier row's entry (or the step itself) is a loop of the step's own output.
			if (entries.length === 1 && seen.has(entries[0].id)) {
				if (!rows.some((r) => entryOf(r) === entries[0])) return fail(`“${head.name}” goes back to a step inside a group or a Repeat, ${cant}`);
				row.exit = { loop: entries[0].id };
				entries = [];
			}
			continue;
		}
		const g = head.group_id;
		if (!g) return together(entries);
		if (rows.some((r) => r.group === g)) return fail(`The group holding “${head.name}” is reached a second time, ${cant}`);
		const group = members(g);
		if (group.length < 2) return together(entries);
		if (entries.length === 1) {
			// Sequential: the members one after another, each linked only to the next.
			const chain: WorkflowStep[] = [];
			for (let at: WorkflowStep | undefined = head; ; ) {
				if (!at || at.group_id !== g || !visit(at))
					return fail(`The steps of the group holding “${head.name}” don't run one after another from its first step (a link goes into the middle of the group, or leaves it early), ${cant}`);
				chain.push(at);
				if (chain.length === group.length) break;
				const t = targets(at);
				at = t.length === 1 ? t[0] : undefined;
			}
			const row: LoadedRow = { steps: chain, group: g, mode: 'sequential' };
			rows.push(row);
			entries = targets(chain[chain.length - 1]);
			after.set(row, entries);
			continue;
		}
		// Parallel: the split reaches exactly the group's members, and each goes only to one shared join.
		if (entries.length !== group.length || entries.some((e) => e.group_id !== g)) return together(entries);
		let join: WorkflowStep | undefined;
		const noJoin = () => fail(`The parallel group holding “${head.name}” doesn't end in one join of its own, ${cant}`);
		for (const m of group) {
			const t = targets(m);
			if (!visit(m) || t.length !== 1 || kindOf(t[0]) !== 'join' || (join && t[0] !== join)) return noJoin();
			join = t[0];
		}
		if (!join || !visit(join)) return noJoin();
		const row: LoadedRow = { steps: group, group: g, mode: 'parallel', join, ...(start && rows.length === 0 ? { start } : {}) };
		rows.push(row);
		entries = targets(join);
		after.set(row, entries);
	}
	// IMM-3237: steps left once the walk ends go on at the lowest-positioned one. IMM-3247: the rows are then put in
	// position order below, so a save moves nothing, and the rows' exits are worked out again there.
	const rest = ordered.find((s) => !seen.has(s.id));
	if (!rest) break;
	entries = [rest];
	}
	// IMM-3247: unreachable (the walk goes on until every step is seen), kept as a guard.
	if (seen.size !== ordered.length) return fail(`Some steps can't be reached from the first step, ${cant}`);
	const entriesIn = (r: LoadedRow) => (r.mode === 'parallel' ? r.steps : [r.steps[0]]);
	// IMM-3247: rows in position order, each row's steps (and a parallel group's start and join) together.
	const firstOf = (r: LoadedRow) => (r.start ?? r.steps[0]).position;
	const walked = [...rows];
	rows.sort((a, b) => firstOf(a) - firstOf(b));
	const flat = rows.flatMap((r) => [...(r.start ? [r.start] : []), ...r.steps, ...(r.join ? [r.join] : [])]);
	if (flat.some((s, i) => s !== ordered[i])) return fail(`The steps are stored in an order the new editor can't show without moving them, ${cant}`);
	for (let i = 0; i < rows.length; i++) {
		const r = rows[i];
		const to = after.get(r) ?? [];
		const nat = i + 1 < rows.length ? entriesIn(rows[i + 1]) : [];
		delete r.exit;
		if (to.length === nat.length && nat.every((n) => to.includes(n))) {
			// A plain row whose next row is not the one the walk found after it keeps its target, so a move keeps the link.
			if (plain(r) && to.length === 1 && walked[walked.indexOf(r) + 1] !== rows[i + 1]) r.exit = { step: to[0].id };
			continue;
		}
		// Only a plain row's step has a target of its own for its Any (flow.ts Then).
		const target = to.length === 1 ? rows.findIndex((x) => entryOf(x) === to[0]) : -1;
		if (!plain(r) || (to.length > 0 && target < 0)) {
			const last = r.steps[r.steps.length - 1];
			if (target >= 0 && target <= i) return fail(`“${last.name}” goes back to “${to[0].name}”, which only a single step can do in the new editor.`);
			return fail(`“${last.name}” leads somewhere other than the step stored after it, which only a single step can do in the new editor.`);
		}
		r.exit = to.length === 0 ? 'end' : target > i ? { step: to[0].id } : { loop: to[0].id };
	}
	// IMM-3237: every answer's own links (see above).
	const place = new Map<string, [number, number]>();
	rows.forEach((r, i) => r.steps.forEach((s, k) => place.set(s.id, [i, k])));
	const natural = (row: number, k: number) => (k + 1 < rows[row].steps.length ? [rows[row].steps[k + 1]] : row + 1 < rows.length ? entriesIn(rows[row + 1]) : []);
	for (const [id, answers] of own) {
		const at = place.get(id);
		// IMM-3247: a step no row shows is a parallel group's join or start (a for-each has no answers).
		if (!at) return fail(`“${byId.get(id)!.name}” is a join with answer links of its own, ${cant}`);
		const r = rows[at[0]];
		if (r.until) {
			if (until.has(id)) continue;
			return fail(`“${byId.get(id)!.name}” is in a Repeat and sends an answer somewhere of its own, ${cant} Only the answer a Repeat stops on can.`);
		}
		const s = r.steps[at[1]];
		// IMM-3247: still read-only. A parallel group's steps take no targets in the editor (flow.ts routable) and planSave
		// writes them no answer links: an answer leaving a branch early has no place in a group's columns yet.
		if (r.source || r.mode === 'parallel') return fail(`“${s.name}” is in a parallel group and sends an answer somewhere of its own, ${cant}`);
		const routes: Record<string, LoadedRoute> = {};
		for (const [answer, to] of answers) {
			const label = answersOf(s).find((a) => a.id === answer)?.label;
			if (label === undefined) return fail(`“${s.name}” has a link for an answer it doesn't have, ${cant}`);
			if (to.includes(null) && to.length > 1) return fail(`“${s.name}” both ends the run and goes on to a step on its answer “${label}”, ${cant}`);
			const nat = natural(at[0], at[1]);
			if (to.length === 1 && to[0] === null) routes[answer] = 'end';
			else if (to.length === nat.length && nat.every((n) => to.includes(n))) routes[answer] = 'next';
			else if (to.length === 1 && rows.some((x) => entryOf(x) === to[0])) {
				const t = to[0]!;
				routes[answer] = place.get(t.id)![0] > at[0] ? { step: t.id } : { loop: t.id };
			} else {
				notes?.push(
					to.length > 1
						? `“${s.name}” sends its answer “${label}” to several steps at once, which the new editor can't show yet.`
						: `“${s.name}” sends its answer “${label}” to a step it can't go to directly (inside a group or a Repeat), which the new editor can't show yet.`
				);
				return null;
			}
		}
		r.routes = { ...r.routes, [id]: routes };
	}
	// IMM-3237: an answer with no links of its own follows its step's Any, so it leads where the step's exit does.
	for (const r of rows) {
		if (!r.exit) continue;
		const s = r.steps[0];
		const routes = { ...(r.routes?.[s.id] ?? {}) };
		for (const a of answersOf(s)) routes[a.id] ??= r.exit;
		r.routes = { ...r.routes, [s.id]: routes };
	}
	return rows;
}

/** The visible steps in the order the new editor draws them, or null when it cannot draw them (see rowsOf). */
export function chainOf(steps: WorkflowStep[], links: WorkflowStepLink[], journal?: Journal): WorkflowStep[] | null {
	return rowsOf(steps, links, journal)?.flatMap((r) => r.steps) ?? null;
}

/** IMM-3225: one scope as loaded: its rows, and the body of each for-each among them by the for_each step's id. */
interface LoadedScope {
	rows: LoadedRow[];
	bodies: Map<string, LoadedScope>;
}

/**
 * The flow for what the server holds. `editable` is false when it is not one
 * the editor builds: the flow then shows its steps in position order, one to a
 * row, with the outputs it can show, for reading only.
 *
 * `resumed` are the server ids of steps loaded from their journal entry (IMM-3197): half way to named outcomes, with
 * the second write still to do, so the flow is unsaved as loaded. Other entries are stale or unmatched.
 *
 * IMM-3225 (ADR 0006): each scope loads through rowsOf on its own: the top level, then each for-each's body from the
 * steps whose `parent_step_id` names it, at any depth. A call-form for-each (`call_workflow_id`, no body steps) loads as
 * a body holding one yielding Workflow step, `callKey(row id)`; one with neither has an empty body. `reasons` says why
 * a read-only flow is read-only, one entry per scope that does not load (a body's reason starts In the body of “X”:,
 * naming its for-each), a for-each with both a body and a call, or a step in a body no for-each has. Top-level rows
 * are numbered first, then each body's.
 */
export function fromServer(
	steps: WorkflowStep[],
	links: WorkflowStepLink[],
	journal?: Journal
): { flow: Flow; ids: Ids; editable: boolean; resumed: string[]; reasons: string[] } {
	const reasons: string[] = [];
	const reason = (r: string) => reasons.includes(r) || reasons.push(r);
	const byId = new Map(steps.map((s) => [s.id, s]));
	// IMM-3225: each scope's steps and the links from them.
	const inScope = new Map<string | null, WorkflowStep[]>();
	for (const s of steps) inScope.set(parentOf(s), [...(inScope.get(parentOf(s)) ?? []), s]);
	const linksOf = new Map<string | null, WorkflowStepLink[]>();
	for (const l of links) {
		const from = byId.get(l.from_step_id);
		if (!from) {
			reason("A link starts at a step this workflow doesn't have, which the new editor can't show.");
			continue;
		}
		linksOf.set(parentOf(from), [...(linksOf.get(parentOf(from)) ?? []), l]);
	}
	const placed = new Set<string>();
	const load = (parent: WorkflowStep | null, outer: WorkflowStep[]): LoadedScope | null => {
		const mine = inScope.get(parent?.id ?? null) ?? [];
		for (const s of mine) placed.add(s.id);
		// IMM-3237: a scope that does not load for a reason rowsOf can name (an answer split) says so.
		const notes: string[] = [];
		const rows = rowsOf(mine, linksOf.get(parent?.id ?? null) ?? [], journal, outer, steps, notes);
		if (!rows) reason(notes[0] === undefined ? (parent ? `The body of “${parent.name}” has parts the new editor can't show yet.` : TOP_REASON) : parent ? `In the body of “${parent.name}”: ${notes[0]}` : notes[0]);
		// Each for-each's body, with the steps shown before the for-each; in a scope that does not load, for its reasons only.
		const forEaches: [WorkflowStep, WorkflowStep[]][] = rows
			? rows.flatMap((r, i) => (r.source ? [[r.steps[0], [...outer, ...rows.slice(0, i).flatMap((x) => x.steps)]] as [WorkflowStep, WorkflowStep[]]] : []))
			: mine.filter((s) => kindOf(s) === 'for_each').map((s) => [s, []]);
		const bodies = new Map<string, LoadedScope>();
		let ok = rows !== null;
		for (const [fe, before] of forEaches) {
			if (!inScope.has(fe.id)) continue;
			if (fe.call_workflow_id) {
				// ADR 0006 3.8 body_and_call: the server refuses it now, but older rows may hold it.
				reason(`“${fe.name}” has both a body and a workflow it calls: a for-each has one or the other.`);
				ok = false;
			}
			const body = load(fe, before);
			if (body) bodies.set(fe.id, body);
			else ok = false;
		}
		return ok ? { rows: rows!, bodies } : null;
	};
	const top = load(null, []);
	// A step under a parent that is not a for-each of this workflow, or under its own body, is never reached.
	if (placed.size !== steps.length) reason("Some steps are in a for-each body the new editor can't find.");
	// IMM-3226: saved bodies and Workflow steps are editable: planSave writes them.
	const drawn = top !== null && reasons.length === 0;
	const editable = drawn;
	const ids: Ids = { steps: new Map(), fields: new Map(), answers: new Map(), groups: new Map(), solo: new Set() };
	const resumed: string[] = [];
	// IMM-3222 (ADR 0006 3.5): a body step's yield flag, as the server holds it; IMM-3228 toggles it.
	const node = (s: WorkflowStep): StepNode => {
		const n = nodeOf(s);
		return s.yield && parentOf(s) !== null ? { ...n, yield: true } : n;
	};
	const nodeOf = (s: WorkflowStep): StepNode => {
		ids.steps.set(s.id, s.id);
		const drafts = (fs: OutputField[]) =>
			fs
				.filter((f) => KNOWN_TYPES.has(f.type))
				.map((f) => {
					const id = savedFieldId(s.id, f.name);
					ids.fields.set(id, f.name);
					// IMM-3234: a variable keeps its name pinned, so a rename or an undo saves the name it shows.
					// IMM-3245: its description and, for a list of objects, its objects' fields, each with its saved name.
					return {
						id,
						label: f.label,
						type: draftType(f).type,
						...(draftType(f).list ? { list: true } : {}),
						...(f.variable ? { variable: true, name: f.name } : {}),
						...(f.description ? { description: f.description } : {}),
						...(draftType(f).type === 'object'
							? {
									fields: (f.fields ?? []).map((x) => {
										ids.fields.set(`${id}-${x.name}`, x.name);
										const sx = draftType(x);
										return { id: `${id}-${x.name}`, label: x.label, type: sx.type as SubFieldType, ...(sx.list ? { list: true } : {}), name: x.name, ...(x.description ? { description: x.description } : {}) };
									})
								}
							: {})
					};
				});
		// IMM-3230: answers as named outcomes with no fields (IMM-3225: a Workflow step's too, the callee answers it branches on).
		const answerOutcomes = () =>
			answersOf(s).map((a): Outcome => {
				const id = `saved-answer-${a.id}`;
				ids.answers.set(id, a.id);
				return { id, label: a.label, fields: [], saved: true, condition: a.condition ?? '' };
			});
		if (kindOf(s) === 'approval') {
			// IMM-3230: a gate's answers as named outcomes with no fields, and its fields shared, whatever is answered.
			return { id: s.id, title: s.name, prompt: s.prompt ?? '', kind: 'approval', outcomes: answerOutcomes(), showOutputs: [...(s.show_outputs ?? [])], gateFields: drafts(fieldsOf(s)) };
		}
		if (kindOf(s) === 'sub_workflow') {
			// IMM-3225: a Workflow step. What it does not show (answer conditions, skill, profile, limits) stays on the server.
			return { id: s.id, title: s.name, prompt: '', outcomes: answerOutcomes(), kind: 'workflow', callWorkflowId: s.call_workflow_id ?? null, inputMap: { ...(s.input_map ?? {}) } };
		}
		let outcomes: Outcome[];
		const entry = drawn && !outcomesFit(s) ? resumable(s, journal) : null;
		if (entry) resumed.push(s.id);
		if (answersOf(s).length > 0 && (outcomesFit(s) || entry)) {
			// Its answers as named outcomes in order, each with its own fields (IMM-3197): by answer_id, or by the
			// journal's labels for a step half way. IMM-3244: each with its condition.
			const mine = (f: OutputField, a: { id: string; label: string }) => (entry ? entry[f.name].toLowerCase() === a.label.toLowerCase() : f.answer_id === a.id);
			outcomes = answersOf(s).map((a) => {
				const id = `saved-answer-${a.id}`;
				ids.answers.set(id, a.id);
				return { id, label: a.label, fields: drafts(fieldsOf(s).filter((f) => mine(f, a))), saved: true, condition: a.condition ?? '' };
			});
		} else {
			// Its fields as the implicit outcome (IMM-3196); a step whose answers do not fit is read-only and shows them so.
			const output = drafts(fieldsOf(s));
			outcomes = output.length > 0 ? [{ id: `saved-${s.id}-outcome`, label: null, fields: output }] : [];
		}
		// IMM-3243: its skill, profile and pod limits, when any is set, for its Settings panel.
		const settings = settingsOfRecord(s);
		return { id: s.id, title: s.name, prompt: s.prompt ?? '', outcomes, ...(hasSettings(settings) ? { settings } : {}) };
	};
	// IMM-3225: a call-form body's Workflow step takes a title no step has, as a new one would (Workflow step, 2, ...).
	const titles = new Set(steps.map((s) => s.name.trim().toLowerCase()));
	const freeTitle = (base: string) => {
		let title = base;
		for (let i = 2; titles.has(title.toLowerCase()); i++) title = `${base} ${i}`;
		titles.add(title.toLowerCase());
		return title;
	};
	let rowCount = 0;
	// IMM-3225: bodies are built after the scope holding them, so the top level keeps row-1 to row-n.
	const later: (() => void)[] = [];
	// IMM-3237: each for-each's row id by its server step id, and a loaded target as the editor's.
	const feRows = new Map<string, string>();
	const thenOf = (t: LoadedRoute): Then | undefined => {
		if (t === 'next') return undefined;
		if (t === 'end') return 'end';
		return 'step' in t ? { step: feRows.get(t.step) ?? t.step } : { loop: feRows.get(t.loop) ?? t.loop };
	};
	const routeSteps = (made: StepNode[], r: LoadedRow) =>
		made.forEach((n, k) => {
			const s = r.steps[k];
			const own = k === 0 && r.exit ? thenOf(r.exit) : undefined;
			if (own) n.then = own;
			const routes = r.routes?.[s.id] ?? {};
			n.outcomes = n.outcomes.map((o) => {
				const answer = ids.answers.get(o.id);
				const then = answer === undefined || !routes[answer] ? undefined : thenOf(routes[answer]);
				return then ? { ...o, then } : o;
			});
		});
	const rowOf = (r: LoadedRow, bodies: Map<string, LoadedScope>): Row => {
		const id = `row-${++rowCount}`;
		if (r.source) {
			// A for-each container (IMM-3191), keyed by its row id; the mapping is kept as the server has it.
			const s = r.steps[0];
			ids.steps.set(id, s.id);
			const forEach: ForEach = {
				stepId: r.source.step.id,
				fieldId: savedFieldId(r.source.step.id, r.source.field.name),
				concurrency: s.concurrency || 1,
				workflowId: s.call_workflow_id ?? null,
				inputMap: { ...(s.input_map ?? {}) },
				name: s.name,
				// IMM-3234: a list read by the variable's name stays so.
				...(r.source.byVariable ? { byVariable: true } : {})
			};
			// IMM-3228 (ADR 0006 3.5): a nested for-each's own yield.
			if (s.yield && parentOf(s) !== null) forEach.yield = true;
			feRows.set(s.id, id);
			const body = bodies.get(s.id);
			if (body) later.push(() => (forEach.body = body.rows.map((b) => rowOf(b, body.bodies))));
			else if (s.call_workflow_id) {
				// IMM-3225 (ADR 0006 3.6): the call form, as a body holding one yielding Workflow step.
				const call: StepNode = { id: callKey(id), title: freeTitle('Workflow step'), prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: forEach.workflowId, inputMap: forEach.inputMap, yield: true };
				forEach.workflowId = null;
				forEach.inputMap = {};
				later.push(() => (forEach.body = [{ id: `row-${++rowCount}`, steps: [call] }]));
			}
			return { id, steps: [], forEach };
		}
		// IMM-3190: the row's server group and hidden joins, so a save keeps them.
		if (r.group) ids.groups.set(id, r.group);
		// IMM-3247: a group of one's server group, kept by planSave while the row is still one plain step.
		if (r.solo) {
			ids.groups.set(id, r.solo);
			ids.solo!.add(id);
		}
		if (r.join) ids.steps.set(joinKey(id), r.join.id);
		if (r.start) ids.steps.set(startKey(id), r.start.id);
		// IMM-3194: a Repeat's until is its last step's answer, as the named outcome node() makes of it.
		if (r.until) return { id, steps: r.steps.map(node), repeat: { untilOutcomeId: `saved-answer-${r.until}` } };
		// IMM-3193: a parallel group's rule is its join's; all_succeed (or none, as stored before rules) is the default.
		const rule = r.join?.join_rule;
		const waitFor: { waitFor?: WaitFor } = rule && rule !== 'all_succeed' ? { waitFor: rule } : {};
		const made = r.steps.map(node);
		// IMM-3237: targets, once every row has its id (a for-each target is its row id); `next` stays unset.
		if (r.exit || r.routes) later.push(() => routeSteps(made, r));
		// IMM-3228 (ADR 0006 3.5): a parallel group's join in a body may yield.
		const joinYield = r.join?.yield && parentOf(r.join) !== null ? { joinYield: true } : {};
		return { id, steps: made, ...(r.mode ? { mode: r.mode } : {}), ...waitFor, ...joinYield };
	};
	// Read-only: every step in position order, one to a row, body steps included (positions are depth first).
	const scope: LoadedScope = drawn ? top! : { rows: [...steps].sort((a, b) => a.position - b.position).map((s) => ({ steps: [s] })), bodies: new Map() };
	const rows = scope.rows.map((r) => rowOf(r, scope.bodies));
	for (let i = 0; i < later.length; i++) later[i]();
	return { flow: { rows }, ids, editable, resumed, reasons: editable ? [] : reasons.length > 0 ? reasons : [TOP_REASON] };
}

/**
 * The flow with each named outcome that is now one of its step's answers marked saved (IMM-3197), so tidyOutcomes
 * keeps it named. Call it after a save, even one that failed part way. The same flow when nothing changes.
 */
export function markSaved(flow: Flow, ids: Ids): Flow {
	const now = (o: Outcome) => !o.saved && o.label !== null && ids.answers.has(o.id);
	if (!flowSteps(flow).some((s) => s.outcomes.some(now))) return flow;
	// IMM-3226: in every body too, at any depth.
	const mark = (rows: Row[]): Row[] =>
		rows.map((r) => ({
			...r,
			steps: r.steps.map((s) => (s.outcomes.some(now) ? { ...s, outcomes: s.outcomes.map((o) => (now(o) ? { ...o, saved: true } : o)) } : s)),
			...(r.forEach?.body ? { forEach: { ...r.forEach, body: mark(r.forEach.body) } } : {})
		}));
	return { rows: mark(flow.rows) };
}

/**
 * IMM-3225 (ADR 0006 3.6): the flow with each call-form body folded back into its for-each, as the server holds it:
 * a body that holds only the Workflow step the call form was loaded as (`callKey`, with no outcomes to branch on)
 * becomes the for-each's `workflowId` and `inputMap` again. Any other body is left as it is.
 */
export function asCallForm(flow: Flow): Flow {
	const fold = (rows: Row[]): Row[] =>
		rows.map((r) => {
			if (!r.forEach) return r;
			const body = bodyOf(r.forEach);
			const only = body.length === 1 && !body[0].forEach && !body[0].repeat && body[0].steps.length === 1 ? body[0].steps[0] : undefined;
			// IMM-3222: the call form always collects its callee's output, so only a call step that still yields folds back.
			if (only && only.id === callKey(r.id) && isWorkflowStep(only) && only.outcomes.length === 0 && only.yield === true)
				return { ...r, forEach: { ...r.forEach, workflowId: only.callWorkflowId ?? null, inputMap: { ...(only.inputMap ?? {}) }, body: [] } };
			return r.forEach.body ? { ...r, forEach: { ...r.forEach, body: fold(r.forEach.body) } } : r;
		});
	return { rows: fold(flow.rows) };
}

/**
 * IMM-3225: a for-each row as the graph draws it. A call form loaded as its one-step body (`callKey`) reads as the call
 * form, as on main, so ForEachBody shows its call card with Change. `pick` writes a pick from there back: a new
 * workflow into that one call step, and Change (no workflow) to an empty body, ready for the picker or steps. IMM-3227:
 * Change keeps the mapping, so the next pick keeps it too.
 */
export function callFormView(row: Row & { forEach: ForEach }): { forEach: ForEach; pick: (next: ForEach) => ForEach } {
	const fe = row.forEach;
	const folded = asCallForm({ rows: [row] }).rows[0].forEach!;
	const loaded = bodyOf(fe).length > 0 && bodyOf(folded).length === 0;
	if (!loaded) return { forEach: fe, pick: (next) => next };
	const callRow = bodyOf(fe)[0];
	return {
		forEach: folded,
		pick: (next) =>
			next.workflowId === null
				? { ...next, body: [] }
				: { ...next, workflowId: null, inputMap: {}, body: [{ ...callRow, steps: [{ ...callRow.steps[0], callWorkflowId: next.workflowId, inputMap: { ...next.inputMap } }] }] }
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
	// IMM-3224: at every depth, so a for-each moved into a body is not taken for gone.
	const present = new Set([...flowSteps(flow).map((s) => s.id), ...allRows(flow.rows).flatMap((r) => (r.forEach ? [r.id] : []))]);
	const rows = new Set(allRows(flow.rows).map((r) => r.id));
	// A hidden join is kept while its row is (IMM-3190); a row that is gone takes its joins with it, so a new row
	// reusing its id is not given them (the next save removes them).
	for (const k of [...ids.steps.keys()]) if (isHiddenKey(k) ? !rows.has(k.slice(k.indexOf(':') + 1)) : !present.has(k)) ids.steps.delete(k);
	// IMM-3190: likewise a gone row's server group, parked under a key no row has, so the next save still removes it.
	for (const [k, g] of [...ids.groups]) {
		if (rows.has(k) || k.startsWith(GONE)) continue;
		ids.groups.delete(k);
		ids.groups.set(GONE + g, g);
	}
}

/**
 * IMM-3201: the server records of the steps (and for-each rows) `flow` no longer has, by editor id, as `saved` holds
 * them. Call it before forgetGone: undo of a delete gives them to planSave, which re-creates the step with the
 * settings the editor does not show.
 */
export function goneRecords(flow: Flow, saved: Saved, ids: Ids): Map<string, WorkflowStep> {
	// IMM-3224: at every depth, so a for-each moved into a body is not taken for gone.
	const present = new Set([...flowSteps(flow).map((s) => s.id), ...allRows(flow.rows).flatMap((r) => (r.forEach ? [r.id] : []))]);
	const out = new Map<string, WorkflowStep>();
	for (const [k, sid] of ids.steps) {
		if (isHiddenKey(k) || present.has(k)) continue;
		const record = saved.steps.find((s) => s.id === sid);
		if (record) out.set(k, record);
	}
	return out;
}

/** IMM-3201: what a re-created step takes back from its deleted record: the settings the editor does not show. */
function hiddenOf(record: WorkflowStep): Body {
	const body: Body = {};
	if (record.skill) body.skill = record.skill;
	if (record.profile) body.profile = record.profile;
	if (record.memory_limit) body.memory_limit = record.memory_limit;
	if (record.memory_request) body.memory_request = record.memory_request;
	if (record.cpu_limit) body.cpu_limit = record.cpu_limit;
	if ((record.show_outputs ?? []).length > 0) body.show_outputs = record.show_outputs!;
	return body;
}

/** IMM-3243: a step record's settings, as the editor holds them. */
const settingsOfRecord = (s: WorkflowStep): StepSettings => ({
	skill: s.skill ?? '',
	profile: s.profile ?? '',
	memory_limit: s.memory_limit ?? '',
	memory_request: s.memory_request ?? '',
	cpu_limit: s.cpu_limit ?? ''
});

/**
 * IMM-3243: a prompt step's settings in a save: on a create (`before` unset) each that is set, else each that differs
 * from `before`, a cleared skill or profile as '' and a cleared limit as null (both clear on the server). Unset is none:
 * a step loaded with none, or undone back to that, so a patch clears what an edit had set; a create with none sends
 * none. A problem pauses saving, as the server would refuse it.
 */
function settingsBody(step: StepNode, before: WorkflowStep | undefined, name: string): Body | { problem: string } {
	if (!step.settings && !before) return {};
	const want = trimSettings(settingsOf(step));
	const why = settingsProblem(want);
	if (why) return { problem: `“${name || UNTITLED}”: ${why}` };
	const had = before ? settingsOfRecord(before) : NO_SETTINGS;
	const body: Body = {};
	for (const k of ['skill', 'profile'] as const) if (want[k] !== had[k]) body[k] = want[k];
	for (const k of ['memory_limit', 'memory_request', 'cpu_limit'] as const) if (want[k] !== had[k]) body[k] = want[k] === '' ? null : want[k];
	return body;
}

/** IMM-3201: the answers of a re-created step with the conditions its deleted record had, by old answer id or label. */
function withConditions(answers: AnswerInput[], keys: string[], record: WorkflowStep, ids: Ids): AnswerInput[] {
	const had = answersOf(record);
	return answers.map((a, i) => {
		const old = had.find((x) => x.id === ids.answers.get(keys[i])) ?? had.find((x) => x.label.toLowerCase() === a.label.toLowerCase());
		// IMM-3244: a condition the outcome holds wins over the record's.
		if (a.condition !== undefined) return a;
		return old?.condition ? { ...a, condition: old.condition } : a;
	});
}

/** The prefix of a server group in `Ids.groups` whose row is gone (IMM-3190): no row id starts with it. */
const GONE = 'gone:';

type Body = Partial<
	Pick<
		StepFields,
		| 'name'
		| 'kind'
		| 'prompt'
		| 'output_fields'
		| 'answers'
		| 'call_workflow_id'
		| 'input_map'
		| 'list_path'
		| 'concurrency'
		| 'join_rule'
		| 'skill'
		| 'profile'
		| 'memory_limit'
		| 'memory_request'
		| 'cpu_limit'
		| 'show_outputs'
		| 'yield'
	>
> & {
	/** IMM-3239: on a for-each's patch with its call, the server deletes its body in the same write. */
	replace_body?: true;
	/** IMM-3239: with replace_body, the direct body step ids this plan leaves to delete; another body is a 409. */
	expect_body?: string[];
};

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

/**
 * One write. Steps are named by editor id (a step created earlier in the same plan has no server id until then). A
 * `link` with `add` adds one more target to the step's Any (a parallel split); without, it replaces Any's links. With
 * `answer` (a named outcome's id) it is that answer's output instead, and `to` null is End (IMM-3194). A
 * `group` creates a group row's server group, `member` puts a step in a row's group (null: in none), and `ungroup`
 * removes a group, its steps staying in no group (IMM-3190). `parent` moves a step to another scope (IMM-3226).
 */
export type Op =
	| { op: 'remove'; serverId: string }
	/**
	 * IMM-3252: a step a type switch replaces, before its replacement is made: a name no step will take, freeing its own,
	 * and its fields unpromoted, freeing its variables. It is removed once the links have moved to the replacement.
	 */
	| { op: 'retire'; serverId: string; body: Body }
	| {
			op: 'create';
			stepId: string;
			body: Body & { name: string };
			/** IMM-3252: the server step this one replaces (a type switch), removed later in the plan. */
			replaces?: string;
			/** IMM-3261: the switch's journal entry, written before the plan's first write (applyPlan) and cleared once the old step is removed. */
			switching?: SwitchEntry;
			fieldNames: [string, string][];
			/** IMM-3230: an approval gate is created with its answers: the outcome each is, in order. */
			answerKeys?: string[];
			/** IMM-3226: the for-each (by row id) whose body it is created in; unset is the top level. */
			parent?: string;
	  }
	| Patch
	| { op: 'move'; stepId: string; position: number }
	| { op: 'link'; stepId: string; to: string | null; add?: true; answer?: string }
	| { op: 'unlink'; linkId: string }
	| { op: 'group'; rowId: string; label: string }
	| { op: 'ungroup'; groupId: string }
	| { op: 'member'; stepId: string; rowId: string | null }
	/**
	 * IMM-3226: a move to another scope, a `parent_step_id` PATCH: into the body of a for-each (by row id), or the top
	 * level (null). With `ungroup` it leaves its group in the same PATCH, as the server needs for a group's member.
	 * IMM-3222: with `yield` it sets the step's yield flag in the same PATCH, as the server needs for a step leaving
	 * every body (false) or one that yields arriving from the top level (true).
	 */
	| { op: 'parent'; stepId: string; parent: string | null; ungroup?: true; yield?: boolean };

export type Plan = { ops: Op[] } | { problem: string };

/** The server's cap on one output's links (IMM-3190), so on a parallel group's steps. */
const MAX_BRANCHES = 10;
/**
 * The engine's cap on a run's branches (IMM-3190, maxRunBranches in server/workflow_branches.go): the root and every
 * branch a split opens, closed ones included. A split past it fails its branch.
 */
const MAX_RUN_BRANCHES = 100;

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
 * Done by Add outcome would be saved as an answer, then reverted if the naming is cancelled. IMM-3244: an answer's
 * condition is sent only where it differs from the stored one (a new answer's when it has one), so an unchanged one is
 * kept by omission and a save with no edits writes nothing.
 */
function outputOf(step: StepNode, saved: WorkflowStep | undefined, ids: Ids, noun = 'output'): Output | { problem: string } {
	const Noun = noun[0].toUpperCase() + noun.slice(1);
	const stored = new Set(answersOf(saved).map((a) => a.id));
	const answerId = (o: Outcome) => {
		const id = ids.answers.get(o.id);
		return id !== undefined && stored.has(id) ? id : undefined;
	};
	// The server counts before it checks any label (IMM-3197).
	if (step.outcomes.filter((o) => o.label !== null).length > MAX_ANSWERS) return { problem: `A step has at most ${MAX_ANSWERS} ${noun}s. Remove one to save.` };
	const outcomes: Outcome[] = [];
	for (const o of step.outcomes) {
		const label = o.label?.trim();
		// The server's checks on an answer, in its order (IMM-3197): blank, over 50 characters, a NUL character, Any.
		if (label === '') return { problem: `Name every ${noun} to save.` };
		if (label !== undefined && Array.from(label).length > MAX_ANSWER) return { problem: `${Noun} names are at most ${MAX_ANSWER} characters. Shorten “${label}” to save.` };
		if (label !== undefined && label.includes('\u0000')) return { problem: `An ${noun} name can't contain a NUL character. Rename it to save.` };
		if (label !== undefined && label.toLowerCase() === ANY_ANSWER.toLowerCase()) return { problem: `An ${noun} can't be called ${ANY_ANSWER}. Rename it to save.` };
		// IMM-3244: then its condition, in the server's words.
		const badCondition = label !== undefined && o.condition ? conditionProblem(o.condition) : '';
		if (badCondition) return { problem: `${Noun} “${label}”: ${badCondition}.` };
		outcomes.push(o);
	}
	const named = outcomes.filter((o) => o.label !== null);
	const drafts = outcomes.flatMap((o) => o.fields.map((d) => ({ d, o })));
	const rows: FieldRow[] = drafts.map(({ d, o }, key) => {
		// IMM-3234: a pinned name (a variable's) wins.
		const stored = ids.fields.get(d.id);
		const name = d.name ?? stored;
		const answer = o.label === null ? undefined : answerId(o);
		// IMM-3245: its description is the draft's (loaded with it, so unset is none: an undo back to none clears it); its
		// answer is the outcome it sits in now.
		return {
			key,
			name: name ?? '',
			saved: name !== undefined,
			label: d.label,
			type: d.type,
			list: !!d.list,
			description: d.description ?? '',
			// IMM-3245: a list of objects' fields, a saved one under its saved name (as loaded, or as a save named it).
			fields: (d.fields ?? []).map((x, j) => {
				const sub = x.name ?? ids.fields.get(x.id);
				return { key: j, name: sub ?? '', saved: sub !== undefined, label: x.label, type: x.type, list: !!x.list, description: x.description ?? '' };
			}),
			...(answer ? { answer_id: answer } : {})
		};
	});
	// IMM-3245: the server's own checks on a declaration, in its words (cleanOutputFields), then the classic editor's.
	const problem = declarationProblem(rows) ?? outputsProblem(rows);
	if (problem) return { problem };
	const names = previewNames(rows);
	const pending: [number, string][] = [];
	const fields = toFields(rows);
	const subNames: [string, string][] = [];
	let at = 0;
	drafts.forEach(({ d, o }, i) => {
		if (!names[i]) return;
		if (o.label !== null && !answerId(o)) pending.push([at, o.id]);
		// IMM-3234: a promoted field saves as a variable.
		if (d.variable) fields[at].variable = true;
		// IMM-3245: each written field of a list of objects, by id, to the name it is written under, kept once saved.
		if (d.type === 'object') {
			const written = (d.fields ?? []).filter((x) => x.name !== undefined || ids.fields.has(x.id) || x.label.trim() !== '');
			written.forEach((x, j) => fields[at].fields?.[j] && subNames.push([x.id, fields[at].fields![j].name]));
		}
		at++;
	});
	return {
		answers: named.map((o) => {
			const id = answerId(o);
			const label = o.label!.trim();
			// IMM-3244: the condition, trimmed as the server stores it, only where it differs from the stored one.
			const condition = o.condition?.trim();
			const had = id ? (answersOf(saved).find((a) => a.id === id)?.condition ?? '') : '';
			const send = condition !== undefined && condition !== had;
			return { ...(id ? { id } : {}), label, ...(send ? { condition } : {}) };
		}),
		answerKeys: named.map((o) => o.id),
		fields,
		labels: drafts.flatMap(({ o }, i) => (names[i] ? [o.label === null ? null : o.label.trim()] : [])),
		names: [...drafts.flatMap(({ d }, i): [string, string][] => (names[i] ? [[d.id, names[i]]] : [])), ...subNames],
		pending
	};
}

/** Whether the answers to send are the step's own, as they are, in order (IMM-3197). IMM-3244: a condition sent is a change. */
const sameAnswers = (want: AnswerInput[], have: WorkflowStep['answers']) =>
	want.length === (have ?? []).length && want.every((a, i) => a.id === have![i].id && a.label === have![i].label && a.condition === undefined);

/** Whether two input mappings hold the same entries (IMM-3191). */
const sameMap = (a: Record<string, string>, b: Record<string, string>) => {
	const norm = (m: Record<string, string>) => JSON.stringify(Object.entries(m).sort(([x], [y]) => (x < y ? -1 : x > y ? 1 : 0)));
	return norm(a) === norm(b);
};

/**
 * One thing the server holds as a step, in row order (IMM-3191): a step, or a for-each container keyed by its row id.
 * IMM-3226: depth first, each for-each's body right after it.
 */
type Unit = { id: string; title: string; step?: StepNode; row?: Row };

/** IMM-3226: a flow's units at every depth, depth first, as the server's positions run. */
const unitsOf = (rows: Row[]): Unit[] =>
	rows.flatMap((r): Unit[] => (r.forEach ? [{ id: r.id, title: r.forEach.name, row: r }, ...unitsOf(bodyOf(r.forEach))] : r.steps.map((s) => ({ id: s.id, title: s.title, step: s }))));

/**
 * IMM-3226: by each for-each's row id, the steps it may read a list from, as a load reads them (rowsOf's `outer`): the
 * steps of the rows before it in its scope, and those an outer scope shows before the for-each holding that scope.
 * A step in another for-each's body is never one.
 */
function visibleTo(rows: Row[], outer: string[] = [], out = new Map<string, Set<string>>()): Map<string, Set<string>> {
	const before = [...outer];
	for (const r of rows) {
		if (r.forEach) {
			out.set(r.id, new Set(before));
			visibleTo(bodyOf(r.forEach), before, out);
		} else before.push(...r.steps.map((s) => s.id));
	}
	return out;
}

/**
 * What a for-each saves as (IMM-3191), or a problem in the person's words. `units` is the row order and `names` each
 * field id's name as this plan saves it (filled for the steps before it). IMM-3226: `visible` are the steps it may
 * read its list from (visibleTo).
 */
function forEachOf(flow: Flow, row: Row, units: Unit[], names: Map<string, string>, visible: Set<string>): { list_path: string } | { problem: string } {
	const source = forEachSource(flow, row);
	if (!source) return { problem: `“${row.forEach!.name}” has lost its list. Remove it to save.` };
	// IMM-3191: a named outcome's list is missing at run time whenever another outcome is chosen.
	const warning = forEachWarning(flow, row);
	if (warning) return { problem: `${warning} Remove “${row.forEach!.name}” to save.` };
	const at = units.findIndex((u) => u.id === row.id);
	if (units.findIndex((u) => u.id === source.step.id) > at) return { problem: `“${row.forEach!.name}” must come after “${source.step.title.trim()}”, whose list it runs over. Move it back to save.` };
	// IMM-3226: a step in another body runs in that body's own item runs, out of this for-each's sight.
	if (!visible.has(source.step.id)) return { problem: `“${row.forEach!.name}” can’t read the list of “${source.step.title.trim()}”, which is in another for-each’s body. Move one of them to save.` };
	const title = source.step.title.trim();
	const slug = slugOf(title);
	if (slug === '') return { problem: `Give “${title}” a name with a letter or a digit: a for-each reads its list by that name.` };
	const same = units.find((u) => u.id !== source.step.id && slugOf(u.title.trim()) === slug);
	if (same) return { problem: `“${title}” and “${same.title.trim()}” read the same in a for-each's list. Rename one to save.` };
	const field = names.get(source.field.id);
	if (!field) return { problem: 'Name the list a for-each runs over to save.' };
	// IMM-3234: read by the variable's name while the field is still a variable (else by its path, which reads the same).
	if (row.forEach!.byVariable && source.field.variable) return { list_path: field };
	return { list_path: listPathOf(title, field) };
}

const sameList = (a: string[], b: string[]) => a.length === b.length && a.every((v, i) => v === b[i]);

/**
 * IMM-3230: what an approval gate saves as, or a problem in the person's words: its answers (named outcomes, at least
 * one), its shared fields (none called comment: the output has the person's comment already) and its shown outputs
 * (at most 10 earlier-output paths), as the server checks them (server/workflow_gates.go).
 */
function gateOf(step: StepNode, saved: WorkflowStep | undefined, ids: Ids): { out: Output; show: string[] } | { problem: string } {
	const title = step.title.trim() || UNTITLED;
	if (!step.outcomes.some((o) => o.label !== null)) return { problem: `Give “${title}” at least one answer, such as Approve, to save.` };
	// IMM-3230: the server parses a gate's message as a template on every create and patch (server checkMessage).
	const bad = templateProblem(step.prompt);
	if (bad) return { problem: `The message of “${title}” ${bad} to save.` };
	// IMM-3230: its fields as one implicit outcome ahead of its answers, so outputOf writes them shared (no answer_id).
	const shared: Outcome = { id: `gate-fields:${step.id}`, label: null, fields: step.gateFields ?? [] };
	const answers = step.outcomes.filter((o) => o.label !== null).map((o) => ({ ...o, fields: [] }));
	const out = outputOf({ ...step, outcomes: [shared, ...answers] }, saved, ids, 'answer');
	if ('problem' in out) return out;
	if (out.fields.some((f) => f.name === GATE_COMMENT)) return { problem: `“${title}” already keeps the person's comment: name its field something other than Comment to save.` };
	const show: string[] = [];
	for (const p of step.showOutputs ?? []) {
		if (show.length >= MAX_SHOW_OUTPUTS) return { problem: `“${title}” shows at most ${MAX_SHOW_OUTPUTS} outputs. Remove one to save.` };
		const why = showOutputProblem(show, p);
		if (why) return { problem: `“${title}”: ${why}` };
		show.push(p.trim());
	}
	return { out, show };
}

const sameFields = (a: OutputField[], b: OutputField[]) => {
	// IMM-3245: a list of objects' fields count too.
	const sub = (f: OutputField) => (draftType(f).type === 'object' ? (f.fields ?? []).map((x) => [x.name, x.label, draftType(x).type, draftType(x).list, x.description ?? '']) : []);
	const norm = (fs: OutputField[]) => JSON.stringify(fs.map((f) => [f.name, f.label, draftType(f).type, draftType(f).list, f.description ?? '', f.answer_id ?? '', f.variable === true, sub(f)]));
	return norm(a) === norm(b);
};

/**
 * A step the save writes, in server order: a row's step, a parallel group's hidden join or start (IMM-3190), or a
 * for-each row's for_each step, keyed by its row id (IMM-3191).
 */
interface Item {
	id: string;
	kind: 'step' | 'join' | 'start' | 'forEach';
	node?: StepNode;
	row: Row;
	/** IMM-3226: the for-each (by row id) whose body it is in, null at the top level. */
	scope: string | null;
}

// IMM-3194: a Repeat is no server group, however many steps it holds.
const isGroup = (r: Row) => !r.repeat && r.steps.length > 1;
const isParallel = (r: Row) => isGroup(r) && modeOf(r) === 'parallel';
const cut = (s: string, max: number) => Array.from(s).slice(0, max).join('').trimEnd();

/**
 * The writes that make the server hold the flow, or a problem to show instead, when the flow cannot be saved as it is.
 * In order: removes free a name before another takes it, and a create appends, so moves come after.
 * IMM-3201: `restore` holds, by editor id, the server records of deleted steps brought back by undo: a step created
 * with one takes back its hidden settings (skill, profile, limits, answer conditions).
 *
 * IMM-3226 (ADR 0006 3.1, 3.2, 3.6): every scope, the top level and each for-each's body at any depth. Positions are
 * global and written depth first, each body right after its for-each; each scope's links are planned on their own. The
 * order keeps every write one the server takes:
 * 1. links that a move to another scope would cut are removed first (the server drops them anyway; no link is ever
 *    written across scopes);
 * 2. a kept step whose for-each is removed moves to the top level first, so the remove's cascade does not take it;
 * 3. removes (only the outermost of a removed body: the server cascades the rest), then a for-each going back to
 *    the call form gets its call with `replace_body`, the server deleting its body in the same write (IMM-3239: no
 *    state lacks the call; a kept step of that body moved out first, as in 2), then ungroups, then patches: a
 *    call-form for-each loses its call here, before its body is made (the conversion);
 * 4. creates, depth first, so a for-each exists before its body's steps are created in it;
 * 5. moves to another scope (`parent`), shallowest final place first, so no step ever goes under its own body; a
 *    step in a group leaves it in the same PATCH, and membership is set again after;
 * 6. groups and membership (leaving first), positions, then the links of every scope.
 * IMM-3222 (ADR 0006 3.5): `yield` is saved on a step node in a body; the server refuses it at the top level, so a
 * step that changes scope carries it in its `parent` PATCH (false when it leaves every body, true when it yields
 * arriving from the top level), a converted call step gets it with its move into the body, and a step that stays in
 * its body patches it. IMM-3228: a nested for-each's and a parallel group's join's are the editor's too (ForEach.yield,
 * Row.joinYield); a hidden start keeps the flag the server holds, cleared only when it moves to the top level.
 */
export function planSave(flow: Flow, saved: Saved, ids: Ids, restore?: Map<string, WorkflowStep>): Plan {
	// IMM-3225: a call-form body as loaded saves as the call form, unchanged; IMM-3226: so does one cut back to its call step.
	flow = asCallForm(flow);
	const order: Unit[] = unitsOf(flow.rows);
	const seen = new Map<string, string>();
	for (const s of order) {
		const name = s.title.trim();
		if (name === '') return { problem: 'Give every step a name to save.' };
		const key = name.toLowerCase();
		if (seen.has(key)) return { problem: `Two steps are called “${name}”. Rename one to save.` };
		seen.set(key, name);
	}
	// IMM-3226: each scope's rows, by the for-each row id whose body they are (null: the top level).
	const scopes: { scope: string | null; rows: Row[] }[] = [];
	const collect = (rows: Row[], scope: string | null) => {
		scopes.push({ scope, rows });
		for (const r of rows) if (r.forEach) collect(bodyOf(r.forEach), r.id);
	};
	collect(flow.rows, null);
	const everyRow = allRows(flow.rows);
	// IMM-3190: the row before a parallel group links to every one of its steps, and an output holds at most 10 links.
	if (everyRow.some((r) => isParallel(r) && r.steps.length > MAX_BRANCHES)) return { problem: `A parallel group runs at most ${MAX_BRANCHES} steps. Move one out to save.` };
	// IMM-3190: one pass opens a branch per step of each parallel group (the first row's from its start split) besides
	// the run's root, and a run holds at most 100. IMM-3226: a body runs as a run of its own per item, so per scope.
	for (const { rows } of scopes) {
		const branches = rows.filter(isParallel).reduce((n, r) => n + r.steps.length, 0);
		if (1 + branches > MAX_RUN_BRANCHES)
			return { problem: `A run has room for at most ${MAX_RUN_BRANCHES - 1} parallel steps in all, and these groups have ${branches}. Move some out of a parallel group to save.` };
	}
	// IMM-3194: a Repeat needs an outcome of its last step to stop on.
	for (const r of everyRow.filter((r) => r.repeat)) {
		if (untilOf(r)) continue;
		const last = repeatLast(r);
		const title = last?.title.trim() || UNTITLED;
		// IMM-3230: a gate's outcomes are its answers.
		const noun = last && isGate(last) ? 'answer' : 'output';
		if (untilChoices(r).length === 0) return { problem: `Give “${title}” ${noun}s, so its Repeat knows when to stop, to save.` };
		return { problem: `Pick the ${noun} of “${title}” its Repeat stops on to save.` };
	}
	// IMM-3237: every target is a row entry of its step's own scope (fixTargets keeps them so; this is the last check).
	for (const { rows } of scopes) {
		const entries = new Set(rows.flatMap((r) => (rowEntry(r) === null ? [] : [rowEntry(r)!])));
		for (const s of rows.flatMap((r) => r.steps)) {
			const bad = [s.then, ...s.outcomes.map((o) => o.then)].some((t) => thenTarget(t) !== null && !entries.has(thenTarget(t)!));
			if (bad) return { problem: `“${s.title.trim() || UNTITLED}” leads to a step that is not in its part of the workflow. Pick another target to save.` };
		}
	}

	const byServerId = new Map(saved.steps.map((s) => [s.id, s]));

	// Groups (IMM-3190): a group row keeps its server group while it has one; a group the editor owned whose row is no
	// longer a group is removed (its steps stay, in no group); a new group row gets a new group.
	const savedGroups = saved.groups ?? [];
	const groupIds = new Set([...savedGroups.map((g) => g.id), ...saved.steps.flatMap((s) => (s.group_id ? [s.group_id] : []))]);
	const rowGroup = new Map<string, string>();
	// IMM-3247: a plain row loaded from a group of one keeps that group; a save drops it only once the row is a Repeat
	// or the step has left it (forgetGone parks a gone row's group, so it is removed). A group row cut to one step is
	// not one of these: its group goes, as before.
	const solo = (r: Row) => !r.repeat && !r.forEach && r.steps.length === 1 && ids.solo?.has(r.id) === true && ids.groups.has(r.id);
	for (const r of everyRow.filter((r) => isGroup(r) || solo(r))) {
		const g = ids.groups.get(r.id);
		if (g && groupIds.has(g) && ![...rowGroup.values()].includes(g)) rowGroup.set(r.id, g);
	}
	const keptGroups = new Set(rowGroup.values());
	const dropped = new Set([...ids.groups.values()].filter((g) => groupIds.has(g) && !keptGroups.has(g)));
	const ungroups: Op[] = [...dropped].map((groupId) => ({ op: 'ungroup', groupId }));
	const labels = new Set(savedGroups.map((g) => g.label.toLowerCase()));
	const labelOf = new Map<string, string>();
	const newGroups: Op[] = [];
	for (const r of everyRow.filter(isGroup)) {
		const g = rowGroup.get(r.id);
		if (g) {
			labelOf.set(r.id, savedGroups.find((x) => x.id === g)?.label ?? 'Group');
			continue;
		}
		let n = 1;
		while (labels.has(`group ${n}`)) n++;
		const label = `Group ${n}`;
		labels.add(label.toLowerCase());
		labelOf.set(r.id, label);
		newGroups.push({ op: 'group', rowId: r.id, label });
	}

	// Every step the server holds, in order: a parallel group's members, then its join (and its start before them when
	// it is the first row of its scope); a for-each row is one for_each step at its place (IMM-3190), its body's steps
	// right after it (IMM-3226).
	const items: Item[] = [];
	const itemsOf = (rows: Row[], scope: string | null) =>
		rows.forEach((r, i) => {
			if (r.forEach) {
				items.push({ id: r.id, kind: 'forEach', row: r, scope });
				itemsOf(bodyOf(r.forEach), r.id);
				return;
			}
			if (isParallel(r) && i === 0) items.push({ id: startKey(r.id), kind: 'start', row: r, scope });
			for (const s of r.steps) items.push({ id: s.id, kind: 'step', node: s, row: r, scope });
			if (isParallel(r)) items.push({ id: joinKey(r.id), kind: 'join', row: r, scope });
		});
	itemsOf(flow.rows, null);
	const serverOf = (id: string) => {
		const sid = ids.steps.get(id);
		return sid === undefined ? undefined : byServerId.get(sid);
	};
	// IMM-3252: steps whose type was switched, by editor id, with the server step each replaces: the server fixes a step's
	// kind at create, so the step is made afresh (under the same editor id) and the old one goes once nothing needs it.
	const switching = new Map<string, WorkflowStep>();
	for (const it of items) {
		const record = it.kind === 'step' && it.node ? serverOf(it.id) : undefined;
		if (record && kindOf(record) !== serverKindOf(it.node!)) switching.set(it.id, record);
	}
	const switched = new Set([...switching.values()].map((r) => r.id));
	// A hidden step keeps its name unless a step takes it; else Join: <group label> (or Start:), numbered when taken.
	const hidden = items.filter((it) => it.kind === 'join' || it.kind === 'start');
	const names = new Map<string, string>();
	const taken = new Set(seen.keys());
	// IMM-3194: nor one that reads as any visible step in a path ({{steps.<slug>...}} in a prompt, an input mapping or a
	// list path): two steps of one slug make the reference ambiguous.
	const slugs = new Set(order.map((u) => slugOf(u.title.trim())).filter((t) => t !== ''));
	const clash = (name: string) => taken.has(name.toLowerCase()) || slugs.has(slugOf(name));
	for (const h of hidden) {
		const before = serverOf(h.id);
		if (before && !clash(before.name)) {
			names.set(h.id, before.name);
			taken.add(before.name.toLowerCase());
		}
	}
	for (const h of hidden) {
		if (names.has(h.id)) continue;
		const prefix = h.kind === 'join' ? 'Join: ' : 'Start: ';
		const label = labelOf.get(h.row.id) ?? 'Group';
		let name = hiddenName(prefix, label, 1);
		for (let n = 2; clash(name); n++) name = hiddenName(prefix, label, n);
		names.set(h.id, name);
		taken.add(name.toLowerCase());
	}
	for (const name of names.values()) seen.set(name.toLowerCase(), name);

	// IMM-3252: a replaced step first gives up the name its replacement takes (for a name no step holds or will hold, and
	// that reads as no step in a path) and the variables it promotes, so the replacement is made whole in one create.
	const retires: Op[] = [];
	const held = new Set([...taken, ...saved.steps.map((s) => s.name.toLowerCase())]);
	for (const record of switching.values()) {
		const body: Body = {};
		if (seen.has(record.name.toLowerCase())) {
			let name = hiddenName('Replaced: ', record.name, 1);
			for (let n = 2; held.has(name.toLowerCase()) || slugs.has(slugOf(name)); n++) name = hiddenName('Replaced: ', record.name, n);
			held.add(name.toLowerCase());
			body.name = name;
		}
		if (fieldsOf(record).some((f) => f.variable)) body.output_fields = fieldsOf(record).map(({ variable: _variable, ...f }) => f);
		if (Object.keys(body).length > 0) retires.push({ op: 'retire', serverId: record.id, body });
	}

	const kept = new Set(items.map((it) => ids.steps.get(it.id)).filter((id): id is string => id !== undefined && byServerId.has(id) && !switched.has(id)));
	const keptId = (id: string) => {
		const sid = ids.steps.get(id);
		return sid !== undefined && kept.has(sid) ? sid : undefined;
	};
	// IMM-3239: kept for-eaches (by server id) going back to the call form while the server holds their body: one
	// replace_body PATCH sets the call and deletes the body, so no write leaves the for-each with neither.
	const toCall = new Set(
		items
			.filter((it) => it.kind === 'forEach' && it.row.forEach!.workflowId !== null)
			.map((it) => keptId(it.id))
			.filter((sid): sid is string => sid !== undefined && saved.steps.some((s) => s.parent_step_id === sid))
	);
	// IMM-3226: a removed step whose for-each is removed too goes with it (ON DELETE CASCADE): only the outermost is sent.
	// IMM-3239: so does one under a for-each whose replace_body deletes its body.
	const removedAbove = (s: WorkflowStep) => {
		for (let p = s.parent_step_id ?? null, n = 0; p !== null && n <= saved.steps.length; n++) {
			const up = byServerId.get(p);
			if (!up) return false;
			if (!kept.has(up.id) || toCall.has(up.id)) return true;
			p = up.parent_step_id ?? null;
		}
		return false;
	};
	// IMM-3252: a step a type switch replaces (in this plan, or in one that failed after its replacement was made) is
	// removed last, once every link that led to it leads to its replacement: no link is lost on the way.
	const retiring = new Set([...switched, ...[...(ids.retired?.values() ?? [])].filter((sid) => byServerId.has(sid) && !kept.has(sid))]);
	const removes: Op[] = saved.steps.filter((s) => !kept.has(s.id) && !removedAbove(s) && !retiring.has(s.id)).map((s) => ({ op: 'remove', serverId: s.id }));
	const lastRemoves: Op[] = saved.steps.filter((s) => retiring.has(s.id) && !removedAbove(s)).map((s) => ({ op: 'remove', serverId: s.id }));

	// IMM-3226: scopes. A kept step under a removed for-each goes to the top level before the remove (a rescue); a kept
	// step whose for-each differs moves after the creates. Each leaves its group in the same PATCH when it has one.
	const groupNow = new Map(saved.steps.map((s) => [s.id, s.group_id && !dropped.has(s.group_id) ? s.group_id : null]));
	const rescues: Op[] = [];
	const parentNow = new Map<string, string | null>();
	// IMM-3222: each step's yield on the server as the writes go, and what this plan wants of it.
	const yieldNow = new Map(saved.steps.map((s) => [s.id, s.yield ?? false]));
	const wantYield = (it: Item): boolean =>
		it.scope !== null &&
		(it.kind === 'step' ? it.node?.yield === true : it.kind === 'forEach' ? it.row.forEach?.yield === true : it.kind === 'join' ? it.row.joinYield === true : (serverOf(it.id)?.yield ?? false));
	for (const it of items) {
		const sid = keptId(it.id);
		if (!sid) continue;
		const p = byServerId.get(sid)!.parent_step_id ?? null;
		// IMM-3239: and one in a body that replace_body deletes.
		if (p !== null && (!kept.has(p) || toCall.has(p))) {
			const unyield = yieldNow.get(sid) === true;
			yieldNow.set(sid, false);
			rescues.push({ op: 'parent', stepId: it.id, parent: null, ...(byServerId.get(sid)!.group_id ? { ungroup: true as const } : {}), ...(unyield ? { yield: false } : {}) });
			groupNow.set(sid, null);
			parentNow.set(sid, null);
		} else parentNow.set(sid, p);
	}
	const depthOf = (scope: string | null): number => {
		let d = 0;
		for (let s = scope; s !== null; d++) s = items.find((x) => x.id === s)?.scope ?? null;
		return d;
	};
	const moving = items.filter((it) => {
		const sid = keptId(it.id);
		if (!sid) return false;
		const want = it.scope === null ? null : (keptId(it.scope) ?? `new:${it.scope}`);
		return parentNow.get(sid) !== want;
	});
	const parents: Op[] = moving
		.map((it, k) => ({ it, k, d: depthOf(it.scope) }))
		.sort((a, b) => a.d - b.d || a.k - b.k)
		.map(({ it }) => {
			const sid = keptId(it.id)!;
			const ungroup = groupNow.get(sid) !== null;
			groupNow.set(sid, null);
			const want = wantYield(it);
			const setYield = want !== yieldNow.get(sid);
			yieldNow.set(sid, want);
			return { op: 'parent', stepId: it.id, parent: it.scope, ...(ungroup ? { ungroup: true as const } : {}), ...(setYield ? { yield: want } : {}) };
		});
	// IMM-3226: the links a move to another scope cuts (all but an End or a step's link to itself), removed before it.
	const moved = new Set([...rescues, ...parents].map((o) => keptId((o as { stepId: string }).stepId)!));
	const cutLinks = saved.links.filter(
		(l) => kept.has(l.from_step_id) && l.to_step_id !== null && kept.has(l.to_step_id) && l.from_step_id !== l.to_step_id && (moved.has(l.from_step_id) || moved.has(l.to_step_id))
	);
	const cutIds = new Set(cutLinks.map((l) => l.id));
	const cuts: Op[] = cutLinks.map((l) => ({ op: 'unlink', linkId: l.id }));

	const patches: Patch[] = [];
	const creates: Op[] = [];
	// Writes that wait for an earlier one (IMM-3197): a created step's answers, and fields naming a new answer.
	const after: Patch[] = [];
	// IMM-3239: a for-each's call set while it still has body steps on the server, with replace_body.
	const replaces: Patch[] = [];
	// IMM-3226 (ADR 0006 3.6): to the body form, the call step is made at the top level carrying the call, then the
	// for-each's call is cleared, then the step moves into its scope: some step holds the call after every write.
	const callCreates: Op[] = [];
	const clears: Patch[] = [];
	const callParents: Op[] = [];
	const converting = new Set(items.filter((it) => it.kind === 'forEach' && it.row.forEach!.workflowId === null && serverOf(it.id)?.call_workflow_id).map((it) => it.id));
	const isCallStep = (id: string) => [...converting].some((r) => callKey(r) === id);
	// Each field's name as this plan saves it, for the list paths of the for-eaches after it (IMM-3191).
	const fieldNames = new Map<string, string>();
	const visible = visibleTo(flow.rows);
	const parentOfItem = (it: Item) => (it.scope === null ? {} : { parent: it.scope });
	// IMM-3222: a kept step whose yield differs from the server's patches it; one that moves scope set it in its move.
	const yieldPatch = (it: Item, body: Body) => {
		const sid = keptId(it.id);
		if (sid === undefined) return;
		const want = wantYield(it);
		if (want !== yieldNow.get(sid)) {
			body.yield = want;
			yieldNow.set(sid, want);
		}
	};

	for (const it of items) {
		const serverId = ids.steps.get(it.id);
		// IMM-3252: a switched step is made afresh; the step it replaces lends it what fits (conditions, descriptions).
		const replaced = switching.get(it.id);
		const before = serverId && !replaced ? byServerId.get(serverId) : undefined;
		const replacing = replaced ? { replaces: replaced.id } : {};
		if (it.kind === 'forEach') {
			// A for_each step (IMM-3191): its list, how many at once, and the workflow it calls with its mapping.
			const fe = it.row.forEach!;
			const want = forEachOf(flow, it.row, order, fieldNames, visible.get(it.id) ?? new Set());
			if ('problem' in want) return want;
			const name = fe.name.trim();
			// IMM-3227: a body form saves no mapping. One kept by Change (no workflow, no body yet) waits for the next pick.
			const feMap = fe.workflowId === null && bodyOf(fe).length > 0 ? {} : fe.inputMap;
			// IMM-3227: as a Workflow step's, the call form's mapping.
			const badMap = inputMapProblem(name, feMap);
			if (badMap) return { problem: badMap };
			if (!before) {
				const record = restore?.get(it.id);
				const body: Body & { name: string } = { name, kind: 'for_each', list_path: want.list_path, concurrency: fe.concurrency, ...(record?.kind === 'for_each' ? hiddenOf(record) : {}) };
				if (fe.workflowId) body.call_workflow_id = fe.workflowId;
				if (Object.keys(feMap).length > 0) body.input_map = feMap;
				// IMM-3228: a nested for-each that yields.
				if (wantYield(it)) body.yield = true;
				creates.push({ op: 'create', stepId: it.id, body, fieldNames: [], ...parentOfItem(it) });
				continue;
			}
			const body: Body = {};
			if (name !== before.name) body.name = name;
			if (want.list_path !== (before.list_path ?? '')) body.list_path = want.list_path;
			if (fe.concurrency !== (before.concurrency || 1)) body.concurrency = fe.concurrency;
			const call: Body = {};
			if (fe.workflowId !== (before.call_workflow_id ?? null)) call.call_workflow_id = fe.workflowId;
			if (!sameMap(feMap, before.input_map ?? {})) call.input_map = feMap;
			// IMM-3239: back to the call form, the call and the body's removal are one write (the server refuses both at once).
			// The body it expects is what the server holds less the steps this plan moves out first: a step someone else
			// added since this editor loaded makes it a 409, so it is never deleted unseen.
			if (toCall.has(before.id)) {
				const expect_body = saved.steps.filter((s) => s.parent_step_id === before.id && !kept.has(s.id)).map((s) => s.id);
				replaces.push({ op: 'patch', stepId: it.id, body: { ...call, call_workflow_id: fe.workflowId, replace_body: true, expect_body }, fieldNames: [] });
			}
			else if (fe.workflowId === null && before.call_workflow_id) {
				// To the body form: the call is cleared on its own, after the call step is made and before the body's creates.
				clears.push({ op: 'patch', stepId: it.id, body: call, fieldNames: [] });
			} else Object.assign(body, call);
			yieldPatch(it, body);
			if (Object.keys(body).length > 0) patches.push({ op: 'patch', stepId: it.id, body, fieldNames: [] });
			continue;
		}
		if (!it.node) {
			// A hidden join (IMM-3190): a name, the kind on create, and on a join (not a start) the group's rule (IMM-3193),
			// sent on create only when it is not the default.
			const name = names.get(it.id)!;
			const rule = it.kind === 'join' ? waitForOf(it.row) : 'all_succeed';
			if (!before) {
				// IMM-3228: a join that yields.
				creates.push({ op: 'create', stepId: it.id, body: { name, kind: 'join', ...(rule !== 'all_succeed' ? { join_rule: rule } : {}), ...(wantYield(it) ? { yield: true } : {}) }, fieldNames: [], ...parentOfItem(it) });
				continue;
			}
			const body: Body = {};
			if (name !== before.name) body.name = name;
			if (rule !== (before.join_rule ?? 'all_succeed')) body.join_rule = rule;
			yieldPatch(it, body);
			if (Object.keys(body).length > 0) patches.push({ op: 'patch', stepId: it.id, body, fieldNames: [] });
			continue;
		}
		const s = it.node;
		if (isWorkflowStep(s)) {
			// IMM-3226: a Workflow step (sub_workflow): its call, its mapping, and the callee answers it branches on (named
			// outcomes with no fields). No prompt: the server refuses one. The call may be null (none picked yet): saved so,
			// it blocks a run until one is.
			const out = outputOf({ ...s, outcomes: s.outcomes.filter((o) => o.label !== null).map((o) => ({ ...o, fields: [] })) }, before, ids);
			if ('problem' in out) return out;
			const name = s.title.trim();
			const callee = s.callWorkflowId ?? null;
			const map = s.inputMap ?? {};
			// IMM-3227: a mapping the server would refuse (cleanInputMap) pauses saving, saying which input.
			const badMap = inputMapProblem(name || UNTITLED, map);
			if (badMap) return { problem: badMap };
			if (!before) {
				const record = restore?.get(s.id);
				const back = record && kindOf(record) === 'sub_workflow' ? record : replaced;
				const body: Body & { name: string } = {
					name,
					kind: 'sub_workflow',
					...(callee ? { call_workflow_id: callee } : {}),
					...(Object.keys(map).length > 0 ? { input_map: map } : {}),
					...(out.answers.length > 0 ? { answers: back ? withConditions(out.answers, out.answerKeys, back, ids) : out.answers } : {})
				};
				const made: Op = { op: 'create', stepId: s.id, body, fieldNames: [], ...(out.answers.length > 0 ? { answerKeys: out.answerKeys } : {}), ...replacing };
				if (isCallStep(s.id)) {
					// IMM-3222 (ADR 0006 3.6): the call step is made at the top level, so it yields from its move into the body,
					// and the for-each keeps collecting the callee's output.
					callCreates.push(made);
					if (it.scope !== null) callParents.push({ op: 'parent', stepId: s.id, parent: it.scope, ...(wantYield(it) ? { yield: true } : {}) });
				} else creates.push({ ...made, ...(wantYield(it) ? { body: { ...body, yield: true } } : {}), ...parentOfItem(it) });
				continue;
			}
			const body: Body = {};
			if (name !== before.name) body.name = name;
			if (callee !== (before.call_workflow_id ?? null)) body.call_workflow_id = callee;
			if (!sameMap(map, before.input_map ?? {})) body.input_map = map;
			const answersChange = !sameAnswers(out.answers, before.answers);
			if (answersChange) body.answers = out.answers;
			yieldPatch(it, body);
			if (Object.keys(body).length > 0) patches.push({ op: 'patch', stepId: s.id, body, fieldNames: [], ...(answersChange ? { answerKeys: out.answerKeys } : {}) });
			continue;
		}
		if (isGate(s)) {
			// IMM-3230: an approval gate, written whole on create (the server needs its answers then) and patched where it differs.
			const gate = gateOf(s, before, ids);
			if ('problem' in gate) return gate;
			const out = gate.out;
			for (const [k, v] of out.names) fieldNames.set(k, v);
			const name = s.title.trim();
			if (!before) {
				// IMM-3201: a deleted gate brought back by undo takes back its answers' conditions.
				const record = restore?.get(s.id);
				const back = record && kindOf(record) === 'approval' ? record : replaced;
				const body: Body & { name: string } = {
					name,
					kind: 'approval',
					prompt: s.prompt,
					answers: back ? withConditions(out.answers, out.answerKeys, back, ids) : out.answers,
					...(out.fields.length > 0 ? { output_fields: out.fields } : {}),
					...(gate.show.length > 0 ? { show_outputs: gate.show } : {}),
					...(wantYield(it) ? { yield: true } : {})
				};
				creates.push({ op: 'create', stepId: s.id, body, fieldNames: out.names, answerKeys: out.answerKeys, ...parentOfItem(it), ...replacing });
				continue;
			}
			const body: Body = {};
			if (name !== before.name) body.name = name;
			if (s.prompt !== (before.prompt ?? '')) body.prompt = s.prompt;
			const answersChange = !sameAnswers(out.answers, before.answers);
			if (answersChange) body.answers = out.answers;
			if (!sameFields(out.fields, fieldsOf(before))) body.output_fields = out.fields;
			if (!sameList(gate.show, before.show_outputs ?? [])) body.show_outputs = gate.show;
			yieldPatch(it, body);
			// IMM-3234: as a prompt step's: no longer yielding before it promotes.
			if (body.output_fields && before.yield && !wantYield(it) && out.fields.some((f) => f.variable)) body.yield = false;
			if (Object.keys(body).length > 0) patches.push({ op: 'patch', stepId: s.id, body, fieldNames: out.names, ...(answersChange ? { answerKeys: out.answerKeys } : {}) });
			continue;
		}
		const out = outputOf(s, before, ids);
		if ('problem' in out) return out;
		for (const [k, v] of out.names) fieldNames.set(k, v);
		const name = s.title.trim();
		if (!before) {
			// IMM-3201: a deleted step brought back by undo takes back its hidden settings and its answers' conditions.
			const record = restore?.get(s.id);
			const back = record && kindOf(record) === 'prompt' ? record : undefined;
			const set = settingsBody(s, undefined, name);
			if ('problem' in set) return set;
			// IMM-3243: settings the step holds win over its deleted record's; a field it cleared is not sent.
			const hidden: Body = back ? hiddenOf(back) : {};
			if (s.settings) for (const k of ['skill', 'profile', 'memory_limit', 'memory_request', 'cpu_limit'] as const) delete hidden[k];
			const body: Body & { name: string } = {
				name,
				kind: 'prompt',
				prompt: s.prompt,
				...hidden,
				...set,
				...(wantYield(it) ? { yield: true } : {})
			};
			// A step is created with no answer ids (IMM-3195): with named outcomes, its answers and then its fields follow.
			if (out.answers.length === 0) {
				if (out.fields.length > 0) body.output_fields = out.fields;
				creates.push({ op: 'create', stepId: s.id, body, fieldNames: out.names, ...parentOfItem(it), ...replacing });
				continue;
			}
			creates.push({ op: 'create', stepId: s.id, body, fieldNames: [], ...parentOfItem(it), ...replacing });
			const conditions = back ?? replaced;
			const answers = conditions ? withConditions(out.answers, out.answerKeys, conditions, ids) : out.answers;
			after.push({ op: 'patch', stepId: s.id, body: { answers }, fieldNames: [], answerKeys: out.answerKeys });
			if (out.fields.length > 0) after.push({ op: 'patch', stepId: s.id, body: { output_fields: out.fields }, fieldNames: out.names, answerFor: out.pending });
			continue;
		}
		const set = settingsBody(s, before, name);
		if ('problem' in set) return set;
		const body: Body = { ...set };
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
		yieldPatch(it, body);
		// Fields naming a new answer wait for its id: a second patch after this one (IMM-3197).
		const split = fieldsChange && out.pending.length > 0;
		if (fieldsChange && !split) body.output_fields = out.fields;
		// IMM-3234: a split step giving up a variable gives it up in its first write (its saved fields, unpromoted where the
		// second write no longer promotes them), so a step taking it over in the same save is not refused.
		const stillPromoted = new Set(out.fields.filter((f) => f.variable).map((f) => f.name));
		const givenUp = (f: OutputField) => f.variable === true && !stillPromoted.has(f.name);
		if (split && left.some(givenUp)) body.output_fields = left.map((f) => (givenUp(f) ? (({ variable: _variable, ...g }) => g)(f) : f));
		// IMM-3234: a step leaving its body promotes only once it no longer yields, which its move would clear later.
		if (fieldsChange && before.yield && !wantYield(it) && out.fields.some((f) => f.variable)) body.yield = false;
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

	// Membership (IMM-3190): a group row's steps in its group, every other step in none. A step of a group being removed
	// is in none, as is one that left its group to move scope (IMM-3226). Leaving comes first, so a group never has
	// members in two scopes at once.
	const members: Op[] = [];
	for (const it of items) {
		const sid = keptId(it.id);
		const had = sid ? (groupNow.get(sid) ?? null) : null;
		const rowId = it.kind === 'step' && (isGroup(it.row) || rowGroup.has(it.row.id)) ? it.row.id : null;
		const same = rowId === null ? had === null : rowGroup.get(rowId) !== undefined && had === rowGroup.get(rowId);
		if (!same) members.push({ op: 'member', stepId: it.id, rowId });
	}
	members.sort((a, b) => Number((a as { rowId: string | null }).rowId !== null) - Number((b as { rowId: string | null }).rowId !== null));

	// The server's order once the removes and creates are done (a create appends), moved step by step into the flow's.
	const toEditor = new Map(items.flatMap((it) => (ids.steps.has(it.id) ? [[ids.steps.get(it.id)!, it.id] as const] : [])));
	const current = saved.steps.filter((s) => kept.has(s.id)).map((s) => toEditor.get(s.id)!);
	current.push(...[...callCreates, ...creates].map((c) => (c as Extract<Op, { op: 'create' }>).stepId));
	const moves: Op[] = [];
	items.forEach((it, i) => {
		if (current[i] === it.id) return;
		current.splice(current.indexOf(it.id), 1);
		current.splice(i, 0, it.id);
		moves.push({ op: 'move', stepId: it.id, position: i });
	});

	// Where each step's Any goes (IMM-3190): a row's exit (a plain step, a sequential group's last step, a parallel
	// group's join) to the next row's entries (its step, its first step, or every step of a parallel group); inside a
	// sequential group each step to the next; in a parallel group each step to the join, and a start to every step.
	// A for-each row is its own for_each step, keyed by the row id (IMM-3190). IMM-3226: within each scope; a scope's
	// last row is left unlinked (in a body, that ends the item).
	const entriesOf = (r: Row) => (r.forEach ? [r.id] : isParallel(r) ? r.steps.map((s) => s.id) : [r.steps[0].id]);
	const exitOf = (r: Row) => (r.forEach ? r.id : isParallel(r) ? joinKey(r.id) : r.steps[r.steps.length - 1].id);
	const want = new Map<string, string[]>();
	// IMM-3194: a Repeat's last step's until answer to the next row's entries (none: End), by the step's editor id.
	const untilWant = new Map<string, { outcome: string; to: string[] }>();
	// IMM-3237: a step's natural successor, and a target as the editor ids it links to (next: the natural one; End: none).
	const natural = new Map<string, string[]>();
	const toOf = (t: Then | undefined, stepId: string): string[] => (t === undefined || t === 'next' ? (natural.get(stepId) ?? []) : t === 'end' ? [] : [thenTarget(t)!]);
	for (const { rows } of scopes)
		rows.forEach((r, i) => {
			if (r.repeat) {
				// Each step to the next, and the last back to the first: every outcome but the until goes round again.
				r.steps.forEach((s, k) => want.set(s.id, [r.steps[(k + 1) % r.steps.length].id]));
				untilWant.set(r.steps[r.steps.length - 1].id, { outcome: untilOf(r)!.id, to: i + 1 < rows.length ? entriesOf(rows[i + 1]) : [] });
				return;
			}
			if (isParallel(r)) {
				if (i === 0) want.set(startKey(r.id), entriesOf(r));
				for (const s of r.steps) want.set(s.id, [joinKey(r.id)]);
			} else r.steps.slice(0, -1).forEach((s, k) => want.set(s.id, [r.steps[k + 1].id]));
			want.set(exitOf(r), i + 1 < rows.length ? entriesOf(rows[i + 1]) : []);
			// IMM-3237: a step's natural successor (its outcomes' `next`), and a plain row's own target for its Any.
			if (r.forEach || isParallel(r)) return;
			r.steps.forEach((s) => natural.set(s.id, want.get(s.id)!));
			if (r.steps.length === 1 && r.steps[0].then) want.set(r.steps[0].id, toOf(r.steps[0].then, r.steps[0].id));
		});

	// Each output changes only where it differs: an unlinked last exit (an End link there stays: it means the same),
	// links added to or removed from a split that keeps some, or the first target set (replacing the rest) and the others added.
	// IMM-3226: a link cut before a move is gone by now.
	const live = (l: WorkflowStepLink) => !cutIds.has(l.id) && kept.has(l.from_step_id) && (l.to_step_id === null || kept.has(l.to_step_id));
	const anyLinks = saved.links.filter((l) => l.answer_id === null && live(l));
	const anyLinks0 = saved.links.filter((l) => l.answer_id === null && !cutIds.has(l.id) && l.to_step_id !== null);
	const links: Op[] = [];
	for (const it of items) {
		const serverId = keptId(it.id);
		const from = serverId ? anyLinks.filter((l) => l.from_step_id === serverId) : [];
		const to = want.get(it.id) ?? [];
		if (to.length === 0) {
			for (const l of from) if (l.to_step_id !== null) links.push({ op: 'unlink', linkId: l.id });
			continue;
		}
		const targets = new Set(to.map(keptId));
		const have = new Set(from.map((l) => l.to_step_id));
		const extra = from.filter((l) => l.to_step_id === null || !targets.has(l.to_step_id));
		const missing = to.filter((id) => {
			const sid = keptId(id);
			return sid === undefined || !have.has(sid);
		});
		if (extra.length === 0 && missing.length === 0) continue;
		if (extra.length === from.length || have.has(null)) {
			to.forEach((id, k) => links.push(k === 0 ? { op: 'link', stepId: it.id, to: id } : { op: 'link', stepId: it.id, to: id, add: true }));
			continue;
		}
		for (const l of extra) links.push({ op: 'unlink', linkId: l.id });
		// IMM-3252: a link to a step being replaced goes before its replacement's is added, so a split never holds both
		// (an output holds at most 10 links); the old step still exists until then, so nothing dangles.
		if (serverId) for (const l of anyLinks0.filter((l) => l.from_step_id === serverId && retiring.has(l.to_step_id!))) links.push({ op: 'unlink', linkId: l.id });
		for (const id of missing) links.push({ op: 'link', stepId: it.id, to: id, add: true });
	}

	// Answer links. A Repeat's until (IMM-3194) always has its own; elsewhere (IMM-3237) an answer has its own links only
	// when it leads somewhere other than its step's Any. One already where it should be stays, even one that only says
	// what Any does (a classic workflow's), so a save with no edit writes nothing; one that differs is replaced whole (a
	// set replaces an output's links in one request); one no longer wanted goes. Answers of a parallel group's step or
	// a Repeat's (but the until) have none.
	const answerLinks = saved.links.filter((l) => l.answer_id !== null && live(l));
	const sameTo = (a: string[], b: string[]) => a.length === b.length && a.every((x) => b.includes(x));
	const holds = (have: WorkflowStepLink[], to: string[]) =>
		to.length === 0 ? have.length === 1 && have[0].to_step_id === null : have.length === to.length && to.every((id) => have.some((l) => l.to_step_id !== null && l.to_step_id === keptId(id)));
	const routing = new Set(everyRow.filter((r) => !r.forEach && !r.repeat && !isParallel(r)).flatMap((r) => r.steps.map((s) => s.id)));
	for (const it of items) {
		const serverId = keptId(it.id);
		const mine = serverId ? answerLinks.filter((l) => l.from_step_id === serverId) : [];
		// Outcome id to the editor ids its own links go to ([]: End).
		const own = new Map<string, string[]>();
		const u = untilWant.get(it.id);
		if (u) own.set(u.outcome, u.to);
		else if (it.node && routing.has(it.id)) {
			const any = want.get(it.id) ?? [];
			for (const o of it.node.outcomes) {
				if (o.label === null) continue;
				const to = toOf(o.then, it.id);
				const answer = ids.answers.get(o.id);
				const have = answer === undefined ? [] : mine.filter((l) => l.answer_id === answer);
				// Where Any goes already: no link of its own, though one saying the same stays.
				if (sameTo(to, any)) {
					if (have.length > 0 && holds(have, to)) own.set(o.id, to);
					continue;
				}
				own.set(o.id, to);
			}
		}
		const keep = new Set<string>();
		const writes: Op[] = [];
		for (const [outcome, to] of own) {
			const answer = ids.answers.get(outcome);
			const have = answer === undefined ? [] : mine.filter((l) => l.answer_id === answer);
			// Replaced by the first set below, or kept as they are: not unlinked first either way.
			for (const l of have) keep.add(l.id);
			if (holds(have, to)) continue;
			if (to.length === 0) writes.push({ op: 'link', stepId: it.id, to: null, answer: outcome });
			else to.forEach((id, k) => writes.push(k === 0 ? { op: 'link', stepId: it.id, to: id, answer: outcome } : { op: 'link', stepId: it.id, to: id, add: true, answer: outcome }));
		}
		for (const l of mine) if (!keep.has(l.id)) links.push({ op: 'unlink', linkId: l.id });
		links.push(...writes);
	}

	// IMM-3252: with a step being replaced, its remove comes after the links, and the moves after that: they place steps
	// as the server holds them once the old step is gone.
	const tail = lastRemoves.length > 0 ? [...links, ...lastRemoves, ...moves] : [...moves, ...links];
	// IMM-3261: each switch's replacement carries what a reload needs to finish it: its own writes, its scope by server id.
	const journalled = creates.map((c): Op => {
		const o = c as Extract<Op, { op: 'create' }>;
		if (o.op !== 'create' || !o.replaces) return c;
		const scope = o.parent === undefined ? undefined : ids.steps.get(o.parent);
		if (o.parent !== undefined && scope === undefined) return c;
		const { parent: _parent, ...rest } = o;
		const own: Op = scope === undefined ? rest : { ...rest, parent: scope };
		const record = byServerId.get(o.replaces);
		if (!record) return c;
		const retired = retires.flatMap((r) => (r.op === 'retire' && r.serverId === o.replaces && r.body.name !== undefined ? [r.body.name] : []))[0];
		return { ...o, switching: { from: o.replaces, name: record.name, ...(retired === undefined ? {} : { retired }), variables: fieldsOf(record).filter((f) => f.variable).map((f) => f.name), ops: [own, ...after.filter((a) => a.stepId === o.stepId)] } };
	});
	return {
		ops: [...cuts, ...rescues, ...removes, ...retires, ...replaces, ...ungroups, ...renameOrder(patches, saved, kept, ids, seen), ...callCreates, ...clears, ...journalled, ...after, ...parents, ...callParents, ...newGroups, ...members, ...tail]
	};
}

const MAX_STEP_NAME = 100;
const runes = (s: string) => Array.from(s).length;

/**
 * A hidden step's name (IMM-3190): the prefix, the group label and, from the second, ` <n>`, the label cut so the
 * whole fits the server's 100 characters whatever the number's length.
 */
export function hiddenName(prefix: string, label: string, n: number): string {
	const suffix = n === 1 ? '' : ` ${n}`;
	return prefix + cut(label, MAX_STEP_NAME - runes(prefix) - runes(suffix)) + suffix;
}

/**
 * The patches in an order the server takes (IMM-3189). Step names are unique
 * ignoring case, so a rename to a name another kept step still holds must wait
 * until that step gives it up. Patches go in flow order, each as soon as the
 * name it takes is free; what is left is a cycle (a swap, say), broken by first
 * giving one step a temporary name no step holds, which frees its old name.
 * Removed steps are gone by then, so their names are free.
 *
 * IMM-3234: variable names are unique across the workflow's steps too, so a patch whose fields promote a name another
 * kept step still promotes waits the same way, until that step's patch gives it up. A patch held back by a step name
 * that frees a variable writes its fields (and yield) first, so the step taking the variable over is not held behind
 * it. A cycle of variables (two steps swapping names) is broken by first writing one step's fields with the names it
 * takes left unpromoted, which frees the ones it gives up. A plan the server would refuse whatever the order (two
 * steps promoting one name) is written as it is, so the server says why. The in-between writes are not journalled: a
 * page that dies between them leaves a variable unpromoted until the next save (docs/workflows.md, Variables).
 */
function renameOrder(patches: Patch[], saved: Saved, kept: Set<string>, ids: Ids, wanted: Map<string, string>): Op[] {
	// Lower-cased name to the server step holding it, as the patches so far leave it.
	const held = new Map(saved.steps.filter((s) => kept.has(s.id)).map((s) => [s.name.toLowerCase(), s.id]));
	// IMM-3234: each variable name to the server step promoting it, as the patches so far leave it.
	const promotedBy = (fs: OutputField[] | undefined) => (fs ?? []).filter((f) => f.variable).map((f) => f.name);
	const vars = new Map(saved.steps.filter((s) => kept.has(s.id)).flatMap((s) => promotedBy(fieldsOf(s)).map((n) => [n, s.id] as const)));
	const blocked = (p: Patch, serverId: string) => promotedBy(p.body.output_fields).filter((n) => (vars.get(n) ?? serverId) !== serverId);
	const frees = (p: Patch, serverId: string) => !!p.body.output_fields && [...vars].some(([n, id]) => id === serverId && !promotedBy(p.body.output_fields).includes(n));
	const promote = (serverId: string, fields: OutputField[] | undefined) => {
		if (!fields) return;
		for (const [n, id] of [...vars]) if (id === serverId) vars.delete(n);
		for (const n of promotedBy(fields)) vars.set(n, serverId);
	};
	const fieldsPart = (b: Body): Body => ({ output_fields: b.output_fields, ...(b.yield !== undefined ? { yield: b.yield } : {}) });
	const unpromoted = new Set<string>();
	let rounds = 0;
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
		let wrote = false;
		for (const p of pending) {
			const serverId = ids.steps.get(p.stepId)!;
			const nameFree = p.body.name === undefined || free(p.body.name, serverId);
			const varsFree = blocked(p, serverId).length === 0;
			if (!nameFree && varsFree && frees(p, serverId)) {
				// IMM-3234: its fields first, freeing a variable; its name (and the rest) when the name is free.
				const { output_fields: _fields, yield: _yield, ...rest } = p.body;
				out.push({ op: 'patch', stepId: p.stepId, body: fieldsPart(p.body), fieldNames: p.fieldNames });
				promote(serverId, p.body.output_fields);
				wrote = true;
				left.push({ ...p, body: rest, fieldNames: [] });
				continue;
			}
			if (!nameFree || !varsFree) {
				left.push(p);
				continue;
			}
			if (p.body.name !== undefined) {
				rename(serverId, current.get(serverId)!, p.body.name);
				current.set(serverId, p.body.name);
			}
			promote(serverId, p.body.output_fields);
			out.push(p);
			wrote = true;
		}
		if (!wrote) {
			// IMM-3234: a cycle of variables: one step's fields go first with the names it takes not yet promoted, which
			// frees those it gives up (once a step); its whole patch follows when they are free.
			const sid = (p: Patch) => ids.steps.get(p.stepId)!;
			const v = left.find((p) => !unpromoted.has(p.stepId) && blocked(p, sid(p)).length > 0 && frees(p, sid(p)));
			if (v) {
				const wait = new Set(blocked(v, sid(v)));
				const fields = v.body.output_fields!.map((f) => (wait.has(f.name) ? (({ variable: _variable, ...g }) => g)(f) : f));
				unpromoted.add(v.stepId);
				out.push({ op: 'patch', stepId: v.stepId, body: fieldsPart({ ...v.body, output_fields: fields }), fieldNames: v.fieldNames });
				promote(sid(v), fields);
				pending = left;
				continue;
			}
			// A variable no order frees (two steps promoting one name): written as it is, so the server says why.
			const stuck = left.find((p) => blocked(p, sid(p)).length > 0 && (p.body.name === undefined || free(p.body.name, sid(p))));
			if (stuck || ++rounds > patches.length * 3) {
				out.push(...left);
				break;
			}
		}
		if (!wrote) {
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
/**
 * IMM-3230: each outcome's answer id once its step is written, by position: the server returns the answers in the
 * order they were sent. Matching by lowercased label could miss, as JS and Go lowercase differently; the label (which
 * the server trims) is only a check that the order held.
 */
function answerIdsOf(o: { body: Body; answerKeys?: string[] }, step: WorkflowStep, ids: Ids): void {
	const got = answersOf(step);
	o.answerKeys?.forEach((key, i) => {
		const answer = got[i];
		if (answer && answer.label === o.body.answers![i].label.trim()) ids.answers.set(key, answer.id);
	});
}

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

/** IMM-3239: a replace_body refused because the for-each's body on the server is not the one this editor loaded. */
export const BODY_CHANGED =
	'Someone else changed the steps inside this for-each since you opened the workflow, so nothing in it was deleted. Reload the page to see their change, then save again.';

const gone = (e: unknown) => e instanceof ApiError && e.status === 404;

/**
 * Runs a plan's writes in order, updating `saved` and `ids` after each, and
 * stops at the first failure with a SaveFailed in the person's words. A remove
 * of something already gone counts as done. With a journal, a patch's entry is
 * written before it, and a step's entry goes once its fields are written (IMM-3197).
 * A plan with group writes needs `groupsApi` (IMM-3190).
 */
export async function applyPlan(
	ops: Op[],
	saved: Saved,
	ids: Ids,
	stepsApi: WorkflowStepsRegistry,
	linksApi: WorkflowLinksRegistry,
	journal?: SaveJournal,
	groupsApi?: WorkflowGroupsRegistry,
	switches?: SwitchJournal,
	/** IMM-3261: false once the page that applies the plan is superseded; checked before each write. */
	current?: () => boolean
): Promise<void> {
	// IMM-3261: a plan with switches holds the switch lock for all of it, so a resume in another tab (which takes the
	// same lock) waits or skips while this switch is live, and never sees its entry half written. The plans a resume
	// itself applies have no `switching` and run under the lock the resume already holds.
	const lockId = switches?.workflowId;
	if (!switches || lockId === undefined || !ops.some((o) => o.op === 'create' && o.switching)) {
		return applyPlanLocked(ops, saved, ids, stepsApi, linksApi, journal, groupsApi, switches, current);
	}
	const ran = await withSwitchLock(lockId, switches, () => applyPlanLocked(ops, saved, ids, stepsApi, linksApi, journal, groupsApi, switches, current), { wait: current ?? (() => true) });
	if (!ran) throw new SaveFailed('Something went wrong. Please try again.');
}

async function applyPlanLocked(
	ops: Op[],
	saved: Saved,
	ids: Ids,
	stepsApi: WorkflowStepsRegistry,
	linksApi: WorkflowLinksRegistry,
	journal?: SaveJournal,
	groupsApi?: WorkflowGroupsRegistry,
	switches?: SwitchJournal,
	/** IMM-3261: false once the page that applies the plan is superseded; checked before each write. */
	current?: () => boolean
): Promise<void> {
	// IMM-3261: every switch of the plan is journalled before the plan's first write.
	const starting = ops.flatMap((o) => (o.op === 'create' && o.switching ? [o.switching] : []));
	if (switches && starting.length > 0) switches.write([...switches.read().filter((e) => !starting.some((m) => m.from === e.from)), ...starting]);
	const serverId = (stepId: string) => {
		const id = ids.steps.get(stepId);
		if (!id) throw new SaveFailed('Something went wrong. Please try again.');
		return id;
	};
	const replace = (step: WorkflowStep) => (saved.steps = saved.steps.map((s) => (s.id === step.id ? step : s)));
	// IMM-3226: a step's body goes, at any depth, as the server's cascade takes it, with the step itself when `withRoot`
	// (a remove); IMM-3239: without it for a replace_body.
	const dropBody = (root: string, withRoot: boolean) => {
		const gone = new Set([root]);
		for (let grew = true; grew; ) {
			grew = false;
			for (const s of saved.steps)
				if (!gone.has(s.id) && s.parent_step_id && gone.has(s.parent_step_id)) {
					gone.add(s.id);
					grew = true;
				}
		}
		if (!withRoot) gone.delete(root);
		saved.steps = saved.steps.filter((s) => !gone.has(s.id));
		for (const g of gone) journal?.clear(g);
		saved.links = saved.links.filter((l) => !gone.has(l.from_step_id) && (l.to_step_id === null || !gone.has(l.to_step_id)));
		for (const [k, v] of ids.steps) if (gone.has(v)) ids.steps.delete(k);
		for (const [k, v] of ids.retired ?? []) if (gone.has(v)) ids.retired!.delete(k);
	};
	for (const o of ops) {
		if (current && !current()) throw new SwitchSuperseded();
		try {
			switch (o.op) {
				case 'remove':
					try {
						await stepsApi.remove(o.serverId);
					} catch (e) {
						if (!gone(e)) throw e;
					}
					dropBody(o.serverId, true);
					// IMM-3261: the replaced step is gone, and its links moved before this write: the switch is done.
					if (switches) removeSwitches(switches, [o.serverId]);
					break;
				case 'retire': {
					const step = await stepsApi.patch(o.serverId, o.body);
					replace(step);
					break;
				}
				case 'create': {
					// IMM-3226: in a body, under its for-each's server id (made earlier in the plan when it is new).
					const step = await stepsApi.create(o.parent === undefined ? o.body : { ...o.body, parent_step_id: serverId(o.parent) });
					saved.steps = [...saved.steps, step];
					ids.steps.set(o.stepId, step.id);
					// IMM-3252: the editor id is the replacement's now; the step it replaces is remembered until it is removed.
					if (o.replaces) (ids.retired ??= new Map()).set(o.stepId, o.replaces);
					// IMM-3261: the replacement's server id goes in the journal now: a resume adopts that id and no other.
					if (o.replaces && switches) switches.write(switches.read().map((e) => (e.from === o.replaces ? { ...e, created: step.id } : e)));
					for (const [k, v] of o.fieldNames) ids.fields.set(k, v);
					// IMM-3230: a gate's answers, made with it.
					answerIdsOf(o, step, ids);
					break;
				}
				case 'patch': {
					if (o.journal) journal?.write(serverId(o.stepId), o.journal);
					const step = await stepsApi.patch(serverId(o.stepId), withAnswerIds(o, ids));
					replace(step);
					// IMM-3239: replace_body deleted the for-each's body on the server.
					if (o.body.replace_body) dropBody(step.id, false);
					// IMM-3194: an answer removed takes its links with it, as the server's cascade does.
					saved.links = saved.links.filter((l) => l.from_step_id !== step.id || l.answer_id === null || answersOf(step).some((a) => a.id === l.answer_id));
					if (o.body.output_fields) journal?.clear(step.id);
					for (const [k, v] of o.fieldNames) ids.fields.set(k, v);
					// Each outcome's answer id, new ones included (IMM-3197).
					answerIdsOf(o, step, ids);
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
					// IMM-3194: an answer's output, by the id its outcome has now; End is a null target.
					const answer = o.answer === undefined ? null : ids.answers.get(o.answer);
					if (answer === undefined) throw new SaveFailed('Something went wrong. Please try again.');
					const to = o.to === null ? null : serverId(o.to);
					// IMM-3190: an added target joins the output's links; otherwise the link replaces them.
					const link = o.add ? await linksApi.set(from, answer, to, true) : await linksApi.set(from, answer, to);
					saved.links = [...saved.links.filter((l) => o.add || !(l.from_step_id === from && l.answer_id === answer)), link];
					break;
				}
				case 'group': {
					if (!groupsApi) throw new SaveFailed('Something went wrong. Please try again.');
					const group = await groupsApi.create({ label: o.label });
					saved.groups = [...(saved.groups ?? []), group];
					ids.groups.set(o.rowId, group.id);
					break;
				}
				case 'ungroup':
					if (!groupsApi) throw new SaveFailed('Something went wrong. Please try again.');
					try {
						await groupsApi.remove(o.groupId);
					} catch (e) {
						if (!gone(e)) throw e;
					}
					// The server keeps the group's steps, in no group.
					saved.groups = (saved.groups ?? []).filter((g) => g.id !== o.groupId);
					saved.steps = saved.steps.map((s) => (s.group_id === o.groupId ? { ...s, group_id: null } : s));
					for (const [k, v] of ids.groups) if (v === o.groupId) ids.groups.delete(k);
					break;
				case 'member': {
					const group = o.rowId === null ? null : ids.groups.get(o.rowId);
					if (group === undefined) throw new SaveFailed('Something went wrong. Please try again.');
					replace(await stepsApi.patch(serverId(o.stepId), { group_id: group }));
					break;
				}
				case 'parent': {
					// IMM-3226: a move to another scope; the server drops the links it leaves across scopes, and so does `saved`.
					const step = await stepsApi.patch(serverId(o.stepId), {
						parent_step_id: o.parent === null ? null : serverId(o.parent),
						...(o.ungroup ? { group_id: null } : {}),
						...(o.yield !== undefined ? { yield: o.yield } : {})
					});
					replace(step);
					const scope = new Map(saved.steps.map((s) => [s.id, s.parent_step_id ?? null]));
					saved.links = saved.links.filter((l) => l.to_step_id === null || scope.get(l.from_step_id) === scope.get(l.to_step_id));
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
			// IMM-3239: someone else changed the for-each's body since this editor loaded it; nothing was deleted. Not
			// retried: the plan would send the same stale body, so the person reloads to see the change.
			if (o.op === 'patch' && o.body.replace_body && e instanceof ApiError && e.status === 409) throw new SaveFailed(BODY_CHANGED);
			throw new SaveFailed(
				o.op === 'link' || o.op === 'unlink' ? workflowLinkErrorText(e) : o.op === 'group' || o.op === 'ungroup' ? workflowGroupErrorText(e) : workflowStepErrorText(e)
			);
		}
	}
}

/** A page that was superseded by a newer load stops writing. */
export class SwitchSuperseded extends Error {
	constructor() {
		super('superseded');
	}
}

/** Removes the entries with these `from` ids, from what storage holds right now: an entry another tab added stays. */
export function removeSwitches(journal: SwitchJournal, froms: string[]): void {
	const now = journal.read();
	if (now.some((e) => froms.includes(e.from))) journal.write(now.filter((e) => !froms.includes(e.from)));
}

type CreateOp = Extract<Op, { op: 'create' }>;
type PatchOp = Extract<Op, { op: 'patch' }>;

type Shape = { answers: string[]; fields: string[] };
const answerShape = (list: { label: string; condition?: string | null }[] | undefined) => (list ?? []).map((a) => `${a.label.trim()}|${a.condition ?? ''}`);
const fieldShape = (list: OutputField[] | undefined) => (list ?? []).map((f) => `${f.name}|${f.label}|${f.type}|${f.description ?? ''}|${f.variable ? 1 : 0}`);

/** What the replacement holds after its create (index 0) and after each patch of the journal: its answers and its fields. */
function expectedShapes(e: SwitchEntry): Shape[] {
	const create = e.ops[0] as CreateOp;
	const shapes: Shape[] = [{ answers: answerShape(create.body.answers), fields: fieldShape(create.body.output_fields) }];
	for (const o of e.ops.slice(1)) {
		const last = shapes[shapes.length - 1];
		const body = (o as PatchOp).body;
		shapes.push({ answers: body.answers ? answerShape(body.answers) : last.answers, fields: body.output_fields ? fieldShape(body.output_fields) : last.fields });
	}
	return shapes;
}

/** The index of the expected shape the adopted replacement holds, or -1 when the person changed its answers or fields. */
function shapeAt(e: SwitchEntry, repl: WorkflowStep): number {
	const have = { answers: answerShape(answersOf(repl)), fields: fieldShape(fieldsOf(repl)) };
	const shapes = expectedShapes(e);
	for (let k = shapes.length - 1; k >= 0; k--) if (JSON.stringify(shapes[k]) === JSON.stringify(have)) return k;
	return -1;
}

/**
 * 'open': to finish. 'stale': never started, finished, or fixed by hand: dropped without a write. 'conflict': it started,
 * but a step the person made or changed is in the way (a replacement the journal does not expect, a step already holding
 * the replacement's name): dropped without a write, with the notice.
 */
function classify(e: SwitchEntry, steps: WorkflowStep[]): 'open' | 'stale' | 'conflict' {
	const old = steps.find((s) => s.id === e.from);
	const create = e.ops[0] as CreateOp;
	if (!old || create.body.kind === undefined || kindOf(old) === create.body.kind) return 'stale';
	// The old step still has the name it had, or exactly the name the retire gave it.
	if (old.name !== e.name && old.name !== e.retired) return 'stale';
	const name = create.body.name.toLowerCase();
	// The replacement is the step whose id the journal recorded, never one found by its name.
	const repl = e.created === undefined ? undefined : steps.find((s) => s.id === e.created);
	const unpromoted = e.variables.length > 0 && !fieldsOf(old).some((f) => f.variable && e.variables.includes(f.name));
	const started = old.name !== e.name || unpromoted;
	if (e.created !== undefined && !repl) return 'conflict';
	if (repl) {
		if (kindOf(repl) !== create.body.kind || repl.name.toLowerCase() !== name || shapeAt(e, repl) < 0) return 'conflict';
		return 'open';
	}
	if (steps.some((s) => s.id !== old.id && s.name.toLowerCase() === name)) return started ? 'conflict' : 'stale';
	return started ? 'open' : 'stale';
}

/** IMM-3261: the journalled switches to finish: see `classify`. */
export function openSwitches(entries: SwitchEntry[], steps: WorkflowStep[]): SwitchEntry[] {
	return entries.filter((e) => classify(e, steps) === 'open');
}

/** IMM-3261: the switches that started but meet a step the person made or changed: dropped, and said. */
export function conflictedSwitches(entries: SwitchEntry[], steps: WorkflowStep[]): SwitchEntry[] {
	return entries.filter((e) => classify(e, steps) === 'conflict');
}

/**
 * IMM-3261: finishes the switches openSwitches names, with the switch's own write order: retire the old step (as the
 * switch did), make the replacement (or find it, and do what it still lacks: its answers, its fields with the
 * variables), set its group, move every link and answer link to it, remove the old step, fix its position. Updates
 * `saved`; stops at the first failure with a SaveFailed. The replacement adopted is the one the journal recorded, and only
 * when its answers and fields are as the journal expects. With `switches`, the replacement's id is recorded as it is made
 * and an entry goes once its old step is removed; `current` going false stops the writes.
 */
export async function resumeSwitches(
	entries: SwitchEntry[],
	saved: Saved,
	stepsApi: WorkflowStepsRegistry,
	linksApi: WorkflowLinksRegistry,
	groupsApi?: WorkflowGroupsRegistry,
	switches?: SwitchJournal,
	current?: () => boolean
): Promise<void> {
	const ids: Ids = { steps: new Map(), fields: new Map(), answers: new Map(), groups: new Map() };
	for (const e of openSwitches(entries, saved.steps)) {
		if (current && !current()) throw new SwitchSuperseded();
		for (const s of saved.steps) {
			ids.steps.set(s.id, s.id);
			for (const a of answersOf(s)) ids.answers.set(a.id, a.id);
		}
		for (const g of saved.groups ?? []) ids.groups.set(g.id, g.id);
		const old = saved.steps.find((s) => s.id === e.from)!;
		const NEW = `switch:${e.from}`;
		const create = e.ops[0] as CreateOp;
		const want = create.body.name.toLowerCase();
		// Only the replacement the journal recorded is adopted; with none recorded the create never landed, and one is made.
		const repl = e.created === undefined ? undefined : saved.steps.find((s) => s.id === e.created);
		const have = repl ? shapeAt(e, repl) : -1;
		if (create.parent !== undefined) ids.steps.set(create.parent, create.parent);
		const ops: Op[] = [];
		const keyed = (o: CreateOp | PatchOp) => ({ ...o, stepId: NEW });
		if (!repl) {
			// The retire, as the switch wrote it: a name no step will take when the replacement's is the old one's, and no variables.
			const body: Body = {};
			const held = new Set(saved.steps.map((s) => s.name.toLowerCase()));
			if (old.name.toLowerCase() === want || slugOf(old.name) === slugOf(create.body.name)) {
				const slugs = new Set(saved.steps.map((s) => slugOf(s.name)));
				let name = hiddenName('Replaced: ', old.name, 1);
				for (let n = 2; held.has(name.toLowerCase()) || slugs.has(slugOf(name)); n++) name = hiddenName('Replaced: ', old.name, n);
				body.name = name;
			}
			if (fieldsOf(old).some((f) => f.variable)) body.output_fields = fieldsOf(old).map(({ variable: _variable, ...f }) => f);
			if (Object.keys(body).length > 0) ops.push({ op: 'retire', serverId: old.id, body });
			ops.push({ ...(keyed(create) as CreateOp), replaces: old.id });
		} else {
			ids.steps.set(NEW, repl.id);
			(ids.retired ??= new Map()).set(NEW, old.id);
			for (const [k, v] of create.fieldNames) ids.fields.set(k, v);
			if (create.answerKeys) answerIdsOf(create, repl, ids);
		}
		// What the replacement lacks of the writes after its create: answers, then the fields naming them.
		const answerKeys: string[] = (create.answerKeys ?? []).slice();
		let answerBody = create.body.answers;
		for (const [at, o] of e.ops.slice(1).entries()) {
			const patch = o as PatchOp;
			if (patch.answerKeys && patch.body.answers) {
				answerKeys.splice(0, answerKeys.length, ...patch.answerKeys);
				answerBody = patch.body.answers;
			}
			const done = repl !== undefined && at + 1 <= have;
			if (!done) ops.push(keyed(patch));
			else {
				if (patch.body.answers) answerIdsOf(patch, repl!, ids);
				for (const [k, v] of patch.fieldNames) ids.fields.set(k, v);
			}
		}
		// Its group, as the old step's.
		if (old.group_id && (saved.groups ?? []).some((g) => g.id === old.group_id) && repl?.group_id !== old.group_id) ops.push({ op: 'member', stepId: NEW, rowId: old.group_id });
		// Links: to the old step, then from it, onto the replacement, an answer's by its label.
		const keyOf = (answerId: string | null): string | undefined | null => {
			if (answerId === null) return null;
			const label = answersOf(old).find((a) => a.id === answerId)?.label.toLowerCase();
			const at = (answerBody ?? []).findIndex((a) => a.label.trim().toLowerCase() === label);
			return at < 0 ? undefined : answerKeys[at];
		};
		const into = new Map<string, WorkflowStepLink[]>();
		for (const l of saved.links) if (l.to_step_id === old.id && l.from_step_id !== old.id) into.set(`${l.from_step_id}|${l.answer_id ?? ''}`, [...(into.get(`${l.from_step_id}|${l.answer_id ?? ''}`) ?? []), l]);
		for (const hits of into.values()) {
			const { from_step_id: from, answer_id: answer } = hits[0];
			const output = saved.links.filter((l) => l.from_step_id === from && l.answer_id === answer);
			const at = answer === null ? {} : { answer };
			// One link in the output: a replace. A split: this one goes first, so it never holds both (at most 10).
			if (output.length === 1) ops.push({ op: 'link', stepId: from, to: NEW, ...at });
			else
				for (const l of hits) {
					ops.push({ op: 'unlink', linkId: l.id });
					// A partial split already linked this output to the replacement: no second link.
					if (!(repl && output.some((x) => x.to_step_id === repl.id))) ops.push({ op: 'link', stepId: from, to: NEW, add: true, ...at });
				}
		}
		const outputs = new Map<string | null, WorkflowStepLink[]>();
		for (const l of saved.links) if (l.from_step_id === old.id) outputs.set(l.answer_id, [...(outputs.get(l.answer_id) ?? []), l]);
		for (const [answer, ls] of outputs) {
			const key = keyOf(answer);
			if (key === undefined) continue;
			const to = ls.map((l) => (l.to_step_id === old.id ? NEW : l.to_step_id));
			const have = repl ? saved.links.filter((l) => l.from_step_id === repl.id && l.answer_id === (key === null ? null : (ids.answers.get(key) ?? '')) ) : [];
			const same = have.length === to.length && to.every((t) => have.some((l) => (l.to_step_id === repl?.id ? NEW : l.to_step_id) === t));
			if (same && have.length > 0) continue;
			to.forEach((t, k) => ops.push({ op: 'link', stepId: NEW, to: t, ...(k > 0 ? { add: true as const } : {}), ...(key === null ? {} : { answer: key }) }));
		}
		ops.push({ op: 'remove', serverId: old.id });
		// The replacement is last once made; it goes to where the old step was.
		const index = saved.steps.findIndex((s) => s.id === old.id);
		const others = saved.steps.filter((s) => s.id !== old.id);
		const now = repl ? others.findIndex((s) => s.id === repl.id) : others.length;
		if (now !== index) ops.push({ op: 'move', stepId: NEW, position: index });
		await applyPlan(ops, saved, ids, stepsApi, linksApi, undefined, groupsApi, switches, current);
	}
}

const CLAIM_TTL = 30_000;

/**
 * IMM-3261: runs `run` as the only holder of this workflow's switch lock: a switch's plan and a resume both take it.
 * Whoever holds it is the live owner of the journal's entries: nobody else resumes, adopts or drops one while it is held.
 * - With Web Locks (`navigator.locks`): the lock is held until `run` ends, and it goes with the tab if it dies.
 * - Without them: a claim (owner id and timestamp) in the journal. An unexpired claim by another owner means "live,
 *   leave it alone". A claim only outlasts a long plan if its owner keeps it fresh, so it is renewed every third of
 *   its life while `run` goes (a holder that dies stops renewing and its claim expires after CLAIM_TTL).
 * Without `wait` it is taken only if free: false, without running, when another page holds it. With `wait` (a plan, which
 * must run) it waits for the holder, and gives up (false) when `wait()` goes false or, for a claim, after a TTL has gone
 * by (any live holder has renewed since, so a claim that still blocks is not renewed and has expired by then).
 */
export async function withSwitchLock(workflowId: string, journal: SwitchJournal, run: () => Promise<void>, opts?: { wait: () => boolean }): Promise<boolean> {
	const locks = typeof navigator === 'undefined' ? undefined : navigator.locks;
	if (locks?.request) {
		return locks.request(`huddle-switch:${workflowId}`, opts ? {} : { ifAvailable: true }, async (lock) => {
			if (!lock) return false;
			if (opts && !opts.wait()) return false;
			await run();
			return true;
		});
	}
	const owner = `${Date.now().toString(36)}-${Math.random().toString(36).slice(2)}`;
	const started = Date.now();
	while (!journal.claim?.(owner, Date.now(), CLAIM_TTL)) {
		if (!opts || !journal.claim || !opts.wait() || Date.now() - started > CLAIM_TTL + 1000) return false;
		await new Promise((r) => setTimeout(r, 250));
	}
	const renew = setInterval(() => journal.claim?.(owner, Date.now(), CLAIM_TTL), CLAIM_TTL / 3);
	try {
		await run();
		return true;
	} finally {
		clearInterval(renew);
		journal.release?.(owner);
	}
}

/**
 * IMM-3261: what a load does with the switch journal. Entries that no longer fit are removed (only those, by `from`).
 * When some are open and the page can edit, they are finished under the lock, from a fresh read of the journal and the
 * server. Returns whether a notice is due: an entry is still open, or one was dropped for a step the person made or changed.
 */
export async function settleSwitches(
	workflowId: string,
	journal: SwitchJournal,
	apis: { steps: WorkflowStepsRegistry; links: WorkflowLinksRegistry; groups?: WorkflowGroupsRegistry },
	state: { steps: WorkflowStep[]; groups: WorkflowGroup[] | null; editable: boolean },
	current: () => boolean
): Promise<{ unfinished: boolean; attempted: boolean }> {
	// Dropping an entry is a write to the journal, so it only happens under the lock: an entry whose owner holds the lock
	// is live (its plan may not have written yet), and is neither resumed nor dropped here.
	const sort = (entries: SwitchEntry[], steps: WorkflowStep[]) => {
		const open = openSwitches(entries, steps);
		const conflicts = conflictedSwitches(entries, steps);
		if (current()) removeSwitches(journal, entries.filter((e) => !open.includes(e)).map((e) => e.from));
		return { open, conflicts };
	};
	const entries = journal.read();
	if (entries.length === 0) return { unfinished: false, attempted: false };
	const first = { open: openSwitches(entries, state.steps), conflicts: conflictedSwitches(entries, state.steps) };
	let unfinished = first.open.length > 0 || first.conflicts.length > 0;
	let attempted = false;
	try {
		const ran = await withSwitchLock(workflowId, journal, async () => {
			// Under the lock another page may have finished or changed it: the journal and the server are read again.
			const resume = first.open.length > 0 && state.editable && state.groups !== null;
			const [steps, links] = resume ? await Promise.all([apis.steps.list(), apis.links.list()]) : [state.steps, undefined];
			if (!current()) return;
			const now = sort(resume ? journal.read() : entries, steps);
			unfinished = now.conflicts.length > 0;
			if (now.open.length === 0) return;
			if (!resume || !links) {
				unfinished = true;
				return;
			}
			attempted = true;
			unfinished = true;
			await resumeSwitches(now.open, { steps: [...steps], links: [...links.links], groups: state.groups ?? [] }, apis.steps, apis.links, apis.groups, journal, current);
			if (!current()) return;
			removeSwitches(journal, now.open.map((e) => e.from));
			unfinished = now.conflicts.length > 0;
		});
		// Held by a live owner: left alone, and the notice stands while an entry looks open.
		if (!ran) attempted = false;
	} catch {
		// Left as it is, the journal kept: loaded as the server holds it, with the notice.
	}
	return { unfinished, attempted };
}
