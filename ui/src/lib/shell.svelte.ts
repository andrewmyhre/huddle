import { narrow } from './narrow.svelte';

/**
 * The shell's layout state (IMM-2938): how wide the left pane is, whether it has snapped to the rail, and on a phone
 * which of the two panes shows. The width and the rail choice are kept per browser in localStorage, as the old menu's
 * width was; a blocked store just does not remember.
 *
 * | pane width                  | left pane                                                  |
 * |-----------------------------|------------------------------------------------------------|
 * | 240px up to 560px           | the pane, default 420px (never more than 60% of the window) |
 * | dragged below 240px         | snaps to the rail, 52px, glyphs only                        |
 * | drag back out / the chevron | the pane again, at the width it had                         |
 *
 * The phone is the app's existing phone width (narrow.svelte.ts, 760px): one pane at a time, `pane` says which.
 */

export const SHELL_KEY = 'huddle.shell';
/** The keys of the sidebar this shell replaced (IMM-2602, IMM-2918): dropped on load so they do not linger. */
export const OLD_MENU_KEYS = ['huddle.menu.width', 'huddle.menu.pinned'] as const;
export const LEFT_DEFAULT_WIDTH = 420;
export const LEFT_MAX_WIDTH = 560;
/** Dragging the pane narrower than this snaps it to the rail. It is also the narrowest the pane gets. */
export const LEFT_SNAP_WIDTH = 240;
export const RAIL_WIDTH = 52;

export type Pane = 'left' | 'main';

const hasWindow = () => typeof window !== 'undefined';

/** The widest the pane may be: 560px, and no more than 60% of the window so the main pane keeps room. */
export function maxLeftWidth(viewport: number = hasWindow() ? window.innerWidth : Infinity): number {
	return Math.max(LEFT_SNAP_WIDTH, Math.min(LEFT_MAX_WIDTH, Math.floor(viewport * 0.6)));
}

export function clampLeftWidth(w: number, viewport?: number): number {
	if (!Number.isFinite(w)) return LEFT_DEFAULT_WIDTH;
	return Math.min(maxLeftWidth(viewport), Math.max(LEFT_SNAP_WIDTH, Math.round(w)));
}

type Stored = { width: number; collapsed: boolean };

function read(): Stored {
	try {
		const raw = localStorage.getItem(SHELL_KEY);
		if (raw) {
			const v = JSON.parse(raw) as Partial<Stored>;
			return { width: typeof v.width === 'number' ? clampLeftWidth(v.width) : LEFT_DEFAULT_WIDTH, collapsed: v.collapsed === true };
		}
	} catch {
		// A blocked or garbled store: the default.
	}
	return { width: LEFT_DEFAULT_WIDTH, collapsed: false };
}

class Shell {
	/** The chosen width of the open pane; the one in use is `effective`, which the window can cap. */
	width = $state(LEFT_DEFAULT_WIDTH);
	/** Snapped to the rail. The chosen width is kept for when the pane comes back. */
	collapsed = $state(false);
	/** The pane a phone shows. Wider than a phone both show and this is ignored. */
	pane = $state<Pane>('main');
	/** Open invitations of the selected organization, for the Sessions entry's badge (set by ShellServices). */
	invitations = $state(0);
	/** How many times showPane has been called: lets the URL rule yield to a page that chose a pane itself. */
	paneCalls = 0;
	private viewport = $state(hasWindow() ? window.innerWidth : Infinity);

	constructor() {
		if (typeof localStorage !== 'undefined') this.apply(read());
	}

	private apply(s: Stored) {
		this.width = s.width;
		this.collapsed = s.collapsed;
	}

	/** Whether the window is phone width, where one pane shows at a time. */
	get phone(): boolean {
		return narrow.current;
	}

	/** The widest the open pane may be now, for the window as it is. */
	get max(): number {
		return maxLeftWidth(this.viewport);
	}

	/** The open width in use: the chosen one, capped by the window as it is now. */
	get effective(): number {
		return clampLeftWidth(this.width, this.viewport);
	}

	/** The width the pane has on screen: the rail's, or the open width. */
	get paneWidth(): number {
		return this.collapsed ? RAIL_WIDTH : this.effective;
	}

	/** The window was resized: re-cap, without losing the chosen width for when the window grows back. */
	resize(): void {
		this.viewport = hasWindow() ? window.innerWidth : Infinity;
	}

	/** Read the stored layout again (on mount, and in a test after it changed the store). */
	load(): void {
		this.resize();
		if (typeof localStorage !== 'undefined') {
			for (const k of OLD_MENU_KEYS) {
				try {
					localStorage.removeItem(k);
				} catch {
					// Blocked: nothing to drop.
				}
			}
		}
		this.apply(typeof localStorage !== 'undefined' ? read() : { width: LEFT_DEFAULT_WIDTH, collapsed: false });
	}

	private store() {
		try {
			localStorage.setItem(SHELL_KEY, JSON.stringify({ width: this.width, collapsed: this.collapsed }));
		} catch {
			// A blocked store: the layout lasts until the reload.
		}
	}

	/** Follow a drag to a pane width of `w`: below the snap width it shows as the rail; nothing is stored yet. */
	preview(w: number): void {
		if (w < LEFT_SNAP_WIDTH) {
			this.collapsed = true;
			return;
		}
		this.collapsed = false;
		this.width = clampLeftWidth(w, this.viewport);
	}

	/** Set and remember a pane width of `w`, snapping to the rail below the snap width. */
	set(w: number): void {
		this.preview(w);
		this.store();
	}

	/** Put a layout back as it was before a drag that was cancelled: nothing is stored. */
	restore(width: number, collapsed: boolean): void {
		this.width = width;
		this.collapsed = collapsed;
	}

	/** Snap to the rail, keeping the open width for later. */
	collapse(): void {
		this.collapsed = true;
		this.store();
	}

	/** Open the pane again at the width it had. */
	expand(): void {
		this.collapsed = false;
		this.store();
	}

	/** On a phone, show one pane. Wider than a phone it only records the choice. */
	showPane(pane: Pane): void {
		this.paneCalls++;
		this.pane = pane;
	}
}

export const shell = new Shell();
