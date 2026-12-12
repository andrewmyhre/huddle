import { describe, it, expect } from 'vitest';
import {
	addApproval,
	addForEach,
	addRepeat,
	addStep,
	addWorkflowStep,
	allRows,
	bodyOf,
	canAddForEach,
	canRepeat,
	canYield,
	deleteStep,
	DEPTH_HINT,
	isWorkflowStep,
	MAX_BODY_DEPTH,
	moveProblem,
	moveRow,
	moveStep,
	newOutcome,
	OWN_BODY_HINT,
	removeForEach,
	rowsIn,
	scopeDepth,
	scopeOfStep,
	setYield,
	steps,
	updateRow,
	updateStep,
	type ForEach,
	type Flow,
	type Row,
	type StepNode
} from './flow';
import { emptyHistory, pushHistory, redoHistory, undoHistory } from './history';

// IMM-3224: for-each bodies in the editor model.

const st = (id: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title: id, prompt: '', outcomes: [], ...extra });
const each = (name: string, body?: Row[], extra: Partial<ForEach> = {}): ForEach => ({ stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name, body, ...extra });

/** a, then a for-each (row-2) whose body holds b and a nested for-each (row-4) holding c, then d. */
const nested = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [st('a')] },
		{ id: 'row-2', steps: [], forEach: each('Outer', [{ id: 'row-3', steps: [st('b')] }, { id: 'row-4', steps: [], forEach: each('Inner', [{ id: 'row-5', steps: [st('c')] }]) }]) },
		{ id: 'row-6', steps: [st('d')] }
	]
});

const bodyIds = (f: Flow, scope: string) => rowsIn(f.rows, scope)!.map((r) => [r.id, r.steps.map((s) => s.id)]);
const topIds = (f: Flow) => f.rows.map((r) => [r.id, r.steps.map((s) => s.id)]);

/** A chain of for-each bodies `depth` deep, each the only row of the one above; the deepest holds step z. */
function chain(depth: number): Flow {
	let rows: Row[] = [{ id: 'row-z', steps: [st('z')] }];
	for (let d = depth; d >= 1; d--) rows = [{ id: `fe-${d}`, steps: [], forEach: each(`Level ${d}`, rows) }];
	return { rows: [{ id: 'row-a', steps: [st('a')] }, ...rows] };
}

describe('recursive rows (IMM-3224)', () => {
	it('lists every row and step depth first, each body right after its for-each', () => {
		const f = nested();
		expect(allRows(f.rows).map((r) => r.id)).toEqual(['row-1', 'row-2', 'row-3', 'row-4', 'row-5', 'row-6']);
		expect(steps(f).map((s) => s.id)).toEqual(['a', 'b', 'c', 'd']);
	});

	it('knows each step’s scope and each scope’s depth', () => {
		const f = nested();
		expect(scopeOfStep(f, 'a')).toBeNull();
		expect(scopeOfStep(f, 'b')).toBe('row-2');
		expect(scopeOfStep(f, 'c')).toBe('row-4');
		expect(scopeOfStep(f, 'x')).toBeUndefined();
		expect([scopeDepth(f, null), scopeDepth(f, 'row-2'), scopeDepth(f, 'row-4'), scopeDepth(f, 'nope')]).toEqual([0, 1, 2, -1]);
	});

	it('edits a step and a row inside a body', () => {
		let f = updateStep(nested(), 'c', { prompt: 'Plan {{item}}' });
		expect(steps(f).find((s) => s.id === 'c')?.prompt).toBe('Plan {{item}}');
		f = updateRow(f, 'row-4', { forEach: { ...nested().rows[1].forEach!.body![1].forEach!, concurrency: 3 } });
		expect(allRows(f.rows).find((r) => r.id === 'row-4')?.forEach?.concurrency).toBe(3);
	});

	it('deletes a body step; a body left empty stays, as an empty body', () => {
		const f = deleteStep(nested(), 'c');
		expect(bodyIds(f, 'row-4')).toEqual([]);
		expect(bodyIds(f, 'row-2')).toEqual([
			['row-3', ['b']],
			['row-4', []]
		]);
	});

	it('ungroups a group in a body left with one step', () => {
		const f: Flow = { rows: [{ id: 'row-1', steps: [], forEach: each('Each', [{ id: 'row-2', steps: [st('b'), st('c')], mode: 'sequential' }]) }] };
		const after = deleteStep(f, 'c');
		expect(bodyOf(after.rows[0].forEach!)).toEqual([{ id: 'row-2', steps: [st('b')] }]);
	});

	it('removes a nested for-each with its body', () => {
		const f = removeForEach(nested(), 'row-4');
		expect(bodyIds(f, 'row-2')).toEqual([['row-3', ['b']]]);
		expect(steps(f).map((s) => s.id)).toEqual(['a', 'b', 'd']);
	});

	it('adds steps, approvals and Workflow steps to a body, with ids and titles unique at every depth', () => {
		let f = addStep(nested(), 'row-4');
		f = addApproval(f, 'row-2');
		f = addWorkflowStep(f, 'row-4');
		f = addStep(f);
		expect(bodyIds(f, 'row-4')).toEqual([
			['row-5', ['c']],
			['row-7', ['step-1']],
			['row-9', ['step-3']]
		]);
		expect(bodyIds(f, 'row-2').at(-1)).toEqual(['row-8', ['step-2']]);
		expect(topIds(f).at(-1)).toEqual(['row-10', ['step-4']]);
		const titles = steps(f).map((s) => s.title);
		expect(new Set(titles.map((t) => t.toLowerCase())).size).toBe(titles.length);
		const wf = steps(f).find((s) => s.id === 'step-3')!;
		expect(isWorkflowStep(wf)).toBe(true);
		expect(wf).toMatchObject({ kind: 'workflow', title: 'Workflow step', callWorkflowId: null, inputMap: {} });
		// No such scope: nothing changes.
		expect(addStep(f, 'row-1')).toBe(f);
	});

	it('makes a for-each in the scope of its step, and none past the nesting limit', () => {
		const list = { ...newOutcome(null), fields: [{ id: 'f', label: 'Issues', type: 'text' as const, list: true }] };
		const f: Flow = { rows: [{ id: 'row-1', steps: [], forEach: each('Each', [{ id: 'row-2', steps: [st('b', { outcomes: [list] })] }]) }] };
		const after = addForEach(f, 'b', 'f');
		expect(bodyIds(after, 'row-1')).toEqual([
			['row-2', ['b']],
			['row-3', []]
		]);
		expect(rowsIn(after.rows, 'row-1')![1].forEach?.name).toBe('For each Issues');
		// At the deepest body no for-each can be made.
		const deep = updateStep(chain(MAX_BODY_DEPTH), 'z', { outcomes: [list] });
		expect(canAddForEach(deep, 'z')).toBe(false);
		expect(addForEach(deep, 'z', 'f')).toBe(deep);
		expect(canAddForEach(chain(MAX_BODY_DEPTH - 1), 'z')).toBe(true);
	});
});

describe('moving across scopes (IMM-3224)', () => {
	it('moves a step from the top level into a body and back out', () => {
		const into = moveStep(nested(), 'a', { kind: 'row', before: 'row-3', scope: 'row-2' });
		expect(topIds(into)).toEqual([
			['row-2', []],
			['row-6', ['d']]
		]);
		// Its row was emptied, so the row moves with it, id and all.
		expect(bodyIds(into, 'row-2')[0]).toEqual(['row-1', ['a']]);
		const out = moveStep(into, 'a', { kind: 'row', before: 'row-6' });
		expect(topIds(out)).toEqual([
			['row-2', []],
			['row-1', ['a']],
			['row-6', ['d']]
		]);
	});

	it('moves a step between bodies at any depth, to the end of a scope, and beside a body step', () => {
		const deeper = moveStep(nested(), 'b', { kind: 'row', before: null, scope: 'row-4' });
		expect(bodyIds(deeper, 'row-4')).toEqual([
			['row-5', ['c']],
			['row-3', ['b']]
		]);
		const beside = moveStep(nested(), 'd', { kind: 'beside', stepId: 'c', side: 'before' });
		expect(bodyIds(beside, 'row-4')).toEqual([['row-5', ['d', 'c']]]);
		expect(topIds(beside).map(([id]) => id)).toEqual(['row-1', 'row-2']);
	});

	it('moves a step back to its own place unchanged, and refuses targets that are not there', () => {
		const f = nested();
		expect(moveStep(f, 'b', { kind: 'row', before: 'row-3', scope: 'row-2' })).toEqual(f);
		expect(moveStep(f, 'b', { kind: 'row', before: 'row-3' })).toBe(f);
		expect(moveStep(f, 'b', { kind: 'row', before: null, scope: 'row-1' })).toBe(f);
		expect(moveStep(f, 'b', { kind: 'beside', stepId: 'nope', side: 'after' })).toBe(f);
	});

	it('moves containers into a body: a group, a Repeat and a for-each', () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [st('a'), st('b')], mode: 'parallel', waitFor: 'all_finish' },
				{ id: 'row-2', steps: [st('c')], repeat: { untilOutcomeId: null } },
				{ id: 'row-3', steps: [], forEach: each('Inner') },
				{ id: 'row-4', steps: [], forEach: each('Outer', []) }
			]
		};
		let g = moveRow(f, 'row-1', { kind: 'row', before: null, scope: 'row-4' });
		g = moveRow(g, 'row-2', { kind: 'row', before: null, scope: 'row-4' });
		g = moveRow(g, 'row-3', { kind: 'row', before: 'row-1', scope: 'row-4' });
		expect(g.rows.map((r) => r.id)).toEqual(['row-4']);
		expect(bodyOf(g.rows[0].forEach!)).toEqual([f.rows[2], f.rows[0], f.rows[1]]);
		// And out again, in place.
		const out = moveRow(g, 'row-1', { kind: 'row', before: 'row-4' });
		expect(out.rows[0]).toEqual(f.rows[0]);
	});

	it('never drops a for-each into its own body, nor anything on itself', () => {
		const f = nested();
		expect(moveProblem(f, { rowId: 'row-2' }, { kind: 'row', before: null, scope: 'row-2' })).toBe(OWN_BODY_HINT);
		expect(moveProblem(f, { rowId: 'row-2' }, { kind: 'row', before: null, scope: 'row-4' })).toBe(OWN_BODY_HINT);
		expect(moveProblem(f, { rowId: 'row-2' }, { kind: 'beside', stepId: 'c', side: 'after' })).toBe(OWN_BODY_HINT);
		expect(moveRow(f, 'row-2', { kind: 'row', before: null, scope: 'row-4' })).toBe(f);
		expect(moveRow(f, 'row-2', { kind: 'row', before: 'row-2' })).toBe(f);
		// A container lands as a row only.
		expect(moveRow(f, 'row-4', { kind: 'beside', stepId: 'a', side: 'after' })).toBe(f);
	});

	it('refuses a drop that nests bodies past the limit, with the hint, and allows one at it', () => {
		const deep = chain(MAX_BODY_DEPTH - 1);
		const f: Flow = { rows: [...deep.rows, { id: 'fe-x', steps: [], forEach: each('Extra', [{ id: 'row-y', steps: [], forEach: each('Extra inner') }]) }] };
		const into = { kind: 'row' as const, before: null, scope: `fe-${MAX_BODY_DEPTH - 1}` };
		// fe-x holds a body in a body: in the deepest body allowed it would nest one too deep.
		expect(moveProblem(f, { rowId: 'fe-x' }, into)).toBe(DEPTH_HINT);
		expect(moveRow(f, 'fe-x', into)).toBe(f);
		// Its inner for-each alone fits exactly.
		expect(moveProblem(f, { rowId: 'row-y' }, into)).toBeNull();
		const moved = moveRow(f, 'row-y', into);
		// Its body is then exactly MAX_BODY_DEPTH deep.
		expect(scopeDepth(moved, 'row-y')).toBe(MAX_BODY_DEPTH);
		// Steps never add a level, so a step can go to the deepest body.
		expect(moveProblem(chain(MAX_BODY_DEPTH), { stepId: 'a' }, { kind: 'row', before: null, scope: `fe-${MAX_BODY_DEPTH}` })).toBeNull();
	});

	it('opens a call-form body when a step lands in it: the call becomes a yielding Workflow step', () => {
		const f: Flow = { rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [], forEach: each('Each', undefined, { workflowId: 'wf-9', inputMap: { issue: '{{item}}' } }) }] };
		const after = moveStep(f, 'a', { kind: 'row', before: null, scope: 'row-2' });
		const fe = after.rows[0].forEach!;
		expect(after.rows).toHaveLength(1);
		expect(fe).toMatchObject({ workflowId: null, inputMap: {} });
		expect(bodyOf(fe).map((r) => r.steps.map((s) => s.id))).toEqual([['row-2:call'], ['a']]);
		expect(bodyOf(fe)[0].steps[0]).toEqual({ id: 'row-2:call', title: 'Workflow step', prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: 'wf-9', inputMap: { issue: '{{item}}' }, yield: true });
		// Adding to it does the same. IMM-3228: the call step is named callKey, as a load names it, so a save keeps the IMM-3226 order.
		const added = addStep(f, 'row-2');
		expect(bodyOf(added.rows[1].forEach!).map((r) => r.steps[0].kind ?? 'prompt')).toEqual(['workflow', 'prompt']);
		expect(bodyOf(added.rows[1].forEach!)[0].steps[0].id).toBe('row-2:call');
	});

	it('lets a Workflow step repeat and join a Repeat in a body, as a prompt step does', () => {
		const f = addWorkflowStep({ rows: [{ id: 'row-1', steps: [], forEach: each('Each', [{ id: 'row-2', steps: [st('b')], repeat: { untilOutcomeId: null } }]) }] }, 'row-1');
		const wf = steps(f).find(isWorkflowStep)!;
		expect(canRepeat(f, wf.id)).toBe(true);
		expect(bodyOf(addRepeat(f, wf.id).rows[0].forEach!)[1].repeat).toEqual({ untilOutcomeId: null });
		const joined = moveStep(f, wf.id, { kind: 'beside', stepId: 'b', side: 'after' });
		expect(bodyOf(joined.rows[0].forEach!)).toEqual([{ id: 'row-2', steps: [st('b'), wf], repeat: { untilOutcomeId: null } }]);
	});
});

describe('yield (IMM-3224, ADR 0006 3.5)', () => {
	it('is set only on a body step', () => {
		const f = nested();
		expect(canYield(f, 'a')).toBe(false);
		expect(setYield(f, 'a', true)).toBe(f);
		expect(canYield(f, 'c')).toBe(true);
		const on = setYield(f, 'c', true);
		expect(steps(on).find((s) => s.id === 'c')?.yield).toBe(true);
		expect(steps(setYield(on, 'c', false)).find((s) => s.id === 'c')).toEqual(st('c'));
	});

	it('is dropped when a step leaves every body, and kept moving between bodies', () => {
		const f = setYield(nested(), 'b', true);
		const deeper = moveStep(f, 'b', { kind: 'row', before: null, scope: 'row-4' });
		expect(steps(deeper).find((s) => s.id === 'b')?.yield).toBe(true);
		const out = moveStep(f, 'b', { kind: 'row', before: null });
		expect(steps(out).find((s) => s.id === 'b')).toEqual(st('b'));
		const beside = moveStep(f, 'b', { kind: 'beside', stepId: 'a', side: 'after' });
		expect(steps(beside).find((s) => s.id === 'b')).toEqual(st('b'));
	});

	it('is dropped from a container’s own steps leaving every body; its body keeps its own', () => {
		let f: Flow = {
			rows: [
				{
					id: 'row-1',
					steps: [],
					forEach: each('Outer', [
						{ id: 'row-2', steps: [st('b'), st('c')], mode: 'sequential' },
						{ id: 'row-3', steps: [], forEach: each('Inner', [{ id: 'row-4', steps: [st('d')] }]) }
					])
				}
			]
		};
		f = setYield(setYield(setYield(f, 'b', true), 'c', true), 'd', true);
		const group = moveRow(f, 'row-2', { kind: 'row', before: null });
		expect(steps(group).filter((s) => s.yield).map((s) => s.id)).toEqual(['d']);
		const inner = moveRow(f, 'row-3', { kind: 'row', before: null });
		expect(steps(inner).filter((s) => s.yield).map((s) => s.id)).toEqual(['b', 'c', 'd']);
	});
});

describe('undo and redo of body edits (IMM-3224)', () => {
	it('walks back and forward through moves, adds and deletes at any depth', () => {
		const states: Flow[] = [nested()];
		const edits: ((f: Flow) => Flow)[] = [
			(f) => moveStep(f, 'a', { kind: 'row', before: null, scope: 'row-4' }),
			(f) => addWorkflowStep(f, 'row-2'),
			(f) => moveRow(f, 'row-4', { kind: 'row', before: null }),
			(f) => deleteStep(f, 'c')
		];
		let h = emptyHistory<Flow>();
		for (const edit of edits) {
			const before = states[states.length - 1];
			h = pushHistory(h, before);
			states.push(edit(before));
		}
		let now = states[states.length - 1];
		for (let i = states.length - 2; i >= 0; i--) {
			const back = undoHistory(h, now)!;
			expect(back.state).toEqual(states[i]);
			({ state: now, history: h } = back);
		}
		expect(undoHistory(h, now)).toBeNull();
		for (let i = 1; i < states.length; i++) {
			const fwd = redoHistory(h, now)!;
			expect(fwd.state).toEqual(states[i]);
			({ state: now, history: h } = fwd);
		}
		// Every edit left the earlier states as they were.
		expect(states[0]).toEqual(nested());
	});
});
