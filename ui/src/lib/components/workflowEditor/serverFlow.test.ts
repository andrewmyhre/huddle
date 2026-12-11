import { describe, it, expect, vi } from 'vitest';
import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep, WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import type { WorkflowLinksRegistry, WorkflowStepLink } from '$lib/api/workflowLinks';
import { addForEach, addOutcome, addStep, deleteStep, moveStep, newField, newOutcome, pickWorkflow, tidyOutcomes, updateRow, updateStep, type Flow, type Outcome } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, chainOf, forgetGone, fromServer, GROUPS_NOT_SAVED, markSaved, planSave, SaveFailed, slugOf, storedJournal, type Ids, type Op, type Saved } from './serverFlow';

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
		['a loop', [...chain, link('l3', 'c', 'a')]],
		['a join', [link('l1', 'a', 'c'), link('l2', 'b', 'c')]],
		['a gap', [link('l1', 'a', 'b')]],
		['an End link midway', [link('l1', 'a', null), link('l2', 'b', 'c')]],
		['an answer link', [...chain, link('l3', 'c', 'a', 'ans')]]
	])('shows %s read-only, steps in position order', (_, links) => {
		const { flow, editable } = fromServer(abc, links);
		expect(editable).toBe(false);
		expect(flow.rows.map((r) => r.steps[0].id)).toEqual(['a', 'b', 'c']);
	});

	it('shows other kinds and other output types read-only', () => {
		expect(chainOf([step('a', 0, { kind: 'join' })], [])).toBeNull();
		const yesNo = step('a', 0, {
			output_fields: [{ name: 'ok', label: 'OK', type: 'yes_no', description: '' }]
		});
		expect(chainOf([yesNo], [])).toBeNull();
		expect(fromServer([yesNo], []).flow.rows[0].steps[0].outcomes).toEqual([]);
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

	it('pauses for groups and for-each, and for two steps with one name', () => {
		const { flow, ids, saved } = loaded();
		const grouped = moveStep(flow, 'b', {
			kind: 'beside',
			stepId: 'a',
			side: 'after'
		});
		expect(planSave(grouped, saved, ids)).toEqual({
			problem: GROUPS_NOT_SAVED
		});
		expect(planSave(updateStep(flow, 'b', { title: 'a' }), saved, ids)).toEqual({ problem: 'Two steps are called “a”. Rename one to save.' });
	});

	it('creates a new step afresh when it reuses a deleted step’s editor id before the save', () => {
		// Saved: a, then step-1 (a new step, saved as s1). Delete step-1 and add a step: it is step-1 again.
		const ids: Ids = { steps: new Map([['a', 'a'], ['step-1', 's1']]), fields: new Map(), answers: new Map() };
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

		it('shows a step whose answers have links of their own read-only', () => {
			const steps = [decided(), step('b', 1)];
			expect(fromServer(steps, [link('l1', 'a', 'b')]).editable).toBe(true);
			expect(fromServer(steps, [link('l1', 'a', 'b'), link('l2', 'a', null, NO)]).editable).toBe(false);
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
			expect(plan([yes, no, { id: 'o-new', label: '', fields: [] }])).toEqual({ problem: 'Name every outcome to save.' });
			expect(plan([yes, { ...no, label: 'any' }])).toEqual({ problem: "An outcome can't be called Any. Rename it to save." });
			expect(plan([yes, { ...no, label: 'No\u0000pe' }])).toEqual({ problem: "An outcome name can't contain a NUL character. Rename it to save." });
			// At most 50 characters once trimmed, counted as the server does (an emoji is one).
			const long = 'x'.repeat(51);
			expect(plan([yes, { ...no, label: long }])).toEqual({ problem: `Outcome names are at most 50 characters. Shorten “${long}” to save.` });
			expect(plan([yes, { ...no, label: ` ${'😀'.repeat(50)} ` }])).not.toHaveProperty('problem');
			// At most 20 answers.
			const many = Array.from({ length: 21 }, (_, i) => ({ id: `o-${i}`, label: `Outcome ${i}`, fields: [] }));
			expect(plan(many)).toEqual({ problem: 'A step has at most 20 outcomes. Remove one to save.' });
			expect(plan(many.slice(0, 20))).not.toHaveProperty('problem');
			// The count is checked before a blank name, as the server does (IMM-3197).
			expect(plan([...many, { id: 'o-blank', label: '', fields: [] }])).toEqual({ problem: 'A step has at most 20 outcomes. Remove one to save.' });
		});

		it('saves nothing for Add outcome cancelled before the new one is named', () => {
			const { flow, ids, saved } = loaded([step('a', 0, { output_fields: [field('summary', 'Summary')] })], []);
			const added = withOutcomes(flow, addOutcome(outcomesOf(flow)));
			// The implicit outcome is Done now, but nothing is saved while the new one has no name.
			expect(shape(added)).toEqual([
				['Done', ['Summary']],
				['', []]
			]);
			expect(planSave(added, saved, ids)).toEqual({ problem: 'Name every outcome to save.' });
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
		expect(flow.rows[1].forEach).toEqual({ stepId: 'a', fieldId: 'saved-a-items', concurrency: 2, workflowId: W, inputMap: { issue: '{{item}}', extra: 'x' }, name: 'For each Items' });
		expect(ids.steps.get(flow.rows[1].id)).toBe('fe');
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
		const server = workflowStepsServer([source(), step('c', 1)], [link('l1', 'a', 'c')], { workflows: [W] });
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
		expect(again.flow.rows[1].forEach).toMatchObject({ stepId: 'a', concurrency: 3, workflowId: W, inputMap: { issue: '{{item}}' } });
		expect(opsOf(again.flow, held, again.ids)).toEqual([]);
	});

	it('leaves out the workflow and mapping until one is picked', () => {
		const { flow, ids, saved } = loaded([source(), step('c', 1)], [link('l1', 'a', 'c')]);
		const next = addForEach(flow, 'a', 'saved-a-items');
		expect(opsOf(next, saved, ids)[0]).toEqual({ op: 'create', stepId: next.rows[1].id, body: { name: 'For each Items', kind: 'for_each', list_path: 'steps.a.output.items', concurrency: 1 }, fieldNames: [] });
	});

	it('updates the list path when the source step is renamed, and keeps the server’s mapping', async () => {
		const server = workflowStepsServer(threeSteps(), threeLinks, { workflows: [W] });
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
		expect(opsOf(updateRow(flow, fe.id, { forEach: pickWorkflow(fe.forEach!, { id: other, inputs: [{ name: 'a' }, { name: 'b' }] }) }), saved, ids)).toEqual([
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
