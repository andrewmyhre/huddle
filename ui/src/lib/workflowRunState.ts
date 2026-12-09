import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import { ANY_HANDLE } from '$lib/workflowCanvas';

/**
 * What a run's graph shows for each step and link (IMM-3174), worked out from the run read alone: the snapshot (the
 * steps and links as they were when the run started) and the executions. Pure, so the picture is the same whatever
 * the workflow has become since.
 *
 *   pending   no execution yet and the run is still live
 *   skipped   no execution and the run has ended: the step was never reached
 *   running   the step's latest execution is pending or running
 *   finished  the latest execution finished (its answer is shown)
 *   failed    the latest execution failed (its reason is shown)
 *   cancelled the latest execution was cancelled
 *
 * A step that ran more than once (a review loop) takes the state of its latest execution and shows its count.
 */
export type StepRunState = 'pending' | 'skipped' | 'running' | 'finished' | 'failed' | 'cancelled';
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
}

export interface RunGraphState {
	steps: Record<string, StepRunView>;
	/** By snapshot link: the link's index in the snapshot's links. */
	links: LinkRunState[];
	/** Whether the link from Start to the first step was followed. */
	start: LinkRunState;
	/** The run has reached a final status. */
	ended: boolean;
	/** The outputs (`stepID:handle`) whose explicit "ends the run" link the run ended through. */
	endedThrough: string[];
}

export const runEnded = (status: WorkflowRunDetail['status']) => status === 'finished' || status === 'failed' || status === 'cancelled';

/** The link the engine follows out of an execution: the chosen answer's, else Any's. */
function followed<L extends { from_step_id: string; answer_id?: string; to_step_id?: string }>(links: L[], e: WorkflowRunStep): L | undefined {
	const out = links.filter((l) => l.from_step_id === e.step_id);
	return (e.answer_id ? out.find((l) => l.answer_id === e.answer_id) : undefined) ?? out.find((l) => !l.answer_id);
}

export function deriveRunGraph(run: Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps'>): RunGraphState {
	const ended = runEnded(run.status);
	const execs = run.steps ?? [];
	const links = run.snapshot?.links ?? [];
	const steps: Record<string, StepRunView> = {};
	for (const s of run.snapshot?.steps ?? []) {
		const mine = execs.filter((e) => e.step_id === s.id);
		const last = mine[mine.length - 1];
		if (!last) {
			steps[s.id] = { state: ended ? 'skipped' : 'pending', count: 0, answer: '', error: '', chosen: [] };
			continue;
		}
		const state: StepRunState = last.status === 'finished' ? 'finished' : last.status === 'failed' ? 'failed' : last.status === 'cancelled' || (ended && (last.status === 'pending' || last.status === 'running')) ? 'cancelled' : 'running';
		steps[s.id] = {
			state,
			count: mine.length,
			answer: last.answer ?? '',
			error: last.error ?? '',
			sessionID: last.session_id || undefined,
			chosen: [...new Set(mine.filter((e) => e.status === 'finished').map((e) => followed(links, e)?.answer_id || (followed(links, e) ? ANY_HANDLE : e.answer_id || ANY_HANDLE)))]
		};
	}

	const taken = new Set<number>();
	const decided = new Set<string>();
	const pending = new Set<number>();
	const endedThrough: string[] = [];
	execs.forEach((e, i) => {
		if (e.status !== 'finished') return;
		decided.add(e.step_id);
		const l = followed(links, e);
		const next = execs[i + 1];
		if (l && next && l.to_step_id === next.step_id) taken.add(links.indexOf(l));
		else if (l && !next) pending.add(links.indexOf(l));
		if (l && !l.to_step_id && ended && i === execs.length - 1) endedThrough.push(`${e.step_id}:${l.answer_id || ANY_HANDLE}`);
	});
	const state = (i: number): LinkRunState => (taken.has(i) ? 'taken' : ended || (decided.has(links[i].from_step_id) && !pending.has(i)) ? 'dim' : 'open');
	const firstID = run.snapshot?.steps?.[0]?.id;
	const start: LinkRunState = firstID && execs.some((e) => e.step_id === firstID) ? 'taken' : ended ? 'dim' : 'open';
	return { steps, links: links.map((_, i) => state(i)), start, ended, endedThrough };
}

/** Plain words for a state, for the card and the list. */
export const stateLabel: Record<StepRunState, string> = {
	pending: 'Not started',
	skipped: 'Not reached',
	running: 'Running',
	finished: 'Done',
	failed: 'Failed',
	cancelled: 'Cancelled'
};
