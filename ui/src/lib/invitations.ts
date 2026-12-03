import type { SessionInvitation } from '$lib/api';

/**
 * Invitations to sessions (IMM-2609, epic IMM-2604): the pure parts. The invitations come from
 * GET /api/v1/session-invitations (docs/participants.md); the Sessions accordion lists those of the selected
 * organization, and the menu badge, the tab title and the toast count the same ones.
 */

/** The invitations of one organization, in the server's order (newest first); none when no organization is selected. */
export function invitationsIn(all: readonly SessionInvitation[], organizationID: string | null): SessionInvitation[] {
	return organizationID ? all.filter((i) => i.organization.id === organizationID) : [];
}

/** The ones in `next` whose session was not in `prev`: what arrived between two reads. */
export function newArrivals(prev: readonly SessionInvitation[], next: readonly SessionInvitation[]): SessionInvitation[] {
	const had = new Set(prev.map((i) => i.session_id));
	return next.filter((i) => !had.has(i.session_id));
}

/** "1 invitation", "3 invitations". */
export function invitationCount(n: number): string {
	return `${n} invitation${n === 1 ? '' : 's'}`;
}

/** The tab title for pending invitations (`! 1 invitation`); null for none. */
export function invitationTitle(n: number): string | null {
	return n > 0 ? `! ${invitationCount(n)}` : null;
}

/** The count the badge draws: a large one is cut to 9+ so it fits the button; the full number is in the accessible name. */
export function badgeText(n: number): string {
	return n > 9 ? '9+' : String(n);
}
