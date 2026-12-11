import type {
	BackgroundTask,
	SessionMessage,
	LabAgent,
	LabEvent,
	LabPermissionRequest,
	LabQuestionRequest,
	LabView
} from '$lib/api';
import { providerErrorText, rawProviderError } from '$lib/providerError';
import { backgroundWaitText } from '$lib/sessions';

/**
 * The protobuf JSON (proto field names) of a FromHarness agent event, as far
 * as the UI reads it. The session
 * stream reads a one-line detail for each kind from it. Enums arrive as
 * their names (AGENT_STATE_WORKING) and default values are left out.
 */
/** The structured part of a workflow notice (IMM-3093); each code sets the fields it needs. */
export type WorkflowNoticeJSON = {
	workflow?: string;
	step?: string;
	step_number?: number;
	step_count?: number;
	answer?: string;
	next_step?: string;
	inputs?: { label: string; value: string }[];
	outcome?: string;
	steps_run?: number;
	reason?: string;
	/** The parallel branch the step ran in (IMM-3165); absent in the root branch. */
	branch?: string;
	/** An approval gate's message and who answered it (IMM-3179). */
	message?: string;
	answered_by?: string;
};

export type AgentEventJSON = {
	hello?: { harness_kind?: string; harness_version?: string };
	/** A server notice (IMM-2464): something about the launch, such as egress it could not apply. */
	notice?: { code?: string; text?: string; action?: string; actor?: string; detail?: string; workflow?: WorkflowNoticeJSON };
	/** What became of one linked repository's clone at launch (IMM-3041). */
	repo_clone?: { repository?: string; path?: string; status?: string; reason?: string };
	/** A project volume the session's pod mounts (IMM-3182). */
	/** run is the session generation of the run that stored it (IMM-3183); a
	 * resumed run with no mounts stores one with only run, a marker. */
	volume_mount?: { name?: string; path?: string; read_only?: boolean; run?: number };
	agent_event?: {
		agent_id?: string;
		at?: string;
		agent_started?: { parent_agent_id?: string; parent_tool_call_id?: string; name?: string; model?: string };
		state_changed?: { state?: string; reason?: string; activity?: string };
		agent_finished?: { state?: string; error?: string };
		tool_started?: { tool_call_id?: string; name?: string; input_summary?: string; input_json?: string; input_truncated?: boolean };
		tool_finished?: { tool_call_id?: string; status?: string; error?: string; output?: string; output_truncated?: boolean };
		turn_started?: { turn_id?: string; prompt_id?: string };
		turn_completed?: {
			turn_id?: string;
			prompt_id?: string;
			success?: boolean;
			error?: string;
			failure?: string;
			/** Who cancelled the turn and when (IMM-2452), on a TURN_FAILURE_CANCELLED. */
			cancellation?: { by?: string; at?: string };
		};
		message?: { text?: string };
		// IMM-2013: the model's reasoning, apart from its answer.
		thought?: { text?: string };
		hook?: { name?: string };
		provider_error?: { status_code?: number; kind?: string; message?: string; retrying?: boolean };
		/** request_id and error (IMM-2455): set on a compaction a person asked for; error when it failed. */
		compaction?: { phase?: string; trigger?: string; request_id?: string; error?: string };
		/** How full the context is (IMM-2455); protojson writes int64 as a decimal string. */
		agent_model_changed?: { model?: string };
		/** The agent's whole live background list (IMM-2926); empty when none is left. */
		background_tasks_changed?: { tasks?: { task_id?: string; kind?: string; description?: string }[] };
		context_usage?: { used_tokens?: string; window_tokens?: string; estimated?: boolean; model?: string };
		workspace_changed?: { cwd?: string; worktree_path?: string; worktree_removed?: boolean };
		task_updated?: { task_id?: string; subject?: string; status?: string };
		progress?: { summary?: string; last_tool?: string };
		permission_requested?: PermissionRequestedJSON;
		permission_resolved?: { request_id?: string; outcome?: string; answered_by?: string; answerer?: string; rule?: string };
		// IMM-2015: a question the agent asked, and how it was answered.
		question_asked?: QuestionAskedJSON;
		question_answered?: QuestionAnsweredJSON;
		// protojson writes int64 as a decimal string.
		usage?: {
			input_tokens?: string;
			output_tokens?: string;
			cache_read_tokens?: string;
			cache_write_tokens?: string;
			cost_usd?: number;
			model?: string;
			turn_id?: string;
		};
	};
};

/** A PermissionRequested as protobuf JSON (IMM-2011): a tool call held for a decision. */
export type PermissionRequestedJSON = {
	request_id?: string;
	tool_call_id?: string;
	tool_name?: string;
	input_json?: string;
	input_truncated?: boolean;
	suggestions?: { suggestion_id?: string; allow?: boolean; rule?: string }[];
};

/** A QuestionAsked as protobuf JSON (IMM-2015): questions the agent is holding for an answer. */
export type QuestionAskedJSON = {
	request_id?: string;
	tool_call_id?: string;
	questions?: {
		question?: string;
		header?: string;
		multi_select?: boolean;
		options?: { label?: string; description?: string }[];
	}[];
};

/** A QuestionAnswered as protobuf JSON (IMM-2015): what was answered, by whom, and what the agent was told. */
export type QuestionAnsweredJSON = {
	request_id?: string;
	outcome?: string;
	answers?: { question?: string; selected?: string[]; custom?: string; discuss?: boolean; answer?: string }[];
	answered_by?: string;
	answerer?: string;
};

/**
 * How a question ended, from its QuestionAnswered (IMM-2015): the outcome,
 * what answered it (a person, or the timeout that answers an unanswered
 * question, IMM-2177) and, for a person, who.
 */
export type QuestionResolution = {
	outcome: 'answered' | 'cancelled' | '';
	answeredBy: 'person' | 'timeout' | '';
	answerer: string;
	answers: { question: string; selected: string[]; custom: string; discuss: boolean; answer: string }[];
	/** When the answer was stored. */
	at: string;
};

/** The QuestionAsked of a stored event, if it is one. */
export function questionAskedOf(e: LabEvent): QuestionAskedJSON | undefined {
	return agentEventOf(e)?.question_asked;
}

/** How each question in events ended, by request id, from the harness's QuestionAnswered. */
export function questionResolutions(events: LabEvent[]): Map<string, QuestionResolution> {
	const out = new Map<string, QuestionResolution>();
	for (const e of events) {
		const r = agentEventOf(e)?.question_answered;
		if (!r?.request_id) continue;
		const outcome = enumName(r.outcome, 'QUESTION_OUTCOME_');
		const by = enumName(r.answered_by, 'PERMISSION_ANSWERER_');
		out.set(r.request_id, {
			outcome: outcome === 'answered' || outcome === 'cancelled' ? outcome : '',
			answeredBy: by === 'person' || by === 'timeout' ? by : '',
			answerer: r.answerer ?? '',
			answers: (r.answers ?? []).map((a) => ({
				question: a.question ?? '',
				selected: a.selected ?? [],
				custom: a.custom ?? '',
				discuss: a.discuss ?? false,
				answer: a.answer ?? ''
			})),
			at: e.received_at
		});
	}
	return out;
}

/**
 * How a permission request ended, from its PermissionResolved (IMM-2011):
 * the outcome, what decided it (a person, a rule, or the timeout that denies
 * an unanswered prompt, IMM-2012) and, for a person, who.
 */
export type PermissionResolution = {
	outcome: 'allowed' | 'denied' | 'cancelled' | '';
	answeredBy: 'person' | 'rule' | 'timeout' | 'auto' | 'auto_edits' | '';
	answerer: string;
	/** The project rule that allowed the call, such as `Bash(npm test:*)`, when `answeredBy` is `rule` (IMM-2417). */
	rule?: string;
};

/** The PermissionRequested of a stored event, if it is one. */
export function permissionRequestOf(e: LabEvent): PermissionRequestedJSON | undefined {
	return agentEventOf(e)?.permission_requested;
}

/**
 * How each permission request in events ended, by request id, from the
 * harness's PermissionResolved, which is the record of the outcome.
 */
export function permissionResolutions(events: LabEvent[]): Map<string, PermissionResolution> {
	const out = new Map<string, PermissionResolution>();
	for (const e of events) {
		const r = agentEventOf(e)?.permission_resolved;
		if (!r?.request_id) continue;
		const outcome = enumName(r.outcome, 'PERMISSION_OUTCOME_');
		const by = enumName(r.answered_by, 'PERMISSION_ANSWERER_');
		out.set(r.request_id, {
			outcome: outcome === 'allowed' || outcome === 'denied' || outcome === 'cancelled' ? outcome : '',
			answeredBy: by === 'person' || by === 'rule' || by === 'timeout' || by === 'auto' || by === 'auto_edits' ? by : '',
			answerer: r.answerer ?? '',
			rule: r.rule ?? ''
		});
	}
	return out;
}

/** The agent event inside a stored event, if it is one. */
export function agentEventOf(e: LabEvent): AgentEventJSON['agent_event'] {
	return (e.event as AgentEventJSON | null)?.agent_event;
}

/** One line of a session's stream: a sent message or a stored event. */
export type StreamEntry = {
	/** Stable across polls: `m<n>` for a message, `e<seq>` for an event. */
	key: string;
	source: 'message' | 'event';
	/**
	 * When it happened: an event's received_at, and a message's consumed_at
	 * once the agent has taken it in (IMM-2209), its sent_at until then. A
	 * message folded into a running turn so shows where the agent picked it
	 * up, not where it was typed.
	 */
	at: string;
	/** `user`, `assistant`, or the event kind. */
	type: string;
	/** The event kind, for an event. */
	kind: string;
	/** One line: the message text, the hook name, or the event type. */
	detail: string;
	/**
	 * For a message: its turn's state; queued until the agent takes it in
	 * (IMM-2209), unsent once the session ended before it did, and
	 * interrupted when it ended mid-turn (IMM-2017), and cancelled when a
	 * person cancelled its turn (IMM-2452), which is not a failure.
	 */
	turn: 'queued' | 'unsent' | 'interrupted' | 'open' | 'ok' | 'failed' | 'cancelled' | null;
	/**
	 * For a message: it asked for a fresh turn (IMM-2221), which saw none of
	 * the session's earlier turns.
	 */
	fresh: boolean;
	/**
	 * For a provider error or a failed turn the app classified (IMM-2751): the
	 * SDK's message verbatim, shown beneath the friendly `detail`. Never in
	 * live announcements, which stay friendly-only.
	 */
	rawError?: string;
	/** For a message: how many attachments it carries (IMM-2220); 0 otherwise. */
	attachments: number;
	/** The full row: the stored event or the message, for the expanded view. */
	json: unknown;
	/** The full, untruncated text of a message, assistant message or thought (IMM-2400); markdown. */
	text?: string;
	/** For a tool_started or tool_finished: the call id, so the pair can be shown together. */
	toolCallID?: string;
	/** For a tool_started: the tool's name and its full input as the harness sent it. */
	tool?: { name: string; input: string; inputJson: string; inputTruncated: boolean };
	/** For a tool_finished: the outcome name (succeeded, failed, denied) and error text. */
	result?: { status: string; error: string; failed: boolean; output: string; outputTruncated: boolean };
	/**
	 * Only on a folded tool call (IMM-2571, foldToolCalls): the entries it stands
	 * for, in stream order, which expanding the row shows as they were.
	 */
	fold?: FoldedCall;
	/**
	 * Only on a tool use summary (IMM-2896, withToolSummary): the hidden entries of its run, in stream order; foldToolCalls
	 * folds them into call rows, which expanding the summary shows.
	 */
	members?: StreamEntry[];
};

/** One tool call folded into one row: its request, decision and result. */
export type FoldedCall = {
	name: string;
	/** What the permission decided: allowed, denied, cancelled, timed out; empty when the call needed no prompt. */
	decision: string;
	/** What the call acted on, on one line: the command, path, pattern or first argument (IMM-2681). */
	summary: string;
	/** The verb before it: "Ran", "Read", the tool's name, or "server: tool" for an MCP tool (IMM-2681). */
	verb: string;
	/** The call errored or was denied. */
	failed: boolean;
	/** Where the call stands (IMM-2681): `pending` is held for a person, `stopped` never finished because its agent ended. */
	state: 'pending' | 'running' | 'done' | 'failed' | 'denied' | 'stopped';
	/** The whole input as JSON, when the call carries it. */
	inputJson: string;
	/** The tool's output and error, empty until it finishes. */
	output: string;
	outputTruncated: boolean;
	error: string;
	/** Who decided the last permission: a person (and which), a rule, Auto mode; empty when no prompt. */
	answeredBy: string;
	answerer: string;
	parts: StreamEntry[];
};

/** Collapse whitespace so a multi-line text reads as one line. */
function oneLine(s: string): string {
	return s.replace(/\s+/g, ' ').trim();
}

/**
 * A message's turn state. The server stores a message's turn id as soon as
 * its turn starts (IMM-2017), so on a session no longer in flight
 * (`live` false) a message with no completion was interrupted mid-turn if it
 * has a turn id, and never reached the agent if it has none. A message the
 * agent has not taken in is queued, live or not: an idle or interrupted
 * session sends it when it resumes, on its own (IMM-2209).
 */
function turnOf(m: SessionMessage, live: boolean): StreamEntry['turn'] {
	if (m.queued) return 'queued';
	if (m.completed_at === null) {
		if (live) return 'open';
		return m.turn_id === '' ? 'unsent' : 'interrupted';
	}
	if (m.success === false) return m.failure === 'cancelled' ? 'cancelled' : 'failed';
	return 'ok';
}

function fromMessage(m: SessionMessage, live: boolean): StreamEntry {
	return {
		key: `m${m.n}`,
		source: 'message',
		at: m.consumed_at ?? m.sent_at,
		type: 'user',
		kind: '',
		detail: oneLine(m.message),
		turn: turnOf(m, live),
		fresh: m.fresh === true,
		attachments: m.attachments?.length ?? 0,
		json: m,
		text: m.message
	};
}

/** An enum name without its prefix, in lower case: AGENT_STATE_WORKING is working. */
function enumName(v: string | undefined, prefix: string): string {
	return (v ?? '').replace(prefix, '').toLowerCase();
}

/** A turn id short enough for one line. */
function shortID(id: string | undefined): string {
	const s = id ?? '';
	return s.length > 12 ? s.slice(0, 8) : s;
}

/** Joins the present parts with a separator. */
function join(sep: string, ...parts: (string | undefined)[]): string {
	return parts.filter((p) => !!p).join(sep);
}

/**
 * What the events seen so far say about tools and agents, so a ToolFinished
 * can name its tool and an agent event can name its agent and parent.
 */
type Names = { tools: Map<string, string>; agents: Map<string, string> };

/**
 * The most useful short field of an event, on one line: a message's text, a
 * hook's name, a tool's name with its input or outcome, an agent's new state,
 * an agent's name and parent, a provider's error, a turn's id and outcome, a
 * harness's kind and version. Empty for anything else.
 */
/**
 * A context reading as words (IMM-2455): "about 41,000 of 200,000 tokens
 * (21%)", "about" when the harness estimated it, and only the tokens when it
 * gave no window.
 */
export function contextFillText(used: number, window: number, estimated: boolean): string {
	const n = (x: number) => x.toLocaleString('en-US');
	const tokens = `${estimated ? 'about ' : ''}${n(used)}`;
	if (window <= 0) return `${tokens} tokens`;
	return `${tokens} of ${n(window)} tokens (${Math.round((used / window) * 100)}%)`;
}

function detailOf(e: LabEvent, names: Names): string {
	const j = e.event as AgentEventJSON | null;
	const ae = j?.agent_event;
	const agent = (id: string | undefined) => (id ? (names.agents.get(id) ?? id) : '');
	switch (e.kind) {
		case 'message':
			return ae?.message?.text ?? '';
		case 'thought':
			return ae?.thought?.text ?? '';
		case 'hook':
			return ae?.hook?.name ?? '';
		case 'tool_started': {
			const t = ae?.tool_started;
			if (t?.tool_call_id && t.name) names.tools.set(t.tool_call_id, t.name);
			return join(': ', t?.name, t?.input_summary);
		}
		case 'tool_finished': {
			const t = ae?.tool_finished;
			const name = (t?.tool_call_id && names.tools.get(t.tool_call_id)) || t?.tool_call_id;
			return join(': ', join(' ', name, enumName(t?.status, 'TOOL_STATUS_')), t?.error);
		}
		case 'state_changed': {
			const c = ae?.state_changed;
			return join(', ', enumName(c?.state, 'AGENT_STATE_'), enumName(c?.activity, 'ACTIVITY_'), c?.reason);
		}
		case 'agent_started': {
			const a = ae?.agent_started;
			const name = a?.name || ae?.agent_id;
			if (ae?.agent_id && a?.name) names.agents.set(ae.agent_id, a.name);
			const parent = a?.parent_agent_id ? `under ${agent(a.parent_agent_id)}` : '';
			return join(' ', name, parent);
		}
		case 'agent_finished': {
			const f = ae?.agent_finished;
			return join(': ', join(' ', agent(ae?.agent_id), enumName(f?.state, 'AGENT_STATE_')), f?.error);
		}
		case 'provider_error': {
			const p = ae?.provider_error;
			return join(' ', p?.status_code ? String(p.status_code) : '', providerErrorText(p?.message) || p?.kind);
		}
		case 'compaction': {
			const c = ae?.compaction;
			return join(': ', join(', ', enumName(c?.phase, 'COMPACTION_PHASE_'), enumName(c?.trigger, 'COMPACTION_TRIGGER_')), c?.error);
		}
		case 'agent_model_changed':
			return join(' ', agent(ae?.agent_id), 'model', ae?.agent_model_changed?.model);
		case 'background_tasks_changed': {
			const tasks = ae?.background_tasks_changed?.tasks ?? [];
			if (tasks.length === 0) return join(' ', agent(ae?.agent_id), 'no background tasks');
			// The stored event is protojson: BACKGROUND_TASK_KIND_SHELL, not the API's shell.
			const kind = (t: { kind?: string }) => (enumName(t.kind, 'BACKGROUND_TASK_KIND_') || 'other') as BackgroundTask['kind'];
			return join(' ', agent(ae?.agent_id), backgroundWaitText(tasks.map((t) => ({ kind: kind(t) }))));
		}
		case 'context_usage': {
			const u = ae?.context_usage;
			return contextFillText(Number(u?.used_tokens ?? 0), Number(u?.window_tokens ?? 0), u?.estimated === true);
		}
		case 'workspace_changed': {
			const w = ae?.workspace_changed;
			const worktree = w?.worktree_path ? join(' ', w.worktree_removed ? 'removed worktree' : 'worktree', w.worktree_path) : '';
			return join(', ', w?.cwd, worktree);
		}
		case 'task_updated': {
			const t = ae?.task_updated;
			return join(': ', enumName(t?.status, 'TASK_STATUS_'), t?.subject || t?.task_id);
		}
		case 'progress': {
			// The summary when the SDK sent one; Claude sends it only with
			// agentProgressSummaries on, so fall back to the last tool.
			const p = ae?.progress;
			return p?.summary || p?.last_tool || '';
		}
		case 'permission_requested': {
			const p = ae?.permission_requested;
			return join(': ', p?.tool_name, p?.input_json);
		}
		case 'permission_resolved':
			return enumName(ae?.permission_resolved?.outcome, 'PERMISSION_OUTCOME_');
		case 'question_asked':
			return (ae?.question_asked?.questions ?? []).map((q) => q.question ?? '').join(' / ');
		case 'question_answered': {
			const q = ae?.question_answered;
			const answers = (q?.answers ?? []).map((a) => (a.discuss ? 'discuss' : (a.answer ?? ''))).join(' / ');
			return join(': ', join(' by ', enumName(q?.outcome, 'QUESTION_OUTCOME_'), q?.answerer), answers);
		}
		case 'usage': {
			// The model, tokens in and out, and the cost when the SDK gave one.
			const u = ae?.usage;
			const tokens = u?.input_tokens || u?.output_tokens ? `${u?.input_tokens ?? 0} in, ${u?.output_tokens ?? 0} out` : '';
			const cost = u?.cost_usd ? `$${u.cost_usd.toFixed(4)}` : '';
			return join(', ', u?.model, tokens, cost);
		}
		case 'turn_started':
			return shortID(ae?.turn_started?.turn_id);
		case 'turn_completed': {
			const t = ae?.turn_completed;
			// A person's cancel (IMM-2452) is not a failure: it reads cancelled, with when.
			if (t?.failure === 'TURN_FAILURE_CANCELLED') return join(' ', shortID(t.turn_id), 'cancelled', t.cancellation?.at ? `at ${t.cancellation.at}` : '');
			return join(': ', join(' ', shortID(t?.turn_id), t?.success ? 'ok' : 'failed'), providerErrorText(t?.error));
		}
		case 'hello':
			return join(' ', j?.hello?.harness_kind, j?.hello?.harness_version);
		case 'notice':
			return j?.notice?.text ?? '';
		case 'repo_clone':
			return repoCloneText(j?.repo_clone);
		case 'volume_mount':
			return volumeMountText(j?.volume_mount);
		default:
			return '';
	}
}

/** The audit line of one repository's clone (IMM-3041): the check mark says it worked, the cross says why not. */
export function repoCloneText(c: { repository?: string; path?: string; status?: string; reason?: string } | undefined): string {
	const repo = c?.repository ?? '';
	const path = c?.path ?? '';
	switch (c?.status) {
		case 'cloning':
			return `Cloning ${repo}\u2026`;
		case 'cloned':
			return c.reason ? `Cloned ${repo} to ${path} (${c.reason}) \u2713` : `Cloned ${repo} to ${path} \u2713`;
		case 'updated':
			return `Updated ${repo} in ${path} \u2713`;
		default:
			return `Failed: ${c?.reason || 'the repository could not be cloned'} (${repo} at ${path}) \u2717`;
	}
}

/** The line of one mounted project volume (IMM-3182), with the check mark of a clone that worked (IMM-3183). */
export function volumeMountText(m: { name?: string; path?: string; read_only?: boolean } | undefined): string {
	return `Mounted volume ${m?.name ?? ''} at ${m?.path ?? ''}${m?.read_only ? ' (read-only)' : ''} \u2713`;
}

function fromEvent(e: LabEvent, names: Names, live = true): StreamEntry {
	const type = e.kind === 'message' ? 'assistant' : e.kind;
	// A `cloning` line still standing when the run is not live never got its outcome (the pod died):
	// it reads as interrupted, in the error tone, rather than as work in progress forever.
	const rc = (e.event as AgentEventJSON | null)?.repo_clone;
	const interruptedClone = e.kind === 'repo_clone' && rc?.status === 'cloning' && !live;
	const detail = interruptedClone ? oneLine(`Interrupted: cloning ${rc?.repository ?? ''} to ${rc?.path ?? ''} did not finish \u2717`) : oneLine(detailOf(e, names));
	const entry: StreamEntry = { key: `e${e.seq}`, source: 'event', at: e.received_at, type, kind: e.kind, detail, turn: null, fresh: false, attachments: 0, json: e };
	const ae = (e.event as AgentEventJSON | null)?.agent_event;
	if (e.kind === 'provider_error') entry.rawError = rawProviderError(ae?.provider_error?.message);
	else if (e.kind === 'turn_completed' && ae?.turn_completed?.failure !== 'TURN_FAILURE_CANCELLED') entry.rawError = rawProviderError(ae?.turn_completed?.error);
	if (e.kind === 'repo_clone') {
		const failed = interruptedClone || rc?.status === 'failed';
		entry.result = { status: failed ? 'failed' : 'ok', error: '', failed, output: '', outputTruncated: false };
	}
	// A mounted volume reads like a clone that worked (IMM-3183): the same ok result.
	if (e.kind === 'volume_mount') entry.result = { status: 'ok', error: '', failed: false, output: '', outputTruncated: false };
	if (e.kind === 'message') entry.text = ae?.message?.text ?? '';
	else if (e.kind === 'thought') entry.text = ae?.thought?.text ?? '';
	else if (e.kind === 'tool_started') {
		const t = ae?.tool_started;
		entry.toolCallID = t?.tool_call_id ?? '';
		entry.tool = { name: t?.name ?? '', input: t?.input_summary ?? '', inputJson: t?.input_json ?? '', inputTruncated: t?.input_truncated === true };
	} else if (e.kind === 'tool_finished') {
		const t = ae?.tool_finished;
		entry.toolCallID = t?.tool_call_id ?? '';
		const status = enumName(t?.status, 'TOOL_STATUS_');
		entry.result = { status, error: t?.error ?? '', failed: !!t?.error || status === 'errored' || status === 'denied', output: t?.output ?? '', outputTruncated: t?.output_truncated === true };
	}
	return entry;
}

/**
 * The session as one chronological stream: messages by consumed_at
 * (sent_at until the agent takes one in) and events by received_at,
 * heartbeats left out. A tie keeps the message first
 * (it was sent before the events it caused), then each source's own order.
 */
export function sessionStream(messages: SessionMessage[], events: LabEvent[], live = true): StreamEntry[] {
	// Events are in seq order, so a tool or agent is named before it finishes.
	const names: Names = { tools: new Map(), agents: new Map() };
	// A repository's `cloning` line is replaced by its final one (IMM-3043),
	// keyed by repository and path: only the last report of each stays.
	const lastClone = new Map<string, number>();
	const cloneKey = (e: LabEvent) => {
		const c = (e.event as AgentEventJSON | null)?.repo_clone;
		return `${c?.repository ?? ''}\u0000${c?.path ?? ''}`;
	};
	for (const e of events) if (e.kind === 'repo_clone') lastClone.set(cloneKey(e), e.seq);
	// Each run lists the volumes again (IMM-3182): only the latest run's
	// mounts show (IMM-3183), by the run the newest volume_mount event names,
	// so an unlinked volume stops reading as mounted. A marker (no name) only
	// names its run. Within the run, one line per volume and path stays, the
	// last. Events stored before runs were named share one run, undefined.
	const mountOf = (e: LabEvent) => (e.event as AgentEventJSON | null)?.volume_mount;
	const mountKey = (e: LabEvent) => `${mountOf(e)?.name ?? ''}\u0000${mountOf(e)?.path ?? ''}`;
	let latestRun: number | undefined;
	let latestSeq = -Infinity;
	for (const e of events) {
		if (e.kind === 'volume_mount' && e.seq > latestSeq) [latestSeq, latestRun] = [e.seq, mountOf(e)?.run];
	}
	const lastMount = new Map<string, number>();
	for (const e of events) {
		if (e.kind === 'volume_mount' && mountOf(e)?.run === latestRun && mountOf(e)?.name) lastMount.set(mountKey(e), e.seq);
	}
	const all = [
		...messages.map((m, i) => ({ entry: fromMessage(m, live), rank: 0, i })),
		...events
			.filter(
				(e) =>
					e.kind !== 'heartbeat' &&
					(e.kind !== 'repo_clone' || lastClone.get(cloneKey(e)) === e.seq) &&
					(e.kind !== 'volume_mount' || lastMount.get(mountKey(e)) === e.seq)
			)
			.map((e, i) => ({ entry: fromEvent(e, names, live), rank: 1, i }))
	];
	const ms = (iso: string) => {
		const t = Date.parse(iso);
		return Number.isNaN(t) ? Number.POSITIVE_INFINITY : t;
	};
	all.sort((a, b) => ms(a.entry.at) - ms(b.entry.at) || a.rank - b.rank || a.i - b.i);
	// The clone audit reads at the start of the session (IMM-3041), whenever
	// the harness got round to reporting it, under the volume mounts (IMM-3182).
	const mounts = all.filter((x) => x.entry.type === 'volume_mount');
	const clones = all.filter((x) => x.entry.type === 'repo_clone');
	if (clones.length === 0 && mounts.length === 0) return all.map((x) => x.entry);
	return [...mounts, ...clones, ...all.filter((x) => x.entry.type !== 'repo_clone' && x.entry.type !== 'volume_mount')].map((x) => x.entry);
}

/**
 * The permission requests the live view's agents hold, by request id
 * (IMM-2011): the ones that can still be answered. Every agent of the tree
 * counts, a sub-agent's included.
 */
export function heldPermissions(view: LabView | null | undefined): Map<string, LabPermissionRequest> {
	const out = new Map<string, LabPermissionRequest>();
	const walk = (agents: LabAgent[]) => {
		for (const a of agents) {
			for (const p of a.permission_requests ?? []) out.set(p.request_id, p);
			walk(a.children ?? []);
		}
	};
	walk(view?.roots ?? []);
	return out;
}

/** The questions the live view's agents hold, by request id (IMM-2015), like heldPermissions. */
export function heldQuestions(view: LabView | null | undefined): Map<string, LabQuestionRequest> {
	const out = new Map<string, LabQuestionRequest>();
	const walk = (agents: LabAgent[]) => {
		for (const a of agents) {
			for (const q of a.question_requests ?? []) out.set(q.request_id, q);
			walk(a.children ?? []);
		}
	};
	walk(view?.roots ?? []);
	return out;
}
