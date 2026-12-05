import type { Organization } from '$lib/api';
import { orgFilter } from '$lib/orgFilter.svelte';
import { isPersonalOrgSlug } from '$lib/routing';
import { isOwnPersonal, orgLabel } from '$lib/orgLabel';
import { orgNotice } from '$lib/orgNotice.svelte';
import { userDirectory } from '$lib/userDirectory.svelte';

/**
 * The organization the user is working in (IMM-2599, epic IMM-2598): one at a time, the first thing in the main
 * menu. The choice is kept per user in this browser (localStorage, keyed by the user's id) and survives a reload.
 *
 * - A stored choice the user no longer belongs to is dropped.
 * - With exactly one organization it is selected without asking; with several, none is until the user chooses.
 * - A path or a session of another organization switches the selection to it (selectBySlug, orgFromPath).
 *
 * `loaded` is false until the menu has the user's organizations, so nothing is decided on a half-known list.
 */

export const STORAGE_PREFIX = 'huddle.organization.';

/** Paths whose first segment is a page, never an organization slug. */
const PAGES = new Set(['orgs', 'projects', 'providers', 'activity', 'sessions', 'admin']);

function read(key: string): string | null {
	try {
		return localStorage.getItem(key);
	} catch {
		return null;
	}
}

function write(key: string, value: string | null): void {
	try {
		if (value === null) localStorage.removeItem(key);
		else localStorage.setItem(key, value);
	} catch {
		// A blocked store: the choice lasts until the reload.
	}
}

/**
 * The organization a UI path names, by slug, or null: `/orgs/{slug}...` always, and `/{slug}/{project}...` when the
 * instance has several organizations (the long form of a project path, routing.ts). Only a slug in `organizations`
 * counts, so a project's slug never selects anything.
 */
export function orgFromPath(pathname: string, organizations: readonly Pick<Organization, 'slug'>[], multiOrg: boolean): string | null {
	const seg = pathname.split('/').filter(Boolean);
	let slug: string | undefined;
	if (seg[0] === 'orgs') slug = seg[1];
	else if ((multiOrg || isPersonalOrgSlug(seg[0])) && seg.length >= 2 && !PAGES.has(seg[0])) slug = seg[0];
	return slug && organizations.some((o) => o.slug === slug) ? slug : null;
}

class OrgSelection {
	organizations = $state<Organization[]>([]);
	loaded = $state(false);
	/** The last fetch of the organizations failed; the menu retries on the next navigation. */
	failed = $state(false);
	/**
	 * Why there is no user to load organizations for: 'signed-out' (/me said nobody is signed in) or 'error' (/me
	 * failed). Null while that is not known yet, and once a user's organizations are loaded or their fetch failed. A
	 * page that waits for `loaded` or `failed` reads it, so it does not wait forever for a signed-out visitor.
	 */
	noUser = $state<'signed-out' | 'error' | null>(null);
	/** The selected organization's id, or null. */
	selectedID = $state<string | null>(null);
	/** Counts the times the first-run ensure made the personal organization, so the menu reads /me again (IMM-2737). */
	ensured = $state(0);
	/** A `$state` field so a reader (the sessions sort, IMM-2873) re-evaluates when the signed-in user changes. */
	#userID = $state<string | null>(null);

	markEnsured(): void {
		this.ensured++;
	}

	/** The signed-in user's id (the key the per-device choices are stored under), or null. */
	get userID(): string | null {
		return this.#userID;
	}

	get selected(): Organization | null {
		return this.organizations.find((o) => o.id === this.selectedID) ?? null;
	}

	/** Whether the user must choose: several organizations and none selected. */
	get mustChoose(): boolean {
		return this.loaded && this.organizations.length > 1 && this.selected === null;
	}

	/** Take the signed-in user's organizations: restore the stored choice, drop a stale one, pick the only one or else the personal one. */
	load(userID: string, organizations: Organization[]): void {
		this.#userID = userID;
		this.organizations = organizations;
		const key = STORAGE_PREFIX + userID;
		const stored = read(key);
		const kept = stored !== null && organizations.some((o) => o.id === stored) ? stored : null;
		if (stored !== null && kept === null) write(key, null);
		// No stored choice: the only organization, else the user's personal one rather than asking
		// (IMM-2736, docs/personal-organization.md). The API lists the caller's own personal organization first.
		// Never another user's personal organization, which the user sees only as a project member (IMM-2737).
		const personal = organizations.find((o) => isOwnPersonal(o, userID));
		this.selectedID = kept ?? (organizations.length === 1 ? organizations[0].id : (personal?.id ?? null));
		this.loaded = true;
		this.failed = false;
		this.noUser = null;
	}

	/**
	 * The organizations could not be fetched: keep the stored choice as it is (it cannot be checked, so it is not
	 * dropped), so Sessions and Projects stay visible for a user who had chosen. `failed` asks the menu to retry.
	 */
	loadFailed(userID: string): void {
		this.#userID = userID;
		this.selectedID = read(STORAGE_PREFIX + userID);
		this.failed = true;
		this.noUser = null;
	}

	/** Whether an organization is chosen (a stored choice counts while the list could not be fetched). */
	get hasSelection(): boolean {
		return this.selectedID !== null;
	}

	/**
	 * Forget everything (signed out, or /me failed): no switcher, and no Sessions or Projects. `why` says which, for a
	 * page waiting on the organizations (noUser); without it the state is simply unknown again.
	 */
	clear(why: 'signed-out' | 'error' | null = null): void {
		this.#userID = null;
		this.organizations = [];
		this.selectedID = null;
		this.loaded = false;
		this.failed = false;
		this.noUser = why;
	}

	select(id: string): void {
		if (!this.organizations.some((o) => o.id === id)) return;
		// The organization filters start over at the new organization (IMM-2715), and A to B to A does not bring A's back.
		if (id !== this.selectedID) {
			orgFilter.clear(this.#userID);
			// A notice about an earlier implicit change is stale once the organization changes again (IMM-2796).
			orgNotice.clear();
		}
		this.selectedID = id;
		if (this.#userID !== null) write(STORAGE_PREFIX + this.#userID, id);
	}

	selectBySlug(slug: string): void {
		const o = this.organizations.find((x) => x.slug === slug);
		if (!o || o.id === this.selectedID) return;
		const before = this.selectedID;
		this.select(o.id);
		// The change was not made in the switcher (a link, or another organization's session or project), so say so (IMM-2796).
		if (before !== null) orgNotice.show(`Switched to ${orgLabel(o, this.#userID, (s) => userDirectory.label(s))}`);
	}
}

export const orgSelection = new OrgSelection();
