import { describe, it, expect, vi } from 'vitest';
import { ApiError } from '$lib/api';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep, WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import type { WorkflowLinksRegistry, WorkflowStepLink } from '$lib/api/workflowLinks';
import { addOutcome, addStep, deleteStep, moveStep, newField, tidyOutcomes, updateStep, type Flow } from './flow';
import { applyPlan, chainOf, forgetGone, fromServer, GROUPS_NOT_SAVED, OUTCOMES_NOT_SAVED, planSave, SaveFailed, type Ids, type Op, type Saved } from './serverFlow';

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

	it('shows other kinds, declared answers and other output types read-only', () => {
		expect(chainOf([step('a', 0, { kind: 'join' })], [])).toBeNull();
		expect(
			chainOf(
				[
					step('a', 0, {
						answers: [{ id: 'x', label: 'Yes' }] as WorkflowStep['answers']
					})
				],
				[]
			)
		).toBeNull();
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

	it('keeps a saved field’s answer_id and never gives a new field one (IMM-3195)', () => {
		const fields: OutputField[] = [
			{ name: 'summary', label: 'Summary', type: 'text', description: '' },
			{ name: 'reason', label: 'Reason', type: 'text', description: 'why', answer_id: 'ans-no' }
		];
		const { flow, ids, saved } = loaded([step('a', 0, { output_fields: fields })], []);
		const implicit = flow.rows[0].steps[0].outcomes[0];
		const tabs = implicit.fields;
		// Loaded and saved unchanged: nothing to write, the answer_id included.
		expect(opsOf(flow, saved, ids)).toEqual([]);
		const fresh = { ...newField(), label: 'Notes' };
		const next = updateStep(flow, 'a', { outcomes: [{ ...implicit, fields: [tabs[0], { ...tabs[1], label: 'Why not' }, fresh] }] });
		expect(opsOf(next, saved, ids)).toEqual([
			{
				op: 'patch',
				stepId: 'a',
				body: {
					output_fields: [
						{ name: 'summary', label: 'Summary', type: 'text', description: '' },
						{ name: 'reason', label: 'Why not', type: 'text', description: 'why', answer_id: 'ans-no' },
						{ name: 'notes', label: 'Notes', type: 'text', description: '' }
					]
				},
				fieldNames: [
					[tabs[0].id, 'summary'],
					[tabs[1].id, 'reason'],
					[fresh.id, 'notes']
				]
			}
		]);
		// A saved field of an answer removed and a new one added under its name: only the answer_id
		// differs from what is saved, and that is a change to write, the new field shared.
		const plain: OutputField[] = [fields[0], { ...fields[1], description: '' }];
		const again = loaded([step('a', 0, { output_fields: plain })], []);
		const out = again.flow.rows[0].steps[0].outcomes[0];
		const readded = { ...newField(), label: 'Reason' };
		expect(opsOf(updateStep(again.flow, 'a', { outcomes: [{ ...out, fields: [out.fields[0], readded] }] }), again.saved, again.ids)).toEqual([
			{
				op: 'patch',
				stepId: 'a',
				body: { output_fields: [fields[0], { name: 'reason', label: 'Reason', type: 'text', description: '' }] },
				fieldNames: [
					[out.fields[0].id, 'summary'],
					[readded.id, 'reason']
				]
			}
		]);
	});

	it('sends an empty list when every output goes', () => {
		const fields: OutputField[] = [{ name: 'summary', label: 'Summary', type: 'text', description: '' }];
		const { flow, ids, saved } = loaded([step('a', 0, { output_fields: fields })], []);
		expect(opsOf(updateStep(flow, 'a', { outcomes: [] }), saved, ids)).toEqual([{ op: 'patch', stepId: 'a', body: { output_fields: [] }, fieldNames: [] }]);
	});

	it('pauses while a step has a named outcome, and saves the implicit one as before (IMM-3196)', () => {
		const fields: OutputField[] = [{ name: 'summary', label: 'Summary', type: 'text', description: '' }];
		const { flow, ids, saved } = loaded([step('a', 0, { output_fields: fields })], []);
		const implicit = flow.rows[0].steps[0].outcomes[0];
		const named = updateStep(flow, 'a', { outcomes: addOutcome([implicit], { id: 'o2', label: 'Rejected', fields: [] }) });
		expect(planSave(named, saved, ids)).toEqual({ problem: OUTCOMES_NOT_SAVED });
		expect(OUTCOMES_NOT_SAVED).toBe("Outcomes aren't saved yet");
		// A lone named outcome pauses too; back to implicit, nothing has changed.
		expect(planSave(updateStep(flow, 'a', { outcomes: [{ ...implicit, label: 'Approved' }] }), saved, ids)).toEqual({ problem: OUTCOMES_NOT_SAVED });
		expect(opsOf(updateStep(named, 'a', { outcomes: tidyOutcomes([{ ...implicit, label: 'Done' }]) }), saved, ids)).toEqual([]);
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
		const ids: Ids = { steps: new Map([['a', 'a'], ['step-1', 's1']]), fields: new Map() };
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
