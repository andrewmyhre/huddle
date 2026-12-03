import type { ActivitySession, ActivitySubAgent, SessionDetail, LabEvent } from '$lib/api';
import { agentEventOf } from '$lib/agentEvent';
import { activityHref } from '$lib/routing';
import { sessionHref } from '$lib/sessions';

/**
 * The Activity side panel's rules (IMM-2155, mockup v5 in
 * the agreed Activity dashboard mockup): which row is selected, what the
 * panel reads for it, when Stop shows, where Open full view points, and
 * when the stream follows its end. Kept out of the component so each rule is
 * tested on its own.
 */

/** A row's identity: a session, or one of its sub-agents (agentID). */
export type ActivitySelection = { sessionID: string; agentID?: string };

/** Whether two selections name the same row. */
export function sameSelection(a: ActivitySelection | null, b: ActivitySelection | null): boolean {
	if (!a || !b) return a === b;
	return a.sessionID === b.sessionID && (a.agentID ?? '') === (b.agentID ?? '');
}

/**
 * The selected session's row in a fresh listing, or the last one seen when
 * the listing no longer has it (a filter hides it, or it fell off the page).
 * The panel keeps showing what it last knew rather than closing under the
 * reader: only the reader closes it.
 */
export function selectedRow(
	sessions: readonly ActivitySession[],
	sel: ActivitySelection | null,
	last: ActivitySession | null
): ActivitySession | null {
	if (!sel) return null;
	const hit = sessions.find((s) => s.id === sel.sessionID);
	if (hit) return hit;
	return last && last.id === sel.sessionID ? last : null;
}

/** The selected sub-agent's row in its session, if it is still listed. */
export function subAgentOf(row: ActivitySession | null, agentID: string | undefined): ActivitySubAgent | undefined {
	if (!row || !agentID) return undefined;
	return row.sub_agents.find((a) => a.id === agentID);
}

/** The events page size asked for; a full page means there may be more. */
export const PANEL_EVENTS_PAGE = 500;

/**
 * The most events the panel holds (IMM-2823). It read every event from the first and kept them all, so a panel left
 * open on a busy session grew for as long as the session ran. It now opens on about the newest PANEL_EVENTS_CAP and
 * drops the oldest past PANEL_EVENTS_CAP + PANEL_EVENTS_SLACK; the session page has the rest (it loads older history
 * on scroll), and the panel says so.
 */
export const PANEL_EVENTS_CAP = 1000;
/** How far past the cap the held events may run before the oldest are dropped, so a trim is a batch. */
export const PANEL_EVENTS_SLACK = 250;

/**
 * The limits keepNewest, firstReadAfter and the panel's paging loop apply. They start at the two constants above. A test may lower them so the
 * bound is exercised over a handful of rows, not a thousand (jsdom takes seconds to render those under CI load, IMM-2853);
 * the guards that apply them are the real ones either way.
 */
export interface PanelLimits {
	cap: number;
	slack: number;
	page: number;
}
export const panelLimits: PanelLimits = { cap: PANEL_EVENTS_CAP, slack: PANEL_EVENTS_SLACK, page: PANEL_EVENTS_PAGE };

/** Puts panelLimits back to the constants (a test's afterEach). */
export function resetPanelLimits(): void {
	panelLimits.cap = PANEL_EVENTS_CAP;
	panelLimits.slack = PANEL_EVENTS_SLACK;
	panelLimits.page = PANEL_EVENTS_PAGE;
}

/** The cursor of the panel's first read: about the newest PANEL_EVENTS_CAP events (seqs count events), not all of them. */
export function firstReadAfter(lastSeq: number | undefined): number {
	return Math.max(0, (lastSeq ?? 0) - panelLimits.cap);
}

/** The held events with the oldest dropped once more than PANEL_EVENTS_CAP + PANEL_EVENTS_SLACK are held; the same array otherwise. */
export function keepNewest<T>(events: T[]): T[] {
	return events.length > panelLimits.cap + panelLimits.slack ? events.slice(-panelLimits.cap) : events;
}

/**
 * Whether the session is in flight: the detail's view is non-null
 * exactly then, except before the harness has launched, while the status is
 * already running (sessionState's live()). Stop answers 409 otherwise.
 */
export function sessionLive(d: SessionDetail | null): boolean {
	return !!d && (d.view !== null || d.session.status === 'running' || d.session.status === 'queued');
}

/**
 * Whether the panel offers Stop: the session's own panel (a sub-agent is
 * stopped with its session, so its panel links back instead), the
 * session in flight, and /me allowing AgentMessages: Create in its
 * project (canStopSession), which is what the stop route checks.
 */
export function showsStop(opts: { agentID?: string; detail: SessionDetail | null; canStop: boolean }): boolean {
	return !opts.agentID && opts.canStop && sessionLive(opts.detail);
}

/**
 * Whether the session is being stopped (IMM-2263): its row, or the live view
 * of its detail, says stopping. Stop is disabled meanwhile, since a second
 * stop would only wait on the first.
 */
export function sessionStopping(row: Pick<ActivitySession, 'state'>, detail: SessionDetail | null): boolean {
	return row.state === 'stopping' || detail?.view?.stopping === true;
}

/**
 * A sub-agent's part of the stream: the events its harness attributed to it
 * (agent_event.agent_id). Messages are the user's turns to the root agent,
 * so they stay in the session's panel only.
 */
export function eventsOfAgent(events: readonly LabEvent[], agentID: string): LabEvent[] {
	return events.filter((e) => agentEventOf(e)?.agent_id === agentID);
}

/**
 * A session's full view (IMM-2187, `routes/[...path]`): under its project,
 * `/{project}/activity/{session}`, with the organization first when the
 * instance has several (routing.ts), and a sub-agent's at
 * `/{project}/activity/{session}/agents/{agent}`.
 */
export function fullViewHref(row: ActivitySession, multiOrg: boolean, agentID?: string): string {
	const project = { slug: row.project.slug, organization_slug: row.organization.slug };
	return activityHref(project, multiOrg, agentID ? { sessionID: row.id, agentID } : { sessionID: row.id });
}

/** A session's page (IMM-2401, IMM-2554): the Sessions page with it selected, the primary place to open it. */
export function sessionPageHref(row: ActivitySession): string {
	return sessionHref(row.id);
}

/** Whether Open full view links anywhere: the full view is served since IMM-2187. */
export const FULL_VIEW_READY = true;

/** How close to the end, in pixels, still counts as at the end. */
export const NEAR_END_PX = 40;

/** Whether a scroller is at (or within NEAR_END_PX of) its end. */
export function atEnd(el: { scrollHeight: number; scrollTop: number; clientHeight: number }): boolean {
	return el.scrollHeight - el.scrollTop - el.clientHeight < NEAR_END_PX;
}

/**
 * What the stream does when its entries change: follow the end only when the
 * reader was at it before the change; otherwise, if something was added,
 * show the "New events" pill and leave the scroll where the reader put it.
 */
export function onNewEntries(wasAtEnd: boolean, before: number, after: number): 'follow' | 'pill' | 'stay' {
	if (wasAtEnd) return 'follow';
	return after > before ? 'pill' : 'stay';
}

/** A task longer than this (or with more than three lines) offers Show all: about three lines of a phone panel. */
export const TASK_CLIP_CHARS = 150;

/** The longest a harness's input summary is (500 characters); a longer task ends in this mark. */
const CUT_MARK = '...';

/**
 * The string value of a top-level `"key":"..."` in a JSON object that may
 * have been cut short (a tool's input_summary is clipped to 500
 * characters, so it is not always valid JSON). Reads up to the closing
 * quote or the end of the text; undefined when the key is not there.
 */
function stringField(json: string, key: string): string | undefined {
	const m = new RegExp(`(?:^\\{|,)\\s*"${key}"\\s*:\\s*"`).exec(json);
	if (!m) return undefined;
	let out = '';
	for (let i = m.index + m[0].length; i < json.length; i++) {
		const c = json[i];
		if (c === '"') return out;
		if (c !== '\\') {
			out += c;
			continue;
		}
		const n = json[++i];
		if (n === undefined) break;
		if (n === 'u') {
			const hex = json.slice(i + 1, i + 5);
			if (/^[0-9a-fA-F]{4}$/.test(hex)) {
				out += String.fromCharCode(parseInt(hex, 16));
				i += 4;
				continue;
			}
			break;
		}
		out += { n: '\n', t: '\t', r: '\r', b: '\b', f: '\f' }[n] ?? n;
	}
	// Cut inside the value: what was read, then the mark when the summary's own mark is not already there.
	return out.endsWith(CUT_MARK) ? out : out + CUT_MARK;
}

/**
 * The task a sub-agent was given (IMM-2207): the `prompt` (else the
 * `description`) of the tool call that spawned it. The sub-agent's
 * agent_started names that call (parent_tool_call_id) and the parent's
 * tool_started for it carries the input, so the events the panel has
 * already read hold it; nothing new is on the wire. Empty when the agent
 * has no recorded spawning call, the call is not in the events read, or its
 * input has neither field.
 */
export function subAgentTask(
	events: readonly LabEvent[],
	agentID: string | undefined
): { text: string; source: 'prompt' | 'description' | '' } {
	const none = { text: '', source: '' as const };
	if (!agentID) return none;
	let callID = '';
	for (const e of events) {
		const ae = agentEventOf(e);
		if (ae?.agent_id === agentID && ae.agent_started) {
			callID = ae.agent_started.parent_tool_call_id ?? '';
			break;
		}
	}
	if (!callID) return none;
	for (const e of events) {
		const t = agentEventOf(e)?.tool_started;
		if (t?.tool_call_id !== callID) continue;
		const input = t.input_summary ?? '';
		// An empty or blank prompt is no task: fall back to the description.
		const prompt = (stringField(input, 'prompt') ?? '').trim();
		if (prompt) return { text: prompt, source: 'prompt' };
		const description = (stringField(input, 'description') ?? '').trim();
		return description ? { text: description, source: 'description' } : none;
	}
	return none;
}

/**
 * Whether a task may be clipped at three lines, judged from its text alone:
 * the fallback when the panel cannot measure its layout (a test DOM). The
 * panel measures the rendered text when it can, since a 100-character task
 * can wrap past three lines on a phone.
 */
export function maybeClipped(task: string): boolean {
	return task.length > TASK_CLIP_CHARS || task.split('\n').length > 3;
}
