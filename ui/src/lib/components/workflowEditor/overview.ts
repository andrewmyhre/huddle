import { allRows, bodyOf, isGate, modeOf, rowsIn, type Flow, type Row, type Scope } from './flow';
import { branches, fallsThrough } from './branches';
import { shownBands, type SectionDraft } from './sections';

/**
 * IMM-3260: the navigator's Overview: a minimap of the whole graph. The layout is worked out from the flow in abstract
 * units (the minimap scales it to its width): rows in the graph's vertical order, a parallel group's steps side by side,
 * a sequential group's or a Repeat's stacked, a for-each's body indented inside its box, sections as full-width bands.
 */

export const OVERVIEW_WIDTH = 100;
const STEP_H = 8;
const GAP = 3;
const PAD = 2;
const INDENT = 5;

export type BlockKind = 'step' | 'gate' | 'group' | 'foreach' | 'repeat';

export interface Block {
	kind: BlockKind;
	x: number;
	y: number;
	w: number;
	h: number;
	/** The step a `step` or `gate` block is. */
	stepId?: string;
	rowId?: string;
}

export interface BandBox {
	key: string;
	color: string;
	y: number;
	h: number;
}

/** IMM-3267: a connection drawn as a thin polyline between blocks. */
export type LineKind = 'main' | 'split' | 'join' | 'foreach' | 'route';

export interface Line {
	kind: LineKind;
	points: [number, number][];
}

export interface Overview {
	width: number;
	height: number;
	/** Containers first, then steps, so steps draw on top. */
	blocks: Block[];
	bands: BandBox[];
	/** IMM-3267: the connections between the blocks, in the same units. */
	lines: Line[];
	/** IMM-3267: true when the units are the graph's own pixels (measured), false for the model's abstract layout. */
	measured: boolean;
}

interface Placed {
	boxes: Block[];
	steps: Block[];
	height: number;
}

/** One row at `x`, `y` within `w`. */
function place(row: Row, x: number, y: number, w: number): Placed {
	const boxes: Block[] = [];
	const steps: Block[] = [];
	const stepBlock = (s: Row['steps'][number], sx: number, sy: number, sw: number): Block => ({ kind: isGate(s) ? 'gate' : 'step', x: sx, y: sy, w: sw, h: STEP_H, stepId: s.id, rowId: row.id });

	if (row.forEach) {
		const body = bodyOf(row.forEach);
		const inner = placeRows(body, x + INDENT, y + PAD, w - 2 * INDENT);
		const innerH = body.length === 0 ? STEP_H : inner.height;
		const height = innerH + 2 * PAD;
		boxes.push({ kind: 'foreach', x, y, w, h: height, rowId: row.id }, ...inner.boxes);
		return { boxes, steps: inner.steps, height };
	}
	if (row.steps.length <= 1) {
		const s = row.steps[0];
		if (s) steps.push(stepBlock(s, x, y, w));
		return { boxes, steps, height: STEP_H };
	}
	const iw = w - 2 * PAD;
	if (row.repeat || modeOf(row) === 'sequential') {
		row.steps.forEach((s, i) => steps.push(stepBlock(s, x + PAD, y + PAD + i * (STEP_H + GAP), iw)));
		const height = row.steps.length * STEP_H + (row.steps.length - 1) * GAP + 2 * PAD;
		boxes.push({ kind: row.repeat ? 'repeat' : 'group', x, y, w, h: height, rowId: row.id });
		return { boxes, steps, height };
	}
	const n = row.steps.length;
	const sw = (iw - (n - 1) * GAP) / n;
	row.steps.forEach((s, i) => steps.push(stepBlock(s, x + PAD + i * (sw + GAP), y + PAD, sw)));
	boxes.push({ kind: 'group', x, y, w, h: STEP_H + 2 * PAD, rowId: row.id });
	return { boxes, steps, height: STEP_H + 2 * PAD };
}

/** Rows stacked from `y`, with a gap between. `tops` gets each row's top. */
function placeRows(rows: Row[], x: number, y: number, w: number, tops?: number[]): Placed {
	const boxes: Block[] = [];
	const steps: Block[] = [];
	let at = y;
	rows.forEach((r, i) => {
		tops?.push(at);
		const p = place(r, x, at, w);
		boxes.push(...p.boxes);
		steps.push(...p.steps);
		at += p.height + (i < rows.length - 1 ? GAP : 0);
	});
	return { boxes, steps, height: rows.length === 0 ? 0 : at - y };
}

export function overviewOf(flow: Flow, sections: SectionDraft[]): Overview {
	const tops: number[] = [];
	const placed = placeRows(flow.rows, PAD, PAD, OVERVIEW_WIDTH - 2 * PAD, tops);
	const height = Math.max(placed.height + 2 * PAD, STEP_H);
	const bands: BandBox[] = [];
	const bs = shownBands(flow, sections);
	bs.forEach((b, i) => {
		const start = i === 0 ? 0 : tops[b.index] - GAP / 2;
		const next = bs[i + 1];
		const end = next ? tops[next.index] - GAP / 2 : height;
		bands.push({ key: b.section.key, color: b.section.color, y: start, h: end - start });
	});
	const blocks = [...placed.boxes, ...placed.steps];
	const { rows, steps } = rectsOf(blocks);
	return { width: OVERVIEW_WIDTH, height, blocks, bands, lines: connectionsOf(flow, rows, steps, 1.5), measured: false };
}

/** IMM-3267: what the real graph measures to, in the scroll content's pixels (see measureGraph). */
export interface Measured {
	/** The scroll content's size (scrollWidth, scrollHeight). */
	width: number;
	height: number;
	rows: Record<string, Rect>;
	steps: Record<string, Rect>;
}

/**
 * IMM-3267: the graph's rows (`[data-row-id]`) and cards (`[data-step-id]`) as rectangles relative to the scroll content
 * (so independent of the scroll position), or null when there is no layout to read (jsdom, before first layout).
 */
export function measureGraph(root: HTMLElement): Measured | null {
	const width = root.scrollWidth;
	const height = root.scrollHeight;
	if (!(width > 0) || !(height > 0)) return null;
	const o = root.getBoundingClientRect();
	const rel = (el: Element): Rect => {
		const r = el.getBoundingClientRect();
		return { x: r.left - o.left + root.scrollLeft, y: r.top - o.top + root.scrollTop, w: r.width, h: r.height };
	};
	const rows: Record<string, Rect> = {};
	const steps: Record<string, Rect> = {};
	for (const el of Array.from(root.querySelectorAll<HTMLElement>('[data-row-id]'))) {
		const r = rel(el);
		if (r.w > 0 && r.h > 0) rows[el.dataset.rowId!] = r;
	}
	for (const el of Array.from(root.querySelectorAll<HTMLElement>('[data-step-id]'))) {
		const r = rel(el);
		if (r.w > 0 && r.h > 0) steps[el.dataset.stepId!] = r;
	}
	return Object.keys(rows).length === 0 || Object.keys(steps).length === 0 ? null : { width, height, rows, steps };
}

/** IMM-3267: the overview of a measured graph: the graph's own proportions, in its pixels (the minimap scales it uniformly). */
export function measuredOverview(flow: Flow, sections: SectionDraft[], m: Measured): Overview {
	const boxes: Block[] = [];
	const stepBlocks: Block[] = [];
	for (const row of allRows(flow.rows)) {
		const r = m.rows[row.id];
		if (r && (row.forEach || row.repeat || row.steps.length > 1)) {
			boxes.push({ kind: row.forEach ? 'foreach' : row.repeat ? 'repeat' : 'group', ...r, rowId: row.id });
		}
		for (const s of row.steps) {
			const c = m.steps[s.id];
			if (c) stepBlocks.push({ kind: isGate(s) ? 'gate' : 'step', ...c, stepId: s.id, rowId: row.id });
		}
	}
	const rows = new Map(Object.entries(m.rows));
	const steps = new Map(Object.entries(m.steps));
	const bands: BandBox[] = [];
	const bs = shownBands(flow, sections);
	const startOf = (i: number): number => {
		if (i === 0) return 0;
		const here = flow.rows[bs[i].index];
		const prev = flow.rows[bs[i].index - 1];
		const a = here && m.rows[here.id];
		const b = prev && m.rows[prev.id];
		if (!a) return 0;
		return b ? (b.y + b.h + a.y) / 2 : a.y;
	};
	bs.forEach((b, i) => {
		const start = startOf(i);
		const end = i + 1 < bs.length ? startOf(i + 1) : m.height;
		bands.push({ key: b.section.key, color: b.section.color, y: start, h: Math.max(0, end - start) });
	});
	return { width: m.width, height: m.height, blocks: [...boxes, ...stepBlocks], bands, lines: connectionsOf(flow, rows, steps, 8), measured: true };
}

/** IMM-3267: each row's rectangle (its box, else its one step) and each step's, from the placed blocks. */
export function rectsOf(blocks: Block[]): { rows: Map<string, Rect>; steps: Map<string, Rect> } {
	const rows = new Map<string, Rect>();
	const steps = new Map<string, Rect>();
	for (const b of blocks) {
		const r = { x: b.x, y: b.y, w: b.w, h: b.h };
		if (b.stepId) {
			steps.set(b.stepId, r);
			if (b.rowId && !rows.has(b.rowId)) rows.set(b.rowId, r);
		} else if (b.rowId) rows.set(b.rowId, r);
	}
	return { rows, steps };
}

/** IMM-3267: scales a size by one factor for both axes, fitting `width` and, when `maxHeight` is given, optionally the height too. */
export function uniformScale(o: Pick<Overview, 'width' | 'height'>, availWidth: number, maxHeight?: number): number {
	if (!(availWidth > 0) || !(o.width > 0) || !(o.height > 0)) return 0;
	const byWidth = availWidth / o.width;
	return maxHeight === undefined ? byWidth : Math.min(byWidth, maxHeight / o.height);
}

const topOf = (r: Rect): [number, number] => [r.x + r.w / 2, r.y];
const bottomOf = (r: Rect): [number, number] => [r.x + r.w / 2, r.y + r.h];

/** A straight line when the ends are in line, else an elbow: down, across at the middle, down. */
export function elbow(a: [number, number], b: [number, number]): [number, number][] {
	if (Math.abs(a[0] - b[0]) < 0.5) return [a, b];
	const my = (a[1] + b[1]) / 2;
	return [a, [a[0], my], [b[0], my], b];
}

/**
 * IMM-3267: the connections between blocks as polylines, by the graph's own rules: the line into a row is drawn only when
 * the row before it falls through (fallsThrough); a parallel group splits to its steps and joins back; a sequential group
 * or a Repeat chains its steps; a for-each runs into its first body row and out of the last; routed outputs (branches)
 * run from the step out to the right (forward, End) or left (back) of their scope, in a lane `lane` apart, and back in.
 */
export function connectionsOf(flow: Flow, rows: Map<string, Rect>, steps: Map<string, Rect>, lane: number): Line[] {
	const out: Line[] = [];
	const chain = (list: Row[]) => {
		list.forEach((row, i) => {
			const r = rows.get(row.id);
			if (!r) return;
			const prev = list[i - 1];
			const pr = prev && rows.get(prev.id);
			if (pr && fallsThrough(prev)) out.push({ kind: 'main', points: elbow(bottomOf(pr), topOf(r)) });
			if (row.forEach) {
				const body = bodyOf(row.forEach);
				const first = body[0] && rows.get(body[0].id);
				const last = body[body.length - 1] && rows.get(body[body.length - 1].id);
				if (first) out.push({ kind: 'foreach', points: elbow(topOf(r), topOf(first)) });
				if (last) out.push({ kind: 'foreach', points: elbow(bottomOf(last), bottomOf(r)) });
				chain(body);
				return;
			}
			const cards = row.steps.map((s) => steps.get(s.id)).filter((c): c is Rect => !!c);
			if (row.steps.length <= 1 || cards.length !== row.steps.length) return;
			if (row.repeat || modeOf(row) === 'sequential') {
				for (let k = 1; k < cards.length; k++) out.push({ kind: 'main', points: elbow(bottomOf(cards[k - 1]), topOf(cards[k])) });
			} else {
				for (const c of cards) {
					out.push({ kind: 'split', points: elbow(topOf(r), topOf(c)) });
					out.push({ kind: 'join', points: elbow(bottomOf(c), bottomOf(r)) });
				}
			}
		});
	};
	chain(flow.rows);

	const scopeBox = (scope: Scope): { left: number; right: number; bottom: number } | null => {
		const rs = (rowsIn(flow.rows, scope) ?? []).map((r) => rows.get(r.id)).filter((r): r is Rect => !!r);
		if (rs.length === 0) return null;
		return { left: Math.min(...rs.map((r) => r.x)), right: Math.max(...rs.map((r) => r.x + r.w)), bottom: Math.max(...rs.map((r) => r.y + r.h)) };
	};
	for (const b of branches(flow)) {
		const from = steps.get(b.stepId);
		const box = scopeBox(b.scope);
		if (!from || !box) continue;
		const sy = from.y + from.h / 2;
		const out_ = b.side === 'left' ? Math.min(box.left, from.x) - lane * (b.lane + 1) : Math.max(box.right, from.x + from.w) + lane * (b.lane + 1);
		const start: [number, number] = [b.side === 'left' ? from.x : from.x + from.w, sy];
		if (b.kind === 'end') {
			const ey = box.bottom + lane;
			out.push({ kind: 'route', points: [start, [out_, sy], [out_, ey]] });
			continue;
		}
		const t = b.targetRow ? rows.get(b.targetRow) : undefined;
		if (!t) continue;
		const ty = t.y + t.h / 2;
		const end: [number, number] = [b.side === 'left' ? t.x : t.x + t.w, ty];
		out.push({ kind: 'route', points: [start, [out_, sy], [out_, ty], end] });
	}
	return out;
}

export interface Viewport {
	scrollTop: number;
	scrollLeft: number;
	clientWidth: number;
	clientHeight: number;
	scrollWidth: number;
	scrollHeight: number;
}

export interface Rect {
	x: number;
	y: number;
	w: number;
	h: number;
}

const clamp = (v: number, lo: number, hi: number) => Math.min(Math.max(v, lo), Math.max(lo, hi));

/** The visible part of the scroller as a rectangle in the overview's units (the whole of an axis that does not scroll). */
export function viewportRect(v: Viewport, o: Pick<Overview, 'width' | 'height'>): Rect {
	const fx = v.scrollWidth > 0 ? Math.min(1, v.clientWidth / v.scrollWidth) : 1;
	const fy = v.scrollHeight > 0 ? Math.min(1, v.clientHeight / v.scrollHeight) : 1;
	const x = v.scrollWidth > 0 ? (v.scrollLeft / v.scrollWidth) * o.width : 0;
	const y = v.scrollHeight > 0 ? (v.scrollTop / v.scrollHeight) * o.height : 0;
	return { x: clamp(x, 0, o.width * (1 - fx)), y: clamp(y, 0, o.height * (1 - fy)), w: o.width * fx, h: o.height * fy };
}

/** Where to scroll so a point of the overview (as 0-1 fractions of its width and height) is at the middle of the view. */
export function scrollFor(fx: number, fy: number, v: Viewport): { left: number; top: number } {
	return {
		left: clamp(fx * v.scrollWidth - v.clientWidth / 2, 0, v.scrollWidth - v.clientWidth),
		top: clamp(fy * v.scrollHeight - v.clientHeight / 2, 0, v.scrollHeight - v.clientHeight)
	};
}
