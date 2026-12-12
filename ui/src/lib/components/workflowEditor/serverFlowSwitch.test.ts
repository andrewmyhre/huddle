import { describe, it, expect } from 'vitest';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import type { WorkflowGroup } from '$lib/api/workflowGroups';
import { steps as stepsOf, switchKind, updateStep, type CardKind, type Flow } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, forgetGone, fromServer, goneRecords, markSaved, planSave, type Ids, type Op, type Saved } from './serverFlow';

// IMM-3252: a step's type switch saved as a replacement on the fake server: create the new step, move every link and
// answer link to it, remove the old one; what each direction keeps and drops; a failure part way, then a retry.

const PASS = 'bbbbbbbb-0000-4000-8000-000000000001';
const FAIL = 'bbbbbbbb-0000-4000-8000-000000000002';
const HOLD = 'aaaaaaaa-0000-4000-8000-000000000002';
const SHIP = 'aaaaaaaa-0000-4000-8000-000000000001';
const AGAIN = 'cccccccc-0000-4000-8000-000000000001';
const DONE = 'cccccccc-0000-4000-8000-000000000002';
const W = '00000000-0000-4000-8000-00000000aaaa';

function step(id: string, name: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name, prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null, answer: string | null = null) => ({ id, from_step_id: from, to_step_id: to, answer_id: answer }) as WorkflowStepLink;
const score: OutputField = { name: 'score', label: 'Score', type: 'number', description: 'Out of ten', answer_id: PASS, variable: true };
const reason: OutputField = { name: 'reason', label: 'Reason', type: 'text', description: '', answer_id: FAIL };

/**
 * Plan (answers Ship and Hold, Hold ending the run), Review (answers Pass and Fail, a promoted field on Pass and one on
 * Fail, a skill, Fail looping back to Plan), Ship (answers Again, back to Review, and Done).
 */
function graph() {
	return {
		steps: [
			step('a', 'Plan', 0, { answers: [{ id: SHIP, label: 'Ship', condition: '' }, { id: HOLD, label: 'Hold', condition: '' }] }),
			step('b', 'Review', 1, {
				prompt: 'Check {{steps.plan.output}}',
				skill: 'review',
				answers: [{ id: PASS, label: 'Pass', condition: 'looks good' }, { id: FAIL, label: 'Fail', condition: '' }],
				output_fields: [score, reason]
			}),
			step('c', 'Ship', 2, { answers: [{ id: AGAIN, label: 'Again', condition: '' }, { id: DONE, label: 'Done', condition: '' }] })
		],
		links: [link('l1', 'a', 'b'), link('l2', 'a', null, HOLD), link('l3', 'b', 'c'), link('l4', 'b', 'a', FAIL), link('l5', 'c', 'b', AGAIN)]
	};
}

type Server = ReturnType<typeof workflowStepsServer>;
type State = { flow: Flow; ids: Ids; saved: Saved };
function open(server: Server): State {
	const saved = server.state() as Saved;
	const { flow, ids, editable, reasons } = fromServer(saved.steps, saved.links);
	expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
	return { flow, ids, saved };
}
function edit(st: State, next: Flow) {
	goneRecords(next, st.saved, st.ids);
	st.flow = next;
	forgetGone(next, st.ids);
}
const plan = (st: State): Op[] => {
	const p = planSave(st.flow, st.saved, st.ids);
	if ('problem' in p) throw new Error(p.problem);
	return p.ops;
};
/** Saves, then checks a second save writes nothing and a reload draws the same kinds and titles, saving nothing. */
async function saveAndReload(server: Server, st: State): Promise<Op[]> {
	const ops = plan(st);
	await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups);
	st.flow = markSaved(st.flow, st.ids);
	expect(plan(st)).toEqual([]);
	const back = server.state() as Saved;
	const again = fromServer(back.steps, back.links);
	expect({ editable: again.editable, reasons: again.reasons }).toEqual({ editable: true, reasons: [] });
	const kinds = (f: Flow) => stepsOf(f).map((s) => [s.title, s.kind ?? 'prompt', s.outcomes.map((o) => o.label)]);
	expect(kinds(again.flow)).toEqual(kinds(st.flow));
	expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	return ops;
}
const linkNames = (server: Server) => {
	const { steps, links } = server.state();
	const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
	const answer = (l: WorkflowStepLink) => (l.answer_id ? ` (${steps.find((s) => s.id === l.from_step_id)!.answers!.find((a) => a.id === l.answer_id)!.label})` : '');
	return links.map((l) => `${name(l.from_step_id)}${answer(l)} > ${name(l.to_step_id)}`).sort();
};
const review = (server: Server) => server.state().steps.find((s) => s.name === 'Review')!;
const LINKS = ['Plan (Hold) > End', 'Plan > Review', 'Review (Fail) > Plan', 'Review > Ship', 'Ship (Again) > Review'];

describe('planSave: switching a step’s type (IMM-3252)', () => {
	it('writes create, retire first, links, then the remove, and keeps every link through each direction', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		expect(linkNames(server)).toEqual(LINKS);
		const ids: string[] = [review(server).id];
		const chain: CardKind[] = ['approval', 'workflow', 'prompt', 'workflow', 'approval', 'prompt'];
		for (const kind of chain) {
			edit(st, switchKind(st.flow, 'b', kind));
			const ops = await saveAndReload(server, st);
			const order = ops.map((o) => o.op);
			// The old step goes last but for the moves: after its replacement is made and the links moved to it.
			const remove = order.lastIndexOf('remove');
			expect(order.indexOf('create')).toBeLessThan(remove);
			expect(order.lastIndexOf('link')).toBeLessThan(remove);
			expect(ops.filter((o) => o.op === 'remove')).toEqual([{ op: 'remove', serverId: ids.at(-1) }]);
			const now = review(server);
			expect(now.kind).toBe(kind === 'workflow' ? 'sub_workflow' : kind);
			expect(ids).not.toContain(now.id);
			ids.push(now.id);
			// The same editor id, mapped onto the new server step.
			expect(st.ids.steps.get('b')).toBe(now.id);
			expect(server.state().steps.map((s) => [s.name, s.position])).toEqual([['Plan', 0], ['Review', 1], ['Ship', 2]]);
			expect(linkNames(server), `after the switch to ${kind}`).toEqual(LINKS);
			expect(now.answers!.map((a) => a.label)).toEqual(['Pass', 'Fail']);
			// A condition set in the classic editor goes with its answer.
			expect(now.answers![0].condition).toBe('looks good');
		}
	});

	it('prompt to approval keeps the message, answers and fields (shared, the variable too) and drops the skill', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		const ops = await saveAndReload(server, st);
		// The old step gives up its name and its variable before the new one takes both.
		const { variable: _variable, ...plainScore } = score;
		expect(ops[0]).toEqual({ op: 'retire', serverId: 'b', body: { name: 'Replaced: Review', output_fields: [plainScore, reason] } });
		expect(review(server)).toMatchObject({ kind: 'approval', prompt: 'Check {{steps.plan.output}}' });
		expect([review(server).skill ?? '', review(server).show_outputs ?? []]).toEqual(['', []]);
		expect(review(server).output_fields!.map((f) => [f.name, f.type, f.answer_id ?? null, f.variable ?? false, f.description])).toEqual([
			['score', 'number', null, true, 'Out of ten'],
			['reason', 'text', null, false, '']
		]);
	});

	it('approval to workflow drops the message, fields and shown outputs; workflow to prompt drops the call and mapping', async () => {
		const gate = step('b', 'Review', 1, {
			kind: 'approval',
			prompt: 'Ship it?',
			show_outputs: ['steps.plan.output'],
			answers: [{ id: PASS, label: 'Pass', condition: '' }, { id: FAIL, label: 'Fail', condition: '' }],
			output_fields: [{ name: 'note', label: 'Note', type: 'text', description: '' }]
		});
		const g = graph();
		const server = workflowStepsServer([g.steps[0], gate, g.steps[2]], g.links, [], { workflows: [W] });
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'workflow'));
		await saveAndReload(server, st);
		expect(review(server)).toMatchObject({ kind: 'sub_workflow', prompt: '', output_fields: [], call_workflow_id: null });
		expect(review(server).show_outputs ?? []).toEqual([]);
		expect(linkNames(server)).toEqual(LINKS);
		// A callee picked, then back to a prompt step: the call and mapping go, the answers stay.
		edit(st, updateStep(st.flow, 'b', { callWorkflowId: W, inputMap: { issue: '{{steps.plan.output}}' } }));
		await saveAndReload(server, st);
		edit(st, switchKind(st.flow, 'b', 'prompt'));
		await saveAndReload(server, st);
		expect(review(server)).toMatchObject({ kind: 'prompt', prompt: '', call_workflow_id: null, input_map: {}, output_fields: [] });
		expect(review(server).answers!.map((a) => a.label)).toEqual(['Pass', 'Fail']);
		expect(linkNames(server)).toEqual(LINKS);
	});

	it('approval to prompt puts the gate’s fields on its first answer; a prompt step with no answers becomes a gate with Approve and Request changes', async () => {
		const gate = step('b', 'Review', 1, {
			kind: 'approval',
			prompt: 'Ship it?',
			answers: [{ id: PASS, label: 'Pass', condition: '' }, { id: FAIL, label: 'Fail', condition: '' }],
			output_fields: [{ name: 'note', label: 'Note', type: 'text', description: '' }]
		});
		const server = workflowStepsServer([step('a', 'Plan', 0), gate], [link('l1', 'a', 'b')]);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'prompt'));
		await saveAndReload(server, st);
		const b = review(server);
		expect(b).toMatchObject({ kind: 'prompt', prompt: 'Ship it?' });
		expect(b.output_fields!.map((f) => [f.name, b.answers!.find((a) => a.id === f.answer_id)?.label])).toEqual([['note', 'Pass']]);

		const plain = workflowStepsServer([step('a', 'Plan', 0), step('b', 'Review', 1, { output_fields: [{ name: 'note', label: 'Note', type: 'text', description: '' }] })], [link('l1', 'a', 'b')]);
		const st2 = open(plain);
		edit(st2, switchKind(st2.flow, 'b', 'approval'));
		await saveAndReload(plain, st2);
		expect(review(plain)).toMatchObject({ kind: 'approval', prompt: 'do b' });
		expect(review(plain).answers!.map((a) => a.label)).toEqual(['Approve', 'Request changes']);
		expect(review(plain).output_fields!.map((f) => [f.name, f.answer_id ?? null])).toEqual([['note', null]]);
	});

	it('in a for-each body: the replacement is made in the body, keeps its yield and its links there', async () => {
		const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
		const server = workflowStepsServer(
			[
				step('a', 'Find', 0, { output_fields: [items] }),
				step('fe', 'For each', 1, { kind: 'for_each', prompt: '', list_path: 'steps.find.output.items', concurrency: 1, call_workflow_id: null, input_map: {} }),
				step('b', 'Review', 2, { parent_step_id: 'fe', yield: true }),
				step('c', 'Ship', 3, { parent_step_id: 'fe' })
			],
			[link('l1', 'a', 'fe'), link('l2', 'b', 'c')]
		);
		const st = open(server);
		edit(st, switchKind(st.flow, 'b', 'approval'));
		await saveAndReload(server, st);
		const b = review(server);
		expect(b).toMatchObject({ kind: 'approval', parent_step_id: 'fe', yield: true, position: 2 });
		expect(linkNames(server)).toEqual(['Find > For each', 'Review > Ship']);
	});

	it('in a parallel group: the replacement joins the group, the split and the join', async () => {
		const groups: WorkflowGroup[] = [{ id: 'g1', label: 'Group 1' } as WorkflowGroup];
		const server = workflowStepsServer(
			[step('a', 'Plan', 0), step('b', 'Review', 1, { group_id: 'g1' }), step('d', 'Test', 2, { group_id: 'g1' }), step('j', 'Join: Group 1', 3, { kind: 'join', prompt: '' }), step('c', 'Ship', 4)],
			[link('l1', 'a', 'b'), link('l2', 'a', 'd'), link('l3', 'b', 'j'), link('l4', 'd', 'j'), link('l5', 'j', 'c')],
			groups
		);
		const st = open(server);
		const before = linkNames(server);
		edit(st, switchKind(st.flow, 'b', 'workflow'));
		const ops = await saveAndReload(server, st);
		// The split's link to the old step goes before the new one's is added: never both in one output.
		const unlink = ops.findIndex((o) => o.op === 'unlink');
		expect(unlink).toBeGreaterThanOrEqual(0);
		expect(unlink).toBeLessThan(ops.findIndex((o) => o.op === 'link' && o.stepId === 'a' && o.to === 'b'));
		expect(linkNames(server)).toEqual(before);
		expect(review(server)).toMatchObject({ kind: 'sub_workflow', group_id: 'g1', position: 1 });
	});

	it('in a split of ten: switching one branch stays within ten links an output', async () => {
		const groups: WorkflowGroup[] = [{ id: 'g1', label: 'Group 1' } as WorkflowGroup];
		const branches = Array.from({ length: 10 }, (_, i) => step(`b${i}`, i === 0 ? 'Review' : `Branch ${i}`, i + 1, { group_id: 'g1' }));
		const server = workflowStepsServer(
			[step('a', 'Plan', 0), ...branches, step('j', 'Join: Group 1', 11, { kind: 'join', prompt: '' }), step('c', 'Ship', 12)],
			[...branches.map((b, i) => link(`s${i}`, 'a', b.id)), ...branches.map((b, i) => link(`e${i}`, b.id, 'j')), link('l', 'j', 'c')],
			groups
		);
		const st = open(server);
		const before = linkNames(server);
		edit(st, switchKind(st.flow, 'b0', 'workflow'));
		// The fake server refuses an eleventh link on Plan's output, so the save landing is the check.
		await saveAndReload(server, st);
		expect(linkNames(server)).toEqual(before);
		expect(server.state().links.filter((l) => l.from_step_id === 'a')).toHaveLength(10);
		expect(review(server)).toMatchObject({ kind: 'sub_workflow', group_id: 'g1', position: 1 });
	});

	it('undo of a switch to Workflow brings the prompt step back with its fields’ descriptions', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		const st = open(server);
		const before = st.flow;
		edit(st, switchKind(st.flow, 'b', 'workflow'));
		await saveAndReload(server, st);
		expect(review(server)).toMatchObject({ kind: 'sub_workflow', output_fields: [] });
		// Undo: the state before the switch, shown and saved as the editor does.
		edit(st, before);
		await saveAndReload(server, st);
		expect(review(server).kind).toBe('prompt');
		expect(review(server).output_fields!.map((f) => [f.name, f.description])).toEqual([
			['score', 'Out of ten'],
			['reason', '']
		]);
		expect(linkNames(server)).toEqual(LINKS);
	});

	it('a failure after any write, then a retry, loses nothing: the old step goes only once the links have moved', async () => {
		const count = (() => {
			const server = workflowStepsServer(graph().steps, graph().links);
			const st = open(server);
			edit(st, switchKind(st.flow, 'b', 'approval'));
			return plan(st).length;
		})();
		expect(count).toBeGreaterThan(4);
		for (let i = 0; i < count; i++) {
			const server = workflowStepsServer(graph().steps, graph().links);
			const st = open(server);
			edit(st, switchKind(st.flow, 'b', 'approval'));
			const ops = plan(st);
			await applyPlan(ops.slice(0, i), st.saved, st.ids, server.steps, server.links);
			server.failNext();
			await expect(applyPlan(ops.slice(i), st.saved, st.ids, server.steps, server.links)).rejects.toThrow();
			// Whatever landed, every step that led to Review still leads to a Review (the old or the new).
			const leadsTo = (from: string, answer: string | null) =>
				server
					.state()
					.links.filter((l) => l.from_step_id === from && l.answer_id === answer)
					.map((l) => server.state().steps.find((s) => s.id === l.to_step_id)?.name ?? 'End');
			expect(leadsTo('a', null).some((n) => n === 'Review' || n.startsWith('Replaced: Review')), `after ${i} writes`).toBe(true);
			// The retry plans what is left from the editor's state and the server's.
			await saveAndReload(server, st);
			expect(linkNames(server), `retry after ${i} writes`).toEqual(LINKS);
			expect(server.state().steps.map((s) => [s.name, s.kind])).toEqual([['Plan', 'prompt'], ['Review', 'approval'], ['Ship', 'prompt']]);
			expect(review(server).output_fields!.map((f) => [f.name, f.variable ?? false])).toEqual([['score', true], ['reason', false]]);
			expect(st.ids.retired?.size ?? 0).toBe(0);
		}
	});

	it('the fake server holds the rules a switch relies on: a kind is fixed, and a remove takes the step’s links with it', async () => {
		const server = workflowStepsServer(graph().steps, graph().links);
		await expect(server.steps.patch('b', { kind: 'approval' })).rejects.toMatchObject({ status: 422 });
		await expect(server.steps.create({ name: 'review', kind: 'approval', answers: [{ label: 'Ok' }] })).rejects.toMatchObject({ status: 409 });
		await expect(server.steps.create({ name: 'Other', kind: 'sub_workflow', output_fields: [reason] })).rejects.toMatchObject({ status: 422 });
		await server.steps.remove('b');
		expect(linkNames(server)).toEqual(['Plan (Hold) > End']);
	});
});
