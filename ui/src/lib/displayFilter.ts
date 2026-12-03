import type { DisplaySettings } from '$lib/api';
import { agentEventOf, type StreamEntry } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';

/**
 * The per-type filters of the session log (IMM-2013, docs/user-settings.md).
 * Each signed-in user's display settings decide which entries their own view
 * shows; the server always stores and serves every event, so another user's
 * view is untouched.
 */

/** A display setting: one show or hide switch. */
export type DisplayKey = keyof DisplaySettings;

/**
 * What a user who has saved no choice sees, and what the log shows until
 * the settings arrive or when they cannot be read. Lifecycle is off
 * (IMM-2702); it matches DefaultUserSettings in server/usersettings.go.
 */
export const DEFAULT_DISPLAY: DisplaySettings = { messages: true, thoughts: true, tool_uses: true, hooks: false, timestamps: false };

/** The switches in the order the controls show them. */
export const DISPLAY_KEYS: { key: DisplayKey; label: string }[] = [
	{ key: 'messages', label: 'Agent messages' },
	{ key: 'thoughts', label: 'Thoughts' },
	{ key: 'tool_uses', label: 'Tool uses' },
	{ key: 'hooks', label: 'Lifecycle' },
	{ key: 'timestamps', label: 'Timestamps' }
];

/**
 * The switch each stored event kind answers to. A kind left out, every
 * permission event and the user's own sent messages are always shown: a
 * sent message carries its turn's state (queued, unsent, interrupted, in
 * flight, failed), so hiding it would leave a stream with no turn boundaries.
 */
export const KIND_FLAG: Readonly<Record<string, DisplayKey>> = {
	message: 'messages',
	thought: 'thoughts',
	tool_started: 'tool_uses',
	tool_finished: 'tool_uses',
	// Live progress lines ("progress Read") repeat the tool rows, so they are lifecycle noise, not tool uses (IMM-2864).
	progress: 'hooks',
	hook: 'hooks',
	hello: 'hooks',
	agent_started: 'hooks',
	state_changed: 'hooks',
	turn_started: 'hooks',
	turn_completed: 'hooks',
	compaction: 'hooks',
	workspace_changed: 'hooks',
	usage: 'hooks',
	context_usage: 'hooks',
	prompt_consumed: 'hooks',
	agent_model_changed: 'hooks',
	background_tasks_changed: 'hooks',
	snapshot: 'hooks'
};

/**
 * Event kinds no switch hides, on purpose: agent questions (below) and, while
 * Tool uses is on, permission events (a settled one goes with its tool call
 * when it is off, IMM-2592), errors and endings that explain what happens next,
 * and the agent's own task list. Every AgentEvent kind is either here or in
 * KIND_FLAG; the test checks that against the .proto file, so a new kind has to be placed.
 */
export const ALWAYS_SHOWN: readonly string[] = [
	'permission_requested',
	'permission_resolved',
	'question_asked',
	'question_answered',
	'provider_error',
	'agent_finished',
	'task_updated'
];

/**
 * A permission prompt or its resolution. A prompt still held is never hidden:
 * a prompt nobody can see would hold the agent until it times out. Matched on the kind and on
 * the event body, so a kind name chosen elsewhere cannot slip through.
 */
export function isPermissionEntry(x: StreamEntry): boolean {
	if (x.kind.startsWith('permission')) return true;
	const ev = (x.json as { event?: { agent_event?: Record<string, unknown> } } | null)?.event?.agent_event;
	return !!ev && ('permission_requested' in ev || 'permission_resolved' in ev);
}

/**
 * An agent question or its answer (IMM-2015). Never hidden, for the same
 * reason as a permission prompt: an unseen unanswered question holds the
 * agent. Matched on the kind and on the event body.
 */
export function isQuestionEntry(x: StreamEntry): boolean {
	if (x.kind.startsWith('question')) return true;
	const ev = (x.json as { event?: { agent_event?: Record<string, unknown> } } | null)?.event?.agent_event;
	return !!ev && ('question_asked' in ev || 'question_answered' in ev);
}

/** The id of the permission request an entry asks, from its body: '' for any other entry, a resolution included. */
function askedRequestID(x: StreamEntry): string {
	return agentEventOf(x.json as LabEvent)?.permission_requested?.request_id || '';
}

/**
 * Whether the entry shows under these settings; null settings mean
 * DEFAULT_DISPLAY. `flags` is the kind mapping, KIND_FLAG unless a test swaps it.
 * `held` is the ids of the permission requests the live view still holds
 * (IMM-2592): with Tool uses off, a permission event shows only when it is
 * the request of a prompt still held, so a settled or stale one is hidden with
 * its tool call. With Tool uses on every permission event shows.
 */
export function isVisible(
	x: StreamEntry,
	display: DisplaySettings | null,
	flags: Readonly<Record<string, DisplayKey>> = KIND_FLAG,
	held: ReadonlySet<string> = NO_HELD
): boolean {
	const d = display ?? DEFAULT_DISPLAY;
	if (isPermissionEntry(x)) {
		if (d.tool_uses) return true;
		return held.has(askedRequestID(x));
	}
	if (isQuestionEntry(x)) return true;
	// A sent message has no event kind (kind ''), so no switch names it and
	// it always shows.
	const flag = flags[x.kind];
	return flag === undefined || d[flag];
}

const NO_HELD: ReadonlySet<string> = new Set();

/** The entries the signed-in user's settings show, in their order; null settings mean DEFAULT_DISPLAY; `held` as for `isVisible`. */
export function visibleEntries(entries: StreamEntry[], display: DisplaySettings | null, held: ReadonlySet<string> = NO_HELD): StreamEntry[] {
	return entries.filter((x) => isVisible(x, display, KIND_FLAG, held));
}

/** The kind of the client-built line that stands for a run of hidden tool calls (IMM-2864). */
export const TOOL_SUMMARY_KIND = 'tool_summary';

/** "Ran 3 tools" once every call of the run finished, "Running 3 tools" while any has not; "1 tool" for one (IMM-2948). */
export function toolRunText(n: number, running: boolean): string {
	return `${running ? 'Running' : 'Ran'} ${n} ${n === 1 ? 'tool' : 'tools'}`;
}

/**
 * Whether a summary's run is still running (IMM-2948): any of its calls is in the state the expanded rows draw a
 * wheel for (a folded call whose state is 'running'). A failed, denied or stopped call has finished. Members that
 * are not folded yet have no state, so they do not count.
 */
export function toolRunRunning(members: StreamEntry[] | undefined): boolean {
	return (members ?? []).some((m) => m.fold?.state === 'running');
}

/**
 * `shown` (what `visibleEntries` kept of `entries`) with Tool uses off summarised (IMM-2864): each run of hidden
 * tool calls (the tool_started entries between two shown entries) becomes one "Ran N tools" line where the run
 * began. Built here from the entries, so history and live read the same; with Tool uses on `shown` comes back as
 * it is. The line carries the run's entries as `members` (IMM-2896), which expanding it shows as tool calls. The line's key follows the run's first call, so it keeps its place as the count grows. Callers that count
 * what the filters show (history paging, new arrivals) keep using `shown`: a summary is not a new row.
 */
export function withToolSummary(entries: StreamEntry[], shown: StreamEntry[], display: DisplaySettings | null): StreamEntry[] {
	if ((display ?? DEFAULT_DISPLAY).tool_uses) return shown;
	const keep = new Set(shown);
	const out: StreamEntry[] = [];
	type Run = { at: number; first: StreamEntry; n: number; members: StreamEntry[] };
	const runs: Run[] = [];
	// The run each call and each permission request belongs to, so a result or a decision that arrives after the run
	// closed still joins its call (IMM-2896).
	const runOfCall = new Map<string, Run>();
	const runOfRequest = new Map<string, Run>();
	let run: Run | null = null;
	for (const x of entries) {
		if (keep.has(x)) {
			run = null;
			out.push(x);
		} else if (x.kind === 'turn_started' || x.kind === 'turn_completed') {
			// A turn boundary splits a run even when Lifecycle hides it (two tool-only turns are two lines).
			run = null;
		} else if (x.kind === 'tool_started') {
			if (!run) {
				run = { at: out.length, first: x, n: 0, members: [] };
				runs.push(run);
				out.push(x);
			}
			run.n++;
			run.members.push(x);
			if (x.toolCallID) runOfCall.set(x.toolCallID, run);
		} else if (x.kind === 'tool_finished') {
			runOfCall.get(x.toolCallID ?? '')?.members.push(x);
		} else if (x.kind === 'permission_requested') {
			// A settled request of a hidden call goes with that call.
			const r = agentEventOf(x.json as LabEvent)?.permission_requested;
			const owner = (r?.tool_call_id ? runOfCall.get(r.tool_call_id) : undefined) ?? run;
			if (owner) {
				owner.members.push(x);
				if (r?.request_id) runOfRequest.set(r.request_id, owner);
			}
		} else if (x.kind === 'permission_resolved') {
			const id = agentEventOf(x.json as LabEvent)?.permission_resolved?.request_id;
			if (id) runOfRequest.get(id)?.members.push(x);
		}
	}
	for (const r of runs) out[r.at] = toolSummaryEntry(r.first, r.n, r.members);
	return out;
}

function toolSummaryEntry(first: StreamEntry, n: number, members: StreamEntry[]): StreamEntry {
	return {
		key: `ts${first.key}`,
		source: 'event',
		at: first.at,
		type: 'tools',
		kind: TOOL_SUMMARY_KIND,
		detail: toolRunText(n, false),
		turn: null,
		fresh: false,
		attachments: 0,
		json: { kind: TOOL_SUMMARY_KIND, tool_uses: n },
		members
	};
}
