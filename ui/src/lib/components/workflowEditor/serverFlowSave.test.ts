import { describe, it, expect } from 'vitest';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import type { WorkflowGroup } from '$lib/api/workflowGroups';
import {
	addApproval,
	addForEach,
	addRepeat,
	addStep,
	addWorkflowStep,
	bodyOf,
	deleteStep,
	giveRepeatOutcomes,
	moveRow,
	moveStep,
	removeForEach,
	rowsIn,
	setRowYield,
	setYield,
	steps as stepsOf,
	unyieldCall,
	updateRow,
	updateStep,
	type Flow,
	type Row,
	type Scope
} from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, asCallForm, BODY_CHANGED, callKey, forgetGone, fromServer, goneRecords, joinKey, markSaved, planSave, startKey, type Ids, type Op, type Saved } from './serverFlow';

// IMM-3226: saving for-each bodies (ADR 0006 3.1, 3.2, 3.6): ops per scope, moves across scopes, the call-form
// conversion both ways, cascade delete and restore, and round trips on the fake server.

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

/** The editor's state for a fake server's workflow, as the page keeps it. */
type State = { flow: Flow; ids: Ids; saved: Saved };
function open(server: ReturnType<typeof workflowStepsServer>): State {
	const saved = server.state() as Saved;
	const { flow, ids, editable, reasons } = fromServer(saved.steps, saved.links);
	expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
	return { flow, ids, saved };
}

/** An edit as the page makes it: the records of what it deletes kept, then forgetGone. */
function edit(st: State, next: Flow, restore = new Map<string, WorkflowStep>()): Map<string, WorkflowStep> {
	for (const [k, r] of goneRecords(next, st.saved, st.ids)) restore.set(k, r);
	st.flow = next;
	forgetGone(next, st.ids);
	return restore;
}

const plan = (st: State, restore?: Map<string, WorkflowStep>): Op[] => {
	const p = planSave(st.flow, st.saved, st.ids, restore);
	if ('problem' in p) throw new Error(p.problem);
	return p.ops;
};

/** Saves on the fake server, then checks a second save writes nothing and a reload shows the same flow, saving nothing. */
async function saveAndReload(server: ReturnType<typeof workflowStepsServer>, st: State, restore?: Map<string, WorkflowStep>): Promise<Op[]> {
	const ops = plan(st, restore);
	await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups);
	st.flow = markSaved(st.flow, st.ids);
	expect(plan(st)).toEqual([]);
	const back = server.state() as Saved;
	const again = fromServer(back.steps, back.links);
	expect({ editable: again.editable, reasons: again.reasons }).toEqual({ editable: true, reasons: [] });
	expect(shape(asCallForm(again.flow).rows)).toEqual(shape(asCallForm(st.flow).rows));
	expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	return ops;
}

const lastRow = (flow: Flow, scope: Scope) => rowsIn(flow.rows, scope)!.at(-1)!;
const lastStep = (flow: Flow, scope: Scope) => lastRow(flow, scope).steps.at(-1)!.id;
/** Each server step as [name, parent name or null], in position order. */
const tree = (server: ReturnType<typeof workflowStepsServer>) => {
	const steps = server.state().steps;
	return steps.map((s) => [s.name, steps.find((p) => p.id === s.parent_step_id)?.name ?? null]);
};
/** Each link as [from name, to name or End], answer links marked. */
const linkNames = (server: ReturnType<typeof workflowStepsServer>) => {
	const { steps, links } = server.state();
	const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
	return links.map((l) => `${name(l.from_step_id)} > ${name(l.to_step_id)}${l.answer_id ? ' (answer)' : ''}`).sort();
};

describe('planSave: a body of every kind (IMM-3226)', () => {
	it('creates a body with a parallel group first, a gate, a nested for-each, a Repeat and a Workflow step, depth first, and reloads it', async () => {
		const server = workflowStepsServer([source()], [], [], { workflows: [W] });
		const st = open(server);
		let f = addForEach(st.flow, 'a', 'saved-a-items');
		const fe = lastRow(f, null).id;
		// The body: B and C side by side (a parallel group, first: it gets a start), a gate, S with a list, a for-each over
		// S's list holding D, R repeating until Done, and a Workflow step that yields.
		f = addStep(f, fe);
		const b = lastStep(f, fe);
		f = addStep(f, fe);
		const c = lastStep(f, fe);
		f = moveStep(f, c, { kind: 'beside', stepId: b, side: 'after' });
		f = addApproval(f, fe);
		f = addStep(f, fe);
		const s = lastStep(f, fe);
		f = updateStep(f, s, { title: 'S', outcomes: [{ id: 'o-s', label: null, fields: [{ id: 'f-things', label: 'Things', type: 'text', list: true }] }] });
		f = addForEach(f, s, 'f-things');
		const inner = lastRow(f, fe).id;
		f = addStep(f, inner);
		f = updateStep(f, lastStep(f, inner), { title: 'D', prompt: 'Do {{item}}' });
		f = addStep(f, fe);
		const r = lastStep(f, fe);
		f = giveRepeatOutcomes(addRepeat(updateStep(f, r, { title: 'R' }), r), lastRow(f, fe).id);
		f = addWorkflowStep(f, fe);
		const w = lastStep(f, fe);
		f = setYield(updateStep(f, w, { callWorkflowId: W, inputMap: { issue: '{{item}}' } }), w, true);
		edit(st, f);
		expect(shape(f.rows)).toEqual(['A', { 'For each Items': [['New step', 'New step 2'], 'Approval', 'S', { 'For each Things': ['D'] }, ['R'], 'Workflow step'] }]);

		const ops = await saveAndReload(server, st);
		// Every body step is created in its for-each (by row id), after it.
		const creates = ops.filter((o): o is Extract<Op, { op: 'create' }> => o.op === 'create');
		expect(creates.map((o) => [o.stepId, o.parent ?? null])).toEqual([
			[fe, null],
			[startKey(rowsIn(f.rows, fe)![0].id), fe],
			[b, fe],
			[c, fe],
			[joinKey(rowsIn(f.rows, fe)![0].id), fe],
			[rowsIn(f.rows, fe)![1].steps[0].id, fe],
			[s, fe],
			[inner, fe],
			[lastStep(f, inner), inner],
			[r, fe],
			[w, fe]
		]);
		// A Workflow step: sub_workflow with its call and mapping, no prompt, and yield (IMM-3222), made in its body.
		expect(creates.find((o) => o.stepId === w)!.body).toEqual({ name: 'Workflow step', kind: 'sub_workflow', call_workflow_id: W, input_map: { issue: '{{item}}' }, yield: true });
		expect(server.state().steps.filter((x) => x.yield).map((x) => x.name)).toEqual(['Workflow step']);
		// Positions depth first: each body right after its for-each.
		expect(tree(server)).toEqual([
			['A', null],
			['For each Items', null],
			['Start: Group 1', 'For each Items'],
			['New step', 'For each Items'],
			['New step 2', 'For each Items'],
			['Join: Group 1', 'For each Items'],
			['Approval', 'For each Items'],
			['S', 'For each Items'],
			['For each Things', 'For each Items'],
			['D', 'For each Things'],
			['R', 'For each Items'],
			['Workflow step', 'For each Items']
		]);
		expect(server.state().steps.find((x) => x.name === 'For each Things')).toMatchObject({ list_path: 'steps.s.output.things' });
		// Links stay in their scope; each body's last row is left unlinked, a Repeat's until goes on to the next row.
		expect(linkNames(server)).toEqual(
			[
				'A > For each Items',
				'Start: Group 1 > New step',
				'Start: Group 1 > New step 2',
				'New step > Join: Group 1',
				'New step 2 > Join: Group 1',
				'Join: Group 1 > Approval',
				'Approval > S',
				'S > For each Things',
				'For each Things > R',
				'R > R',
				'R > Workflow step (answer)'
			].sort()
		);
		// IMM-3222: yield reloads from the server.
		expect(rowsIn(st.flow.rows, fe)!.at(-1)!.steps[0].yield).toBe(true);
	});

	it('patches yield alone on a step that stays in its body, and reloads it (IMM-3222)', async () => {
		const { steps, links } = oneBody();
		const { flow, ids } = fromServer(steps, links);
		expect(planSave(setYield(flow, 'b', true), { steps, links }, ids)).toEqual({ ops: [{ op: 'patch', stepId: 'b', body: { yield: true }, fieldNames: [] }] });
		const server = workflowStepsServer(steps, links);
		const st = open(server);
		edit(st, setYield(st.flow, 'b', true));
		await saveAndReload(server, st);
		expect(server.state().steps.find((x) => x.id === 'b')).toMatchObject({ yield: true });
		expect(stepsOf(st.flow).find((x) => x.id === 'b')?.yield).toBe(true);
		edit(st, setYield(st.flow, 'b', false));
		expect(plan(st)).toEqual([{ op: 'patch', stepId: 'b', body: { yield: false }, fieldNames: [] }]);
		await saveAndReload(server, st);
		expect(server.state().steps.find((x) => x.id === 'b')).toMatchObject({ yield: false });
	});

	it('renames in a body, a swap included, through a temporary name', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		edit(st, updateStep(updateStep(st.flow, 'b', { title: 'C' }), 'c', { title: 'B' }));
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([
			{ op: 'patch', stepId: 'b', body: { name: 'C (saving)' }, fieldNames: [] },
			{ op: 'patch', stepId: 'c', body: { name: 'B' }, fieldNames: [] },
			{ op: 'patch', stepId: 'b', body: { name: 'C' }, fieldNames: [] }
		]);
		expect(tree(server).slice(2, 4)).toEqual([
			['C', 'For each fe'],
			['B', 'For each fe']
		]);
	});

	it('refuses a for-each reading a list from another for-each’s body', () => {
		const steps = [source(), forEach('one', 1), source('s', 2, { name: 'S', ...inBody('one') }), forEach('inner', 3, { list_path: 'steps.s.output.items', ...inBody('one') }), forEach('two', 4)];
		const { flow, ids } = fromServer(steps, [link('l1', 'a', 'one'), link('l2', 'one', 'two'), link('l3', 's', 'inner')]);
		const inner = bodyOf(flow.rows[1].forEach!)[1].id;
		const moved = moveRow(flow, inner, { kind: 'row', before: null, scope: flow.rows[2].id });
		expect(planSave(moved, { steps, links: [] }, ids)).toEqual({ problem: '“For each inner” can’t read the list of “S”, which is in another for-each’s body. Move one of them to save.' });
	});
});

describe('planSave: moves across scopes (IMM-3226, ADR 0006 3.2)', () => {
	it('moves a top-level step into a body: its crossing link cut first, the parent PATCH, then the body’s links', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		edit(st, moveStep(st.flow, 'z', { kind: 'row', before: null, scope: 'row-2' }));
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([
			{ op: 'unlink', linkId: 'l2' },
			{ op: 'parent', stepId: 'z', parent: 'row-2' },
			{ op: 'link', stepId: 'c', to: 'z' }
		]);
		expect(linkNames(server)).toEqual(['A > For each fe', 'B > C', 'C > Z']);
	});

	it('moves a body step out between top-level steps', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		edit(st, moveStep(st.flow, 'c', { kind: 'row', before: 'row-1', scope: null }));
		await saveAndReload(server, st);
		expect(tree(server)).toEqual([
			['C', null],
			['A', null],
			['For each fe', null],
			['B', 'For each fe'],
			['Z', null]
		]);
		expect(linkNames(server)).toEqual(['A > For each fe', 'C > A', 'For each fe > Z']);
	});

	it('moves a step from one body to another', async () => {
		const steps = [source(), forEach('one', 1), step('b', 2, inBody('one')), step('c', 3, inBody('one')), forEach('two', 4), step('d', 5, inBody('two'))];
		const links = [link('l1', 'a', 'one'), link('l2', 'one', 'two'), link('l3', 'b', 'c')];
		const server = workflowStepsServer(steps, links);
		const st = open(server);
		edit(st, moveStep(st.flow, 'b', { kind: 'row', before: null, scope: st.flow.rows[2].id }));
		const ops = await saveAndReload(server, st);
		expect(ops.slice(0, 2)).toEqual([
			{ op: 'unlink', linkId: 'l3' },
			{ op: 'parent', stepId: 'b', parent: st.flow.rows[2].id }
		]);
		expect(tree(server)).toEqual([
			['A', null],
			['For each one', null],
			['C', 'For each one'],
			['For each two', null],
			['D', 'For each two'],
			['B', 'For each two']
		]);
	});

	it('moves a parallel group into a body: each member leaves its group in its move, then joins it again', async () => {
		const grp = { id: 'grp', label: 'Group 1', color: 'gray' } as unknown as WorkflowGroup;
		const steps = [source(), forEach('fe', 1), step('b', 2, inBody('fe')), step('p1', 3, { group_id: 'grp' }), step('p2', 4, { group_id: 'grp' }), step('j', 5, { kind: 'join', prompt: '', name: 'Join: Group 1' })];
		const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'p1'), link('l3', 'fe', 'p2'), link('l4', 'p1', 'j'), link('l5', 'p2', 'j')];
		const server = workflowStepsServer(steps, links, [grp]);
		const st = open(server);
		const group = st.flow.rows[2].id;
		edit(st, moveRow(st.flow, group, { kind: 'row', before: null, scope: 'row-2' }));
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([
			{ op: 'parent', stepId: 'p1', parent: 'row-2', ungroup: true },
			{ op: 'parent', stepId: 'p2', parent: 'row-2', ungroup: true },
			{ op: 'parent', stepId: joinKey(group), parent: 'row-2' }
		]);
		expect(ops.filter((o) => o.op === 'member')).toEqual([
			{ op: 'member', stepId: 'p1', rowId: group },
			{ op: 'member', stepId: 'p2', rowId: group }
		]);
		expect(server.state().steps.filter((s) => s.group_id === 'grp').map((s) => [s.id, s.parent_step_id])).toEqual([
			['p1', 'fe'],
			['p2', 'fe']
		]);
		expect(linkNames(server)).toEqual(['A > For each fe', 'B > P1', 'B > P2', 'P1 > Join: Group 1', 'P2 > Join: Group 1']);
	});

	it('swaps two nested for-eaches, the outer one first, so neither goes under its own body', async () => {
		const steps = [source(), forEach('outer', 1), forEach('inner', 2, inBody('outer')), step('d', 3, inBody('inner'))];
		const server = workflowStepsServer(steps, [link('l1', 'a', 'outer')]);
		const st = open(server);
		const outer = st.flow.rows[1].id;
		const inner = bodyOf(st.flow.rows[1].forEach!)[0].id;
		let f = moveRow(st.flow, inner, { kind: 'row', before: outer, scope: null });
		f = moveRow(f, outer, { kind: 'row', before: null, scope: inner });
		edit(st, f);
		expect(shape(f.rows)).toEqual(['A', { 'For each inner': ['D', { 'For each outer': [] }] }]);
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([
			{ op: 'parent', stepId: inner, parent: null },
			{ op: 'parent', stepId: outer, parent: inner }
		]);
		expect(tree(server)).toEqual([
			['A', null],
			['For each inner', null],
			['D', 'For each inner'],
			['For each outer', 'For each inner']
		]);
	});

	it('moves a Repeat into a body with its loop and until links', async () => {
		const answers = [
			{ id: 'done', label: 'Done', condition: '' },
			{ id: 'again', label: 'Again', condition: '' }
		];
		const steps = [source(), forEach('fe', 1), step('b', 2, inBody('fe')), step('r', 3, { answers })];
		const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'r'), link('l3', 'r', 'r'), link('l4', 'r', null, 'done')];
		const server = workflowStepsServer(steps, links);
		const st = open(server);
		edit(st, moveRow(st.flow, st.flow.rows[2].id, { kind: 'row', before: null, scope: 'row-2' }));
		const ops = await saveAndReload(server, st);
		// Its loop and its End stay: neither crosses scopes.
		expect(ops).toEqual([
			{ op: 'unlink', linkId: 'l2' },
			{ op: 'parent', stepId: 'r', parent: 'row-2' },
			{ op: 'link', stepId: 'b', to: 'r' }
		]);
		expect(linkNames(server)).toEqual(['A > For each fe', 'B > R', 'R > End (answer)', 'R > R']);
	});
});

describe('planSave: the call form (IMM-3226, ADR 0006 3.6)', () => {
	const callForm = () => ({
		steps: [source(), forEach('fe', 1, { call_workflow_id: W, input_map: { issue: '{{item}}' } }), step('z', 2)],
		links: [link('l1', 'a', 'fe'), link('l2', 'fe', 'z')]
	});

	it('converts on a second step: the call step made at the top level, the call cleared, the new step made in the body, the call step moved in, then the link', async () => {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		edit(st, addStep(st.flow, 'row-2'));
		const added = lastStep(st.flow, 'row-2');
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([
			// Some step holds the call after every write: the call step first, then the for-each lets go of it.
			{ op: 'create', stepId: callKey('row-2'), body: { name: 'Workflow step', kind: 'sub_workflow', call_workflow_id: W, input_map: { issue: '{{item}}' } }, fieldNames: [] },
			{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: null, input_map: {} }, fieldNames: [] },
			{ op: 'create', stepId: added, body: { name: 'New step', kind: 'prompt', prompt: '' }, fieldNames: [], parent: 'row-2' },
			// IMM-3222: the call step yields from its move in, so the for-each keeps collecting the callee's output.
			{ op: 'parent', stepId: callKey('row-2'), parent: 'row-2', yield: true },
			// A create appends: the body moves up to right after its for-each.
			{ op: 'move', stepId: callKey('row-2'), position: 2 },
			{ op: 'move', stepId: added, position: 3 },
			{ op: 'link', stepId: callKey('row-2'), to: added }
		]);
		expect(tree(server)).toEqual([
			['A', null],
			['For each fe', null],
			['Workflow step', 'For each fe'],
			['New step', 'For each fe'],
			['Z', null]
		]);
		expect(server.state().steps.find((s) => s.kind === 'sub_workflow')).toMatchObject({ yield: true });
	});

	it('keeps the call on the server whichever write of the conversion fails, and a retry finishes it', async () => {
		const count = (() => {
			const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
			const st = open(server);
			edit(st, addStep(st.flow, 'row-2'));
			return plan(st).length;
		})();
		for (let i = 0; i < count; i++) {
			const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
			const st = open(server);
			edit(st, addStep(st.flow, 'row-2'));
			const ops = plan(st);
			await applyPlan(ops.slice(0, i), st.saved, st.ids, server.steps, server.links, undefined, server.groups);
			server.failNext();
			await expect(applyPlan(ops.slice(i), st.saved, st.ids, server.steps, server.links, undefined, server.groups)).rejects.toThrow();
			// The for-each or a Workflow step holds the call: a closed tab loses nothing.
			const holders = server.state().steps.filter((s) => s.call_workflow_id === W && s.input_map?.issue === '{{item}}');
			expect(holders.length, `after ${i} writes`).toBeGreaterThan(0);
			await saveAndReload(server, st);
			expect(tree(server), `retry after ${i} writes`).toEqual([
				['A', null],
				['For each fe', null],
				['Workflow step', 'For each fe'],
				['New step', 'For each fe'],
				['Z', null]
			]);
			expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: null, input_map: {} });
			expect(server.state().steps.find((s) => s.kind === 'sub_workflow')).toMatchObject({ call_workflow_id: W, input_map: { issue: '{{item}}' } });
			expect(linkNames(server)).toEqual(['A > For each fe', 'For each fe > Z', 'Workflow step > New step']);
		}
	});

	it('saves back as the call form when the body is cut back to the call step, the body deleted in the same write (IMM-3239)', async () => {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		const before = st.flow;
		edit(st, addStep(st.flow, 'row-2'));
		await saveAndReload(server, st);
		const restore = edit(st, deleteStep(st.flow, lastStep(st.flow, 'row-2')));
		const body = server.state().steps.filter((s) => s.parent_step_id === 'fe').map((s) => s.id);
		expect(body.length).toBe(2);
		const ops = await saveAndReload(server, st, restore);
		expect(ops).toEqual([{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: W, input_map: { issue: '{{item}}' }, replace_body: true, expect_body: body }, fieldNames: [] }]);
		expect(server.state().steps.map((s) => s.id)).toEqual(['a', 'fe', 'z']);
		expect(server.state().steps[1]).toMatchObject({ call_workflow_id: W, input_map: { issue: '{{item}}' } });
		expect(shape(asCallForm(st.flow).rows)).toEqual(shape(asCallForm(before).rows));
	});

	it('undo of a saved conversion saves the call form too', async () => {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		const before = st.flow;
		edit(st, addStep(st.flow, 'row-2'));
		await saveAndReload(server, st);
		const restore = edit(st, before);
		await saveAndReload(server, st, restore);
		expect(server.state().steps.map((s) => s.id)).toEqual(['a', 'fe', 'z']);
		expect(linkNames(server)).toEqual(['A > For each fe', 'For each fe > Z']);
	});

	it('gives the call back only once a step moved out has left the body', async () => {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		edit(st, addStep(st.flow, 'row-2'));
		const added = lastStep(st.flow, 'row-2');
		await saveAndReload(server, st);
		edit(st, moveStep(st.flow, added, { kind: 'row', before: null, scope: null }));
		const ops = await saveAndReload(server, st);
		const at = (op: string) => ops.findIndex((o) => o.op === op);
		// IMM-3239: the step leaves the body before replace_body deletes the rest of it (the call step), which no remove sends.
		expect(at('remove')).toBe(-1);
		expect(at('parent')).toBeGreaterThan(-1);
		expect(at('parent')).toBeLessThan(ops.findIndex((o) => o.op === 'patch' && o.body.replace_body === true));
		expect(tree(server)).toEqual([
			['A', null],
			['For each fe', null],
			['Z', null],
			['New step', null]
		]);
		expect(server.state().steps[1]).toMatchObject({ call_workflow_id: W });
	});

	it('saves an empty body as a for-each with no call (call_workflow_id null, as PR #182 intends)', async () => {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		edit(st, deleteStep(st.flow, callKey('row-2')));
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: null, input_map: {} }, fieldNames: [] }]);
	});

	/**
	 * IMM-3239: a saved body form, made from the call form: the call step, New step with a list, and a nested for-each
	 * over it holding D. `back` is the edit to the call form again: undo to the first flow, or that with New step kept last at
	 * the top level.
	 */
	async function savedBody(keep: boolean) {
		const server = workflowStepsServer(callForm().steps, callForm().links, [], { workflows: [W] });
		const st = open(server);
		const before = st.flow;
		let f = addStep(st.flow, 'row-2');
		const added = lastStep(f, 'row-2');
		f = updateStep(f, added, { outcomes: [{ id: 'o-n', label: null, fields: [{ id: 'f-parts', label: 'Parts', type: 'text', list: true }] }] });
		f = addForEach(f, added, 'f-parts');
		const inner = lastRow(f, 'row-2').id;
		f = addStep(f, inner);
		f = updateStep(f, lastStep(f, inner), { title: 'D', prompt: 'Do {{item}}' });
		edit(st, f);
		await saveAndReload(server, st);
		expect(server.state().steps.filter((s) => s.parent_step_id !== null).length).toBe(4);
		const back = (st: State) => {
			if (!keep) return edit(st, before);
			let g = removeForEach(st.flow, inner);
			g = moveStep(g, added, { kind: 'row', before: null, scope: null });
			g = updateStep(g, added, { outcomes: [] });
			return edit(st, g);
		};
		return { server, st, back };
	}
	const holdsCall = (server: ReturnType<typeof workflowStepsServer>) =>
		server.state().steps.filter((s) => s.call_workflow_id === W && s.input_map?.issue === '{{item}}' && (s.id === 'fe' || s.parent_step_id === 'fe'));

	for (const keep of [false, true]) {
		it(`back to the call form${keep ? ' with a step moved out' : ''}: one replace_body write, so the server holds the call whichever write fails, and a retry finishes it (IMM-3239)`, async () => {
			const count = await (async () => {
				const { server, st, back } = await savedBody(keep);
				// IMM-3239: it expects the body the server holds, less the step it moves out first.
				const body = server.state().steps.filter((s) => s.parent_step_id === 'fe' && !(keep && s.name === 'New step')).map((s) => s.id);
				expect(body.length).toBe(keep ? 2 : 3);
				const ops = plan(st, back(st));
				// No write removes a body step: replace_body deletes them, after any kept step has left the body.
				expect(ops.filter((o) => o.op === 'remove')).toEqual([]);
				const replace = ops.findIndex((o) => o.op === 'patch' && o.body.replace_body === true);
				expect(ops[replace]).toEqual({ op: 'patch', stepId: 'row-2', body: { call_workflow_id: W, input_map: { issue: '{{item}}' }, replace_body: true, expect_body: body }, fieldNames: [] });
				if (keep) expect(ops.findIndex((o) => o.op === 'parent')).toBeLessThan(replace);
				else expect(replace).toBe(0);
				return ops.length;
			})();
			for (let i = 0; i <= count; i++) {
				const { server, st, back } = await savedBody(keep);
				const restore = back(st);
				const ops = plan(st, restore);
				await applyPlan(ops.slice(0, i), st.saved, st.ids, server.steps, server.links, undefined, server.groups);
				expect(holdsCall(server).length, `after ${i} writes`).toBe(1);
				if (i === count) continue;
				server.failNext();
				await expect(applyPlan(ops.slice(i), st.saved, st.ids, server.steps, server.links, undefined, server.groups)).rejects.toThrow();
				expect(holdsCall(server).length, `after ${i} writes and a failure`).toBe(1);
				await saveAndReload(server, st, restore);
				expect(tree(server), `retry after ${i} writes`).toEqual(keep ? [['A', null], ['For each fe', null], ['Z', null], ['New step', null]] : [['A', null], ['For each fe', null], ['Z', null]]);
				expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W, input_map: { issue: '{{item}}' } });
				expect(linkNames(server).filter((l) => l.includes('For each fe'))).toEqual(['A > For each fe', 'For each fe > Z']);
			}
		});
	}

	it('the fake server’s replace_body: all or nothing, refused without a call or expect_body or on another kind, and 409 on another body (IMM-3239)', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links, [], { workflows: [W] });
		await expect(server.steps.patch('fe', { replace_body: true })).rejects.toMatchObject({ status: 422 });
		await expect(server.steps.patch('a', { replace_body: true, call_workflow_id: W })).rejects.toMatchObject({ status: 422 });
		await expect(server.steps.patch('fe', { call_workflow_id: W })).rejects.toMatchObject({ status: 422 });
		await expect(server.steps.patch('fe', { replace_body: true, call_workflow_id: W })).rejects.toMatchObject({ status: 422 });
		for (const stale of [['b'], ['b', 'c', 'a'], []]) await expect(server.steps.patch('fe', { replace_body: true, call_workflow_id: W, expect_body: stale })).rejects.toMatchObject({ status: 409 });
		await expect(server.steps.patch('fe', { replace_body: true, call_workflow_id: W, expect_body: ['b', 'c'], position: 4 })).rejects.toMatchObject({ status: 422 });
		expect(tree(server)).toEqual([['A', null], ['For each fe', null], ['B', 'For each fe'], ['C', 'For each fe'], ['Z', null]]);
		expect(linkNames(server)).toEqual(['A > For each fe', 'B > C', 'For each fe > Z']);
		await server.steps.patch('fe', { replace_body: true, call_workflow_id: W, expect_body: ['c', 'b'] });
		expect(tree(server)).toEqual([['A', null], ['For each fe', null], ['Z', null]]);
		expect(linkNames(server)).toEqual(['A > For each fe', 'For each fe > Z']);
		expect(server.state().steps[1]).toMatchObject({ call_workflow_id: W, position: 1 });
	});

	for (const keep of [false, true]) {
		it(`a step someone else added to the body${keep ? ', with a step moved out,' : ''} is a conflict: nothing is deleted and the call is kept (IMM-3239)`, async () => {
			const { server, st, back } = await savedBody(keep);
			const restore = back(st);
			// Another editor adds a step to the body after this one loaded.
			await server.steps.create({ name: 'Theirs', prompt: 'mine', parent_step_id: 'fe' });
			const all = server.state().steps.map((s) => s.id);
			const ops = plan(st, restore);
			await expect(applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups)).rejects.toThrow(BODY_CHANGED);
			expect(BODY_CHANGED).toMatch(/Reload/);
			// Nothing was deleted: every step is still there, theirs included, and the call step still holds the call.
			expect(server.state().steps.map((s) => s.id).sort()).toEqual([...all].sort());
			expect(server.state().steps.some((s) => s.name === 'Theirs' && s.parent_step_id === 'fe')).toBe(true);
			expect(holdsCall(server).length).toBe(1);
			expect(server.calls.some((c) => c[0] === 'remove')).toBe(false);
			// A second try sends the same stale body and is refused the same way, still deleting nothing.
			await expect(applyPlan(plan(st, restore), st.saved, st.ids, server.steps, server.links, undefined, server.groups)).rejects.toThrow(BODY_CHANGED);
			expect(server.state().steps.length).toBe(all.length);
			expect(holdsCall(server).length).toBe(1);
		});
	}
});

describe('planSave: deleting and restoring a for-each with its body (IMM-3226)', () => {
	const hidden = () => {
		const { steps, links } = oneBody();
		return { steps: steps.map((s) => (s.id === 'b' ? { ...s, skill: 'review', answers: [{ id: 'ok', label: 'Ok', condition: 'When fine' }] } : s)), links };
	};

	it('removes only the for-each: the server cascades its body', async () => {
		const server = workflowStepsServer(hidden().steps, hidden().links);
		const st = open(server);
		edit(st, removeForEach(st.flow, 'row-2'));
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([{ op: 'remove', serverId: 'fe' }, { op: 'link', stepId: 'a', to: 'z' }]);
		expect(server.calls.filter((c) => c[0] === 'remove')).toEqual([['remove', 'fe']]);
		expect(st.saved.steps.map((s) => s.id)).toEqual(['a', 'z']);
	});

	it('restores it with its body, each step created in it with the settings the editor does not show', async () => {
		const server = workflowStepsServer(hidden().steps, hidden().links);
		const st = open(server);
		const before = st.flow;
		const restore = edit(st, removeForEach(st.flow, 'row-2'));
		await saveAndReload(server, st);
		edit(st, before, restore);
		const ops = await saveAndReload(server, st, restore);
		expect(ops.filter((o) => o.op === 'create').map((o) => [(o as { stepId: string }).stepId, (o as { parent?: string }).parent ?? null])).toEqual([
			['row-2', null],
			['b', 'row-2'],
			['c', 'row-2']
		]);
		const b = server.state().steps.find((s) => s.name === 'B')!;
		expect(b).toMatchObject({ skill: 'review' });
		expect(b.answers!.map((a) => [a.label, a.condition])).toEqual([['Ok', 'When fine']]);
		expect(tree(server)).toEqual([
			['A', null],
			['For each fe', null],
			['B', 'For each fe'],
			['C', 'For each fe'],
			['Z', null]
		]);
	});

	it('keeps a body step moved out of a for-each removed in the same save: it leaves before the remove', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		edit(st, removeForEach(moveStep(st.flow, 'b', { kind: 'row', before: null, scope: null }), 'row-2'));
		const ops = await saveAndReload(server, st);
		// B's link to C goes with C in the cascade, so nothing is cut first.
		expect(ops.slice(0, 2)).toEqual([
			{ op: 'parent', stepId: 'b', parent: null },
			{ op: 'remove', serverId: 'fe' }
		]);
		expect(tree(server)).toEqual([
			['A', null],
			['Z', null],
			['B', null]
		]);
	});
});

describe('the save journal in a body (IMM-3226, IMM-3197)', () => {
	it('resumes a body step left half way to named outcomes, and finishes it', async () => {
		const shared: OutputField = { name: 'note', label: 'Note', type: 'text', description: '' };
		const { steps, links } = oneBody();
		const OK = '00000000-0000-4000-8000-0000000000aa';
		const half = steps.map((s) => (s.id === 'b' ? { ...s, answers: [{ id: OK, label: 'Ok', condition: '' }], output_fields: [shared] } : s));
		const server = workflowStepsServer(half, links);
		const saved = server.state() as Saved;
		const { flow, ids, editable, resumed } = fromServer(saved.steps, saved.links, { b: { note: 'Ok' } });
		expect({ editable, resumed }).toEqual({ editable: true, resumed: ['b'] });
		const st: State = { flow, ids, saved };
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([{ op: 'patch', stepId: 'b', body: { output_fields: [{ ...shared, answer_id: OK }] }, fieldNames: [['saved-b-note', 'note']] }]);
		expect(server.state().steps.find((s) => s.id === 'b')).toMatchObject({ parent_step_id: 'fe', output_fields: [{ name: 'note', answer_id: OK }] });
	});
});


describe('planSave: more bodies (IMM-3226)', () => {
	it('moves a step into a body made in the same save: the for-each is created, then the step moves under it', async () => {
		const server = workflowStepsServer([source(), step('z', 1)], [link('l1', 'a', 'z')]);
		const st = open(server);
		let f = addForEach(st.flow, 'a', 'saved-a-items');
		const fe = f.rows.find((r) => r.forEach)!.id;
		f = moveStep(f, 'z', { kind: 'row', before: null, scope: fe });
		edit(st, f);
		expect(shape(f.rows)).toEqual(['A', { 'For each Items': ['Z'] }]);
		const ops = await saveAndReload(server, st);
		const at = (pick: (o: Op) => boolean) => ops.findIndex(pick);
		expect(at((o) => o.op === 'create' && o.stepId === fe)).toBeLessThan(at((o) => o.op === 'parent'));
		expect(ops.filter((o) => o.op === 'parent')).toEqual([{ op: 'parent', stepId: 'z', parent: fe }]);
		expect(tree(server)).toEqual([
			['A', null],
			['For each Items', null],
			['Z', 'For each Items']
		]);
		expect(linkNames(server)).toEqual(['A > For each Items']);
	});

	it('moves one step of a parallel group into a body: it leaves the group in its move, and the group keeps the rest', async () => {
		const grp = { id: 'grp', label: 'Group 1', color: 'gray' } as unknown as WorkflowGroup;
		const steps = [
			source(),
			forEach('fe', 1),
			step('b', 2, inBody('fe')),
			step('p1', 3, { group_id: 'grp' }),
			step('p2', 4, { group_id: 'grp' }),
			step('p3', 5, { group_id: 'grp' }),
			step('j', 6, { kind: 'join', prompt: '', name: 'Join: Group 1' })
		];
		const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'p1'), link('l3', 'fe', 'p2'), link('l4', 'fe', 'p3'), link('l5', 'p1', 'j'), link('l6', 'p2', 'j'), link('l7', 'p3', 'j')];
		const server = workflowStepsServer(steps, links, [grp]);
		const st = open(server);
		edit(st, moveStep(st.flow, 'p1', { kind: 'row', before: null, scope: 'row-2' }));
		expect(shape(st.flow.rows)).toEqual(['A', { 'For each fe': ['B', 'P1'] }, ['P2', 'P3']]);
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([{ op: 'parent', stepId: 'p1', parent: 'row-2', ungroup: true }]);
		expect(ops.filter((o) => ['group', 'ungroup', 'member'].includes(o.op))).toEqual([]);
		expect(server.state().groups.map((g) => g.id)).toEqual(['grp']);
		expect(server.state().steps.filter((s) => s.group_id === 'grp').map((s) => s.id)).toEqual(['p2', 'p3']);
		expect(server.state().steps.find((s) => s.id === 'p1')).toMatchObject({ parent_step_id: 'fe', group_id: null });
		expect(linkNames(server)).toEqual(['A > For each fe', 'B > P1', 'For each fe > P2', 'For each fe > P3', 'P2 > Join: Group 1', 'P3 > Join: Group 1']);
	});

	it('saves a gate in a body as the last step of a Repeat: its answer link, a reload, and a second save writes nothing', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		let f = addRepeat(st.flow, 'c');
		f = addApproval(f, 'row-2');
		const gate = lastStep(f, 'row-2');
		f = moveStep(f, gate, { kind: 'beside', stepId: 'c', side: 'after' });
		edit(st, f);
		expect(shape(f.rows)).toEqual(['A', { 'For each fe': ['B', ['C', 'Approval']] }, 'Z']);
		const ops = await saveAndReload(server, st);
		const create = ops.find((o): o is Extract<Op, { op: 'create' }> => o.op === 'create')!;
		expect(create).toMatchObject({ stepId: gate, parent: 'row-2', body: { kind: 'approval', name: 'Approval' } });
		expect(server.state().steps.find((s) => s.name === 'Approval')).toMatchObject({ kind: 'approval', parent_step_id: 'fe' });
		// Approve (the until) ends the item; Request changes goes round to C.
		expect(linkNames(server)).toEqual(['A > For each fe', 'Approval > C', 'Approval > End (answer)', 'B > C', 'C > Approval', 'For each fe > Z']);
	});

	it('retries a plan that failed part way, whichever write failed, and reaches the same end', async () => {
		const change = (st: State) => {
			let f = updateStep(st.flow, 'b', { title: 'B2' });
			f = moveStep(f, 'z', { kind: 'row', before: null, scope: 'row-2' });
			f = deleteStep(f, 'c');
			f = addStep(f, 'row-2');
			return edit(st, f);
		};
		const clean = workflowStepsServer(oneBody().steps, oneBody().links);
		const ref = open(clean);
		const count = plan(ref, change(ref)).length;
		await saveAndReload(clean, ref);
		expect(count).toBeGreaterThan(3);
		for (let i = 0; i < count; i++) {
			const server = workflowStepsServer(oneBody().steps, oneBody().links);
			const st = open(server);
			const restore = change(st);
			const ops = plan(st, restore);
			await applyPlan(ops.slice(0, i), st.saved, st.ids, server.steps, server.links, undefined, server.groups);
			server.failNext();
			await expect(applyPlan(ops.slice(i), st.saved, st.ids, server.steps, server.links, undefined, server.groups)).rejects.toThrow();
			await saveAndReload(server, st, restore);
			expect(tree(server), `retry after ${i} writes`).toEqual(tree(clean));
			expect(linkNames(server), `retry after ${i} writes`).toEqual(linkNames(clean));
		}
	});
});

describe('yield (IMM-3222, ADR 0006 3.5)', () => {
	/** oneBody with B yielding. */
	const yielding = () => {
		const { steps, links } = oneBody();
		return { steps: steps.map((s) => (s.id === 'b' ? { ...s, yield: true } : s)), links };
	};

	it('loads a body step’s yield and saves nothing back', () => {
		const { steps, links } = yielding();
		const { flow, ids } = fromServer(steps, links);
		expect(stepsOf(flow).filter((s) => s.yield).map((s) => s.id)).toEqual(['b']);
		expect(planSave(flow, { steps, links }, ids)).toEqual({ ops: [] });
	});

	it('creates a yielding step in its body with yield, and the reload keeps it', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		let f = addStep(st.flow, 'row-2');
		const added = lastStep(f, 'row-2');
		f = setYield(f, added, true);
		edit(st, f);
		const ops = await saveAndReload(server, st);
		expect(ops.find((o) => o.op === 'create')).toEqual({ op: 'create', stepId: added, body: { name: 'New step', kind: 'prompt', prompt: '', yield: true }, fieldNames: [], parent: 'row-2' });
		expect(server.state().steps.filter((s) => s.yield).map((s) => s.name)).toEqual(['New step']);
	});

	it('clears yield in the same PATCH as a move to the top level', async () => {
		const server = workflowStepsServer(yielding().steps, yielding().links);
		const st = open(server);
		edit(st, moveStep(st.flow, 'b', { kind: 'row', before: null, scope: null }));
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([{ op: 'parent', stepId: 'b', parent: null, yield: false }]);
		expect(server.state().steps.find((s) => s.id === 'b')).toMatchObject({ parent_step_id: null, yield: false });
	});

	it('keeps yield on a move between bodies, and sets it in the move of a step that yields arriving from the top', async () => {
		const steps = [source(), forEach('one', 1), step('b', 2, { ...inBody('one'), yield: true }), forEach('two', 3), step('c', 4, inBody('two')), step('z', 5)];
		const links = [link('l1', 'a', 'one'), link('l2', 'one', 'two'), link('l3', 'two', 'z')];
		const server = workflowStepsServer(steps, links);
		const st = open(server);
		const two = st.flow.rows[2].id;
		let f = moveStep(st.flow, 'b', { kind: 'row', before: null, scope: two });
		f = setYield(moveStep(f, 'z', { kind: 'row', before: null, scope: two }), 'z', true);
		edit(st, f);
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([
			{ op: 'parent', stepId: 'b', parent: two },
			{ op: 'parent', stepId: 'z', parent: two, yield: true }
		]);
		expect(server.state().steps.filter((s) => s.yield).map((s) => [s.id, s.parent_step_id])).toEqual([
			['b', 'two'],
			['z', 'two']
		]);
	});

	it('rescues a yielding step from a removed for-each with yield false, then yields again in its new body', async () => {
		const steps = [source(), forEach('one', 1), step('b', 2, { ...inBody('one'), yield: true }), forEach('two', 3), step('c', 4, inBody('two'))];
		const server = workflowStepsServer(steps, [link('l1', 'a', 'one'), link('l2', 'one', 'two')]);
		const st = open(server);
		const two = st.flow.rows[2].id;
		edit(st, removeForEach(moveStep(st.flow, 'b', { kind: 'row', before: null, scope: two }), 'row-2'));
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([
			{ op: 'parent', stepId: 'b', parent: null, yield: false },
			{ op: 'parent', stepId: 'b', parent: two, yield: true }
		]);
		expect(server.state().steps.find((s) => s.id === 'b')).toMatchObject({ parent_step_id: 'two', yield: true });
	});

	it('keeps a nested for-each’s yield, and clears it when it moves to the top', async () => {
		const steps = [source(), forEach('outer', 1), forEach('inner', 2, { ...inBody('outer'), yield: true }), step('d', 3, inBody('inner'))];
		const server = workflowStepsServer(steps, [link('l1', 'a', 'outer')]);
		const st = open(server);
		expect(planSave(st.flow, st.saved, st.ids)).toEqual({ ops: [] });
		const inner = bodyOf(st.flow.rows[1].forEach!)[0].id;
		edit(st, moveRow(st.flow, inner, { kind: 'row', before: null, scope: null }));
		const ops = await saveAndReload(server, st);
		expect(ops.filter((o) => o.op === 'parent')).toEqual([{ op: 'parent', stepId: inner, parent: null, yield: false }]);
	});

	it('converts a call form whose call step no longer yields to a body, the step moving in without yield', async () => {
		const steps = [source(), forEach('fe', 1, { call_workflow_id: W, input_map: { issue: '{{item}}' } })];
		const server = workflowStepsServer(steps, [link('l1', 'a', 'fe')], [], { workflows: [W] });
		const st = open(server);
		edit(st, setYield(st.flow, callKey('row-2'), false));
		const ops = await saveAndReload(server, st);
		expect(ops.slice(0, 3)).toEqual([
			{ op: 'create', stepId: callKey('row-2'), body: { name: 'Workflow step', kind: 'sub_workflow', call_workflow_id: W, input_map: { issue: '{{item}}' } }, fieldNames: [] },
			{ op: 'patch', stepId: 'row-2', body: { call_workflow_id: null, input_map: {} }, fieldNames: [] },
			{ op: 'parent', stepId: callKey('row-2'), parent: 'row-2' }
		]);
		expect(server.state().steps.find((s) => s.kind === 'sub_workflow')).toMatchObject({ parent_step_id: 'fe', yield: false });
	});

	it('turns Yield off on a call form made and saved this session (no reload) in the IMM-3226 order: the call held at every write', async () => {
		const server = workflowStepsServer([source()], [], [], { workflows: [W] });
		const st = open(server);
		let f = addForEach(st.flow, 'a', 'saved-a-items');
		const fe = lastRow(f, null).id;
		f = updateRow(f, fe, { forEach: { ...lastRow(f, null).forEach!, workflowId: W, inputMap: { issue: '{{item}}' } } });
		edit(st, f);
		await saveAndReload(server, st);
		edit(st, unyieldCall(st.flow, fe));
		const body = bodyOf(lastRow(st.flow, null).forEach!);
		expect(body[0].steps.map((s) => [s.id, s.yield])).toEqual([[callKey(fe), undefined]]);
		// After every write some server step holds the call: the for-each, or the call step made from it.
		const holders: string[][] = [];
		const steps = new Proxy(server.steps, {
			get: (t, k) => {
				const fn = Reflect.get(t, k);
				if (typeof fn !== 'function') return fn;
				return async (...args: unknown[]) => {
					const out = await fn.apply(t, args);
					holders.push(server.state().steps.filter((x) => x.call_workflow_id === W).map((x) => x.kind));
					return out;
				};
			}
		});
		const ops = plan(st);
		expect(ops.slice(0, 3)).toEqual([
			{ op: 'create', stepId: callKey(fe), body: { name: 'Workflow step', kind: 'sub_workflow', call_workflow_id: W, input_map: { issue: '{{item}}' } }, fieldNames: [] },
			{ op: 'patch', stepId: fe, body: { call_workflow_id: null, input_map: {} }, fieldNames: [] },
			{ op: 'parent', stepId: callKey(fe), parent: fe }
		]);
		await applyPlan(ops, st.saved, st.ids, steps, server.links, undefined, server.groups);
		expect(holders.length).toBeGreaterThan(0);
		for (const h of holders) expect(h.length).toBeGreaterThan(0);
		expect(server.state().steps.find((x) => x.kind === 'sub_workflow')).toMatchObject({ call_workflow_id: W, parent_step_id: st.ids.steps.get(fe), yield: false });
	});
});

describe('yield on a nested for-each, a join and a call form (IMM-3228)', () => {
	/** A, then Outer, whose body is Inner (holding D). */
	const nested = (extra: Partial<WorkflowStep> = {}) => ({
		steps: [source(), forEach('outer', 1), forEach('inner', 2, { ...inBody('outer'), ...extra }), step('d', 3, inBody('inner'))],
		links: [link('l1', 'a', 'outer')]
	});

	it('loads a nested for-each’s yield onto it, patches it off and on alone, and reloads it', async () => {
		const server = workflowStepsServer(nested({ yield: true }).steps, nested().links);
		const st = open(server);
		const inner = bodyOf(st.flow.rows[1].forEach!)[0];
		expect(inner.forEach!.yield).toBe(true);
		edit(st, setRowYield(st.flow, inner.id, false));
		expect(await saveAndReload(server, st)).toEqual([{ op: 'patch', stepId: inner.id, body: { yield: false }, fieldNames: [] }]);
		expect(server.state().steps.find((s) => s.id === 'inner')).toMatchObject({ yield: false });
		edit(st, setRowYield(st.flow, inner.id, true));
		expect(await saveAndReload(server, st)).toEqual([{ op: 'patch', stepId: inner.id, body: { yield: true }, fieldNames: [] }]);
		expect(server.state().steps.find((s) => s.id === 'inner')).toMatchObject({ yield: true });
	});

	it('creates a parallel group in a body with its join yielding, patches the join off, and reloads each', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		let f = moveStep(st.flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		const group = rowsIn(f.rows, 'row-2')![0];
		f = setRowYield(f, group.id, true);
		edit(st, f);
		const ops = await saveAndReload(server, st);
		const join = ops.find((o) => o.op === 'create' && o.stepId === joinKey(group.id));
		expect(join).toMatchObject({ body: { kind: 'join', yield: true }, parent: 'row-2' });
		expect(server.state().steps.filter((s) => s.yield).map((s) => [s.kind, s.parent_step_id])).toEqual([['join', 'fe']]);
		expect(rowsIn(st.flow.rows, 'row-2')![0].joinYield).toBe(true);

		edit(st, setRowYield(st.flow, group.id, false));
		expect(await saveAndReload(server, st)).toEqual([{ op: 'patch', stepId: joinKey(group.id), body: { yield: false }, fieldNames: [] }]);
		expect(server.state().steps.filter((s) => s.yield)).toEqual([]);
	});

	it('creates a for-each in a body with yield', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		const st = open(server);
		let f = updateStep(st.flow, 'b', { outcomes: [{ id: 'o', label: null, fields: [{ id: 'bf', label: 'Parts', type: 'text', list: true }] }] });
		f = addForEach(f, 'b', 'bf');
		const made = rowsIn(f.rows, 'row-2')![1];
		f = setRowYield(f, made.id, true);
		edit(st, f);
		const ops = await saveAndReload(server, st);
		expect(ops.find((o) => o.op === 'create' && o.stepId === made.id)).toMatchObject({ body: { kind: 'for_each', yield: true }, parent: 'row-2' });
	});

	it('converts a call form through its toggle (unyieldCall), and undoing it saves the call form back', async () => {
		const steps = [source(), forEach('fe', 1, { call_workflow_id: W, input_map: { issue: '{{item}}' } })];
		const server = workflowStepsServer(steps, [link('l1', 'a', 'fe')], [], { workflows: [W] });
		const st = open(server);
		const before = st.flow;
		edit(st, unyieldCall(st.flow, 'row-2'));
		await saveAndReload(server, st);
		expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: null });
		expect(server.state().steps.find((s) => s.kind === 'sub_workflow')).toMatchObject({ parent_step_id: 'fe', yield: false, call_workflow_id: W });
		// Undo: the flow as it was, which saves as the call form again.
		edit(st, before);
		await saveAndReload(server, st);
		expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W, input_map: { issue: '{{item}}' } });
		expect(server.state().steps.some((s) => s.kind === 'sub_workflow')).toBe(false);
	});
});

describe('the fake server’s yield rules (IMM-3222)', () => {
	it('refuses yield at the top level on create and patch, and a move to the top that keeps it', async () => {
		const server = workflowStepsServer(oneBody().steps, oneBody().links);
		await expect(server.steps.create({ name: 'T', yield: true })).rejects.toMatchObject({ status: 422 });
		await expect(server.steps.patch('z', { yield: true })).rejects.toMatchObject({ status: 422 });
		expect(JSON.stringify(await server.steps.patch('b', { yield: true }))).toContain('"yield":true');
		await expect(server.steps.patch('b', { parent_step_id: null })).rejects.toMatchObject({ status: 422 });
		await expect(server.steps.patch('b', { yield: null as unknown as boolean })).rejects.toMatchObject({ status: 422 });
		const moved = await server.steps.patch('b', { parent_step_id: null, yield: false });
		expect(moved).toMatchObject({ parent_step_id: null, yield: false });
	});
});

describe('planSave: legacy list fields (IMM-3274)', () => {
	// A workflow saved before the list toggle holds text_list and object_list. Loading it and saving with no edit
	// must send nothing: a PATCH would rewrite the stored form and an old pod could no longer read it.
	it('sends no PATCH for a loaded workflow whose fields are text_list and object_list', async () => {
		const fields: OutputField[] = [
			{ name: 'ids', label: 'Ids', type: 'text_list', description: '' },
			{ name: 'leaves', label: 'Leaves', type: 'object_list', description: '', fields: [{ name: 'tags', label: 'Tags', type: 'text_list', description: '' }, { name: 'id', label: 'Id', type: 'text', description: '' }] }
		];
		const server = workflowStepsServer([step('a', 0, { output_fields: fields }), step('b', 1)], [link('l1', 'a', 'b')]);
		const st = open(server);
		expect(plan(st)).toEqual([]);
		expect(await saveAndReload(server, st)).toEqual([]);
		expect(server.state().steps.find((s) => s.id === 'a')!.output_fields).toEqual(fields);
	});
});
