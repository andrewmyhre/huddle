import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';

/**
 * The card layout of the workflow canvas (IMM-3038). Cards have a fixed layout, so the place of each handle on a
 * card is known without measuring it. Pan, zoom, dragging, hit tests and handle positions belong to Svelte Flow
 * (IMM-3168); what is left here is the card layout, the automatic layout of unplaced steps and the routing of a
 * link around the cards. Units are world pixels (before zoom).
 */
export const CARD_W = 264;
export const HEAD_H = 52;
export const BODY_H = 84;
export const OUT_H = 44;
export const WARN_H = 24;
export const GAP_X = 120;
export const GAP_Y = 40;
/** A link drag lands on a handle within this many world pixels of its centre (at least 44 screen pixels, see `dropRadius`). */
export const DROP_R = 30;
/** The implicit Start node (IMM-3042): one output, linked to the first step. It has no row in the database. */
export const START_W = 88;
export const START_H = 44;
/** The id the Start node answers to as the source of a link drag. */
export const START_ID = '__start';
/** The ids of the handles on a card: its one input, and the Any output (a declared answer's handle is its answer id). The Start node's one output has its own. */
export const IN_HANDLE = 'in';
export const ANY_HANDLE = 'any';
export const START_HANDLE = 'out';
/** How far a link runs straight out of an output, and straight in to an input, before it may bend. */
export const STUB = 24;
/** The clear space a link keeps from a card when it goes around one. */
export const ROUTE_MARGIN = 24;
export const MIN_ZOOM = 0.25;
export const MAX_ZOOM = 2;
/** The reach of a link-end handle: 44 screen pixels across at any zoom, never under 44 world pixels. */
export const HANDLE_SIZE = 44;
/** How far a link-end handle sits out from its node. */
export const HANDLE_OFFSET = 28;

export interface Point {
	x: number;
	y: number;
}

/** The number of output rows: the declared answers, the `+` row and Any. */
export type CardShape = Pick<WorkflowStep, 'answers'> & { kind?: WorkflowStep['kind'] };

/** A join and a for-each have the Any output only (no declared answers, so no `+` row either). */
const anyOnly = (s: CardShape) => s.kind === 'join' || s.kind === 'for_each';

export const outputRows = (s: CardShape) => (anyOnly(s) ? 1 : (s.answers?.length ?? 0) + 2);

export function cardHeight(s: CardShape, warnings: number): number {
	return HEAD_H + BODY_H + outputRows(s) * OUT_H + warnings * WARN_H;
}

/** Where a card's input handle sits, down from the card's top: the middle of its head. */
export const INPUT_Y = HEAD_H / 2;

/** Where the output handle of row `row` sits, down from the card's top (0 is the first declared answer; Any is the last row). */
export const outputY = (row: number): number => HEAD_H + BODY_H + row * OUT_H + OUT_H / 2;

/** The row of an output: a declared answer's index, or the last row for Any (answerID null). */
export function outputRow(s: CardShape, answerID: string | null): number {
	if (anyOnly(s)) return 0;
	const n = s.answers?.length ?? 0;
	if (answerID === null) return n + 1;
	const i = (s.answers ?? []).findIndex((a) => a.id === answerID);
	return i < 0 ? n + 1 : i;
}

export interface Rect {
	x: number;
	y: number;
	w: number;
	h: number;
}

/** A card's rectangle in the world. */
export const cardRect = (s: CardShape, at: Point, warnings: number): Rect => ({ x: at.x, y: at.y, w: CARD_W, h: cardHeight(s, warnings) });

/** Where the Start node goes when no place was saved: left of the first step, level with its input node. */
export const defaultStartAt = (firstAt: Point | undefined): Point => (firstAt ? { x: firstAt.x - START_W - STUB * 2 - 24, y: firstAt.y + INPUT_Y - START_H / 2 } : { x: 0, y: 0 });

/** Where a step created at a canvas point goes: its input handle lands on the point. */
export const placeAt = (p: Point): Point => ({ x: p.x, y: p.y - INPUT_Y });

/** Does the segment a-b (axis-aligned) pass through the open inside of `r`? Touching an edge does not count. */
export function segmentHits(a: Point, b: Point, r: Rect): boolean {
	const x0 = Math.min(a.x, b.x);
	const x1 = Math.max(a.x, b.x);
	const y0 = Math.min(a.y, b.y);
	const y1 = Math.max(a.y, b.y);
	return x1 > r.x && x0 < r.x + r.w && y1 > r.y && y0 < r.y + r.h;
}

/** Does the polyline pass through the inside of any of the rectangles? */
export const pathHits = (pts: Point[], rects: Rect[]): boolean => pts.some((p, i) => i > 0 && rects.some((r) => segmentHits(pts[i - 1], p, r)));

const dedupe = (pts: Point[]): Point[] => pts.filter((p, i) => i === 0 || p.x !== pts[i - 1].x || p.y !== pts[i - 1].y);

export const pathLength = (pts: Point[]) => pts.reduce((n, p, i) => (i === 0 ? 0 : n + Math.abs(p.x - pts[i - 1].x) + Math.abs(p.y - pts[i - 1].y)), 0);

/** An SVG path through the points: straight, axis-aligned segments. */
export const pathD = (pts: Point[]) => pts.map((p, i) => `${i === 0 ? 'M' : 'L'} ${p.x} ${p.y}`).join(' ');

/** The point half the path's length along it, for the remove button. */
export function pathMid(pts: Point[]): Point {
	let left = pathLength(pts) / 2;
	for (let i = 1; i < pts.length; i++) {
		const len = Math.abs(pts[i].x - pts[i - 1].x) + Math.abs(pts[i].y - pts[i - 1].y);
		if (left <= len && len > 0) {
			const t = left / len;
			return { x: pts[i - 1].x + (pts[i].x - pts[i - 1].x) * t, y: pts[i - 1].y + (pts[i].y - pts[i - 1].y) * t };
		}
		left -= len;
	}
	return pts[pts.length - 1] ?? { x: 0, y: 0 };
}

/**
 * The route of a link from an output `a` to an input `b` (IMM-3042): out of the output eastward, into the input from
 * the west, bending only at right angles, so every segment lies on a compass direction. `obstacles` are the card
 * rectangles to keep clear of (include the source and the target card: a link that goes back leftward must not run
 * through either). Candidates are tried cheapest first: a Z with its vertical in the gap between the two cards
 * (several positions), then a detour above all the cards, then below. The first that clears every obstacle wins; if
 * none does, the shortest detour is used, so the line is always drawn.
 */
export function route(a: Point, b: Point, obstacles: Rect[] = []): Point[] {
	const out: Point[][] = [];
	const sx = a.x + STUB;
	const tx = b.x - STUB;
	if (tx >= sx) {
		for (const f of [0.5, 0.25, 0.75]) {
			const mx = sx + (tx - sx) * f;
			out.push([a, { x: mx, y: a.y }, { x: mx, y: b.y }, b]);
		}
		out.push([a, { x: sx, y: a.y }, { x: sx, y: b.y }, { x: tx, y: b.y }, b]);
	}
	// A detour: east out of the output, up or down past every obstacle nearby, along, and in from the west.
	const near = obstacles.filter((r) => r.x + r.w > Math.min(a.x, b.x) - CARD_W && r.x < Math.max(a.x, b.x) + CARD_W);
	const top = Math.min(a.y, b.y, ...near.map((r) => r.y)) - ROUTE_MARGIN;
	const bottom = Math.max(a.y, b.y, ...near.map((r) => r.y + r.h)) + ROUTE_MARGIN;
	for (const y of [top, bottom]) out.push([a, { x: sx, y: a.y }, { x: sx, y }, { x: tx, y }, { x: tx, y: b.y }, b]);
	const clean = out.map(dedupe);
	const clear = clean.find((p) => !pathHits(p, obstacles));
	if (clear) return clear;
	return clean.reduce((best, p) => (pathLength(p) < pathLength(best) ? p : best));
}

/** The radius within which a dropped link lands on a handle: DROP_R world pixels, and at least 44 screen pixels at any zoom. */
export const dropRadius = (zoom: number): number => Math.max(DROP_R, 44 / zoom);

/** The size of a link-end handle's hit box in world pixels: 44 screen pixels across at any zoom, never smaller than 44 world pixels. */
export const handleReach = (zoom: number): number => Math.max(HANDLE_SIZE, HANDLE_SIZE / zoom);

/**
 * The hit sizes of the two end handles of a link whose handles sit `gap` world pixels apart. Ends closer than one
 * reach: the target keeps its whole reach and the source gets what is left, so it cannot steal the target.
 */
export function anchorSizes(gap: number, zoom: number): { source: number; target: number } {
	const target = handleReach(zoom);
	const r = target / 2;
	return { source: gap >= target ? target : 2 * Math.max(0, gap - r), target };
}

/**
 * Where each step goes. A step with a saved place keeps it. The rest are laid out in columns by their
 * distance from the first step along the links (the steps no path reaches go after the last column), stacked
 * in order. Nothing here is saved: a place is saved only when a card is dragged.
 */
export function autoLayout(steps: WorkflowStep[], links: WorkflowStepLink[], warnings: (id: string) => number = () => 0): Record<string, Point> {
	const depth = new Map<string, number>();
	const first = steps[0];
	if (first) {
		depth.set(first.id, 0);
		const queue = [first.id];
		for (let q = 0; q < queue.length; q++) {
			const from = queue[q];
			for (const l of links) {
				if (l.from_step_id !== from || !l.to_step_id || depth.has(l.to_step_id)) continue;
				depth.set(l.to_step_id, (depth.get(from) ?? 0) + 1);
				queue.push(l.to_step_id);
			}
		}
	}
	const last = Math.max(-1, ...depth.values());
	const heights = new Map<number, number>();
	const out: Record<string, Point> = {};
	for (const s of steps) {
		if (s.canvas_x != null && s.canvas_y != null) {
			out[s.id] = { x: s.canvas_x, y: s.canvas_y };
			continue;
		}
		const col = depth.get(s.id) ?? last + 1;
		const y = heights.get(col) ?? 0;
		out[s.id] = { x: col * (CARD_W + GAP_X), y };
		heights.set(col, y + cardHeight(s, warnings(s.id)) + GAP_Y);
	}
	return out;
}
