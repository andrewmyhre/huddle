import { describe, it, expect } from 'vitest';
import { bodyOf, moveRow, moveStep, setRowYield, setYield, unyieldCall, updateRow, yieldNames, type Flow, type ForEach, type Row, type StepNode } from './flow';

// IMM-3228 (ADR 0006 3.5): yield on a body's steps, a nested for-each and a parallel group's join, in the model.

const st = (id: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title: id.toUpperCase(), prompt: '', outcomes: [], ...extra });
const each = (name: string, body?: Row[], extra: Partial<ForEach> = {}): ForEach => ({ stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name, body, ...extra });

/** A, then a for-each whose body is B, a parallel group of C and D, and a nested for-each holding E. */
const flow = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [st('a')] },
		{
			id: 'row-2',
			steps: [],
			forEach: each('Outer', [
				{ id: 'row-3', steps: [st('b')] },
				{ id: 'row-4', steps: [st('c'), st('d')], mode: 'parallel' },
				{ id: 'row-5', steps: [], forEach: each('Inner', [{ id: 'row-6', steps: [st('e')] }]) }
			])
		}
	]
});
const outer = (f: Flow) => f.rows[1].forEach!;
const body = (f: Flow) => bodyOf(outer(f));

describe('setRowYield (IMM-3228)', () => {
	it('sets and clears a nested for-each’s yield and a parallel group’s join yield', () => {
		let f = setRowYield(flow(), 'row-5', true);
		expect(body(f)[2].forEach!.yield).toBe(true);
		f = setRowYield(f, 'row-4', true);
		expect(body(f)[1].joinYield).toBe(true);
		f = setRowYield(setRowYield(f, 'row-5', false), 'row-4', false);
		expect(f).toEqual(flow());
	});

	it('refuses yield at the top level, on a row with no join, and changes nothing when it already holds', () => {
		const f = flow();
		expect(setRowYield(f, 'row-2', true)).toBe(f);
		expect(setRowYield(f, 'row-3', true)).toBe(f);
		expect(setRowYield(f, 'row-4', false)).toBe(f);
		const seq = updateRow(f, 'row-4', { mode: 'sequential' });
		expect(setRowYield(seq, 'row-4', true)).toBe(seq);
	});

	it('drops what yields on a row moved to the top level, and a join’s yield once its group is one step', () => {
		let f = setRowYield(setRowYield(setYield(flow(), 'e', true), 'row-5', true), 'row-4', true);
		const up = moveRow(f, 'row-5', { kind: 'row', before: null, scope: null });
		// The for-each loses its own yield; its body keeps E's, which yields to it.
		expect(up.rows.at(-1)!.forEach!.yield).toBeUndefined();
		expect(bodyOf(up.rows.at(-1)!.forEach!)[0].steps[0].yield).toBe(true);
		const group = moveRow(f, 'row-4', { kind: 'row', before: null, scope: null });
		expect(group.rows.at(-1)!.joinYield).toBeUndefined();
		f = moveStep(f, 'd', { kind: 'row', before: null, scope: 'row-2' });
		expect(body(f).find((r) => r.id === 'row-4')).toEqual({ id: 'row-4', steps: [st('c')] });
	});
});

describe('yieldNames (IMM-3228)', () => {
	it('lists what yields in the body’s own rows in order, not a nested body’s', () => {
		expect(yieldNames(outer(flow()))).toEqual([]);
		const f = setRowYield(setRowYield(setYield(setYield(flow(), 'e', true), 'b', true), 'row-4', true), 'row-5', true);
		expect(yieldNames(outer(f))).toEqual(['B', 'Join', 'Inner']);
		const g = setYield(f, 'd', true);
		expect(yieldNames(outer(g))).toEqual(['B', 'D', 'Join', 'Inner']);
	});

	it('numbers joins when the body has more than one parallel group, and ignores a sequential group’s', () => {
		const two = updateRow(flow(), 'row-2', { forEach: each('Outer', [{ id: 'row-3', steps: [st('b'), st('x')], mode: 'parallel' }, { id: 'row-4', steps: [st('c'), st('d')], mode: 'parallel' }]) });
		expect(yieldNames(outer(setRowYield(two, 'row-4', true)))).toEqual(['Join 2']);
		const seq = updateRow(setRowYield(flow(), 'row-4', true), 'row-4', { mode: 'sequential' });
		expect(yieldNames(outer(seq))).toEqual([]);
	});
});

describe('unyieldCall (IMM-3228, ADR 0006 3.6)', () => {
	const W = 'w-1';
	it('turns a call form into a body holding a Workflow step that does not yield', () => {
		const f: Flow = { rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [], forEach: each('Each', undefined, { workflowId: W, inputMap: { issue: '{{item}}' } }) }] };
		const g = unyieldCall(f, 'row-2');
		const fe = g.rows[1].forEach!;
		expect([fe.workflowId, fe.inputMap]).toEqual([null, {}]);
		expect(bodyOf(fe)).toHaveLength(1);
		expect(bodyOf(fe)[0].steps[0]).toMatchObject({ kind: 'workflow', callWorkflowId: W, inputMap: { issue: '{{item}}' } });
		expect(bodyOf(fe)[0].steps[0].yield).toBeUndefined();
	});

	it('clears the yield of a loaded call form’s one Workflow step, and leaves anything else alone', () => {
		const call = st('row-2:call', { kind: 'workflow', callWorkflowId: W, inputMap: {}, yield: true });
		const f: Flow = { rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [], forEach: each('Each', [{ id: 'row-3', steps: [call] }]) }] };
		expect(bodyOf(unyieldCall(f, 'row-2').rows[1].forEach!)[0].steps[0].yield).toBeUndefined();
		expect(unyieldCall(flow(), 'row-2')).toEqual(flow());
		expect(unyieldCall(flow(), 'row-1')).toEqual(flow());
	});
});
