import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import { deriveRunGraph, stateLabel, type ItemView, type ItemsView, type StepRunState, type StepRunView } from '$lib/workflowRunState';
import { asCallForm, joinKey, startKey } from './serverFlow';
import { bodyOf, type Flow, type Row } from './flow';

/**
 * IMM-3213: a run's state drawn on the editor's own cards. The run's snapshot is the saved workflow (the run starts
 * after a flush), so its step ids are the server ids the editor maps its cards to (`Ids.steps`: a step's own id, a
 * for-each row's id, and a parallel group's hidden `join:<row>` and `start:<row>`). Executions are read through
 * deriveRunGraph, with the latest execution of a step taken by `seq`.
 * IMM-3229: a for-each body's cards take their state from the selected item's child run, whose snapshot keeps the real
 * step ids, so the same `serverOf` maps them.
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
	/** IMM-3229: the run the executions are of: the top run, or for a body step the selected item's child run. */
	runID?: string;
	/** IMM-3229: the step as that run's snapshot holds it (a gate's answers and fields). */
	step?: SnapStep;
}

type SnapStep = NonNullable<NonNullable<WorkflowRunDetail['snapshot']>['steps']>[number];
/** IMM-3229: one scope of a snapshot: the top run's steps and links, or a for-each step's `body`. */
type SnapScope = { steps?: SnapStep[] | null } | null | undefined;
/** The parts of a run read the graph needs; `id` names the run its cards' executions are of. */
export type RunRead = Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps' | 'children'> & { id?: string };

/**
 * IMM-3213: what a container row shows: a parallel group's branches done and its join, a for-each's items, a Repeat's round.
 * IMM-3229: a for-each's `selected` item (its index), keyed for the page by `key` (itemKey); `call`, in the call form,
 * that item's child run (the called workflow's run).
 */
export type RowRun =
	| { kind: 'parallel'; done: number; total: number; join?: CardRun }
	| { kind: 'foreach'; card?: CardRun; items?: ItemsView; waiting?: { index: number; runID: string }; key?: string; selected?: number; call?: { index: number; runID?: string; status: string } }
	| { kind: 'repeat'; rounds: number; state?: StepRunState };

export interface RunGraph {
	/** By editor step id. */
	cards: Record<string, CardRun>;
	/** By editor row id. */
	rows: Record<string, RowRun>;
	/** The snapshot's steps are not the editor's: someone changed the workflow since the run started. */
	changed: boolean;
	/** The run has reached a final status. */
	ended: boolean;
	/** IMM-3229: the child runs to read: each shown for-each body's selected item, at every depth reached so far. */
	follow: string[];
}

/** IMM-3229: what a body's cards are read from: child runs read so far by id, and each for-each's picked item by itemKey. */
export interface ItemRuns {
	children?: Readonly<Record<string, RunRead>>;
	selected?: Readonly<Record<string, number>>;
}

/** IMM-3229: a for-each's selection key: the run it ran in and its row, so a nested for-each picks afresh per outer item. */
export const itemKey = (runID: string | undefined, rowId: string) => `${runID ?? ''}:${rowId}`;

const LIVE_ITEM = new Set(['running', 'waiting']);

/** IMM-3229: the item shown when none is picked: the lowest running (or waiting) item, else the last started. */
export function defaultItem(list: readonly ItemView[]): number | undefined {
	const live = list.filter((i) => LIVE_ITEM.has(i.status));
	if (live.length > 0) return Math.min(...live.map((i) => i.index));
	const started = list.filter((i) => i.runID);
	return started.length > 0 ? Math.max(...started.map((i) => i.index)) : undefined;
}

/**
 * IMM-3213: the server ids one scope's rows stand for, by editor id (steps, for-each rows, hidden join and start steps).
 * IMM-3229: one scope only, its first row's group holding the hidden start (serverFlow itemsOf); bodies are walked apart.
 */
function scopeIds(rows: Row[], serverOf: (id: string) => string | undefined): Map<string, string | undefined> {
	const out = new Map<string, string | undefined>();
	rows.forEach((row, i) => {
		if (row.forEach) out.set(row.id, serverOf(row.id));
		for (const s of row.steps) out.set(s.id, serverOf(s.id));
		const parallel = !row.forEach && !row.repeat && row.steps.length > 1 && (row.mode ?? 'parallel') === 'parallel';
		if (parallel) {
			out.set(joinKey(row.id), serverOf(joinKey(row.id)));
			if (i === 0) out.set(startKey(row.id), serverOf(startKey(row.id)));
		}
	});
	return out;
}

/**
 * IMM-3213: the run's state for each card and container row. `serverOf` maps an editor id to its server step id (the
 * page's `ids.steps`). An editor id the snapshot does not have, or a snapshot step the editor does not have, sets
 * `changed`; such ids are skipped.
 * IMM-3229: each scope is matched on its own: the top level against the run's snapshot, a body against its selected
 * item's child snapshot once read (else the for-each's `body` in its run's snapshot). A body's cards come from that
 * child run (`items.children`); a nested for-each reads its items from that child's `children`. `follow` lists the
 * child runs to read for that.
 */
export function runGraph(flow: Flow, serverOf: (id: string) => string | undefined, run: RunRead, items: ItemRuns = {}): RunGraph {
	// IMM-3224: rows at every depth, so an unsaved body step counts toward `changed`. IMM-3225: a call form's body (its
	// one Workflow step, `callKey`) is no server step: it is the for-each's own call, so it is read as the server holds it.
	const folded = asCallForm(flow);
	const out: RunGraph = { cards: {}, rows: {}, changed: false, ended: deriveRunGraph(run).ended, follow: [] };
	walk(folded.rows, run.snapshot, run, serverOf, items, out);
	return out;
}

/** IMM-3229: one scope's cards and rows from `run` (absent: a body whose item's run is not read yet), then its bodies. */
function walk(rows: Row[], snap: SnapScope, run: RunRead | undefined, serverOf: (id: string) => string | undefined, items: ItemRuns, out: RunGraph) {
	const mapped = scopeIds(rows, serverOf);
	const snapSteps = snap?.steps ?? [];
	const snapIds = new Set(snapSteps.map((s) => s.id));
	const mine = new Set([...mapped.values()].filter((v): v is string => v !== undefined));
	if ([...mapped.values()].some((v) => v === undefined || !snapIds.has(v)) || [...snapIds].some((id) => !mine.has(id))) out.changed = true;

	if (run) {
		const bySeq = [...(run.steps ?? [])].sort((a, b) => a.seq - b.seq);
		const derived = deriveRunGraph({ ...run, steps: bySeq });
		for (const [editorId, serverId] of mapped) {
			if (!serverId || !snapIds.has(serverId)) continue;
			const view = derived.steps[serverId];
			if (!view) continue;
			const executions = bySeq.filter((e) => e.step_id === serverId);
			const step = snapSteps.find((s) => s.id === serverId);
			out.cards[editorId] = { serverId, state: view.state, label: stateLabel[view.state], rounds: executions.length, executions, last: executions[executions.length - 1], view, runID: run.id, step };
		}
	}

	for (const row of rows) {
		if (row.forEach) {
			const card = out.cards[row.id];
			const list = card?.view.items?.list ?? [];
			// The first item whose child run waits for an answer (a gate in it), so the pill can link to that run.
			const waiting = list.find((i) => i.status === 'waiting' && i.runID);
			const key = itemKey(run?.id, row.id);
			const picked = items.selected?.[key];
			const selected = picked !== undefined && list.some((i) => i.index === picked) ? picked : defaultItem(list);
			const item = list.find((i) => i.index === selected);
			const body = bodyOf(row.forEach);
			const callForm = body.length === 0 && row.forEach.workflowId !== null;
			const snapStep = snapSteps.find((s) => s.id === serverOf(row.id));
			const r: RowRun = { kind: 'foreach', card, items: card?.view.items, waiting: waiting?.runID ? { index: waiting.index, runID: waiting.runID } : undefined, key, selected };
			out.rows[row.id] = r;
			if (callForm) {
				// The called workflow's run is another workflow's: its status is in the children, nothing to read.
				if (item) r.call = { index: item.index, runID: item.runID, status: item.status };
				if ((snapStep?.body?.steps ?? []).length > 0) out.changed = true;
				continue;
			}
			const child = item?.runID ? items.children?.[item.runID] : undefined;
			if (item?.runID) out.follow.push(item.runID);
			walk(body, child?.snapshot ?? snapStep?.body, child ? { ...child, id: child.id ?? item?.runID } : undefined, serverOf, items, out);
		} else if (row.repeat) {
			// The round's state is that of the step that ran last (the highest `seq`).
			const ran = row.steps.map((s) => out.cards[s.id]).filter((c): c is CardRun => c?.last !== undefined);
			const latest = ran.reduce<CardRun | undefined>((a, c) => (!a || c.last!.seq > a.last!.seq ? c : a), undefined);
			out.rows[row.id] = { kind: 'repeat', rounds: Math.max(0, ...row.steps.map((s) => out.cards[s.id]?.rounds ?? 0)), state: latest?.state };
		} else if (row.steps.length > 1 && (row.mode ?? 'parallel') === 'parallel') {
			out.rows[row.id] = { kind: 'parallel', done: row.steps.filter((s) => out.cards[s.id]?.state === 'finished').length, total: row.steps.length, join: out.cards[joinKey(row.id)] };
		}
	}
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

/**
 * IMM-3213: how long a run has taken: from its start (`started_at` when it has one, else `created_at`) to now while it
 * is live, or to its end (`finished_at`, else `updated_at`) once ended. Empty for an ended run when a time is missing or
 * the end is before the start, never a misleading 0s.
 */
export function runElapsed(run: { created_at?: string; started_at?: string | null; finished_at?: string | null; updated_at?: string | null }, live: boolean, now: number): string {
	const from = run.started_at || run.created_at;
	const to = live ? undefined : run.finished_at || run.updated_at;
	if (!from || (!live && !to)) return '';
	const start = Date.parse(from);
	const end = to ? Date.parse(to) : now;
	if (Number.isNaN(start) || Number.isNaN(end)) return '';
	// A live run's clock may lag its start a moment; an ended run that ends before it starts has no honest time.
	if (end < start) return live ? formatDuration(0) : '';
	return formatDuration(end - start);
}
