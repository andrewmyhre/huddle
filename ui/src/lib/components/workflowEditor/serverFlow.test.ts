import { describe, it, expect, vi } from 'vitest';
import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep, WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import type { WorkflowLinksRegistry, WorkflowStepLink } from '$lib/api/workflowLinks';
import { addForEach, addOutcome, addRepeat, addStep, addWorkflowStep, deleteStep, giveRepeatOutcomes, modeOf, moveStep, newField, newOutcome, pickWorkflow, steps, tidyOutcomes, untilOf, updateRow, updateStep, waitForOf, type Flow, type Outcome } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, asCallForm, callKey, chainOf, forgetGone, fromServer, goneRecords, hiddenName, joinKey, markSaved, planSave, SaveFailed, slugOf, startKey, storedJournal, type Ids, type Op, type Saved } from './serverFlow';

// IMM-3189: loading the new editor's flow from steps and links, and planning the writes that save it.

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return {
		id,
		name: id.toUpperCase(),
		prompt: `do ${id}`,
		position,
		kind: 'prompt',
		answers: [],
		output_fields: [],
		...extra
	} as WorkflowStep;
}
function link(id: string, from: string, to: string | null, answer: string | null = null): WorkflowStepLink {
	return {
		id,
		from_step_id: from,
		to_step_id: to,
		answer_id: answer
	} as WorkflowStepLink;
}

const abc = [step('a', 0), step('b', 1), step('c', 2)];
const chain = [link('l1', 'a', 'b'), link('l2', 'b', 'c')];

function loaded(steps = abc, links = chain): { flow: Flow; ids: Ids; saved: Saved } {
	const { flow, ids } = fromServer(steps, links);
	return { flow, ids, saved: { steps, links } };
}

const opsOf = (flow: Flow, saved: Saved, ids: Ids): Op[] => {
	const plan = planSave(flow, saved, ids);
	if ('problem' in plan) throw new Error(plan.problem);
	return plan.ops;
};

describe('fromServer (IMM-3189)', () => {
	it('builds one row per step in chain order, with titles, prompts and outputs', () => {
		const fields: OutputField[] = [
			{ name: 'summary', label: 'Summary', type: 'text', description: '' },
			{ name: 'count', label: 'Count', type: 'number', description: '' },
			{ name: 'items', label: 'Items', type: 'text_list', description: '' }
		];
		// Positions say b, a; the links say a after b.
		const steps = [step('a', 1, { output_fields: fields }), step('b', 0)];
		const { flow, ids, editable } = fromServer(steps, [link('l1', 'b', 'a')]);
		expect(editable).toBe(true);
		expect(flow.rows.map((r) => r.steps.map((s) => s.id))).toEqual([['b'], ['a']]);
		const a = flow.rows[1].steps[0];
		expect(a).toMatchObject({ title: 'A', prompt: 'do a' });
		// Saved fields load as the implicit outcome (IMM-3196).
		expect(a.outcomes.map((o) => o.label)).toEqual([null]);
		expect(a.outcomes[0].fields.map((f) => [f.label, f.type])).toEqual([
			['Summary', 'text'],
			['Count', 'number'],
			['Items', 'list']
		]);
		expect(a.outcomes[0].fields.map((f) => ids.fields.get(f.id))).toEqual(['summary', 'count', 'items']);
		expect(flow.rows[0].steps[0].outcomes).toEqual([]);
	});

	it('takes an unlinked last step, or one linked to End, as the end', () => {
		expect(fromServer(abc, chain).editable).toBe(true);
		expect(fromServer(abc, [...chain, link('l3', 'c', null)]).editable).toBe(true);
		expect(fromServer([], []).flow.rows).toEqual([]);
	});

	it.each([
		['a split', [...chain, link('l3', 'a', 'c')]],
		['a join', [link('l1', 'a', 'c'), link('l2', 'b', 'c')]],
		['an answer link', [...chain, link('l3', 'c', 'a', 'ans')]]
	])('shows %s read-only, steps in position order', (_, links) => {
		const { flow, editable } = fromServer(abc, links);
		expect(editable).toBe(false);
		expect(flow.rows.map((r) => r.steps[0].id)).toEqual(['a', 'b', 'c']);
	});

	it('loads a loop, a gap and an End link midway as the targets of the steps’ own outputs (IMM-3237)', () => {
		// C's Any back to A is a loop of C's own output.
		const loop = fromServer(abc, [...chain, link('l3', 'c', 'a')]);
		expect(loop.editable).toBe(true);
		expect(steps(loop.flow).map((s) => s.then)).toEqual([undefined, undefined, { loop: 'a' }]);
		// B's Any unlinked with C after it: B ends the run, and C (reached by nothing) is the next row.
		const gap = fromServer(abc, [link('l1', 'a', 'b')]);
		expect(gap.editable).toBe(true);
		expect(steps(gap.flow).map((s) => s.then)).toEqual([undefined, 'end', undefined]);
		// An End link midway means the same, and stays on a save.
		const midway = fromServer(abc, [link('l1', 'a', null), link('l2', 'b', 'c')]);
		expect(steps(midway.flow).map((s) => s.then)).toEqual(['end', undefined, undefined]);
		for (const [links, loaded] of [[[...chain, link('l3', 'c', 'a')], loop], [[link('l1', 'a', 'b')], gap], [[link('l1', 'a', null), link('l2', 'b', 'c')], midway]] as const)
			expect(planSave(loaded.flow, { steps: abc, links: [...links] }, loaded.ids)).toEqual({ ops: [] });
	});

	it('shows other kinds and unknown output types read-only; IMM-3245: yes/no fields load editable', () => {
		expect(chainOf([step('a', 0, { kind: 'join' })], [])).toBeNull();
		const yesNo = step('a', 0, {
			output_fields: [{ name: 'ok', label: 'OK', type: 'yes_no', description: '' }]
		});
		expect(fromServer([yesNo], []).editable).toBe(true);
		expect(fromServer([yesNo], []).flow.rows[0].steps[0].outcomes[0].fields).toEqual([{ id: 'saved-a-ok', label: 'OK', type: 'yes_no' }]);
		const unknown = step('a', 0, { output_fields: [{ name: 'ok', label: 'OK', type: 'mystery' as never, description: '' }] });
		expect(chainOf([unknown], [])).toBeNull();
		expect(fromServer([unknown], []).flow.rows[0].steps[0].outcomes).toEqual([]);
	});

	it('shows a workflow with a step in a visual group read-only', () => {
		const grouped = [step('a', 0), step('b', 1, { group_id: 'g1' }), step('c', 2)];
		expect(chainOf(grouped, chain)).toBeNull();
		expect(fromServer(grouped, chain).editable).toBe(false);
		expect(fromServer([step('a', 0, { group_id: null }), step('b', 1), step('c', 2)], chain).editable).toBe(true);
	});
});

describe('planSave (IMM-3189)', () => {
	it('plans nothing for the flow as loaded', () => {
		const { flow, ids, saved } = loaded();
		expect(opsOf(flow, saved, ids)).toEqual([]);
	});

	it('patches a rename and a new prompt, and only what changed', () => {
		const { flow, ids, saved } = loaded();
		const next = updateStep(updateStep(flow, 'a', { title: ' Plan ' }), 'b', {
			prompt: 'do it well'
		});
		expect(opsOf(next, saved, ids)).toEqual([
			{ op: 'patch', stepId: 'a', body: { name: 'Plan' }, fieldNames: [] },
			{
				op: 'patch',
				stepId: 'b',
				body: { prompt: 'do it well' },
				fieldNames: []
			}
		]);
	});

	it('creates a new last step, linking the old last step to it', () => {
		const { flow, ids, saved } = loaded();
		const next = addStep(flow);
		const id = next.rows[3].steps[0].id;
		expect(opsOf(next, saved, ids)).toEqual([
			{
				op: 'create',
				stepId: id,
				body: { name: 'New step', kind: 'prompt', prompt: '' },
				fieldNames: []
			},
			{ op: 'link', stepId: 'c', to: id }
		]);
	});

	it('names output fields from their tab names, keeps saved names, and leaves an unnamed tab out', () => {
		const fields: OutputField[] = [{ name: 'summary', label: 'Summary', type: 'text', description: 'kept' }];
		const { flow, ids, saved } = loaded([step('a', 0, { output_fields: fields })], []);
		const implicit = flow.rows[0].steps[0].outcomes[0];
		const tabs = implicit.fields;
		const fresh = { ...newField(), label: 'Summary', type: 'list' as const };
		const unnamed = newField();
		const next = updateStep(flow, 'a', {
			outcomes: [{ ...implicit, fields: [{ ...tabs[0], label: 'Short summary' }, fresh, unnamed] }]
		});
		expect(opsOf(next, saved, ids)).toEqual([
			{
				op: 'patch',
				stepId: 'a',
				body: {
					output_fields: [
						{
							name: 'summary',
							label: 'Short summary',
							type: 'text',
							description: 'kept'
						},
						{
							name: 'summary_2',
							label: 'Summary',
							type: 'text_list',
							description: ''
						}
					]
				},
				fieldNames: [
					[tabs[0].id, 'summary'],
					[fresh.id, 'summary_2']
				]
			}
		]);
		// An unnamed tab alone changes nothing yet.
		expect(opsOf(updateStep(flow, 'a', { outcomes: [{ ...implicit, fields: [...tabs, unnamed] }] }), saved, ids)).toEqual([]);
	});

	it('gives a field the answer of the outcome it sits in, and none to the implicit outcome’s (IMM-3197)', () => {
		const fields: OutputField[] = [{ name: 'summary', label: 'Summary', type: 'text', description: 'kept' }];
		const { flow, ids, saved } = loaded([step('a', 0, { output_fields: fields })], []);
		const implicit = flow.rows[0].steps[0].outcomes[0];
		const fresh = { ...newField(), label: 'Notes' };
		expect(opsOf(updateStep(flow, 'a', { outcomes: [{ ...implicit, fields: [...implicit.fields, fresh] }] }), saved, ids)).toEqual([
			{
				op: 'patch',
				stepId: 'a',
				body: {
					output_fields: [
						{ name: 'summary', label: 'Summary', type: 'text', description: 'kept' },
						{ name: 'notes', label: 'Notes', type: 'text', description: '' }
					]
				},
				fieldNames: [
					[implicit.fields[0].id, 'summary'],
					[fresh.id, 'notes']
				]
			}
		]);
	});

	it('sends an empty list when every output goes', () => {
		const fields: OutputField[] = [{ name: 'summary', label: 'Summary', type: 'text', description: '' }];
		const { flow, ids, saved } = loaded([step('a', 0, { output_fields: fields })], []);
		expect(opsOf(updateStep(flow, 'a', { outcomes: [] }), saved, ids)).toEqual([{ op: 'patch', stepId: 'a', body: { output_fields: [] }, fieldNames: [] }]);
	});

	it('moves a reordered step and relinks the chain', () => {
		const { flow, ids, saved } = loaded();
		const next = moveStep(flow, 'c', { kind: 'row', before: flow.rows[0].id });
		expect(opsOf(next, saved, ids)).toEqual([
			{ op: 'move', stepId: 'c', position: 0 },
			{ op: 'link', stepId: 'c', to: 'a' },
			{ op: 'unlink', linkId: 'l2' }
		]);
	});

	it('removes a deleted step and joins its neighbours, relying on the cascade for its links', () => {
		const { flow, ids, saved } = loaded();
		expect(opsOf(deleteStep(flow, 'b'), saved, ids)).toEqual([
			{ op: 'remove', serverId: 'b' },
			{ op: 'link', stepId: 'a', to: 'c' }
		]);
		expect(opsOf(deleteStep(flow, 'c'), saved, ids)).toEqual([{ op: 'remove', serverId: 'c' }]);
	});

	it('keeps an End link on the last step', () => {
		const { flow, ids, saved } = loaded(abc, [...chain, link('l3', 'c', null)]);
		expect(opsOf(flow, saved, ids)).toEqual([]);
	});

	it('pauses for a for-each that lost its list, and for two steps with one name', () => {
		const { flow, ids, saved } = loaded();
		// IMM-3190: groups and for-each both save now (IMM-3191); a for-each whose list is gone still pauses.
		const withForEach: Flow = {
			rows: [...flow.rows, { id: 'row-9', steps: [], forEach: { stepId: 'a', fieldId: 'x', concurrency: 1, workflowId: null, inputMap: {}, name: 'For each' } }]
		};
		expect(planSave(withForEach, saved, ids)).toEqual({
			problem: '“For each” has lost its list. Remove it to save.'
		});
		expect(planSave(updateStep(flow, 'b', { title: 'a' }), saved, ids)).toEqual({ problem: 'Two steps are called “a”. Rename one to save.' });
	});

	it('creates a new step afresh when it reuses a deleted step’s editor id before the save', () => {
		// Saved: a, then step-1 (a new step, saved as s1). Delete step-1 and add a step: it is step-1 again.
		const ids: Ids = { steps: new Map([['a', 'a'], ['step-1', 's1']]), fields: new Map(), answers: new Map(), groups: new Map() };
		const saved: Saved = { steps: [step('a', 0), step('s1', 1, { name: 'New step', prompt: '' })], links: [link('l1', 'a', 's1')] };
		const flow: Flow = { rows: [{ id: 'row-1', steps: [{ id: 'a', title: 'A', prompt: 'do a', outcomes: [] }] }, { id: 'row-2', steps: [{ id: 'step-1', title: 'New step', prompt: '', outcomes: [] }] }] };
		const gone = deleteStep(flow, 'step-1');
		forgetGone(gone, ids);
		const next = addStep(gone);
		forgetGone(next, ids);
		expect(next.rows[1].steps[0].id).toBe('step-1');
		expect(opsOf(next, saved, ids)).toEqual([
			{ op: 'remove', serverId: 's1' },
			{ op: 'create', stepId: 'step-1', body: { name: 'New step', kind: 'prompt', prompt: '' }, fieldNames: [] },
			{ op: 'link', stepId: 'a', to: 'step-1' }
		]);
	});

	it('creates a step with an empty prompt (the server takes a draft step)', () => {
		const { flow, ids, saved } = loaded([], []);
		const next = addStep(flow);
		expect(opsOf(next, saved, ids)).toEqual([
			{
				op: 'create',
				stepId: next.rows[0].steps[0].id,
				body: { name: 'New step', kind: 'prompt', prompt: '' },
				fieldNames: []
			}
		]);
	});
});

describe('applyPlan (IMM-3189)', () => {
	function apis() {
		let n = 0;
		const stepsApi = {
			create: vi.fn(async (body: { name: string; prompt?: string }) => step(`s${++n}`, 99, { name: body.name, prompt: body.prompt ?? '' })),
			patch: vi.fn(async (id: string, body: object) => ({ ...step(id, 0), ...body }) as WorkflowStep),
			remove: vi.fn(async () => {})
		};
		const linksApi = {
			set: vi.fn(async (from: string, _a: string | null, to: string | null) => link(`k${++n}`, from, to)),
			remove: vi.fn(async () => {})
		};
		return {
			stepsApi,
			linksApi,
			steps: stepsApi as unknown as WorkflowStepsRegistry,
			links: linksApi as unknown as WorkflowLinksRegistry
		};
	}

	it('runs the writes in order, keeping saved state and ids so the next plan is empty', async () => {
		const { flow, ids, saved } = loaded();
		const next = addStep(deleteStep(flow, 'b'));
		const api = apis();
		await applyPlan(opsOf(next, saved, ids), saved, ids, api.steps, api.links);
		expect(api.stepsApi.remove).toHaveBeenCalledWith('b');
		expect(api.stepsApi.create).toHaveBeenCalledWith({
			name: 'New step',
			kind: 'prompt',
			prompt: ''
		});
		expect(api.linksApi.set.mock.calls).toEqual([
			['a', null, 'c'],
			['c', null, 's1']
		]);
		expect(ids.steps.get(next.rows[2].steps[0].id)).toBe('s1');
		expect(saved.steps.map((s) => s.id)).toEqual(['a', 'c', 's1']);
		expect(opsOf(next, saved, ids)).toEqual([]);
	});

	it('records a new output name once saved, so a rename keeps it', async () => {
		const { flow, ids, saved } = loaded([step('a', 0)], []);
		const tab = { ...newField(), label: 'Summary' };
		const api = apis();
		const next = updateStep(flow, 'a', { outcomes: [{ id: 'o1', label: null, fields: [tab] }] });
		await applyPlan(opsOf(next, saved, ids), saved, ids, api.steps, api.links);
		expect(ids.fields.get(tab.id)).toBe('summary');
		const renamed = updateStep(next, 'a', {
			outcomes: [{ id: 'o1', label: null, fields: [{ ...tab, label: 'Abstract' }] }]
		});
		expect(opsOf(renamed, saved, ids)).toEqual([
			{
				op: 'patch',
				stepId: 'a',
				body: {
					output_fields: [
						{
							name: 'summary',
							label: 'Abstract',
							type: 'text',
							description: ''
						}
					]
				},
				fieldNames: [[tab.id, 'summary']]
			}
		]);
	});

	it('stops at a failure in the person’s words, and a retry plans only what is left', async () => {
		const { flow, ids, saved } = loaded();
		const next = updateStep(updateStep(flow, 'a', { title: 'Plan' }), 'b', {
			title: 'Build'
		});
		const api = apis();
		api.stepsApi.patch.mockImplementationOnce(async (id, body) => ({ ...step(id, 0), ...body }) as WorkflowStep).mockRejectedValueOnce(new ApiError(409, 'PATCH'));
		const run = applyPlan(opsOf(next, saved, ids), saved, ids, api.steps, api.links);
		await expect(run).rejects.toBeInstanceOf(SaveFailed);
		await expect(run).rejects.toThrow('A step with that name already exists in this workflow.');
		expect(opsOf(next, saved, ids)).toEqual([{ op: 'patch', stepId: 'b', body: { name: 'Build' }, fieldNames: [] }]);
	});
});

describe('planSave: renames that trade names (IMM-3189)', () => {
	/** A fake server that enforces unique names ignoring case, like the real one. */
	function server(saved: Saved) {
		const names = new Map(saved.steps.map((s) => [s.id, s.name]));
		const stepsApi = {
			create: vi.fn(),
			remove: vi.fn(async () => {}),
			patch: vi.fn(async (id: string, body: { name?: string }) => {
				if (body.name !== undefined) {
					for (const [other, n] of names) if (other !== id && n.toLowerCase() === body.name.toLowerCase()) throw new ApiError(409, 'PATCH');
					names.set(id, body.name);
				}
				return { ...saved.steps.find((s) => s.id === id)!, name: names.get(id)! } as WorkflowStep;
			})
		};
		const linksApi = { set: vi.fn(), remove: vi.fn() };
		return { names, stepsApi, steps: stepsApi as unknown as WorkflowStepsRegistry, links: linksApi as unknown as WorkflowLinksRegistry };
	}

	const titled = (flow: Flow, titles: Record<string, string>) => Object.entries(titles).reduce((f, [id, title]) => updateStep(f, id, { title }), flow);
	const names = (ops: Op[]) => ops.map((o) => (o.op === 'patch' ? `${o.stepId}=${o.body.name}` : o.op));

	async function saves(titles: Record<string, string>) {
		const { flow, ids, saved } = loaded();
		const next = titled(flow, titles);
		const api = server(saved);
		const ops = opsOf(next, saved, ids);
		await applyPlan(ops, saved, ids, api.steps, api.links);
		expect(opsOf(next, saved, ids)).toEqual([]);
		return { ops, names: api.names };
	}

	it('renames a step into a name another gives up later in the flow, after it', async () => {
		// A takes B while B takes C while C becomes D.
		const { ops, names: held } = await saves({ a: 'B', b: 'C', c: 'D' });
		expect(names(ops)).toEqual(['c=D', 'b=C', 'a=B']);
		expect([held.get('a'), held.get('b'), held.get('c')]).toEqual(['B', 'C', 'D']);
	});

	it('swaps two names through a temporary one', async () => {
		const { ops, names: held } = await saves({ a: 'B', b: 'A' });
		expect(names(ops)).toEqual(['a=B (saving)', 'b=A', 'a=B']);
		expect(held.get('a')).toBe('B');
		expect(held.get('b')).toBe('A');
	});

	it('rotates three names, and a case change needs no temporary name', async () => {
		const { ops, names: held } = await saves({ a: 'b', b: 'C', c: 'A' });
		expect(names(ops)).toEqual(['a=b (saving)', 'c=A', 'b=C', 'a=b']);
		expect([held.get('a'), held.get('b'), held.get('c')]).toEqual(['b', 'C', 'A']);
		expect(names((await saves({ a: 'a' })).ops)).toEqual(['a=a']);
	});

	it('cuts the temporary name to 100 characters, unique ignoring case', () => {
		const long = 'z'.repeat(100);
		const { flow, ids, saved } = loaded([step('a', 0, { name: 'Y' }), step('b', 1, { name: long }), step('c', 2, { name: `${'Z'.repeat(91)} (SAVING)` })], chain);
		const ops = opsOf(titled(flow, { a: long, b: 'Y' }), saved, ids);
		const temp = `${'z'.repeat(89)} (saving 2)`;
		expect(Array.from(temp)).toHaveLength(100);
		expect(names(ops)).toEqual([`a=${temp}`, 'b=Y', `a=${long}`]);
	});

	it('completes on Retry after a failure part way through a swap', async () => {
		const { flow, ids, saved } = loaded();
		const next = titled(flow, { a: 'B', b: 'A' });
		const api = server(saved);
		api.stepsApi.patch.mockRejectedValueOnce(new Error('network')).mockImplementationOnce(async () => {
			throw new ApiError(500, 'PATCH');
		});
		// The first run fails on its first write, the retry on its first again (after nothing changed).
		await expect(applyPlan(opsOf(next, saved, ids), saved, ids, api.steps, api.links)).rejects.toBeInstanceOf(SaveFailed);
		await expect(applyPlan(opsOf(next, saved, ids), saved, ids, api.steps, api.links)).rejects.toBeInstanceOf(SaveFailed);
		// A run that stops after the temporary name: the retry plans from there.
		const ops = opsOf(next, saved, ids);
		await applyPlan(ops.slice(0, 1), saved, ids, api.steps, api.links);
		expect(saved.steps.find((s) => s.id === 'a')!.name).toBe('B (saving)');
		await applyPlan(opsOf(next, saved, ids), saved, ids, api.steps, api.links);
		expect([api.names.get('a'), api.names.get('b')]).toEqual(['B', 'A']);
		expect(opsOf(next, saved, ids)).toEqual([]);
	});
});

describe('outcomes as answers with their fields (IMM-3197)', () => {
	// Answer ids are uuids, as the server's are (the fake refuses others).
	const YES = 'aaaaaaaa-0000-4000-8000-000000000001';
	const NO = 'aaaaaaaa-0000-4000-8000-000000000002';
	const LATER = 'aaaaaaaa-0000-4000-8000-000000000003';
	const answers = (...list: [string, string, string?][]) => list.map(([id, label, condition]) => ({ id, label, condition: condition ?? '' })) as WorkflowStep['answers'];
	const field = (name: string, label: string, answer?: string): OutputField => ({ name, label, type: 'text', description: '', ...(answer ? { answer_id: answer } : {}) });
	const outcomesOf = (flow: Flow, id = 'a') => flow.rows.flatMap((r) => r.steps).find((s) => s.id === id)!.outcomes;
	const shape = (flow: Flow, id = 'a') => outcomesOf(flow, id).map((o) => [o.label, o.fields.map((f) => f.label)]);
	const withOutcomes = (flow: Flow, outcomes: Outcome[], id = 'a') => updateStep(flow, id, { outcomes: tidyOutcomes(outcomes) });

	/** A step with two answers, the first with a condition set in the classic editor, each with a field. */
	const decided = () =>
		step('a', 0, {
			answers: answers([YES, 'Approved', 'when it is fine'], [NO, 'Rejected']),
			output_fields: [field('summary', 'Summary', YES), field('reason', 'Reason', NO)]
		});

	/** Loads what the fake server holds, as the page does. */
	async function reload(server: ReturnType<typeof workflowStepsServer>) {
		const { steps, links } = server.state();
		const { flow, ids, editable } = fromServer(steps, links);
		return { flow, ids, editable, saved: { steps, links } as Saved };
	}

	async function save(flow: Flow, saved: Saved, ids: Ids, server: ReturnType<typeof workflowStepsServer>) {
		const ops = opsOf(flow, saved, ids);
		await applyPlan(ops, saved, ids, server.steps, server.links);
		expect(opsOf(flow, saved, ids)).toEqual([]);
		return ops;
	}

	describe('fromServer', () => {
		it('loads answers as named outcomes in order, each with its own fields, and keeps their ids', () => {
			const { flow, ids, editable, saved } = { ...loaded([decided()], []), editable: fromServer([decided()], []).editable };
			expect(editable).toBe(true);
			expect(shape(flow)).toEqual([
				['Approved', ['Summary']],
				['Rejected', ['Reason']]
			]);
			expect(outcomesOf(flow).map((o) => ids.answers.get(o.id))).toEqual([YES, NO]);
			expect(opsOf(flow, saved, ids)).toEqual([]);
			// Answers with no fields are outcomes with none.
			const bare = fromServer([step('a', 0, { answers: answers(['x', 'Yes'], ['y', 'No']) })], []);
			expect(bare.editable).toBe(true);
			expect(shape(bare.flow)).toEqual([
				['Yes', []],
				['No', []]
			]);
		});

		it('shows a step with answers and shared fields read-only', () => {
			const mixed = step('a', 0, { answers: answers([YES, 'Approved']), output_fields: [field('summary', 'Summary'), field('reason', 'Reason', YES)] });
			expect(chainOf([mixed], [])).toBeNull();
			const { flow, editable } = fromServer([mixed], []);
			expect(editable).toBe(false);
			expect(shape(flow)).toEqual([[null, ['Summary', 'Reason']]]);
		});

		it('shows a field naming an answer the step does not have read-only', () => {
			expect(chainOf([step('a', 0, { output_fields: [field('reason', 'Reason', 'gone')] })], [])).toBeNull();
			expect(chainOf([step('a', 0, { answers: answers(['x', 'Yes']), output_fields: [field('reason', 'Reason', 'gone')] })], [])).toBeNull();
		});

		it('loads a step whose answers have links of their own as their targets (IMM-3237)', () => {
			const steps = [decided(), step('b', 1)];
			expect(fromServer(steps, [link('l1', 'a', 'b')]).editable).toBe(true);
			const routed = fromServer(steps, [link('l1', 'a', 'b'), link('l2', 'a', null, NO)]);
			expect(routed.editable).toBe(true);
			expect(routed.flow.rows[0].steps[0].outcomes.find((o) => routed.ids.answers.get(o.id) === NO)?.then).toBe('end');
		});
	});

	describe('planSave and applyPlan', () => {
		it('saves new outcomes as answers, then their fields with the new ids, and reloads them', async () => {
			const server = workflowStepsServer([step('a', 0, { output_fields: [field('summary', 'Summary')] })]);
			const { flow, ids, saved } = await reload(server);
			const implicit = outcomesOf(flow)[0];
			const reason = { ...newField(), label: 'Reason' };
			const next = withOutcomes(flow, addOutcome([implicit], { id: 'o-rej', label: 'Rejected', fields: [reason] }));
			const ops = await save(next, saved, ids, server);
			expect(ops).toEqual([
				{ op: 'patch', stepId: 'a', body: { answers: [{ label: 'Done' }, { label: 'Rejected' }] }, fieldNames: [], answerKeys: [implicit.id, 'o-rej'], journal: { summary: 'Done' } },
				{
					op: 'patch',
					stepId: 'a',
					body: { output_fields: [field('summary', 'Summary'), field('reason', 'Reason')] },
					fieldNames: [
						[implicit.fields[0].id, 'summary'],
						[reason.id, 'reason']
					],
					answerFor: [
						[0, implicit.id],
						[1, 'o-rej']
					]
				}
			]);
			const held = server.state().steps[0];
			expect(held.answers!.map((a) => a.label)).toEqual(['Done', 'Rejected']);
			const [done, rejected] = held.answers!.map((a) => a.id);
			expect(held.output_fields).toEqual([field('summary', 'Summary', done), field('reason', 'Reason', rejected)]);
			expect([ids.answers.get(implicit.id), ids.answers.get('o-rej')]).toEqual([done, rejected]);
			const again = await reload(server);
			expect(again.editable).toBe(true);
			expect(shape(again.flow)).toEqual([
				['Done', ['Summary']],
				['Rejected', ['Reason']]
			]);
		});

		it('writes answers and fields in one patch when every answer already has an id', async () => {
			const server = workflowStepsServer([decided()]);
			const { flow, ids, saved } = await reload(server);
			const [yes, no] = outcomesOf(flow);
			// Swap the order and move Reason to Approved.
			const next = withOutcomes(flow, [{ ...no, fields: [] }, { ...yes, fields: [...yes.fields, ...no.fields] }]);
			expect(await save(next, saved, ids, server)).toEqual([
				{
					op: 'patch',
					stepId: 'a',
					body: {
						answers: [
							{ id: NO, label: 'Rejected' },
							{ id: YES, label: 'Approved' }
						],
						output_fields: [field('summary', 'Summary', YES), field('reason', 'Reason', YES)]
					},
					fieldNames: [
						[yes.fields[0].id, 'summary'],
						[no.fields[0].id, 'reason']
					],
					answerKeys: [no.id, yes.id]
				}
			]);
		});

		it('renames an outcome under its answer id, keeping the answer’s condition', async () => {
			const server = workflowStepsServer([decided()]);
			const { flow, ids, saved } = await reload(server);
			const [yes, no] = outcomesOf(flow);
			const next = withOutcomes(flow, [{ ...yes, label: 'Accepted' }, no]);
			expect(await save(next, saved, ids, server)).toEqual([
				{
					op: 'patch',
					stepId: 'a',
					body: {
						answers: [
							{ id: YES, label: 'Accepted' },
							{ id: NO, label: 'Rejected' }
						]
					},
					fieldNames: [
						[yes.fields[0].id, 'summary'],
						[no.fields[0].id, 'reason']
					],
					answerKeys: [yes.id, no.id]
				}
			]);
			const held = server.state().steps[0];
			expect(held.answers).toEqual(answers([YES, 'Accepted', 'when it is fine'], [NO, 'Rejected']));
			expect(held.output_fields).toEqual(decided().output_fields);
		});

		it('removes an outcome as an answer left out, its fields going with it', async () => {
			const server = workflowStepsServer([
				step('a', 0, {
					answers: answers([YES, 'Approved'], [NO, 'Rejected'], [LATER, 'Later']),
					output_fields: [field('summary', 'Summary', YES), field('reason', 'Reason', NO)]
				})
			]);
			const { flow, ids, saved } = await reload(server);
			const [yes, no, later] = outcomesOf(flow);
			const next = withOutcomes(flow, [yes, later]);
			expect(await save(next, saved, ids, server)).toEqual([
				{
					op: 'patch',
					stepId: 'a',
					body: {
						answers: [
							{ id: YES, label: 'Approved' },
							{ id: LATER, label: 'Later' }
						]
					},
					fieldNames: [[yes.fields[0].id, 'summary']],
					answerKeys: [yes.id, later.id]
				}
			]);
			expect(no.fields).toHaveLength(1);
			expect(server.state().steps[0].output_fields).toEqual([field('summary', 'Summary', YES)]);
		});

		it('keeps a saved answer called Done named, with its id and condition, when it is the last one left', async () => {
			const server = workflowStepsServer([decided()]);
			const { flow, ids, saved } = await reload(server);
			const [yes] = outcomesOf(flow);
			expect(yes.saved).toBe(true);
			// Rejected removed, Approved renamed Done: still the answer it was, not the implicit outcome.
			const next = withOutcomes(flow, [{ ...yes, label: 'Done' }]);
			expect(shape(next)).toEqual([['Done', ['Summary']]]);
			expect(await save(next, saved, ids, server)).toEqual([
				{ op: 'patch', stepId: 'a', body: { answers: [{ id: YES, label: 'Done' }] }, fieldNames: [[yes.fields[0].id, 'summary']], answerKeys: [yes.id] }
			]);
			const held = server.state().steps[0];
			expect(held.answers).toEqual(answers([YES, 'Done', 'when it is fine']));
			expect(held.output_fields).toEqual([field('summary', 'Summary', YES)]);
			// Reloaded, any change to its outcomes leaves it named: nothing to save.
			const again = await reload(server);
			const touched = withOutcomes(again.flow, [...outcomesOf(again.flow)]);
			expect(shape(touched)).toEqual([['Done', ['Summary']]]);
			expect(opsOf(touched, again.saved, again.ids)).toEqual([]);
		});

		it('makes a Done the editor made implicit again, and one saved since stays named', async () => {
			const server = workflowStepsServer([step('a', 0, { output_fields: [field('summary', 'Summary')] })]);
			const { flow, ids, saved } = await reload(server);
			const added = addOutcome(outcomesOf(flow), { id: 'o-rej', label: 'Rejected', fields: [] });
			// Not saved yet: removing Rejected makes Done the implicit outcome again.
			expect(shape(withOutcomes(flow, [added[0]]))).toEqual([[null, ['Summary']]]);
			const next = withOutcomes(flow, added);
			await save(next, saved, ids, server);
			const marked = markSaved(next, ids);
			expect(outcomesOf(marked).map((o) => o.saved)).toEqual([true, true]);
			expect(markSaved(marked, ids)).toBe(marked);
			// Saved: removing Rejected leaves Done the answer it is.
			const lone = withOutcomes(marked, [outcomesOf(marked)[0]]);
			expect(shape(lone)).toEqual([['Done', ['Summary']]]);
			await save(lone, saved, ids, server);
			expect(server.state().steps[0].answers!.map((a) => a.label)).toEqual(['Done']);
		});

		it('creates a new step with outcomes, then its answers, then its fields, linked after the last', async () => {
			const server = workflowStepsServer([step('a', 0)]);
			const { flow, ids, saved } = await reload(server);
			const added = addStep(flow);
			const id = added.rows[1].steps[0].id;
			const ok = { ...newField(), label: 'Summary' };
			const next = updateStep(added, id, {
				outcomes: [
					{ id: 'o-ok', label: 'Approved', fields: [ok] },
					{ id: 'o-no', label: 'Rejected', fields: [] }
				]
			});
			expect(await save(next, saved, ids, server)).toEqual([
				{ op: 'create', stepId: id, body: { name: 'New step', kind: 'prompt', prompt: '' }, fieldNames: [] },
				{ op: 'patch', stepId: id, body: { answers: [{ label: 'Approved' }, { label: 'Rejected' }] }, fieldNames: [], answerKeys: ['o-ok', 'o-no'] },
				{ op: 'patch', stepId: id, body: { output_fields: [field('summary', 'Summary')] }, fieldNames: [[ok.id, 'summary']], answerFor: [[0, 'o-ok']] },
				{ op: 'link', stepId: 'a', to: id }
			]);
			const again = await reload(server);
			expect(again.editable).toBe(true);
			expect(shape(again.flow, ids.steps.get(id))).toEqual([
				['Approved', ['Summary']],
				['Rejected', []]
			]);
		});

		it('adds an outcome beside saved ones: the saved keep their ids, the new one’s fields wait for its id', async () => {
			const server = workflowStepsServer([decided()]);
			const { flow, ids, saved } = await reload(server);
			const [yes, no] = outcomesOf(flow);
			const note = { ...newField(), label: 'Note' };
			const next = withOutcomes(flow, [yes, no, { id: 'o-later', label: 'Later', fields: [note] }]);
			const ops = await save(next, saved, ids, server);
			expect(ops.map((o) => (o.op === 'patch' ? [o.body.answers, o.body.output_fields?.map((f) => f.answer_id), o.answerFor] : o.op))).toEqual([
				[[{ id: YES, label: 'Approved' }, { id: NO, label: 'Rejected' }, { label: 'Later' }], undefined, undefined],
				[undefined, [YES, NO, undefined], [[2, 'o-later']]]
			]);
			const held = server.state().steps[0];
			expect(held.output_fields!.map((f) => f.answer_id)).toEqual([YES, NO, ids.answers.get('o-later')]);
			expect(held.answers![0].condition).toBe('when it is fine');
		});

		it('pauses while an outcome is being named, and on a name the server refuses', () => {
			const { flow, ids, saved } = loaded([decided()], []);
			const [yes, no] = outcomesOf(flow);
			const plan = (outcomes: Outcome[]) => planSave(withOutcomes(flow, outcomes), saved, ids);
			expect(plan([yes, no, { id: 'o-new', label: '', fields: [] }])).toEqual({ problem: 'Name every output to save.' });
			expect(plan([yes, { ...no, label: 'any' }])).toEqual({ problem: "An output can't be called Any. Rename it to save." });
			expect(plan([yes, { ...no, label: 'No\u0000pe' }])).toEqual({ problem: "An output name can't contain a NUL character. Rename it to save." });
			// At most 50 characters once trimmed, counted as the server does (an emoji is one).
			const long = 'x'.repeat(51);
			expect(plan([yes, { ...no, label: long }])).toEqual({ problem: `Output names are at most 50 characters. Shorten “${long}” to save.` });
			expect(plan([yes, { ...no, label: ` ${'😀'.repeat(50)} ` }])).not.toHaveProperty('problem');
			// At most 20 answers.
			const many = Array.from({ length: 21 }, (_, i) => ({ id: `o-${i}`, label: `Output ${i}`, fields: [] }));
			expect(plan(many)).toEqual({ problem: 'A step has at most 20 outputs. Remove one to save.' });
			expect(plan(many.slice(0, 20))).not.toHaveProperty('problem');
			// The count is checked before a blank name, as the server does (IMM-3197).
			expect(plan([...many, { id: 'o-blank', label: '', fields: [] }])).toEqual({ problem: 'A step has at most 20 outputs. Remove one to save.' });
		});

		it('saves nothing for Add outcome cancelled before the new one is named', () => {
			const { flow, ids, saved } = loaded([step('a', 0, { output_fields: [field('summary', 'Summary')] })], []);
			const added = withOutcomes(flow, addOutcome(outcomesOf(flow)));
			// The implicit outcome is Done now, but nothing is saved while the new one has no name.
			expect(shape(added)).toEqual([
				['Done', ['Summary']],
				['', []]
			]);
			expect(planSave(added, saved, ids)).toEqual({ problem: 'Name every output to save.' });
			const cancelled = withOutcomes(added, outcomesOf(added).filter((o) => o.label !== ''));
			expect(shape(cancelled)).toEqual([[null, ['Summary']]]);
			expect(opsOf(cancelled, saved, ids)).toEqual([]);
		});

		it('completes on Retry after a failure between the answers write and the fields write', async () => {
			const server = workflowStepsServer([step('a', 0, { output_fields: [field('summary', 'Summary')] })]);
			const { flow, ids, saved } = await reload(server);
			const implicit = outcomesOf(flow)[0];
			const next = withOutcomes(flow, addOutcome([implicit], { id: 'o-rej', label: 'Rejected', fields: [] }));
			const ops = opsOf(next, saved, ids);
			expect(ops).toHaveLength(2);
			// The answers write fails: nothing changed, the retry plans the same.
			server.failNext();
			await expect(applyPlan(ops, saved, ids, server.steps, server.links)).rejects.toBeInstanceOf(SaveFailed);
			expect(opsOf(next, saved, ids)).toEqual(ops);
			// The answers land and the fields write fails: the server holds answers and shared fields for now.
			await applyPlan(ops.slice(0, 1), saved, ids, server.steps, server.links);
			server.failNext();
			await expect(applyPlan(opsOf(next, saved, ids), saved, ids, server.steps, server.links)).rejects.toBeInstanceOf(SaveFailed);
			const done = ids.answers.get(implicit.id)!;
			expect(server.state().steps[0].output_fields).toEqual([field('summary', 'Summary')]);
			// Retry: only the fields are left, the answer's id now known.
			expect(opsOf(next, saved, ids)).toEqual([
				{ op: 'patch', stepId: 'a', body: { output_fields: [field('summary', 'Summary', done)] }, fieldNames: [[implicit.fields[0].id, 'summary']] }
			]);
			await save(next, saved, ids, server);
			expect(server.state().steps[0].output_fields).toEqual([field('summary', 'Summary', done)]);
			expect((await reload(server)).editable).toBe(true);
		});

		it('fails in the person’s words when the server refuses an answer id it never had', async () => {
			const server = workflowStepsServer([decided()]);
			await expect(server.steps.patch('a', { output_fields: [field('summary', 'Summary', 'nope')] })).rejects.toMatchObject({ status: 422 });
			await expect(server.steps.create({ name: 'B', output_fields: [field('summary', 'Summary', YES)] })).rejects.toMatchObject({ status: 422 });
		});
	});

	describe('the fake server', () => {
		it('refuses what the server refuses', async () => {
			const server = workflowStepsServer([decided()]);
			const refused = (body: object) => expect(server.steps.patch('a', body as Parameters<typeof server.steps.patch>[1])).rejects.toMatchObject({ status: 422 });
			await refused({ answers: [{ label: 'x'.repeat(51) }] });
			await refused({ answers: [{ label: 'No\u0000pe' }] });
			await refused({ answers: Array.from({ length: 21 }, (_, i) => ({ label: `A${i}` })) });
			await refused({ answers: [{ id: YES, label: 'Approved' }, { id: YES, label: 'Again' }] });
			await refused({ answers: [{ id: 'ans-yes', label: 'Approved' }] });
			await refused({ output_fields: [field('summary', 'Summary', 'not-a-uuid')] });
			await refused({ output_fields: Array.from({ length: 21 }, (_, i) => field(`f${i}`, `F${i}`)) });
			// Names are unique in the list as sent, even when a removed answer would take one of the two with it.
			await refused({ answers: [{ id: YES, label: 'Approved' }], output_fields: [field('summary', 'Summary', YES), field('summary', 'Summary', NO)] });
			expect(server.state().steps[0]).toEqual(decided());
			const held = await server.steps.patch('a', { answers: [{ id: YES, label: '😀'.repeat(50) }, { label: 'New' }] });
			expect(held.answers![1].id).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/);
		});
	});

	describe('the save journal', () => {
		const memory = () => {
			const m = new Map<string, string>();
			return { m, getItem: (k: string) => m.get(k) ?? null, setItem: (k: string, v: string) => void m.set(k, v), removeItem: (k: string) => void m.delete(k) };
		};

		/** The implicit Summary to Done and Rejected, the fields write failing: the server holds answers and shared fields. */
		async function halfWay(journal?: ReturnType<typeof storedJournal>) {
			const server = workflowStepsServer([step('a', 0, { output_fields: [field('summary', 'Summary')] })]);
			const { flow, ids, saved } = await reload(server);
			const next = withOutcomes(flow, addOutcome(outcomesOf(flow), { id: 'o-rej', label: 'Rejected', fields: [] }));
			const ops = opsOf(next, saved, ids);
			await applyPlan(ops.slice(0, 1), saved, ids, server.steps, server.links, journal);
			server.failNext();
			await expect(applyPlan(ops.slice(1), saved, ids, server.steps, server.links, journal)).rejects.toBeInstanceOf(SaveFailed);
			expect(server.state().steps[0].output_fields).toEqual([field('summary', 'Summary')]);
			return server;
		}

		it('resumes a step left between the two writes on reload, and the next save finishes it', async () => {
			const storage = memory();
			const journal = storedJournal('wf', storage);
			const server = await halfWay(journal);
			expect(journal.read()).toEqual({ a: { summary: 'Done' } });
			const { steps, links } = server.state();
			const { flow, ids, editable, resumed } = fromServer(steps, links, journal.read());
			expect([editable, resumed]).toEqual([true, ['a']]);
			expect(shape(flow)).toEqual([
				['Done', ['Summary']],
				['Rejected', []]
			]);
			expect(outcomesOf(flow).map((o) => o.saved)).toEqual([true, true]);
			const saved: Saved = { steps, links };
			const done = steps[0].answers![0].id;
			const ops = opsOf(flow, saved, ids);
			expect(ops).toEqual([{ op: 'patch', stepId: 'a', body: { output_fields: [field('summary', 'Summary', done)] }, fieldNames: [[outcomesOf(flow)[0].fields[0].id, 'summary']] }]);
			await applyPlan(ops, saved, ids, server.steps, server.links, journal);
			expect(journal.read()).toEqual({});
			expect(storage.m.size).toBe(0);
			expect((await reload(server)).editable).toBe(true);
		});

		it('stays read-only on reload without the journal, or with an entry that does not match', async () => {
			const server = await halfWay();
			const { steps, links } = server.state();
			expect(fromServer(steps, links).editable).toBe(false);
			expect(fromServer(steps, links, {}).editable).toBe(false);
			// A label that is not one of the answers, or other field names.
			expect(fromServer(steps, links, { a: { summary: 'Approved' } }).editable).toBe(false);
			expect(fromServer(steps, links, { a: { summary: 'Done', other: 'Done' } }).editable).toBe(false);
			expect(fromServer(steps, links, { a: {} }).editable).toBe(false);
			// Labels match ignoring case, as answers do.
			expect(fromServer(steps, links, { a: { summary: 'done' } }).resumed).toEqual(['a']);
			// A step that is not half way takes no entry.
			expect(fromServer([decided()], [], { a: { summary: 'Rejected' } }).resumed).toEqual([]);
		});

		it('writes the entry before the first write and clears it once the fields land; keeps only what it is told', async () => {
			const storage = memory();
			const journal = storedJournal('wf', storage);
			const server = workflowStepsServer([step('a', 0, { output_fields: [field('summary', 'Summary')] })]);
			const { flow, ids, saved } = await reload(server);
			const next = withOutcomes(flow, addOutcome(outcomesOf(flow), { id: 'o-rej', label: 'Rejected', fields: [] }));
			const realWrite = journal.write;
			// The journal write goes in the server's call log, to show its place among the patches.
			const write = vi.spyOn(journal, 'write').mockImplementation((id, fields) => {
				server.calls.push(['journal', id]);
				realWrite(id, fields);
			});
			await applyPlan(opsOf(next, saved, ids), saved, ids, server.steps, server.links, journal);
			expect(write).toHaveBeenCalledWith('a', { summary: 'Done' });
			// IMM-3197: the journal write comes before the first patch.
			const order = server.calls.map((c) => c[0]);
			expect(order.indexOf('journal')).toBeGreaterThanOrEqual(0);
			expect(order.indexOf('journal')).toBeLessThan(order.indexOf('patch'));
			expect(journal.read()).toEqual({});
			// Stale entries go on load; a broken value reads as none.
			journal.write('gone', { x: 'Y' });
			journal.write('a', { summary: 'Done' });
			journal.keep(['a']);
			expect(journal.read()).toEqual({ a: { summary: 'Done' } });
			storage.setItem('huddle.workflowEditor.saveJournal.wf', 'not json');
			expect(journal.read()).toEqual({});
			storage.setItem('huddle.workflowEditor.saveJournal.wf', JSON.stringify({ a: { summary: 1 } }));
			expect(journal.read()).toEqual({});
		});
	});
});

describe('groups as splits and joins (IMM-3190)', () => {
	type Server = ReturnType<typeof workflowStepsServer>;
	const abcd = () => [step('a', 0), step('b', 1), step('c', 2), step('d', 3)];
	const plain = () => [link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'd')];
	const G = 'bbbbbbbb-0000-4000-8000-000000000001';
	const group = (id = G, label = 'Group 1') => ({ id, label, color: 'gray' }) as NonNullable<Saved['groups']>[number];

	/** Loads what the fake server holds, as the page does. */
	function reload(server: Server) {
		const saved = server.state() as Saved;
		return { ...fromServer(saved.steps, saved.links), saved };
	}

	/** Saves the flow to the fake server, checks the next plan is empty, and returns the ops. */
	async function save(flow: Flow, saved: Saved, ids: Ids, server: Server) {
		const ops = opsOf(flow, saved, ids);
		await applyPlan(ops, saved, ids, server.steps, server.links, undefined, server.groups);
		expect(opsOf(flow, saved, ids)).toEqual([]);
		return ops;
	}

	/** Rows by step title: a plain row is its title, a group its mode and titles. */
	const rows = (flow: Flow) => flow.rows.map((r) => (r.steps.length > 1 ? { [modeOf(r)]: r.steps.map((s) => s.title) } : r.steps[0].title));

	/** What the server holds: steps in order as `name (kind, group label)` and Any links as `from > to`. */
	function held(server: Server) {
		const { steps, links, groups } = server.state();
		const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
		return {
			steps: steps.map((s) => [s.name, s.kind, s.group_id ? groups.find((g) => g.id === s.group_id)!.label : null]),
			links: links.map((l) => `${name(l.from_step_id)} > ${name(l.to_step_id)}`).sort()
		};
	}

	/** The fake server's graph warnings, as `kind/step name`. */
	async function warned(server: Server) {
		const { steps } = server.state();
		return (await server.links.list()).validation.warnings!.map((w) => `${w.kind}/${steps.find((s) => s.id === w.step_id)?.name}`);
	}

	/** A, then B and C as a group in the given mode, then D. */
	function grouped(mode: 'parallel' | 'sequential' = 'parallel') {
		const server = workflowStepsServer(abcd(), plain());
		const { flow, ids, saved } = reload(server);
		const next = updateRow(moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' }), 'row-2', { mode });
		forgetGone(next, ids);
		return { server, flow: next, ids, saved };
	}

	it('saves a sequential group as a chain of its steps in one server group, and loads it back', async () => {
		const { server, flow, ids, saved } = grouped('sequential');
		const ops = await save(flow, saved, ids, server);
		expect(ops).toEqual([
			{ op: 'group', rowId: 'row-2', label: 'Group 1' },
			{ op: 'member', stepId: 'b', rowId: 'row-2' },
			{ op: 'member', stepId: 'c', rowId: 'row-2' }
		]);
		expect(held(server)).toEqual({
			steps: [
				['A', 'prompt', null],
				['B', 'prompt', 'Group 1'],
				['C', 'prompt', 'Group 1'],
				['D', 'prompt', null]
			],
			links: ['A > B', 'B > C', 'C > D']
		});
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual(['A', { sequential: ['B', 'C'] }, 'D']);
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
	});

	it('saves a parallel group as a split to its steps and a hidden join after them, and loads it back without the join', async () => {
		const { server, flow, ids, saved } = grouped();
		await save(flow, saved, ids, server);
		expect(held(server)).toEqual({
			steps: [
				['A', 'prompt', null],
				['B', 'prompt', 'Group 1'],
				['C', 'prompt', 'Group 1'],
				['Join: Group 1', 'join', null],
				['D', 'prompt', null]
			],
			links: ['A > B', 'A > C', 'B > Join: Group 1', 'C > Join: Group 1', 'Join: Group 1 > D']
		});
		// A keeps its link to B and adds C: a set would replace it.
		expect(server.calls.filter((c) => c[0] === 'link' && c[1] === 'a')).toEqual([['link', 'a', null, 'c', true]]);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'D']);
		expect(back.flow.rows.flatMap((r) => r.steps).map((s) => s.title)).not.toContain('Join: Group 1');
		expect(back.ids.steps.get(joinKey('row-2'))).toBe(server.state().steps[3].id);
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
	});

	it('starts a parallel first row from a hidden start join at position 0, and ends a parallel last row at its join', async () => {
		const server = workflowStepsServer(abcd(), plain());
		const { flow, ids, saved } = reload(server);
		// A and B in parallel first; C and D in parallel last.
		const next = moveStep(moveStep(flow, 'b', { kind: 'beside', stepId: 'a', side: 'after' }), 'd', { kind: 'beside', stepId: 'c', side: 'after' });
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(held(server)).toEqual({
			steps: [
				['Start: Group 1', 'join', null],
				['A', 'prompt', 'Group 1'],
				['B', 'prompt', 'Group 1'],
				['Join: Group 1', 'join', null],
				['C', 'prompt', 'Group 2'],
				['D', 'prompt', 'Group 2'],
				['Join: Group 2', 'join', null]
			],
			links: [
				'A > Join: Group 1',
				'B > Join: Group 1',
				'C > Join: Group 2',
				'D > Join: Group 2',
				'Join: Group 1 > C',
				'Join: Group 1 > D',
				'Start: Group 1 > A',
				'Start: Group 1 > B'
			]
		});
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual([{ parallel: ['A', 'B'] }, { parallel: ['C', 'D'] }]);
		expect(back.ids.steps.has(startKey('row-1'))).toBe(true);
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
		// The start join is a start split: no graph warning names it.
		expect(await warned(server)).toEqual([]);
	});

	it('gives the hidden start a numbered name when a step is called Start: Group 1', async () => {
		const server = workflowStepsServer(abcd(), plain());
		const { flow, ids, saved } = reload(server);
		const next = updateStep(moveStep(flow, 'b', { kind: 'beside', stepId: 'a', side: 'after' }), 'd', { title: 'Start: Group 1' });
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(held(server).steps.map((s) => s[0])).toEqual(['Start: Group 1 2', 'A', 'B', 'Join: Group 1', 'C', 'Start: Group 1']);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual([{ parallel: ['A', 'B'] }, 'C', 'Start: Group 1']);
		expect(await warned(server)).toEqual([]);
	});

	it('adds a hidden start when a reorder makes a parallel row first', async () => {
		const { server, flow, ids, saved } = grouped();
		await save(flow, saved, ids, server);
		const at = reload(server);
		const next = moveStep(at.flow, 'a', { kind: 'row', before: null });
		forgetGone(next, at.ids);
		await save(next, at.saved, at.ids, server);
		expect(held(server)).toEqual({
			steps: [
				['Start: Group 1', 'join', null],
				['B', 'prompt', 'Group 1'],
				['C', 'prompt', 'Group 1'],
				['Join: Group 1', 'join', null],
				['D', 'prompt', null],
				['A', 'prompt', null]
			],
			links: ['B > Join: Group 1', 'C > Join: Group 1', 'D > A', 'Join: Group 1 > D', 'Start: Group 1 > B', 'Start: Group 1 > C']
		});
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual([{ parallel: ['B', 'C'] }, 'D', 'A']);
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
		expect(await warned(server)).toEqual([]);
	});

	it('saves two parallel groups in a row, the first join splitting to the second group', async () => {
		const server = workflowStepsServer([...abcd(), step('e', 4), step('f', 5)], [...plain(), link('l4', 'd', 'e'), link('l5', 'e', 'f')]);
		const { flow, ids, saved } = reload(server);
		const next = moveStep(moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' }), 'e', { kind: 'beside', stepId: 'd', side: 'after' });
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(held(server).links).toEqual([
			'A > B',
			'A > C',
			'B > Join: Group 1',
			'C > Join: Group 1',
			'D > Join: Group 2',
			'E > Join: Group 2',
			'Join: Group 1 > D',
			'Join: Group 1 > E',
			'Join: Group 2 > F'
		]);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual(['A', { parallel: ['B', 'C'] }, { parallel: ['D', 'E'] }, 'F']);
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
		expect(await warned(server)).toEqual([]);
	});

	it('saves a parallel group after a sequential one', async () => {
		const server = workflowStepsServer([...abcd(), step('e', 4)], [...plain(), link('l4', 'd', 'e')]);
		const { flow, ids, saved } = reload(server);
		let next = moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		next = updateRow(next, 'row-2', { mode: 'sequential' });
		next = moveStep(next, 'e', { kind: 'beside', stepId: 'd', side: 'after' });
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(held(server).links).toEqual(['A > B', 'B > C', 'C > D', 'C > E', 'D > Join: Group 2', 'E > Join: Group 2']);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual(['A', { sequential: ['B', 'C'] }, { parallel: ['D', 'E'] }]);
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
		expect(await warned(server)).toEqual([]);
	});

	it('gives a new row that reuses a gone group row’s id a new group and join, removing the old ones', async () => {
		const server = workflowStepsServer(abcd(), plain());
		const first = reload(server);
		// A, B, then C and D in parallel as row-3, the last row id.
		let next = moveStep(first.flow, 'd', { kind: 'beside', stepId: 'c', side: 'after' });
		forgetGone(next, first.ids);
		await save(next, first.saved, first.ids, server);
		const at = reload(server);
		const oldGroup = at.ids.groups.get('row-3')!;
		const oldJoin = at.ids.steps.get(joinKey('row-3'))!;
		next = deleteStep(at.flow, 'c');
		forgetGone(next, at.ids);
		next = deleteStep(next, 'd');
		forgetGone(next, at.ids);
		expect(at.ids.steps.has(joinKey('row-3'))).toBe(false);
		next = addStep(next);
		forgetGone(next, at.ids);
		next = addStep(next);
		forgetGone(next, at.ids);
		expect(next.rows.map((r) => r.id)).toEqual(['row-1', 'row-2', 'row-3', 'row-4']);
		next = moveStep(next, next.rows[3].steps[0].id, { kind: 'beside', stepId: next.rows[2].steps[0].id, side: 'after' });
		forgetGone(next, at.ids);
		expect(at.ids.groups.get('row-3')).toBeUndefined();
		const ops = await save(next, at.saved, at.ids, server);
		expect(ops).toContainEqual({ op: 'ungroup', groupId: oldGroup });
		expect(ops).toContainEqual({ op: 'remove', serverId: oldJoin });
		expect(ops).toContainEqual({ op: 'group', rowId: 'row-3', label: 'Group 2' });
		expect(server.state().groups.map((g) => g.label)).toEqual(['Group 2']);
		expect(rows(reload(server).flow)).toEqual(['A', 'B', { parallel: ['New step', 'New step 2'] }]);
	});

	it('cuts a hidden step’s name to 100 characters whatever its number', () => {
		const label = 'x'.repeat(100);
		for (const n of [1, 2, 10, 1000, 10000]) {
			const name = hiddenName('Start: ', label, n);
			expect(Array.from(name)).toHaveLength(100);
			expect(name.endsWith(n === 1 ? 'x' : ` ${n}`)).toBe(true);
		}
		expect(hiddenName('Join: ', 'Group 1', 3)).toBe('Join: Group 1 3');
	});

	it('pauses when the parallel groups would open more branches than a run holds', () => {
		// 10 parallel groups of 10 steps: 100 branches besides the root, one past the engine's 100.
		const many = Array.from({ length: 100 }, (_, i) => step(`s${i}`, i));
		const { flow, ids, saved } = loaded(many, many.slice(1).map((s, i) => link(`l${i}`, many[i].id, s.id)));
		let next = flow;
		for (let g = 0; g < 10; g++) for (let i = 1; i < 10; i++) next = moveStep(next, `s${g * 10 + i}`, { kind: 'beside', stepId: `s${g * 10 + i - 1}`, side: 'after' });
		expect(next.rows).toHaveLength(10);
		expect(planSave(next, saved, ids)).toEqual({ problem: 'A run has room for at most 99 parallel steps in all, and these groups have 100. Move some out of a parallel group to save.' });
		next = moveStep(next, 's99', { kind: 'row', before: null });
		expect('ops' in planSave(next, saved, ids)).toBe(true);
	});

	it('drops the start join once the first row is no longer a parallel group', async () => {
		const server = workflowStepsServer(abcd(), plain());
		const first = reload(server);
		const next = moveStep(first.flow, 'b', { kind: 'beside', stepId: 'a', side: 'after' });
		forgetGone(next, first.ids);
		await save(next, first.saved, first.ids, server);
		const back = reload(server);
		const seq = updateRow(back.flow, 'row-1', { mode: 'sequential' });
		await save(seq, back.saved, back.ids, server);
		expect(held(server).steps.map((s) => s[0])).toEqual(['A', 'B', 'C', 'D']);
		expect(held(server).links).toEqual(['A > B', 'B > C', 'C > D']);
		expect(rows(reload(server).flow)).toEqual([{ sequential: ['A', 'B'] }, 'C', 'D']);
	});

	it('switches a group between parallel and sequential, creating and removing its join', async () => {
		const { server, flow, ids, saved } = grouped();
		await save(flow, saved, ids, server);
		let at = reload(server);
		const joinId = at.ids.steps.get(joinKey('row-2'));
		const ops = await save(updateRow(at.flow, 'row-2', { mode: 'sequential' }), at.saved, at.ids, server);
		expect(ops[0]).toEqual({ op: 'remove', serverId: joinId });
		expect(held(server).links).toEqual(['A > B', 'B > C', 'C > D']);
		expect(held(server).steps.map((s) => s[2])).toEqual([null, 'Group 1', 'Group 1', null]);
		at = reload(server);
		expect(rows(at.flow)).toEqual(['A', { sequential: ['B', 'C'] }, 'D']);
		await save(updateRow(at.flow, 'row-2', { mode: 'parallel' }), at.saved, at.ids, server);
		expect(held(server).links).toEqual(['A > B', 'A > C', 'B > Join: Group 1', 'C > Join: Group 1', 'Join: Group 1 > D']);
		expect(rows(reload(server).flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'D']);
	});

	it('adds a step to a parallel group and takes one out, keeping its join', async () => {
		const { server, flow, ids, saved } = grouped();
		await save(flow, saved, ids, server);
		let at = reload(server);
		const joinId = at.ids.steps.get(joinKey('row-2'));
		const added = moveStep(at.flow, 'd', { kind: 'beside', stepId: 'c', side: 'after' });
		forgetGone(added, at.ids);
		const ops = await save(added, at.saved, at.ids, server);
		// A keeps its two links and gains one; D leaves the end and goes to the join.
		expect(ops.filter((o) => o.op === 'link' || o.op === 'unlink')).toEqual([
			{ op: 'link', stepId: 'a', to: 'd', add: true },
			{ op: 'link', stepId: 'd', to: joinKey('row-2') },
			{ op: 'unlink', linkId: expect.any(String) }
		]);
		expect(held(server).links).toEqual(['A > B', 'A > C', 'A > D', 'B > Join: Group 1', 'C > Join: Group 1', 'D > Join: Group 1']);
		at = reload(server);
		expect(rows(at.flow)).toEqual(['A', { parallel: ['B', 'C', 'D'] }]);
		const out = moveStep(at.flow, 'c', { kind: 'row', before: null });
		forgetGone(out, at.ids);
		await save(out, at.saved, at.ids, server);
		expect(held(server).links).toEqual(['A > B', 'A > D', 'B > Join: Group 1', 'D > Join: Group 1', 'Join: Group 1 > C']);
		expect(server.state().steps.find((s) => s.name === 'C')!.group_id ?? null).toBeNull();
		at = reload(server);
		expect(rows(at.flow)).toEqual(['A', { parallel: ['B', 'D'] }, 'C']);
		expect(at.ids.steps.get(joinKey('row-2'))).toBe(joinId);
	});

	it('ungroups a row left with one step: the server group goes, the join goes, and the steps chain again', async () => {
		const { server, flow, ids, saved } = grouped();
		await save(flow, saved, ids, server);
		const at = reload(server);
		const alone = moveStep(at.flow, 'c', { kind: 'row', before: 'row-3' });
		forgetGone(alone, at.ids);
		const ops = await save(alone, at.saved, at.ids, server);
		expect(ops.filter((o) => o.op === 'ungroup' || o.op === 'member' || o.op === 'remove').map((o) => o.op)).toEqual(['remove', 'ungroup']);
		expect(server.state().groups).toEqual([]);
		expect(held(server)).toEqual({
			steps: [
				['A', 'prompt', null],
				['B', 'prompt', null],
				['C', 'prompt', null],
				['D', 'prompt', null]
			],
			links: ['A > B', 'B > C', 'C > D']
		});
		expect(rows(reload(server).flow)).toEqual(['A', 'B', 'C', 'D']);
	});

	it('mixes groups with plain rows and steps with outcomes: answers follow Any into the join', async () => {
		const YES = 'aaaaaaaa-0000-4000-8000-000000000001';
		const NO = 'aaaaaaaa-0000-4000-8000-000000000002';
		const decided = step('b', 1, {
			answers: [
				{ id: YES, label: 'Approved', condition: '' },
				{ id: NO, label: 'Rejected', condition: '' }
			] as WorkflowStep['answers'],
			output_fields: [{ name: 'reason', label: 'Reason', type: 'text', description: '', answer_id: NO }]
		});
		const server = workflowStepsServer([step('a', 0), decided, step('c', 2), step('d', 3), step('e', 4)], [...plain(), link('l4', 'd', 'e')]);
		const { flow, ids, saved } = reload(server);
		// A, B with C in parallel, D, then E. B's outcomes stay answers with no links of their own.
		const next = moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(server.state().links.every((l) => l.answer_id === null)).toBe(true);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(rows(back.flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'D', 'E']);
		expect(back.flow.rows[1].steps[0].outcomes.map((o) => [o.label, o.fields.map((f) => f.label)])).toEqual([
			['Approved', []],
			['Rejected', ['Reason']]
		]);
		// An outcome added to a member saves as an answer and changes no link.
		const more = updateStep(back.flow, 'b', { outcomes: [...back.flow.rows[1].steps[0].outcomes, { id: 'o-new', label: 'Later', fields: [] }] });
		const ops = await save(more, back.saved, back.ids, server);
		expect(ops.map((o) => o.op)).toEqual(['patch']);
		expect(rows(reload(server).flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'D', 'E']);
	});

	it('renames a hidden join out of the way of a step that takes its name', async () => {
		const { server, flow, ids, saved } = grouped();
		await save(flow, saved, ids, server);
		const at = reload(server);
		await save(updateStep(at.flow, 'd', { title: 'join: group 1' }), at.saved, at.ids, server);
		expect(held(server).steps.map((s) => s[0])).toEqual(['A', 'B', 'C', 'Join: Group 1 2', 'join: group 1']);
		expect(rows(reload(server).flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'join: group 1']);
	});

	it('completes on Retry after a failure part way through saving a group', async () => {
		const { server, flow, ids, saved } = grouped();
		const ops = opsOf(flow, saved, ids);
		server.failNext();
		await expect(applyPlan(ops, saved, ids, server.steps, server.links, undefined, server.groups)).rejects.toBeInstanceOf(SaveFailed);
		await save(flow, saved, ids, server);
		expect(server.state().groups).toHaveLength(1);
		expect(rows(reload(server).flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'D']);
	});

	it('pauses on a parallel group of more than 10 steps', () => {
		const many = Array.from({ length: 12 }, (_, i) => step(`s${i}`, i));
		const { flow, ids, saved } = loaded(many, many.slice(1).map((s, i) => link(`l${i}`, many[i].id, s.id)));
		let next = flow;
		for (let i = 2; i < 12; i++) next = moveStep(next, `s${i}`, { kind: 'beside', stepId: 's1', side: 'after' });
		expect(planSave(next, saved, ids)).toEqual({ problem: 'A parallel group runs at most 10 steps. Move one out to save.' });
		next = moveStep(next, 's11', { kind: 'row', before: null });
		expect('ops' in planSave(next, saved, ids)).toBe(true);
	});

	describe('fromServer', () => {
		const J = step('j', 3, { kind: 'join', name: 'Join', prompt: '' });
		const inG = (s: WorkflowStep) => ({ ...s, group_id: G });

		it('loads a parallel group by its split, members and join, with the join hidden', () => {
			const steps = [step('a', 0), inG(step('b', 1)), inG(step('c', 2)), J, step('d', 4)];
			const links = [link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j'), link('l5', 'j', 'd')];
			const { flow, ids, editable } = fromServer(steps, links);
			expect(editable).toBe(true);
			expect(rows(flow)).toEqual(['A', { parallel: ['B', 'C'] }, 'D']);
			expect(ids.groups.get('row-2')).toBe(G);
			expect(ids.steps.get(joinKey('row-2'))).toBe('j');
			expect(opsOf(flow, { steps, links, groups: [group()] }, ids)).toEqual([]);
		});

		it.each([
			['a classic group around steps that are not one row', [step('a', 0), inG(step('b', 1)), step('c', 2), inG(step('d', 3))], plain()],
			['a group of one step', [step('a', 0), inG(step('b', 1)), step('c', 2), step('d', 3)], plain()],
			['a join no group owns', [step('a', 0), step('b', 1), J], [link('l1', 'a', 'j'), link('l2', 'j', 'b')]],
			['a split to steps in no group', [step('a', 0), step('b', 1), step('c', 2), J], [link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j')]],
			[
				'members going to different joins',
				[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), J, step('k', 4, { kind: 'join', prompt: '' })],
				[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'k')]
			],
			['a split to part of a group', [step('a', 0), inG(step('b', 1)), inG(step('c', 2)), inG(step('d', 3)), J], [link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j'), link('l5', 'd', 'j')]],
			['a join in a group', [step('a', 0), inG(step('b', 1)), inG(step('c', 2)), { ...J, group_id: G }], [link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j')]],
			['a start join with one target', [{ ...J, position: 0 }, step('a', 1)], [link('l1', 'j', 'a')]],
			[
				'a member with a second link',
				[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), J, step('d', 4)],
				[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l6', 'b', 'd'), link('l4', 'c', 'j'), link('l5', 'j', 'd')]
			],
			[
				'one join shared by two groups',
				[step('a', 0), inG(step('b', 1)), inG(step('c', 2)), J, { ...step('d', 4), group_id: 'g2' }, { ...step('e', 5), group_id: 'g2' }],
				[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j'), link('l5', 'j', 'd'), link('l6', 'j', 'e'), link('l7', 'd', 'j'), link('l8', 'e', 'j')]
			]
		])('shows %s read-only', (_, steps, links) => {
			expect(fromServer(steps as WorkflowStep[], links).editable).toBe(false);
		});
	});

	describe('the fake server', () => {
		it('holds links, joins and groups to the server’s rules', async () => {
			const server = workflowStepsServer(abcd(), []);
			const status = (p: Promise<unknown>, code: number) => expect(p).rejects.toMatchObject({ status: code });
			await server.links.set('a', null, 'b');
			await status(server.links.set('a', null, 'b', true), 409);
			await status(server.links.set('a', null, null, true), 422);
			await server.links.set('d', null, null);
			await status(server.links.set('d', null, 'a', true), 422);
			await status(server.links.set('zz', null, 'a'), 422);
			await status(server.links.set('a', null, 'zz'), 422);
			await status(server.links.set('a', 'not-an-answer', 'b'), 422);
			for (let i = 0; i < 9; i++) await server.steps.create({ name: `X${i}` }).then((s) => server.links.set('a', null, s.id, true));
			const eleventh = await server.steps.create({ name: 'X10' });
			await status(server.links.set('a', null, eleventh.id, true), 422);
			// Without add, a link replaces the output's.
			await server.links.set('a', null, 'c');
			expect(server.state().links.filter((l) => l.from_step_id === 'a').map((l) => l.to_step_id)).toEqual(['c']);
			// An added target is distinct from the one the replace left.
			await status(server.links.set('a', null, 'c', true), 409);
			await status(server.links.remove('gone'), 404);
			await status(server.steps.create({ name: 'b' }), 409);
			await status(server.steps.create({ name: 'J', kind: 'join', prompt: 'no' }), 422);
			const join = await server.steps.create({ name: 'J', kind: 'join' });
			await status(server.steps.patch(join.id, { kind: 'prompt' }), 422);
			await status(server.steps.patch('a', { name: 'J' }), 409);
			await status(server.steps.patch('a', { group_id: G }), 422);
			await status(server.steps.patch('a', { position: 99 }), 422);
			await status(server.groups.create({ label: '  ' }), 422);
			const g = await server.groups.create({ label: ' Group 1 ' });
			expect(g.label).toBe('Group 1');
			expect((await server.steps.patch('a', { group_id: g.id })).group_id).toBe(g.id);
			await server.groups.remove(g.id);
			expect(server.state().steps.find((s) => s.id === 'a')!.group_id).toBeNull();
			await status(server.groups.remove(g.id), 404);
		});

		it('holds a join rule to the server’s rules (IMM-3193)', async () => {
			const server = workflowStepsServer(abcd(), []);
			const status = (p: Promise<unknown>, code: number) => expect(p).rejects.toMatchObject({ status: code });
			const bad = (v: unknown) => v as WorkflowStep['join_rule'];
			const join = await server.steps.create({ name: 'J', kind: 'join', join_rule: 'first' });
			expect(join.join_rule).toBe('first');
			expect((await server.steps.create({ name: 'K', kind: 'join' })).join_rule).toBe('all_succeed');
			await status(server.steps.create({ name: 'L', kind: 'join', join_rule: bad('any') }), 422);
			await status(server.steps.patch(join.id, { join_rule: bad('sometimes') }), 422);
			await status(server.steps.patch(join.id, { join_rule: bad(null) }), 422);
			expect((await server.steps.patch(join.id, { join_rule: 'all_finish' })).join_rule).toBe('all_finish');
			// A step of another kind takes only all_succeed.
			await status(server.steps.patch('a', { join_rule: 'first' }), 422);
			await status(server.steps.create({ name: 'P', join_rule: 'all_finish' }), 422);
			expect((await server.steps.patch('a', { join_rule: 'all_succeed' })).join_rule).toBe('all_succeed');
		});

		it('warns of a join with no split upstream, except a start split, as the server does', async () => {
			const J = step('j', 0, { kind: 'join', name: 'Start', prompt: '' });
			const one = workflowStepsServer([J, step('a', 1), step('b', 2)], [link('l1', 'j', 'a'), link('l2', 'a', 'b')]);
			expect(await warned(one)).toEqual(['join_without_split/Start']);
			const split = workflowStepsServer([J, step('a', 1), step('b', 2)], [link('l1', 'j', 'a'), link('l2', 'j', 'b')]);
			expect(await warned(split)).toEqual([]);
			const later = workflowStepsServer([step('a', 0), { ...J, position: 1 }, step('b', 2), step('c', 3)], [link('l1', 'a', 'j'), link('l2', 'j', 'b'), link('l3', 'j', 'c')]);
			expect(await warned(later)).toEqual(['join_without_split/Start']);
		});

		it('warns of a loop with no way out and of an unreachable step, as the server does (IMM-3194)', async () => {
			const loop = (links: WorkflowStepLink[], answers = [{ id: 'x', label: 'Done', condition: '' }]) => workflowStepsServer([step('a', 0), step('b', 1, { answers })], links);
			// B loops on itself and its Done answer follows Any back round: nothing ends the run.
			expect(await warned(loop([link('l1', 'a', 'b'), link('l2', 'b', 'b')]))).toEqual(['no_exit/A', 'no_exit/B']);
			// An End link on Done is the way out; an unlinked Any alone is another.
			expect(await warned(loop([link('l1', 'a', 'b'), link('l2', 'b', 'b'), link('l3', 'b', null, 'x')]))).toEqual([]);
			expect(await warned(loop([link('l1', 'a', 'b')]))).toEqual([]);
			// A step nothing links to is unreachable.
			expect(await warned(workflowStepsServer([step('a', 0), step('b', 1)], []))).toEqual(['unreachable/B']);
		});
	});

	describe('the fan-in rule on the join (IMM-3193)', () => {
		/** Each step's join rule as the server holds it, by name, for the steps that are joins. */
		const rules = (server: Server) => Object.fromEntries(server.state().steps.filter((s) => s.kind === 'join').map((s) => [s.name, s.join_rule]));

		it('saves a parallel group’s rule on its join only, and loads each rule back', async () => {
			for (const rule of ['all_succeed', 'all_finish', 'first'] as const) {
				const { server, flow, ids, saved } = grouped();
				const ops = await save(updateRow(flow, 'row-2', { waitFor: rule }), saved, ids, server);
				const create = ops.find((o) => o.op === 'create' && o.stepId === joinKey('row-2'));
				// The default is not sent.
				expect(create).toMatchObject({ body: rule === 'all_succeed' ? { name: 'Join: Group 1', kind: 'join' } : { name: 'Join: Group 1', kind: 'join', join_rule: rule } });
				expect(rules(server)).toEqual({ 'Join: Group 1': rule });
				const back = reload(server);
				expect(back.editable).toBe(true);
				expect(waitForOf(back.flow.rows[1])).toBe(rule);
				expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
			}
		});

		it('never puts the rule on a first group’s hidden start', async () => {
			const server = workflowStepsServer(abcd(), plain());
			const { flow, ids, saved } = reload(server);
			const next = updateRow(moveStep(flow, 'b', { kind: 'beside', stepId: 'a', side: 'after' }), 'row-1', { waitFor: 'first' });
			forgetGone(next, ids);
			await save(next, saved, ids, server);
			expect(rules(server)).toEqual({ 'Start: Group 1': 'all_succeed', 'Join: Group 1': 'first' });
			const back = reload(server);
			expect(waitForOf(back.flow.rows[0])).toBe('first');
			expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
		});

		it('patches only the join when the rule changes', async () => {
			const { server, flow, ids, saved } = grouped();
			await save(flow, saved, ids, server);
			const back = reload(server);
			const ops = await save(updateRow(back.flow, 'row-2', { waitFor: 'all_finish' }), back.saved, back.ids, server);
			expect(ops).toEqual([{ op: 'patch', stepId: joinKey('row-2'), body: { join_rule: 'all_finish' }, fieldNames: [] }]);
			expect(rules(server)).toEqual({ 'Join: Group 1': 'all_finish' });
			const again = await save(updateRow(back.flow, 'row-2', { waitFor: 'all_succeed' }), back.saved, back.ids, server);
			expect(again).toEqual([{ op: 'patch', stepId: joinKey('row-2'), body: { join_rule: 'all_succeed' }, fieldNames: [] }]);
		});

		it('drops the rule with the join when the group turns sequential', async () => {
			const { server, flow, ids, saved } = grouped();
			await save(updateRow(flow, 'row-2', { waitFor: 'first' }), saved, ids, server);
			const back = reload(server);
			await save(updateRow(back.flow, 'row-2', { mode: 'sequential', waitFor: undefined }), back.saved, back.ids, server);
			expect(rules(server)).toEqual({});
			const seq = reload(server);
			expect(rows(seq.flow)).toEqual(['A', { sequential: ['B', 'C'] }, 'D']);
			expect(seq.flow.rows[1].waitFor).toBeUndefined();
		});

		it('forgets the rule when a group shrinks to one step, so a regrouped join starts at all succeed', async () => {
			const { server, flow, ids, saved } = grouped();
			const set = updateRow(flow, 'row-2', { waitFor: 'first' });
			const one = moveStep(set, 'c', { kind: 'row', before: null });
			expect(one.rows[1].waitFor).toBeUndefined();
			const again = moveStep(one, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
			forgetGone(again, ids);
			await save(again, saved, ids, server);
			expect(rules(server)).toEqual({ 'Join: Group 1': 'all_succeed' });
			expect(waitForOf(reload(server).flow.rows[1])).toBe('all_succeed');
		});

		it('loads a start with a rule other than all succeed read-only: the editor never makes one', () => {
			const S = step('s', 0, { kind: 'join', name: 'Start: Group 1', prompt: '', join_rule: 'first' });
			const J = step('j', 3, { kind: 'join', name: 'Join: Group 1', prompt: '' });
			const inG = (x: WorkflowStep) => ({ ...x, group_id: G });
			const steps = [S, inG(step('a', 1)), inG(step('b', 2)), J];
			const links = [link('l1', 's', 'a'), link('l2', 's', 'b'), link('l3', 'a', 'j'), link('l4', 'b', 'j')];
			expect(fromServer(steps, links).editable).toBe(false);
			expect(fromServer([{ ...S, join_rule: 'all_succeed' }, ...steps.slice(1)], links).editable).toBe(true);
		});
	});
});

describe('for-each steps (IMM-3191)', () => {
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
	const source = (name = 'A') => step('a', 0, { name, output_fields: [items] });
	const forEach = (extra: Partial<WorkflowStep> = {}) =>
		step('fe', 1, { name: 'For each Items', kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 2, call_workflow_id: W, input_map: { issue: '{{item}}', extra: 'x' }, ...extra });
	const threeSteps = () => [source(), forEach(), step('c', 2)];
	const threeLinks = [link('l1', 'a', 'fe'), link('l2', 'fe', 'c')];

	it('loads a for_each over an earlier step’s list field as a container, keeping its mapping, with nothing to save', () => {
		const { flow, ids, editable } = fromServer(threeSteps(), threeLinks);
		expect(editable).toBe(true);
		expect(flow.rows.map((r) => r.steps.map((s) => s.id))).toEqual([['a'], [], ['c']]);
		// IMM-3225 (ADR 0006 3.6): the call form loads as a body holding one yielding Workflow step, numbered after the top level.
		const call = { id: 'row-2:call', title: 'Workflow step', prompt: '', outcomes: [], kind: 'workflow', callWorkflowId: W, inputMap: { issue: '{{item}}', extra: 'x' }, yield: true };
		expect(flow.rows[1].forEach).toEqual({ stepId: 'a', fieldId: 'saved-a-items', concurrency: 2, workflowId: null, inputMap: {}, name: 'For each Items', body: [{ id: 'row-4', steps: [call] }] });
		expect(ids.steps.get(flow.rows[1].id)).toBe('fe');
		expect(ids.steps.has(callKey('row-2'))).toBe(false);
		expect(opsOf(flow, { steps: threeSteps(), links: threeLinks }, ids)).toEqual([]);
	});

	it.each([
		['a list path naming a later step', [step('a', 0), forEach({ list_path: 'steps.c.output.items' }), step('c', 2, { output_fields: [items] })]],
		['a field the step does not declare', [source(), forEach({ list_path: 'steps.a.output.other' }), step('c', 2)]],
		['a field that is not a list', [step('a', 0, { output_fields: [{ ...items, type: 'text' }] }), forEach(), step('c', 2)]],
		['a path outside output', [source(), forEach({ list_path: 'steps.a.answer' }), step('c', 2)]],
		['no list path', [source(), forEach({ list_path: '' }), step('c', 2)]],
		['two steps with that slug', [source(), forEach(), step('c', 2, { name: 'a!' })]],
		['answers on a for_each', [source(), forEach({ answers: [{ id: 'x', label: 'Yes', condition: '' }] }), step('c', 2)]]
	])('loads read-only for %s', (_, steps) => {
		expect(fromServer(steps, threeLinks).editable).toBe(false);
	});

	it('creates a for_each after its source with the list path, concurrency, workflow and mapping, linked in the row order', async () => {
		const server = workflowStepsServer([source(), step('c', 1)], [link('l1', 'a', 'c')], [], { workflows: [W] });
		const { flow, ids, saved } = loaded(...(Object.values(server.state()) as [WorkflowStep[], WorkflowStepLink[]]));
		let next = addForEach(flow, 'a', 'saved-a-items');
		const row = next.rows[1];
		next = updateRow(next, row.id, { forEach: { ...pickWorkflow(row.forEach!, { id: W, inputs: [{ name: 'issue' }] }), concurrency: 3 } });
		const ops = opsOf(next, saved, ids);
		expect(ops).toEqual([
			{
				op: 'create',
				stepId: row.id,
				body: { name: 'For each Items', kind: 'for_each', list_path: 'steps.a.output.items', concurrency: 3, call_workflow_id: W, input_map: { issue: '{{item}}' } },
				fieldNames: []
			},
			{ op: 'move', stepId: row.id, position: 1 },
			{ op: 'link', stepId: 'a', to: row.id },
			{ op: 'link', stepId: row.id, to: 'c' }
		]);
		await applyPlan(ops, saved, ids, server.steps, server.links);
		const held = server.state();
		expect(held.steps.map((s) => [s.name, s.kind])).toEqual([
			['A', 'prompt'],
			['For each Items', 'for_each'],
			['C', 'prompt']
		]);
		// Reloaded: the same container, editable, and nothing left to write.
		const again = fromServer(held.steps, held.links);
		expect(again.editable).toBe(true);
		expect(asCallForm(again.flow).rows[1].forEach).toMatchObject({ stepId: 'a', concurrency: 3, workflowId: W, inputMap: { issue: '{{item}}' } });
		expect(opsOf(again.flow, held, again.ids)).toEqual([]);
	});

	it('leaves out the workflow and mapping until one is picked', () => {
		const { flow, ids, saved } = loaded([source(), step('c', 1)], [link('l1', 'a', 'c')]);
		const next = addForEach(flow, 'a', 'saved-a-items');
		expect(opsOf(next, saved, ids)[0]).toEqual({ op: 'create', stepId: next.rows[1].id, body: { name: 'For each Items', kind: 'for_each', list_path: 'steps.a.output.items', concurrency: 1 }, fieldNames: [] });
	});

	it('updates the list path when the source step is renamed, and keeps the server’s mapping', async () => {
		const server = workflowStepsServer(threeSteps(), threeLinks, [], { workflows: [W] });
		const { flow, ids, saved } = loaded(threeSteps(), threeLinks);
		const ops = opsOf(updateStep(flow, 'a', { title: 'Find issues' }), saved, ids);
		expect(ops).toEqual([
			{ op: 'patch', stepId: 'a', body: { name: 'Find issues' }, fieldNames: [['saved-a-items', 'items']] },
			{ op: 'patch', stepId: flow.rows[1].id, body: { list_path: 'steps.find_issues.output.items' }, fieldNames: [] }
		]);
		await applyPlan(ops, saved, ids, server.steps, server.links);
		expect(server.state().steps[1]).toMatchObject({ list_path: 'steps.find_issues.output.items', input_map: { issue: '{{item}}', extra: 'x' }, call_workflow_id: W });
	});

	it('patches only what changed: concurrency, then the workflow and its mapping', () => {
		const { flow, ids, saved } = loaded(threeSteps(), threeLinks);
		const fe = flow.rows[1];
		expect(opsOf(updateRow(flow, fe.id, { forEach: { ...fe.forEach!, concurrency: 4 } }), saved, ids)).toEqual([{ op: 'patch', stepId: fe.id, body: { concurrency: 4 }, fieldNames: [] }]);
		const other = '00000000-0000-4000-8000-00000000bbbb';
		// IMM-3225: the call is the body's Workflow step now; changing it still writes the for-each's own call.
		expect(opsOf(updateStep(flow, callKey(fe.id), { callWorkflowId: other, inputMap: {} }), saved, ids)).toEqual([
			{ op: 'patch', stepId: fe.id, body: { call_workflow_id: other, input_map: {} }, fieldNames: [] }
		]);
	});

	it('removes a for_each taken away, linking around it', () => {
		const { flow, ids, saved } = loaded(threeSteps(), threeLinks);
		const next: Flow = { rows: flow.rows.filter((r) => !r.forEach) };
		forgetGone(next, ids);
		expect(opsOf(next, saved, ids)).toEqual([
			{ op: 'remove', serverId: 'fe' },
			{ op: 'link', stepId: 'a', to: 'c' }
		]);
	});

	it('pauses when the list is gone, comes before its source, or the source has no name to read it by', () => {
		const { flow, ids, saved } = loaded(threeSteps(), threeLinks);
		const fe = flow.rows[1];
		expect(planSave(updateStep(flow, 'a', { outcomes: [] }), saved, ids)).toEqual({ problem: '“For each Items” has lost its list. Remove it to save.' });
		expect(planSave(moveStep(flow, 'a', { kind: 'row', before: null }), saved, ids)).toEqual({ problem: '“For each Items” must come after “A”, whose list it runs over. Move it back to save.' });
		expect(planSave(updateStep(flow, 'a', { title: '!!' }), saved, ids)).toEqual({ problem: 'Give “!!” a name with a letter or a digit: a for-each reads its list by that name.' });
		expect(planSave(updateStep(flow, 'c', { title: 'a.' }), saved, ids)).toEqual({ problem: '“A” and “a.” read the same in a for-each\'s list. Rename one to save.' });
		expect(fe.forEach).toBeTruthy();
	});
});

describe('for-each over a named outcome’s list (IMM-3191)', () => {
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
	const answers = [
		{ id: 'ans-found', label: 'Found', condition: '' },
		{ id: 'ans-none', label: 'None', condition: '' }
	];
	const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'c')];
	const forEach = step('fe', 1, { name: 'For each Items', kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 1, call_workflow_id: W, input_map: { item: '{{item}}' } });

	it('loads one from the server, and pauses saving with why', () => {
		const steps = [step('a', 0, { answers, output_fields: [{ ...items, answer_id: 'ans-found' }] }), forEach, step('c', 2)];
		const { flow, ids, saved } = loaded(steps, links);
		expect(flow.rows[1].forEach).toMatchObject({ stepId: 'a', fieldId: 'saved-a-items' });
		expect(planSave(flow, saved, ids)).toEqual({ problem: '“Items” only exists when “Found” is chosen. Remove “For each Items” to save.' });
	});

	it('pauses when the step of a for-each gets named outcomes, and has nothing to save before', () => {
		const steps = [step('a', 0, { output_fields: [items] }), forEach, step('c', 2)];
		const { flow, ids, saved } = loaded(steps, links);
		const named = updateStep(flow, 'a', { outcomes: addOutcome(flow.rows[0].steps[0].outcomes, newOutcome('None')) });
		expect(planSave(named, saved, ids)).toEqual({ problem: '“Items” only exists when “Done” is chosen. Remove “For each Items” to save.' });
		expect(opsOf(flow, saved, ids)).toEqual([]);
	});
});

describe('slugOf matches the server’s stepSlugOf (IMM-3191)', () => {
	// Expected values from Go: strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(s), "_"), "_").
	it.each([
		['Aİb', 'aib'],
		['Straße', 'stra_e'],
		['ǅ', ''],
		['ǅx', 'x'],
		['KELVIN', 'kelvin'],
		['ΑΣ b', 'b'],
		['Step 2 of 10', 'step_2_of_10'],
		['__Plan it__', 'plan_it'],
		['  -Plan-  ', 'plan']
	])('%s reads as %s', (name, slug) => {
		expect(slugOf(name)).toBe(slug);
	});
});

describe('groups and for-each together (IMM-3190, IMM-3191)', () => {
	type Server = ReturnType<typeof workflowStepsServer>;
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
	/** A with a list field, then B, C, D, E in a chain. */
	const server5 = () =>
		workflowStepsServer(
			[step('a', 0, { output_fields: [items] }), step('b', 1), step('c', 2), step('d', 3), step('e', 4)],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'd'), link('l4', 'd', 'e')]
		);

	function reload(server: Server) {
		const saved = server.state() as Saved;
		return { ...fromServer(saved.steps, saved.links), saved };
	}

	async function save(flow: Flow, saved: Saved, ids: Ids, server: Server) {
		await applyPlan(opsOf(flow, saved, ids), saved, ids, server.steps, server.links, undefined, server.groups);
		expect(opsOf(flow, saved, ids)).toEqual([]);
	}

	/** What the server holds: steps as `name (kind, group label)` in order, Any links as `from > to`, and list paths. */
	function held(server: Server) {
		const { steps, links, groups } = server.state();
		const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
		return {
			steps: steps.map((s) => [s.name, s.kind, s.group_id ? groups.find((g) => g.id === s.group_id)!.label : null]),
			links: links.map((l) => `${name(l.from_step_id)} > ${name(l.to_step_id)}`).sort(),
			lists: steps.flatMap((s) => (s.kind === 'for_each' ? [s.list_path] : []))
		};
	}

	/** The flow as a person sees it: a row is a step title, a group its mode and titles, a for-each its settings. */
	function shape(flow: Flow, ids: Ids) {
		// IMM-3225: a call-form body as the call it saves as.
		flow = asCallForm(flow);
		const titles = new Map(flow.rows.flatMap((r) => r.steps.map((s) => [s.id, s.title] as const)));
		return flow.rows.map((r) => {
			if (r.forEach) {
				const { stepId, fieldId, concurrency, workflowId, inputMap, name } = r.forEach;
				return { forEach: { name, over: `${titles.get(stepId)}.${ids.fields.get(fieldId)}`, concurrency, workflowId, inputMap } };
			}
			return r.steps.length > 1 ? { [modeOf(r)]: r.steps.map((s) => s.title) } : r.steps[0].title;
		});
	}

	/** Moves c beside b and e beside d, in the given modes, and adds a for-each over A's list (placed by `place`). */
	function build(flow: Flow, place: (rows: Flow['rows'], fe: Flow['rows'][number]) => Flow['rows'], second: 'parallel' | 'sequential' = 'parallel') {
		let next = moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		next = moveStep(next, 'e', { kind: 'beside', stepId: 'd', side: 'after' });
		next = updateRow(next, next.rows[1].id, { mode: 'parallel' });
		next = updateRow(next, next.rows[2].id, { mode: second });
		next = addForEach(next, 'a', 'saved-a-items');
		const fe = next.rows.find((r) => r.forEach)!;
		next = updateRow(next, fe.id, { forEach: { ...pickWorkflow(fe.forEach!, { id: W, inputs: [{ name: 'issue' }] }), concurrency: 2 } });
		const rows = next.rows.filter((r) => !r.forEach);
		return { rows: place(rows, next.rows.find((r) => r.forEach)!) };
	}

	it('saves a parallel group followed by a for-each over an earlier row’s list, and loads it back', async () => {
		const server = server5();
		const { flow, ids, saved } = reload(server);
		// A, then B and C in parallel, then the for-each over A's items, then D and E in sequence.
		const next = build(flow, (rows, fe) => [rows[0], rows[1], fe, rows[2]], 'sequential');
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(held(server)).toEqual({
			steps: [
				['A', 'prompt', null],
				['B', 'prompt', 'Group 1'],
				['C', 'prompt', 'Group 1'],
				['Join: Group 1', 'join', null],
				['For each Items', 'for_each', null],
				['D', 'prompt', 'Group 2'],
				['E', 'prompt', 'Group 2']
			],
			links: ['A > B', 'A > C', 'B > Join: Group 1', 'C > Join: Group 1', 'D > E', 'For each Items > D', 'Join: Group 1 > For each Items'],
			lists: ['steps.a.output.items']
		});
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(shape(back.flow, back.ids)).toEqual(shape(next, ids));
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
	});

	it('saves a for-each followed by a parallel group, and loads it back', async () => {
		const server = server5();
		const { flow, ids, saved } = reload(server);
		// A, the for-each over A's items, then B and C in parallel, then D and E in parallel.
		const next = build(flow, (rows, fe) => [rows[0], fe, rows[1], rows[2]]);
		forgetGone(next, ids);
		await save(next, saved, ids, server);
		expect(held(server)).toEqual({
			steps: [
				['A', 'prompt', null],
				['For each Items', 'for_each', null],
				['B', 'prompt', 'Group 1'],
				['C', 'prompt', 'Group 1'],
				['Join: Group 1', 'join', null],
				['D', 'prompt', 'Group 2'],
				['E', 'prompt', 'Group 2'],
				['Join: Group 2', 'join', null]
			],
			links: [
				'A > For each Items',
				'B > Join: Group 1',
				'C > Join: Group 1',
				'D > Join: Group 2',
				'E > Join: Group 2',
				'For each Items > B',
				'For each Items > C',
				'Join: Group 1 > D',
				'Join: Group 1 > E'
			],
			lists: ['steps.a.output.items']
		});
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(shape(back.flow, back.ids)).toEqual(shape(next, ids));
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
	});

	it('gives the same flow after save then reload, and again after moving the for-each between the groups', async () => {
		const server = server5();
		const { flow, ids, saved } = reload(server);
		const first = build(flow, (rows, fe) => [rows[0], rows[1], rows[2], fe]);
		forgetGone(first, ids);
		await save(first, saved, ids, server);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(shape(back.flow, back.ids)).toEqual(shape(first, ids));
		expect(shape(back.flow, back.ids)).toEqual([
			'A',
			{ parallel: ['B', 'C'] },
			{ parallel: ['D', 'E'] },
			{ forEach: { name: 'For each Items', over: 'A.items', concurrency: 2, workflowId: W, inputMap: { issue: '{{item}}' } } }
		]);
		// Moving the for-each between the groups moves its step past the second group's join and relinks it.
		const fe = back.flow.rows[3];
		const moved: Flow = { rows: [back.flow.rows[0], back.flow.rows[1], fe, back.flow.rows[2]] };
		forgetGone(moved, back.ids);
		await save(moved, back.saved, back.ids, server);
		expect(held(server).steps.map((s) => s[0])).toEqual(['A', 'B', 'C', 'Join: Group 1', 'For each Items', 'D', 'E', 'Join: Group 2']);
		const again = reload(server);
		expect(again.editable).toBe(true);
		expect(shape(again.flow, again.ids)).toEqual(shape(moved, back.ids));
		expect(opsOf(again.flow, again.saved, again.ids)).toEqual([]);
	});

	it('runs a for-each over a list of a parallel group’s step, and keeps the join’s name from reading as that step', async () => {
		// IMM-3190: a closed split's steps stay visible after its join, so the list path names the member.
		const server = workflowStepsServer(
			[step('a', 0), step('b', 1, { name: 'Join Group 1', output_fields: [items] }), step('c', 2), step('d', 3)],
			[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'd')]
		);
		const { flow, ids, saved } = reload(server);
		let next = updateRow(moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' }), 'row-2', { mode: 'parallel' });
		next = addForEach(next, 'b', 'saved-b-items');
		forgetGone(next, ids);
		expect(shape(next, ids)).toEqual([
			'A',
			{ parallel: ['Join Group 1', 'C'] },
			{ forEach: { name: 'For each Items', over: 'Join Group 1.items', concurrency: 1, workflowId: null, inputMap: {} } },
			'D'
		]);
		await save(next, saved, ids, server);
		// "Join: Group 1" reads as join_group_1 in a path, as B does, so the join takes the next number.
		expect(held(server).steps.map((s) => s[0])).toEqual(['A', 'Join Group 1', 'C', 'Join: Group 1 2', 'For each Items', 'D']);
		expect(held(server).lists).toEqual(['steps.join_group_1.output.items']);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(shape(back.flow, back.ids)).toEqual(shape(next, ids));
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
	});
});

describe('Repeat containers (IMM-3194)', () => {
	type Server = ReturnType<typeof workflowStepsServer>;
	const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
	const W = '00000000-0000-4000-8000-00000000aaaa';
	/** Steps a, b, c, ... (the first with a list field) in a chain. */
	const serverN = (n: number) => {
		const ids = 'abcdefgh'.slice(0, n).split('');
		return workflowStepsServer(
			ids.map((id, i) => step(id, i, i === 0 ? { output_fields: [items] } : {})),
			ids.slice(1).map((id, i) => link(`l${i}`, ids[i], id))
		);
	};

	function reload(server: Server) {
		const saved = server.state() as Saved;
		return { ...fromServer(saved.steps, saved.links), saved };
	}

	async function save(flow: Flow, saved: Saved, ids: Ids, server: Server) {
		forgetGone(flow, ids);
		await applyPlan(opsOf(flow, saved, ids), saved, ids, server.steps, server.links, undefined, server.groups);
		expect(opsOf(flow, saved, ids)).toEqual([]);
	}

	/** Links as the server holds them: `from > to`, or `from [answer] > to` for an answer's own link. */
	function held(server: Server) {
		const { steps, links } = server.state();
		const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
		const answer = (from: string, id: string | null) => (id === null ? '' : ` [${steps.find((s) => s.id === from)!.answers!.find((a) => a.id === id)!.label}]`);
		return {
			steps: steps.map((s) => s.name),
			links: links.map((l) => `${name(l.from_step_id)}${answer(l.from_step_id, l.answer_id)} > ${name(l.to_step_id)}`).sort()
		};
	}

	/** The flow as a person sees it: a step title, a group its mode and titles, a repeat its titles and until. */
	function shape(flow: Flow) {
		return flow.rows.map((r) => {
			if (r.forEach) return { forEach: r.forEach.name };
			if (r.repeat) return { repeat: r.steps.map((s) => s.title), until: untilOf(r)?.label ?? null };
			return r.steps.length > 1 ? { [modeOf(r)]: r.steps.map((s) => s.title) } : r.steps[0].title;
		});
	}

	async function roundTrip(next: Flow, saved: Saved, ids: Ids, server: Server) {
		await save(next, saved, ids, server);
		const back = reload(server);
		expect(back.editable).toBe(true);
		expect(shape(back.flow)).toEqual(shape(next));
		expect(opsOf(back.flow, back.saved, back.ids)).toEqual([]);
		return back;
	}

	it('pauses a new Repeat until its last step has outcomes, then saves one step looping on itself until Done', async () => {
		const server = serverN(3);
		const { flow, ids, saved } = reload(server);
		const wrapped = addRepeat(flow, 'b');
		expect(planSave(wrapped, saved, ids)).toEqual({ problem: 'Give “B” outputs, so its Repeat knows when to stop, to save.' });
		const next = giveRepeatOutcomes(wrapped, 'row-2');
		await roundTrip(next, saved, ids, server);
		expect(held(server)).toEqual({ steps: ['A', 'B', 'C'], links: ['A > B', 'B > B', 'B [Done] > C'] });
		expect(server.state().steps[1].answers!.map((a) => a.label)).toEqual(['Done', 'Try again']);
	});

	it('saves several steps in sequence, the last looping back to the first, and loads them back', async () => {
		const server = serverN(4);
		const { flow, ids, saved } = reload(server);
		let next = moveStep(addRepeat(flow, 'b'), 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		next = giveRepeatOutcomes(next, 'row-2');
		expect(shape(next)).toEqual(['A', { repeat: ['B', 'C'], until: 'Done' }, 'D']);
		await roundTrip(next, saved, ids, server);
		expect(held(server)).toEqual({ steps: ['A', 'B', 'C', 'D'], links: ['A > B', 'B > C', 'C > B', 'C [Done] > D'] });
	});

	it('ends the run by an explicit End link from the until of a Repeat that is the last row, and starts one as the first row', async () => {
		const server = serverN(2);
		const { flow, ids, saved } = reload(server);
		let next = giveRepeatOutcomes(addRepeat(flow, 'a'), 'row-1');
		next = giveRepeatOutcomes(addRepeat(next, 'b'), 'row-2');
		await roundTrip(next, saved, ids, server);
		// Unlinked, B's Done would follow Any round the loop: only an End link of its own leaves it.
		expect(held(server).links).toEqual(['A > A', 'A [Done] > B', 'B > B', 'B [Done] > End']);
	});

	it('saves a Repeat after a for-each and before a parallel group, and one after that group', async () => {
		const server = serverN(5);
		const { flow, ids, saved } = reload(server);
		let next = addForEach(flow, 'a', 'saved-a-items');
		const fe = next.rows[1];
		next = updateRow(next, fe.id, { forEach: pickWorkflow(fe.forEach!, { id: W, inputs: [{ name: 'issue' }] }) });
		next = moveStep(next, 'd', { kind: 'beside', stepId: 'c', side: 'after' });
		next = giveRepeatOutcomes(addRepeat(next, 'b'), next.rows[2].id);
		next = giveRepeatOutcomes(addRepeat(next, 'e'), next.rows[4].id);
		expect(shape(next)).toEqual(['A', { forEach: 'For each Items' }, { repeat: ['B'], until: 'Done' }, { parallel: ['C', 'D'] }, { repeat: ['E'], until: 'Done' }]);
		await roundTrip(next, saved, ids, server);
		expect(held(server)).toEqual({
			steps: ['A', 'For each Items', 'B', 'C', 'D', 'Join: Group 1', 'E'],
			links: ['A > For each Items', 'B > B', 'B [Done] > C', 'B [Done] > D', 'C > Join: Group 1', 'D > Join: Group 1', 'E > E', 'E [Done] > End', 'For each Items > B', 'Join: Group 1 > E']
		});
	});

	it('moves the until link when another outcome is picked, and keeps loops round the rest', async () => {
		const server = serverN(3);
		const first = reload(server);
		await save(giveRepeatOutcomes(addRepeat(first.flow, 'b'), 'row-2'), first.saved, first.ids, server);
		const back = reload(server);
		const again = back.flow.rows[1].steps[0].outcomes.find((o) => o.label === 'Try again')!;
		const next = updateRow(back.flow, 'row-2', { repeat: { untilOutcomeId: again.id } });
		await roundTrip(next, back.saved, back.ids, server);
		expect(held(server).links).toEqual(['A > B', 'B > B', 'B [Try again] > C']);
	});

	it('saves a step dragged out of a Repeat as a plain row, its until link gone and its answers kept', async () => {
		const server = serverN(3);
		const first = reload(server);
		await save(giveRepeatOutcomes(addRepeat(first.flow, 'b'), 'row-2'), first.saved, first.ids, server);
		const back = reload(server);
		const next = moveStep(back.flow, 'b', { kind: 'row', before: 'row-3' });
		expect(next.rows[1].repeat).toBeUndefined();
		await roundTrip(next, back.saved, back.ids, server);
		// IMM-3237: Done's own link to C says what its next does now, so it stays: a save never rewrites a link that holds.
		expect(held(server).links).toEqual(['A > B', 'B > C', 'B [Done] > C']);
		expect(server.state().steps[1].answers!.map((a) => a.label)).toEqual(['Done', 'Try again']);
	});

	it('pauses while no outcome is picked, or the picked one is not the last step’s', () => {
		const { flow, ids, saved } = loaded();
		const two = moveStep(giveRepeatOutcomes(addRepeat(flow, 'b'), 'row-2'), 'c', { kind: 'beside', stepId: 'b', side: 'after' });
		// B's Done is no longer the last step's, and C has none.
		expect(untilOf(two.rows[1])).toBeNull();
		expect(planSave(two, saved, ids)).toEqual({ problem: 'Give “C” outputs, so its Repeat knows when to stop, to save.' });
		const picked = updateStep(two, 'c', { outcomes: [{ ...newOutcome('Ok'), fields: [] }] });
		expect(planSave(picked, saved, ids)).toEqual({ problem: 'Pick the output of “C” its Repeat stops on to save.' });
	});

	it('loads other backward links, and answer links outside a Repeat, as targets (IMM-3237)', () => {
		const done = (id: string) => ({ answers: [{ id, label: 'Done', condition: '' }, { id: `${id}x`, label: 'Again', condition: '' }] });
		const a = step('a', 0);
		const b = step('b', 1, done('ab'));
		const c = step('c', 2);
		// A loop with no until answer.
		expect(fromServer([a, step('b', 1), c], [link('l1', 'a', 'b'), link('l2', 'b', 'a'), link('l3', 'b', 'c')]).editable).toBe(false);
		// IMM-3237: B's Any back to A is a loop of B's own output.
		expect(steps(fromServer([a, step('b', 1)], [link('l1', 'a', 'b'), link('l2', 'b', 'a')]).flow)[1].then).toEqual({ loop: 'a' });
		// IMM-3237: a loop through an answer, with Any going on, is a per-answer loop, not a Repeat.
		const back = fromServer([a, b, c], [link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'b', 'a', 'ab')]);
		expect(shape(back.flow)).toEqual(['A', 'B', 'C']);
		expect(back.flow.rows[1].steps[0].outcomes.map((o) => o.then)).toEqual([{ loop: 'a' }, undefined]);
		// B's Any back to A with B's Done onward is a Repeat of A and B.
		expect(shape(fromServer([a, b, c], [link('l1', 'a', 'b'), link('l2', 'b', 'a'), link('l3', 'b', 'c', 'ab')]).flow)).toEqual([{ repeat: ['A', 'B'], until: 'Done' }, 'C']);
		// IMM-3237: two answers with links of their own are no Repeat: B loops on itself by Any, Done goes on, Again ends.
		const two = fromServer([a, b, c], [link('l1', 'a', 'b'), link('l2', 'b', 'b'), link('l3', 'b', 'c', 'ab'), link('l4', 'b', null, 'abx')]);
		expect(shape(two.flow)).toEqual(['A', 'B', 'C']);
		expect(two.flow.rows[1].steps[0].then).toEqual({ loop: 'b' });
		expect(two.flow.rows[1].steps[0].outcomes.map((o) => o.then)).toEqual([undefined, 'end']);
		// An until link back into the loop.
		expect(fromServer([a, b, c], [link('l1', 'a', 'b'), link('l2', 'b', 'b'), link('l3', 'b', 'b', 'ab')]).editable).toBe(false);
		// IMM-3237: an answer link with no loop, saying what next does.
		const same = fromServer([a, b, c], [link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'b', 'c', 'ab')]);
		expect(same.editable).toBe(true);
		expect(same.flow.rows[1].steps[0].outcomes.map((o) => o.then)).toEqual([undefined, undefined]);
		// The shape it builds loads as a Repeat.
		const ok = fromServer([a, b, c], [link('l1', 'a', 'b'), link('l2', 'b', 'b'), link('l3', 'b', 'c', 'ab')]);
		expect(ok.editable).toBe(true);
		expect(shape(ok.flow)).toEqual(['A', { repeat: ['B'], until: 'Done' }, 'C']);
	});

	it('routes the until of a Repeat straight before a for-each row to the for_each step, and loads the same flow back (IMM-3194)', async () => {
		const server = serverN(2);
		const { flow, ids, saved } = reload(server);
		const withFe = addForEach(flow, 'a', 'saved-a-items');
		const fe = withFe.rows[1];
		const repeat = giveRepeatOutcomes(addRepeat(flow, 'b'), 'row-2').rows[1];
		const picked = { ...fe, forEach: pickWorkflow(fe.forEach!, { id: W, inputs: [{ name: 'issue' }] }) };
		const next: Flow = { rows: [flow.rows[0], repeat, picked] };
		expect(shape(next)).toEqual(['A', { repeat: ['B'], until: 'Done' }, { forEach: 'For each Items' }]);
		await roundTrip(next, saved, ids, server);
		expect(held(server).links).toEqual(['A > B', 'B > B', 'B [Done] > For each Items']);
	});

	it('names a hidden join so it never reads as a visible step in a path, for-each or not', () => {
		// IMM-3194 (review of IMM-3190): "Join: Group 1" reads as join_group_1, as a step called "Join Group 1" does.
		const { flow, ids, saved } = loaded([step('a', 0, { name: 'Join Group 1' }), step('b', 1), step('c', 2)], [link('l1', 'a', 'b'), link('l2', 'b', 'c')]);
		const next = updateRow(moveStep(flow, 'c', { kind: 'beside', stepId: 'b', side: 'after' }), 'row-2', { mode: 'parallel' });
		const creates = opsOf(next, saved, ids).filter((o) => o.op === 'create');
		expect(creates.map((o) => (o as Extract<Op, { op: 'create' }>).body.name)).toEqual(['Join: Group 1 2']);
	});
});

describe('undo of a delete (IMM-3201)', () => {
	const A1 = '00000000-0000-4000-8000-0000000000a1';
	const hidden = { skill: 'review', profile: 'big', memory_limit: '2Gi', memory_request: '1Gi', cpu_limit: '1' };

	it('goneRecords keeps the server records of the steps a change deletes, by editor id', () => {
		const { flow, ids, saved } = loaded();
		expect(goneRecords(flow, saved, ids).size).toBe(0);
		const kept = goneRecords(deleteStep(flow, 'b'), saved, ids);
		expect([...kept.keys()]).toEqual(['b']);
		expect(kept.get('b')).toBe(saved.steps[1]);
	});

	it('planSave re-creates a restored step with its hidden settings and its answers’ conditions; without, plain', async () => {
		const steps = [step('a', 0), step('b', 1, { ...hidden, answers: [{ id: A1, label: 'Approved', condition: 'When it holds' }] } as Partial<WorkflowStep>), step('c', 2)];
		// The hidden 1Gi request is over a bare install's 512Mi, so this install has a ceiling.
		const server = workflowStepsServer(steps, chain, [], { resourceBounds: { ceiling: { memory_limit: '', memory_request: '1Gi', cpu_limit: '' } } });
		const { flow, ids, saved } = loaded(steps);
		const gone = deleteStep(flow, 'b');
		const kept = goneRecords(gone, saved, ids);
		forgetGone(gone, ids);
		await applyPlan(opsOf(gone, saved, ids), saved, ids, server.steps, server.links);
		expect(server.state().steps.map((s) => s.name)).toEqual(['A', 'C']);

		// Undo: the flow as it was, the step's record given back.
		forgetGone(flow, ids);
		const plain = opsOf(flow, saved, ids).find((o) => o.op === 'create');
		// IMM-3243: the step now holds its skill, profile and limits itself, so they come back without the record too.
		expect(plain).toMatchObject({ body: { name: 'B', kind: 'prompt', prompt: 'do b', ...hidden } });
		const bare = opsOf(updateStep(flow, 'b', { settings: undefined }), saved, ids).find((o) => o.op === 'create');
		expect(Object.keys((bare as Extract<Op, { op: 'create' }>).body)).not.toContain('skill');
		const plan = planSave(flow, saved, ids, kept);
		if ('problem' in plan) throw new Error(plan.problem);
		expect(plan.ops.find((o) => o.op === 'create')).toMatchObject({ body: { name: 'B', ...hidden } });
		await applyPlan(plan.ops, saved, ids, server.steps, server.links);
		const back = server.state().steps.find((s) => s.name === 'B')!;
		expect(back.id).not.toBe('b');
		expect(back).toMatchObject(hidden);
		expect(back.answers!.map((a) => [a.label, a.condition])).toEqual([['Approved', 'When it holds']]);
		expect(server.state().steps.map((s) => s.name)).toEqual(['A', 'B', 'C']);
		expect(server.state().links.map((l) => [l.from_step_id, l.to_step_id]).sort()).toEqual([['a', back.id], [back.id, 'c']].sort());
	});
});

describe('planSave and for-each bodies (IMM-3224, IMM-3226)', () => {
	it('saves a Workflow step at the top level as a sub_workflow step, with no prompt (IMM-3226)', () => {
		const { flow, saved, ids } = loaded();
		const added = addWorkflowStep(flow);
		const created = opsOf(added, saved, ids).find((o) => o.op === 'create');
		expect(created).toEqual({ op: 'create', stepId: 'step-1', body: { name: 'Workflow step', kind: 'sub_workflow' }, fieldNames: [] });
	});

	it('still saves the call form and an empty body as before', () => {
		const { flow, saved, ids } = loaded();
		expect(opsOf(flow, saved, ids)).toEqual([]);
	});

	it('does not take a for-each moved into a body for gone', () => {
		const { flow, ids } = loaded();
		const f: Flow = { rows: [...flow.rows, { id: 'row-9', steps: [], forEach: { stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Outer', body: [{ id: 'row-10', steps: [], forEach: { stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Inner' } }] } }] };
		ids.steps.set('row-10', 'server-inner');
		forgetGone(f, ids);
		expect(ids.steps.get('row-10')).toBe('server-inner');
	});
});
