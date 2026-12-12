/**
 * IMM-3272: edge auto-scroll while a connector is dragged. Pure helpers: FlowGraph runs the requestAnimationFrame loop,
 * asks here how fast to scroll for the pointer's place, and finds the box that scrolls.
 */

/** How close to an edge (px) the pointer starts a scroll. */
export const EDGE_ZONE = 48;
/** The fastest scroll (px per frame), at the edge itself or beyond it. */
export const MAX_SPEED = 18;

/**
 * Pixels to scroll this frame for a pointer at `y` in a box from `top` to `bottom`: negative near the top, positive
 * near the bottom, 0 outside the edge zones, growing the closer to (or past) the edge it is.
 */
export function edgeSpeed(y: number, top: number, bottom: number, zone = EDGE_ZONE, max = MAX_SPEED): number {
	if (!(bottom > top) || zone <= 0) return 0;
	// A box shorter than two zones splits in half rather than scrolling both ways at once.
	const z = Math.min(zone, (bottom - top) / 2);
	if (y < top + z) return -max * Math.min(1, (top + z - y) / z);
	if (y > bottom - z) return max * Math.min(1, (y - (bottom - z)) / z);
	return 0;
}

/** The nearest ancestor that scrolls vertically, or the page's scrolling element. */
export function scrollParent(el: HTMLElement | undefined | null): HTMLElement {
	for (let p = el?.parentElement; p; p = p.parentElement) {
		const oy = getComputedStyle(p).overflowY;
		if (oy === 'auto' || oy === 'scroll' || oy === 'overlay') return p;
	}
	return (document.scrollingElement as HTMLElement | null) ?? document.documentElement;
}

/** The visible vertical span of a scroller: its box clipped to the viewport (the page itself is the viewport). */
export function visibleSpan(scroller: HTMLElement): { top: number; bottom: number } {
	const view = window.innerHeight || document.documentElement.clientHeight;
	if (scroller === document.scrollingElement || scroller === document.documentElement || scroller === document.body) return { top: 0, bottom: view };
	const r = scroller.getBoundingClientRect();
	return { top: Math.max(0, r.top), bottom: Math.min(view, r.bottom) };
}
