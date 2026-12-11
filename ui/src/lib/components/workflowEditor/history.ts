/**
 * IMM-3201: the editor's undo and redo, for this visit. Each committed change pushes the state before it; undo goes
 * back one, redo forward one, and a new change clears what redo had. The states are the caller's (the page keeps the
 * flow and the inputs in each); the history only orders them.
 */

/** How many changes undo reaches back (IMM-3201). */
export const HISTORY_LIMIT = 100;

export interface History<T> {
	/** The states before each change, oldest first. */
	past: T[];
	/** The states undo left, the next one last. */
	future: T[];
}

export const emptyHistory = <T>(): History<T> => ({ past: [], future: [] });

/**
 * IMM-3201: an edit while an added item is not yet named (an outcome, a field or an input). `add` is the blank add, or a
 * change to the blank item while it is named: held out of the history, so the add and the name that commits it are
 * one entry. `drop` takes the blank item away again (cancelled, or left unnamed): no entry at all.
 */
export type Unnamed = 'add' | 'drop';

/** A committed change: `before` is the state it changed, kept for undo (the oldest goes past the limit); redo is cleared. */
export function pushHistory<T>(h: History<T>, before: T): History<T> {
	const past = [...h.past, before];
	return { past: past.length > HISTORY_LIMIT ? past.slice(past.length - HISTORY_LIMIT) : past, future: [] };
}

/** Back one change from `now`: the state to restore and the history after, or null with nothing to undo. */
export function undoHistory<T>(h: History<T>, now: T): { state: T; history: History<T> } | null {
	if (h.past.length === 0) return null;
	return { state: h.past[h.past.length - 1], history: { past: h.past.slice(0, -1), future: [...h.future, now] } };
}

/** Forward one change from `now`: the state to restore and the history after, or null with nothing to redo. */
export function redoHistory<T>(h: History<T>, now: T): { state: T; history: History<T> } | null {
	if (h.future.length === 0) return null;
	return { state: h.future[h.future.length - 1], history: { past: [...h.past, now], future: h.future.slice(0, -1) } };
}

/**
 * IMM-3201: the history shortcut a key press is, if any: Ctrl or Cmd+Z undoes, Ctrl or Cmd+Shift+Z and Ctrl+Y redo.
 * Alt makes it another shortcut. Inside a text field it is none: there the browser's own text undo runs.
 */
export function historyKey(e: Pick<KeyboardEvent, 'key' | 'metaKey' | 'ctrlKey' | 'shiftKey' | 'altKey' | 'target'>): 'undo' | 'redo' | null {
	if (e.altKey || !(e.ctrlKey || e.metaKey) || isTextField(e.target)) return null;
	const key = e.key.toLowerCase();
	if (key === 'z') return e.shiftKey ? 'redo' : 'undo';
	if (key === 'y' && e.ctrlKey && !e.shiftKey) return 'redo';
	return null;
}

/** Whether an element takes typed text (IMM-3201): an input that is not a button, box or the like, a textarea, or contenteditable. */
export function isTextField(target: EventTarget | null): boolean {
	if (!(target instanceof HTMLElement)) return false;
	if (target.isContentEditable || target.closest('[contenteditable]:not([contenteditable="false"])')) return true;
	if (target instanceof HTMLTextAreaElement) return true;
	if (!(target instanceof HTMLInputElement)) return false;
	return !['button', 'checkbox', 'color', 'file', 'hidden', 'image', 'radio', 'range', 'reset', 'submit'].includes(target.type);
}

/** The tooltip of a toolbar button (IMM-3201): its name and its shortcut, as the platform writes it. */
export const shortcutTitle = (action: 'undo' | 'redo', mac: boolean) =>
	action === 'undo' ? `Undo (${mac ? '⌘Z' : 'Ctrl+Z'})` : `Redo (${mac ? '⇧⌘Z' : 'Ctrl+Y'})`;
