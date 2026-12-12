import { describe, expect, it } from 'vitest';
import { callSummary, callsWorkflow, kindOf, stepSlug, takesAnswers } from './workflowKinds';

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
	it('summarises a call step', () => {
		expect(callSummary({ kind: 'sub_workflow', call_workflow_id: null as never, concurrency: 1, list_path: '' }, undefined)).toBe('Runs no workflow chosen.');
		expect(callSummary({ kind: 'for_each', call_workflow_id: 'w', concurrency: 2, list_path: 'steps.a.output' }, 'Child')).toBe('Runs Child for each item of steps.a.output, 2 at a time.');
	});
});
