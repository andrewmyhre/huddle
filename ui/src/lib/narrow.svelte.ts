import { PHONE_QUERY } from './phone.svelte';

/**
 * The phone width of the app (IMM-2938 for the shell). app.css and +page.svelte repeat the number, since a custom
 * property cannot sit in a media query; the tests read the CSS text to keep them equal.
 *
 * | width        | app shell                                         | session header                              |
 * |--------------|---------------------------------------------------|---------------------------------------------|
 * | up to 760px  | one pane at a time (shell.showPane), a Menu bar     | title and glyph tabs in the page bar         |
 * | over 760px   | left pane and main pane side by side, a divider     | title, labelled tabs, avatar in the page bar |
 */

/** Up to this width the shell shows one pane at a time (IMM-2938): the phone width, 760px. */
export const NARROW_QUERY = PHONE_QUERY;

const hasMedia = () => typeof window !== 'undefined' && typeof window.matchMedia === 'function';

/**
 * Whether a media query holds. The module is client-only (the app is not server rendered), so the state starts from
 * matchMedia and a phone never paints the wide layout first. Without matchMedia (a test) it reads false: the wide
 * layout.
 */
class Query {
	current: boolean = $state(false);
	readonly query: string;

	constructor(query: string) {
		this.query = query;
		this.current = hasMedia() ? window.matchMedia(query).matches : false;
	}

	/** Start following the window; returns the stop function. Call from onMount. */
	watch(): () => void {
		if (!hasMedia()) return () => {};
		const mql = window.matchMedia(this.query);
		this.current = mql.matches;
		const on = (e: { matches: boolean }) => (this.current = e.matches);
		mql.addEventListener('change', on);
		return () => mql.removeEventListener('change', on);
	}
}

/** Phone width: one shell pane at a time. */
export const narrow = new Query(NARROW_QUERY);
