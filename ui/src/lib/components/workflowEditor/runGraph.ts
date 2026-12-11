import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import { deriveRunGraph, stateLabel, type ItemsView, type StepRunState, type StepRunView } from '$lib/workflowRunState';
import { joinKey, startKey } from './serverFlow';
import type { Flow } from './flow';

/**
 * IMM-3213: a run's state drawn on the editor's own cards. The run's snapshot is the saved workflow (the run starts
 * after a flush), so its step ids are the server ids the editor maps its cards to (`Ids.steps`: a step's own id, a
 * for-each row's id, and a parallel group's hidden `join:<row>` and `start:<row>`). Executions are read through
 * deriveRunGraph, with the latest execution of a step taken by `seq`.
 */
export interface CardRun {
	/** The server step it shows. */
	serverId: string;
	state: StepRunState;
	/** Plain words for `state`. */
	label: string;
	/** How many times it ran: a Repeat's round on its latest execution. */
	rounds: number;
	/** Its executions by `seq`; `last` is the latest. */
	executions: WorkflowRunStep[];
	last?: WorkflowRunStep;
	view: StepRunView;
}

/** IMM-3213: what a container row shows: a parallel group's branches done and its join, a for-each's items, a Repeat's round. */
export type RowRun =
	| { kind: 'parallel'; done: number; total: number; join?: CardRun }
	| { kind: 'foreach'; card?: CardRun; items?: ItemsView }
	| { kind: 'repeat'; rounds: number };

export interface RunGraph {
	/** By editor step id. */
	cards: Record<string, CardRun>;
	/** By editor row id. */
	rows: Record<string, RowRun>;
	/** The snapshot's steps are not the editor's: someone changed the workflow since the run started. */
	changed: boolean;
	/** The run has reached a final status. */
	ended: boolean;
}

/** IMM-3213: the server ids the editor's flow stands for, by editor id (steps, for-each rows, hidden join and start steps). */
function editorIds(flow: Flow, serverOf: (id: string) => string | undefined): Map<string, string | undefined> {
	const out = new Map<string, string | undefined>();
	flow.rows.forEach((row, i) => {
		if (row.forEach) out.set(row.id, serverOf(row.id));
		for (const s of row.steps) out.set(s.id, serverOf(s.id));
		const parallel = !row.forEach && !row.repeat && row.steps.length > 1 && (row.mode ?? 'parallel') === 'parallel';
		if (parallel) {
			out.set(joinKey(row.id), serverOf(joinKey(row.id)));
			// Only a first row's group has a hidden start (serverFlow itemsOf).
			if (i === 0) out.set(startKey(row.id), serverOf(startKey(row.id)));
		}
	});
	return out;
}

/**
 * IMM-3213: the run's state for each card and container row. `serverOf` maps an editor id to its server step id (the
 * page's `ids.steps`). An editor id the snapshot does not have, or a snapshot step the editor does not have, sets
 * `changed`; such ids are skipped.
 */
export function runGraph(flow: Flow, serverOf: (id: string) => string | undefined, run: Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps' | 'children'>): RunGraph {
	const bySeq = [...(run.steps ?? [])].sort((a, b) => a.seq - b.seq);
	const derived = deriveRunGraph({ ...run, steps: bySeq });
	const mapped = editorIds(flow, serverOf);
	const snapIds = new Set((run.snapshot?.steps ?? []).map((s) => s.id));
	const mine = new Set([...mapped.values()].filter((v): v is string => v !== undefined));
	const changed = [...mapped.values()].some((v) => v === undefined || !snapIds.has(v)) || [...snapIds].some((id) => !mine.has(id));

	const cards: Record<string, CardRun> = {};
	for (const [editorId, serverId] of mapped) {
		if (!serverId || !snapIds.has(serverId)) continue;
		const view = derived.steps[serverId];
		if (!view) continue;
		const executions = bySeq.filter((e) => e.step_id === serverId);
		cards[editorId] = { serverId, state: view.state, label: stateLabel[view.state], rounds: executions.length, executions, last: executions[executions.length - 1], view };
	}

	const rows: Record<string, RowRun> = {};
	for (const row of flow.rows) {
		if (row.forEach) {
			const card = cards[row.id];
			rows[row.id] = { kind: 'foreach', card, items: card?.view.items };
		} else if (row.repeat) {
			rows[row.id] = { kind: 'repeat', rounds: Math.max(0, ...row.steps.map((s) => cards[s.id]?.rounds ?? 0)) };
		} else if (row.steps.length > 1 && (row.mode ?? 'parallel') === 'parallel') {
			rows[row.id] = { kind: 'parallel', done: row.steps.filter((s) => cards[s.id]?.state === 'finished').length, total: row.steps.length, join: cards[joinKey(row.id)] };
		}
	}
	return { cards, rows, changed, ended: derived.ended };
}

/** IMM-3213: a run's status in the run bar's words. */
export const RUN_STATUS_LABEL: Record<WorkflowRunDetail['status'], string> = {
	pending: 'Pending',
	running: 'Running',
	waiting: 'Waiting for approval',
	finished: 'Finished',
	failed: 'Failed',
	cancelled: 'Cancelled'
};

/** IMM-3213: a duration in short words: 4s, 1m 05s, 2h 03m. */
export function formatDuration(ms: number): string {
	const s = Math.max(0, Math.floor(ms / 1000));
	if (s < 60) return `${s}s`;
	const m = Math.floor(s / 60);
	if (m < 60) return `${m}m ${String(s % 60).padStart(2, '0')}s`;
	return `${Math.floor(m / 60)}h ${String(m % 60).padStart(2, '0')}m`;
}

/** IMM-3213: from `from` to `to` (an ISO time each), or to `now` when `to` is absent; empty without `from`. */
export function elapsed(from: string | undefined, to: string | undefined, now: number): string {
	if (!from) return '';
	const start = Date.parse(from);
	if (Number.isNaN(start)) return '';
	const end = to ? Date.parse(to) : now;
	return formatDuration((Number.isNaN(end) ? now : end) - start);
}
