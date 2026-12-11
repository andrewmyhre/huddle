import { describe, it, expect } from 'vitest';
import { addStep, deleteStep, emptyFlow, moveStep, steps, updateStep, type Flow } from './flow';

/** A flow from rows of step ids: [['a'], ['b', 'c']] is a, then b and c grouped. */
function flowOf(rows: string[][]): Flow {
	return { rows: rows.map((ids, i) => ({ id: `row-${i + 1}`, steps: ids.map((id) => ({ id, title: id, prompt: '', output: null })) })) };
}
const shape = (f: Flow) => f.rows.map((r) => r.steps.map((s) => s.id));

describe('flow edits (IMM-3184)', () => {
	it('starts with one placeholder step', () => {
		expect(shape(emptyFlow())).toEqual([['step-1']]);
	});

	it('updates one step, deletes a step and drops the row it empties', () => {
		const f = flowOf([['a'], ['b', 'c']]);
		expect(steps(updateStep(f, 'b', { title: 'Build' })).find((s) => s.id === 'b')?.title).toBe('Build');
		expect(shape(deleteStep(f, 'a'))).toEqual([['b', 'c']]);
		expect(shape(deleteStep(f, 'b'))).toEqual([['a'], ['c']]);
	});

	it('adds a step as a new last row with fresh ids', () => {
		const f = addStep(emptyFlow());
		expect(shape(f)).toEqual([['step-1'], ['step-2']]);
		expect(f.rows.map((r) => r.id)).toEqual(['row-1', 'row-2']);
	});
});

describe('moving a step (IMM-3184)', () => {
	it('groups a step beside another, before or after it, and drops the row it left', () => {
		const f = flowOf([['a'], ['b'], ['c']]);
		expect(shape(moveStep(f, 'c', { kind: 'beside', stepId: 'a', side: 'after' }))).toEqual([['a', 'c'], ['b']]);
		expect(shape(moveStep(f, 'c', { kind: 'beside', stepId: 'a', side: 'before' }))).toEqual([['c', 'a'], ['b']]);
	});

	it('reverses: a step dragged out of a group into a gap becomes a row of its own', () => {
		const grouped = moveStep(flowOf([['a'], ['b'], ['c']]), 'c', { kind: 'beside', stepId: 'a', side: 'after' });
		expect(shape(moveStep(grouped, 'c', { kind: 'row', before: null }))).toEqual([['a'], ['b'], ['c']]);
		const g = flowOf([['a', 'b'], ['c']]);
		expect(shape(moveStep(g, 'b', { kind: 'row', before: 'row-1' }))).toEqual([['b'], ['a'], ['c']]);
		expect(shape(moveStep(g, 'b', { kind: 'row', before: 'row-2' }))).toEqual([['a'], ['b'], ['c']]);
	});

	it('reorders single steps, and keeps the row id when the step leaves its row empty', () => {
		const f = flowOf([['a'], ['b'], ['c']]);
		const moved = moveStep(f, 'a', { kind: 'row', before: null });
		expect(shape(moved)).toEqual([['b'], ['c'], ['a']]);
		expect(moved.rows.map((r) => r.id)).toEqual(['row-2', 'row-3', 'row-1']);
		expect(shape(moveStep(f, 'c', { kind: 'row', before: 'row-1' }))).toEqual([['c'], ['a'], ['b']]);
	});

	it('changes nothing for a drop where the step already is', () => {
		const f = flowOf([['a'], ['b']]);
		expect(shape(moveStep(f, 'a', { kind: 'row', before: 'row-2' }))).toEqual([['a'], ['b']]);
		expect(moveStep(f, 'a', { kind: 'beside', stepId: 'a', side: 'after' })).toBe(f);
		expect(moveStep(f, 'zz', { kind: 'row', before: null })).toBe(f);
	});

	it('moves a step within its group', () => {
		const f = flowOf([['a', 'b', 'c']]);
		expect(shape(moveStep(f, 'a', { kind: 'beside', stepId: 'c', side: 'after' }))).toEqual([['b', 'c', 'a']]);
	});
});
