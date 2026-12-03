/**
 * The go-to registry (IMM-2938): the footer's magnifier and Ctrl+K both ask for the quick switcher through
 * `openGoTo()`, and whichever component hosts the switcher registers itself with `registerGoTo`. The shell never
 * imports the switcher, so step E replaces the host without touching the footer. Until something registers,
 * `openGoTo()` does nothing and says so.
 */
export type GoToHandler = () => void;

let handler: GoToHandler | null = null;
const openers = new Set<GoToHandler>();

/**
 * Be told when the switcher is about to open (IMM-2940): the avatar popout closes, so its Escape does not swallow the
 * switcher's. Returns the function that stops listening.
 */
export function onGoToOpening(fn: GoToHandler): () => void {
	openers.add(fn);
	return () => {
		openers.delete(fn);
	};
}

/** Register the host that opens the switcher; returns the function that removes it again. A later registration wins. */
export function registerGoTo(h: GoToHandler): () => void {
	handler = h;
	return () => {
		if (handler === h) handler = null;
	};
}

/** Open the quick switcher. False when no host is registered (signed out, or before the host mounted). */
export function openGoTo(): boolean {
	if (!handler) return false;
	for (const fn of [...openers]) fn();
	handler();
	return true;
}
