import { bodyOf, modeOf, UNTITLED, type Flow, type Row } from './flow';
import { bandsOf } from './sections';

/**
 * IMM-3257: the navigator's Outline: an index of the workflow's sections and, under each, its groups and its for-each
 * and Repeat containers, nested as in the graph. Plain single-step rows are left out: the index is of the structure.
 */

export type OutlineKind = 'section' | 'group' | 'foreach' | 'repeat';

export interface OutlineItem {
	/** Unique in the outline: `section:<key>` or `row:<row id>`; the default section is `section:`. */
	id: string;
	kind: OutlineKind;
	label: string;
	/** Steps inside it, at any depth. */
	count: number;
	/** A section's palette name, drawn as the `--tone-<name>` token. */
	color?: string;
	/** The graph element it points at: a row's id, or a section's key. */
	rowId?: string;
	sectionKey?: string;
	children: OutlineItem[];
}

const SHOWN_STEPS = 2;

const title = (r: Row, i: number) => r.steps[i]?.title.trim() || UNTITLED;

/** "Plan, Build" for the first steps of a row, with an ellipsis when there are more. */
function firstSteps(steps: Row['steps']): string {
	const names = steps.slice(0, SHOWN_STEPS).map((s) => s.title.trim() || UNTITLED);
	return names.join(', ') + (steps.length > SHOWN_STEPS ? ', …' : '');
}

/** The steps a row holds, at any depth (a for-each's are in its body). */
export function stepCount(row: Row): number {
	return row.steps.length + (row.forEach ? bodyOf(row.forEach).reduce((n, r) => n + stepCount(r), 0) : 0);
}

/** The first step a row holds, in flow order, by title. */
function firstTitle(row: Row): string | null {
	if (row.steps.length > 0) return title(row, 0);
	for (const r of row.forEach ? bodyOf(row.forEach) : []) {
		const t = firstTitle(r);
		if (t) return t;
	}
	return null;
}

/** The outline item of a row, or null for a plain step. Containers nest their body's containers. */
function itemOf(row: Row): OutlineItem | null {
	const base = { id: `row:${row.id}`, rowId: row.id, count: stepCount(row) };
	if (row.forEach) {
		const first = firstTitle(row);
		return { ...base, kind: 'foreach', label: first ? `For each: ${first}` : 'For each', children: itemsOf(bodyOf(row.forEach)) };
	}
	if (row.repeat) return { ...base, kind: 'repeat', label: `Repeat: ${firstSteps(row.steps)}`, children: [] };
	if (row.steps.length >= 2) return { ...base, kind: 'group', label: `${modeOf(row) === 'parallel' ? 'Parallel' : 'Sequential'}: ${firstSteps(row.steps)}`, children: [] };
	return null;
}

function itemsOf(rows: Row[]): OutlineItem[] {
	const out: OutlineItem[] = [];
	for (const r of rows) {
		const item = itemOf(r);
		if (item) out.push(item);
	}
	return out;
}

/**
 * The outline: with no sections, the containers at the top; with sections, a heading per section (the rows above the first
 * are "Untitled"), each holding its containers.
 */
export function outlineOf(flow: Flow, sections: { key: string; name: string; color: string; first: string }[]): OutlineItem[] {
	const bands = bandsOf(flow, sections);
	if (bands.length === 0) return itemsOf(flow.rows);
	const out: OutlineItem[] = [];
	const section = (rows: Row[], head: Pick<OutlineItem, 'id' | 'label' | 'rowId'> & Partial<OutlineItem>) =>
		out.push({ kind: 'section', count: rows.reduce((n, r) => n + stepCount(r), 0), children: itemsOf(rows), ...head });
	const firstAt = bands[0].index;
	if (firstAt > 0) section(flow.rows.slice(0, firstAt), { id: 'section:', label: 'Untitled', rowId: flow.rows[0].id });
	bands.forEach((b, i) => {
		const end = bands[i + 1]?.index ?? flow.rows.length;
		section(flow.rows.slice(b.index, end), { id: `section:${b.section.key}`, label: b.section.name.trim() || 'Untitled section', color: b.section.color, sectionKey: b.section.key, rowId: b.rowId });
	});
	return out;
}

/** The items in tree order (a parent, then its children), as the scroll-spy and the keyboard walk them. */
export function flatten(items: OutlineItem[], open: (item: OutlineItem) => boolean = () => true): OutlineItem[] {
	const out: OutlineItem[] = [];
	const walk = (list: OutlineItem[]) => {
		for (const it of list) {
			out.push(it);
			if (open(it)) walk(it.children);
		}
	};
	walk(items);
	return out;
}
