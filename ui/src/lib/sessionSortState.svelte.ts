import { DEFAULT_SESSION_SORT, storedSessionSort, storeSessionSort, type SessionSort } from './sessionSort';
import { orgSelection } from './orgSelection.svelte';

/**
 * The current sort of the Sessions accordion (IMM-2873, moved out of SessionsAccordion): one shared choice, remembered
 * per viewer in this browser (IMM-2860, `storedSessionSort`/`storeSessionSort`).
 *
 * The answer is derived from the signed-in user (`orgSelection.userID`, a `$state` field), so a remembered sort applies
 * as soon as the id is known, without the menu being opened, and a different user never sees this one's choice:
 * choices made here are kept per user id, and a stored one is read for the id asked about. A choice made before the
 * viewer is known is only kept as `#pending` until an id arrives; it is stored by `choose` under a known id, never by
 * reading.
 */
class SessionSortState {
	/** This session's choices by user id, so a choice shows at once and re-renders readers (localStorage is not a rune). */
	#byUser = $state<Record<string, SessionSort>>({});
	/** A choice made before the viewer was known. */
	#pending = $state<SessionSort | null>(null);

	/** The choice now: this session's for the current user, else the remembered one, else a pending one, else the default. */
	current(): SessionSort {
		const id = orgSelection.userID;
		if (id === null) return this.#pending ?? DEFAULT_SESSION_SORT;
		return this.#byUser[id] ?? storedSessionSort(id) ?? this.#pending ?? DEFAULT_SESSION_SORT;
	}

	/** Set the choice for the UI and store it under the current viewer (IMM-2860); with no viewer yet it is only kept. */
	choose(v: SessionSort): void {
		const id = orgSelection.userID;
		if (id === null) {
			this.#pending = v;
			return;
		}
		this.#byUser[id] = v;
		this.#pending = null;
		storeSessionSort(id, v);
	}

	/** Forget the kept choices (a fresh test): back to the default. */
	reset(): void {
		this.#byUser = {};
		this.#pending = null;
	}
}

export const sessionSort = new SessionSortState();
