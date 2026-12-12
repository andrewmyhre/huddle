import { bodyOf, isGate, modeOf, type Flow, type Row } from './flow';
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

export interface Overview {
	width: number;
	height: number;
	/** Containers first, then steps, so steps draw on top. */
	blocks: Block[];
	bands: BandBox[];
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
	return { width: OVERVIEW_WIDTH, height, blocks: [...placed.boxes, ...placed.steps], bands };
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
