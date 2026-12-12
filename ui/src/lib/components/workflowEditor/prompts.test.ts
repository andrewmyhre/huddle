import { describe, it, expect } from 'vitest';
import type { Flow, StepNode } from './flow';
import { labelFromName, MAX_INPUTS, newInput, type InputDraft } from './inputs';
import { classify, isInputName, parsePrompt, replaceToken, slugName, stepValues, withPromptInputs, type PromptScope } from './prompts';

const input = (name: string): InputDraft => ({ ...newInput(), name, label: labelFromName(name) });
const tokens = (text: string) => parsePrompt(text).flatMap((p) => ('raw' in p ? [p.token] : []));

const scope = (extra: Partial<PromptScope> = {}): PromptScope => ({ inputs: ['issue'], values: [], ...extra });

describe('prompt placeholders in the new editor (IMM-3200)', () => {
	it('splits a prompt into text and placeholders, trimming only the engine’s spaces', () => {
		expect(parsePrompt('Fix {{ issue }} now')).toEqual([{ text: 'Fix ' }, { raw: '{{ issue }}', token: 'issue', start: 4, end: 15 }, { text: ' now' }]);
		expect(tokens('{{a}}{{\tb\n}} {{Customer Name}} {{ }} {{}} {single} {{steps.plan.answer}}')).toEqual(['a', 'b', 'Customer Name', 'steps.plan.answer']);
		// NBSP is not a space to the engine: the token keeps it.
		expect(tokens('{{ name}}')).toEqual([' name']);
		expect(parsePrompt('{{a}}').map((p) => ('raw' in p ? p.raw : p.text)).join('')).toBe('{{a}}');
	});

	it('classifies each placeholder: input, step value, new, unknown, invalid', () => {
		const values = [{ path: 'steps.plan.output.ids', group: 'Plan', label: 'Ids', type: 'text_list' as const, source: 'step' as const }];
		const s = scope({ values });
		expect(classify('issue', s)).toBe('input');
		expect(classify('steps.plan.output.ids', s)).toBe('step');
		expect(classify('steps.plan.output.ids.0', s)).toBe('step');
		expect(classify('steps.plan.output.idsx', s)).toBe('unknown');
		expect(classify('steps.other.answer', s)).toBe('unknown');
		// IMM-3200: the for-each item names are ordinary: only declared inputs are filled in, and a dotted name never is.
		expect(classify('item', s)).toBe('new');
		expect(classify('item_index', s)).toBe('new');
		expect(classify('item', scope({ inputs: ['item'] }))).toBe('input');
		expect(classify('item.title', s)).toBe('invalid');
		expect(classify('customer_name', s)).toBe('new');
		expect(classify('Customer Name', s)).toBe('invalid');
		expect(classify('2x', s)).toBe('invalid');
		expect(classify(' name', s)).toBe('invalid');
		expect(classify('a'.repeat(41), s)).toBe('invalid');
		expect(isInputName('a'.repeat(40))).toBe(true);
	});

	it('slugs an invalid token into an input name', () => {
		expect(slugName('Customer Name')).toBe('customer_name');
		expect(slugName('  --Hello, World!-- ')).toBe('hello_world');
		expect(slugName('2x')).toBe('v2x');
		expect(slugName(' name')).toBe('name');
		expect(slugName('!!!')).toBe('');
		expect(slugName('A'.repeat(39) + ' b')).toBe('a'.repeat(39));
		expect(slugName('X'.repeat(50))).toHaveLength(40);
		// IMM-3209: accents are folded, not dropped; a script with no a to z leaves nothing.
		expect(slugName('ünïcode')).toBe('unicode');
		expect(slugName('Café crème')).toBe('cafe_creme');
		expect(slugName('日本語')).toBe('');
	});

	it('offers {{unicode}} for {{ünïcode}} (IMM-3209)', () => {
		const [token] = tokens('Hi {{ünïcode}}');
		expect(classify(token, scope())).toBe('invalid');
		expect(slugName(token)).toBe('unicode');
	});

	it('rewrites every placeholder of one token, and only that one', () => {
		expect(replaceToken('Hi {{Customer Name}} and {{ Customer Name }}, {{issue}}', 'Customer Name', 'customer_name')).toBe('Hi {{customer_name}} and {{customer_name}}, {{issue}}');
	});

	it('creates an input, required with its label, for each new valid name a committed prompt writes', () => {
		const inputs = [input('issue')];
		const next = withPromptInputs(inputs, 'Fix {{issue}} for {{customer_name}}, {{ customer_name }}, {{repo}}, {{Bad Name}}, {{steps.plan.answer}}, {{item}}');
		expect(next.slice(0, 1)).toEqual(inputs);
		expect(next.slice(1).map((i) => [i.name, i.label, i.required, i.description])).toEqual([
			['customer_name', 'Customer name', true, ''],
			['repo', 'Repo', true, ''],
			['item', 'Item', true, '']
		]);
		expect(new Set(next.map((i) => i.id)).size).toBe(next.length);
		// Nothing new: the same list.
		expect(withPromptInputs(inputs, 'Fix {{issue}} {{Bad}}')).toBe(inputs);
	});

	it('never creates a steps path or a dotted name; item and item_index are created like any name (IMM-3200)', () => {
		const inputs = [input('issue')];
		expect(withPromptInputs(inputs, '{{item.title}} {{steps.x.answer}}')).toBe(inputs);
		expect(withPromptInputs(inputs, '{{item}} {{item_index}}').map((i) => i.name)).toEqual(['issue', 'item', 'item_index']);
	});

	it('stops at the 20-input cap', () => {
		const inputs = Array.from({ length: MAX_INPUTS - 1 }, (_, i) => input(`in_${i}`));
		const next = withPromptInputs(inputs, '{{first}} {{second}}');
		expect(next.map((i) => i.name).slice(-2)).toEqual(['in_18', 'first']);
		expect(withPromptInputs(next, '{{first}} {{second}}')).toBe(next);
	});

	it('offers the inputs and the earlier steps’ fields, not a parallel sibling, a later step or an ambiguous one', () => {
		const st = (id: string, title: string, fields: string[] = []): StepNode => ({
			id,
			title,
			prompt: '',
			outcomes: fields.length ? [{ id: `${id}-o`, label: null, fields: fields.map((f, i) => ({ id: `${id}-f${i}`, label: f, type: 'text' as const, ...(i === 0 ? { list: true } : {}) })) }] : []
		});
		const flow: Flow = {
			rows: [
				{ id: 'r1', steps: [st('a', 'Plan', ['Ids', 'Summary'])] },
				{ id: 'r2', steps: [st('b', 'Twin'), st('c', 'Twin')] },
				{ id: 'r3', steps: [st('d', 'Left'), st('e', 'Me'), st('f', 'Right')], mode: 'sequential' },
				{ id: 'r4', steps: [st('g', 'Side'), st('h', 'Other')] },
				{ id: 'r5', steps: [st('i', 'Later')] }
			]
		};
		const paths = stepValues(flow, 'e', [input('issue'), { ...newInput() }], (id) => (id === 'a-f1' ? 'kept_name' : undefined)).map((v) => v.path);
		expect(paths).toEqual(['issue', 'steps.plan.answer', 'steps.plan.output.ids', 'steps.plan.output.kept_name', 'steps.left.answer', 'steps.left.output']);
		// In a parallel group the sibling runs at the same time.
		expect(stepValues(flow, 'h', []).map((v) => v.path)).not.toContain('steps.side.answer');
	});

	it('offers a for-each row above the step as a step with its counts, not one below (IMM-3200)', () => {
		const st = (id: string, title: string): StepNode => ({ id, title, prompt: '', outcomes: [{ id: `${id}-o`, label: null, fields: [{ id: `${id}-f`, label: 'Ids', type: 'text', list: true }] }] });
		const each = (id: string, name: string): Flow['rows'][number] => ({ id, steps: [], forEach: { stepId: 'a', fieldId: 'a-f', concurrency: 1, workflowId: null, inputMap: {}, name: ` ${name} ` } });
		const flow: Flow = { rows: [{ id: 'r1', steps: [st('a', 'Plan')] }, each('fe', 'Each issue'), { id: 'r3', steps: [st('b', 'Sum')] }, each('fe2', 'After')] };
		const values = stepValues(flow, 'b', []);
		const counts = ['count', 'finished', 'failed', 'skipped'].map((c) => `steps.each_issue.output.${c}`);
		expect(values.map((v) => v.path)).toEqual(['steps.plan.answer', 'steps.plan.output.ids', 'steps.each_issue.answer', ...counts]);
		expect(values.filter((v) => v.path.startsWith('steps.each_issue.output.')).every((v) => v.group === 'Each issue' && v.type === 'number')).toBe(true);
		expect(classify('steps.each_issue.output.count', { inputs: [], values })).toBe('step');
		expect(classify('steps.after.output.count', { inputs: [], values })).toBe('unknown');
	});

	it('offers a body step its own earlier steps, the outer steps before its for-each and the item; no later step (IMM-3224)', () => {
		const st = (id: string, title: string, list = false): StepNode => ({ id, title, prompt: '', outcomes: list ? [{ id: `${id}-o`, label: null, fields: [{ id: `${id}-f`, label: 'Ids', type: 'text', list: true }] }] : [] });
		const each = (id: string, stepId: string, name: string, body: Flow['rows']): Flow['rows'][number] => ({ id, steps: [], forEach: { stepId, fieldId: `${stepId}-f`, concurrency: 1, workflowId: null, inputMap: {}, name, body } });
		const flow: Flow = {
			rows: [
				{ id: 'r1', steps: [st('a', 'Plan', true)] },
				each('fe', 'a', 'Each issue', [
					{ id: 'r2', steps: [st('b', 'Read', true)] },
					{ id: 'r3', steps: [st('c', 'Me')] },
					{ id: 'r4', steps: [st('d', 'Inner later')] },
					each('fe2', 'b', 'Each id', [{ id: 'r5', steps: [st('e', 'Deep')] }])
				]),
				{ id: 'r6', steps: [st('f', 'Later')] }
			]
		};
		const paths = (id: string) => stepValues(flow, id, [input('issue')]).map((v) => v.path);
		expect(paths('c')).toEqual(['issue', 'item', 'item_index', 'steps.read.answer', 'steps.read.output.ids', 'steps.plan.answer', 'steps.plan.output.ids']);
		// Nested: the inner item, the middle body's steps before the inner for-each, then the top level's.
		expect(paths('e')).toEqual(['issue', 'item', 'item_index', 'steps.read.answer', 'steps.read.output.ids', 'steps.me.answer', 'steps.me.output', 'steps.inner_later.answer', 'steps.inner_later.output', 'steps.plan.answer', 'steps.plan.output.ids']);
		// A top-level step after the for-each sees none of its body.
		// IMM-3228: a body for-each offers its yields before its counts.
		expect(paths('f')).toEqual(['issue', 'steps.plan.answer', 'steps.plan.output.ids', 'steps.each_issue.answer', ...['yields', 'count', 'finished', 'failed', 'skipped'].map((c) => `steps.each_issue.output.${c}`)]);
		const values = stepValues(flow, 'c', []);
		expect(values.find((v) => v.path === 'item')).toMatchObject({ source: 'item', type: 'text' });
		expect(classify('item', { inputs: [], values })).toBe('step');
		expect(classify('item_index', { inputs: [], values })).toBe('step');
		expect(classify('item', { inputs: [], values: stepValues(flow, 'f', []) })).toBe('new');
	});

	it('in a body, {{item}} and {{item_index}} are not made inputs (IMM-3224)', () => {
		expect(withPromptInputs([], 'Fix {{item}} at {{item_index}} for {{owner}}', true).map((i) => i.name)).toEqual(['owner']);
		expect(withPromptInputs([], 'Fix {{item}}').map((i) => i.name)).toEqual(['item']);
	});

	it('slugs step titles as the engine does, with Unicode lowercasing (IMM-3200)', () => {
		const st = (id: string, title: string): StepNode => ({ id, title, prompt: '', outcomes: [] });
		const flow: Flow = { rows: [{ id: 'r1', steps: [st('a', 'Aİb')] }, { id: 'r2', steps: [st('b', 'Straße')] }, { id: 'r3', steps: [st('c', 'Me')] }] };
		const values = stepValues(flow, 'c', []);
		expect(values.map((v) => v.path)).toEqual(['steps.aib.answer', 'steps.aib.output', 'steps.stra_e.answer', 'steps.stra_e.output']);
		const s = { inputs: [], values };
		expect(classify('steps.aib.answer', s)).toBe('step');
		expect(classify('steps.ai_b.answer', s)).toBe('unknown');
		expect(classify('steps.stra_e.output', s)).toBe('step');
	});
});

describe('a body for-each’s yields in suggestions (IMM-3228)', () => {
	const st = (id: string, title: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title, prompt: '', outcomes: [{ id: `${id}-o`, label: null, fields: [{ id: `${id}-f`, label: 'Ids', type: 'text', list: true }] }], ...extra });
	const each = (id: string, name: string, extra: Partial<NonNullable<Flow['rows'][number]['forEach']>>): Flow['rows'][number] => ({ id, steps: [], forEach: { stepId: 'a', fieldId: 'a-f', concurrency: 1, workflowId: null, inputMap: {}, name, ...extra } });
	const after = (fe: Flow['rows'][number]): Flow => ({ rows: [{ id: 'r1', steps: [st('a', 'Plan')] }, fe, { id: 'r9', steps: [st('z', 'Later')] }] });
	const of = (flow: Flow) => stepValues(flow, 'z', []).filter((v) => v.path.startsWith('steps.each.'));

	it('offers steps.<slug>.output.yields before the counts, a list of entries with their fields', () => {
		const values = of(after(each('fe', 'Each', { body: [{ id: 'r2', steps: [st('b', 'Read', { yield: true })] }] })));
		expect(values.map((v) => v.path)).toEqual(['steps.each.answer', ...['yields', 'count', 'finished', 'failed', 'skipped'].map((c) => `steps.each.output.${c}`)]);
		expect(values[1]).toMatchObject({ type: 'object_list', group: 'Each', source: 'step' });
		expect(values[1].itemFields?.map((f) => f.name)).toEqual(['item_index', 'step', 'answer', 'output']);
		expect(classify('steps.each.output.yields', { inputs: [], values })).toBe('step');
	});

	it('offers no yields for a call form, loaded or picked, nor a for-each with neither yet', () => {
		const counts = ['steps.each.answer', ...['count', 'finished', 'failed', 'skipped'].map((c) => `steps.each.output.${c}`)];
		expect(of(after(each('fe', 'Each', { workflowId: 'w' }))).map((v) => v.path)).toEqual(counts);
		const loaded = each('fe', 'Each', { body: [{ id: 'r2', steps: [{ id: 'fe:call', title: 'Workflow step', prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: 'w', inputMap: {}, yield: true }] }] });
		expect(of(after(loaded)).map((v) => v.path)).toEqual(counts);
		expect(of(after(each('fe', 'Each', {}))).map((v) => v.path)).toEqual(counts);
	});
});
