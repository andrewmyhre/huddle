import { describe, it, expect } from 'vitest';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { addOutcome, updateRow, updateStep, type Flow } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, callKey, fromServer, markSaved, planSave, type Ids, type Op, type Saved } from './serverFlow';

// IMM-3227: a Workflow step's call and input mapping, and a call-form for-each's mapping, saved as PATCHes through
// planSave, refused before saving when the server would refuse them, and round-tripped on the fake server.

const W = '00000000-0000-4000-8000-00000000aaaa';
const W2 = '00000000-0000-4000-8000-00000000bbbb';

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null) => ({ id, from_step_id: from, to_step_id: to, answer_id: null }) as WorkflowStepLink;
const call = (id: string, position: number, extra: Partial<WorkflowStep> = {}) => step(id, position, { name: 'Call', kind: 'sub_workflow', prompt: '', call_workflow_id: W, input_map: { topic: '{{steps.a.answer}}' }, ...extra });

type State = { flow: Flow; ids: Ids; saved: Saved };
function open(server: ReturnType<typeof workflowStepsServer>): State {
	const saved = server.state() as Saved;
	const { flow, ids, editable, reasons } = fromServer(saved.steps, saved.links);
	expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
	return { flow, ids, saved };
}
const plan = (st: State): Op[] => {
	const p = planSave(st.flow, st.saved, st.ids);
	if ('problem' in p) throw new Error(p.problem);
	return p.ops;
};
async function save(server: ReturnType<typeof workflowStepsServer>, st: State): Promise<Op[]> {
	const ops = plan(st);
	await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups);
	st.flow = markSaved(st.flow, st.ids);
	expect(plan(st)).toEqual([]);
	const back = server.state() as Saved;
	const again = fromServer(back.steps, back.links);
	expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	return ops;
}

const twoSteps = () => ({ steps: [step('a', 0), call('w', 1)], links: [link('l1', 'a', 'w')] });

describe('planSave: a Workflow step’s call and mapping (IMM-3227)', () => {
	it('writes nothing when nothing changed', () => {
		const { steps, links } = twoSteps();
		const { flow, ids } = fromServer(steps, links);
		expect(planSave(flow, { steps, links }, ids)).toEqual({ ops: [] });
	});

	it('patches only input_map when a value changes, and round-trips it', async () => {
		const server = workflowStepsServer(twoSteps().steps, twoSteps().links, [], { workflows: [W, W2] });
		const st = open(server);
		st.flow = updateStep(st.flow, 'w', { inputMap: { topic: '{{steps.a.answer}}', extra: 'and {{item_index}}' } });
		expect(plan(st)).toEqual([{ op: 'patch', stepId: 'w', body: { input_map: { topic: '{{steps.a.answer}}', extra: 'and {{item_index}}' } }, fieldNames: [] }]);
		// item_index outside a body is well formed (the graph warns item_outside_body, not a 422).
		await save(server, st);
		expect(server.state().steps.find((s) => s.id === 'w')!.input_map).toEqual({ topic: '{{steps.a.answer}}', extra: 'and {{item_index}}' });
	});

	it('patches the call and the whole new map together when the callee changes', async () => {
		const server = workflowStepsServer(twoSteps().steps, twoSteps().links, [], { workflows: [W, W2] });
		const st = open(server);
		st.flow = updateStep(st.flow, 'w', { callWorkflowId: W2, inputMap: {} });
		expect(plan(st)).toEqual([{ op: 'patch', stepId: 'w', body: { call_workflow_id: W2, input_map: {} }, fieldNames: [] }]);
		await save(server, st);
		expect(server.state().steps.find((s) => s.id === 'w')).toMatchObject({ call_workflow_id: W2, input_map: {} });
	});

	it('clears the call with null', () => {
		const { steps, links } = twoSteps();
		const { flow, ids } = fromServer(steps, links);
		const p = planSave(updateStep(flow, 'w', { callWorkflowId: null, inputMap: {} }), { steps, links }, ids);
		expect(p).toEqual({ ops: [{ op: 'patch', stepId: 'w', body: { call_workflow_id: null, input_map: {} }, fieldNames: [] }] });
	});

	it('saves its answers as a prompt step’s outcomes, in the same PATCH as the map', async () => {
		const server = workflowStepsServer(twoSteps().steps, twoSteps().links, [], { workflows: [W] });
		const st = open(server);
		const outcomes = addOutcome([], { id: 'o1', label: 'Passed', fields: [] });
		st.flow = updateStep(st.flow, 'w', { outcomes, inputMap: { topic: 'x' } });
		expect(plan(st)).toEqual([{ op: 'patch', stepId: 'w', body: { input_map: { topic: 'x' }, answers: [{ label: 'Passed' }] }, fieldNames: [], answerKeys: ['o1'] }]);
		await save(server, st);
		expect(server.state().steps.find((s) => s.id === 'w')!.answers!.map((a) => a.label)).toEqual(['Passed']);
	});

	it('pauses on a map the server would refuse, naming the input', () => {
		const { steps, links } = twoSteps();
		const { flow, ids } = fromServer(steps, links);
		const problem = (map: Record<string, string>) => {
			const p = planSave(updateStep(flow, 'w', { inputMap: map }), { steps, links }, ids);
			return 'problem' in p ? p.problem : null;
		};
		expect(problem({ topic: 'Hi {{name' })).toBe('The input topic of “Call” has a {{ that is never closed. Close it with }} to save.');
		expect(problem({ topic: '{{Bad Name}}' })).toContain('The input topic of “Call” uses {{Bad Name}}');
		expect(problem({ topic: 'x'.repeat(2001) })).toBe('The input topic of “Call” is over 2000 characters. Shorten it to save.');
		expect(problem({ topic: 'x'.repeat(2000) })).toBeNull();
		const many = Object.fromEntries(Array.from({ length: 21 }, (_, i) => [`in_${i}`, 'x']));
		expect(problem(many)).toBe('“Call” maps more than 20 inputs. Remove one to save.');
	});

	it('the fake server refuses what the server refuses, in its words', async () => {
		const server = workflowStepsServer(twoSteps().steps, twoSteps().links, [], { workflows: [W] });
		const refused = async (map: Record<string, string>) => {
			try {
				await server.steps.patch('w', { input_map: map });
				return '';
			} catch (e) {
				return JSON.stringify(e);
			}
		};
		expect(await refused({ b: '{{', a: 'Bad {{' })).toContain('input_map: the value of \\"a\\": a {{ is never closed');
		expect(await refused({ Topic: 'x' })).toContain('input_map: \\"Topic\\" is not an input name (a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters)');
		expect(await refused({ topic: 'x'.repeat(2001) })).toContain('input_map: the value of \\"topic\\" must be at most 2000 characters');
		expect(await refused({ topic: 'a\u0000' })).toContain('must not contain a NUL character');
		expect(await refused(Object.fromEntries(Array.from({ length: 21 }, (_, i) => [`in_${i}`, 'x'])))).toContain('input_map takes at most 20 entries');
		expect(await refused({ topic: '{{item.title}} {{steps.a.answer}}' })).toBe('');
	});
});

describe('planSave: a call-form for-each’s mapping (IMM-3227)', () => {
	const items = { name: 'items', label: 'Items', type: 'text_list', description: '' };
	const callForm = () => ({
		steps: [step('a', 0, { output_fields: [items] as WorkflowStep['output_fields'] }), step('fe', 1, { name: 'For each', kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 1, call_workflow_id: W, input_map: { issue: '{{item}}' } })],
		links: [link('l1', 'a', 'fe')]
	});

	it('patches the for-each’s input_map when its one Workflow card is mapped, and round-trips it', async () => {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		// Loaded as a body of one Workflow step (callKey), as the card edits it.
		const row = st.flow.rows.find((r) => r.forEach)!;
		st.flow = updateStep(st.flow, callKey(row.id), { inputMap: { issue: '{{item}}', at: '{{item_index}}' } });
		expect(plan(st)).toEqual([{ op: 'patch', stepId: row.id, body: { input_map: { issue: '{{item}}', at: '{{item_index}}' } }, fieldNames: [] }]);
		await save(server, st);
		expect(server.state().steps.find((s) => s.id === 'fe')!.input_map).toEqual({ issue: '{{item}}', at: '{{item_index}}' });
	});

	it('pauses on a call form’s map the server would refuse', () => {
		const { steps, links } = callForm();
		const { flow, ids } = fromServer(steps, links);
		const row = flow.rows.find((r) => r.forEach)!;
		const p = planSave(updateRow(flow, row.id, { forEach: { ...row.forEach!, body: [], workflowId: W, inputMap: { issue: '{{item' } } }), { steps, links }, ids);
		expect(p).toEqual({ problem: 'The input issue of “For each” has a {{ that is never closed. Close it with }} to save.' });
	});
});
