import type { WorkflowSection, WorkflowSectionIn } from '$lib/api/workflows';
import { isParallel, type Flow, type Row } from './flow';
import { joinKey, startKey } from './serverFlow';

/**
 * IMM-3259: the editor's workflow sections (server IMM-3258, docs/workflows.md "Sections"). A section is a named,
 * coloured band over a run of top-level rows, from the row it starts at to the next section's. The steps above the first
 * section are, once there is any section, shown as an initial section (`shownBands`); naming or recolouring it makes it real. A draft starts at an editor key (see `entryKey`), so it follows its
 * step through edits and is mapped to the server's step id only when it is saved.
 */

/** The server's palette (sectionColors): each is drawn as the `--tone-<name>` token. */
export const SECTION_COLORS = ['gray', 'blue', 'green', 'amber', 'red', 'orange', 'purple', 'teal', 'pink'] as const;
export type SectionColor = (typeof SECTION_COLORS)[number];
export const MAX_SECTIONS = 50;
export const MAX_SECTION_NAME = 60;

export interface SectionDraft {
	/** The editor's own handle: the server id once saved, else made here. */
	key: string;
	/** The server's id, once saved; unset for a section not yet saved. */
	id?: string;
	name: string;
	color: string;
	/** The editor key of the step it starts at (`entryKey`, or a hidden step's key as loaded). */
	first: string;
}

/**
 * What the graph asks of the page for sections (IMM-3259); the page has none while the flow is read-only or a run is shown.
 * `add` starts a section at a top-level row; `addAtEnd` adds a step at the end and starts a section at it.
 */
export interface SectionOps {
	add: (rowId: string) => void;
	addAtEnd: () => void;
	rename: (key: string, name: string) => void;
	recolor: (key: string, color: string) => void;
	move: (key: string, rowId: string) => void;
	remove: (key: string) => void;
}

/** The key a top-level row's section starts at: a for-each's row id, a first parallel group's hidden start, else its first step. */
export function entryKey(row: Row, index: number): string {
	if (row.forEach) return row.id;
	if (isParallel(row) && index === 0) return startKey(row.id);
	return row.steps[0]?.id ?? row.id;
}

/** The index of the top-level row that holds a key (a step, a for-each, or a hidden start or join), or -1. */
export function rowIndexOf(flow: Flow, key: string): number {
	return flow.rows.findIndex((r) => r.id === key || startKey(r.id) === key || joinKey(r.id) === key || r.steps.some((s) => s.id === key));
}

/** A section placed on the graph: the draft and the top-level row it starts at. */
export interface Band {
	section: SectionDraft;
	rowId: string;
	index: number;
}

/** The sections that start at a row of the flow, in row order; one at a row already taken by an earlier section is left out. */
export function bandsOf(flow: Flow, sections: SectionDraft[]): Band[] {
	const out: Band[] = [];
	for (const section of sections) {
		const index = rowIndexOf(flow, section.first);
		if (index >= 0) out.push({ section, rowId: flow.rows[index].id, index });
	}
	out.sort((a, b) => a.index - b.index);
	return out.filter((b, i) => i === 0 || out[i - 1].index !== b.index);
}

/** The key of the initial section shown above the first real one: it is not a draft until it is named or recoloured. */
export const INITIAL_KEY = '__initial';

/** "Section N" for the lowest N no section has a name of. */
function lowestFree(names: Set<string>): string {
	let n = 1;
	while (names.has(`section ${n}`)) n++;
	return `Section ${n}`;
}

const namesOf = (sections: SectionDraft[]) => new Set(sections.map((s) => s.name.toLowerCase()));

/**
 * The bands as drawn: with no section none; with any, the rows above the first (when it does not start at the top) are
 * an initial section with a default name and colour (`INITIAL_KEY`), so the first section's label is always there.
 */
export function shownBands(flow: Flow, sections: SectionDraft[]): Band[] {
	const bands = bandsOf(flow, sections);
	if (bands.length === 0 || bands[0].index === 0) return bands;
	const section: SectionDraft = { key: INITIAL_KEY, name: lowestFree(namesOf(sections)), color: SECTION_COLORS[0], first: entryKey(flow.rows[0], 0) };
	return [{ section, rowId: flow.rows[0].id, index: 0 }, ...bands];
}

/** The band a row is in (the section it starts at or follows), or null in the unnamed default section above the first. */
export function bandAt(bands: Band[], index: number): Band | null {
	let found: Band | null = null;
	for (const b of bands) if (b.index <= index) found = b;
	return found;
}

/** The next palette colour after the last section's (blue for the first). */
function nextColor(sections: SectionDraft[], bands: Band[]): string {
	const last = bands.at(-1)?.section.color ?? sections.at(-1)?.color;
	const at = SECTION_COLORS.indexOf(last as SectionColor);
	return at < 0 ? 'blue' : SECTION_COLORS[(at + 1) % SECTION_COLORS.length];
}

let made = 0;
/** A key no section has. */
function freeKey(sections: SectionDraft[]): string {
	let key: string;
	do key = `section-${++made}`;
	while (sections.some((s) => s.key === key));
	return key;
}

/**
 * "Section N" for a section about to be added at a row: N counts the sections as shown after the add (the initial one
 * included), then goes up to the lowest name no section has (the initial one's default name too).
 */
function freeName(flow: Flow, sections: SectionDraft[], index: number): string {
	const bands = bandsOf(flow, sections);
	const initial = index > 0 && (bands[0]?.index ?? Infinity) > 0;
	const taken = namesOf(sections);
	const shown = bands.length + 1 + (initial ? 1 : 0);
	if (initial) taken.add(lowestFree(taken).toLowerCase());
	let n = shown;
	while (taken.has(`section ${n}`)) n++;
	return `Section ${n}`;
}

/** Why a section cannot start at this row, or null: one per row, at most MAX_SECTIONS. */
export function addProblem(flow: Flow, sections: SectionDraft[], rowId: string): string | null {
	const bands = bandsOf(flow, sections);
	if (flow.rows.findIndex((r) => r.id === rowId) < 0) return 'That step is not at the top level.';
	if (bands.some((b) => b.rowId === rowId)) return 'A section already starts here.';
	if (sections.length >= MAX_SECTIONS) return `A workflow takes at most ${MAX_SECTIONS} sections.`;
	return null;
}

/** A new section starting at a top-level row, with the next default name and colour; unchanged when it can't. */
export function addSection(flow: Flow, sections: SectionDraft[], rowId: string, name?: string, color?: string): SectionDraft[] {
	if (addProblem(flow, sections, rowId) !== null) return sections;
	const index = flow.rows.findIndex((r) => r.id === rowId);
	const first = entryKey(flow.rows[index], index);
	return [...sections, { key: freeKey(sections), name: name ?? freeName(flow, sections, index), color: color ?? nextColor(sections, bandsOf(flow, sections)), first }];
}

/** A section's name or colour changed; a blank or over-long name is not taken. */
export function updateSection(sections: SectionDraft[], key: string, change: Partial<Pick<SectionDraft, 'name' | 'color'>>): SectionDraft[] {
	const name = change.name === undefined ? undefined : change.name.trim();
	if (name !== undefined && (name === '' || Array.from(name).length > MAX_SECTION_NAME)) return sections;
	if (change.color !== undefined && !SECTION_COLORS.includes(change.color as SectionColor)) return sections;
	return sections.map((s) => (s.key === key ? { ...s, ...(name !== undefined ? { name } : {}), ...(change.color !== undefined ? { color: change.color } : {}) } : s));
}

/** A section moved to start at another top-level row (its boundary moves); unchanged when another section starts there. */
export function moveSection(flow: Flow, sections: SectionDraft[], key: string, rowId: string): SectionDraft[] {
	const index = flow.rows.findIndex((r) => r.id === rowId);
	if (index < 0 || bandsOf(flow, sections).some((b) => b.rowId === rowId && b.section.key !== key)) return sections;
	const first = entryKey(flow.rows[index], index);
	return sections.map((s) => (s.key === key ? { ...s, first } : s));
}

/** A section deleted: its steps join the section above (or the default). */
export const removeSection = (sections: SectionDraft[], key: string): SectionDraft[] => sections.filter((s) => s.key !== key);

/**
 * The server's rule for the first step going (sectionMoves, IMM-3258), applied to the drafts after an edit: a section
 * whose row has left the top level (deleted, or moved into a body) moves to the next top-level row that is still there,
 * by the order before the edit; with none, or one that already starts a section, it is dropped.
 */
export function settleSections(sections: SectionDraft[], before: Flow, after: Flow): SectionDraft[] {
	if (sections.length === 0 || before === after) return sections;
	let out = sections;
	for (const section of bandsOf(before, sections).map((b) => b.section)) {
		if (rowIndexOf(after, section.first) >= 0) continue;
		const from = rowIndexOf(before, section.first);
		const next = before.rows.slice(from + 1).find((r) => rowIndexOf(after, entryKey(r, before.rows.indexOf(r))) >= 0);
		const to = next ? rowIndexOf(after, entryKey(next, before.rows.indexOf(next))) : -1;
		const taken = to >= 0 && out.some((s) => s.key !== section.key && rowIndexOf(after, s.first) === to);
		out = to < 0 || taken ? out.filter((s) => s.key !== section.key) : out.map((s) => (s.key === section.key ? { ...s, first: entryKey(after.rows[to], to) } : s));
	}
	// A draft whose row was never in the flow before (loaded before the rows) goes too.
	const kept = out.filter((s) => rowIndexOf(after, s.first) >= 0);
	return kept.length === out.length ? out : kept;
}

/** The top-level row a step was dropped into a row of its own, in the flow after its move: its single-step row, or null (it joined a group or a body). */
export function placedRow(after: Flow, stepId: string): string | null {
	return after.rows.find((r) => !r.forEach && r.steps.length === 1 && r.steps[0].id === stepId)?.id ?? null;
}

/**
 * IMM-3277: the drafts after a step or row was dropped at a top-level place. A section owns the rows from its first to the
 * next section's, so the owners are worked out by position: a row not moved keeps its section; the moved row (`placed`, a
 * row of `after`) joins `section` (the section whose first row it now precedes, a drop below that label; INITIAL_KEY
 * for the unnamed top), else the section of the row above it (the row below, at the very top). Each section then starts
 * at the first row it owns: a section whose first row moved away starts at its next row, and one left with no rows is removed
 * (not handed on to the next section, as when its first step is deleted, which for a section with no rows left comes to the
 * same). A move that does not change the rows' order keeps the owners, unless a `section` is named (a drop at either side of a label names one, so the row can change section where it stands). Nothing moved: unchanged.
 */
export function settleMove(sections: SectionDraft[], before: Flow, after: Flow, placed: string | null, section?: string): SectionDraft[] {
	if (sections.length === 0 || (before === after && section === undefined)) return sections;
	const bands = bandsOf(before, sections);
	const ownerOf = (index: number): string | null => {
		const b = bands.filter((x) => x.index <= index).at(-1);
		return b ? b.section.key : null;
	};
	const owners = new Map<string, string | null>(before.rows.map((r, i) => [r.id, ownerOf(i)]));
	const sameOrder = before.rows.length === after.rows.length && before.rows.every((r, i) => r.id === after.rows[i].id);
	const mine: (string | null)[] = [];
	after.rows.forEach((r, i) => {
		if (r.id === placed && section !== undefined) mine.push(section === INITIAL_KEY ? null : section);
		else if (r.id === placed && !sameOrder) {
			const next = after.rows[i + 1];
			mine.push(i > 0 ? mine[i - 1] : next ? (owners.get(next.id) ?? null) : null);
		} else mine.push(owners.has(r.id) ? owners.get(r.id)! : (mine[i - 1] ?? null));
	});
	let changed = false;
	const out: SectionDraft[] = [];
	for (const s of sections) {
		const at = mine.indexOf(s.key);
		if (at < 0) {
			changed = true;
			continue;
		}
		const first = entryKey(after.rows[at], at);
		if (rowIndexOf(after, s.first) === at) out.push(s);
		else {
			changed = true;
			out.push({ ...s, first });
		}
	}
	return changed ? out : sections;
}

/** The sections as the editor draws them, from the workflow read: each starts at the editor key of its server step. */
export function fromServerSections(list: WorkflowSection[] | null | undefined, ids: Map<string, string>): SectionDraft[] {
	const editorOf = new Map<string, string>();
	// A server step can have more than one editor key (its own id, and the hidden start or join key of a group it opens:
	// `startKey`/`joinKey`, which contain a colon). A section starts at the step itself, so a plain key wins; a colon key
	// is used only when the step has no plain one.
	const hidden = (editor: string) => editor.includes(':');
	for (const [editor, server] of ids) if (!editorOf.has(server) || (hidden(editorOf.get(server)!) && !hidden(editor))) editorOf.set(server, editor);
	return (list ?? []).map((s) => ({ key: s.id, id: s.id, name: s.name, color: s.color, first: editorOf.get(s.first_step_id) ?? s.first_step_id }));
}

/**
 * The sections as a workflow PATCH sends them, in row order, each at its row's entry step (`ids`: editor key to server id).
 * `complete` is false when a section's step is not on the server yet: it waits for the steps. `known` are the ids the server
 * holds: a draft whose id it no longer has (undo brought it back) is sent as a new section.
 */
export function toServerSections(flow: Flow, sections: SectionDraft[], ids: Map<string, string>, known: Set<string> = new Set()): { list: WorkflowSectionIn[]; keys: string[]; complete: boolean } {
	let complete = true;
	const list: WorkflowSectionIn[] = [];
	const keys: string[] = [];
	for (const b of bandsOf(flow, sections)) {
		const first = ids.get(entryKey(flow.rows[b.index], b.index)) ?? ids.get(b.section.first);
		if (first === undefined) {
			complete = false;
			continue;
		}
		keys.push(b.section.key);
		list.push({ ...(b.section.id !== undefined && known.has(b.section.id) ? { id: b.section.id } : {}), name: b.section.name, color: b.section.color, first_step_id: first });
	}
	return { list, keys, complete };
}

/** Whether the list to send is the one the server holds (so a save writes nothing). */
export function sameSections(a: WorkflowSectionIn[], b: WorkflowSection[]): boolean {
	return a.length === b.length && a.every((x, i) => x.id === b[i].id && x.name === b[i].name && x.color === b[i].color && x.first_step_id === b[i].first_step_id);
}
