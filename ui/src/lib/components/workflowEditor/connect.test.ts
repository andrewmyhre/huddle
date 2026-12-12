import { describe, expect, it } from 'vitest';
import { connectKey, connectThen, goesTo, IN_GROUP_HINT, IN_REPEAT_HINT, nextKeys, OTHER_SCOPE_HINT, PARALLEL_HINT } from './connect';
import type { Flow, Outcome, StepNode, Then } from './flow';

const out = (id: string, label: string | null, then?: Then): Outcome => ({ id, label, fields: [], ...(then ? { then } : {}) });
const node = (id: string, outcomes: Outcome[] = []): StepNode => ({ id, title: id[0].toUpperCase() + id.slice(1), prompt: '', outcomes });

/**
 * IMM-3251: Plan; Review (Approve, Again); a sequential group of Build and Test; a parallel group of Docs and Lint; a
 * for-each over Plan's list with X in its body; Ship.
 */
const flow = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [node('plan')] },
		{ id: 'row-2', steps: [node('review', [out('o-ok', 'Approve'), out('o-again', 'Again')])] },
		{ id: 'row-3', mode: 'sequential', steps: [node('build'), node('test')] },
		{ id: 'row-4', mode: 'parallel', steps: [node('docs'), node('lint')] },
		{ id: 'row-5', steps: [], forEach: { stepId: 'plan', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-6', steps: [node('x')] }] } },
		{ id: 'row-7', repeat: { untilOutcomeId: null }, steps: [node('fix'), node('check')] },
		{ id: 'row-8', steps: [node('ship')] }
	]
});

describe('connecting an output by pointing (IMM-3251)', () => {
	it('sets a later step as a jump, an earlier one (its own included) as a loop back, and End as End', () => {
		const f = flow();
		expect(connectThen(f, 'review', { step: 'ship' })).toEqual({ then: { step: 'ship' } });
		expect(connectThen(f, 'review', { step: 'plan' })).toEqual({ then: { loop: 'plan' } });
		expect(connectThen(f, 'review', { step: 'review' })).toEqual({ then: { loop: 'review' } });
		expect(connectThen(f, 'review', { end: null })).toEqual({ then: 'end' });
		// A for-each is entered as itself; a sequential group and a Repeat by their first step, card or frame alike.
		expect(connectThen(f, 'review', { row: 'row-5' })).toEqual({ then: { step: 'row-5' } });
		expect(connectThen(f, 'review', { row: 'row-7' })).toEqual({ then: { step: 'fix' } });
		expect(connectThen(f, 'plan', { step: 'build' })).toEqual({ then: { step: 'build' } });
	});

	it('resets to Next on the step the output goes to anyway', () => {
		const f = flow();
		expect(connectThen(f, 'review', { step: 'build' })).toEqual({ then: 'next' });
		expect(connectThen(f, 'review', { row: 'row-3' })).toEqual({ then: 'next' });
		// In a sequential group, the next step of the group; after it, the next row: a parallel group's steps, any of them.
		expect(connectThen(f, 'build', { step: 'test' })).toEqual({ then: 'next' });
		expect(connectThen(f, 'test', { step: 'lint' })).toEqual({ then: 'next' });
		expect(connectThen(f, 'test', { row: 'row-4' })).toEqual({ then: 'next' });
		expect([...nextKeys(f, 'test')]).toEqual(['docs', 'lint']);
		// After the last row nothing is next: End is set as End.
		expect([...nextKeys(f, 'ship')]).toEqual([]);
		expect(connectThen(f, 'ship', { end: null })).toEqual({ then: 'end' });
	});

	it('refuses a step inside a group or a Repeat, a parallel group, and another scope, saying why', () => {
		const f = flow();
		expect(connectThen(f, 'plan', { step: 'test' })).toEqual({ problem: IN_GROUP_HINT });
		expect(connectThen(f, 'plan', { step: 'check' })).toEqual({ problem: IN_REPEAT_HINT });
		expect(connectThen(f, 'plan', { step: 'docs' })).toEqual({ problem: PARALLEL_HINT });
		expect(connectThen(f, 'plan', { row: 'row-4' })).toEqual({ problem: PARALLEL_HINT });
		expect(connectThen(f, 'plan', { step: 'x' })).toEqual({ problem: OTHER_SCOPE_HINT });
		expect(connectThen(f, 'plan', { end: 'row-5' })).toEqual({ problem: OTHER_SCOPE_HINT });
		expect(connectThen(f, 'x', { end: null })).toEqual({ problem: OTHER_SCOPE_HINT });
		expect(connectThen(f, 'x', { step: 'ship' })).toEqual({ problem: OTHER_SCOPE_HINT });
		// A body step's own End is its body's.
		expect(connectThen(f, 'x', { end: 'row-5' })).toEqual({ then: 'end' });
		// A step that may not route (in a parallel group) has no target at all.
		expect('problem' in connectThen(f, 'docs', { step: 'ship' })).toBe(true);
	});

	it('keys targets as FlowGraph marks them, and says a target in words', () => {
		expect([connectKey({ step: 'a' }), connectKey({ row: 'row-5' }), connectKey({ end: null }), connectKey({ end: 'row-5' })]).toEqual(['a', 'row-5', 'end:', 'end:row-5']);
		const f = flow();
		expect([goesTo(f, 'review', 'next'), goesTo(f, 'review', 'end'), goesTo(f, 'review', { step: 'ship' }), goesTo(f, 'review', { loop: 'plan' })]).toEqual(['goes to the next step', 'ends the run', 'goes to Ship', 'goes back to Plan']);
		// IMM-3276: a body's end finishes the item.
		expect(goesTo(f, 'x', 'end')).toBe('finishes the item');
	});
});
