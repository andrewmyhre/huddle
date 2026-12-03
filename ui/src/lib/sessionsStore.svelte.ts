import { SessionsController } from '$lib/sessionsController.svelte';

/**
 * The one SessionsController the app shares (IMM-2600). The Sessions accordion in the main menu (every page) and the
 * Sessions page both read the same polled list, so the list is read once, not once per consumer. A consumer calls
 * `acquireSessions()` when it mounts and `releaseSessions()` when it goes, and calls `start()` on the controller
 * when it knows the user has sessions to read (a second `start()` is a no-op). The polling stops with the last
 * release, and the next acquire builds a fresh controller (a destroyed one cannot restart).
 */
let current: SessionsController | null = null;
let holders = 0;

/** The shared controller, not yet polling. Pair every call with one `releaseSessions()`. */
export function acquireSessions(): SessionsController {
	if (!current) {
		current = new SessionsController();
	}
	holders++;
	return current;
}

/** Give the controller back; the last one to do so stops the polling. */
export function releaseSessions(): void {
	if (holders === 0) return;
	holders--;
	if (holders === 0 && current) {
		current.destroy();
		current = null;
	}
}

/** How many times the controller was dropped; a holder compares it to know its reference went stale. */
export const sessionsDrops = $state({ count: 0 });

/** Stop the polling for everyone now (sign out): the list belongs to the user who left. */
export function dropSessions(): void {
	holders = 0;
	newSessionAsk.pending = false;
	sessionsDrops.count++;
	current?.destroy();
	current = null;
}

/**
 * The New session link on the Sessions page asks it to focus the form's message field once the page is at `/` with no
 * session selected (IMM-2594). `pending` carries an ask across the page mounting, and the page clears it once it has acted.
 */
export const newSessionAsk = $state({ pending: false });
