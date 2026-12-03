import {
	ApiError,
	STOCK_IMAGE_ID,
	problemText,
	shortImageReference,
	type Session,
	type SessionMessage,
	type LabAgent,
	type LabEvent,
	type LabPermissionRequest,
	type LabQuestionRequest,
	type LabView,
	type ProjectProviderChoices
} from '$lib/api';
import { stopConflict } from '$lib/bulkActions';
import type { StreamEntry } from '$lib/agentEvent';

/** The open session: its row, messages, live view, events read so far and the cursor after them. */
export type Conv = {
	id: string;
	session: Session;
	messages: SessionMessage[];
	view: LabView | null;
	events: LabEvent[];
	afterSeq: number;
	error: string | null;
	/** The session is gone (404): nothing left to poll. */
	gone: boolean;
	/** The first read (the row, the messages and every page of events) has settled, so what is in hand is history (IMM-2402). */
	loaded: boolean;
	/** The newest stretch of history has been read (IMM-2585); until then `events` is empty and the first read is still to run. */
	historyLoaded: boolean;
	/** An event is stored before the oldest one held (IMM-2585): scrolling to the top loads the previous stretch. */
	hasOlder: boolean;
	/** A previous stretch is being fetched. */
	loadingOlder: boolean;
	/** Why the last previous-stretch fetch failed; null otherwise. */
	olderError: string | null;
	/**
	 * The oldest seq of the stretch the session opened on (0 until read). Events older than it were
	 * loaded on scroll: they are history, never news (the live region does not read them out).
	 */
	windowStart: number;
	/**
	 * The server's clock minus this device's, in ms, from the Date header of the last read (IMM-2590); 0 until one
	 * has been read. The server stamps a turn's start, so its age on screen is measured on the server's clock.
	 */
	clockOffset: number;
	/** `clockOffset` has been measured. */
	clockKnown: boolean;
	/**
	 * The most events held (IMM-2823): LIVE_EVENTS_CAP, raised by each stretch the reader loads by scrolling up,
	 * so what they asked for stays. Past it by LIVE_EVENTS_SLACK, the oldest are dropped (trimHeld).
	 */
	eventCap: number;
};

/** How often the open session is polled while it is live. */
export const POLL_MS = 1000;
/** The events page size asked for; a full page means there may be more. */
export const EVENTS_PAGE = 500;
/**
 * How much history a session opens on, and how much each scroll to the top adds (IMM-2585): this many
 * seconds back from its newest event (and from the oldest one held, for a previous stretch), not from now.
 */
export const HISTORY_WINDOW_SECONDS = 120 * 60;
/**
 * The most stretches one load of older history reads while each shows nothing (IMM-2830): a stretch can hold only
 * kinds the thread does not display, so a load reads on until a row appears. The reader's next ask reads this many again.
 */
export const HISTORY_AUTO_PAGES = 20;
/** The most events one stretch holds (IMM-2585): a busy window pages within itself, newest first. */
export const HISTORY_STRETCH_CAP = 1000;

/**
 * The most events an open session holds while it follows a live stream (IMM-2823). Without a bound a session left
 * open for a day held every event it had streamed, and each new one re-derived the whole thread, until the tab
 * stopped answering. One stretch: as much as a session opens on, so a session open for a day is no heavier than one
 * just opened.
 */
export const LIVE_EVENTS_CAP = HISTORY_STRETCH_CAP;
/** The held events may run this far past the cap before the oldest are dropped, so a trim is a batch, not one per event. */
export const LIVE_EVENTS_SLACK = 500;

/**
 * Drop the oldest events once more than `eventCap + LIVE_EVENTS_SLACK` are held, down to `eventCap` (IMM-2823).
 * What is dropped is still stored: `hasOlder` is set, so scrolling to the top loads it again (loadOlder), and
 * `windowStart` moves up to the oldest held, so what comes back that way is history and never read out as news.
 * Returns how many were dropped.
 */
export function trimHeld(s: Pick<Conv, 'events' | 'eventCap' | 'hasOlder' | 'windowStart'>): number {
	const over = s.events.length - s.eventCap;
	if (over <= LIVE_EVENTS_SLACK) return 0;
	s.events.splice(0, over);
	s.hasOlder = true;
	s.windowStart = Math.max(s.windowStart, s.events[0].seq);
	return over;
}

/** A fresh, empty open-session record for a saved row. */
export function newConv(conv: Session): Conv {
	return {
		id: conv.id,
		session: conv,
		messages: [],
		view: null,
		events: [],
		afterSeq: 0,
		error: null,
		gone: false,
		loaded: false,
		historyLoaded: false,
		hasOlder: false,
		loadingOlder: false,
		olderError: null,
		windowStart: 0,
		clockOffset: 0,
		clockKnown: false,
		eventCap: LIVE_EVENTS_CAP
	};
}

export function describe(e: unknown, fallback: string): string {
	if (e instanceof ApiError) {
		if (e.status === 403) return 'You do not have permission to do that.';
		return problemText(e.problem) || e.message;
	}
	return fallback;
}

/**
 * Whether the session is in flight on the server. The detail's view is
 * non-null exactly then, except before the harness has launched, when the
 * first turn is still running. An ended one is null with any status, idle included.
 */
export function live(s: Conv | null): boolean {
	return !!s && !s.gone && (s.view !== null || s.session.status === 'running' || s.session.status === 'queued');
}

/**
 * The id of the turn the agent is running (IMM-2452): of a message it has
 * taken in whose turn has started and not completed. Empty when none is,
 * or the session is not live.
 */
export function runningTurnID(s: Conv | null): string {
	if (!live(s) || !s) return '';
	return s.messages.find((m) => !m.queued && m.completed_at === null && m.turn_id !== '')?.turn_id ?? '';
}

/**
 * Whether Compact applies (IMM-2455): the harness is up (a live view) and
 * idle, with no turn running, no message waiting and no compaction already
 * running. The server checks again and answers 409 otherwise.
 */
export function compactable(s: Conv | null): boolean {
	return compactBlocker(s) === null;
}

/**
 * Why Compact does not apply now, for the context dialog beside its disabled
 * button (IMM-2491); null when it does. The same checks as `compactable`.
 */
export function compactBlocker(s: Conv | null): string | null {
	if (!s || !live(s) || s.view === null) return 'The agent is not running; it can be compacted while it is up and idle.';
	if (s.session.compacting) return 'A compaction is running.';
	if (s.messages.some((m) => m.queued || m.completed_at === null)) return 'A turn is running or a message is waiting; compact once it is idle.';
	return null;
}

/**
 * Live, with a turn in flight or between turns: the server sends a
 * follow-up to the running harness at once; the agent folds it into the
 * turn in flight between steps, or runs it next (IMM-2209).
 */
export function takesMessages(s: Conv | null): boolean {
	return live(s);
}

/**
 * Ended, but idle or interrupted: a follow-up relaunches the harness on the
 * same agent session, which remembers the earlier turns (IMM-2010). Stopped
 * and failed sessions take no more messages.
 */
export function resumable(s: Conv | null): boolean {
	return (
		!!s &&
		!s.gone &&
		!live(s) &&
		(s.session.status === 'idle' || s.session.status === 'interrupted')
	);
}

/**
 * Whether Restart applies (IMM-2641): the session has a harness up (live). A stopped, failed or dormant
 * (idle or interrupted, no harness) one has nothing to restart: its next launch reads everything as it is, and a
 * stopped one is reopened with Resume. A single-reply session cannot be restarted.
 */
export function restartable(s: Conv | null): boolean {
	return !!s && live(s) && !s.session.single_reply;
}

/**
 * Why Restart does not apply now, for the context dialog beside its disabled button (IMM-2910); null when it
 * does. The same checks as `restartable`.
 */
export function restartBlocker(s: Conv | null): string | null {
	if (restartable(s)) return null;
	if (!s || s.gone) return 'This session is no longer available.';
	if (live(s)) return 'A single-reply session has nothing to restart.';
	if (resumable(s)) return 'Not running. Your next message starts it with the current settings.';
	if (reopenable(s)) return 'This session is stopped. Resume it to run it again; a restart is not needed.';
	if (s.session.status === 'stopped') return 'This session is stopped and takes no more messages.';
	if (s.session.status === 'failed') return 'This session has failed and cannot be restarted.';
	return 'The agent is not running; there is nothing to restart.';
}

/**
 * Whether the open session can be stopped from the context dialog (IMM-2910); null when it can, else why not.
 * Ending a session needs no harness, and the server ends a dormant idle or interrupted one in the store
 * (stopDormant), so unlike `stoppable` for a list row (which cannot tell warm from dormant, so Stop there
 * would end a resumable one unasked) this offers it for those too: the person is looking at this one session
 * and StopConfirm says it cannot be resumed.
 */
export function stopBlocker(s: Conv | null): string | null {
	if (!s || s.gone) return 'This session is no longer available.';
	const st = s.session.status;
	if (stoppable(st, true) || st === 'interrupted') return null;
	if (st === 'stopped') return 'This session is already stopped.';
	if (st === 'failed') return 'This session has failed; there is nothing to stop.';
	return 'This session has ended; there is nothing to stop.';
}

/**
 * Whether a stopped session offers Resume in place of the composer (IMM-2641): stopped by a person, so the
 * server reopens it (a single-reply one it does not, and a failed one never).
 */
export function reopenable(s: Conv | null): boolean {
	return !!s && !s.gone && s.session.status === 'stopped' && !s.session.single_reply;
}

/**
 * A session status as the list and the thread header label it. The
 * stored words show as they are, except queued (IMM-2413): the session
 * is running but its next turn waits for a slot of its provider, and the
 * owner asked for it to read "Queued".
 */
export function statusLabel(status: string): string {
	return status === 'queued' ? 'Queued' : status;
}

export function time(iso: string): string {
	const d = new Date(iso);
	return Number.isNaN(d.getTime()) ? iso : d.toLocaleTimeString();
}

/** Which image a session runs, for its header (IMM-2484). */
export type ImageLabel = { name: string; stock: boolean; reference: string; short: string };

/**
 * The image a session runs: its name while the project still allows it
 * (`named` looks it up among the allowed images), else the short form of the
 * reference it ran, so a removed or deleted image is still identified. A
 * session from before images could be chosen has no image_id and runs
 * the stock image.
 */
export function sessionImage(
	c: Pick<Session, 'image_id' | 'image_reference'>,
	named: (id: string) => { name: string } | undefined
): ImageLabel {
	const reference = c.image_reference ?? '';
	const short = reference === '' ? '' : shortImageReference(reference);
	const stock = !c.image_id || c.image_id === STOCK_IMAGE_ID;
	const name = (c.image_id ? named(c.image_id)?.name : undefined) ?? (stock ? 'Stock' : short || 'an image no longer allowed');
	return { name, stock, reference, short };
}

/**
 * The MCP servers a session has, as one line (IMM-2678): each name, with what
 * is wrong with it when something is. Empty for a session with none, so the
 * caller shows no line. Status words are the server's `mcp_servers[].status`.
 */
export function mcpServersLabel(servers: readonly { name: string; status: string }[] | undefined | null): string {
	const note: Record<string, string> = {
		needs_auth: 'needs reconnecting in project settings',
		error: 'its last call failed',
		unavailable: 'turned off or removed since this session started'
	};
	return (servers ?? []).map((m) => (note[m.status] ? `${m.name} (${note[m.status]})` : m.name)).join(', ');
}

/** A live agent's states, as the harness names them: the ones that count as running (IMM-2490). */
const RUNNING_AGENT_STATES = new Set(['STARTING', 'WORKING', 'AWAITING_PERMISSION']);

/**
 * How many agents of a live tree are running (IMM-2490): the root and every
 * sub-agent below it that is starting, working or waiting on a permission
 * prompt. Idle, stopped, failed and lost ones do not count, as Activity's
 * running and waiting do not (server/activity.go subAgentState). No tree, or
 * a lost one, no agents running.
 */
export function runningAgents(view: { lost: boolean; roots: readonly Pick<LabAgent, 'state' | 'children'>[] } | undefined | null): number {
	// A lost harness is not responding: nothing in its tree is known to run.
	if (!view || view.lost) return 0;
	const roots = view.roots;
	let n = 0;
	const walk = (as: readonly Pick<LabAgent, 'state' | 'children'>[]) => {
		for (const a of as) {
			if (RUNNING_AGENT_STATES.has(a.state.replace(/^AGENT_STATE_/, ''))) n++;
			walk(a.children ?? []);
		}
	};
	walk(roots ?? []);
	return n;
}

/**
 * The agents the Agents dialog lists (IMM-2625). The roots (the main agent)
 * always show. A sub-agent that is stopped does not, and its children are
 * attached to its nearest ancestor that is shown, so a sub-agent still
 * running under a stopped parent stays in the tree. A failed one stays, until
 * a person dismisses it (the server then drops it from the live view). Every
 * other state shows, a lost one too, since it is the harness that is lost.
 * The input is not changed.
 */
export function shownAgents(roots: readonly LabAgent[]): LabAgent[] {
	const keep = (as: readonly LabAgent[]): LabAgent[] =>
		as.flatMap((a) => {
			const kids = keep(a.children ?? []);
			return a.state.replace(/^AGENT_STATE_/, '') === 'STOPPED' ? kids : [{ ...a, children: kids }];
		});
	return roots.map((r) => ({ ...r, children: keep(r.children ?? []) }));
}

/**
 * Whether a sub-agent shown in the dialog can be dismissed (IMM-2625): it
 * failed and every agent below it has finished too, as the server requires.
 */
export function dismissable(a: LabAgent): boolean {
	// A dispatched sub-agent (IMM-2899) is a session of its own: the parent's harness has no agent of that id to retire.
	if (a.session_id) return false;
	const name = (x: LabAgent) => x.state.replace(/^AGENT_STATE_/, '');
	const finished = (as: readonly LabAgent[]): boolean => as.every((c) => (name(c) === 'STOPPED' || name(c) === 'FAILED') && finished(c.children ?? []));
	return name(a) === 'FAILED' && finished(a.children ?? []);
}

/** The context fill as a whole percentage, or null when the window is unknown (IMM-2490). */
export function contextPercent(used: number, window: number): number | null {
	if (window <= 0) return null;
	return Math.round((used / window) * 100);
}

/**
 * Why the composer under an open session takes no message right now, in one word for the status row (IMM-2490),
 * which replaced the explanation lines: "Ended" when it takes no more messages (stopped, failed, gone), "Queued" while
 * its next turn waits for a provider slot, "Starting" until its harness first connects (IMM-2722). A dormant session (idle or interrupted, not running) takes a message,
 * which resumes it, so it has no word: the field's placeholder says "Message to resume" instead (`composerPlaceholder`).
 */
export function composerState(s: Conv, stopping = false): 'Ended' | 'Queued' | 'Starting' | null {
	if (resumable(s)) return null;
	if (!live(s)) return 'Ended';
	if (s.session.status === 'queued' && !stopping) return 'Queued';
	if (s.session.starting === true && !stopping) return 'Starting';
	return null;
}

/** The follow-up field's placeholder: on a dormant session, that a message resumes it (IMM-2490). */
export function composerPlaceholder(s: Conv): string | undefined {
	if (restarted(s)) return 'Message to start it with the current settings';
	return resumable(s) ? 'Message to resume' : undefined;
}

/**
 * Restarted and not yet relaunched (IMM-2641): the harness is down, the session idle, and the summary records
 * `end_reason` `restart`. Read from the stored summary, not from local state, so it holds across a reload. The
 * server clears the reason when the next message launches the harness, which ends this.
 */
export function restarted(s: Conv | null): boolean {
	return resumable(s) && s!.session.status === 'idle' && s!.session.summary?.end_reason === 'restart';
}

/** The line shown while `restarted`: what the person can expect. Pinned by test (IMM-2641). */
export const RESTARTED_NOTE = 'Restarted. Your next message starts it with the current settings.';

/**
 * Whether a session offers Stop (IMM-2491 review, shared with the Sessions dashboard since IMM-2496): one
 * stored running or queued has a run in flight; an idle one only when it is the open session and its
 * harness is up (`openAndLive`), since a list cannot tell a warm idle one from a dormant one, and stopping a
 * dormant one would end it for good. Stopped, failed and interrupted rows have nothing to stop.
 */
export function stoppable(status: string, openAndLive: boolean): boolean {
	if (status === 'running' || status === 'queued') return true;
	return status === 'idle' && openAndLive;
}

/**
 * The line a failed Stop shows (shared by the session controller and the Sessions dashboard): a 409 says the
 * session had already ended, or why it cannot be stopped; anything else is `describe`.
 */
export function stopFailureText(e: unknown): string {
	const conflict = e instanceof ApiError && e.status === 409 ? stopConflict(e) : null;
	if (conflict) return conflict.ended ? 'This session had already ended.' : conflict.text;
	return describe(e, 'Could not stop the session. Please try again.');
}

/**
 * The messages the stream shows (IMM-2585). The session read carries every message, but while older events
 * are not loaded a message from before the oldest one held would sit alone at the top with its events missing,
 * so it waits for its stretch (a queued or running one is shown regardless). With nothing older stored (or no events at all) every message shows.
 */
export function shownMessages(messages: SessionMessage[], events: LabEvent[], hasOlder: boolean): SessionMessage[] {
	if (!hasOlder || events.length === 0) return messages;
	const floor = Date.parse(events[0].received_at);
	if (Number.isNaN(floor)) return messages;
	return messages.filter((m) => {
		// A message still waiting or running is the present, however long ago it was sent.
		if (m.queued || m.completed_at === null) return true;
		const at = Date.parse(m.consumed_at ?? m.sent_at);
		return Number.isNaN(at) || at >= floor;
	});
}

/** What the live agents hold for the owner (IMM-2576): prompts and questions nobody has answered yet. */
export type Waiting = { permissions: LabPermissionRequest[]; questions: LabQuestionRequest[]; total: number };

/**
 * The permission requests and questions the live tree is waiting on. One whose
 * answer was sent (`answered`) is no longer waiting on the owner. No tree, or a
 * lost one, nothing waiting: a lost harness cannot take an answer.
 */
export function waitingFor(view: LabView | null | undefined): Waiting {
	const permissions: LabPermissionRequest[] = [];
	const questions: LabQuestionRequest[] = [];
	if (view && !view.lost) {
		const walk = (agents: LabAgent[]) => {
			for (const a of agents) {
				for (const p of a.permission_requests ?? []) if (!p.answered) permissions.push(p);
				for (const q of a.question_requests ?? []) if (!q.answered) questions.push(q);
				walk(a.children ?? []);
			}
		};
		walk(view.roots ?? []);
	}
	return { permissions, questions, total: permissions.length + questions.length };
}

/** The request ids waiting, for telling a new one from one already announced. */
export function waitingIDs(w: Waiting): string[] {
	return [...w.permissions.map((p) => p.request_id), ...w.questions.map((q) => q.request_id)];
}

/** The one line the live region says when something new waits (IMM-2576). */
export function waitingAnnouncement(w: Waiting, fresh: Set<string>): string {
	const p = w.permissions.filter((x) => fresh.has(x.request_id));
	const q = w.questions.filter((x) => fresh.has(x.request_id));
	const parts = [
		...p.map((x) => `permission to run ${x.tool_name || 'a tool'}`),
		...q.map((x) => (x.questions[0]?.question ? `a question: ${x.questions[0].question}` : 'a question'))
	];
	return parts.length === 0 ? '' : `Waiting for you: ${parts.join('; ')}`;
}

/**
 * The seq of the stored event an entry stands for (IMM-2585), the oldest of them for a folded tool call (whose
 * `json` is the array of its parts' events); undefined for a message. Entries older than the stretch the
 * session opened on are history, whichever shape they have.
 */
export function entrySeq(x: StreamEntry): number | undefined {
	if (x.source !== 'event') return undefined;
	const seqs = (Array.isArray(x.json) ? x.json : [x.json]).map((e) => (e as { seq?: number } | null)?.seq).filter((n): n is number => typeof n === 'number');
	return seqs.length === 0 ? undefined : Math.min(...seqs);
}

/** Whether an entry is from before `windowStart`, the oldest seq of the opening stretch (loaded by scrolling up). */
export function isOlderHistory(x: StreamEntry, windowStart: number): boolean {
	const seq = entrySeq(x);
	return seq !== undefined && seq < windowStart;
}

/** One provider and model pair of the Change model picker (IMM-2716). */
export interface ModelOption {
	/** The option's value: provider id and model, which no provider id or model id can collide in. */
	value: string;
	provider: string;
	model: string;
	/** What the picker shows: the provider's name and the model. */
	label: string;
	/** The pair the session runs on now. */
	current: boolean;
}

/** Whether the session's model and image may be changed (IMM-2716, IMM-2780, IMM-2781): not a single reply, not failed, not gone. */
export const launchChangeable = (s: Conv): boolean => !s.session.single_reply && s.session.status !== 'failed' && !s.gone;

/**
 * The pairs the project allows, provider by provider, with the session's own marked (IMM-2716). A session whose
 * pair the project no longer allows still lists it first, so the picker reads true; picking it again is no change.
 */
export function modelOptions(choices: ProjectProviderChoices, providerID: string | null, model: string): ModelOption[] {
	const out: ModelOption[] = [];
	for (const p of choices.providers)
		for (const m of p.models)
			out.push({ value: `${p.id}|${m}`, provider: p.id, model: m, label: `${p.name} · ${m}`, current: p.id === providerID && m === model });
	if (!out.some((o) => o.current) && providerID)
		out.unshift({ value: `${providerID}|${model}`, provider: providerID, model, label: model, current: true });
	return out;
}

/**
 * What a session runs on, for display (IMM-2959): "My Claude subscription: <name>" for a session on one of the caller's
 * own subscriptions, the name only and never the account's email; otherwise the provider's name. A subscription the
 * caller cannot see (another user's, or one since signed out or left out of the project) reads as the session's own
 * provider name, "Claude subscription". `subscriptions` may be undefined (a controller that never read them).
 */
export function sessionProviderLabel(
	subscriptions: { id: string; name: string }[] | undefined,
	session: { provider_name: string; subscription_id?: string }
): string {
	const sub = session.subscription_id ? subscriptions?.find((x) => x.id === session.subscription_id) : undefined;
	return sub?.name ?? session.provider_name;
}
