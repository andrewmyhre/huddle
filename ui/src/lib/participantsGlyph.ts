/**
 * The shared-session mark (IMM-2713). A session is shared when more than one person is in it: the API's
 * `participant_count` counts the starter and everyone invited or joined, so a pending invitation already makes it
 * shared and a session nobody else was ever asked into does not. A session a project token started has no owner row,
 * so the server counts the token as the starter: a Project Manager's invitee there makes it 2, shared, as for a person's.
 */
export function isShared(count: number | undefined): boolean {
	return typeof count === 'number' && count > 1;
}

/** The text alternative and tooltip: "Shared with 3 people". */
export function sharedLabel(count: number): string {
	return `Shared with ${count} people`;
}

/** The label for an accessible name: ", Shared with 3 people" for a shared session, empty for a solo one. */
export function sharedNote(count: number | undefined): string {
	return isShared(count) ? `, ${sharedLabel(count as number)}` : '';
}
