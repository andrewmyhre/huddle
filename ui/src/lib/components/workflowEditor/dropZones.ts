import type { DropTarget } from './flow';

/**
 * Where a dragged step can land (IMM-3184), worked out from a snapshot of the
 * layout taken when the drag starts. The preview moves things while the drag
 * goes on; reading targets from the live layout made it flap (the preview
 * changed the target, which changed the preview back). Reading them from the
 * snapshot keeps them still. Coordinates are relative to the graph's own box,
 * so scrolling during a drag does not move them.
 */
export interface Box {
	left: number;
	top: number;
	right: number;
	bottom: number;
}

export interface Snapshot {
	/** Every step's card except the dragged one. */
	cards: { stepId: string; box: Box }[];
	/** The empty bodies of for-each containers, to drop into. */
	into: { rowId: string; box: Box }[];
	/** Rows in order, by vertical centre; a row holding only the dragged step is left out. */
	rows: { rowId: string; centre: number }[];
	/** The graph's width, so a pointer far outside it targets nothing. */
	width: number;
}

/** How far beside a card still counts as beside it. */
export const NEAR_X = 64;
/** The share of a card's height, top and bottom, that belongs to "its own row" rather than "beside". */
export const EDGE = 0.2;
/** How much an empty for-each body reaches past its edges. */
export const INTO_REACH = 24;

const within = (b: Box, x: number, y: number, mx = 0, my = 0) => x >= b.left - mx && x <= b.right + mx && y >= b.top - my && y <= b.bottom + my;

/**
 * The target at a point. Level with the middle of a card (its top and bottom
 * fifth excluded) and within NEAR_X of it: beside the nearest such card, on the nearer side. Over
 * an empty for-each body: into it. Anywhere else: a row of its own, before the
 * first row whose centre is below the point. Outside the graph: nothing.
 */
export function targetAt(s: Snapshot, x: number, y: number): DropTarget | null {
	if (x < -NEAR_X || x > s.width + NEAR_X) return null;
	for (const z of s.into) if (within(z.box, x, y, INTO_REACH, INTO_REACH)) return { kind: 'into', rowId: z.rowId };
	// Of the cards whose band the point is in, the nearest (side zones of neighbours in a group overlap).
	let best: { stepId: string; box: Box; d: number } | null = null;
	for (const c of s.cards) {
		const h = c.box.bottom - c.box.top;
		const band = { left: c.box.left, right: c.box.right, top: c.box.top + h * EDGE, bottom: c.box.bottom - h * EDGE };
		if (!within(band, x, y, NEAR_X, 0)) continue;
		const d = x < c.box.left ? c.box.left - x : x > c.box.right ? x - c.box.right : 0;
		if (!best || d < best.d) best = { ...c, d };
	}
	if (best) return { kind: 'beside', stepId: best.stepId, side: x < (best.box.left + best.box.right) / 2 ? 'before' : 'after' };
	const next = s.rows.find((r) => r.centre > y);
	return { kind: 'row', before: next?.rowId ?? null };
}
