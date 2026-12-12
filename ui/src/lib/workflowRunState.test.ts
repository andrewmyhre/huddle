import { describe, expect, it } from 'vitest';
import { branchLabels, deriveRunGraph } from './workflowRunState';

const A = 'step-a';
const B = 'step-b';
const C = 'step-c';
const ok = 'ans-ok';
const bad = 'ans-bad';
const snapshot = {
	steps: [
		{ id: A, name: 'Code', answers: [{ id: ok, label: 'ok', condition: '' }, { id: bad, label: 'bad', condition: '' }] },
		{ id: B, name: 'Review', answers: [] },
		{ id: C, name: 'Fix', answers: [] }
	],
	links: [
		{ from_step_id: A, answer_id: ok, to_step_id: B },
		{ from_step_id: A, answer_id: bad, to_step_id: C },
		{ from_step_id: C, to_step_id: A }
	]
};
const ex = (step_id: string, status: string, over: Record<string, unknown> = {}) => ({ id: `${step_id}-${Math.random()}`, step_id, step_name: step_id, status, answer: '', error: '', seq: 0, ...over });
const run = (status: string, steps: unknown[]) => ({ status, snapshot, steps }) as any;

describe('deriveRunGraph', () => {
	it('shows a run that has not started as pending, with nothing dimmed', () => {
		const g = deriveRunGraph(run('pending', []));
		expect(Object.values(g.steps).map((s) => s.state)).toEqual(['pending', 'pending', 'pending']);
		expect(g.links).toEqual(['open', 'open', 'open']);
		expect(g.start).toBe('open');
	});

	it('marks the running step, keeps later ones pending and does not dim open links', () => {
		const g = deriveRunGraph(run('running', [ex(A, 'running', { session_id: 's-1' })]));
		expect(g.steps[A]).toMatchObject({ state: 'running', count: 1, sessionID: 's-1' });
		expect(g.steps[B].state).toBe('pending');
		expect(g.start).toBe('taken');
		expect(g.links).toEqual(['open', 'open', 'open']);
	});

	it('follows the chosen answer: taken link highlighted, the other dimmed, the unreached step skipped once ended', () => {
		const g = deriveRunGraph(run('finished', [ex(A, 'finished', { answer: 'ok', answer_id: ok }), ex(B, 'finished', { answer: 'Any' })]));
		expect(g.steps[A]).toMatchObject({ state: 'finished', answer: 'ok', chosen: [ok] });
		expect(g.steps[B]).toMatchObject({ state: 'finished', chosen: ['any'] });
		expect(g.steps[C].state).toBe('skipped');
		expect(g.links).toEqual(['taken', 'dim', 'dim']);
	});

	it('dims the answer not chosen while the run is live, but not links of steps that have not answered', () => {
		const g = deriveRunGraph(run('running', [ex(A, 'finished', { answer: 'bad', answer_id: bad }), ex(C, 'running')]));
		expect(g.links).toEqual(['dim', 'taken', 'open']);
	});

	it('counts a step that ran more than once and takes the state of its latest run', () => {
		const g = deriveRunGraph(
			run('running', [ex(A, 'finished', { answer_id: bad }), ex(C, 'finished'), ex(A, 'running', { session_id: 's-2' })])
		);
		expect(g.steps[A]).toMatchObject({ state: 'running', count: 2, sessionID: 's-2' });
		expect(g.links[2]).toBe('taken');
	});

	it('falls back to the Any link when the chosen answer has none', () => {
		const g = deriveRunGraph(run('running', [ex(C, 'finished'), ex(A, 'running')]));
		expect(g.links[2]).toBe('taken');
	});

	it('shows a failed step with its reason, and what never ran as skipped', () => {
		const g = deriveRunGraph(run('failed', [ex(A, 'failed', { error: 'the harness died' })]));
		expect(g.steps[A]).toMatchObject({ state: 'failed', error: 'the harness died', chosen: [] });
		expect(g.steps[B].state).toBe('skipped');
		expect(g.links).toEqual(['dim', 'dim', 'dim']);
	});

	it('shows a cancelled run: the stopped step cancelled, the rest not reached', () => {
		const g = deriveRunGraph(run('cancelled', [ex(A, 'cancelled')]));
		expect(g.steps[A].state).toBe('cancelled');
		expect(g.steps[C].state).toBe('skipped');
	});

	it('tolerates a null snapshot list and null executions', () => {
		const g = deriveRunGraph({ status: 'pending', snapshot: { steps: null, links: null }, steps: null } as any);
		expect(g.steps).toEqual({});
		expect(g.links).toEqual([]);
	});

	it('does not dim the link a finished step is about to follow while the run is live', () => {
		const g = deriveRunGraph(run('running', [ex(A, 'finished', { answer: 'ok', answer_id: ok })]));
		expect(g.links).toEqual(['open', 'dim', 'open']);
	});

	it('shows a pending or running step of an ended run as cancelled', () => {
		const g = deriveRunGraph(run('cancelled', [ex(A, 'running')]));
		expect(g.steps[A].state).toBe('cancelled');
	});

	it('bolds Any, not the answer, when the answer has no link and the run followed Any', () => {
		const snap = { steps: snapshot.steps, links: [{ from_step_id: A, to_step_id: C }] };
		const g = deriveRunGraph({ status: 'running', snapshot: snap, steps: [ex(A, 'finished', { answer: 'ok', answer_id: ok }), ex(C, 'running')] } as any);
		expect(g.steps[A].chosen).toEqual(['any']);
		expect(g.links[0]).toBe('taken');
	});

	it('records the output the run ended through', () => {
		const snap = { steps: snapshot.steps, links: [{ from_step_id: A, answer_id: ok }] };
		const g = deriveRunGraph({ status: 'finished', snapshot: snap, steps: [ex(A, 'finished', { answer: 'ok', answer_id: ok })] } as any);
		expect(g.endedThrough).toEqual([`${A}:${ok}`]);
	});

	it('ignores a for-each body in the snapshot for now (IMM-3219; IMM-3229 draws it)', () => {
		const body = { steps: [{ id: 'inner', name: 'Inner', answers: [] }], links: [{ from_step_id: 'inner' }] };
		const snap = { steps: [...snapshot.steps.slice(0, 2), { ...snapshot.steps[2], kind: 'for_each', body }], links: snapshot.links };
		const g = deriveRunGraph({ status: 'pending', snapshot: snap, steps: [] } as any);
		expect(Object.keys(g.steps)).toEqual([A, B, C]);
		expect(g.links).toEqual(['open', 'open', 'open']);
	});
});

describe('parallel branches (IMM-3169)', () => {
	// Plan splits on Any into Build and Docs, which both meet at Wait; Wait goes on to Ship.
	const split = {
		steps: [
			{ id: 'plan', name: 'Plan', answers: [] },
			{ id: 'build', name: 'Build', answers: [] },
			{ id: 'docs', name: 'Docs', answers: [] },
			{ id: 'wait', name: 'Wait', kind: 'join', answers: [] },
			{ id: 'ship', name: 'Ship', answers: [] }
		],
		links: [
			{ from_step_id: 'plan', to_step_id: 'build' },
			{ from_step_id: 'plan', to_step_id: 'docs' },
			{ from_step_id: 'build', to_step_id: 'wait' },
			{ from_step_id: 'docs', to_step_id: 'wait' },
			{ from_step_id: 'wait', to_step_id: 'ship' }
		]
	};
	const runOf = (status: string, steps: unknown[]) => ({ status, snapshot: split, steps }) as any;

	it('labels the steps of each branch, and leaves the join and what follows it to the parent', () => {
		expect(branchLabels(split.steps, split.links)).toEqual({ build: 'Branch 1 of 2', docs: 'Branch 2 of 2' });
		const g = deriveRunGraph(runOf('running', [ex('plan', 'finished')]));
		expect(g.steps.build.branch).toBe('Branch 1 of 2');
		expect(g.steps.plan.branch).toBeUndefined();
		expect(g.steps.wait.branch).toBeUndefined();
	});

	it('shows several steps running at once, and takes every link of the split', () => {
		const g = deriveRunGraph(runOf('running', [ex('plan', 'finished'), ex('build', 'running'), ex('docs', 'running')]));
		expect(g.running).toEqual(['build', 'docs']);
		expect(g.links.slice(0, 2)).toEqual(['taken', 'taken']);
		// Neither branch has finished, so the links into the join are still open.
		expect(g.links.slice(2)).toEqual(['open', 'open', 'open']);
	});

	it('keeps a finished branch taken while its sibling still runs', () => {
		const g = deriveRunGraph(runOf('running', [ex('plan', 'finished'), ex('build', 'finished'), ex('docs', 'running')]));
		expect(g.running).toEqual(['docs']);
		expect(g.steps.build.state).toBe('finished');
		expect(g.links[2]).toBe('open');
	});

	it('numbers branches from the snapshot order of the output’s links', () => {
		const answers = [{ id: 'ok', label: 'ok', condition: '' }];
		const steps = [{ id: 'a', answers }, { id: 'b', answers: [] }, { id: 'c', answers: [] }, { id: 'd', answers: [] }];
		const links = [{ from_step_id: 'a', answer_id: 'ok', to_step_id: 'b' }, { from_step_id: 'a', answer_id: 'ok', to_step_id: 'c' }, { from_step_id: 'a', answer_id: 'ok', to_step_id: 'd' }, { from_step_id: 'b', to_step_id: 'a' }];
		expect(branchLabels(steps, links)).toEqual({ b: 'Branch 1 of 3', c: 'Branch 2 of 3', d: 'Branch 3 of 3' });
	});

	it('gives a step in nested splits its innermost branch', () => {
		const steps = ['r', 'x', 'y', 'p', 'q'].map((id) => ({ id }));
		const links = [
			{ from_step_id: 'r', to_step_id: 'x' },
			{ from_step_id: 'r', to_step_id: 'y' },
			{ from_step_id: 'x', to_step_id: 'p' },
			{ from_step_id: 'x', to_step_id: 'q' }
		];
		expect(branchLabels(steps, links)).toEqual({ x: 'Branch 1 of 2', y: 'Branch 2 of 2', p: 'Branch 1 of 2', q: 'Branch 2 of 2' });
	});
});

describe('child runs, items, branches and joins (IMM-3181)', () => {
	const snap = {
		steps: [
			{ id: 'sub', name: 'Plan', kind: 'sub_workflow', answers: [] },
			{ id: 'each', name: 'Burn down', kind: 'for_each', answers: [] },
			{ id: 'x', name: 'X', kind: 'prompt', answers: [] },
			{ id: 'y', name: 'Y', kind: 'prompt', answers: [] },
			{ id: 'j', name: 'Join', kind: 'join', answers: [] }
		],
		links: [
			{ from_step_id: 'sub', to_step_id: 'each' },
			{ from_step_id: 'each', to_step_id: 'x' },
			{ from_step_id: 'each', to_step_id: 'y' },
			{ from_step_id: 'x', to_step_id: 'j' },
			{ from_step_id: 'y', to_step_id: 'j' }
		]
	};
	const child = (id: string, exec: string, status: string, item_index = 0) => ({ id, parent_step_execution_id: exec, item_index, status, workflow_name: 'Issue flow', error: '', depth: 1 });
	const r = (status: string, steps: unknown[], children: unknown[] = []) => ({ status, snapshot: snap, steps, children }) as any;

	it('gives a sub-workflow step its child run and status', () => {
		const g = deriveRunGraph(r('running', [ex('sub', 'running', { id: 'e-sub', step_kind: 'sub_workflow' })], [child('c1', 'e-sub', 'running')]));
		expect(g.steps.sub.child).toEqual({ id: 'c1', status: 'running', workflowName: 'Issue flow', error: '' });
	});

	it('counts a running for-each from its child runs', () => {
		const g = deriveRunGraph(r('running', [ex('each', 'running', { id: 'e-each', step_kind: 'for_each' })], [child('c1', 'e-each', 'finished', 0), child('c2', 'e-each', 'failed', 1), child('c3', 'e-each', 'running', 2)]));
		const i = g.steps.each.items!;
		expect([i.total, i.finished, i.failed, i.running, i.skipped, i.complete]).toEqual([3, 1, 1, 1, 0, false]);
	});

	it('takes the finished for-each list, skipped items too, from its output', () => {
		const output = { answer: 'Any', output: { count: 3, finished: 1, failed: 1, skipped: 1, items: [{ index: 0, run_id: 'c1', status: 'finished' }, { index: 1, run_id: 'c2', status: 'failed' }, { index: 2, status: 'skipped' }] } };
		const g = deriveRunGraph(r('running', [ex('each', 'finished', { id: 'e-each', step_kind: 'for_each', output })], [child('c1', 'e-each', 'finished', 0), child('c2', 'e-each', 'failed', 1)]));
		const i = g.steps.each.items!;
		expect([i.total, i.finished, i.failed, i.skipped, i.complete]).toEqual([3, 1, 1, 1, true]);
		expect(i.list.map((x) => x.runID)).toEqual(['c1', 'c2', undefined]);
	});

	it('counts a finished body for-each’s yields from its output, and none before it finishes or for a call form (IMM-3228)', () => {
		const output = { answer: 'Any', output: { count: 2, finished: 2, failed: 0, skipped: 0, yields: [{ item_index: 0, step: 'plan' }, { item_index: 0, step: 'build' }, { item_index: 1, step: 'plan' }] } };
		const done = deriveRunGraph(r('running', [ex('each', 'finished', { id: 'e-each', step_kind: 'for_each', output })], [child('c1', 'e-each', 'finished', 0), child('c2', 'e-each', 'finished', 1)]));
		expect(done.steps.each.items!.yields).toBe(3);
		const live = deriveRunGraph(r('running', [ex('each', 'running', { id: 'e-each', step_kind: 'for_each', output })], [child('c1', 'e-each', 'finished', 0)]));
		expect(live.steps.each.items!.yields).toBeUndefined();
		const call = deriveRunGraph(r('running', [ex('each', 'finished', { id: 'e-each', step_kind: 'for_each', output: { answer: 'Any', output: { count: 0, items: [] } } })]));
		expect(call.steps.each.items!.yields).toBeUndefined();
	});

	it('keeps the yields count of an output over the cap, its entries’ outputs dropped and truncated set (IMM-3228)', () => {
		const output = { answer: 'Any', output: { count: 2, finished: 2, failed: 0, skipped: 0, truncated: true, yields: [{ item_index: 0, step: 'plan' }, { item_index: 0, step: 'build' }, { item_index: 1, step: 'plan' }] } };
		const g = deriveRunGraph(r('running', [ex('each', 'finished', { id: 'e-each', step_kind: 'for_each', output })], [child('c1', 'e-each', 'finished', 0), child('c2', 'e-each', 'finished', 1)]));
		expect(g.steps.each.items!.yields).toBe(3);
		expect(g.steps.each.items!.total).toBe(2);
	});

	it('finishes a for-each over no items', () => {
		const g = deriveRunGraph(r('running', [ex('each', 'finished', { id: 'e-each', step_kind: 'for_each', output: { answer: 'Any', output: { count: 0, items: [] } } })]));
		expect([g.steps.each.items!.complete, g.steps.each.items!.total]).toEqual([true, 0]);
	});

	it('names the branch from the run read, and says what a join waits for', () => {
		const g = deriveRunGraph(r('running', [ex('sub', 'finished', { seq: 4, step_name: 'Plan' }), ex('x', 'running', { branch: '4.0' }), ex('y', 'running', { branch: '4.1' })]));
		expect(g.steps.x.branch).toBe('Branch 1 of Plan');
		expect(g.steps.y.branch).toBe('Branch 2 of Plan');
		expect(g.running).toEqual(['x', 'y']);
		expect(g.steps.j.waiting).toEqual({ open: 2, total: 2 });
		const later = deriveRunGraph(r('running', [ex('x', 'finished'), ex('y', 'running')]));
		expect(later.steps.j.waiting).toEqual({ open: 1, total: 2 });
	});
});
