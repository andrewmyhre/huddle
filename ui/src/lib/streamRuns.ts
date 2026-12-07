import type { StreamEntry } from './agentEvent';
import { TOOL_SUMMARY_KIND, toolRunRunning } from './displayFilter';

/** One piece of the stream: a row as it is, or a run of tool calls and thoughts folded into one line (IMM-3105). */
export type StreamSegment =
	| { type: 'row'; x: StreamEntry }
	| { type: 'run'; key: string; items: StreamEntry[]; tools: number; thoughts: number; running: boolean };

/**
 * Whether an entry can be folded into a run: a thought, a tool call (folded or not), a tool result or a
 * "Ran N tools" summary. A call still waiting for a person (its permission prompt shows inside its row) is
 * never part of a run, and neither is anything else: messages, notices, errors, questions, permission
 * requests, sub-agent results and lifecycle rows all end a run and stay as their own rows.
 */
export function isRunMember(x: StreamEntry): boolean {
	if (x.fold) return x.fold.state !== 'pending';
	if (x.kind === TOOL_SUMMARY_KIND) return true;
	return x.kind === 'thought' || x.kind === 'tool_started' || x.kind === 'tool_finished';
}

/** How many tool calls an entry stands for. A result row stands for none: its call is counted, or is not in view. */
function toolsOf(x: StreamEntry): number {
	if (x.fold) return 1;
	if (x.kind === TOOL_SUMMARY_KIND) return (x.json as { tool_uses?: number } | null)?.tool_uses ?? x.members?.filter((m) => m.kind === 'tool_started').length ?? 0;
	return x.kind === 'tool_started' ? 1 : 0;
}

/** Whether an entry has a call still running. */
function runningOf(x: StreamEntry, finished: ReadonlySet<string>): boolean {
	if (x.fold) return x.fold.state === 'running';
	if (x.kind === TOOL_SUMMARY_KIND) return toolRunRunning(x.members);
	return x.kind === 'tool_started' && !!x.toolCallID && !finished.has(x.toolCallID);
}

/** "6 tools, 3 thoughts" (a zero count is left out). */
export function runText(tools: number, thoughts: number): string {
	const parts: string[] = [];
	if (tools > 0) parts.push(`${tools} ${tools === 1 ? 'tool' : 'tools'}`);
	if (thoughts > 0) parts.push(`${thoughts} ${thoughts === 1 ? 'thought' : 'thoughts'}`);
	return parts.join(', ');
}

/**
 * The rows (what the display filter already kept) with each stretch of two or more (tools plus thoughts) consecutive tool calls and
 * thoughts folded into one run. A lone call (or a lone thought) stays its own row. The run's key follows its first
 * entry, so it keeps its place and its open state as events arrive and the counts grow.
 */
export function groupRuns(rows: StreamEntry[]): StreamSegment[] {
	const finished = new Set(rows.flatMap((x) => (x.kind === 'tool_finished' && x.toolCallID ? [x.toolCallID] : [])));
	const out: StreamSegment[] = [];
	let cur: StreamEntry[] = [];
	const flush = () => {
		const tools = cur.reduce((n, x) => n + toolsOf(x), 0);
		const thoughts = cur.filter((x) => x.kind === 'thought').length;
		// One call (with its result row) or one thought is not worth a fold: it stays as it is.
		if (cur.length < 2 || tools + thoughts < 2) for (const x of cur) out.push({ type: 'row', x });
		else out.push({ type: 'run', key: `run:${cur[0].key}`, items: cur, tools, thoughts, running: cur.some((x) => runningOf(x, finished)) });
		cur = [];
	};
	for (const x of rows) {
		if (isRunMember(x)) cur.push(x);
		else {
			flush();
			out.push({ type: 'row', x });
		}
	}
	flush();
	return out;
}

const segKey = (s: StreamSegment) => (s.type === 'run' ? s.key : s.x.key);

/** A segment equal to the one `shown` holds under its key keeps that object, so an arrival re-renders only new and changed rows (IMM-2823). */
export function keepSegments(shown: Map<string, StreamSegment>, next: StreamSegment[]): StreamSegment[] {
	const out = next.map((s) => {
		const old = shown.get(segKey(s));
		if (old && old.type === s.type) {
			if (s.type === 'row' && old.type === 'row' && old.x === s.x) return old;
			if (
				s.type === 'run' &&
				old.type === 'run' &&
				old.tools === s.tools &&
				old.thoughts === s.thoughts &&
				old.running === s.running &&
				old.items.length === s.items.length &&
				old.items.every((x, i) => x === s.items[i])
			)
				return old;
		}
		return s;
	});
	shown.clear();
	for (const s of out) shown.set(segKey(s), s);
	return out;
}
