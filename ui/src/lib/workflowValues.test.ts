import { describe, expect, it } from 'vitest';
import { availableValues, groupValues, hasValue, itemValues, listValues, outputValues, precedingStepIDs, suggestionsOf, templateOf, isListType, valueTypeOf } from './workflowValues';

// The values available at a step (IMM-3178): what the pickers and the `{{` list offer.
const field = (name: string, type: string, extra: object = {}) => ({ name, label: name.toUpperCase(), type, ...extra });
const steps = [
	{ id: 'a', name: 'Assess size', kind: 'prompt', output_fields: [field('ids', 'text_list'), field('summary', 'text'), field('parts', 'object_list', { fields: [field('title', 'text'), field('points', 'number')] })] },
	{ id: 'b', name: 'Review', kind: 'prompt', output_fields: [field('ok', 'yes_no')] },
	{ id: 'c', name: 'Free', kind: 'prompt', output_fields: [] },
	{ id: 'd', name: 'Run child', kind: 'sub_workflow', call_workflow_id: 'wc' },
	{ id: 'e', name: 'Every part', kind: 'for_each', call_workflow_id: 'wc' },
	{ id: 'j', name: 'Wait', kind: 'join' },
	{ id: 'f', name: 'Target', kind: 'for_each', call_workflow_id: 'wc' }
] as never[];
const to = (from: string, target: string | null) => ({ from_step_id: from, to_step_id: target });
const inputs = [{ name: 'issue', label: 'Issue', description: '', required: true }];
const workflows = [{ id: 'wc', outputs: [{ name: 'merged', label: 'Merged', type: 'yes_no', description: '', from: 'x' }, { name: 'prs', label: 'PRs', type: 'object_list', description: '', from: 'y', fields: [field('url', 'text')] }] }] as never[];
const paths = (o: { path: string }[]) => o.map((x) => x.path);

describe('which steps can come before a step', () => {
	it('is every step a path of links leads from, however long', () => {
		const links = [to('a', 'b'), to('b', 'c'), to('c', 'f'), to('d', 'a')];
		expect([...precedingStepIDs(links, 'f')].sort()).toEqual(['a', 'b', 'c', 'd']);
		expect([...precedingStepIDs(links, 'a')]).toEqual(['d']);
	});
	it('includes a step itself only when it is in a loop, and ignores End links', () => {
		expect([...precedingStepIDs([to('a', 'b'), to('b', 'a'), to('b', null)], 'a')].sort()).toEqual(['a', 'b']);
		expect([...precedingStepIDs([to('a', 'b')], 'b')]).toEqual(['a']);
	});
});

describe('the values available at a step', () => {
	const links = [to('a', 'b'), to('b', 'f'), to('d', 'f'), to('j', 'f')];
	it('offers the inputs, then only steps that can run before, each with its answer and declared fields', () => {
		const out = availableValues({ steps, links, workflows, inputs, selfID: 'f' });
		expect(paths(out)).toEqual([
			'issue',
			'steps.assess_size.answer', 'steps.assess_size.output.ids', 'steps.assess_size.output.summary', 'steps.assess_size.output.parts',
			'steps.review.answer', 'steps.review.output.ok',
			'steps.run_child.answer', 'steps.run_child.output.merged', 'steps.run_child.output.prs'
		]);
		// Not offered: a step with no path to this one, a join, and the step itself.
		expect(hasValue(out, 'steps.free.answer')).toBe(false);
		expect(hasValue(out, 'steps.wait.answer')).toBe(false);
		expect(hasValue(out, 'steps.target.answer')).toBe(false);
	});
	it('offers a free-output step as its whole output only, and the callee outputs of a sub-workflow', () => {
		const out = availableValues({ steps, links: [to('c', 'f')], workflows, selfID: 'f' });
		expect(out.map((o) => [o.path, o.whole ?? false])).toEqual([['steps.free.answer', false], ['steps.free.output', true]]);
		const bare = availableValues({ steps, links: [to('d', 'f')], workflows: [], selfID: 'f' });
		expect(paths(bare)).toEqual(['steps.run_child.answer', 'steps.run_child.output']);
	});
	it('offers the counts of a for-each step', () => {
		const out = availableValues({ steps, links: [to('e', 'f')], selfID: 'f' });
		expect(paths(out)).toContain('steps.every_part.output.finished');
		expect(out.find((o) => o.path === 'steps.every_part.output.count')?.type).toBe('number');
	});
	it('offers a step not yet saved the inputs alone, and the outputs form every step', () => {
		expect(paths(availableValues({ steps, links, inputs, selfID: null }))).toEqual(['issue']);
		const all = availableValues({ steps, workflows });
		expect(hasValue(all, 'steps.free.answer')).toBe(true);
		expect(paths(outputValues(all))).not.toContain('steps.free.output');
		expect(paths(outputValues(availableValues({ steps, inputs })))).not.toContain('issue');
	});
	it('leaves out a step whose name another step shares, because its path would be ambiguous', () => {
		const dup = [steps[0], { ...(steps[0] as object), id: 'x', name: 'assess SIZE' }, steps[6]] as never[];
		expect(paths(availableValues({ steps: dup, links: [to('a', 'f'), to('x', 'f')], selfID: 'f' }))).toEqual([]);
	});
	it('uses a given slug instead of the ASCII one, also for ambiguity (IMM-3200)', () => {
		const one = [{ id: 'a', name: 'Aİb' }];
		expect(paths(availableValues({ steps: one }))).toEqual(['steps.ai_b.answer', 'steps.ai_b.output']);
		expect(paths(availableValues({ steps: [{ ...one[0], slug: 'aib' }] }))).toEqual(['steps.aib.answer', 'steps.aib.output']);
		const two = [{ id: 'a', name: 'X', slug: 'same' }, { id: 'b', name: 'Y', slug: 'same' }];
		expect(availableValues({ steps: two })).toEqual([]);
	});
});

describe('filters and the for-each item', () => {
	const at = availableValues({ steps, links: [to('a', 'f'), to('d', 'f')], workflows, inputs, selfID: 'f' });
	it('offers only lists to a for-each, from steps and from called workflows', () => {
		expect(paths(listValues(at))).toEqual(['steps.assess_size.output.ids', 'steps.assess_size.output.parts', 'steps.run_child.output.prs']);
	});
	it('gives the item as text for a list of text', () => {
		const item = itemValues(at, 'steps.assess_size.output.ids');
		expect(item.map((o) => [o.path, o.type])).toEqual([['item', 'text'], ['item_index', 'number']]);
	});
	it('gives each field of a list of objects, the whole item and its index', () => {
		expect(itemValues(at, 'steps.assess_size.output.parts').map((o) => [o.path, o.type])).toEqual([['item', 'object'], ['item.title', 'text'], ['item.points', 'number'], ['item_index', 'number']]);
		expect(paths(itemValues(at, 'steps.run_child.output.prs'))).toContain('item.url');
	});
	it('gives only the item and its index before a list is chosen or when the path is not a list', () => {
		expect(paths(itemValues(at, ''))).toEqual(['item', 'item_index']);
		expect(paths(itemValues(at, 'steps.assess_size.output.summary'))).toEqual(['item', 'item_index']);
	});
});

describe('templates, suggestions and groups', () => {
	const at = availableValues({ steps, links: [to('a', 'f')], inputs, selfID: 'f' });
	it('writes a pick as the template the server resolves', () => {
		expect(templateOf({ path: 'steps.assess_size.output.ids' })).toBe('{{steps.assess_size.output.ids}}');
	});
	it('gives the same values to the `{{` list, with the step in the label and the type as the kind', () => {
		const s = suggestionsOf(at);
		expect(s[0]).toMatchObject({ name: 'issue', label: 'Issue', kind: 'input' });
		expect(s.find((x) => x.name === 'steps.assess_size.output.ids')).toMatchObject({ label: 'Assess size: IDS', kind: 'list of text' });
	});
	it('groups by where a value comes from, in order', () => {
		expect(groupValues(at).map((g) => g.group)).toEqual(['Workflow inputs', 'Assess size']);
	});
});

describe('the type of a declared field (IMM-3274)', () => {
	it('is its base type, a list of it, a declared object, or a legacy list type', () => {
		expect(valueTypeOf('text')).toBe('text');
		expect(valueTypeOf('number', true)).toBe('number_list');
		expect(valueTypeOf('yes_no', true)).toBe('yes_no_list');
		expect(valueTypeOf('object')).toBe('one_object');
		expect(valueTypeOf('object', true)).toBe('object_list');
		expect(valueTypeOf('text_list')).toBe('text_list');
		expect(valueTypeOf('object_list')).toBe('object_list');
		expect(['text', 'number_list', 'object_list', 'one_object'].map((t) => isListType(t as never))).toEqual([false, true, true, false]);
	});
	it('gives a for-each over a list of numbers a number item, and over objects an object', () => {
		const options = [
			{ path: 'steps.a.output.nums', group: 'A', label: 'Nums', type: 'number_list' as const, source: 'step' as const },
			{ path: 'steps.a.output.flags', group: 'A', label: 'Flags', type: 'yes_no_list' as const, source: 'step' as const }
		];
		expect(itemValues(options, 'steps.a.output.nums').map((o) => [o.path, o.type])).toEqual([['item', 'number'], ['item_index', 'number']]);
		expect(itemValues(options, 'steps.a.output.flags')[0]).toMatchObject({ path: 'item', type: 'yes_no' });
		expect(listValues(options)).toHaveLength(2);
	});
});
