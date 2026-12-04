import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';

/**
 * The geometry of the workflow canvas (IMM-3038). Cards have a fixed layout so every node's place is
 * computed, never measured: the SVG links, the drop test of a link drag and the tests all use these numbers.
 * Units are world pixels (before zoom).
 */
export const CARD_W = 264;
export const HEAD_H = 52;
export const BODY_H = 84;
export const OUT_H = 44;
export const WARN_H = 24;
export const GAP_X = 120;
export const GAP_Y = 40;
/** A link drag lands on an input node within this many world pixels of its centre (the node's 44px touch target is larger than the dot). */
export const DROP_R = 30;
export const END_W = 88;
export const END_H = 88;
export const MIN_ZOOM = 0.25;
export const MAX_ZOOM = 2;

export interface Point {
	x: number;
	y: number;
}

/** The number of output rows: the declared answers, the `+` row and Any. */
export const outputRows = (s: Pick<WorkflowStep, 'answers'>) => (s.answers?.length ?? 0) + 2;

export function cardHeight(s: Pick<WorkflowStep, 'answers'>, warnings: number): number {
	return HEAD_H + BODY_H + outputRows(s) * OUT_H + warnings * WARN_H;
}

/** The input node: left edge, in the head. */
export const inputNode = (at: Point): Point => ({ x: at.x, y: at.y + HEAD_H / 2 });

/** The output node of row `row` (0 is the first declared answer; Any is the last row): right edge. */
export const outputNode = (at: Point, row: number): Point => ({ x: at.x + CARD_W, y: at.y + HEAD_H + BODY_H + row * OUT_H + OUT_H / 2 });

/** The row of an output: a declared answer's index, or the last row for Any (answerID null). */
export function outputRow(s: Pick<WorkflowStep, 'answers'>, answerID: string | null): number {
	const n = s.answers?.length ?? 0;
	if (answerID === null) return n + 1;
	const i = (s.answers ?? []).findIndex((a) => a.id === answerID);
	return i < 0 ? n + 1 : i;
}

/** A cubic curve leaving `a` to the right and entering `b` from the left, as an SVG path. */
export function curve(a: Point, b: Point): string {
	const dx = Math.max(60, Math.abs(b.x - a.x) / 2);
	return `M ${a.x} ${a.y} C ${a.x + dx} ${a.y}, ${b.x - dx} ${b.y}, ${b.x} ${b.y}`;
}

/** The middle of that curve (t = 0.5), for the remove button. */
export function curveMid(a: Point, b: Point): Point {
	const dx = Math.max(60, Math.abs(b.x - a.x) / 2);
	const p1 = a.x + dx;
	const p2 = b.x - dx;
	return { x: (a.x + 3 * p1 + 3 * p2 + b.x) / 8, y: (a.y + b.y) / 2 };
}

export const clampZoom = (z: number) => Math.min(MAX_ZOOM, Math.max(MIN_ZOOM, z));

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
