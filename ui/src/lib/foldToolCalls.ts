import { agentEventOf, permissionResolutions, type FoldedCall, type StreamEntry } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';
import { summarizeTool } from '$lib/toolSummary';
import { toolRunRunning, toolRunText } from '$lib/displayFilter';

/**
 * What is stale in the stream (IMM-2588, `staleRequests` and `staleToolCalls`): request ids and tool call ids,
 * each with the reason in words. A stale request and a stale call count as settled, so the call folds.
 */
export type Stale = { requests: ReadonlyMap<string, string>; calls: ReadonlyMap<string, string> };
const NONE: Stale = { requests: new Map(), calls: new Map() };

/**
 * Folds each settled tool call of a stream into one entry (IMM-2571): its
 * permission request, the decision, the tool start and the result become one
 * row that expands to the entries it stands for. A call is settled when every
 * prompt of it is answered and, if the tool started and the prompts allowed
 * it, the tool finished. A call still waiting for an answer, or still
 * running, keeps its raw entries: a prompt waiting for the owner must stay
 * whole. Always on (IMM-2592): there is no option to show the raw events. Pure:
 * the input is not changed.
 */
export function foldToolCalls(entries: StreamEntry[], stale: Stale = NONE): StreamEntry[] {
	// A tool use summary (IMM-2896) folds its own run, so expanding it shows the same rows as with Tool uses on.
	if (entries.some((x) => x.members)) {
		// The line's detail (its tooltip) follows the folded calls' state, as the visible text does (IMM-2948).
		const inner = entries.map((x) => {
			if (!x.members) return x;
			const members = foldToolCalls(x.members, stale);
			const n = (x.json as { tool_uses?: number }).tool_uses;
			return { ...x, members, detail: n === undefined ? x.detail : toolRunText(n, toolRunRunning(members)) };
		});
		const outer = foldFlat(inner, stale);
		return outer;
	}
	return foldFlat(entries, stale);
}

function foldFlat(entries: StreamEntry[], stale: Stale): StreamEntry[] {
	const evs = entries.flatMap((x) => (x.source === 'event' ? [x.json as LabEvent] : []));
	const resolutions = permissionResolutions(evs);

	// The group (one tool call) of each entry, by entry index.
	const groupOf = new Map<number, string>();
	const requestGroup = new Map<string, string>();
	entries.forEach((x, i) => {
		if (x.source !== 'event') return;
		const ae = agentEventOf(x.json as LabEvent);
		if (x.kind === 'permission_requested') {
			const r = ae?.permission_requested;
			const g = r?.tool_call_id ? `call:${r.tool_call_id}` : r?.request_id ? `req:${r.request_id}` : '';
			if (!g) return;
			groupOf.set(i, g);
			if (r?.request_id) requestGroup.set(r.request_id, g);
		} else if ((x.kind === 'tool_started' || x.kind === 'tool_finished') && x.toolCallID) {
			groupOf.set(i, `call:${x.toolCallID}`);
		}
	});
	entries.forEach((x, i) => {
		if (x.kind !== 'permission_resolved') return;
		const id = agentEventOf(x.json as LabEvent)?.permission_resolved?.request_id;
		const g = id ? requestGroup.get(id) : undefined;
		if (g) groupOf.set(i, g);
	});

	const groups = new Map<string, number[]>();
	for (const [i, g] of groupOf) groups.set(g, [...(groups.get(g) ?? []), i]);

	const folded = new Map<number, StreamEntry>(); // first index of a group -> its row
	const dropped = new Set<number>();
	for (const idx of groups.values()) {
		idx.sort((a, b) => a - b);
		const row = foldGroup(idx.map((i) => entries[i]), resolutions, stale);
		if (!row) continue;
		folded.set(idx[0], row);
		for (const i of idx.slice(1)) dropped.add(i);
	}
	if (folded.size === 0) return entries;
	return entries.flatMap((x, i) => (folded.has(i) ? [folded.get(i)!] : dropped.has(i) ? [] : [x]));
}

function oneLine(s: string): string {
	return s.replace(/\s+/g, ' ').trim();
}

function foldGroup(parts: StreamEntry[], resolutions: ReturnType<typeof permissionResolutions>, stale: Stale): StreamEntry | null {
	const requests = parts.filter((p) => p.kind === 'permission_requested').map((p) => agentEventOf(p.json as LabEvent)?.permission_requested);
	const decided = requests.map((r) => (r?.request_id ? resolutions.get(r.request_id) : undefined));
	// A request nobody holds any more is settled, with the reason for its decision (IMM-2588).
	const staleWhy = requests.map((r, i) => (!decided[i] && r?.request_id ? stale.requests.get(r.request_id) : undefined));
	const open = decided.some((d, i) => !d && !staleWhy[i]);
	const started = parts.find((p) => p.kind === 'tool_started');
	const finished = parts.find((p) => p.kind === 'tool_finished');
	// A prompt still waiting for a person: the row holds the whole prompt below it (IMM-2681). With no tool_started
	// (the tool uses switch is off) the prompt stays a card of its own, as it always did.
	if (open && !started) return null;
	const stalled = started?.toolCallID ? stale.calls.get(started.toolCallID) : undefined;
	// A lone stale request or stalled call folds on its own; a lone start folds as a running call (IMM-2681); any
	// other group needs a second part.
	if (parts.length < 2 && !started && !staleWhy.some(Boolean) && !stalled) return null;
	const blocked = decided.some((d) => d && d.outcome !== 'allowed');
	if (!started && !finished && requests.length === 0) return null;

	const lastIdx = decided.length - 1;
	const last = lastIdx >= 0 ? decided[lastIdx] : undefined;
	let decision = '';
	if (last) decision = last.answeredBy === 'timeout' && last.outcome === 'denied' ? 'timed out' : last.outcome || 'closed';
	else if (lastIdx >= 0 && staleWhy[lastIdx]) decision = staleWhy[lastIdx]!;
	else if (stalled) decision = stalled;
	const req = requests[0];
	const name = started?.tool?.name || req?.tool_name || 'tool';
	const summary = oneLine(started?.tool?.input || req?.input_json || '');
	const failed = !!finished?.result?.failed || blocked;
	const first = parts[0];
	const inputJson = started?.tool?.inputJson || req?.input_json || '';
	// The start's own input first, the request's when the tool never started.
	let sum = summarizeTool(name, started?.tool?.inputJson ?? '', started?.tool?.input || '');
	if (!sum.target) sum = summarizeTool(name, req?.input_json ?? '');
	let state: FoldedCall['state'];
	if (open) state = 'pending';
	else if (blocked || finished?.result?.status === 'denied') state = 'denied';
	else if (finished?.result?.failed) state = 'failed';
	else if (finished) state = 'done';
	else if (stalled || staleWhy.some(Boolean)) state = 'stopped';
	else state = 'running';
	const fold: FoldedCall = {
		name,
		decision,
		summary: sum.target || summary,
		verb: sum.verb,
		failed,
		state,
		inputJson,
		output: finished?.result?.output ?? '',
		outputTruncated: !!finished?.result?.outputTruncated,
		error: finished?.result?.error ?? '',
		answeredBy: last?.answeredBy ?? '',
		answerer: last?.answerer ?? '',
		parts
	};
	return {
		key: `f${first.key}`,
		source: 'event',
		at: first.at,
		type: 'tool_call',
		kind: 'tool_call',
		detail: [name, decision, summary].filter(Boolean).join(' · '),
		turn: null,
		fresh: false,
		attachments: 0,
		json: parts.map((p) => p.json),
		fold
	};
}
