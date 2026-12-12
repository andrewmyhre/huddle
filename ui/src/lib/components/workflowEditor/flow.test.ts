import { describe, it, expect } from 'vitest';
import { addRepeat, addStep, canRepeat, deleteStep, emptyFlow, giveRepeatOutcomes, moveStep, newField, newOutcome, steps, unrepeat, untilOf, updateRow, updateStep, type Flow } from './flow';

/** A flow from rows of step ids: [['a'], ['b', 'c']] is a, then b and c grouped. */
function flowOf(rows: string[][]): Flow {
	return { rows: rows.map((ids, i) => ({ id: `row-${i + 1}`, steps: ids.map((id) => ({ id, title: id, prompt: '', outcomes: [] })) })) };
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

describe('group settings (IMM-3184)', () => {
	it('runs a group in parallel, waiting for all to succeed, until told otherwise', async () => {
		const { modeOf, updateRow, waitForOf } = await import('./flow');
		const f = flowOf([['a', 'b']]);
		expect(modeOf(f.rows[0])).toBe('parallel');
		expect(waitForOf(f.rows[0])).toBe('all_succeed');
		const seq = updateRow(f, 'row-1', { mode: 'sequential' });
		expect(modeOf(seq.rows[0])).toBe('sequential');
		expect(waitForOf(updateRow(f, 'row-1', { waitFor: 'first' }).rows[0])).toBe('first');
		expect(modeOf(f.rows[0])).toBe('parallel');
	});

	it('keeps a group its settings when a step joins or leaves it', async () => {
		const { modeOf, updateRow } = await import('./flow');
		const f = updateRow(flowOf([['a', 'b'], ['c']]), 'row-1', { mode: 'sequential' });
		const joined = moveStep(f, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		expect(shape(joined)).toEqual([['a', 'b', 'c']]);
		expect(modeOf(joined.rows[0])).toBe('sequential');
		expect(modeOf(moveStep(joined, 'c', { kind: 'row', before: null }).rows[0])).toBe('sequential');
	});

	it('keeps a pair its mode and rule when a step is reordered within it (IMM-3193)', async () => {
		const { modeOf, waitForOf } = await import('./flow');
		const seq = updateRow(flowOf([['a', 'b']]), 'row-1', { mode: 'sequential' });
		const swapped = moveStep(seq, 'a', { kind: 'beside', stepId: 'b', side: 'after' });
		expect(shape(swapped)).toEqual([['b', 'a']]);
		expect(modeOf(swapped.rows[0])).toBe('sequential');
		const first = updateRow(flowOf([['a', 'b']]), 'row-1', { waitFor: 'first' });
		const back = moveStep(first, 'b', { kind: 'beside', stepId: 'a', side: 'before' });
		expect(shape(back)).toEqual([['b', 'a']]);
		expect(modeOf(back.rows[0])).toBe('parallel');
		expect(waitForOf(back.rows[0])).toBe('first');
	});

	it('forgets a pair its mode and rule when a member is deleted, so a step dragged beside the survivor regroups at parallel, all succeed (IMM-3193)', async () => {
		const { modeOf, waitForOf } = await import('./flow');
		const f = updateRow(flowOf([['a', 'b'], ['c']]), 'row-1', { mode: 'sequential', waitFor: 'first' });
		const one = deleteStep(f, 'b');
		expect(one.rows[0].mode).toBeUndefined();
		expect(one.rows[0].waitFor).toBeUndefined();
		const again = moveStep(one, 'c', { kind: 'beside', stepId: 'a', side: 'after' });
		expect(shape(again)).toEqual([['a', 'c']]);
		expect(modeOf(again.rows[0])).toBe('parallel');
		expect(waitForOf(again.rows[0])).toBe('all_succeed');
	});
});

describe('for-each (IMM-3184)', () => {
	const withList = (): Flow => {
		const f = flowOf([['q'], ['b'], ['c']]);
		f.rows[0].steps[0].outcomes = [{ id: 'o1', label: null, fields: [{ id: 'issues', label: 'Issues', type: 'text', list: true }] }];
		return f;
	};

	it('adds a for-each right after the step with the list, with no workflow yet and a unique name, once per output', async () => {
		const { addForEach, forEachSource } = await import('./flow');
		const f = addForEach(withList(), 'q', 'issues');
		expect(shape(f)).toEqual([['q'], [], ['b'], ['c']]);
		expect(f.rows[1].forEach).toEqual({ stepId: 'q', fieldId: 'issues', concurrency: 1, workflowId: null, inputMap: {}, name: 'For each Issues' });
		expect(forEachSource(f, f.rows[1])?.field.label).toBe('Issues');
		expect(addForEach(f, 'q', 'issues')).toBe(f);
		// IMM-3191: the name is one no step holds.
		const taken = updateStep(withList(), 'b', { title: 'for each issues' });
		expect(addForEach(taken, 'q', 'issues').rows[1].forEach?.name).toBe('For each Issues 2');
	});

	it('takes no steps: a step dragged near it gets a row of its own, and the for-each keeps its place (IMM-3191)', async () => {
		const { addForEach } = await import('./flow');
		const f = addForEach(withList(), 'q', 'issues');
		const moved = moveStep(f, 'c', { kind: 'row', before: f.rows[1].id });
		expect(shape(moved)).toEqual([['q'], ['c'], [], ['b']]);
		expect(moved.rows[2].forEach).toBeTruthy();
		expect(shape(deleteStep(f, 'b'))).toEqual([['q'], [], ['c']]);
	});

	it('removing a for-each takes the container away (IMM-3191)', async () => {
		const { addForEach, removeForEach } = await import('./flow');
		const f = addForEach(withList(), 'q', 'issues');
		expect(shape(removeForEach(f, f.rows[1].id))).toEqual([['q'], ['b'], ['c']]);
		expect(removeForEach(f, f.rows[1].id).rows.some((r) => r.forEach)).toBe(false);
	});

	it('picks a workflow, giving a single input the item and leaving several unmapped (IMM-3191)', async () => {
		const { addForEach, pickWorkflow, startMap } = await import('./flow');
		const fe = addForEach(withList(), 'q', 'issues').rows[1].forEach!;
		const one = pickWorkflow(fe, { id: 'w1', inputs: [{ name: 'issue' }] });
		expect(one).toMatchObject({ workflowId: 'w1', inputMap: { issue: '{{item}}' } });
		const two = pickWorkflow(one, { id: 'w2', inputs: [{ name: 'a' }, { name: 'b' }] });
		expect(two).toMatchObject({ workflowId: 'w2', inputMap: {} });
		expect(pickWorkflow(fe, { id: 'w3', inputs: [] }).inputMap).toEqual({});
		// IMM-3227: a Workflow step outside a body starts with nothing mapped, even with a single input.
		expect(startMap({ id: 'w1', inputs: [{ name: 'issue' }] }, false)).toEqual({});
		expect(startMap({ id: 'w1', inputs: [{ name: 'issue' }] }, true)).toEqual({ issue: '{{item}}' });
	});

	it('loses its source when the output stops being a list or goes', async () => {
		const { addForEach, forEachSource, updateStep } = await import('./flow');
		const f = addForEach(withList(), 'q', 'issues');
		expect(forEachSource(updateStep(f, 'q', { outcomes: [{ id: 'o1', label: null, fields: [{ id: 'issues', label: 'Issues', type: 'text' }] }] }), f.rows[1])).toBeNull();
		expect(forEachSource(updateStep(f, 'q', { outcomes: [] }), f.rows[1])).toBeNull();
	});
});

describe('outcomes (IMM-3196)', () => {
	const field = (id: string, label = '', type: 'text' | 'number' | 'list' = 'text') => (type === 'list' ? { id, label, type: 'text' as const, list: true } : { id, label, type });

	it('adds a field to a step with none as its implicit outcome, and to the outcome asked (else the last)', async () => {
		const { addField } = await import('./flow');
		const one = addField([], null, field('a'));
		expect(one).toEqual([{ id: expect.any(String), label: null, fields: [field('a')] }]);
		const two = [
			{ id: 'o1', label: 'Approved', fields: [] },
			{ id: 'o2', label: 'Rejected', fields: [] }
		];
		expect(addField(two, 'o1', field('b')).map((o) => o.fields.length)).toEqual([1, 0]);
		expect(addField(two, null, field('b')).map((o) => o.fields.length)).toEqual([0, 1]);
	});

	it('adding an outcome names the implicit one Done (same id and fields), or adds just the new one to a step with none (IMM-3196)', async () => {
		const { addOutcome, newOutcome } = await import('./flow');
		const added = newOutcome();
		expect(addOutcome([{ id: 'o1', label: null, fields: [field('a', 'Summary')] }], added)).toEqual([{ id: 'o1', label: 'Done', fields: [field('a', 'Summary')] }, added]);
		expect(addOutcome([], added)).toEqual([added]);
		const named = [{ id: 'o1', label: 'Approved', fields: [] }];
		expect(addOutcome(named, added)).toEqual([...named, added]);
	});

	it('settles a lone Done with fields back to implicit, and an implicit outcome with no fields to none', async () => {
		const { tidyOutcomes } = await import('./flow');
		expect(tidyOutcomes([{ id: 'o1', label: 'done', fields: [field('a', 'Summary')] }])).toEqual([{ id: 'o1', label: null, fields: [field('a', 'Summary')] }]);
		// A lone Done with no fields stays named (IMM-3196): the first outcome of a step, just named Done, does not vanish.
		const doneOnly = [{ id: 'o1', label: 'Done', fields: [] }];
		expect(tidyOutcomes(doneOnly)).toBe(doneOnly);
		expect(tidyOutcomes([{ id: 'o1', label: null, fields: [] }])).toEqual([]);
		const lone = [{ id: 'o1', label: 'Approved', fields: [] }];
		expect(tidyOutcomes(lone)).toBe(lone);
		const two = [
			{ id: 'o1', label: 'Done', fields: [] },
			{ id: 'o2', label: 'Rejected', fields: [] }
		];
		expect(tidyOutcomes(two)).toBe(two);
	});

	it('fans out over no list field of a named outcome (IMM-3191), finds and warns about one loaded so, and lists every field of a step', async () => {
		const { addForEach, fieldsOf, forEachSource, forEachWarning, hasNamedOutcome } = await import('./flow');
		const f = flowOf([['q'], ['b']]);
		f.rows[0].steps[0].outcomes = [
			{ id: 'o1', label: 'Found', fields: [field('s', 'Summary')] },
			{ id: 'o2', label: 'More', fields: [field('issues', 'Issues', 'list')] }
		];
		expect(fieldsOf(f.rows[0].steps[0]).map((x) => x.id)).toEqual(['s', 'issues']);
		expect(hasNamedOutcome(f.rows[0].steps[0])).toBe(true);
		expect(hasNamedOutcome(f.rows[1].steps[0])).toBe(false);
		expect(addForEach(f, 'q', 'issues')).toBe(f);
		// As loaded from the server, or made before the rule: found, with why it cannot run.
		const fe: typeof f = { rows: [f.rows[0], { id: 'row-9', steps: [], forEach: { stepId: 'q', fieldId: 'issues', concurrency: 1, workflowId: null, inputMap: {}, name: 'For each Issues' } }, f.rows[1]] };
		expect(forEachSource(fe, fe.rows[1])?.field.label).toBe('Issues');
		expect(forEachSource(fe, fe.rows[1])?.outcome.label).toBe('More');
		expect(forEachWarning(fe, fe.rows[1])).toBe('“Issues” only exists when “More” is chosen.');
		expect(forEachSource(updateStep(fe, 'q', { outcomes: [{ id: 'o1', label: 'Found', fields: [] }] }), fe.rows[1])).toBeNull();
		// The implicit outcome's list: a for-each, with nothing to warn about.
		const shared = updateStep(f, 'q', { outcomes: [{ id: 'o0', label: null, fields: [field('issues', 'Issues', 'list')] }] });
		const ok = addForEach(shared, 'q', 'issues');
		expect(ok.rows[1].forEach).toMatchObject({ stepId: 'q', fieldId: 'issues' });
		expect(forEachWarning(ok, ok.rows[1])).toBeNull();
	});
});

describe('Repeat containers (IMM-3194)', () => {
	const repeatOf = (f: Flow) => f.rows.map((r) => (r.repeat ? 'repeat' : r.steps.length > 1 ? 'group' : 'plain'));

	it('wraps a step alone in its row, and refuses a step in a group or already in a repeat', () => {
		const f = flowOf([['a'], ['b', 'c']]);
		const wrapped = addRepeat(f, 'a');
		expect(repeatOf(wrapped)).toEqual(['repeat', 'group']);
		expect(wrapped.rows[0].repeat).toEqual({ untilOutcomeId: null });
		expect(canRepeat(wrapped, 'a')).toBe(false);
		expect(addRepeat(wrapped, 'a')).toBe(wrapped);
		expect(canRepeat(f, 'b')).toBe(false);
		expect(addRepeat(f, 'b')).toBe(f);
	});

	it('picks the step’s first named outcome as the until when it has one', () => {
		const done = newOutcome('Done');
		const f = updateStep(flowOf([['a']]), 'a', { outcomes: [done, newOutcome('Retry')] });
		expect(untilOf(addRepeat(f, 'a').rows[0])?.id).toBe(done.id);
	});

	it('takes steps dragged beside its steps in sequence, and goes when its last step leaves', () => {
		let f = addRepeat(flowOf([['a'], ['b'], ['c']]), 'b');
		f = moveStep(f, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		f = moveStep(f, 'a', { kind: 'beside', stepId: 'b', side: 'before' });
		expect(shape(f)).toEqual([['a', 'b', 'c']]);
		expect(repeatOf(f)).toEqual(['repeat']);
		f = moveStep(f, 'a', { kind: 'row', before: null });
		f = moveStep(f, 'b', { kind: 'row', before: null });
		expect(shape(f)).toEqual([['c'], ['a'], ['b']]);
		expect(repeatOf(f)).toEqual(['repeat', 'plain', 'plain']);
		f = moveStep(f, 'c', { kind: 'row', before: null });
		expect(repeatOf(f)).toEqual(['plain', 'plain', 'plain']);
	});

	it('waits only for an outcome of its last step', () => {
		let f = giveRepeatOutcomes(addRepeat(flowOf([['a'], ['b']]), 'a'), 'row-1');
		expect(untilOf(f.rows[0])?.label).toBe('Done');
		f = moveStep(f, 'b', { kind: 'beside', stepId: 'a', side: 'after' });
		expect(untilOf(f.rows[0])).toBeNull();
	});

	it('gives a last step with no named outcomes Done and Try again, keeping its fields with Done, and picks Done', () => {
		const field = newField();
		let f = addRepeat(updateStep(flowOf([['a']]), 'a', { outcomes: [{ ...newOutcome(null), fields: [field] }] }), 'a');
		f = giveRepeatOutcomes(f, 'row-1');
		const outcomes = f.rows[0].steps[0].outcomes;
		expect(outcomes.map((o) => o.label)).toEqual(['Done', 'Try again']);
		expect(outcomes[0].fields).toEqual([field]);
		expect(untilOf(f.rows[0])?.id).toBe(outcomes[0].id);
		// Named already: nothing changes.
		expect(giveRepeatOutcomes(f, 'row-1')).toBe(f);
	});

	it('stops repeating: one step a plain row, several a sequential group', () => {
		const one = addRepeat(flowOf([['a']]), 'a');
		expect(updateRow(one, 'row-1', unrepeat(one.rows[0])).rows[0].repeat).toBeUndefined();
		const two = moveStep(addRepeat(flowOf([['a'], ['b']]), 'a'), 'b', { kind: 'beside', stepId: 'a', side: 'after' });
		const out = updateRow(two, 'row-1', unrepeat(two.rows[0])).rows[0];
		expect(out.repeat).toBeUndefined();
		expect(out.mode).toBe('sequential');
	});
});
