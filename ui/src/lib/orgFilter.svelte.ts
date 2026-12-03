/**
 * The organization filter of the Projects page and the New session page (IMM-2715, epic IMM-2598). It starts at the
 * organization selected in the main menu and can be widened to every organization the user belongs to. It does NOT
 * change the global organization context: "all" is not an organization.
 *
 * The choice is kept per device and per user (localStorage, keyed by the user's id) together with the organization
 * that was selected when it was made (`base`). When the main-menu organization is no longer that one, the choice is
 * void and the filter is the current organization again. A stored organization the user no longer belongs to is void
 * too. Both views read the one filter, so they agree.
 */
export const ALL_ORGANIZATIONS = 'all';
export const FILTER_PREFIX = 'huddle.orgfilter.';

type Stored = { base: string; scope: string };

function read(userID: string): Stored | null {
	try {
		const v = JSON.parse(localStorage.getItem(FILTER_PREFIX + userID) ?? 'null');
		return v && typeof v.base === 'string' && typeof v.scope === 'string' ? v : null;
	} catch {
		return null;
	}
}

function write(userID: string, v: Stored): void {
	try {
		localStorage.setItem(FILTER_PREFIX + userID, JSON.stringify(v));
	} catch {
		// A blocked store: the choice lasts until the reload (the `memory` copy).
	}
}

class OrgFilter {
	#rev = $state(0);
	#memory = new Map<string, Stored>();

	#stored(userID: string): Stored | null {
		// Memory first: it holds this page's latest choice, which a store that refuses writes cannot have kept.
		return this.#memory.get(userID) ?? read(userID);
	}

	/**
	 * The filter's value: an organization id, or ALL_ORGANIZATIONS. `current` is the main menu's organization and
	 * `memberOf` the ids of the user's organizations.
	 */
	scope(userID: string | null, current: string | null, memberOf: readonly string[]): string | null {
		void this.#rev;
		if (!current) return null;
		const s = userID ? this.#stored(userID) : null;
		if (!s || s.base !== current) return current;
		if (s.scope === ALL_ORGANIZATIONS) return ALL_ORGANIZATIONS;
		return memberOf.includes(s.scope) ? s.scope : current;
	}

	/** Remember a choice made while `current` is the main menu's organization. */
	choose(userID: string | null, current: string | null, value: string): void {
		if (!userID || !current) return;
		const v = { base: current, scope: value };
		this.#memory.set(userID, v);
		write(userID, v);
		this.#rev++;
	}

	/** The main menu's organization changed: the choice made under the old one is void for good, so going back does not revive it. */
	clear(userID: string | null): void {
		if (!userID) return;
		this.#memory.delete(userID);
		try {
			localStorage.removeItem(FILTER_PREFIX + userID);
		} catch {
			// A blocked store: the memory copy is gone, which is what is read.
		}
		this.#rev++;
	}

	/** Forget everything held in memory (tests). */
	reset(): void {
		this.#memory.clear();
		this.#rev++;
	}
}

export const orgFilter = new OrgFilter();
