import type { BackgroundTask, LabEvent, SessionMessage } from '$lib/api';
import { live, runningTurnID, waitingFor, type Conv } from './sessionState';
import { backgroundWaitText } from '$lib/sessions';

/**
 * The stream status (IMM-2854): one line at the bottom of the session stream saying what the agent is doing
 * while a turn runs, read from the stream's own events. It replaced the composer row's status line
 * (IMM-2575, IMM-2593): the row keeps only Stop. Of the old ended lines only Failed survives, here.
 * Pure, so each rule is tested on its own; StreamStatus.svelte only draws it.
 */

export type StreamStatusKind = 'thinking' | 'tool' | 'working' | 'compacting' | 'background' | 'lost' | 'failed';

export type StreamStatus = {
	kind: StreamStatusKind;
	/** The words shown: Thinking..., 3 tool uses..., Working..., Compacting..., Not responding, Turn failed 2:26 PM: reason. Send a message to resume. */
	label: string;
};

/**
 * Bookkeeping events that say nothing about what the agent is doing. They are skipped when reading the last
 * event, so a usage report between two tool calls neither resets the tool count nor reads as Working.
 */
export const QUIET_KINDS: ReadonlySet<string> = new Set([
	'usage',
	'context_usage',
	'progress',
	'hook',
	'hello',
	'state_changed',
	'task_updated',
	'workspace_changed',
	'agent_model_changed',
	'background_tasks_changed'
]);

const isTool = (k: string) => k === 'tool_started' || k === 'tool_finished';

/** Events that end a compaction that never reported its finish: its turn ended, failed, or a new turn began (IMM-2865). */
const ENDS_COMPACTION: ReadonlySet<string> = new Set(['turn_started', 'turn_completed', 'provider_error', 'agent_finished']);

/** The agent an event belongs to; empty when the body names none. */
const agentOf = (e: LabEvent): string => (e.event as { agent_event?: { agent_id?: string } } | null)?.agent_event?.agent_id ?? '';

/** Root-agent states that say the turn is over (IMM-3137): waiting for input, or ended. */
const SETTLED_STATES: ReadonlySet<string> = new Set(['AGENT_STATE_IDLE', 'AGENT_STATE_STOPPED', 'AGENT_STATE_FAILED', 'AGENT_STATE_LOST', 'IDLE', 'STOPPED', 'FAILED', 'LOST']);

/** Events that begin work: a new prompt taken in, a turn starting, or a state change back to working. */
const ARMING_KINDS: ReadonlySet<string> = new Set(['prompt_consumed', 'turn_started']);

/**
 * Whether the root agent's latest lifecycle event says it is no longer working (IMM-3137): a `state_changed` to
 * idle (or stopped, failed, lost) with no later prompt, turn start or working state. The messages frame says a turn is
 * open until the server stores its completion, which can lag or never come, so the stream's own idle event settles it
 * at once. Late events of the finished turn (a message, a tool result, usage) are neither arming nor settling, so
 * they cannot bring Working back. Sub-agents' events do not count.
 */
export function settledByEvents(events: readonly LabEvent[], rootIDs: ReadonlySet<string> = new Set()): boolean {
	for (let i = events.length - 1; i >= 0; i--) {
		const e = events[i];
		const id = agentOf(e);
		if (id !== '' && rootIDs.size > 0 && !rootIDs.has(id)) continue;
		if (ARMING_KINDS.has(e.kind)) return false;
		if (e.kind === 'state_changed') {
			const state = (e.event as { agent_event?: { state_changed?: { state?: string } } } | null)?.agent_event?.state_changed?.state ?? '';
			return SETTLED_STATES.has(state);
		}
	}
	return false;
}

/**
 * Whether a compaction is running (IMM-2865): the latest compaction event is its STARTED phase and nothing
 * since has ended it. A finish ends it; so does the turn ending, an error, the agent ending or a later turn
 * starting, because a compaction whose finish never arrives must not leave the stream saying Compacting for good.
 * Only one agent's events count: `agentID` for a sub-agent's tab, else the root agents (`rootIDs`; an event with no
 * agent id is the root's too), so a sub-agent's compaction or turn neither starts nor ends the main stream's.
 */
export function isCompacting(events: readonly LabEvent[], agentID: string | null = null, rootIDs: ReadonlySet<string> = new Set()): boolean {
	const mine = (e: LabEvent) => {
		const id = agentOf(e);
		return agentID !== null ? id === agentID : id === '' || rootIDs.size === 0 || rootIDs.has(id);
	};
	for (let i = events.length - 1; i >= 0; i--) {
		const e = events[i];
		if (!mine(e)) continue;
		if (e.kind === 'compaction') {
			const phase = (e.event as { agent_event?: { compaction?: { phase?: string } } } | null)?.agent_event?.compaction?.phase ?? '';
			return phase === 'COMPACTION_PHASE_STARTED';
		}
		if (ENDS_COMPACTION.has(e.kind)) return false;
	}
	return false;
}

/**
 * What the last meaningful event says: Thinking... after a thought; "N tool uses..." after a tool event,
 * N counting the tools started since the last event that was not a tool event; Working... otherwise,
 * including before any event.
 */
export function activityLabel(events: readonly Pick<LabEvent, 'kind'>[]): { kind: 'thinking' | 'tool' | 'working'; label: string } {
	const loud = events.filter((e) => !QUIET_KINDS.has(e.kind));
	const last = loud[loud.length - 1]?.kind ?? '';
	if (last === 'thought') return { kind: 'thinking', label: 'Thinking...' };
	if (!isTool(last)) return { kind: 'working', label: 'Working...' };
	let n = 0;
	for (let i = loud.length - 1; i >= 0 && isTool(loud[i].kind); i--) if (loud[i].kind === 'tool_started') n++;
	return { kind: 'tool', label: `${n} tool ${n === 1 ? 'use' : 'uses'}...` };
}

/** A clock time as the stream rows show it, 2:26 PM (IMM-2572); empty when the time does not parse. */
export function clockText(ms: number): string {
	return Number.isNaN(ms) ? '' : new Date(ms).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' });
}

/**
 * How a completed turn ended. Success is Done. A person's stop, a cancel, or a send-now cut
 * (turn_interrupted, IMM-2026) is Stopped. Anything else that did not succeed is Failed, including a
 * server-ended harness (interrupted), which the owner did not ask for.
 */
export function turnOutcome(m: Pick<SessionMessage, 'success' | 'failure'>): 'done' | 'stopped' | 'failed' {
	if (m.success === true) return 'done';
	if (m.failure === 'stopped' || m.failure === 'cancelled' || m.failure === 'turn_interrupted') return 'stopped';
	return 'failed';
}

/** The latest turn that has completed: the last message of one, since messages folded into a turn share its outcome. */
function latestEndedTurn(s: Conv): SessionMessage | null {
	let last: SessionMessage | null = null;
	for (const m of s.messages) if (!m.queued && m.turn_id !== '' && m.completed_at !== null) last = m;
	return last;
}

/**
 * Whether the open session is compacting, for the status: the server's flag when the session read says one runs,
 * else the events (IMM-2865). A session that is not live never is: a harness that died after STARTED
 * leaves no finish, and must not read Compacting after a reconnect.
 */
function compacting(s: Conv, agentID: string | null): boolean {
	if (!live(s)) return false;
	// The server's flag says a manual compaction runs (it is the main agent's); an auto one inside a turn is only in the events.
	if (s.session.compacting && agentID === null) return true;
	const roots = new Set((s.view?.roots ?? []).map((r) => r.id));
	return isCompacting(s.events, agentID, roots);
}

/**
 * The stream status for the open session, or null for nothing shown. Null while the owner is waited on:
 * the waiting bar already says so. While a turn runs (or a message the agent took in has not begun its turn
 * yet): Not responding for a lost view, else the activity label. With none running: Waiting on N background tasks (IMM-2926)
 * while the root agent has some live, else Turn failed, its time and reason when
 * the latest turn failed, else null (Done and Stopped are not shown; the stream's turn rows say how it ended).
 * `readonly` (IMM-3214: a stream that cannot send, the workflow editor's agent stream) leaves out "Send a message to resume.".
 */
export function streamStatus(s: Conv | null, agentID: string | null = null, readonly = false): StreamStatus | null {
	if (!s || s.gone) return null;
	if (waitingFor(s.view).total > 0) return null;
	const pickedUp = live(s) && s.messages.some((m) => !m.queued && m.completed_at === null);
	const settled = settledByEvents(s.events, new Set((s.view?.roots ?? []).map((r) => r.id)));
	if ((runningTurnID(s) || pickedUp) && !settled) {
		if (s.view?.lost) return { kind: 'lost', label: 'Not responding' };
		if (compacting(s, agentID)) return { kind: 'compacting', label: 'Compacting...' };
		return activityLabel(s.events);
	}
	// No turn running: a manual compaction (idle), only while the session is live and the server says one runs.
	if (live(s) && !s.view?.lost && compacting(s, agentID)) return { kind: 'compacting', label: 'Compacting...' };
	// IMM-2926: idle with background work live, the turn ended but the session is not done. The main stream only: a
	// sub-agent's tab says nothing of the root's tasks.
	const tasks = agentID === null ? liveBackgroundTasks(s) : [];
	if (tasks.length > 0) return { kind: 'background', label: capitalize(backgroundWaitText(tasks)) + '...' };
	const last = latestEndedTurn(s);
	if (!last || turnOutcome(last) !== 'failed') return null;
	return { kind: 'failed', label: failedTurnLabel(s, last, readonly) };
}

/** The root agents' live background tasks (IMM-2926); none without a live view (the harness is not up) or when it is lost. */
function liveBackgroundTasks(s: Conv): BackgroundTask[] {
	if (!s.view || s.view.lost) return [];
	return s.view.roots.flatMap((r) => r.background_tasks ?? []);
}

const capitalize = (t: string) => t.charAt(0).toUpperCase() + t.slice(1);

/** The most of a turn's error the stream row shows; the full text is on the turn's own row. */
const MAX_REASON = 200;

/**
 * The stream row of a failed turn (IMM-2867). It says the TURN failed, not the session, so it never reads as the
 * session's state: "Turn failed 2:26 PM: <reason>." The session is idle (resumable) after a failed turn, and the row
 * says so ("Send a message to resume."); a session that itself failed (status failed) cannot take one, so it does not.
 * The reason is the turn's error, else the session read's last_turn_error.
 */
function failedTurnLabel(s: Conv, last: SessionMessage, readonly: boolean): string {
	const when = clockText(Date.parse(last.completed_at ?? ''));
	let reason = (last.error || s.session.last_turn_error || '').trim().replace(/[.!?]+$/, '');
	// A clipped reason ends in its ellipsis, which is its own full stop.
	const clipped = reason.length > MAX_REASON;
	if (clipped) reason = reason.slice(0, MAX_REASON - 3) + '...';
	const head = `Turn failed${when ? ` ${when}` : ''}`;
	const why = reason ? `${head}: ${reason}${clipped ? '' : '.'}` : `${head}.`;
	return s.session.status === 'idle' && !readonly ? `${why} Send a message to resume.` : why;
}
