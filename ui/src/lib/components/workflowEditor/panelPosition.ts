/** IMM-3270: where a field's hover panel sits. The panel is centred on its step and clamped inside it, so it never runs past the step's right edge (under the step's right-hand toolbar). */

export type Span = { left: number; right: number };

/** The gap kept between the panel and the edge it is clamped to, in px. */
export const PANEL_MARGIN = 4;

/**
 * The panel's left edge, in the same coordinates as `bounds` (client x): centred on the middle of `bounds`, then
 * moved to fit inside it with `margin` to spare. A panel wider than the bounds starts at the bounds' left edge.
 */
export function panelLeft(panelWidth: number, bounds: Span, margin = PANEL_MARGIN): number {
	const min = bounds.left + margin;
	const max = bounds.right - margin - panelWidth;
	if (max < min) return min;
	const centred = (bounds.left + bounds.right) / 2 - panelWidth / 2;
	return Math.min(Math.max(centred, min), max);
}

/** `bounds` cut to `view` (the visible width), so a step partly off screen still keeps the panel on it. */
export function within(bounds: Span, view: Span): Span {
	const left = Math.max(bounds.left, view.left);
	return { left, right: Math.max(left, Math.min(bounds.right, view.right)) };
}

/** The `left` to give a panel that is absolutely placed inside `anchor` (the field row): `panelLeft` less the row's own left. */
export function panelOffset(anchorLeft: number, panelWidth: number, bounds: Span, view: Span): number {
	return Math.round(panelLeft(panelWidth, within(bounds, view)) - anchorLeft);
}
