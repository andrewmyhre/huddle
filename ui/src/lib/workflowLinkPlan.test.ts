import { describe, expect, it } from 'vitest';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { END, linksOfOutput, planTargets, targetValues } from './workflowLinkPlan';

const link = (id: string, to: string | null, answer: string | null = 'a'): WorkflowStepLink => ({ id, workflow_id: 'w', from_step_id: 's', answer_id: answer, to_step_id: to }) as WorkflowStepLink;

describe('planTargets (IMM-3169)', () => {
	it('an empty output picking one step is one replace, the others are adds', () => {
		expect(planTargets([], ['x'])).toEqual([{ op: 'set', to: 'x' }]);
		expect(planTargets([], ['x', 'y'])).toEqual([{ op: 'set', to: 'x' }, { op: 'add', to: 'y' }]);
	});
	it('keeps the links that stay and removes only the dropped one by its own id', () => {
		expect(planTargets([link('l1', 'x'), link('l2', 'y')], ['x'])).toEqual([{ op: 'remove', id: 'l2' }]);
	});
	it('does adds before removes on a partial keep, so a failed add leaves the old branches', () => {
		expect(planTargets([link('l1', 'x'), link('l2', 'y')], ['x', 'z'])).toEqual([{ op: 'add', to: 'z' }, { op: 'remove', id: 'l2' }]);
	});
	it('does removes first when adding first would pass the 10-link cap', () => {
		const ten = Array.from({ length: 10 }, (_, i) => link(`l${i}`, `t${i}`));
		expect(planTargets(ten, ['t0', 'new'])[0]).toEqual({ op: 'remove', id: 'l1' });
		expect(planTargets(ten, ['t0', 'new']).at(-1)).toEqual({ op: 'add', to: 'new' });
	});
	it('adds a branch next to the ones it keeps', () => {
		expect(planTargets([link('l1', 'x')], ['x', 'y'])).toEqual([{ op: 'add', to: 'y' }]);
	});
	it('replaces when nothing of the old links stays, in one write', () => {
		expect(planTargets([link('l1', 'x')], ['y', 'z'])).toEqual([{ op: 'set', to: 'y' }, { op: 'add', to: 'z' }]);
	});
	it('picking nothing removes every link; picking End replaces them with End', () => {
		expect(planTargets([link('l1', 'x'), link('l2', 'y')], [])).toEqual([{ op: 'remove', id: 'l1' }, { op: 'remove', id: 'l2' }]);
		expect(planTargets([link('l1', 'x'), link('l2', 'y')], [END])).toEqual([{ op: 'set', to: null }]);
		expect(planTargets([link('l1', null)], [END])).toEqual([]);
	});
	it('reads the links of one output and their picker values', () => {
		const all = [link('l1', 'x'), link('l2', null), link('l3', 'z', 'b'), link('l4', 'q', null)];
		expect(linksOfOutput(all, 's', 'a').map((l) => l.id)).toEqual(['l1', 'l2']);
		expect(linksOfOutput(all, 's', null).map((l) => l.id)).toEqual(['l4']);
		expect(targetValues(linksOfOutput(all, 's', 'a'))).toEqual(['x', END]);
	});
});
