import { describe, expect, it } from 'vitest';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import type { Flow, StepNode } from './flow';
import { defaultItem, elapsed, formatDuration, itemKey, runElapsed, runGraph, type RunRead } from './runGraph';
import { callKey, joinKey, startKey } from './serverFlow';
import { routeKey, takenRoutes } from './branches';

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

describe('runGraph: for-each bodies (IMM-3229)', () => {
	const ITEMS_OUT = { stepId: 'a', fieldId: 'saved-a-items', concurrency: 2, workflowId: null, inputMap: {}, name: 'Each item' };
	/** Plan, then a for-each whose body is Do then Check, and in it a nested for-each whose body is Inner. */
	const bodied: Flow = {
		rows: [
			{ id: 'row-1', steps: [node('a')] },
			{
				id: 'row-fe',
				steps: [],
				forEach: {
					...ITEMS_OUT,
					body: [
						{ id: 'row-b', steps: [node('b')] },
						{ id: 'row-c', steps: [node('c')] },
						{ id: 'row-nest', steps: [], forEach: { ...ITEMS_OUT, stepId: 'b', name: 'Each part', body: [{ id: 'row-i', steps: [node('i')] }] } }
					]
				}
			}
		]
	};
	const ids = new Map([
		['a', 'a'],
		['row-fe', 'fe'],
		['b', 'b'],
		['c', 'c'],
		['row-nest', 'nest'],
		['i', 'i']
	]);
	const of = (id: string) => ids.get(id);
	const snapStep = (id: string, kind = 'prompt', body?: unknown) => ({ id, name: id, kind, position: 0, ...(body ? { body } : {}) });
	const innerBody = { steps: [snapStep('i')], links: [] };
	const outerBody = { steps: [snapStep('b'), snapStep('c', 'approval'), snapStep('nest', 'for_each', innerBody)], links: [] };
	const topSnap = { steps: [snapStep('a'), snapStep('fe', 'for_each', outerBody)], links: [] } as unknown as WorkflowRunDetail['snapshot'];

	const e = (id: string, step: string, s: number, status: WorkflowRunStep['status'], kind = 'prompt') => ({ id, seq: s, step_id: step, step_name: step, step_kind: kind, status, answer: '', error: '', branch: '', created_at: '' }) as WorkflowRunStep;
	const kid = (id: string, index: number, status: string, parent = 'x-fe', item?: string) => ({ id, item_index: index, status, parent_step_execution_id: parent, workflow_name: 'W › Each item', error: '', ...(item !== undefined ? { item } : {}) });
	/** The top run: Plan done, the for-each running with these item runs. */
	const top = (children: ReturnType<typeof kid>[], status: WorkflowRunDetail['status'] = 'running') =>
		({ id: 'top', status, snapshot: topSnap, steps: [e('x-a', 'a', 0, 'finished'), e('x-fe', 'fe', 1, 'running', 'for_each')], children }) as unknown as RunRead;
	const child = (id: string, steps: WorkflowRunStep[], children: ReturnType<typeof kid>[] = [], status: WorkflowRunDetail['status'] = 'running') => ({ id, status, snapshot: outerBody, steps, children }) as unknown as RunRead;

	it('defaults to the lowest running item, else the last started; none before any starts', () => {
		const item = (index: number, status: string, runID?: string) => ({ index, status, runID });
		expect(defaultItem([item(0, 'finished', 'k0'), item(1, 'running', 'k1'), item(2, 'waiting', 'k2')])).toBe(1);
		expect(defaultItem([item(0, 'finished', 'k0'), item(1, 'pending', 'k1'), item(2, 'waiting', 'k2')])).toBe(2);
		expect(defaultItem([item(0, 'finished', 'k0'), item(1, 'failed', 'k1'), item(2, 'skipped')])).toBe(1);
		expect(defaultItem([item(0, 'skipped')])).toBeUndefined();
		expect(defaultItem([])).toBeUndefined();

		const g = runGraph(bodied, of, top([kid('k0', 0, 'finished', 'x-fe', 'alpha'), kid('k1', 1, 'running', 'x-fe', 'beta')]));
		expect(g.rows['row-fe']).toMatchObject({ kind: 'foreach', key: itemKey('top', 'row-fe'), selected: 1 });
		expect((g.rows['row-fe'] as { items: { list: unknown[] } }).items.list).toEqual([
			{ index: 0, runID: 'k0', status: 'finished', item: 'alpha' },
			{ index: 1, runID: 'k1', status: 'running', item: 'beta' }
		]);
		// Only the selected item's run is followed.
		expect(g.follow).toEqual(['k1']);
		expect(g.changed).toBe(false);
	});

	it('keeps a picked item while it is listed, and falls back to the default when it is not', () => {
		const kids = [kid('k0', 0, 'finished'), kid('k1', 1, 'running')];
		expect(runGraph(bodied, of, top(kids), { selected: { [itemKey('top', 'row-fe')]: 0 } }).rows['row-fe']).toMatchObject({ selected: 0 });
		expect(runGraph(bodied, of, top(kids), { selected: { [itemKey('top', 'row-fe')]: 7 } }).rows['row-fe']).toMatchObject({ selected: 1 });
		expect(runGraph(bodied, of, top(kids), { selected: { [itemKey('top', 'row-fe')]: 0 } }).follow).toEqual(['k0']);
	});

	it("gives the body's cards the selected item's child run: its states, its executions and its run id", () => {
		const kids = [kid('k0', 0, 'finished'), kid('k1', 1, 'waiting')];
		const children = {
			k0: child('k0', [e('y0', 'b', 0, 'finished'), e('y1', 'c', 1, 'finished', 'approval')], [], 'finished'),
			k1: child('k1', [e('z0', 'b', 0, 'finished'), e('z1', 'c', 1, 'waiting', 'approval')], [], 'waiting')
		};
		const g = runGraph(bodied, of, top(kids), { children });
		// Item 2 waits, so it is the default.
		expect(g.cards.b).toMatchObject({ serverId: 'b', state: 'finished', runID: 'k1' });
		expect(g.cards.c).toMatchObject({ state: 'waiting', runID: 'k1', step: { id: 'c', kind: 'approval' } });
		expect(g.cards.c.last?.id).toBe('z1');
		// The top level's cards stay the top run's.
		expect(g.cards.a).toMatchObject({ state: 'finished', runID: 'top' });

		const first = runGraph(bodied, of, top(kids), { children, selected: { [itemKey('top', 'row-fe')]: 0 } });
		expect(first.cards.c).toMatchObject({ state: 'finished', runID: 'k0' });
		expect(first.cards.c.last?.id).toBe('y1');
	});

	it("highlights a body step's route from the selected item's executions (IMM-3238)", () => {
		const withOutcome: Flow = { rows: [bodied.rows[0], { ...bodied.rows[1], forEach: { ...bodied.rows[1].forEach!, body: [{ id: 'row-b', steps: [{ ...node('b'), outcomes: [{ id: 'o-ok', label: 'Ok', fields: [] }] }] }, ...bodied.rows[1].forEach!.body!.slice(1)] } }] };
		const kids = [kid('k0', 0, 'finished'), kid('k1', 1, 'running')];
		const children = { k0: child('k0', [{ ...e('y0', 'b', 0, 'finished'), answer: 'Ok' }], [], 'finished'), k1: child('k1', [e('z0', 'b', 0, 'running')]) };
		expect([...takenRoutes(withOutcome, runGraph(withOutcome, of, top(kids), { children, selected: { [itemKey('top', 'row-fe')]: 0 } }).cards)]).toEqual([routeKey('b', 'o-ok')]);
		expect([...takenRoutes(withOutcome, runGraph(withOutcome, of, top(kids), { children }).cards)]).toEqual([]);
	});

	it('draws no body cards until the selected item’s run is read, and none for an item that never started', () => {
		const g = runGraph(bodied, of, top([kid('k0', 0, 'running')]));
		expect(g.cards.b).toBeUndefined();
		expect(g.follow).toEqual(['k0']);
		expect(g.changed).toBe(false);
		const skipped = runGraph(bodied, of, top([]));
		expect(skipped.cards.b).toBeUndefined();
		expect(skipped.follow).toEqual([]);
	});

	it("reads a nested for-each's items from the selected child's children, with its own selection per outer item", () => {
		const kids = [kid('k0', 0, 'running')];
		const nested = [kid('n0', 0, 'finished', 'z-nest', 'p1'), kid('n1', 1, 'finished', 'z-nest', 'p2')];
		const k0 = child('k0', [e('z0', 'b', 0, 'finished'), e('z1', 'c', 1, 'finished', 'approval'), e('z-nest', 'nest', 2, 'running', 'for_each')], nested);
		const n1 = { id: 'n1', status: 'finished', snapshot: innerBody, steps: [e('w0', 'i', 0, 'finished')], children: [] } as unknown as RunRead;
		const g = runGraph(bodied, of, top(kids), { children: { k0, n1 } });
		// None running: the last started is the default.
		expect(g.rows['row-nest']).toMatchObject({ kind: 'foreach', key: itemKey('k0', 'row-nest'), selected: 1, items: { total: 2, finished: 2 } });
		expect(g.cards.i).toMatchObject({ state: 'finished', runID: 'n1' });
		expect(g.follow).toEqual(['k0', 'n1']);
		// A pick is keyed by the outer item's run, so another outer item starts on its own default.
		const picked = runGraph(bodied, of, top(kids), { children: { k0, n1 }, selected: { [itemKey('k0', 'row-nest')]: 0 } });
		expect(picked.rows['row-nest']).toMatchObject({ selected: 0 });
		expect(picked.cards.i).toBeUndefined();
		expect(picked.follow).toEqual(['k0', 'n0']);
	});

	it('says the workflow changed when a body differs from the child snapshot, or from the for-each’s body before one is read', () => {
		const kids = [kid('k0', 0, 'running')];
		const moved = { ...outerBody, steps: [snapStep('b'), snapStep('someone-else'), outerBody.steps[2]] };
		expect(runGraph(bodied, of, top(kids), { children: { k0: { ...child('k0', []), snapshot: moved } as unknown as RunRead } }).changed).toBe(true);
		const before = { ...(top(kids) as object), snapshot: { steps: [snapStep('a'), snapStep('fe', 'for_each', moved)], links: [] } } as unknown as RunRead;
		expect(runGraph(bodied, of, before).changed).toBe(true);
		// An unsaved body step has no server id.
		const unsaved: Flow = { rows: [bodied.rows[0], { ...bodied.rows[1], forEach: { ...bodied.rows[1].forEach!, body: [...bodied.rows[1].forEach!.body!, { id: 'row-new', steps: [node('new')] }] } }] };
		expect(runGraph(unsaved, of, top(kids)).changed).toBe(true);
	});

	it("shows a call form's selected item as its child run, and follows nothing (the called workflow's run is another's)", () => {
		const call: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('a')] },
				{ id: 'row-fe', steps: [], forEach: { ...ITEMS_OUT, body: [{ id: 'row-call', steps: [{ ...node(callKey('row-fe')), kind: 'workflow', callWorkflowId: 'w-2', inputMap: {}, yield: true }] }] } }
			]
		};
		const snap = { steps: [snapStep('a'), { ...snapStep('fe', 'for_each'), call_workflow_id: 'w-2' }], links: [] };
		const run = { ...(top([kid('k0', 0, 'finished'), kid('k1', 1, 'failed')]) as object), snapshot: snap } as unknown as RunRead;
		const g = runGraph(call, of, run);
		expect(g.changed).toBe(false);
		expect(g.follow).toEqual([]);
		expect(g.rows['row-fe']).toMatchObject({ kind: 'foreach', selected: 1, call: { index: 1, runID: 'k1', status: 'failed' } });
		expect(runGraph(call, of, run, { selected: { [itemKey('top', 'row-fe')]: 0 } }).rows['row-fe']).toMatchObject({ call: { index: 0, runID: 'k0', status: 'finished' } });
	});
});
