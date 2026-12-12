import { describe, it, expect } from 'vitest';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { setYield, showOutputProblem, steps as stepsOf, updateStep, type Flow, type StepNode } from './flow';
import { classify, stepValues, withPromptInputs } from './prompts';
import { applyPlan, fromServer, planSave, type Ids, type Saved } from './serverFlow';
import { inputClashWords, renameVariableInFlow, settleVariables, variableProblem, variablesOf } from './variables';
import type { InputDraft } from './inputs';

// IMM-3234: workflow variables in the new editor: the rules (in the server's words), scope, renames, load and save.

const field = (id: string, label: string, extra: Partial<StepNode['outcomes'][number]['fields'][number]> = {}) => ({
	id,
	label,
	type: 'text' as const,
	...extra
});
const node = (id: string, title: string, fields: ReturnType<typeof field>[] = [], extra: Partial<StepNode> = {}): StepNode => ({
	id,
	title,
	prompt: '',
	outcomes: fields.length > 0 ? [{ id: `${id}-o`, label: null, fields }] : [],
	...extra
});
const input = (name: string): InputDraft => ({
	id: `in-${name}`,
	name,
	label: name,
	required: true,
	description: ''
});

/** Plan (summary promoted), then a for-each over Find's items whose body is Draft (note promoted) then Check, then Ship. */
function flowWithBody(): Flow {
	return {
		rows: [
			{
				id: 'row-1',
				steps: [node('find', 'Find', [field('items', 'Items', { type: 'text', list: true })])]
			},
			{
				id: 'row-2',
				steps: [node('plan', 'Plan', [field('summary', 'Summary', { variable: true, name: 'summary' })])]
			},
			{
				id: 'row-3',
				steps: [],
				forEach: {
					stepId: 'find',
					fieldId: 'items',
					concurrency: 1,
					workflowId: null,
					inputMap: {},
					name: 'For each item',
					body: [
						{
							id: 'row-4',
							steps: [node('draft', 'Draft', [field('note', 'Note', { variable: true, name: 'note' })])]
						},
						{ id: 'row-5', steps: [node('check', 'Check')] }
					]
				}
			},
			{ id: 'row-6', steps: [node('ship', 'Ship')] }
		]
	};
}

describe('workflow variables in the model (IMM-3234)', () => {
	it('lists every variable in flow order, bodies included, with its step, field and for-each', () => {
		expect(variablesOf(flowWithBody())).toEqual([
			{
				name: 'summary',
				stepId: 'plan',
				stepTitle: 'Plan',
				fieldId: 'summary',
				label: 'Summary',
				type: 'text',
				list: false,
				scope: null,
				forEach: null
			},
			{
				name: 'note',
				stepId: 'draft',
				stepTitle: 'Draft',
				fieldId: 'note',
				label: 'Note',
				type: 'text',
				list: false,
				scope: 'row-3',
				forEach: 'For each item'
			}
		]);
	});

	it('refuses a clash in the server’s words: reserved, an input, another step’s variable (bodies included), and a yielding step', () => {
		const flow = flowWithBody();
		expect(variableProblem(flow, ['issue'], 'check', 'item')).toBe('output field "item" cannot be a variable: item, item_index and steps are reserved names');
		expect(variableProblem(flow, ['issue'], 'check', 'steps')).toMatch(/reserved names/);
		expect(variableProblem(flow, ['issue'], 'check', 'issue')).toBe('output field "issue" cannot be a variable: the workflow has an input named "issue"');
		expect(variableProblem(flow, [], 'ship', 'note')).toBe('output field "note" cannot be a variable: step "Draft" already promotes a variable named "note"');
		expect(variableProblem(flow, [], 'check', 'summary')).toBe(
			'output field "summary" cannot be a variable: step "Plan" already promotes a variable named "summary"'
		);
		// Its own variable is no clash.
		expect(variableProblem(flow, [], 'plan', 'summary')).toBe('');
		expect(variableProblem(flow, [], 'check', 'verdict')).toBe('');
		const yielding = updateStep(flow, 'check', { outcomes: [] });
		const y = {
			rows: yielding.rows.map((r) =>
				r.forEach
					? {
							...r,
							forEach: {
								...r.forEach,
								body: r.forEach.body!.map((b) => ({
									...b,
									steps: b.steps.map((s) => (s.id === 'check' ? { ...s, yield: true } : s))
								}))
							}
						}
					: r
			)
		};
		expect(variableProblem(y, [], 'check', 'verdict')).toBe(
			'output field "verdict" cannot be a variable: a step that yields cannot promote its output fields (turn yield off, or the variable)'
		);
	});

	it('refuses an input named as a variable, in the server’s words', () => {
		expect(inputClashWords('note', 'Draft')).toBe('input "note" has the name of a variable that step "Draft" promotes: rename one of them');
	});

	it('refuses yield on a promoting step, and leaves another step’s yield alone', () => {
		const flow = flowWithBody();
		expect(setYield(flow, 'draft', true)).toBe(flow);
		const on = setYield(flow, 'check', true);
		expect(stepsOf(on).find((s) => s.id === 'check')?.yield).toBe(true);
	});

	it('pins a promoted field’s name, and a rename takes the name of its new label', () => {
		const before = node('plan', 'Plan', [field('f1', 'Summary'), field('f2', 'Short summary')]);
		const promoted = node('plan', 'Plan', [field('f1', 'Summary', { variable: true }), field('f2', 'Short summary')]);
		const pinned = settleVariables(before, promoted);
		expect(pinned.renames).toEqual([]);
		expect(pinned.step.outcomes[0].fields[0]).toEqual({
			id: 'f1',
			label: 'Summary',
			type: 'text',
			variable: true,
			name: 'summary'
		});
		// A saved field is pinned at its saved name, whatever its label makes.
		expect(settleVariables(before, promoted, (id) => (id === 'f1' ? 'old_summary' : undefined)).step.outcomes[0].fields[0].name).toBe('old_summary');

		const renamed = {
			...pinned.step,
			outcomes: [
				{
					...pinned.step.outcomes[0],
					fields: [{ ...pinned.step.outcomes[0].fields[0], label: 'Short summary' }, pinned.step.outcomes[0].fields[1]]
				}
			]
		};
		const after = settleVariables(pinned.step, renamed);
		// short_summary is the other field's: unique within the step.
		expect(after.step.outcomes[0].fields[0].name).toBe('short_summary_2');
		expect(after.renames).toEqual([{ from: 'summary', to: 'short_summary_2' }]);
		// A label change that makes the same name renames nothing.
		const same = {
			...pinned.step,
			outcomes: [
				{
					...pinned.step.outcomes[0],
					fields: [{ ...pinned.step.outcomes[0].fields[0], label: 'summary' }, pinned.step.outcomes[0].fields[1]]
				}
			]
		};
		expect(settleVariables(pinned.step, same).renames).toEqual([]);
	});

	it('rewrites {{old}} where steps read it by name: prompts, gate messages, input maps and shown outputs', () => {
		const flow: Flow = {
			rows: [
				{
					id: 'r1',
					steps: [node('a', 'A', [field('f', 'Summary', { variable: true, name: 'summary' })])]
				},
				{
					id: 'r2',
					steps: [
						node('b', 'B', [], {
							prompt: 'Use {{summary}} and {{ summary }}, not {{summary_x}} or {{steps.a.output.summary}}'
						})
					]
				},
				{
					id: 'r3',
					steps: [
						node('g', 'Gate', [], {
							kind: 'approval',
							prompt: 'Check {{summary}}',
							showOutputs: ['summary', 'steps.a.output']
						})
					]
				},
				{
					id: 'r4',
					steps: [
						node('w', 'Call', [], {
							kind: 'workflow',
							callWorkflowId: null,
							inputMap: { text: '{{summary}}' }
						})
					]
				}
			]
		};
		const next = renameVariableInFlow(flow, 'summary', 'gist');
		const by = (id: string) => stepsOf(next).find((s) => s.id === id)!;
		expect(by('b').prompt).toBe('Use {{gist}} and {{ gist }}, not {{summary_x}} or {{steps.a.output.summary}}');
		expect(by('g').prompt).toBe('Check {{gist}}');
		expect(by('g').showOutputs).toEqual(['gist', 'steps.a.output']);
		expect(by('w').inputMap).toEqual({ text: '{{gist}}' });
		expect(renameVariableInFlow(flow, 'nothing', 'x')).toBe(flow);
	});

	it('takes a variable’s bare name as a gate’s shown output, as the server does', () => {
		expect(showOutputProblem([], 'summary')).toBeNull();
		expect(showOutputProblem([], 'item_index')).toMatch(/earlier output/);
	});
});

describe('variables in templates, by scope (IMM-3234)', () => {
	const vars = (flow: Flow, stepId: string, inputs: InputDraft[] = []) =>
		stepValues(flow, stepId, inputs)
			.filter((v) => v.source === 'variable')
			.map((v) => v.path);

	it('offers the variables of the steps before it: upstream at the top level, never a later step’s', () => {
		const flow = flowWithBody();
		expect(vars(flow, 'find')).toEqual([]);
		expect(vars(flow, 'plan')).toEqual([]);
		// After the for-each, its body's variable is out of sight.
		expect(vars(flow, 'ship')).toEqual(['summary']);
	});

	it('offers a body variable only inside its body, and outer variables inside bodies too', () => {
		const flow = flowWithBody();
		expect(vars(flow, 'draft')).toEqual(['summary']);
		expect(vars(flow, 'check')).toEqual(['summary', 'note']);
	});

	it('puts variables after the inputs (and the item), labelled with their step, and an input hides a variable of its name', () => {
		const flow = flowWithBody();
		const values = stepValues(flow, 'check', [input('issue')]);
		expect(values.map((v) => v.source).slice(0, 6)).toEqual(['input', 'item', 'item', 'variable', 'variable', 'step']);
		expect(values.find((v) => v.path === 'note')).toMatchObject({
			group: 'Variables',
			label: 'Note (from Draft)',
			type: 'text',
			source: 'variable'
		});
		expect(vars(flow, 'ship', [input('summary')])).toEqual([]);
	});

	it('classifies a variable it can read as one, one it can’t as unknown, and an input over a variable', () => {
		const flow = flowWithBody();
		const values = stepValues(flow, 'ship', []);
		const all = variablesOf(flow).map((v) => v.name);
		expect(classify('summary', { inputs: [], values, variables: all })).toBe('variable');
		expect(classify('note', { inputs: [], values, variables: all })).toBe('unknown');
		expect(classify('fresh', { inputs: [], values, variables: all })).toBe('new');
		expect(classify('summary', { inputs: ['summary'], values, variables: all })).toBe('input');
	});

	it('counts a loop as upstream, as the server does: a later step of the same Repeat, and a loop-back then', () => {
		// Draft then Check in a Repeat (Check promotes verdict), then Ship.
		const repeat: Flow = {
			rows: [
				{ id: 'r1', steps: [node('plan', 'Plan')] },
				{
					id: 'r2',
					steps: [node('draft', 'Draft', [field('text', 'Text', { variable: true, name: 'text' })]), node('check', 'Check', [field('verdict', 'Verdict', { variable: true, name: 'verdict' })])],
					repeat: { untilOutcomeId: null }
				},
				{ id: 'r3', steps: [node('later', 'Later', [field('late', 'Late', { variable: true, name: 'late' })])] }
			]
		};
		expect(vars(repeat, 'draft')).toEqual(['text', 'verdict']);
		expect(vars(repeat, 'check')).toEqual(['text', 'verdict']);
		expect(vars(repeat, 'plan')).toEqual([]);
		expect(classify('verdict', { inputs: [], values: stepValues(repeat, 'draft', []), variables: ['text', 'verdict', 'late'] })).toBe('variable');

		// Plan, Draft, Review (promotes notes; Revise loops back to Draft), Ship (promotes final).
		const review = node('review', 'Review', [], {
			outcomes: [
				{ id: 'ok', label: 'Approve', fields: [field('notes', 'Notes', { variable: true, name: 'notes' })] },
				{ id: 'redo', label: 'Revise', fields: [], then: { loop: 'draft' } }
			]
		});
		const looped: Flow = {
			rows: [
				{ id: 'l1', steps: [node('plan', 'Plan', [field('aim', 'Aim', { variable: true, name: 'aim' })])] },
				{ id: 'l2', steps: [node('draft', 'Draft')] },
				{ id: 'l3', steps: [review] },
				{ id: 'l4', steps: [node('ship', 'Ship', [field('final', 'Final', { variable: true, name: 'final' })])] }
			]
		};
		expect(vars(looped, 'draft')).toEqual(['aim', 'notes']);
		expect(vars(looped, 'plan')).toEqual([]);
		// After the loop, not before it: Ship's variable stays out of the loop's reach.
		expect(vars(looped, 'review')).toEqual(['aim', 'notes']);
		expect(vars(looped, 'ship')).toEqual(['aim', 'notes']);
	});

	it('never makes an input of a variable’s {{name}}', () => {
		const inputs = withPromptInputs([], 'Use {{summary}} and {{issue}}', false, ['summary']);
		expect(inputs.map((i) => i.name)).toEqual(['issue']);
	});
});

// The fake server's steps as the editor loads and saves them.
function step(id: string, name: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return {
		id,
		name,
		prompt: '',
		position,
		kind: 'prompt',
		answers: [],
		output_fields: [],
		parent_step_id: null,
		...extra
	} as WorkflowStep;
}
const link = (id: string, from: string, to: string | null) =>
	({
		id,
		from_step_id: from,
		to_step_id: to,
		answer_id: null
	}) as WorkflowStepLink;
const summary: OutputField = {
	name: 'summary',
	label: 'Summary',
	type: 'text',
	description: 'What it found'
};

async function load(server: ReturnType<typeof workflowStepsServer>) {
	const steps = await server.steps.list();
	const links = (await server.links.list()).links;
	const loaded = fromServer(steps, links);
	const saved: Saved = { steps, links, groups: [] };
	return {
		flow: loaded.flow,
		ids: loaded.ids,
		saved,
		editable: loaded.editable
	};
}
async function save(server: ReturnType<typeof workflowStepsServer>, state: { flow: Flow; ids: Ids; saved: Saved }) {
	const plan = planSave(state.flow, state.saved, state.ids);
	if ('problem' in plan) throw new Error(plan.problem);
	await applyPlan(plan.ops, state.saved, state.ids, server.steps, server.links, undefined, server.groups);
	return plan.ops;
}
const promote = (flow: Flow, stepId: string, on = true): Flow => {
	const s = stepsOf(flow).find((x) => x.id === stepId)!;
	return updateStep(flow, stepId, {
		outcomes: s.outcomes.map((o) => ({
			...o,
			// IMM-3245: the description is the draft's own now, so it goes along.
			fields: o.fields.map((f) => (on ? { ...f, variable: true, name: f.name ?? 'summary' } : { id: f.id, label: f.label, type: f.type, ...(f.description ? { description: f.description } : {}) }))
		}))
	});
};

describe('loading and saving variables (IMM-3234)', () => {
	it('saves a promotion as variable: true, loads it back pinned, and a no-edit save writes nothing', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0, { output_fields: [summary] }), step('b', 'Ship', 1)], [link('l1', 'a', 'b')]);
		const state = await load(server);
		await save(server, { ...state, flow: promote(state.flow, 'a') });
		expect(server.calls).toEqual([['patch', 'a', { output_fields: [{ ...summary, variable: true }] }]]);

		const again = await load(server);
		expect(again.editable).toBe(true);
		expect(stepsOf(again.flow)[0].outcomes[0].fields[0]).toMatchObject({
			variable: true,
			name: 'summary'
		});
		const writes = server.calls.length;
		expect(planSave(again.flow, again.saved, again.ids)).toEqual({ ops: [] });
		expect(server.calls.length).toBe(writes);

		// Un-promoted, the flag goes.
		await save(server, { ...again, flow: promote(again.flow, 'a', false) });
		expect(server.state().steps[0].output_fields).toEqual([summary]);
	});

	it('saves a rename of a promoted field under its new name, the reader’s {{old}} rewritten', async () => {
		const server = workflowStepsServer(
			[
				step('a', 'Plan', 0, {
					output_fields: [{ ...summary, variable: true }]
				}),
				step('b', 'Ship', 1, { prompt: 'Ship {{summary}}' })
			],
			[link('l1', 'a', 'b')]
		);
		const state = await load(server);
		const before = stepsOf(state.flow)[0];
		const relabelled = updateStep(state.flow, 'a', {
			outcomes: before.outcomes.map((o) => ({
				...o,
				fields: o.fields.map((f) => ({ ...f, label: 'Gist' }))
			}))
		});
		const settled = settleVariables(before, stepsOf(relabelled)[0], (id) => state.ids.fields.get(id));
		let flow = updateStep(relabelled, 'a', settled.step);
		for (const r of settled.renames) flow = renameVariableInFlow(flow, r.from, r.to);
		await save(server, { ...state, flow });
		expect(server.state().steps[0].output_fields).toEqual([
			{
				name: 'gist',
				label: 'Gist',
				type: 'text',
				description: 'What it found',
				variable: true
			}
		]);
		expect(server.state().steps[1].prompt).toBe('Ship {{gist}}');
	});

	/** A step's fields promoted by label: those in `on`, under their lower-cased label; the rest not. */
	const promoteOnly = (flow: Flow, stepId: string, on: string[]): Flow => {
		const s = stepsOf(flow).find((x) => x.id === stepId)!;
		return updateStep(flow, stepId, {
			outcomes: s.outcomes.map((o) => ({
				...o,
				fields: o.fields.map(({ variable: _v, name: _n, ...f }) => (on.includes(f.label) ? { ...f, variable: true, name: f.label.toLowerCase() } : f))
			}))
		});
	};
	const x: OutputField = { name: 'x', label: 'X', type: 'text', description: '' };
	const y: OutputField = { name: 'y', label: 'Y', type: 'text', description: '' };
	const patches = (server: ReturnType<typeof workflowStepsServer>) => server.calls.map((c) => [c[0], c[1]]);

	it('swaps two steps’ variable names in one save: one step first gives its name up unpromoted, then the other, then the first', async () => {
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [{ ...x, variable: true }, y] }), step('b', 'Ship', 1, { output_fields: [x, { ...y, variable: true }] })],
			[link('l1', 'a', 'b')]
		);
		const state = await load(server);
		await save(server, { ...state, flow: promoteOnly(promoteOnly(state.flow, 'a', ['Y']), 'b', ['X']) });
		expect(server.calls).toEqual([
			['patch', 'a', { output_fields: [x, y] }],
			['patch', 'b', { output_fields: [{ ...x, variable: true }, y] }],
			['patch', 'a', { output_fields: [x, { ...y, variable: true }] }]
		]);
	});

	it('gives a variable up in the first write of a step whose fields wait for a new answer', async () => {
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [{ ...x, variable: true }] }), step('b', 'Ship', 1, { output_fields: [x] })],
			[link('l1', 'a', 'b')]
		);
		const state = await load(server);
		let flow = promoteOnly(promoteOnly(state.flow, 'a', []), 'b', ['X']);
		const a = stepsOf(flow).find((s) => s.id === 'a')!;
		// A new named outcome with a field: Plan's fields wait for its answer id (a second write).
		flow = updateStep(flow, 'a', { outcomes: [...a.outcomes, { id: 'blocked', label: 'Blocked', fields: [field('why', 'Why')] }] });
		await save(server, { ...state, flow });
		expect(patches(server)).toEqual([
			['patch', 'a'],
			['patch', 'b'],
			['patch', 'a']
		]);
		expect((server.calls[0][2] as { output_fields: OutputField[] }).output_fields).toEqual([x]);
		expect(server.state().steps.find((s) => s.id === 'b')!.output_fields).toEqual([{ ...x, variable: true }]);
		expect(server.state().steps.find((s) => s.id === 'a')!.output_fields?.map((f) => [f.name, f.variable ?? false])).toEqual([
			['x', false],
			['why', false]
		]);
	});

	it('writes the fields of a step held back by a step name first, when they free a variable another step takes', async () => {
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [{ ...x, variable: true }] }), step('b', 'Ship', 1, { output_fields: [x] })],
			[link('l1', 'a', 'b')]
		);
		const state = await load(server);
		// Plan takes Ship's name and gives x up; Ship becomes Deliver and takes x.
		let flow = promoteOnly(promoteOnly(state.flow, 'a', []), 'b', ['X']);
		flow = updateStep(updateStep(flow, 'a', { title: 'Ship' }), 'b', { title: 'Deliver' });
		await save(server, { ...state, flow });
		expect(server.calls).toEqual([
			['patch', 'a', { output_fields: [x] }],
			['patch', 'b', { name: 'Deliver', output_fields: [{ ...x, variable: true }] }],
			['patch', 'a', { name: 'Ship' }]
		]);
	});

	it('moves a variable from one step to another in one save: the step giving it up is written first', async () => {
		const server = workflowStepsServer(
			[
				step('a', 'Plan', 0, {
					output_fields: [{ ...summary, variable: true }]
				}),
				step('b', 'Ship', 1, { output_fields: [summary] })
			],
			[link('l1', 'a', 'b')]
		);
		const state = await load(server);
		// Ship comes first in the flow, so its patch would go first without the ordering.
		const swapped = { rows: [state.flow.rows[1], state.flow.rows[0]] };
		const flow = promote(promote(swapped, 'a', false), 'b');
		await save(server, { ...state, flow });
		expect(server.state().steps.find((s) => s.id === 'b')!.output_fields).toEqual([{ ...summary, variable: true }]);
		expect(server.state().steps.find((s) => s.id === 'a')!.output_fields).toEqual([summary]);
	});

	it('loads and saves a for-each whose list path is a variable’s bare name, unchanged', async () => {
		const items: OutputField = {
			name: 'items',
			label: 'Items',
			type: 'text_list',
			description: '',
			variable: true
		};
		const server = workflowStepsServer(
			[
				step('a', 'Find', 0, { output_fields: [items] }),
				step('fe', 'For each item', 1, {
					kind: 'for_each',
					list_path: 'items',
					concurrency: 1,
					call_workflow_id: null,
					input_map: {}
				} as Partial<WorkflowStep>),
				step('b', 'Fix', 2, { parent_step_id: 'fe' })
			],
			[link('l1', 'a', 'fe')]
		);
		const state = await load(server);
		expect(state.editable).toBe(true);
		expect(state.flow.rows[1].forEach).toMatchObject({
			stepId: 'a',
			byVariable: true
		});
		expect(planSave(state.flow, state.saved, state.ids)).toEqual({ ops: [] });
	});

	it('the fake server refuses as the server does', async () => {
		const server = workflowStepsServer(
			[
				step('a', 'Plan', 0, {
					output_fields: [{ ...summary, variable: true }]
				}),
				step('b', 'Ship', 1)
			],
			[],
			[],
			{
				workflow: {
					id: 'w',
					name: 'W',
					inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }]
				} as never
			}
		);
		await expect(
			server.steps.patch('b', {
				output_fields: [{ ...summary, variable: true }]
			})
		).rejects.toMatchObject({
			status: 422,
			problem: {
				detail: 'output field "summary" cannot be a variable: step "Plan" already promotes a variable named "summary"'
			}
		});
		await expect(
			server.steps.patch('b', {
				output_fields: [
					{
						name: 'issue',
						label: 'Issue',
						type: 'text',
						description: '',
						variable: true
					}
				]
			})
		).rejects.toMatchObject({
			problem: {
				detail: 'output field "issue" cannot be a variable: the workflow has an input named "issue"'
			}
		});
		await expect(
			server.steps.patch('b', {
				output_fields: [
					{
						name: 'item',
						label: 'Item',
						type: 'text',
						description: '',
						variable: true
					}
				]
			})
		).rejects.toMatchObject({
			problem: {
				detail: 'output field "item" cannot be a variable: item, item_index and steps are reserved names'
			}
		});
		await expect(
			server.workflow.patch('w', {
				inputs: [{ name: 'summary', label: 'Summary', required: true }]
			})
		).rejects.toMatchObject({
			problem: {
				detail: 'input "summary" has the name of a variable that step "Plan" promotes: rename one of them'
			}
		});
	});

	it('the fake server refuses promotion on a yielding step and yield on a promoting one', async () => {
		const server = workflowStepsServer([
			step('fe', 'For each', 0, {
				kind: 'for_each',
				list_path: '',
				concurrency: 1,
				call_workflow_id: null,
				input_map: {}
			} as Partial<WorkflowStep>),
			step('a', 'Draft', 1, {
				parent_step_id: 'fe',
				output_fields: [{ ...summary, variable: true }]
			}),
			step('b', 'Check', 2, {
				parent_step_id: 'fe',
				yield: true
			} as Partial<WorkflowStep>)
		]);
		const words = /cannot be a variable: a step that yields cannot promote its output fields \(turn yield off, or the variable\)/;
		await expect(server.steps.patch('a', { yield: true })).rejects.toMatchObject({
			problem: { detail: expect.stringMatching(words) }
		});
		await expect(
			server.steps.patch('b', {
				output_fields: [
					{
						name: 'verdict',
						label: 'Verdict',
						type: 'text',
						description: '',
						variable: true
					}
				]
			})
		).rejects.toMatchObject({
			problem: { detail: expect.stringMatching(words) }
		});
	});
});
