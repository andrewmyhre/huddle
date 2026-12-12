import { describe, it, expect } from 'vitest';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { deleteStep, moveStep, addRepeat, steps as flowSteps, updateStep, type Flow } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, forgetGone, fromServer, planSave, type Ids, type Op, type Saved } from './serverFlow';

// IMM-3247: every shape the new editor still loads read-only, with the reason it gives, and the shapes it now loads.

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], ...extra } as WorkflowStep;
}
function link(id: string, from: string, to: string | null, answer: string | null = null): WorkflowStepLink {
	return { id, from_step_id: from, to_step_id: to, answer_id: answer } as WorkflowStepLink;
}

const G = 'bbbbbbbb-0000-4000-8000-000000000001';
const inG = (s: WorkflowStep, g = G) => ({ ...s, group_id: g });
const join = (id: string, position: number, extra: Partial<WorkflowStep> = {}) => step(id, position, { kind: 'join', prompt: '', ...extra });
const items = { name: 'items', label: 'Items', type: 'text_list' as const, description: '' };
const source = (id = 's', position = 0) => step(id, position, { output_fields: [items] });
const forEach = (id: string, position: number, extra: Partial<WorkflowStep> = {}) =>
	step(id, position, { kind: 'for_each', prompt: '', list_path: 'steps.s.output.items', concurrency: 1, ...extra });
const answers = (...ids: string[]) => ({ answers: ids.map((id) => ({ id, label: id[0].toUpperCase() + id.slice(1) })) }) as Partial<WorkflowStep>;
/** A, then B and C as a parallel group with the join J, then D: the links. */
const parallel = [link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j'), link('l5', 'j', 'd')];
const parallelSteps = () => [step('a', 0), inG(step('b', 1)), inG(step('c', 2)), join('j', 3), step('d', 4)];

const cant = "which the new editor can't show yet.";

describe('read-only shapes and their reasons (IMM-3247)', () => {
	it.each([
		['a kind of step it does not draw', [step('a', 0, { kind: 'script' as WorkflowStep['kind'] })], [], `“A” is a kind of step the new editor can't show yet.`],
		['a join inside a group', [step('a', 0), inG(join('b', 1))], [link('l1', 'a', 'b')], `“B” is a join inside a group, ${cant}`],
		['a for-each with outputs of its own', [source(), forEach('f', 1, { output_fields: [items] })], [link('l1', 's', 'f')], `“F” is a for-each in a group or with outputs of its own, ${cant}`],
		// IMM-3245: every server type shows now, so only a type it does not know is read-only.
		['an output type it does not show', [step('a', 0, { output_fields: [{ name: 'ok', label: 'OK', type: 'mystery' as never, description: '' }] })], [], `“A” has an output of a type the new editor can't show yet.`],
		[
			'answers with shared outputs',
			[step('a', 0, { ...answers('yes'), output_fields: [{ name: 'why', label: 'Why', type: 'text', description: '' }] })],
			[],
			`“A” has outputs that don't belong to its answers the way the new editor's outcomes need, ${cant}`
		],
		[
			'a link into a for-each body',
			[source(), forEach('f', 1), step('b', 2, { parent_step_id: 'f' })],
			[link('l1', 's', 'f'), link('l2', 's', 'b')],
			`“S” links to a step in another part of the workflow (into or out of a for-each body), ${cant}`
		],
		['an output that both ends and goes on', [step('a', 0), step('b', 1)], [link('l1', 'a', null), link('l2', 'a', 'b')], `“A” both ends the run and goes on to a step, ${cant}`],
		[
			'a start with a rule',
			[join('j', 0, { join_rule: 'first' }), inG(step('b', 1)), inG(step('c', 2)), join('k', 3)],
			[link('l1', 'j', 'b'), link('l2', 'j', 'c'), link('l3', 'b', 'k'), link('l4', 'c', 'k')],
			`“J” starts as a join with a rule of its own, ${cant}`
		],
		['a start splitting to one step', [join('j', 0), step('a', 1)], [link('l1', 'j', 'a')], `“J” starts as a join that splits to fewer than two steps, ${cant}`],
		['a for-each over a list it cannot find', [step('a', 0), forEach('f', 1, { list_path: 'steps.nope.output.items' })], [link('l1', 'a', 'f')], `“F” runs over a list the new editor can't find in an earlier step.`],
		['an orphan join', [step('a', 0), join('j', 1), step('b', 2)], [link('l1', 'a', 'j'), link('l2', 'j', 'b')], `“J” joins branches that no parallel group splits, ${cant}`],
		// A parallel group of one (a split to one step, then a join) is an orphan join too: rare, and left read-only.
		['a parallel group of one', [step('a', 0), inG(step('b', 1)), join('j', 2), step('c', 3)], [link('l1', 'a', 'b'), link('l2', 'b', 'j'), link('l3', 'j', 'c')], `“J” joins branches that no parallel group splits, ${cant}`],
		[
			'another loop (a group going back to the start)',
			[step('a', 0), inG(step('b', 1)), inG(step('c', 2))],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'a')],
			`“C” goes back to “A”, which only a single step can do in the new editor.`
		],
		[
			'a merge into the middle of a Repeat',
			[step('x', 0), step('a', 1), step('b', 2, answers('done')), inG(step('c', 3)), inG(step('d', 4))],
			[link('l1', 'x', 'a'), link('l2', 'a', 'b'), link('l3', 'b', 'a'), link('l4', 'b', 'c', 'done'), link('l5', 'c', 'd'), link('l6', 'd', 'b')],
			`“B” is reached a second time by a loop or a merge, ${cant}`
		],
		[
			'a loop into the middle of a group',
			[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), step('d', 3)],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'd'), link('l4', 'd', 'c')],
			`“D” goes back to a step inside a group or a Repeat, ${cant}`
		],
		['a split to steps in no group', [step('a', 0), step('b', 1), step('c', 2)], [link('l1', 'a', 'b'), link('l2', 'a', 'c')], `“B”, “C” start at once without being exactly one parallel group, ${cant}`],
		[
			'a split to part of a group',
			[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), inG(step('d', 3)), join('j', 4)],
			[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j'), link('l5', 'd', 'j')],
			`“B”, “C” start at once without being exactly one parallel group, ${cant}`
		],
		[
			'a group reached a second time',
			[...parallelSteps()],
			[...parallel, link('l6', 'd', 'b'), link('l7', 'd', 'c')],
			`The group holding “B” is reached a second time, ${cant}`
		],
		[
			'a sequential group left early',
			[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), step('d', 3)],
			[link('l1', 'a', 'b'), link('l2', 'b', 'd')],
			`The steps of the group holding “B” don't run one after another from its first step (a link goes into the middle of the group, or leaves it early), ${cant}`
		],
		[
			'members going to different joins',
			[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), join('j', 3), join('k', 4)],
			[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'k')],
			`The parallel group holding “B” doesn't end in one join of its own, ${cant}`
		],
		[
			'a gap that would need a group’s steps moved',
			[step('a', 0), inG(step('b', 1)), step('d', 2), inG(step('c', 3))],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c')],
			`The steps are stored in an order the new editor can't show without moving them, ${cant}`
		],
		[
			'a gap after a group',
			[inG(step('a', 0)), inG(step('b', 1)), step('c', 2), step('d', 3)],
			[link('l1', 'a', 'b'), link('l2', 'b', 'd')],
			`“B” leads somewhere other than the step stored after it, which only a single step can do in the new editor.`
		],
		['answer links from a join', [...parallelSteps()], [...parallel, link('l6', 'j', 'd', 'x')], `“J” is a join with answer links of its own, ${cant}`],
		[
			'an answer link from a Repeat’s first step',
			[step('a', 0, answers('stop')), step('b', 1, answers('done'))],
			[link('l1', 'a', 'b'), link('l2', 'b', 'a'), link('l3', 'b', null, 'done'), link('l4', 'a', null, 'stop')],
			`“A” is in a Repeat and sends an answer somewhere of its own, ${cant} Only the answer a Repeat stops on can.`
		],
		[
			'an answer link from a parallel group’s step',
			[step('a', 0), inG(step('b', 1, answers('skip'))), inG(step('c', 2)), join('j', 3), step('d', 4)],
			[...parallel, link('l6', 'b', 'd', 'skip')],
			`“B” is in a parallel group and sends an answer somewhere of its own, ${cant}`
		],
		['a link for an answer the step does not have', [step('a', 0), step('b', 1)], [link('l1', 'a', 'b'), link('l2', 'a', 'b', 'ghost')], `“A” has a link for an answer it doesn't have, ${cant}`],
		[
			'an answer that both ends and goes on',
			[step('a', 0, answers('yes')), step('b', 1)],
			[link('l1', 'a', 'b'), link('l2', 'a', null, 'yes'), link('l3', 'a', 'b', 'yes')],
			`“A” both ends the run and goes on to a step on its answer “Yes”, ${cant}`
		],
		[
			'a mixed answer split (one answer to several steps that are not its next)',
			[step('a', 0, answers('yes')), step('b', 1), step('c', 2)],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'a', 'b', 'yes'), link('l4', 'a', 'c', 'yes')],
			`“A” sends its answer “Yes” to several steps at once, ${cant}`
		],
		[
			'an answer into the middle of a group',
			[step('a', 0, answers('yes')), inG(step('b', 1)), inG(step('c', 2))],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'a', 'c', 'yes')],
			`“A” sends its answer “Yes” to a step it can't go to directly (inside a group or a Repeat), ${cant}`
		],
		[
			'a for-each with both a body and a call',
			[source(), forEach('f', 1, { call_workflow_id: 'cccccccc-0000-4000-8000-000000000001' }), step('b', 2, { parent_step_id: 'f' })],
			[link('l1', 's', 'f')],
			`“F” has both a body and a workflow it calls: a for-each has one or the other.`
		],
		['a step in a body no for-each has', [step('a', 0), step('b', 1, { parent_step_id: 'nope' })], [], "Some steps are in a for-each body the new editor can't find."],
		['a link from a step it does not have', [step('a', 0)], [link('l1', 'ghost', 'a')], "A link starts at a step this workflow doesn't have, which the new editor can't show."]
	])('%s is read-only, saying why', (_, steps, links, reason) => {
		const got = fromServer(steps as WorkflowStep[], links as WorkflowStepLink[]);
		expect(got.editable).toBe(false);
		expect(got.reasons).toEqual([reason]);
		// Every step still shown, in position order.
		expect(got.flow.rows.map((r) => r.steps[0]?.id)).toEqual([...(steps as WorkflowStep[])].sort((a, b) => a.position - b.position).map((s) => s.id));
	});
});

type Server = ReturnType<typeof workflowStepsServer>;
const group = (id = G, label = 'Group 1') => ({ id, label, color: 'gray' }) as NonNullable<Saved['groups']>[number];

function reload(server: Server) {
	const saved = server.state() as Saved;
	return { ...fromServer(saved.steps, saved.links), saved };
}
const opsOf = (flow: Flow, saved: Saved, ids: Ids): Op[] => {
	const plan = planSave(flow, saved, ids);
	if ('problem' in plan) throw new Error(plan.problem);
	return plan.ops;
};
/** Saves to the fake server, checks the next plan is empty, and returns the ops. */
async function save(flow: Flow, saved: Saved, ids: Ids, server: Server) {
	forgetGone(flow, ids);
	const ops = opsOf(flow, saved, ids);
	await applyPlan(ops, saved, ids, server.steps, server.links, undefined, server.groups);
	expect(opsOf(flow, saved, ids)).toEqual([]);
	return ops;
}
const groupOf = (server: Server, id: string) => server.state().steps.find((s) => s.id === id)?.group_id ?? null;

describe('a group of one loads as a plain step (IMM-3247)', () => {
	const abc = () => [step('a', 0), inG(step('b', 1)), step('c', 2)];
	const chain = [link('l1', 'a', 'b'), link('l2', 'b', 'c')];

	it('loads editable, and a save with no edit writes nothing', async () => {
		const server = workflowStepsServer(abc(), chain, [group()]);
		const { flow, ids, saved, editable, reasons } = reload(server);
		expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
		expect(flow.rows.map((r) => r.steps.map((s) => s.id))).toEqual([['a'], ['b'], ['c']]);
		expect(await save(flow, saved, ids, server)).toEqual([]);
		expect(server.calls).toEqual([]);
	});

	it('saves an edit to the step alone, keeping its group', async () => {
		const server = workflowStepsServer(abc(), chain, [group()]);
		const { flow, ids, saved } = reload(server);
		const ops = await save(updateStep(flow, 'b', { title: 'Build' }), saved, ids, server);
		expect(ops).toEqual([{ op: 'patch', stepId: 'b', body: { name: 'Build' }, fieldNames: [] }]);
		expect(groupOf(server, 'b')).toBe(G);
		expect(reload(server).editable).toBe(true);
	});

	it('grows the group when a step joins its row, and the group then loads as a group', async () => {
		const server = workflowStepsServer(abc(), chain, [group()]);
		const { flow, ids, saved } = reload(server);
		const ops = await save(moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' }), saved, ids, server);
		expect(ops.filter((o) => o.op === 'group' || o.op === 'ungroup')).toEqual([]);
		expect(ops).toContainEqual({ op: 'member', stepId: 'c', rowId: 'row-2' });
		expect([groupOf(server, 'b'), groupOf(server, 'c')]).toEqual([G, G]);
		expect(reload(server).editable).toBe(true);
	});

	it('drops the group when its step leaves the row or the row becomes a Repeat', async () => {
		const moved = workflowStepsServer(abc(), chain, [group()]);
		const one = reload(moved);
		await save(moveStep(one.flow, 'b', { kind: 'beside', stepId: 'a', side: 'after' }), one.saved, one.ids, moved);
		expect(moved.state().groups.map((g) => g.id)).not.toContain(G);
		expect(groupOf(moved, 'b')).not.toBe(G);

		const looped = workflowStepsServer([step('a', 0), inG(step('b', 1, answers('done'))), step('c', 2)], chain, [group()]);
		const two = reload(looped);
		const next = addRepeat(two.flow, 'b');
		expect(next.rows[1].repeat).toBeTruthy();
		const ops = await save(next, two.saved, two.ids, looped);
		expect(ops).toContainEqual({ op: 'ungroup', groupId: G });
		expect(groupOf(looped, 'b')).toBeNull();
	});

	it('still ungroups a group row cut to one step', async () => {
		const server = workflowStepsServer([step('a', 0), inG(step('b', 1)), inG(step('c', 2)), step('d', 3)], [link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'd')], [group()]);
		const { flow, ids, saved } = reload(server);
		const ops = await save(deleteStep(flow, 'c'), saved, ids, server);
		expect(ops).toContainEqual({ op: 'ungroup', groupId: G });
		expect(groupOf(server, 'b')).toBeNull();
	});
});

describe('steps left by the walk load in position order (IMM-3247)', () => {
	const abc = () => [step('a', 0), step('b', 1), step('c', 2)];

	it.each([
		// A jumps over B to C; B is reached by nothing and ends the run.
		['a step reached by nothing, before the walk’s last', [link('l1', 'a', 'c')], [{ step: 'c' }, 'end', undefined]],
		// A jumps over B; B goes on to C (a merge at C): B keeps its link as a target, so a move keeps it.
		['a merge of two plain steps', [link('l1', 'a', 'c'), link('l2', 'b', 'c')], [{ step: 'c' }, { step: 'c' }, undefined]],
		// A goes to C, C goes back to B, B ends: the walk's order, A then C then B, is not the stored one.
		['a walk out of position order', [link('l1', 'a', 'c'), link('l2', 'c', 'b')], [{ step: 'c' }, 'end', { loop: 'b' }]]
	])('%s: loads editable, and a save with no edit writes nothing', async (_, links, then) => {
		const server = workflowStepsServer(abc(), links);
		const { flow, ids, saved, editable, reasons } = reload(server);
		expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
		expect(flow.rows.map((r) => r.steps[0].id)).toEqual(['a', 'b', 'c']);
		expect(flowSteps(flow).map((s) => s.then)).toEqual(then);
		expect(await save(flow, saved, ids, server)).toEqual([]);
		expect(server.calls).toEqual([]);
		// An edit writes only itself, and the workflow loads the same again.
		const ops = await save(updateStep(flow, 'b', { title: 'Build' }), saved, ids, server);
		expect(ops).toEqual([{ op: 'patch', stepId: 'b', body: { name: 'Build' }, fieldNames: [] }]);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(flowSteps(back.flow).map((s) => s.then)).toEqual(then);
	});

	it('keeps a merge’s link when its target moves above the step that links to it', async () => {
		// A jumps over B to C; B goes on to C. Moving C above B must keep the link from B to C.
		const server = workflowStepsServer(abc(), [link('l1', 'a', 'c'), link('l2', 'b', 'c')]);
		const { flow, ids, saved } = reload(server);
		await save(moveStep(flow, 'c', { kind: 'row', before: flow.rows[1].id }), saved, ids, server);
		const links = server.state().links.filter((l) => !l.answer_id).map((l) => [l.from_step_id, l.to_step_id]);
		expect(links).toContainEqual(['b', 'c']);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(back.flow.rows.map((r) => r.steps[0].id)).toEqual(['a', 'c', 'b']);
		expect(flowSteps(back.flow).map((s) => s.then)).toEqual([undefined, undefined, { loop: 'c' }]);
	});

	it('keeps a parallel group in place when a gap comes before it', async () => {
		// A ends the run; B, nothing reaching it, splits to the group C and D, joined by J, then E.
		const steps = [step('a', 0), step('b', 1), inG(step('c', 2)), inG(step('d', 3)), join('j', 4), step('e', 5)];
		const links = [link('l1', 'b', 'c'), link('l2', 'b', 'd'), link('l3', 'c', 'j'), link('l4', 'd', 'j'), link('l5', 'j', 'e'), link('l6', 'a', 'e')];
		const server = workflowStepsServer(steps, links, [group()]);
		const { flow, ids, saved, editable } = reload(server);
		expect(editable).toBe(true);
		expect(flow.rows.map((r) => r.steps.map((s) => s.id))).toEqual([['a'], ['b'], ['c', 'd'], ['e']]);
		expect(flowSteps(flow)[0].then).toEqual({ step: 'e' });
		expect(await save(flow, saved, ids, server)).toEqual([]);
	});
});
