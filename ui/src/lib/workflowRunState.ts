import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import { branchName } from '$lib/workflowBranch';

/** The handle of a step's Any outcome: the link that is followed whatever the answer. */
const ANY_HANDLE = 'any';

/**
 * What a run's graph shows for each step and link (IMM-3174), worked out from the run read alone: the snapshot (the
 * steps and links as they were when the run started) and the executions. Pure, so the picture is the same whatever
 * the workflow has become since.
 *
 *   pending   no execution yet and the run is still live
 *   skipped   no execution and the run has ended: the step was never reached
 *   running   the step's latest execution is pending or running
 *   waiting   the latest execution is an approval gate nobody has answered yet (IMM-3179)
 *   finished  the latest execution finished (its answer is shown)
 *   failed    the latest execution failed (its reason is shown)
 *   cancelled the latest execution was cancelled
 *
 * A step that ran more than once (a review loop) takes the state of its latest execution and shows its count.
 *
 * Parallel branches (IMM-3169, ADR 0005 4.2): several steps may be running at once (`running` lists them), an output
 * with several links follows all of them, and a step inside a split carries a branch label, worked out from the
 * snapshot's links alone until the step has run, then the branch path the run read carries (IMM-3181). A sub-workflow
 * step shows its child run, a for-each step its items (progress and a list), both from the run's `children` and the
 * step's output; a join that is still waiting says how many of its branches have not finished.
 */
export type StepRunState = 'pending' | 'skipped' | 'running' | 'waiting' | 'finished' | 'failed' | 'cancelled';
/** taken: the run followed it; dim: the run decided the step and went elsewhere (or ended); open: not decided yet. */
export type LinkRunState = 'taken' | 'dim' | 'open';

export interface StepRunView {
	state: StepRunState;
	/** How many times the step ran. */
	count: number;
	/** The latest execution's answer (the label chosen, Any when none matched); empty until it answered. */
	answer: string;
	error: string;
	/** The latest execution's session, when it still has one. */
	sessionID?: string;
	/** Output handle ids the run chose: an answer's id, or the Any handle. */
	chosen: string[];
	/** Which branch of a parallel split the step sits in, such as "Branch 2 of 3"; absent outside any split. */
	branch?: string;
	/** The step's kind, as the snapshot has it. */
	kind?: string;
	/** A sub-workflow step: the child run it started (IMM-3181). */
	child?: ChildRunView;
	/** A for-each step: its items and progress (IMM-3181). */
	items?: ItemsView;
	/** A join that has not run: how many of the branches leading to it are not finished yet. */
	waiting?: { open: number; total: number };
}

export interface ChildRunView {
	id: string;
	status: string;
	workflowName: string;
	error: string;
}

export interface ItemView {
	index: number;
	/** Absent for an item that was skipped (it never started a run). */
	runID?: string;
	status: string;
	/** IMM-3229: the item a body's child run is for, as the run's `children` carry it (cut to 500 characters). */
	item?: string;
}

export interface ItemsView {
	/** Items known so far: the list's length once the step finished, the runs started so far before. */
	total: number;
	finished: number;
	/** Failed or cancelled. */
	failed: number;
	skipped: number;
	/** Pending or running. */
	running: number;
	/** Whether the step has finished, so `total` is the whole list. */
	complete: boolean;
	list: ItemView[];
	/**
	 * IMM-3228 (ADR 0006 3.5): how many entries a body for-each's output `yields` holds, once the step has finished.
	 * Unset before then, and for a call form (whose output has `items`, not `yields`).
	 */
	yields?: number;
}

export interface RunGraphState {
	steps: Record<string, StepRunView>;
	/** By snapshot link: the link's index in the snapshot's links. */
	links: LinkRunState[];
	/** Whether the link from Start to the first step was followed. */
	start: LinkRunState;
	/** The run has reached a final status. */
	ended: boolean;
	/** The steps whose latest execution is running or pending, in the snapshot's order: several at once means parallel branches are live. */
	running: string[];
	/** The outputs (`stepID:handle`) whose explicit "ends the run" link the run ended through. */
	endedThrough: string[];
}

export const runEnded = (status: WorkflowRunDetail['status']) => status === 'finished' || status === 'failed' || status === 'cancelled';

type Linkish = { from_step_id: string; answer_id?: string | null; to_step_id?: string | null };

/** The links the engine follows out of an execution: every link of the chosen answer, else every link of Any (a split follows all of them). */
function followedAll<L extends Linkish>(links: L[], e: WorkflowRunStep): L[] {
	const out = links.filter((l) => l.from_step_id === e.step_id);
	const own = e.answer_id ? out.filter((l) => l.answer_id === e.answer_id) : [];
	return own.length > 0 ? own : out.filter((l) => !l.answer_id);
}

/**
 * The branch label of each step inside a split (ADR 0005 4.2): an output with several step links starts a branch at
 * each target, in the snapshot's order, and a branch reaches on through the links until a join (which belongs to the
 * parent). A step in nested splits takes the innermost, the smallest branch that holds it.
 */
export function branchLabels(steps: { id: string; kind?: string }[], links: Linkish[]): Record<string, string> {
	const isJoin = new Set(steps.filter((s) => s.kind === 'join').map((s) => s.id));
	const best: Record<string, { label: string; size: number }> = {};
	const outputs = new Map<string, Linkish[]>();
	for (const l of links) {
		if (!l.to_step_id) continue;
		const k = `${l.from_step_id}:${l.answer_id ?? ''}`;
		outputs.set(k, [...(outputs.get(k) ?? []), l]);
	}
	for (const group of outputs.values()) {
		if (group.length < 2) continue;
		const source = group[0].from_step_id;
		group.forEach((first, i) => {
			const seen = new Set<string>();
			const todo = [first.to_step_id as string];
			while (todo.length > 0) {
				const id = todo.pop() as string;
				if (seen.has(id) || id === source || isJoin.has(id)) continue;
				seen.add(id);
				for (const l of links) if (l.from_step_id === id && l.to_step_id) todo.push(l.to_step_id);
			}
			const label = `Branch ${i + 1} of ${group.length}`;
			for (const id of seen) if (!best[id] || seen.size < best[id].size) best[id] = { label, size: seen.size };
		});
	}
	return Object.fromEntries(Object.entries(best).map(([id, b]) => [id, b.label]));
}

type ItemOut = { index?: number; run_id?: string; status?: string };

/** The items of a for-each step, from the run's children of its latest execution and the step's own output (the output also has the skipped items). */
export function deriveItems(last: WorkflowRunStep, children: NonNullable<WorkflowRunDetail['children']>): ItemsView {
	const byIndex = new Map<number, ItemView>();
	for (const c of children.filter((c) => c.parent_step_execution_id === last.id)) byIndex.set(c.item_index, { index: c.item_index, runID: c.id, status: c.status, ...(c.item !== undefined ? { item: c.item } : {}) });
	// The stored output is exactly {answer, output: {items, count, ...}}.
	const inner = (last.output as { output?: { items?: ItemOut[]; count?: number; yields?: unknown[] } } | null | undefined)?.output;
	const stored = Array.isArray(inner?.items) ? inner.items : [];
	for (const it of stored) {
		if (typeof it.index !== 'number') continue;
		const known = byIndex.get(it.index);
		byIndex.set(it.index, { index: it.index, runID: it.run_id || known?.runID, status: it.status ?? known?.status ?? 'pending', ...(known?.item !== undefined ? { item: known.item } : {}) });
	}
	const list = [...byIndex.values()].sort((a, b) => a.index - b.index);
	const n = (f: (s: string) => boolean) => list.filter((i) => f(i.status)).length;
	const complete = last.status === 'finished';
	return {
		total: complete && typeof inner?.count === 'number' ? inner.count : list.length,
		finished: n((x) => x === 'finished'),
		failed: n((x) => x === 'failed' || x === 'cancelled'),
		skipped: n((x) => x === 'skipped'),
		running: n((x) => x === 'pending' || x === 'running' || x === 'waiting'),
		complete,
		list,
		...(complete && Array.isArray(inner?.yields) ? { yields: inner.yields.length } : {})
	};
}

export function deriveRunGraph(run: Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps'> & { children?: WorkflowRunDetail['children'] }): RunGraphState {
	const ended = runEnded(run.status);
	const execs = run.steps ?? [];
	const links = run.snapshot?.links ?? [];
	const steps: Record<string, StepRunView> = {};
	const labels = branchLabels((run.snapshot?.steps ?? []) as { id: string; kind?: string }[], links);
	for (const s of run.snapshot?.steps ?? []) {
		const mine = execs.filter((e) => e.step_id === s.id);
		const last = mine[mine.length - 1];
		if (!last) {
			steps[s.id] = { state: ended ? 'skipped' : 'pending', count: 0, answer: '', error: '', chosen: [], branch: labels[s.id], kind: (s as { kind?: string }).kind };
			continue;
		}
		// A sub-workflow or for-each step whose child run waits at a gate waits too (ADR 0005 4.7).
		const childWaits = !ended && last.status === 'running' && (run.children ?? []).some((c) => c.parent_step_execution_id === last.id && c.status === 'waiting');
		const state: StepRunState = (last.status === 'waiting' && !ended) || childWaits ? 'waiting' : last.status === 'finished' ? 'finished' : last.status === 'failed' ? 'failed' : last.status === 'cancelled' || (ended && (last.status === 'pending' || last.status === 'running' || last.status === 'waiting')) ? 'cancelled' : 'running';
		steps[s.id] = {
			state,
			count: mine.length,
			answer: last.answer ?? '',
			error: last.error ?? '',
			sessionID: last.session_id || undefined,
			chosen: [...new Set(mine.filter((e) => e.status === 'finished').map((e) => followedAll(links, e)[0]?.answer_id || (followedAll(links, e).length > 0 ? ANY_HANDLE : e.answer_id || ANY_HANDLE)))],
			// The branch path the run read carries wins over the snapshot-derived label.
			branch: last.branch ? branchName(last.branch, (q) => execs.find((e) => e.seq === q)?.step_name) : labels[s.id],
			kind: last.step_kind ?? (s as { kind?: string }).kind
		};
		const kids = run.children ?? [];
		if (steps[s.id].kind === 'sub_workflow') {
			const c = kids.find((k) => k.parent_step_execution_id === last.id);
			if (c) steps[s.id].child = { id: c.id, status: c.status, workflowName: c.workflow_name, error: c.error };
		} else if (steps[s.id].kind === 'for_each') steps[s.id].items = deriveItems(last, kids);
	}
	// A join that has not run waits for the branches leading to it.
	for (const s of run.snapshot?.steps ?? []) {
		if (steps[s.id].kind !== 'join' || steps[s.id].count > 0 || ended) continue;
		const from = new Set(links.filter((l) => l.to_step_id === s.id).map((l) => l.from_step_id));
		if (from.size > 0) steps[s.id].waiting = { open: [...from].filter((id) => steps[id]?.state !== 'finished').length, total: from.size };
	}

	const taken = new Set<number>();
	const decided = new Set<string>();
	const pending = new Set<number>();
	const endedThrough: string[] = [];
	execs.forEach((e, i) => {
		if (e.status !== 'finished') return;
		decided.add(e.step_id);
		// Every link a finished step follows is taken once its target has run after it, and open until then.
		for (const l of followedAll(links, e)) {
			if (l.to_step_id && execs.slice(i + 1).some((x) => x.step_id === l.to_step_id)) taken.add(links.indexOf(l));
			else if (l.to_step_id) pending.add(links.indexOf(l));
			else if (ended) endedThrough.push(`${e.step_id}:${l.answer_id || ANY_HANDLE}`);
		}
	});
	const state = (i: number): LinkRunState => (taken.has(i) ? 'taken' : ended || (decided.has(links[i].from_step_id) && !pending.has(i)) ? 'dim' : 'open');
	const firstID = run.snapshot?.steps?.[0]?.id;
	const start: LinkRunState = firstID && execs.some((e) => e.step_id === firstID) ? 'taken' : ended ? 'dim' : 'open';
	const running = (run.snapshot?.steps ?? []).filter((s) => steps[s.id]?.state === 'running').map((s) => s.id);
	return { steps, links: links.map((_, i) => state(i)), start, ended, running, endedThrough };
}

/** Plain words for a state, for the card and the list. */
export const stateLabel: Record<StepRunState, string> = {
	pending: 'Not started',
	skipped: 'Not reached',
	running: 'Running',
	waiting: 'Waiting for approval',
	finished: 'Done',
	failed: 'Failed',
	cancelled: 'Cancelled'
};

/** A for-each step's progress in plain words: "2 of 5 done, 1 failed, 0 skipped". */
export function itemsProgress(i: ItemsView): string {
	return `${i.finished} of ${i.total}${i.complete ? '' : ' so far'} done, ${i.failed} failed, ${i.skipped} skipped`;
}
