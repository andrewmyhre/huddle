import { describe, expect, it } from 'vitest';
import { callSummary, callsWorkflow, kindOf, listPathOptions, referenceSuggestions, stepSlug, takesAnswers } from './workflowKinds';
import { cardHeight, outputRow, outputRows } from './workflowCanvas';

describe('step kinds (IMM-3169)', () => {
	it('a step with no kind is a prompt step', () => {
		expect(kindOf({})).toBe('prompt');
		expect(kindOf({ kind: 'join' })).toBe('join');
	});
	it('says which kinds call a workflow and which take answers', () => {
		expect(['prompt', 'join', 'sub_workflow', 'for_each'].map((k) => [callsWorkflow(k as never), takesAnswers(k as never)])).toEqual([[false, true], [false, false], [true, true], [true, false]]);
	});
	it('slugs a step name the way the engine does', () => {
		expect(stepSlug('Assess size')).toBe('assess_size');
		expect(stepSlug('  Split / the  issue! ')).toBe('split_the_issue');
	});
	it('suggests inputs and the answer and output of the other steps, the seam the typed pickers replace', () => {
		const out = referenceSuggestions([{ name: 'issue', label: 'Issue', description: '', required: true }], [{ id: '1', name: 'Assess size' }, { id: '2', name: 'Me' }], '2');
		expect(out.map((s) => s.name)).toEqual(['issue', 'steps.assess_size.answer', 'steps.assess_size.output']);
		expect(listPathOptions([{ id: '1', name: 'Assess size' }, { id: '2', name: 'Me' }], '2')).toEqual(['steps.assess_size.output']);
	});
	it('summarises a call step', () => {
		expect(callSummary({ kind: 'sub_workflow', call_workflow_id: null as never, concurrency: 1, list_path: '' }, undefined)).toBe('Runs no workflow chosen.');
		expect(callSummary({ kind: 'for_each', call_workflow_id: 'w', concurrency: 2, list_path: 'steps.a.output' }, 'Child')).toBe('Runs Child for each item of steps.a.output, 2 at a time.');
	});
	it('lays a join and a for-each out with the Any row only, and the others with answers, + and Any', () => {
		expect(outputRows({ kind: 'join', answers: [] })).toBe(1);
		expect(outputRows({ kind: 'for_each', answers: [] })).toBe(1);
		expect(outputRows({ kind: 'sub_workflow', answers: [{ id: 'a', label: 'a', condition: '' }] })).toBe(3);
		expect(outputRows({ answers: [] })).toBe(2);
		expect(outputRow({ kind: 'join', answers: [] }, null)).toBe(0);
		expect(outputRow({ answers: [{ id: 'a', label: 'a', condition: '' }] }, null)).toBe(2);
		expect(cardHeight({ kind: 'join', answers: [] }, 0)).toBe(52 + 84 + 44);
	});
});
