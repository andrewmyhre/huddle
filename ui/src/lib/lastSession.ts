/**
 * The last session the user had open (IMM-2792, nav review R2): kept per user and organization in this browser, so a
 * bare `/` can reopen it. Storage may be blocked or hold something else, so every read and write is guarded.
 */

export const LAST_SESSION_PREFIX = 'huddle.lastSession.';

export type LastSession = { session: string; project: string };

const key = (userID: string, orgID: string | null) => `${LAST_SESSION_PREFIX}${userID}.${orgID ?? ''}`;

/** The remembered session of this user in this organization, or null (none, unreadable, or not what we wrote). */
export function readLastSession(userID: string, orgID: string | null): LastSession | null {
	try {
		const raw = localStorage.getItem(key(userID, orgID));
		if (raw === null) return null;
		const v: unknown = JSON.parse(raw);
		if (typeof v !== 'object' || v === null) return null;
		const { session, project } = v as Record<string, unknown>;
		return typeof session === 'string' && session !== '' && typeof project === 'string' ? { session, project } : null;
	} catch {
		return null;
	}
}

export function writeLastSession(userID: string, orgID: string | null, last: LastSession): void {
	try {
		localStorage.setItem(key(userID, orgID), JSON.stringify(last));
	} catch {
		// A blocked store: it is remembered until the reload at most.
	}
}

export function forgetLastSession(userID: string, orgID: string | null): void {
	try {
		localStorage.removeItem(key(userID, orgID));
	} catch {
		// Nothing to forget in a store that cannot be read.
	}
}
