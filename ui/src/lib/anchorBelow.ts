/**
 * Place a top-layer menu (a `popover`) directly below its trigger, right-aligned to it (IMM-2929).
 *
 * A popover is shown in the top layer, where the browser's own style gives it `position: fixed; inset: 0; margin: auto`.
 * With nothing else set, that centres it in the window, and an offset written relative to the trigger's row means
 * nothing there: the menu has no containing block but the viewport. So the position is measured from the trigger's rect
 * and written as viewport coordinates (through the CSSOM, not a style attribute: the app's style-src is self).
 *
 * It shifts to stay inside the viewport horizontally, and flips above the trigger when there is no room below and more
 * room above; with room in neither it stays below and scrolls inside itself (`max-height`).
 */
const GAP = 4;
const EDGE = 8;

export function anchorBelow(menu: HTMLElement, trigger: DOMRect, vw = window.innerWidth, vh = window.innerHeight): void {
	const m = menu.getBoundingClientRect();
	const width = Math.min(m.width, vw - 2 * EDGE);
	const height = m.height;
	// Right edges aligned, then shifted to stay inside the viewport.
	const left = Math.max(EDGE, Math.min(trigger.right - width, vw - EDGE - width));
	const below = vh - trigger.bottom - GAP - EDGE;
	const above = trigger.top - GAP - EDGE;
	const flip = height > below && above > below;
	const s = menu.style;
	s.setProperty('position', 'fixed');
	s.setProperty('margin', '0');
	s.setProperty('right', 'auto');
	s.setProperty('left', `${Math.round(left)}px`);
	s.setProperty('max-width', `${vw - 2 * EDGE}px`);
	if (flip) {
		s.setProperty('top', 'auto');
		s.setProperty('bottom', `${Math.round(vh - trigger.top + GAP)}px`);
		s.setProperty('max-height', `${Math.max(120, Math.round(above))}px`);
	} else {
		s.setProperty('bottom', 'auto');
		s.setProperty('top', `${Math.round(trigger.bottom + GAP)}px`);
		s.setProperty('max-height', `${Math.max(120, Math.round(below))}px`);
	}
}
