import type { DropTarget, Scope } from './flow';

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
	/**
	 * Rows in order, by vertical centre; a row holding only the dragged step is left out. IMM-3224: each with its scope
	 * (the for-each whose body holds it; unset, the top level). IMM-3277: a top-level row a section starts at has that
	 * `section`'s key and the `labelBottom` of its label: a drop below the label is in that section, above it in the section
	 * `above` (the one whose rows end there, INITIAL_KEY for the unnamed top; unset at the very top). A dragged row that starts
	 * a section keeps its entry, with `rowId` the row after it (null at the end), so both sides of its label stay reachable.
	 */
	rows: { rowId: string | null; centre: number; scope?: Scope; section?: string; labelBottom?: number; above?: string }[];
	/**
	 * IMM-3224: each for-each body's box, by the for-each's row id, and how many bodies hold it (1 for a top-level
	 * for-each's). A dragged container's own bodies are left out, so it never lands in itself.
	 */
	bodies?: { scope: string; box: Box; depth: number }[];
	/** The graph's width, so a pointer far outside it targets nothing. */
	width: number;
}

/** How far beside a card still counts as beside it. */
export const NEAR_X = 64;
/** The share of a card's height, top and bottom, that belongs to "its own row" rather than "beside". */
export const EDGE = 0.2;

const within = (b: Box, x: number, y: number, mx = 0, my = 0) => x >= b.left - mx && x <= b.right + mx && y >= b.top - my && y <= b.bottom + my;

/**
 * The target at a point. Level with the middle of a card (its top and bottom
 * fifth excluded) and within NEAR_X of it: beside the nearest such card, on the nearer side.
 * Anywhere else: a row of its own, before the
 * first row whose centre is below the point. Outside the graph: nothing.
 *
 * IMM-3224: the row goes in the deepest for-each body the point is in (an empty body takes it as its only row), else
 * the top level. With `rowsOnly` (a dragged container, which never joins a group) there is no "beside".
 */
export function targetAt(s: Snapshot, x: number, y: number, rowsOnly = false): DropTarget | null {
	if (x < -NEAR_X || x > s.width + NEAR_X) return null;
	if (rowsOnly) return rowTarget(s, x, y);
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
	return rowTarget(s, x, y);
}

/**
 * IMM-3277: where a label's bottom edge counts, kept inside the row's gap so that both sides of it are usable: no further down
 * than halfway from the row's top to its centre, and no further up than halfway from the row above's centre to there.
 */
export function clampLabelBottom(labelBottom: number, top: number, centre: number, prevCentre?: number): number {
	const hi = (top + centre) / 2;
	const lo = prevCentre !== undefined && prevCentre < hi ? (prevCentre + hi) / 2 : -Infinity;
	return Math.max(lo, Math.min(labelBottom, hi));
}

/** IMM-3224: a row of its own in the deepest body at the point (else the top level), before its first row below the point. */
function rowTarget(s: Snapshot, x: number, y: number): DropTarget {
	let body: { scope: string; depth: number } | null = null;
	for (const b of s.bodies ?? []) if (within(b.box, x, y) && (!body || b.depth > body.depth)) body = b;
	const scope = body?.scope ?? null;
	const next = s.rows.find((r) => (r.scope ?? null) === scope && r.centre > y);
	if (scope === null) {
		const inside = next?.section !== undefined && next.labelBottom !== undefined && y > next.labelBottom;
		// IMM-3277: either side of a label names its section, so a drop that leaves the row order alone can still change owner.
		if (next?.section === undefined || next.labelBottom === undefined) return { kind: 'row', before: next?.rowId ?? null };
		const section = inside ? next.section : next.above;
		return section === undefined ? { kind: 'row', before: next.rowId } : { kind: 'row', before: next.rowId, section };
	}
	return scope === null ? { kind: 'row', before: next?.rowId ?? null } : { kind: 'row', before: next?.rowId ?? null, scope };
}
