import { describe, it, expect } from 'vitest';
import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { addApproval, addRepeat, addStep, canRouteAny, deleteStep, fixTargets, GATE_ANSWERS, isGate, moveStep, newField, newOutcome, setThen, showOutputProblem, steps, updateStep, type Flow, type StepNode } from './flow';
import { branches, routeKey } from './branches';
import { applyPlan, forgetGone, fromServer, goneRecords, planSave, type Ids, type Op, type Saved } from './serverFlow';
import { stepValues } from './prompts';

// IMM-3230: approval gates in the new editor: the model, the plan that saves them, and the round trip through the fake server.

type Server = ReturnType<typeof workflowStepsServer>;

const APPROVE = 'aaaaaaaa-0000-4000-8000-000000000001';
const CHANGES = 'aaaaaaaa-0000-4000-8000-000000000002';

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], ...extra } as WorkflowStep;
}
function link(id: string, from: string, to: string | null, answer: string | null = null): WorkflowStepLink {
	return { id, from_step_id: from, to_step_id: to, answer_id: answer } as WorkflowStepLink;
}
const field = (name: string, label: string, type: OutputField['type'] = 'text'): OutputField => ({ name, label, type, description: '' });

/** Build, then a gate Sign off with Approve and Request changes, a note field and one shown output. */
const gate = (extra: Partial<WorkflowStep> = {}) =>
	step('g', 1, {
		name: 'Sign off',
		kind: 'approval',
		prompt: 'Ship {{steps.build.output.url}}?',
		answers: [
			{ id: APPROVE, label: 'Approve', condition: '' },
			{ id: CHANGES, label: 'Request changes', condition: '' }
		],
		output_fields: [field('note', 'Note')],
		show_outputs: ['steps.build.output.url'],
		...extra
	});
const build = () => step('build', 0, { name: 'Build', output_fields: [field('url', 'URL')] });

const opsOf = (flow: Flow, saved: Saved, ids: Ids, restore?: Map<string, WorkflowStep>): Op[] => {
	const plan = planSave(flow, saved, ids, restore);
	if ('problem' in plan) throw new Error(plan.problem);
	return plan.ops;
};
const problemOf = (flow: Flow, saved: Saved, ids: Ids) => {
	const plan = planSave(flow, saved, ids);
	return 'problem' in plan ? plan.problem : null;
};

/** Loads what the fake server holds, as the page does. */
function reload(server: Server) {
	const saved = server.state() as Saved;
	return { ...fromServer(saved.steps, saved.links), saved };
}

/** Saves the flow to the fake server, checks the next plan is empty, and returns the ops. */
async function save(flow: Flow, saved: Saved, ids: Ids, server: Server, restore?: Map<string, WorkflowStep>) {
	const ops = opsOf(flow, saved, ids, restore);
	await applyPlan(ops, saved, ids, server.steps, server.links, undefined, server.groups);
	expect(opsOf(flow, saved, ids)).toEqual([]);
	return ops;
}

const gateOf = (flow: Flow) => steps(flow).find(isGate)!;
/** A gate as the person sees it: title, message, answers, fields and shown outputs. */
const seen = (s: StepNode) => ({ title: s.title, message: s.prompt, answers: s.outcomes.map((o) => o.label), fields: (s.gateFields ?? []).map((f) => [f.label, f.type]), shows: s.showOutputs });

describe('the gate in the model (IMM-3230)', () => {
	it('adds a gate at the end titled Approval, then Approval 2, with Approve and Request changes and nothing shown', () => {
		const one = addApproval(addStep({ rows: [] }));
		const two = addApproval(one);
		const added = steps(two).filter(isGate);
		expect(added.map((s) => s.title)).toEqual(['Approval', 'Approval 2']);
		expect(added[0]).toMatchObject({ kind: 'approval', prompt: '', showOutputs: [], gateFields: [] });
		expect(added[0].outcomes.map((o) => o.label)).toEqual(GATE_ANSWERS);
		expect(added[0].outcomes.every((o) => o.fields.length === 0)).toBe(true);
		expect(two.rows.length).toBe(3);
	});

	it('checks a shown output as the server does: an earlier output or a field of it, at most 10, none twice', () => {
		expect(showOutputProblem([], 'steps.build.output')).toBeNull();
		expect(showOutputProblem([], ' steps.build.output.url ')).toBeNull();
		expect(showOutputProblem([], 'steps.build.output.items.0')).toBeNull();
		expect(showOutputProblem([], '')).toMatch(/Pick or type/);
		expect(showOutputProblem([], 'steps.build.answer')).toMatch(/earlier output/);
		expect(showOutputProblem([], '{{steps.build.output}}')).toMatch(/earlier output/);
		// IMM-3234: a variable's bare name is one too (IMM-3233, cleanShowOutputs); a reserved name is not.
		expect(showOutputProblem([], 'issue')).toBeNull();
		expect(showOutputProblem([], 'item')).toMatch(/earlier output/);
		expect(showOutputProblem([], 'Issue')).toMatch(/earlier output/);
		expect(showOutputProblem(['steps.build.output'], 'steps.build.output')).toMatch(/already/);
		const ten = Array.from({ length: 10 }, (_, i) => `steps.s${i}.output`);
		expect(showOutputProblem(ten, 'steps.x.output')).toMatch(/at most 10/);
	});

	it('offers a gate’s shared fields to the steps after it', () => {
		const flow = updateStep(addStep(addApproval({ rows: [] })), 'step-1', { gateFields: [{ id: 'f1', label: 'Note', type: 'text' }] });
		const paths = stepValues(flow, 'step-2', []).map((v) => v.path);
		expect(paths).toContain('steps.approval.output.note');
	});
});

describe('loading gates (IMM-3230)', () => {
	it('loads a gate as an editable card with its message, answers, shared fields and shown outputs', () => {
		const { flow, ids, editable } = fromServer([build(), gate()], [link('l1', 'build', 'g')]);
		expect(editable).toBe(true);
		const g = gateOf(flow);
		expect(seen(g)).toEqual({ title: 'Sign off', message: 'Ship {{steps.build.output.url}}?', answers: ['Approve', 'Request changes'], fields: [['Note', 'text']], shows: ['steps.build.output.url'] });
		expect(g.outcomes.every((o) => o.saved && o.fields.length === 0)).toBe(true);
		expect(g.outcomes.map((o) => ids.answers.get(o.id))).toEqual([APPROVE, CHANGES]);
	});

	it('loads a gate inside a sequential group and as the last step of a Repeat whose Request changes goes round', () => {
		const G = 'bbbbbbbb-0000-4000-8000-000000000001';
		const grouped = fromServer([step('a', 0, { group_id: G }), gate({ position: 1, group_id: G }), step('c', 2)], [link('l1', 'a', 'g'), link('l2', 'g', 'c')]);
		expect(grouped.editable).toBe(true);
		expect(grouped.flow.rows[0].steps.map((s) => s.title)).toEqual(['A', 'Sign off']);

		// Build, then Sign off back to Build on Any; Approve leaves the loop for End.
		const looped = fromServer([build(), gate()], [link('l1', 'build', 'g'), link('l2', 'g', 'build'), link('l3', 'g', null, APPROVE)]);
		expect(looped.editable).toBe(true);
		const row = looped.flow.rows[0];
		expect(row.repeat?.untilOutcomeId).toBe(`saved-answer-${APPROVE}`);
		expect(row.steps.map((s) => s.title)).toEqual(['Build', 'Sign off']);
	});

	it('loads a classic gate whose answers each link as targets: Approve on, Request changes back to an earlier step (IMM-3237)', () => {
		// IMM-3230: no Repeat (that goes round on the last step's Any link). IMM-3237: a per-answer loop on the gate.
		const all = [build(), gate(), step('ship', 2, { name: 'Ship' })];
		const links = [link('l1', 'build', 'g'), link('l2', 'g', 'ship', APPROVE), link('l3', 'g', 'build', CHANGES)];
		const classic = fromServer(all, links);
		expect(classic.editable).toBe(true);
		expect(steps(classic.flow).map((s) => s.title)).toEqual(['Build', 'Sign off', 'Ship']);
		const g = steps(classic.flow)[1];
		// Its Any is unlinked with Ship after it, so it ends; Approve goes to Ship, the next row.
		expect(g.then).toBe('end');
		expect(g.outcomes.map((o) => o.then)).toEqual([undefined, { loop: 'build' }]);
		expect(planSave(classic.flow, { steps: all, links }, classic.ids)).toEqual({ ops: [] });
	});

	it('keeps a gate’s stored Any exit without offering it an Any route, and saves nothing back (IMM-3250)', () => {
		const all = [build(), gate(), step('ship', 2, { name: 'Ship' })];
		const links = [link('l1', 'build', 'g'), link('l2', 'g', 'ship', APPROVE), link('l3', 'g', 'build', CHANGES), link('l4', 'g', 'build')];
		const loaded = fromServer(all, links);
		expect(loaded.editable).toBe(true);
		expect(steps(loaded.flow)[1].then).toEqual({ loop: 'build' });
		// The server offers a gate no Any, so the editor draws no route or node for it, and a pick is refused.
		expect(canRouteAny(loaded.flow, 'g')).toBe(false);
		expect(branches(loaded.flow).some((b) => b.key === routeKey('g', null))).toBe(false);
		expect(setThen(loaded.flow, 'g', null, 'end')).toBe(loaded.flow);
		// Loaded and saved with no edit: nothing to save; an edit's target check keeps the stored exit as it is.
		expect(planSave(loaded.flow, { steps: all, links }, loaded.ids)).toEqual({ ops: [] });
		expect(fixTargets(loaded.flow)).toBe(loaded.flow);
	});

	it('still loads read-only a gate field that names an answer (the server refuses one; a hand-edited row is not the editor’s)', () => {
		const odd = gate({ output_fields: [{ ...field('note', 'Note'), answer_id: APPROVE }] });
		expect(fromServer([build(), odd], [link('l1', 'build', 'g')]).editable).toBe(false);
	});
});

describe('saving gates (IMM-3230)', () => {
	it('creates a new gate in one write with its kind, message, answers, fields and shown outputs, and loads it back the same', async () => {
		const server = workflowStepsServer([build()]);
		const { flow: start, ids, saved } = reload(server);
		let flow = addApproval(start);
		const id = gateOf(flow).id;
		flow = updateStep(flow, id, { prompt: 'Ship {{steps.build.output.url}}?', showOutputs: ['steps.build.output.url'], gateFields: [{ ...newField(), label: 'Note' }] });
		const ops = await save(flow, saved, ids, server);
		const create = ops.find((o) => o.op === 'create')!;
		expect(create).toMatchObject({
			op: 'create',
			body: { name: 'Approval', kind: 'approval', prompt: 'Ship {{steps.build.output.url}}?', answers: [{ label: 'Approve' }, { label: 'Request changes' }], output_fields: [{ name: 'note', label: 'Note', type: 'text' }], show_outputs: ['steps.build.output.url'] }
		});
		// Its answers' ids are known at once, so a later edit patches them by id.
		const held = server.state().steps.find((s) => s.kind === 'approval')!;
		expect(gateOf(flow).outcomes.map((o) => ids.answers.get(o.id))).toEqual(held.answers!.map((a) => a.id));
		expect(seen(gateOf(reload(server).flow))).toEqual(seen(gateOf(flow)));
	});

	it('patches only what changed: message, an answer renamed, one added and one removed, a field, the shown outputs', async () => {
		const server = workflowStepsServer([build(), gate()], [link('l1', 'build', 'g')]);
		const { flow: start, ids, saved } = reload(server);
		const g = gateOf(start);
		const [approve] = g.outcomes;
		let flow = updateStep(start, g.id, {
			prompt: 'Ship it?',
			outcomes: [{ ...approve, label: 'Ship' }, newOutcome('Hold')],
			gateFields: [...g.gateFields!, { ...newField(), label: 'Risk', type: 'number' }],
			showOutputs: ['steps.build.output']
		});
		const ops = await save(flow, saved, ids, server);
		expect(ops).toEqual([
			expect.objectContaining({
				op: 'patch',
				body: {
					prompt: 'Ship it?',
					answers: [{ id: APPROVE, label: 'Ship' }, { label: 'Hold' }],
					output_fields: [expect.objectContaining({ name: 'note' }), expect.objectContaining({ name: 'risk', type: 'number' })],
					show_outputs: ['steps.build.output']
				}
			})
		]);
		const held = server.state().steps.find((s) => s.id === 'g')!;
		expect(held.answers!.map((a) => a.label)).toEqual(['Ship', 'Hold']);
		expect(held.answers![0].id).toBe(APPROVE);
		flow = reload(server).flow;
		expect(seen(gateOf(flow))).toEqual({ title: 'Sign off', message: 'Ship it?', answers: ['Ship', 'Hold'], fields: [['Note', 'text'], ['Risk', 'number']], shows: ['steps.build.output'] });
	});

	it('removes a deleted gate', async () => {
		const server = workflowStepsServer([build(), gate()], [link('l1', 'build', 'g')]);
		const { flow, ids, saved } = reload(server);
		const next = deleteStep(flow, 'g');
		forgetGone(next, ids);
		expect(await save(next, saved, ids, server)).toEqual([{ op: 'remove', serverId: 'g' }]);
		expect(server.state().steps.map((s) => s.name)).toEqual(['Build']);
	});

	it('re-creates a gate brought back by undo with its answers’ conditions', async () => {
		const server = workflowStepsServer([build(), gate({ answers: [{ id: APPROVE, label: 'Approve', condition: 'output.ok' }] })], [link('l1', 'build', 'g')]);
		const { flow, ids, saved } = reload(server);
		const gone = deleteStep(flow, 'g');
		const kept = goneRecords(gone, saved, ids);
		forgetGone(gone, ids);
		await save(gone, saved, ids, server);
		// Undo: the old flow again, with the deleted record to restore from.
		const ops = await save(flow, saved, ids, server, kept);
		expect(ops.find((o) => o.op === 'create')).toMatchObject({ body: { kind: 'approval', answers: [{ label: 'Approve', condition: 'output.ok' }] } });
	});

	it('saves a Repeat whose last step is a gate: Request changes goes round, Approve leaves', async () => {
		const server = workflowStepsServer([build()]);
		const { flow: start, ids, saved } = reload(server);
		// Build alone in a Repeat, then the gate dropped after it: its first answer, Approve, is the until.
		let flow = addApproval(addRepeat(start, 'build'));
		flow = moveStep(flow, gateOf(flow).id, { kind: 'beside', stepId: 'build', side: 'after' });
		expect(flow.rows.length).toBe(1);
		expect(flow.rows[0].repeat?.untilOutcomeId).toBe(gateOf(flow).outcomes[0].id);
		await save(flow, saved, ids, server);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(back.flow.rows[0].repeat).toBeDefined();
		expect(back.flow.rows[0].steps.map((s) => s.title)).toEqual(['Build', 'Approval']);
		expect((await server.links.list()).validation.warnings).toEqual([]);
	});

	it('knows a new gate’s answer ids by their order, not their lowercased labels', async () => {
		// IMM-3230: İ and i̇ are the same lowercased in JS but not in Go, so the server takes both.
		const server = workflowStepsServer([build()]);
		const { flow: start, ids, saved } = reload(server);
		const flow = addApproval(start);
		const g = gateOf(flow);
		const next = updateStep(flow, g.id, { outcomes: [newOutcome('İ'), newOutcome('i\u0307')] });
		const ops = opsOf(next, saved, ids);
		const stepsApi = {
			...server.steps,
			create: async (body: Parameters<Server['steps']['create']>[0]) =>
				({ ...step('new', 1), ...body, id: 'new', answers: body.answers!.map((a, i) => ({ id: `answer-${i}`, label: a.label.trim(), condition: '' })) }) as WorkflowStep
		};
		await applyPlan(ops.filter((o) => o.op === 'create'), saved, ids, stepsApi, server.links, undefined, server.groups);
		expect(gateOf(next).outcomes.map((o) => ids.answers.get(o.id))).toEqual(['answer-0', 'answer-1']);
	});

	it('saves a gate in a parallel group and loads the same group back', async () => {
		const server = workflowStepsServer([build(), step('c', 1, { name: 'Check' })], [link('l1', 'build', 'c')]);
		const { flow: start, ids, saved } = reload(server);
		let flow = addApproval(start);
		flow = moveStep(flow, gateOf(flow).id, { kind: 'beside', stepId: 'c', side: 'after' });
		await save(flow, saved, ids, server);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(back.flow.rows[1].steps.map((s) => s.title)).toEqual(['Check', 'Approval']);
		expect(seen(gateOf(back.flow)).answers).toEqual(GATE_ANSWERS);
	});

	describe('problems instead of a save', () => {
		const loaded = () => {
			const { flow, ids } = fromServer([build(), gate()], [link('l1', 'build', 'g')]);
			return { flow, ids, saved: { steps: [build(), gate()], links: [link('l1', 'build', 'g')] } as Saved };
		};

		it('a gate with no answer left', () => {
			const { flow, ids, saved } = loaded();
			expect(problemOf(updateStep(flow, 'g', { outcomes: [] }), saved, ids)).toMatch(/at least one answer/);
		});

		it('a field the comment would clash with', () => {
			const { flow, ids, saved } = loaded();
			expect(problemOf(updateStep(flow, 'g', { gateFields: [{ ...newField(), label: 'Comment' }] }), saved, ids)).toMatch(/comment/i);
		});

		it('more than 10 shown outputs, or one that is not an earlier output', () => {
			const { flow, ids, saved } = loaded();
			const eleven = Array.from({ length: 11 }, (_, i) => `steps.s${i}.output`);
			expect(problemOf(updateStep(flow, 'g', { showOutputs: eleven }), saved, ids)).toMatch(/at most 10/);
			expect(problemOf(updateStep(flow, 'g', { showOutputs: ['steps.build.answer'] }), saved, ids)).toMatch(/earlier output/);
		});

		it('a message that is not a template the server takes, in plain words', () => {
			const { flow, ids, saved } = loaded();
			expect(problemOf(updateStep(flow, 'g', { prompt: 'Ship {{Build URL}}?' }), saved, ids)).toBe(
				'The message of “Sign off” uses {{Build URL}}, which is not an input name (such as {{build_url}}) or a value of an earlier step. Fix it to save.'
			);
			expect(problemOf(updateStep(flow, 'g', { prompt: 'Ship {{steps.build.output.url?' }), saved, ids)).toBe('The message of “Sign off” has a {{ that is never closed. Close it with }} to save.');
			expect(problemOf(updateStep(flow, 'g', { prompt: 'Ship {{ }}?' }), saved, ids)).toMatch(/empty \{\{ \}\}/);
			expect(problemOf(updateStep(flow, 'g', { prompt: 'Ship {{steps.build}}?' }), saved, ids)).toMatch(/uses \{\{steps.build\}\}/);
			// The forms the server takes: an input, a step's value, item, item_index, item.<path>; plain text and spaces inside.
			expect(problemOf(updateStep(flow, 'g', { prompt: 'Ship {{ issue }} {{steps.build.output.url}} {{item}} {{item_index}} {{item.title}}?' }), saved, ids)).toBeNull();
		});

		it('a Repeat ending in a gate with no answer to stop on, in the gate’s words', () => {
			const { flow, ids, saved } = loaded();
			const row = flow.rows.find((r) => r.steps.some((s) => s.id === 'g'))!;
			const looped: Flow = { rows: flow.rows.map((r) => (r === row ? { ...r, repeat: { untilOutcomeId: null } } : r)) };
			expect(problemOf(looped, saved, ids)).toBe('Pick the answer of “Sign off” its Repeat stops on to save.');
			const none: Flow = { rows: looped.rows.map((r) => (r.steps.some((s) => s.id === 'g') ? { ...r, steps: r.steps.map((s) => ({ ...s, outcomes: [] })) } : r)) };
			expect(problemOf(none, saved, ids)).toBe('Give “Sign off” answers, so its Repeat knows when to stop, to save.');
		});

		it('an answer left unnamed, in the gate’s words', () => {
			const { flow, ids, saved } = loaded();
			expect(problemOf(updateStep(flow, 'g', { outcomes: [...gateOf(flow).outcomes, newOutcome('')] }), saved, ids)).toBe('Name every answer to save.');
		});
	});
});

describe('the fake server’s gate rules (IMM-3230)', () => {
	const refused = async (p: Promise<unknown>, detail: RegExp) => {
		const e = await p.then(
			() => null,
			(err: unknown) => err
		);
		expect(e).toBeInstanceOf(ApiError);
		expect((e as ApiError).status).toBe(422);
		expect((e as ApiError).problem?.detail ?? "").toMatch(detail);
	};

	it('refuses a gate with no answer, on create and on a patch that leaves none', async () => {
		const server = workflowStepsServer([gate({ position: 0 })]);
		await refused(server.steps.create({ name: 'Bare', kind: 'approval', prompt: 'ok?' }), /at least one answer/);
		await refused(server.steps.patch('g', { answers: [] }), /at least one answer/);
	});

	it('refuses a field called comment, and a field naming an answer', async () => {
		const server = workflowStepsServer([gate({ position: 0 })]);
		await refused(server.steps.create({ name: 'Two', kind: 'approval', answers: [{ label: 'Yes' }], output_fields: [field('comment', 'Comment')] }), /comment/);
		await refused(server.steps.patch('g', { output_fields: [{ ...field('note', 'Note'), answer_id: APPROVE }] }), /only a prompt step/);
	});

	it('refuses a message that is not a well-formed template, on create and on any later patch, in the server’s words', async () => {
		const server = workflowStepsServer([gate({ position: 0 })]);
		await refused(
			server.steps.create({ name: 'Two', kind: 'approval', prompt: 'See {{Build URL}}', answers: [{ label: 'Yes' }] }),
			/^prompt \(the gate's message\): \{\{Build URL\}\} is not an input name, steps.<step>.<path>, item, item.<path> or item_index$/
		);
		await refused(server.steps.patch('g', { prompt: 'See {{steps.build.output' }), /^prompt \(the gate's message\): a \{\{ is never closed$/);
		await refused(server.steps.patch('g', { prompt: 'See {{steps.build}}' }), /name what to read of the step, for example steps.build.answer$/);
		expect((await server.steps.patch('g', { prompt: 'See {{steps.build.output.url}}' })).prompt).toBe('See {{steps.build.output.url}}');
		// A prompt step's prompt is filled as written, not refused.
		expect((await server.steps.create({ name: 'Free', prompt: 'See {{Build URL}}' })).prompt).toBe('See {{Build URL}}');
	});

	it('takes show_outputs null on create as none, and refuses it on a patch', async () => {
		const server = workflowStepsServer([gate({ position: 0 })]);
		const made = await server.steps.create({ name: 'Two', kind: 'approval', answers: [{ label: 'Yes' }], show_outputs: null as unknown as string[] });
		expect(made.show_outputs).toEqual([]);
		await refused(server.steps.patch('g', { show_outputs: null as unknown as string[] }), /^show_outputs may be left out but not null$/);
	});

	it('takes at most 10 shown outputs, each an earlier output, and only on a gate', async () => {
		const server = workflowStepsServer([gate({ position: 0 }), step('p', 1)]);
		await refused(server.steps.patch('g', { show_outputs: Array.from({ length: 11 }, (_, i) => `steps.s${i}.output`) }), /at most 10/);
		await refused(server.steps.patch('g', { show_outputs: ['steps.build.answer'] }), /steps.<step>.output/);
		await refused(server.steps.patch('g', { show_outputs: ['steps.a.output', 'steps.a.output'] }), /twice/);
		await refused(server.steps.patch('p', { show_outputs: ['steps.a.output'] }), /no show_outputs/);
		const ten = Array.from({ length: 10 }, (_, i) => `steps.s${i}.output`);
		expect((await server.steps.patch('g', { show_outputs: ten })).show_outputs).toEqual(ten);
	});
});
