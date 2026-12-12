import { describe, it, expect } from 'vitest';
import { fold, rowKey, searchFlow, stepKey } from './search';
import type { Flow, StepNode } from './flow';

/** IMM-3256: the editor search's matching. */
const step = (id: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title: id, prompt: '', outcomes: [], ...extra });

const flow: Flow = {
	rows: [
		{ id: 'row-1', steps: [step('Plan', { prompt: 'Read the issue carefully', outcomes: [{ id: 'o1', label: null, fields: [{ id: 'f1', label: 'Tasks', type: 'text', list: true }, { id: 'f2', label: 'People', type: 'object', list: true, fields: [{ id: 's1', label: 'Email address', type: 'text' }] }] }] })] },
		{ id: 'row-2', steps: [step('Left'), step('Right')], mode: 'sequential' },
		{ id: 'row-3', steps: [step('Gate', { kind: 'approval', prompt: 'Approve the café menu?', outcomes: [{ id: 'a1', label: 'Ship it', fields: [] }], gateFields: [{ id: 'g1', label: 'Reviewer note', type: 'text' }] })] },
		{ id: 'row-4', steps: [step('Draft', { outcomes: [{ id: 'd1', label: 'Looks good', fields: [] }] })], repeat: { untilOutcomeId: 'd1' } },
		{
			id: 'row-5',
			steps: [],
			forEach: { stepId: 'Plan', fieldId: 'f1', concurrency: 1, workflowId: null, inputMap: {}, name: 'Every task', body: [{ id: 'row-6', steps: [step('Fix', { prompt: 'Fix {{item}}' }), step('Call', { kind: 'workflow', callWorkflowId: 'w-9', inputMap: {} })] }] }
		}
	]
};
const names = (id: string) => (id === 'w-9' ? 'Deploy service' : undefined);
const find = (q: string) => searchFlow(flow, q, names);

describe('editor search matching (IMM-3256)', () => {
	it('matches nothing for an empty or blank query', () => {
		expect(find('')).toEqual([]);
		expect(find('   ')).toEqual([]);
	});

	it('matches step names, prompts and gate messages', () => {
		expect(find('plan')).toEqual([stepKey('Plan')]);
		expect(find('CAREFULLY')).toEqual([stepKey('Plan')]);
		expect(find('menu')).toEqual([stepKey('Gate')]);
	});

	it('matches output labels and field names, a gate’s fields and a list of objects’ fields', () => {
		expect(find('ship')).toEqual([stepKey('Gate')]);
		expect(find('tasks')).toEqual([stepKey('Plan'), rowKey('row-5')]);
		expect(find('reviewer')).toEqual([stepKey('Gate')]);
		expect(find('email')).toEqual([stepKey('Plan')]);
	});

	it('matches for-each and Repeat labels, but not a group, which shows no name', () => {
		expect(find('sequential')).toEqual([]);
		expect(find('parallel group')).toEqual([]);
		expect(find('every task')).toEqual([rowKey('row-5')]);
		expect(find('for each')).toEqual([rowKey('row-5')]);
		expect(find('looks good')).toEqual([rowKey('row-4'), stepKey('Draft')]);
		expect(find('repeat until')).toEqual([rowKey('row-4')]);
	});

	it('matches steps in a for-each body and a Workflow step by its called workflow’s name', () => {
		expect(find('fix')).toEqual([stepKey('Fix')]);
		expect(find('deploy')).toEqual([stepKey('Call')]);
		// No name known yet: no match, and no error.
		expect(searchFlow(flow, 'deploy')).toEqual([]);
	});

	it('ignores accents both ways', () => {
		expect(fold('Café Ünïcode')).toBe('cafe unicode');
		expect(find('cafe')).toEqual([stepKey('Gate')]);
		const accented: Flow = { rows: [{ id: 'r', steps: [step('Résumé check')] }] };
		expect(searchFlow(accented, 'resume')).toEqual([stepKey('Résumé check')]);
		expect(searchFlow(accented, 'RÉSUMÉ')).toEqual([stepKey('Résumé check')]);
	});

	it('lists matches in drawn order: a container’s label, its steps, then its body', () => {
		expect(find('e')).toEqual([stepKey('Plan'), stepKey('Left'), stepKey('Gate'), rowKey('row-4'), rowKey('row-5'), stepKey('Fix'), stepKey('Call')]);
	});

	it('matches a call form loaded as its one Workflow step as the for-each, by the workflow’s name', () => {
		const call: Flow = {
			rows: [
				{ id: 'row-1', steps: [step('Plan', { outcomes: [{ id: 'o1', label: null, fields: [{ id: 'f1', label: 'Items', type: 'text', list: true }] }] })] },
				{ id: 'row-2', steps: [], forEach: { stepId: 'Plan', fieldId: 'f1', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [step('row-2:call', { title: 'Workflow step', kind: 'workflow', callWorkflowId: 'w-9', inputMap: { item: '{{item}}' }, yield: true })] }] } }
			]
		};
		expect(searchFlow(call, 'deploy', names)).toEqual([rowKey('row-2')]);
	});

	it('stays fast on a large workflow', () => {
		const big: Flow = { rows: Array.from({ length: 2000 }, (_, i) => ({ id: `r${i}`, steps: [step(`Step ${i}`, { prompt: 'Do the thing with some longer prompt text '.repeat(10) })] })) };
		const t0 = performance.now();
		expect(searchFlow(big, 'step 1999')).toEqual([stepKey('Step 1999')]);
		expect(performance.now() - t0).toBeLessThan(500);
	});
});
