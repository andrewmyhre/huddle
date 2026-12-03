import type { Session } from '$lib/api';
import { sessionHref } from '$lib/sessions';

/**
 * Whether a session has its run or can launch one at its next message: running, queued or idle. What the
 * permission-mode control and the project sessions list's reopening ask, not whether the Sessions list shows it
 * (`isListedStatus`): a failed or interrupted session is listed but has no live harness (IMM-2618).
 */
export function hasRunStatus(status: string): boolean {
	return status === 'running' || status === 'queued' || status === 'idle';
}

/**
 * Whether the Sessions list (IMM-2618) and the project sessions list's Active group show a session of this
 * status: the open ones, and failed and interrupted ones until a person dismisses them to History.
 */
export function isListedStatus(status: string): boolean {
	return hasRunStatus(status) || status === 'failed' || status === 'interrupted';
}

/** Whether a session can be dismissed to History: only one that ended badly. */
export function isDismissable(status: string): boolean {
	return status === 'failed' || status === 'interrupted';
}

/**
 * Open one session of the project's list (IMM-2553): the Sessions page with it
 * selected. A stopped one is resumed first and the page opens only once that
 * has succeeded, so it never lands on a session that is not there. A failed
 * one opens read-only (the server answers 409 to a resume), and an interrupted
 * one opens as it is: its next message resumes it (IMM-2618).
 */
export async function openProjectSession(
	conv: Pick<Session, 'id' | 'status' | 'project_id'>,
	deps: { resume: (conv: Pick<Session, 'id' | 'project_id'>) => Promise<unknown>; goto: (href: string) => unknown }
): Promise<void> {
	if (conv.status === 'stopped') await deps.resume(conv);
	await deps.goto(sessionHref(conv.id));
}
