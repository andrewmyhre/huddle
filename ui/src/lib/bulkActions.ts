import { dropSessionDrafts } from '$lib/drafts';
import {
	ApiError,
	cancelTurn,
	deleteSession,
	getSession,
	problemText,
	stopSession,
	type ActivitySession
} from '$lib/api';

/**
 * Bulk actions on Activity rows (IMM-2451). Each action is one entry of
 * BULK_ACTIONS: its menu label, the confirmation's words, whether the caller
 * may do it to a row, and the one call it makes for one row. Another action
 * (Cancel turn, IMM-2452) is one more entry; the menu, the confirmation, the
 * bounded runner and the result lines read this list and nothing else.
 *
 * Rows span projects and organizations, so every call goes to the row's own
 * project. The calls are per row, not one bulk route: the existing routes
 * already carry each permission check and their own answers (409 for an
 * ended session), and a bounded pool keeps a slow stop (it waits for the
 * session to finish) from holding up the rest.
 */

/** What an action needs to know about a row. */
export type BulkRow = Pick<ActivitySession, 'id' | 'project' | 'organization' | 'title' | 'status'> & {
	/** The session that started this one, when the row is a sub-session (IMM-2652). */
	parent_session_id?: string | null;
};

/** What the caller may do where, as the page reads it from /me. */
export type BulkPermissions = {
	canStop?: (projectID: string, organizationID: string) => boolean;
	canDelete?: (projectID: string, organizationID: string) => boolean;
};

/**
 * ok: the action happened. ended: there was nothing left to act on (already
 * ended, already gone), which is not an error. refused: the caller may not
 * (the row's own project said 403, or /me said so before asking). failed:
 * anything else, with the server's words.
 */
export type OutcomeKind = 'ok' | 'ended' | 'refused' | 'failed';

export type RowOutcome = { id: string; label: string; kind: OutcomeKind; text: string };

export type BulkActionID = 'stop' | 'delete' | 'cancel-turn';

export type BulkAction = {
	id: BulkActionID;
	/** The menu item. */
	label: string;
	/** The confirmation's question for n rows: "Stop 7 sessions?". */
	question: (n: number) => string;
	/** A sentence under the question; the destructive action says it cannot be undone. */
	warning?: string;
	/**
	 * A line the confirmation adds once it has read something about the rows (IMM-2653: how many sub-sessions a
	 * delete takes with it). It is asked for after the dialog opens, and Confirm waits for it, so the question the
	 * user answers is the full one; null says nothing. A note that could not read says so rather than nothing.
	 */
	note?: (rows: BulkRow[], signal?: AbortSignal) => Promise<string | null>;
	/** The confirm button for n rows. */
	confirm: (n: number) => string;
	/** The summary's word for an ok row, past tense: "stopped". */
	done: string;
	/** The progress line's verb: "Stopping" 3 of 7. */
	doing: string;
	/** The summary's word for an ended row; default "already ended". */
	endedWord?: string;
	/** The confirmation's line for n selected rows the action leaves out; default "n sessions you cannot stop will be skipped." */
	skipped?: (n: number) => string;
	destructive: boolean;
	/** Whether /me lets the caller do this to the row. */
	allowed: (perms: BulkPermissions, row: BulkRow) => boolean;
	/** Why not, for a refused row. */
	refusal: string;
	/** The call for one row. Throws what the API client throws. */
	run: (row: BulkRow, signal?: AbortSignal) => Promise<'ok' | 'ended'>;
	/** How a thrown error reads for this action; the row says what the listing last showed. */
	explain: (e: ApiError, row: BulkRow) => { kind: OutcomeKind; text: string } | null;
	/** A call that takes longer than this is given up on, so one slow stop does not hold a worker. */
	timeoutMs?: number;
};

/** The most rows whose detail the delete confirmation reads; past it the note says it could not check. */
const NOTE_ROWS = 50;

export const subSessionsText = (n: number) => `This also deletes ${n} sub-session${n === 1 ? '' : 's'}.`;

/** What the confirmation says when it could not count: a delete may take more than the rows named. */
export const SUB_SESSIONS_UNKNOWN = 'Could not check for sub-sessions; this may also delete some.';

/**
 * "This also deletes N sub-sessions" (IMM-2653), from the rows' sub_sessions, which only a session's own read
 * carries. It fails closed: a read that failed, or more rows than NOTE_ROWS, says the count is unknown instead of
 * saying nothing. A row whose parent is also selected is not summed: its parent's count already holds it, and it
 * is one of the sessions the question names, so N is the roots' counts less the selected rows below them. Only a
 * row's direct parent is known here, so a selected grandchild of a selected row is handled, one under an
 * unselected parent is counted by its own ancestor and by itself, which can only over-state N.
 */
async function subSessionNote(rows: BulkRow[], signal?: AbortSignal): Promise<string | null> {
	if (rows.length === 0) return null;
	if (rows.length > NOTE_ROWS) return SUB_SESSIONS_UNKNOWN;
	const selected = new Set(rows.map((r) => r.id));
	const nested = rows.filter((r) => r.parent_session_id && selected.has(r.parent_session_id));
	const roots = rows.filter((r) => !nested.includes(r));
	const reads = await Promise.allSettled(roots.map((r) => getSession(undefined, r.project.id, r.id, signal ? { signal } : {})));
	if (reads.some((x) => x.status === 'rejected')) return SUB_SESSIONS_UNKNOWN;
	const total = reads.reduce((sum, x) => sum + (x.status === 'fulfilled' ? (x.value.session.sub_sessions ?? 0) : 0), 0);
	const n = total - nested.length;
	return n > 0 ? subSessionsText(n) : null;
}

export const sessions = (n: number) => `${n} session${n === 1 ? '' : 's'}`;

/** A row's name in a result line: its title, else its id. */
export function rowLabel(row: BulkRow): string {
	const t = row.title.trim();
	return `${row.project.name} / ${t || row.id.slice(0, 8)}`;
}

/** A stop that has not answered in this long is given up on (the server keeps stopping it). */
export const STOP_TIMEOUT_MS = 60_000;

/**
 * The stop route's detail for a session that has ended for good (the server's errConversationEnded). The server's
 * text still says conversation (IMM-2662 does not change what the server says; IMM-2664 renames it), so both wordings
 * count: a match on the new one alone would show an ended session as a failed stop.
 */
export const STOP_ENDED_DETAIL = 'the conversation has ended';
export const STOP_ENDED_DETAIL_SESSION = 'the session has ended';

/**
 * How a 409 from the stop route reads (IMM-2466). The server stops a session with no run anywhere (stored idle or
 * interrupted), so only its exact ended detail means already ended. Anything else (in flight on another server, a
 * harness of it still up, changed meanwhile, or a 409 with no body at all) is a stop that did not happen: retryable,
 * shown in the server's words. The listed status cannot tell them apart: a row listed idle may have been stopped since.
 */
export function stopConflict(e: ApiError): { ended: true } | { ended: false; text: string } {
	const why = problemText(e.problem);
	if (why === STOP_ENDED_DETAIL || why === STOP_ENDED_DETAIL_SESSION) return { ended: true };
	return { ended: false, text: why ? cap(why) : 'Could not stop it; try again shortly.' };
}

export const BULK_ACTIONS: readonly BulkAction[] = [
	{
		id: 'stop',
		label: 'Stop',
		question: (n) => `Stop ${sessions(n)}?`,
		confirm: (n) => `Stop ${sessions(n)}`,
		done: 'stopped',
		doing: 'Stopping',
		destructive: false,
		allowed: (p, r) => !!p.canStop?.(r.project.id, r.organization.id),
		refusal: 'You do not have permission to stop sessions in this project.',
		timeoutMs: STOP_TIMEOUT_MS,
		run: async (r, signal) => {
			await stopSession(undefined, r.project.id, r.id, { signal });
			return 'ok';
		},
		explain: (e) => {
			if (e.status === 409) {
				// The detail, not the listed status, says whether it ended or is on another server (stopConflict).
				const c = stopConflict(e);
				return c.ended ? { kind: 'ended', text: 'Already ended.' } : { kind: 'failed', text: c.text };
			}
			if (e.status === 404) return { kind: 'ended', text: 'Already gone.' };
			if (e.status === 503) return { kind: 'failed', text: 'Still stopping; try again shortly.' };
			return null;
		}
	},
	{
		// IMM-2452. The cancel-turn route needs AgentMessages: Create, the same permission as stop, so canStop
		// answers for it. Only a row whose listed status is running has a turn to cancel.
		id: 'cancel-turn',
		label: 'Cancel turn',
		question: (n) => `Cancel the running turn of ${sessions(n)}?`,
		warning: 'Each session stays up and goes idle. Messages queued behind a turn still run, in order; stop a session to drop them.',
		confirm: (n) => `Cancel ${n} turn${n === 1 ? '' : 's'}`,
		done: 'cancelled',
		doing: 'Cancelling',
		endedWord: 'nothing to cancel',
		skipped: (n) => `${sessions(n)} with no running turn you may cancel will be skipped.`,
		destructive: false,
		allowed: (p, r) => r.status === 'running' && !!p.canStop?.(r.project.id, r.organization.id),
		refusal: 'None of these sessions has a running turn you may cancel.',
		run: async (r, signal) => {
			await cancelTurn(undefined, r.project.id, r.id, undefined, { signal });
			return 'ok';
		},
		explain: (e) => {
			if (e.status === 409) {
				// No turn running is nothing to cancel; a 409 that says to try again (the turn is starting, a
				// send now is cutting it, the run is on another server) is a failure the user can retry.
				const why = problemText(e.problem);
				return /try again/i.test(why) ? { kind: 'failed', text: why } : { kind: 'ended', text: 'Nothing to cancel.' };
			}
			if (e.status === 501) return { kind: 'failed', text: 'This harness cannot cancel a turn.' };
			if (e.status === 404) return { kind: 'ended', text: 'Already gone.' };
			return null;
		}
	},
	{
		id: 'delete',
		label: 'Delete',
		question: (n) => `Delete ${sessions(n)}?`,
		warning: 'Their messages and events are deleted for good. This cannot be undone.',
		note: subSessionNote,
		confirm: (n) => `Delete ${sessions(n)}`,
		done: 'deleted',
		doing: 'Deleting',
		destructive: true,
		allowed: (p, r) => !!p.canDelete?.(r.project.id, r.organization.id),
		refusal: 'You do not have permission to delete sessions in this project.',
		run: async (r, signal) => {
			await deleteSession(undefined, r.project.id, r.id, { signal });
			// Its unsent draft (IMM-2596) has nowhere to go now.
			dropSessionDrafts(r.id);
			return 'ok';
		},
		explain: (e) =>
			e.status === 404
				? { kind: 'ended', text: 'Already gone.' }
				: e.status === 409
					? { kind: 'failed', text: problemText(e.problem) || 'In flight on another server; try again shortly.' }
					: null
	}
];

/** Whether the caller may do any bulk action to the row

/** Whether the caller may do any bulk action to the row; otherwise the reason its checkbox is off. */
export function rowReason(perms: BulkPermissions, row: BulkRow): string | null {
	return BULK_ACTIONS.some((a) => a.allowed(perms, row)) ? null : 'You do not have permission to act on sessions in this project.';
}

/** One row's outcome: the call's answer, or what the server said. */
export async function actOnRow(action: BulkAction, row: BulkRow, signal?: AbortSignal): Promise<RowOutcome> {
	const label = rowLabel(row);
	// The call gets its own signal: the caller's (navigation away) and this action's timeout both abort it.
	const call = new AbortController();
	let timedOut = false;
	const onAbort = () => call.abort();
	signal?.addEventListener('abort', onAbort, { once: true });
	if (signal?.aborted) call.abort();
	const timer = action.timeoutMs
		? setTimeout(() => {
				timedOut = true;
				call.abort();
			}, action.timeoutMs)
		: undefined;
	try {
		const r = await action.run(row, call.signal);
		return r === 'ended' ? { id: row.id, label, kind: 'ended', text: 'Already ended.' } : { id: row.id, label, kind: 'ok', text: `${cap(action.done)}.` };
	} catch (e) {
		if (timedOut) return { id: row.id, label, kind: 'failed', text: 'Still stopping; try again shortly.' };
		if (call.signal.aborted) return { id: row.id, label, kind: 'failed', text: 'Cancelled.' };
		if (e instanceof ApiError) {
			if (e.status === 403) return { id: row.id, label, kind: 'refused', text: action.refusal };
			const known = action.explain(e, row);
			if (known) return { id: row.id, label, ...known };
			return { id: row.id, label, kind: 'failed', text: problemText(e.problem) || `Failed (${e.status}).` };
		}
		return { id: row.id, label, kind: 'failed', text: 'Could not reach the server.' };
	} finally {
		clearTimeout(timer);
		signal?.removeEventListener('abort', onAbort);
	}
}

const cap = (s: string) => s.charAt(0).toUpperCase() + s.slice(1);

/** The pool size: a stop waits for the session to finish, so a few at a time. */
export const BULK_CONCURRENCY = 4;

/**
 * Run the action over the rows, at most `concurrency` calls at once, each
 * row's own project getting its call. `onoutcome` hears each row as it ends,
 * for progress; the result is in the rows' order. A row that /me already
 * says the caller may not act on is refused without a call.
 */
export async function runBulk(
	action: BulkAction,
	rows: readonly BulkRow[],
	perms: BulkPermissions,
	opts: { concurrency?: number; signal?: AbortSignal; onoutcome?: (o: RowOutcome, done: number) => void } = {}
): Promise<RowOutcome[]> {
	const out: (RowOutcome | undefined)[] = new Array(rows.length);
	let next = 0;
	let done = 0;
	const finish = (i: number, o: RowOutcome) => {
		out[i] = o;
		done++;
		opts.onoutcome?.(o, done);
	};
	async function worker() {
		// An aborted run starts no new call; the ones in flight finish (or abort on their own signal).
		while (next < rows.length && !opts.signal?.aborted) {
			const i = next++;
			const row = rows[i];
			if (!action.allowed(perms, row)) finish(i, { id: row.id, label: rowLabel(row), kind: 'refused', text: action.refusal });
			else finish(i, await actOnRow(action, row, opts.signal));
		}
	}
	const n = Math.max(1, Math.min(opts.concurrency ?? BULK_CONCURRENCY, rows.length));
	await Promise.all(Array.from({ length: n }, worker));
	return out.filter((o): o is RowOutcome => o !== undefined);
}

/** The summary line: "Stopped 5, already ended 1, refused 1, failed 0." Zero parts are left out, except an all-zero run. */
export function summarize(action: BulkAction, outcomes: readonly RowOutcome[]): string {
	const n = (k: OutcomeKind) => outcomes.filter((o) => o.kind === k).length;
	const parts = [
		[`${cap(action.done)}`, n('ok')],
		[action.endedWord ?? 'already ended', n('ended')],
		['refused', n('refused')],
		['failed', n('failed')]
	] as const;
	const said = parts.filter(([, c]) => c > 0).map(([w, c]) => `${w} ${c}`);
	return `${said.length ? said.join(', ') : 'Nothing to do'}.`.replace(/^(\w)/, (c) => c.toUpperCase());
}
