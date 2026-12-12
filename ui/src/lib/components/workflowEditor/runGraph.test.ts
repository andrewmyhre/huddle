import { describe, expect, it } from 'vitest';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import type { Flow, StepNode } from './flow';
import { elapsed, formatDuration, runElapsed, runGraph } from './runGraph';
import { callKey, joinKey, startKey } from './serverFlow';

// IMM-3213: a run's executions mapped onto the editor's cards and containers.

const node = (id: string): StepNode => ({ id, title: id.toUpperCase(), prompt: `do ${id}`, outcomes: [] });

/** Plan; a Repeat of Draft and Review; a parallel group of Left and Right; a for-each. */
const flow: Flow = {
	rows: [
		{ id: 'row-1', steps: [node('a')] },
		{ id: 'row-2', steps: [node('b'), node('c')], repeat: { untilOutcomeId: 'saved-answer-ok' } },
		{ id: 'row-3', steps: [node('d'), node('e')], mode: 'parallel' },
		{ id: 'row-4', steps: [], forEach: { stepId: 'a', fieldId: 'saved-a-items', concurrency: 2, workflowId: 'w-2', inputMap: {}, name: 'Each item' } }
	]
};
/** The editor's ids to server ids, as fromServer leaves them: a for-each row and a join by their own keys. */
const server = new Map<string, string>([
	['a', 'a'],
	['b', 'b'],
	['c', 'c'],
	['d', 'd'],
	['e', 'e'],
	[joinKey('row-3'), 'j'],
	['row-4', 'fe']
]);
const serverOf = (id: string) => server.get(id);
const snapshot = (ids = ['a', 'b', 'c', 'd', 'e', 'j', 'fe']) =>
	({ steps: ids.map((id, i) => ({ id, name: id, position: i, kind: id === 'j' ? 'join' : id === 'fe' ? 'for_each' : 'prompt' })), links: [] }) as unknown as WorkflowRunDetail['snapshot'];

let seq = 0;
function exec(step: string, status: WorkflowRunStep['status'], extra: Partial<WorkflowRunStep> = {}): WorkflowRunStep {
	const kind = step === 'j' ? 'join' : step === 'fe' ? 'for_each' : 'prompt';
	return { id: `x-${seq}`, seq: seq++, step_id: step, step_name: step, step_kind: kind, status, answer: '', error: '', branch: '', created_at: '', ...extra } as WorkflowRunStep;
}
const run = (status: WorkflowRunDetail['status'], steps: WorkflowRunStep[], extra: Partial<WorkflowRunDetail> = {}) =>
	({ status, snapshot: snapshot(), steps, children: [], ...extra }) as unknown as Pick<WorkflowRunDetail, 'status' | 'snapshot' | 'steps' | 'children'>;

describe('runGraph (IMM-3213)', () => {
	it('gives a prompt step the state of its latest execution, and steps not run yet as pending, then not reached once the run ends', () => {
		const live = runGraph(flow, serverOf, run('running', [exec('a', 'running', { started_at: '2026-12-11T10:00:00Z' })]));
		expect(live.changed).toBe(false);
		expect(live.cards.a).toMatchObject({ serverId: 'a', state: 'running', label: 'Running', rounds: 1 });
		expect(live.cards.a.last?.started_at).toBe('2026-12-11T10:00:00Z');
		expect(live.cards.b).toMatchObject({ state: 'pending', rounds: 0 });
		expect(live.cards.b.last).toBeUndefined();

		const over = runGraph(flow, serverOf, run('failed', [exec('a', 'failed', { error: 'boom' })]));
		expect(over.ended).toBe(true);
		expect(over.cards.a).toMatchObject({ state: 'failed', label: 'Failed' });
		expect(over.cards.a.view.error).toBe('boom');
		expect(over.cards.b).toMatchObject({ state: 'skipped', label: 'Not reached' });
	});

	it('takes the latest execution by seq, not by list order, and maps finished, cancelled and waiting', () => {
		const first = exec('a', 'finished');
		const second = exec('a', 'failed', { error: 'second' });
		const g = runGraph(flow, serverOf, run('running', [second, first, exec('b', 'cancelled'), exec('c', 'waiting', { step_kind: 'approval' })]));
		expect(g.cards.a.state).toBe('failed');
		expect(g.cards.a.last).toBe(second);
		expect(g.cards.a.executions.map((e) => e.seq)).toEqual([first.seq, second.seq]);
		expect(g.cards.b.state).toBe('cancelled');
		expect(g.cards.c.state).toBe('waiting');
	});

	it("counts a Repeat's rounds on each step, and the container's round as the most any step ran", () => {
		const g = runGraph(flow, serverOf, run('running', [exec('a', 'finished'), exec('b', 'finished'), exec('c', 'finished'), exec('b', 'finished'), exec('c', 'finished'), exec('b', 'running')]));
		expect(g.cards.b.rounds).toBe(3);
		expect(g.cards.c.rounds).toBe(2);
		expect(g.cards.b.state).toBe('running');
		expect(g.rows['row-2']).toEqual({ kind: 'repeat', rounds: 3, state: 'running' });
	});

	it("gives a Repeat the state of the step that ran last, by seq", () => {
		const failed = runGraph(flow, serverOf, run('failed', [exec('a', 'finished'), exec('b', 'finished'), exec('c', 'failed')]));
		expect(failed.rows['row-2']).toEqual({ kind: 'repeat', rounds: 1, state: 'failed' });
		const waiting = runGraph(flow, serverOf, run('waiting', [exec('a', 'finished'), exec('b', 'finished'), exec('c', 'finished'), exec('b', 'waiting')]));
		expect(waiting.rows['row-2']).toEqual({ kind: 'repeat', rounds: 2, state: 'waiting' });
		const none = runGraph(flow, serverOf, run('running', [exec('a', 'running')]));
		expect(none.rows['row-2']).toEqual({ kind: 'repeat', rounds: 0, state: undefined });
	});

	it("shows a parallel group's branches done of all, with its hidden join's state", () => {
		const g = runGraph(flow, serverOf, run('running', [exec('d', 'finished'), exec('e', 'running')]));
		expect(g.rows['row-3']).toMatchObject({ kind: 'parallel', done: 1, total: 2 });
		const join = (g.rows['row-3'] as { join?: { state: string; view: { waiting?: unknown } } }).join;
		expect(join?.state).toBe('pending');
		expect(g.cards[joinKey('row-3')].serverId).toBe('j');

		const done = runGraph(flow, serverOf, run('finished', [exec('d', 'finished'), exec('e', 'finished'), exec('j', 'finished')]));
		expect(done.rows['row-3']).toMatchObject({ kind: 'parallel', done: 2, total: 2, join: { state: 'finished' } });
	});

	it("maps a first row's hidden start step too", () => {
		const first: Flow = { rows: [{ id: 'row-1', steps: [node('d'), node('e')] }] };
		const ids = new Map([['d', 'd'], ['e', 'e'], [startKey('row-1'), 's'], [joinKey('row-1'), 'j']]);
		const g = runGraph(first, (id) => ids.get(id), { ...run('running', [exec('s', 'finished')]), snapshot: snapshot(['s', 'd', 'e', 'j']) });
		expect(g.changed).toBe(false);
		expect(g.cards[startKey('row-1')].state).toBe('finished');
	});

	it("shows a for-each's items done of the total from the run's children", () => {
		const fe = exec('fe', 'running');
		const children = [0, 1, 2].map((i) => ({ id: `child-${i}`, parent_step_execution_id: fe.id, item_index: i, status: i === 0 ? 'finished' : 'running', workflow_name: 'Each', error: '' }));
		const g = runGraph(flow, serverOf, run('running', [exec('a', 'finished'), fe], { children } as Partial<WorkflowRunDetail>));
		const row = g.rows['row-4'];
		expect(row.kind).toBe('foreach');
		if (row.kind !== 'foreach') return;
		expect(row.card?.state).toBe('running');
		expect(row.items).toMatchObject({ total: 3, finished: 1, running: 2, complete: false });
		expect(row.waiting).toBeUndefined();
	});

	it("names a for-each item whose child run waits for an answer, with that child run's id", () => {
		const fe = exec('fe', 'running');
		const children = [0, 1, 2].map((i) => ({ id: `child-${i}`, parent_step_execution_id: fe.id, item_index: i, status: i === 0 ? 'finished' : 'waiting', workflow_name: 'Each', error: '' }));
		const g = runGraph(flow, serverOf, run('waiting', [exec('a', 'finished'), fe], { children } as Partial<WorkflowRunDetail>));
		const row = g.rows['row-4'];
		expect(row).toMatchObject({ kind: 'foreach', waiting: { index: 1, runID: 'child-1' } });
	});

	it('reads a call form loaded as its one-step body as the for-each: not a change, its items pill by row id (IMM-3225)', () => {
		const call: StepNode = { id: callKey('row-4'), title: 'Workflow step', prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: 'w-2', inputMap: {}, yield: true };
		const loaded: Flow = { rows: flow.rows.map((r) => (r.forEach ? { ...r, forEach: { ...r.forEach, workflowId: null, body: [{ id: 'row-5', steps: [call] }] } } : r)) };
		const fe = exec('fe', 'running');
		const children = [0, 1].map((i) => ({ id: `child-${i}`, parent_step_execution_id: fe.id, item_index: i, status: i === 0 ? 'finished' : 'running', workflow_name: 'Each', error: '' }));
		const g = runGraph(loaded, serverOf, run('running', [exec('a', 'finished'), fe], { children } as Partial<WorkflowRunDetail>));
		expect(g.changed).toBe(false);
		expect(g.cards[callKey('row-4')]).toBeUndefined();
		expect(g.rows['row-4']).toMatchObject({ kind: 'foreach', card: { serverId: 'fe', state: 'running' }, items: { total: 2, finished: 1 } });
	});

	it('says the workflow changed when the snapshot and the editor have different steps, and skips the ids it cannot map', () => {
		// The snapshot has a step the editor does not, and lacks Draft.
		const g = runGraph(flow, serverOf, { ...run('running', [exec('a', 'finished'), exec('gone', 'running')]), snapshot: snapshot(['a', 'gone', 'c', 'd', 'e', 'j', 'fe']) });
		expect(g.changed).toBe(true);
		expect(g.cards.a.state).toBe('finished');
		expect(g.cards.b).toBeUndefined();
		expect(Object.values(g.cards).some((c) => c.serverId === 'gone')).toBe(false);

		// An editor step with no server id yet (never saved) is a change too.
		const unsaved = runGraph({ rows: [...flow.rows, { id: 'row-5', steps: [node('new')] }] }, serverOf, run('running', []));
		expect(unsaved.changed).toBe(true);
		expect(unsaved.cards.new).toBeUndefined();
	
		// IMM-3224: an unsaved step in a for-each's body counts too.
		const body = flow.rows.map((r) => (r.forEach ? { ...r, forEach: { ...r.forEach, workflowId: null, body: [{ id: 'row-5', steps: [node('inner')] }] } } : r));
		expect(runGraph({ rows: body }, serverOf, run('running', [])).changed).toBe(true);
	});
});

describe('durations (IMM-3213)', () => {
	it('reads short', () => {
		expect([4_000, 65_000, 2 * 3600_000 + 3 * 60_000].map(formatDuration)).toEqual(['4s', '1m 05s', '2h 03m']);
		const now = Date.parse('2026-12-11T10:01:30Z');
		expect(elapsed('2026-12-11T10:00:00Z', undefined, now)).toBe('1m 30s');
		expect(elapsed('2026-12-11T10:00:00Z', '2026-12-11T10:00:12Z', now)).toBe('12s');
		expect(elapsed(undefined, undefined, now)).toBe('');
	});

	it("times a run from its start to now while live, and to its end once ended; never a misleading 0s", () => {
		const now = Date.parse('2026-12-11T10:05:00Z');
		const created_at = '2026-12-11T10:00:00Z';
		expect(runElapsed({ created_at }, true, now)).toBe('5m 00s');
		expect(runElapsed({ created_at, started_at: '2026-12-11T10:01:00Z' }, true, now)).toBe('4m 00s');
		expect(runElapsed({ created_at, finished_at: '2026-12-11T10:00:42Z', updated_at: '2026-12-11T10:00:50Z' }, false, now)).toBe('42s');
		// No finished_at: the last update is its end.
		expect(runElapsed({ created_at, finished_at: null, updated_at: '2026-12-11T10:00:50Z' }, false, now)).toBe('50s');
		// An ended run with no end time, or a clock that went backwards, shows no time rather than 0s.
		expect(runElapsed({ created_at }, false, now)).toBe('');
		expect(runElapsed({ created_at, finished_at: '2026-12-11T09:59:00Z' }, false, now)).toBe('');
		// An ended run read with a stale clock (earlier than the run) still shows its real time.
		expect(runElapsed({ created_at, finished_at: '2026-12-11T10:00:07Z' }, false, 0)).toBe('7s');
		expect(runElapsed({}, false, now)).toBe('');
	});
});
