import { describe, it, expect } from 'vitest';
import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { allRows, bodyOf, removeForEach, updateStep, type Flow, type ForEach, type Row } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, asCallForm, callFormView, callKey, forgetGone, fromServer, goneRecords, joinKey, planSave, type Op, type Saved } from './serverFlow';

// IMM-3225: loading for-each bodies (ADR 0006), the call form as a one-step body, Workflow steps, and the fake
// server's scope rules.

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null, answer: string | null = null) => ({ id, from_step_id: from, to_step_id: to, answer_id: answer }) as WorkflowStepLink;

const W = '00000000-0000-4000-8000-00000000aaaa';
const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
const source = (id = 'a', position = 0, extra: Partial<WorkflowStep> = {}) => step(id, position, { output_fields: [items], ...extra });
const forEach = (id: string, position: number, extra: Partial<WorkflowStep> = {}) =>
	step(id, position, { name: `For each ${id}`, kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 1, call_workflow_id: null, input_map: {}, ...extra });
const inBody = (parent: string) => ({ parent_step_id: parent });

/** A, a for-each over A's list whose body is B then C, then Z. */
const oneBody = () => ({
	steps: [source(), forEach('fe', 1), step('b', 2, inBody('fe')), step('c', 3, inBody('fe')), step('z', 4)],
	links: [link('l1', 'a', 'fe'), link('l2', 'fe', 'z'), link('l3', 'b', 'c')]
});

/** Rows as titles: a step its title, a group or Repeat its titles, a for-each its name and body. */
type Shape = string | string[] | { [name: string]: Shape[] };
function shape(rows: Row[]): Shape[] {
	return rows.map((r) => (r.forEach ? { [r.forEach.name]: shape(bodyOf(r.forEach)) } : r.steps.length === 1 && !r.repeat ? r.steps[0].title : r.steps.map((s) => s.title)));
}

/** A no-edit save writes nothing (IMM-3226: bodies and Workflow steps included). */
function writesNothing(flow: Flow, saved: Saved, ids: ReturnType<typeof fromServer>['ids']) {
	expect(planSave(flow, saved, ids)).toEqual({ ops: [] });
}

describe('fromServer: for-each bodies (IMM-3225)', () => {
	it('loads a top-level workflow as before, with no reasons', () => {
		const steps = [source(), step('b', 1)];
		const links = [link('l1', 'a', 'b')];
		const got = fromServer(steps, links);
		expect(got).toMatchObject({ editable: true, reasons: [] });
		expect(got.flow.rows.map((r) => r.id)).toEqual(['row-1', 'row-2']);
		expect(planSave(got.flow, { steps, links }, got.ids)).toEqual({ ops: [] });
	});

	it('builds a body from the steps whose parent_step_id is the for-each, numbering its rows after the top level', () => {
		const { steps, links } = oneBody();
		const { flow, ids, editable, reasons } = fromServer(steps, links);
		// IMM-3226: editable, now that a save writes bodies.
		expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
		expect(shape(flow.rows)).toEqual(['A', { 'For each fe': ['B', 'C'] }, 'Z']);
		expect(allRows(flow.rows).map((r) => r.id)).toEqual(['row-1', 'row-2', 'row-4', 'row-5', 'row-3']);
		expect(flow.rows[1].forEach).toMatchObject({ stepId: 'a', workflowId: null, inputMap: {} });
		// Ids: body steps too, so run mode and saving find them.
		expect([...ids.steps]).toEqual(expect.arrayContaining([['b', 'b'], ['c', 'c'], ['row-2', 'fe']]));
		writesNothing(flow, { steps, links }, ids);
	});

	it('starts a body at its lowest-positioned step, whatever the top level does', () => {
		// The body's links say C then B; its start is B, the lowest position. IMM-3237: so B ends the item, and C loops back to it.
		const { steps } = oneBody();
		const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'z'), link('l3', 'c', 'b')];
		const { flow, reasons } = fromServer(steps, links);
		expect(reasons).toEqual([]);
		const body = bodyOf(flow.rows[1].forEach!);
		expect(body.map((r) => [r.steps[0].id, r.steps[0].then])).toEqual([
			['b', 'end'],
			['c', { loop: 'b' }]
		]);
	});

	it('loads nested bodies, a nested for-each over its body’s list or an outer one', () => {
		const steps = [
			source(),
			forEach('outer', 1),
			source('b', 2, { name: 'B', ...inBody('outer') }),
			forEach('inner', 3, { list_path: 'steps.b.output.items', ...inBody('outer') }),
			step('c', 4, inBody('inner')),
			forEach('deep', 5, { list_path: 'steps.a.output.items', ...inBody('inner') }),
			step('d', 6, inBody('deep'))
		];
		const links = [link('l1', 'a', 'outer'), link('l2', 'b', 'inner'), link('l3', 'c', 'deep')];
		const { flow, ids, editable } = fromServer(steps, links);
		expect(editable).toBe(true); // IMM-3226: editable.
		expect(shape(flow.rows)).toEqual(['A', { 'For each outer': ['B', { 'For each inner': ['C', { 'For each deep': ['D'] }] }] }]);
		const inner = allRows(flow.rows).find((r) => r.forEach?.name === 'For each inner')!;
		expect(inner.forEach).toMatchObject({ stepId: 'b', fieldId: 'saved-b-items' });
		expect(allRows(flow.rows).find((r) => r.forEach?.name === 'For each deep')!.forEach).toMatchObject({ stepId: 'a' });
		expect(ids.steps.get(inner.id)).toBe('inner');
		writesNothing(flow, { steps, links }, ids);
	});

	it('loads a body with an approval gate, a parallel group with its join, and a Repeat', () => {
		const steps = [
			source(),
			forEach('fe', 1),
			step('g', 2, { kind: 'approval', prompt: 'Go?', answers: [{ id: 'ok', label: 'Approve', condition: '' }], ...inBody('fe') }),
			step('p1', 3, { group_id: 'grp', ...inBody('fe') }),
			step('p2', 4, { group_id: 'grp', ...inBody('fe') }),
			step('j', 5, { kind: 'join', prompt: '', join_rule: 'first', ...inBody('fe') }),
			step('r', 6, { answers: [{ id: 'done', label: 'Done', condition: '' }, { id: 'again', label: 'Again', condition: '' }], ...inBody('fe') }),
			step('z', 7)
		];
		const links = [
			link('l1', 'a', 'fe'),
			link('l2', 'fe', 'z'),
			link('l3', 'g', 'p1'),
			link('l4', 'g', 'p2'),
			link('l5', 'p1', 'j'),
			link('l6', 'p2', 'j'),
			link('l7', 'j', 'r'),
			link('l8', 'r', 'r'),
			link('l9', 'r', null, 'done')
		];
		const { flow, ids, editable } = fromServer(steps, links);
		expect(editable).toBe(true); // IMM-3226: editable.
		const body = bodyOf(flow.rows[1].forEach!);
		expect(shape(body)).toEqual(['G', ['P1', 'P2'], ['R']]);
		expect(body[0].steps[0]).toMatchObject({ kind: 'approval', outcomes: [{ label: 'Approve' }] });
		expect(body[1]).toMatchObject({ mode: 'parallel', waitFor: 'first' });
		expect(ids.groups.get(body[1].id)).toBe('grp');
		expect(ids.steps.get(joinKey(body[1].id))).toBe('j');
		expect(body[2].repeat).toEqual({ untilOutcomeId: 'saved-answer-done' });
		writesNothing(flow, { steps, links }, ids);
	});

	it('loads a parallel group first in a body through its start join', () => {
		const steps = [
			source(),
			forEach('fe', 1),
			step('s', 2, { kind: 'join', prompt: '', ...inBody('fe') }),
			step('p1', 3, { group_id: 'grp', ...inBody('fe') }),
			step('p2', 4, { group_id: 'grp', ...inBody('fe') }),
			step('j', 5, { kind: 'join', prompt: '', ...inBody('fe') })
		];
		const links = [link('l1', 'a', 'fe'), link('l2', 's', 'p1'), link('l3', 's', 'p2'), link('l4', 'p1', 'j'), link('l5', 'p2', 'j')];
		const { flow, editable } = fromServer(steps, links);
		expect(editable).toBe(true); // IMM-3226: editable.
		expect(shape(bodyOf(flow.rows[1].forEach!))).toEqual([['P1', 'P2']]);
	});

	it('loads a for-each with neither body nor call with an empty body, saving as before', () => {
		const steps = [source(), forEach('fe', 1)];
		const links = [link('l1', 'a', 'fe')];
		const { flow, ids, editable } = fromServer(steps, links);
		expect(editable).toBe(true);
		expect(bodyOf(flow.rows[1].forEach!)).toEqual([]);
		expect(planSave(flow, { steps, links }, ids)).toEqual({ ops: [] });
	});
});

describe('the call form as a one-step body (IMM-3225, ADR 0006 3.6)', () => {
	// IMM-3243: no skill on the for-each: the server (and now the fake) refuses one on any kind but prompt.
	const steps = () => [source(), forEach('fe', 1, { call_workflow_id: W, input_map: { issue: '{{item}}' }, concurrency: 2 }), step('z', 2)];
	const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'z')];

	it('loads as a body holding one yielding Workflow step, and saves back unchanged', () => {
		const { flow, ids, editable } = fromServer(steps(), links);
		expect(editable).toBe(true);
		const fe = flow.rows[1];
		expect(fe.forEach).toMatchObject({ workflowId: null, inputMap: {}, concurrency: 2 });
		expect(bodyOf(fe.forEach!)).toEqual([
			{ id: 'row-4', steps: [{ id: callKey(fe.id), title: 'Workflow step', prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: W, inputMap: { issue: '{{item}}' }, yield: true }] }
		]);
		expect(planSave(flow, { steps: steps(), links }, ids)).toEqual({ ops: [] });
		expect(asCallForm(flow).rows[1].forEach).toMatchObject({ workflowId: W, inputMap: { issue: '{{item}}' } });
	});

	it('takes a Workflow step title no step has', () => {
		const taken = [source(), forEach('fe', 1, { call_workflow_id: W }), step('w', 2, { name: 'Workflow step' })];
		const { flow } = fromServer(taken, [link('l1', 'a', 'fe'), link('l2', 'fe', 'w')]);
		expect(bodyOf(flow.rows[1].forEach!)[0].steps[0].title).toBe('Workflow step 2');
	});

	it('draws as the call form, a pick writing back into the call step and saving as the for-each’s call (callFormView)', () => {
		const { flow, ids } = fromServer(steps(), links);
		const row = flow.rows[1] as Row & { forEach: ForEach };
		const view = callFormView(row);
		expect(view.forEach).toMatchObject({ workflowId: W, inputMap: { issue: '{{item}}' }, body: [] });
		const picked = view.pick({ ...view.forEach, workflowId: 'w2', inputMap: {} });
		expect(picked.workflowId).toBeNull();
		expect(bodyOf(picked)).toEqual([{ id: 'row-4', steps: [expect.objectContaining({ id: callKey(row.id), kind: 'workflow', callWorkflowId: 'w2', inputMap: {}, yield: true })] }]);
		const next: Flow = { rows: flow.rows.map((r) => (r === row ? { ...r, forEach: picked } : r)) };
		expect(planSave(next, { steps: steps(), links }, ids)).toEqual({ ops: [{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: 'w2', input_map: {} }, fieldNames: [] }] });
		// Change empties the body for the picker; a for-each with a real body, or none, is drawn as it is.
		expect(view.pick({ ...view.forEach, workflowId: null, inputMap: {} })).toMatchObject({ workflowId: null, inputMap: {}, body: [] });
		const real = fromServer(oneBody().steps, oneBody().links).flow.rows[1] as Row & { forEach: ForEach };
		expect(callFormView(real).forEach).toBe(real.forEach);
	});

	it('keeps the mapping through Change (IMM-3227): the call cleared alone, the map waiting for the next pick, and none saved once it has a body', async () => {
		const server = workflowStepsServer(steps(), links, [], { workflows: [W, 'w2'] });
		const saved = server.state() as Saved;
		const { flow, ids } = fromServer(saved.steps, saved.links);
		const row = flow.rows[1] as Row & { forEach: ForEach };
		const view = callFormView(row);
		const changed = view.pick({ ...view.forEach, workflowId: null });
		expect(changed).toMatchObject({ workflowId: null, inputMap: { issue: '{{item}}' }, body: [] });
		const next: Flow = { rows: flow.rows.map((r) => (r === row ? { ...r, forEach: changed } : r)) };
		const plan = planSave(next, saved, ids);
		expect(plan).toEqual({ ops: [{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: null }, fieldNames: [] }] });
		await applyPlan((plan as { ops: Op[] }).ops, saved, ids, server.steps, server.links);
		expect(server.state().steps[1]).toMatchObject({ call_workflow_id: null, input_map: { issue: '{{item}}' } });
		// Reloaded, it waits for a pick with the map, and saves back unchanged.
		const back = server.state() as Saved;
		const again = fromServer(back.steps, back.links);
		expect(again.flow.rows[1].forEach).toMatchObject({ workflowId: null, inputMap: { issue: '{{item}}' } });
		expect(bodyOf(again.flow.rows[1].forEach!)).toEqual([]);
		writesNothing(again.flow, back, again.ids);
		// A step added to the body instead makes it the body form, which saves no mapping.
		const bodied: Flow = { rows: again.flow.rows.map((r, i) => (i === 1 ? { ...r, forEach: { ...r.forEach!, body: [{ id: 'row-9', steps: [{ id: 'n', title: 'N', prompt: '', outcomes: [] }] }] } } : r)) };
		const toBody = planSave(bodied, back, again.ids);
		if ('problem' in toBody) throw new Error(toBody.problem);
		expect(toBody.ops).toContainEqual({ op: 'patch', stepId: 'row-2', body: { input_map: {} }, fieldNames: [] });
	});

	it('writes an edit of the call as the for-each’s own call, and saves round trip on the fake server', async () => {
		const server = workflowStepsServer(steps(), links, [], { workflows: [W, 'w2'] });
		const saved = server.state() as Saved;
		const { flow, ids } = fromServer(saved.steps, saved.links);
		const next = updateStep(flow, callKey(flow.rows[1].id), { inputMap: { issue: '{{item.id}}' } });
		const plan = planSave(next, saved, ids);
		expect(plan).toEqual({ ops: [{ op: 'patch', stepId: 'row-2', body: { input_map: { issue: '{{item.id}}' } }, fieldNames: [] }] });
		await applyPlan((plan as { ops: Op[] }).ops, saved, ids, server.steps, server.links);
		expect(server.state().steps[1]).toMatchObject({ call_workflow_id: W, input_map: { issue: '{{item.id}}' }, parent_step_id: null });
		const back = server.state() as Saved;
		const again = fromServer(back.steps, back.links);
		expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	});

	it('converts once the body holds more than the call (IMM-3226): the call step made at the top level, the call cleared, the new step made in the body, then the call step moved in', () => {
		const { flow, ids } = fromServer(steps(), links);
		const fe = flow.rows[1];
		const more: Flow = { rows: flow.rows.map((r) => (r === fe ? { ...r, forEach: { ...r.forEach!, body: [...bodyOf(r.forEach!), { id: 'row-9', steps: [{ id: 'n', title: 'N', prompt: '', outcomes: [] }] }] } } : r)) };
		const plan = planSave(more, { steps: steps(), links }, ids);
		if ('problem' in plan) throw new Error(plan.problem);
		expect(plan.ops.slice(0, 4)).toEqual([
			{ op: 'create', stepId: callKey('row-2'), body: { name: 'Workflow step', kind: 'sub_workflow', call_workflow_id: W, input_map: { issue: '{{item}}' } }, fieldNames: [] },
			{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: null, input_map: {} }, fieldNames: [] },
			{ op: 'create', stepId: 'n', body: { name: 'N', kind: 'prompt', prompt: '' }, fieldNames: [], parent: 'row-2' },
			{ op: 'parent', stepId: callKey('row-2'), parent: 'row-2', yield: true }
		]);
	});

	it('loads a call form nested in a body as a one-step body there', () => {
		const nested = [source(), forEach('outer', 1), source('b', 2, inBody('outer')), forEach('inner', 3, { list_path: 'steps.b.output.items', call_workflow_id: W, ...inBody('outer') })];
		const nl = [link('l1', 'a', 'outer'), link('l2', 'b', 'inner')];
		const { flow, ids, editable } = fromServer(nested, nl);
		expect(editable).toBe(true); // IMM-3226: editable.
		const inner = allRows(flow.rows).find((r) => r.forEach?.name === 'For each inner')!;
		expect(bodyOf(inner.forEach!)[0].steps[0]).toMatchObject({ id: callKey(inner.id), kind: 'workflow', callWorkflowId: W, yield: true });
		writesNothing(flow, { steps: nested, links: nl }, ids);
	});
});

describe('sub_workflow steps as Workflow steps (IMM-3225)', () => {
	const workflowStep = (id: string, position: number, extra: Partial<WorkflowStep> = {}) =>
		step(id, position, { name: `Call ${id}`, kind: 'sub_workflow', prompt: '', call_workflow_id: W, input_map: { x: '{{steps.a.output.y}}' }, answers: [{ id: `${id}-yes`, label: 'Yes', condition: 'When it worked' }], skill: 'keep-me', ...extra });

	it('loads one at the top level with its call, mapping and answers, keeping what it does not show', () => {
		const steps = [step('a', 0), workflowStep('w', 1)];
		const links = [link('l1', 'a', 'w')];
		const { flow, ids, editable } = fromServer(steps, links);
		expect(editable).toBe(true); // IMM-3226: editable.
		expect(flow.rows[1].steps[0]).toEqual({ id: 'w', title: 'Call w', prompt: '', kind: 'workflow', callWorkflowId: W, inputMap: { x: '{{steps.a.output.y}}' }, outcomes: [{ id: 'saved-answer-w-yes', label: 'Yes', fields: [], saved: true, condition: 'When it worked' }] }); // IMM-3244: kept, unshown.
		expect(ids.steps.get('w')).toBe('w');
		expect(ids.answers.get('saved-answer-w-yes')).toBe('w-yes');
		expect(fromServer(steps, links).reasons).toEqual([]);
		writesNothing(flow, { steps, links }, ids);
		// Deleted, its record keeps the settings the editor does not show (IMM-3201), for a save to bring back.
		const gone = { rows: [flow.rows[0]] };
		expect(goneRecords(gone, { steps, links }, ids).get('w')).toMatchObject({ skill: 'keep-me', answers: [{ condition: 'When it worked' }] });
	});

	it('loads one in a group, in a Repeat and in a body', () => {
		const steps = [
			source(),
			step('g1', 1, { group_id: 'grp' }),
			workflowStep('g2', 2, { group_id: 'grp' }),
			workflowStep('r', 3, { answers: [{ id: 'done', label: 'Done', condition: '' }, { id: 'again', label: 'Again', condition: '' }] }),
			forEach('fe', 4),
			workflowStep('b', 5, inBody('fe'))
		];
		const links = [link('l1', 'a', 'g1'), link('l2', 'g1', 'g2'), link('l3', 'g2', 'r'), link('l4', 'r', 'r'), link('l5', 'r', 'fe', 'done')];
		const { flow, ids, editable } = fromServer(steps, links);
		expect(editable).toBe(true); // IMM-3226: editable.
		expect(shape(flow.rows)).toEqual(['A', ['G1', 'Call g2'], ['Call r'], { 'For each fe': ['Call b'] }]);
		expect(flow.rows[1]).toMatchObject({ mode: 'sequential' });
		expect(flow.rows[1].steps[1]).toMatchObject({ kind: 'workflow' });
		expect(flow.rows[2]).toMatchObject({ repeat: { untilOutcomeId: 'saved-answer-done' }, steps: [{ kind: 'workflow' }] });
		expect(bodyOf(flow.rows[3].forEach!)[0].steps[0]).toMatchObject({ id: 'b', kind: 'workflow', callWorkflowId: W });
		expect(ids.steps.get('b')).toBe('b');
		writesNothing(flow, { steps, links }, ids);
	});

	it('loads one with output fields read-only', () => {
		expect(fromServer([workflowStep('w', 0, { output_fields: [items] })], []).editable).toBe(false);
	});
});

describe('bodies the editor can’t show (IMM-3225)', () => {
	const fe = 'For each fe';
	it.each([
		['a body step with an output the editor can’t show', (s: WorkflowStep[]) => s.map((x) => (x.id === 'b' ? { ...x, output_fields: [{ name: 'ok', label: 'OK', type: 'mystery' as never, description: '' }] } : x)), [], [`In the body of “${fe}”: “B” has an output of a type the new editor can't show yet.`]],
		['a link out of the body', (s: WorkflowStep[]) => s, [link('x', 'c', 'z')], [`In the body of “${fe}”: “C” links to a step in another part of the workflow (into or out of a for-each body), which the new editor can't show yet.`]],
		['a split in the body', (s: WorkflowStep[]) => [...s, step('d', 5, inBody('fe'))], [link('x', 'b', 'd')], [`In the body of “${fe}”: “C”, “D” start at once without being exactly one parallel group, which the new editor can't show yet.`]],
		['a body and a call together', (s: WorkflowStep[]) => s.map((x) => (x.id === 'fe' ? { ...x, call_workflow_id: W } : x)), [], [`“${fe}” has both a body and a workflow it calls: a for-each has one or the other.`]],
		['a step under a prompt step', (s: WorkflowStep[]) => [...s, step('d', 5, inBody('z'))], [], ["Some steps are in a for-each body the new editor can't find."]],
		['a step under a missing parent', (s: WorkflowStep[]) => [...s, step('d', 5, inBody('nope'))], [], ["Some steps are in a for-each body the new editor can't find."]],
		['a top level it can’t show', (s: WorkflowStep[]) => s, [link('x', 'a', 'z')], ["“For each fe”, “Z” start at once without being exactly one parallel group, which the new editor can't show yet."]],
		['a link from a step it does not have', (s: WorkflowStep[]) => s, [link('x', 'ghost', 'a')], ["A link starts at a step this workflow doesn't have, which the new editor can't show."]]
	])('is read-only for %s, naming the reason and dropping no step', (_, edit, extra, want) => {
		const { steps, links } = oneBody();
		const changed = edit(steps);
		const { flow, editable, reasons } = fromServer(changed, [...links, ...extra]);
		expect(editable).toBe(false);
		expect(reasons).toEqual(want);
		// Every step shown, in position order, one to a row.
		expect(flow.rows.map((r) => r.steps[0].id)).toEqual([...changed].sort((a, b) => a.position - b.position).map((s) => s.id));
	});

	it('names each failing scope, a nested one too', () => {
		const steps = [
			source(),
			forEach('outer', 1),
			source('b', 2, inBody('outer')),
			forEach('inner', 3, { list_path: 'steps.b.output.items', ...inBody('outer') }),
			step('c', 4, { kind: 'join', prompt: '', ...inBody('inner') })
		];
		const { reasons } = fromServer(steps, [link('l1', 'a', 'outer'), link('l2', 'b', 'inner')]);
		expect(reasons).toEqual(["In the body of “For each inner”: “C” starts as a join that splits to fewer than two steps, which the new editor can't show yet."]);
	});

	it('is read-only for a nested for-each over an item’s list, which the editor can’t draw yet', () => {
		const steps = [source(), forEach('outer', 1), forEach('inner', 2, { list_path: 'item.issues', ...inBody('outer') })];
		expect(fromServer(steps, [link('l1', 'a', 'outer')]).reasons).toEqual(["In the body of “For each outer”: “For each inner” runs over a list the new editor can't find in an earlier step."]);
	});
});

describe('saving around loaded bodies', () => {
	it('removes a for-each with its body, the server cascading the body', async () => {
		const { steps, links } = oneBody();
		const server = workflowStepsServer(steps, links);
		const saved = server.state() as Saved;
		const { flow, ids } = fromServer(saved.steps, saved.links);
		const next = removeForEach(flow, 'row-2');
		forgetGone(next, ids);
		const plan = planSave(next, saved, ids);
		if ('problem' in plan) throw new Error(plan.problem);
		await applyPlan(plan.ops, saved, ids, server.steps, server.links);
		expect(server.state().steps.map((s) => s.id)).toEqual(['a', 'z']);
		expect(server.state().links.map((l) => [l.from_step_id, l.to_step_id])).toEqual([['a', 'z']]);
	});

	it('moves a body step to the top level with a parent_step_id PATCH, its body link cut first (IMM-3226)', () => {
		const { steps, links } = oneBody();
		const { flow, ids } = fromServer(steps, links);
		const b = bodyOf(flow.rows[1].forEach!)[0];
		const out: Flow = { rows: [...flow.rows.map((r) => (r.forEach ? { ...r, forEach: { ...r.forEach, body: bodyOf(r.forEach).filter((x) => x !== b) } } : r)), b] };
		const plan = planSave(out, { steps, links }, ids);
		if ('problem' in plan) throw new Error(plan.problem);
		expect(plan.ops).toEqual([
			{ op: 'unlink', linkId: 'l3' },
			{ op: 'parent', stepId: 'b', parent: null },
			{ op: 'move', stepId: 'c', position: 2 },
			{ op: 'move', stepId: 'z', position: 3 },
			{ op: 'link', stepId: 'z', to: 'b' }
		]);
	});
});

describe('the fake server’s scope rules (IMM-3225, as server/workflow_steps.go and workflow_links.go)', () => {
	const fresh = () => {
		const { steps, links } = oneBody();
		return workflowStepsServer([...steps, forEach('calls', 5, { call_workflow_id: W })], links, [{ id: 'grp', label: 'G', color: 'gray' } as never]);
	};
	const refused = async (p: Promise<unknown>, detail: string) => {
		const e = await p.then(
			() => null,
			(x: unknown) => x
		);
		expect(e).toBeInstanceOf(ApiError);
		expect((e as ApiError).status).toBe(422);
		expect(JSON.stringify((e as ApiError).problem)).toContain(detail);
	};

	it('creates a step in a body, last in the order, and lists its parent', async () => {
		const server = fresh();
		const made = await server.steps.create({ name: 'New', parent_step_id: 'fe' });
		expect(made).toMatchObject({ parent_step_id: 'fe', position: 6 });
		expect((await server.steps.list()).find((s) => s.id === made.id)!.parent_step_id).toBe('fe');
		expect((await server.steps.create({ name: 'Top', parent_step_id: '' } as never)).parent_step_id).toBeNull();
	});

	it('refuses a parent that is missing, not a for_each, or calls a workflow', async () => {
		const server = fresh();
		await refused(server.steps.create({ name: 'N', parent_step_id: 'nope' }), 'parent_step_id is not a step of this workflow');
		await refused(server.steps.create({ name: 'N', parent_step_id: 'z' }), 'parent_step_id must be a for_each step: only a for_each has a body');
		await refused(server.steps.create({ name: 'N', parent_step_id: 'calls' }), 'parent_step_id is a for_each that calls a workflow: a for_each has either a called workflow or a body, not both');
		expect(server.state().steps).toHaveLength(6);
	});

	it('IMM-3240: refuses a create or a move past 4 bodies deep, counting the moved step’s own body', async () => {
		const server = fresh();
		let parent = 'fe';
		const chain: string[] = [];
		for (const name of ['F2', 'F3', 'F4']) {
			parent = (await server.steps.create({ name, kind: 'for_each', parent_step_id: parent })).id;
			chain.push(parent);
		}
		const deep = 'for-each bodies nest at most 4 deep';
		await server.steps.create({ name: 'Leaf', parent_step_id: parent });
		const f5 = await server.steps.create({ name: 'F5', kind: 'for_each', parent_step_id: parent });
		await refused(server.steps.create({ name: 'Too deep', parent_step_id: f5.id }), deep);
		const mover = await server.steps.create({ name: 'Mover', kind: 'for_each' });
		await server.steps.create({ name: 'Mover body', parent_step_id: mover.id });
		await refused(server.steps.patch(mover.id, { parent_step_id: chain[2] }), deep);
		expect((await server.steps.patch(mover.id, { parent_step_id: chain[1] })).parent_step_id).toBe(chain[1]);
	});

	it('refuses a move into itself or its own body, and a call on a for-each with a body', async () => {
		const server = fresh();
		const inner = await server.steps.create({ name: 'Inner', kind: 'for_each', parent_step_id: 'fe' });
		await refused(server.steps.patch('fe', { parent_step_id: 'fe' }), 'a step cannot be moved into itself or into a step of its own body');
		await refused(server.steps.patch('fe', { parent_step_id: inner.id }), 'a step cannot be moved into itself or into a step of its own body');
		await refused(server.steps.patch('fe', { call_workflow_id: W }), 'this for_each has body steps, so it cannot call a workflow');
		expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ parent_step_id: null, call_workflow_id: null });
	});

	it('keeps a group’s members in one scope', async () => {
		const server = fresh();
		await server.steps.patch('a', { group_id: 'grp' });
		await server.steps.patch('z', { group_id: 'grp' });
		await refused(server.steps.patch('b', { group_id: 'grp' }), "a group's members must be in one scope (the top level or one for_each body)");
		await refused(server.steps.patch('a', { parent_step_id: 'fe' }), "a group's members must be in one scope");
		// Moved with group_id null in the same patch, it goes.
		expect((await server.steps.patch('z', { parent_step_id: 'fe', group_id: null })).parent_step_id).toBe('fe');
	});

	it('refuses a link across scopes, and drops a moved step’s crossing links but not its End', async () => {
		const server = fresh();
		await refused(server.links.set('c', null, 'z'), 'from_step_id and to_step_id are in different scopes: a link stays within the top level or within one for_each body');
		await server.links.set('c', null, null);
		await server.steps.patch('b', { parent_step_id: null });
		expect(server.state().links.map((l) => [l.from_step_id, l.to_step_id])).toEqual([
			['a', 'fe'],
			['fe', 'z'],
			['c', null]
		]);
		// Back in the body with C, a link between them is fine again.
		await server.steps.patch('b', { parent_step_id: 'fe' });
		await server.links.set('b', null, 'c');
	});

	it('removes a for-each’s body with it, at any depth, and their links', async () => {
		const server = fresh();
		const inner = await server.steps.create({ name: 'Inner', kind: 'for_each', parent_step_id: 'fe' });
		const deep = await server.steps.create({ name: 'Deep', parent_step_id: inner.id });
		await server.links.set('c', null, inner.id);
		await server.steps.remove('fe');
		expect(server.state().steps.map((s) => s.id)).toEqual(['a', 'z', 'calls']);
		expect(server.state().steps.some((s) => s.id === deep.id)).toBe(false);
		expect(server.state().links).toEqual([]);
		expect(server.state().steps.map((s) => s.position)).toEqual([0, 1, 2]);
	});

});
