import { describe, it, expect } from 'vitest';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { addOutcome, addRepeat, bodyOf, deleteStep, fixTargets, moveStep, newOutcome, setThen, steps, thenChoices, updateStep, type Flow, type StepNode } from './flow';
import { pushHistory, redoHistory, undoHistory, type History } from './history';
import { applyPlan, fromServer, planSave, type Ids, type Op, type Saved } from './serverFlow';

// IMM-3237: route by answer. Per-outcome and per-answer targets in the model, loaded from per-answer links and saved
// with the fewest link writes, through the fake server.

type Server = ReturnType<typeof workflowStepsServer>;

const APPROVE = 'aaaaaaaa-0000-4000-8000-000000000001';
const CHANGES = 'aaaaaaaa-0000-4000-8000-000000000002';
const REJECT = 'aaaaaaaa-0000-4000-8000-000000000003';

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id[0].toUpperCase() + id.slice(1), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], ...extra } as WorkflowStep;
}
function link(id: string, from: string, to: string | null, answer: string | null = null): WorkflowStepLink {
	return { id, from_step_id: from, to_step_id: to, answer_id: answer } as WorkflowStepLink;
}
const answer = (id: string, label: string) => ({ id, label, condition: '' });
const gate = (id: string, position: number, answers = [answer(APPROVE, 'Approve'), answer(CHANGES, 'Request changes')], extra: Partial<WorkflowStep> = {}) =>
	step(id, position, { name: 'Sign off', kind: 'approval', prompt: 'Ship it?', answers, ...extra });

const opsOf = (flow: Flow, saved: Saved, ids: Ids): Op[] => {
	const plan = planSave(flow, saved, ids);
	if ('problem' in plan) throw new Error(plan.problem);
	return plan.ops;
};

/** Loads what the fake server holds, as the page does. */
function reload(server: Server) {
	const saved = server.state() as Saved;
	return { ...fromServer(saved.steps, saved.links), saved };
}

/** Saves to the fake server, then checks a reload is editable and a save with no edit writes nothing. */
async function save(flow: Flow, saved: Saved, ids: Ids, server: Server) {
	const ops = opsOf(flow, saved, ids);
	await applyPlan(ops, saved, ids, server.steps, server.links, undefined, server.groups);
	expect(opsOf(flow, saved, ids)).toEqual([]);
	const back = reload(server);
	expect(back.editable).toBe(true);
	expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
	return { ops, back };
}

/** Links as the server holds them: `from > to`, or `from [answer] > to` for an answer's own link. */
function held(server: Server) {
	const { steps: all, links } = server.state();
	const name = (id: string | null) => (id === null ? 'End' : all.find((s) => s.id === id)!.name);
	const label = (from: string, id: string | null) => (id === null ? '' : ` [${all.find((s) => s.id === from)!.answers!.find((a) => a.id === id)!.label}]`);
	return links.map((l) => `${name(l.from_step_id)}${label(l.from_step_id, l.answer_id)} > ${name(l.to_step_id)}`).sort();
}

const byTitle = (flow: Flow, title: string): StepNode => steps(flow).find((s) => s.title === title)!;
/** Each named outcome's label and target. */
const routes = (s: StepNode) => s.outcomes.filter((o) => o.label !== null).map((o) => [o.label, o.then ?? 'next']);
const outcome = (s: StepNode, label: string) => s.outcomes.find((o) => o.label === label)!;

/** Plan, then Sign off: Approve on to Ship (by Any), Request changes back to Plan. */
const classic = () => ({
	steps: [step('plan', 0), gate('g', 1), step('ship', 2)],
	links: [link('l1', 'plan', 'g'), link('l2', 'g', 'ship'), link('l3', 'g', 'plan', CHANGES)]
});

describe('fromServer: per-answer links as targets (IMM-3237)', () => {
	it('loads a gate whose Approve goes on and Request changes goes back as a per-answer loop, not a Repeat', () => {
		const { steps: all, links } = classic();
		const { flow, ids, editable } = fromServer(all, links);
		expect(editable).toBe(true);
		expect(flow.rows.every((r) => !r.repeat)).toBe(true);
		expect(routes(byTitle(flow, 'Sign off'))).toEqual([
			['Approve', 'next'],
			['Request changes', { loop: 'plan' }]
		]);
		expect(planSave(flow, { steps: all, links }, ids)).toEqual({ ops: [] });
	});

	it('loads Reject to End', () => {
		const all = [step('plan', 0), gate('g', 1, [answer(APPROVE, 'Approve'), answer(REJECT, 'Reject')]), step('ship', 2)];
		const links = [link('l1', 'plan', 'g'), link('l2', 'g', 'ship'), link('l3', 'g', null, REJECT)];
		const { flow, ids, editable } = fromServer(all, links);
		expect(editable).toBe(true);
		expect(routes(byTitle(flow, 'Sign off'))).toEqual([
			['Approve', 'next'],
			['Reject', 'end']
		]);
		expect(planSave(flow, { steps: all, links }, ids)).toEqual({ ops: [] });
	});

	it('loads three answers to three steps, each of which ends the run, with no Any links at all', () => {
		const answers = [answer('a1', 'Small'), answer('a2', 'Medium'), answer('a3', 'Large')];
		const all = [gate('g', 0, answers), step('x', 1), step('y', 2), step('z', 3)];
		const links = [link('l1', 'g', 'x', 'a1'), link('l2', 'g', 'y', 'a2'), link('l3', 'g', 'z', 'a3')];
		const { flow, ids, editable } = fromServer(all, links);
		expect(editable).toBe(true);
		expect(steps(flow).map((s) => s.title)).toEqual(['Sign off', 'X', 'Y', 'Z']);
		expect(routes(byTitle(flow, 'Sign off'))).toEqual([
			['Small', 'next'],
			['Medium', { step: 'y' }],
			['Large', { step: 'z' }]
		]);
		// Each step's own output ends the run (unlinked, with rows after it); the last row's does by itself.
		expect(steps(flow).map((s) => s.then)).toEqual(['end', 'end', 'end', undefined]);
		expect(planSave(flow, { steps: all, links }, ids)).toEqual({ ops: [] });
	});

	it('routes a prompt step’s outcomes: Retry back to the step itself, Done on', () => {
		const all = [
			step('a', 0, { answers: [answer('ok', 'Done'), answer('re', 'Retry')], output_fields: [{ name: 'why', label: 'Why', type: 'text', description: '', answer_id: 're' }] }),
			step('b', 1)
		];
		const links = [link('l1', 'a', 'b'), link('l2', 'a', 'a', 're')];
		const { flow, ids, editable } = fromServer(all, links);
		expect(editable).toBe(true);
		expect(routes(byTitle(flow, 'A'))).toEqual([
			['Done', 'next'],
			['Retry', { loop: 'a' }]
		]);
		expect(planSave(flow, { steps: all, links }, ids)).toEqual({ ops: [] });
	});

	it('routes a Workflow step’s answers', () => {
		const all = [step('a', 0, { name: 'Call', kind: 'sub_workflow', prompt: '', call_workflow_id: 'w', input_map: {}, answers: [answer('y', 'Yes'), answer('n', 'No')] }), step('b', 1)];
		const links = [link('l1', 'a', 'b'), link('l2', 'a', null, 'n')];
		const { flow, ids, editable } = fromServer(all, links);
		expect(editable).toBe(true);
		expect(routes(byTitle(flow, 'Call'))).toEqual([
			['Yes', 'next'],
			['No', 'end']
		]);
		expect(planSave(flow, { steps: all, links }, ids)).toEqual({ ops: [] });
	});

	it('routes answers inside a for-each body, within the body', () => {
		const items = { name: 'items', label: 'Items', type: 'text_list' as const, description: '' };
		const inBody = { parent_step_id: 'fe' };
		const all = [
			step('a', 0, { output_fields: [items] }),
			step('fe', 1, { name: 'For each', kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 1 }),
			step('b', 2, inBody),
			gate('g', 3, undefined, inBody),
			step('z', 4)
		];
		const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'z'), link('l3', 'b', 'g'), link('l4', 'g', 'b', CHANGES)];
		const { flow, ids, editable } = fromServer(all, links);
		expect(editable).toBe(true);
		const body = bodyOf(flow.rows[1].forEach!);
		expect(routes(body[1].steps[0])).toEqual([
			['Approve', 'next'],
			['Request changes', { loop: 'b' }]
		]);
		expect(thenChoices(flow, 'g').map((c) => c.label)).toEqual(['Next', 'Item done', 'Back to B', 'Back to Sign off']);
		expect(planSave(flow, { steps: all, links }, ids)).toEqual({ ops: [] });
	});

	it('keeps an answer that splits to several steps read-only, saying why', () => {
		const all = [gate('g', 0, [answer(APPROVE, 'Approve')]), step('x', 1), step('y', 2)];
		const links = [link('l1', 'g', 'x'), link('l2', 'x', 'y'), link('l3', 'g', 'x', APPROVE), link('l4', 'g', 'y', APPROVE)];
		const { editable, reasons } = fromServer(all, links);
		expect(editable).toBe(false);
		expect(reasons).toEqual(['“Sign off” sends its answer “Approve” to several steps at once, which the new editor can\'t show yet.']);
	});

	it('still loads the Repeat shape as a Repeat', () => {
		const all = [step('plan', 0), gate('g', 1), step('ship', 2)];
		const { flow } = fromServer(all, [link('l1', 'plan', 'g'), link('l2', 'g', 'plan'), link('l3', 'g', 'ship', APPROVE)]);
		expect(flow.rows[0].repeat?.untilOutcomeId).toBe(`saved-answer-${APPROVE}`);
		expect(steps(flow).every((s) => s.then === undefined && s.outcomes.every((o) => o.then === undefined))).toBe(true);
	});
});

describe('planSave: target changes (IMM-3237)', () => {
	const classicServer = () => {
		const { steps: all, links } = classic();
		return workflowStepsServer(all, links);
	};

	it('saves Approve to End with one answer link, and back to next by removing it', async () => {
		const server = classicServer();
		const first = reload(server);
		const g = byTitle(first.flow, 'Sign off');
		const ended = setThen(first.flow, g.id, outcome(g, 'Approve').id, 'end');
		const { ops, back } = await save(ended, first.saved, first.ids, server);
		expect(ops).toEqual([{ op: 'link', stepId: 'g', to: null, answer: outcome(g, 'Approve').id }]);
		expect(held(server)).toEqual(['Plan > Sign off', 'Sign off > Ship', 'Sign off [Approve] > End', 'Sign off [Request changes] > Plan']);
		const g2 = byTitle(back.flow, 'Sign off');
		const again = setThen(back.flow, g2.id, outcome(g2, 'Approve').id, 'next');
		const second = await save(again, back.saved, back.ids, server);
		expect(second.ops).toEqual([{ op: 'unlink', linkId: expect.any(String) }]);
		expect(held(server)).toEqual(['Plan > Sign off', 'Sign off > Ship', 'Sign off [Request changes] > Plan']);
	});

	it('replaces a loop with a forward target in one write, and removes it when set to next', async () => {
		const server = workflowStepsServer([step('plan', 0), gate('g', 1), step('fix', 2), step('ship', 3)], [link('l1', 'plan', 'g'), link('l2', 'g', 'fix'), link('l3', 'fix', 'ship'), link('l4', 'g', 'plan', CHANGES)]);
		const first = reload(server);
		const changes = outcome(byTitle(first.flow, 'Sign off'), 'Request changes').id;
		const forward = setThen(first.flow, 'g', changes, { step: 'ship' });
		const { ops, back } = await save(forward, first.saved, first.ids, server);
		expect(ops).toEqual([{ op: 'link', stepId: 'g', to: 'ship', answer: changes }]);
		expect(held(server)).toContain('Sign off [Request changes] > Ship');
		const next = setThen(back.flow, 'g', changes, 'next');
		await save(next, back.saved, back.ids, server);
		expect(held(server)).toEqual(['Fix > Ship', 'Plan > Sign off', 'Sign off > Fix']);
	});

	it('saves a step’s own target: End unlinks its Any, a loop links it back', async () => {
		const server = workflowStepsServer([step('a', 0), step('b', 1), step('c', 2)], [link('l1', 'a', 'b'), link('l2', 'b', 'c')]);
		const first = reload(server);
		const looped = setThen(first.flow, 'b', null, { loop: 'a' });
		const { ops, back } = await save(looped, first.saved, first.ids, server);
		expect(ops).toEqual([{ op: 'link', stepId: 'b', to: 'a' }]);
		expect(held(server)).toEqual(['A > B', 'B > A']);
		expect(byTitle(back.flow, 'B').then).toEqual({ loop: 'a' });
		const ended = setThen(back.flow, 'b', null, 'end');
		const end = await save(ended, back.saved, back.ids, server);
		expect(held(server)).toEqual(['A > B']);
		// IMM-3237 review: Next drops the target (it was kept by a merge), and the Any goes on to C again.
		const next = setThen(end.back.flow, 'b', null, 'next');
		expect('then' in byTitle(next, 'B')).toBe(false);
		await save(next, end.back.saved, end.back.ids, server);
		expect(held(server)).toEqual(['A > B', 'B > C']);
	});

	it('saves a new answer’s target once its answer has an id', async () => {
		const server = classicServer();
		const first = reload(server);
		const g = byTitle(first.flow, 'Sign off');
		const reject = newOutcome('Reject');
		const added = updateStep(first.flow, g.id, { outcomes: addOutcome(g.outcomes, reject) });
		const routed = setThen(added, g.id, reject.id, 'end');
		const { ops, back } = await save(routed, first.saved, first.ids, server);
		expect(ops.map((o) => o.op)).toEqual(['patch', 'link']);
		expect(held(server)).toContain('Sign off [Reject] > End');
		expect(routes(byTitle(back.flow, 'Sign off'))).toEqual([
			['Approve', 'next'],
			['Request changes', { loop: 'plan' }],
			['Reject', 'end']
		]);
	});

	it('refuses a target that is not in the step’s scope', () => {
		const { steps: all, links } = classic();
		const { flow, ids } = fromServer(all, links);
		const g = byTitle(flow, 'Sign off');
		const bad = updateStep(flow, g.id, { outcomes: g.outcomes.map((o) => (o.label === 'Approve' ? { ...o, then: { step: 'nowhere' } } : o)) });
		expect(planSave(bad, { steps: all, links }, ids)).toEqual({ problem: '“Sign off” leads to a step that is not in its part of the workflow. Pick another target to save.' });
	});
});

describe('targets in the model (IMM-3237)', () => {
	it('offers Next, End and each row entry of the scope, later ones forward and earlier ones back', () => {
		const { steps: all, links } = classic();
		const { flow } = fromServer(all, links);
		expect(thenChoices(flow, 'g').map((c) => [c.label, c.then])).toEqual([
			['Next', 'next'],
			['End', 'end'],
			['Back to Plan', { loop: 'plan' }],
			['Back to Sign off', { loop: 'g' }],
			['Go to Ship', { step: 'ship' }]
		]);
		// A step in a Repeat routes nothing: the Repeat owns its routing.
		expect(thenChoices(addRepeat(flow, 'ship'), 'ship')).toEqual([]);
		// Nor takes a target that is not one of its choices.
		expect(setThen(flow, 'g', outcome(byTitle(flow, 'Sign off'), 'Approve').id, { step: 'nowhere' })).toBe(flow);
	});

	it('falls back to next when the target step is deleted, and undo brings both back', () => {
		const { steps: all, links } = classic();
		const { flow } = fromServer(all, links);
		const changes = outcome(byTitle(flow, 'Sign off'), 'Request changes').id;
		const gone = deleteStep(flow, 'plan');
		expect(outcome(byTitle(gone, 'Sign off'), 'Request changes').then).toBeUndefined();
		let history: History<Flow> = { past: [], future: [] };
		history = pushHistory(history, flow);
		const undone = undoHistory(history, gone)!;
		expect(outcome(byTitle(undone.state, 'Sign off'), 'Request changes').then).toEqual({ loop: 'plan' });
		const redone = redoHistory(undone.history, undone.state)!;
		expect(redone.state).toBe(gone);
		expect(outcome(byTitle(redone.state, 'Sign off'), 'Request changes').id).toBe(changes);
	});

	it('undoes and redoes a target change as one entry', () => {
		const { steps: all, links } = classic();
		const { flow } = fromServer(all, links);
		const approve = outcome(byTitle(flow, 'Sign off'), 'Approve').id;
		const ended = setThen(flow, 'g', approve, 'end');
		const history = pushHistory<Flow>({ past: [], future: [] }, flow);
		const undone = undoHistory(history, ended)!;
		expect(outcome(byTitle(undone.state, 'Sign off'), 'Approve').then).toBeUndefined();
		expect(outcome(byTitle(redoHistory(undone.history, undone.state)!.state, 'Sign off'), 'Approve').then).toBe('end');
	});

	it('names a target again by position after a move, and drops one a step may no longer take', () => {
		const { steps: all, links } = classic();
		const { flow } = fromServer(all, links);
		// Plan moved after Sign off: Request changes now goes forward to it.
		const moved = fixTargets(moveStep(flow, 'plan', { kind: 'row', before: null }));
		expect(outcome(byTitle(moved, 'Sign off'), 'Request changes').then).toEqual({ step: 'plan' });
		// Sign off put beside Ship in a parallel group: its answers route nothing.
		const grouped = fixTargets(moveStep(flow, 'g', { kind: 'beside', stepId: 'ship', side: 'after' }));
		expect(byTitle(grouped, 'Sign off').outcomes.every((o) => o.then === undefined)).toBe(true);
		expect(byTitle(grouped, 'Sign off').then).toBeUndefined();
		// Nothing to fix: the same flow.
		expect(fixTargets(flow)).toBe(flow);
	});
});
