import { invitationTitle } from '$lib/invitations';
import { sessionState, type DashboardSession } from '$lib/sessions';

/**
 * The tab title's working and waiting marker (IMM-2577), so another browser
 * tab shows at a glance what the open session is doing. Working is a
 * filled dot, waiting for the owner an exclamation mark. The Sessions list
 * rows say the same with their own glyph and word (`sessionState`), from the
 * same rule, so the tab and the list cannot disagree.
 */

export type TabActivity = 'working' | 'waiting' | null;

/** The base title the app has always had. */
export const BASE_TITLE = 'Huddle';

const MARKERS: Record<'working' | 'waiting', string> = { working: '● ', waiting: '! ' };

/** What the open session is doing, from its row in the sessions list; null for none, idle or not listed. */
export function tabActivity(row: DashboardSession | null | undefined): TabActivity {
	// An ended session found by id (stopped, failed, interrupted) is not listed as open and does nothing.
	if (!row || row.state === 'stopped' || row.state === 'failed' || row.state === 'interrupted') return null;
	const state = sessionState(row);
	if (state === 'needs-input') return 'waiting';
	if (state === 'working' || state === 'starting') return 'working';
	return null;
}

/**
 * The document title: the marker, if any, then the base title. Pending invitations (IMM-2609) take the whole title
 * (`! 1 invitation`), over the open session's marker: an invitation is someone waiting on the person, and the tab
 * says so until it is answered.
 */
export function tabTitle(activity: TabActivity, base: string = BASE_TITLE, invitations = 0): string {
	const invited = invitationTitle(invitations);
	if (invited) return invited;
	return activity ? `${MARKERS[activity]}${base}` : base;
}
