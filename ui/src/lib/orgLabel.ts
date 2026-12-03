import type { Organization } from '$lib/api';

/**
 * How an organization is named in the UI (IMM-2737, docs/personal-organization.md, question 6). A personal
 * organization is read from the `personal` flag, never from its name: the owner's own is "Personal" whatever it was
 * renamed to, and one the user was invited into (a project member of someone else's) is "<owner's name>'s projects".
 * The owner is `created_by`, which the API shows for a personal organization to everyone who can see it.
 */

type Labelled = Pick<Organization, 'name'> & { personal?: boolean; created_by?: string };

/** A personal organization of another user: the caller is a project member there, not its owner. */
export function isSharedPersonal(org: Labelled, userID: string | null): boolean {
	return org.personal === true && !!org.created_by && org.created_by !== userID;
}

/** The caller's own personal organization. */
export function isOwnPersonal(org: Labelled, userID: string | null): boolean {
	return org.personal === true && !isSharedPersonal(org, userID);
}

/** The name to show. `ownerName` is the directory's name for `created_by` (the subject itself until it is known). */
export function orgLabel(org: Labelled, userID: string | null, ownerName: (subject: string) => string): string {
	if (isOwnPersonal(org, userID)) return 'Personal';
	if (isSharedPersonal(org, userID)) return `${ownerName(org.created_by!)}'s projects`;
	return org.name;
}

/** The switcher's order: the caller's Personal first, then team organizations by name, then others' personal ones by owner. */
export function switcherGroups<T extends Labelled>(orgs: readonly T[], userID: string | null, ownerName: (subject: string) => string) {
	const byName = (a: string, b: string) => a.localeCompare(b, undefined, { sensitivity: 'base' });
	const own = orgs.filter((o) => isOwnPersonal(o, userID));
	const team = orgs.filter((o) => o.personal !== true).sort((a, b) => byName(a.name, b.name));
	const shared = orgs.filter((o) => isSharedPersonal(o, userID)).sort((a, b) => byName(orgLabel(a, userID, ownerName), orgLabel(b, userID, ownerName)));
	return [own, team, shared].filter((g) => g.length > 0);
}
