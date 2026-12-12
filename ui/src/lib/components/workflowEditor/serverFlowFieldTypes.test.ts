import { describe, it, expect } from 'vitest';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { ApiError } from '$lib/api';
import { steps as stepsOf, updateStep, type Flow, type OutputFieldDraft } from './flow';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { applyPlan, fromServer, markSaved, planSave, type Ids, type Saved } from './serverFlow';
import { bodyValues, stepValues } from './prompts';

// IMM-3245: yes/no and list-of-objects fields and field descriptions: load, save, the server's checks in its words,
// suggestions into a list of objects, and the fake server's field rules.

function step(id: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return { id, name: id.toUpperCase(), prompt: `do ${id}`, position, kind: 'prompt', answers: [], output_fields: [], parent_step_id: null, ...extra } as WorkflowStep;
}
const link = (id: string, from: string, to: string | null) => ({ id, from_step_id: from, to_step_id: to, answer_id: null }) as WorkflowStepLink;

const W = '00000000-0000-4000-8000-00000000aaaa';
const issues: OutputField = {
	name: 'issues',
	label: 'Issues',
	type: 'object', list: true,
	description: 'Every open issue',
	fields: [
		{ name: 'id', label: 'Id', type: 'number', description: 'Its number' },
		{ name: 'urgent', label: 'Urgent', type: 'yes_no', description: '' }
	]
};
const done: OutputField = { name: 'done', label: 'Done', type: 'yes_no', description: '' };

type State = { flow: Flow; ids: Ids; saved: Saved };
function open(server: ReturnType<typeof workflowStepsServer>): State {
	const saved = server.state() as Saved;
	const { flow, ids, editable, reasons } = fromServer(saved.steps, saved.links);
	expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
	return { flow, ids, saved };
}
const plan = (st: State) => {
	const p = planSave(st.flow, st.saved, st.ids);
	if ('problem' in p) throw new Error(p.problem);
	return p.ops;
};
const problem = (st: State) => {
	const p = planSave(st.flow, st.saved, st.ids);
	return 'problem' in p ? p.problem : null;
};
/** Saves on the fake server, then checks a second save and a reload write nothing. */
async function saveAndReload(server: ReturnType<typeof workflowStepsServer>, st: State) {
	const ops = plan(st);
	await applyPlan(ops, st.saved, st.ids, server.steps, server.links, undefined, server.groups);
	st.flow = markSaved(st.flow, st.ids);
	expect(plan(st)).toEqual([]);
	const back = server.state() as Saved;
	const again = fromServer(back.steps, back.links);
	expect(again.editable).toBe(true);
	expect(planSave(again.flow, back, again.ids)).toEqual({ ops: [] });
	return ops;
}
const fieldsOfStep = (st: State, id = 'a') => stepsOf(st.flow).find((s) => s.id === id)!.outcomes[0].fields;
const setFields = (st: State, fn: (fs: OutputFieldDraft[]) => OutputFieldDraft[], id = 'a') => {
	const s = stepsOf(st.flow).find((x) => x.id === id)!;
	const o = s.outcomes[0] ?? { id: 'o', label: null, fields: [] };
	st.flow = updateStep(st.flow, id, { outcomes: [{ ...o, fields: fn(o.fields) }] });
};
const stored = (server: ReturnType<typeof workflowStepsServer>, id = 'a') => server.state().steps.find((s) => s.id === id)!.output_fields;

describe('loading yes/no and list-of-objects fields (IMM-3245)', () => {
	it('loads them editable, with descriptions and the objects’ fields, and a no-edit save writes nothing', () => {
		const { flow, ids, editable, reasons } = fromServer([step('a', 0, { output_fields: [done, issues] })], []);
		expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
		expect(stepsOf(flow)[0].outcomes[0].fields).toEqual([
			{ id: 'saved-a-done', label: 'Done', type: 'yes_no' },
			{
				id: 'saved-a-issues',
				label: 'Issues',
				type: 'object', list: true,
				description: 'Every open issue',
				fields: [
					{ id: 'saved-a-issues-id', label: 'Id', type: 'number', name: 'id', description: 'Its number' },
					{ id: 'saved-a-issues-urgent', label: 'Urgent', type: 'yes_no', name: 'urgent' }
				]
			}
		]);
		expect(planSave(flow, { steps: [step('a', 0, { output_fields: [done, issues] })], links: [] }, ids)).toEqual({ ops: [] });
	});

	it('loads a gate’s yes/no and list-of-objects fields editable too', () => {
		const gate = step('g', 0, { kind: 'approval', answers: [{ id: 'aaaaaaaa-0000-4000-8000-000000000001', label: 'Approve', condition: '' }], output_fields: [done, issues] } as Partial<WorkflowStep>);
		const { flow, editable } = fromServer([gate], []);
		expect(editable).toBe(true);
		expect(stepsOf(flow)[0].gateFields!.map((f) => f.type)).toEqual(['yes_no', 'object']);
	});
});

describe('saving yes/no and list-of-objects fields (IMM-3245)', () => {
	it('saves a new yes/no field and a list of objects with its fields, and reloads them', async () => {
		const server = workflowStepsServer([step('a', 0)], []);
		const st = open(server);
		setFields(st, () => [
			{ id: 'f1', label: 'Done', type: 'yes_no' },
			{ id: 'f2', label: 'Open issues', type: 'object', list: true, description: 'Each one open', fields: [{ id: 'x1', label: 'Issue id', type: 'number' }, { id: 'x2', label: 'Labels', type: 'text', list: true, description: 'Its labels' }] }
		]);
		const ops = await saveAndReload(server, st);
		expect(ops).toEqual([
			expect.objectContaining({
				op: 'patch',
				body: {
					output_fields: [
						{ name: 'done', label: 'Done', type: 'yes_no', description: '' },
						{
							name: 'open_issues',
							label: 'Open issues',
							type: 'object', list: true,
							description: 'Each one open',
							fields: [
								{ name: 'issue_id', label: 'Issue id', type: 'number', description: '' },
								{ name: 'labels', label: 'Labels', type: 'text', list: true, description: 'Its labels' }
							]
						}
					]
				}
			})
		]);
	});

	it('keeps a saved field of the objects’ name when its label changes, so references hold', async () => {
		const server = workflowStepsServer([step('a', 0)], []);
		const st = open(server);
		setFields(st, () => [{ id: 'f2', label: 'Issues', type: 'object', list: true, fields: [{ id: 'x1', label: 'Id', type: 'number' }] }]);
		await saveAndReload(server, st);
		// Renamed after the save that named it, in the same visit (no reload).
		setFields(st, (fs) => fs.map((f) => ({ ...f, fields: f.fields!.map((x) => ({ ...x, label: 'Issue number' })) })));
		await saveAndReload(server, st);
		expect(stored(server)![0].fields).toEqual([{ name: 'id', label: 'Issue number', type: 'number', description: '' }]);
	});

	it('saves an edited description, a cleared one, and a description of a field of the objects', async () => {
		const server = workflowStepsServer([step('a', 0, { output_fields: [done, issues] })], []);
		const st = open(server);
		setFields(st, (fs) => fs.map((f) => (f.id === 'saved-a-done' ? { ...f, description: 'Whether it finished' } : { ...f, description: '', fields: f.fields!.map((x) => ({ ...x, description: x.name === 'urgent' ? 'Needs doing today' : x.description })) })));
		const ops = await saveAndReload(server, st);
		expect(ops).toHaveLength(1);
		expect(stored(server)).toEqual([
			{ name: 'done', label: 'Done', type: 'yes_no', description: 'Whether it finished' },
			{
				name: 'issues',
				label: 'Issues',
				type: 'object', list: true,
				description: '',
				fields: [
					{ name: 'id', label: 'Id', type: 'number', description: 'Its number' },
					{ name: 'urgent', label: 'Urgent', type: 'yes_no', description: 'Needs doing today' }
				]
			}
		]);
	});

	it('saves an added, retyped and removed field of the objects', async () => {
		const server = workflowStepsServer([step('a', 0, { output_fields: [issues] })], []);
		const st = open(server);
		setFields(st, (fs) => fs.map((f) => ({ ...f, fields: [{ ...f.fields![1], type: 'text' as const }, { id: 'new', label: 'Owner', type: 'text' as const }] })));
		await saveAndReload(server, st);
		expect(stored(server)![0].fields!.map((x) => [x.name, x.type])).toEqual([
			['urgent', 'text'],
			['owner', 'text']
		]);
	});

	it('saves a promoted list of objects and yes/no field: the server lets any type be a variable', async () => {
		const server = workflowStepsServer([step('a', 0, { output_fields: [done, issues] })], []);
		const st = open(server);
		setFields(st, (fs) => fs.map((f) => ({ ...f, variable: true, name: f.label.toLowerCase() })));
		await saveAndReload(server, st);
		expect(stored(server)!.map((f) => [f.name, f.variable])).toEqual([
			['done', true],
			['issues', true]
		]);
	});
});

describe('the server’s checks, in its words (IMM-3245)', () => {
	const st = (fields: OutputFieldDraft[]): State => {
		const s = open(workflowStepsServer([step('a', 0)], []));
		setFields(s, () => fields);
		return s;
	};
	it.each([
		['a list of objects with no field', [{ id: 'f', label: 'Issues', type: 'object', list: true }], 'Output field “Issues”: an object needs at least one field.'],
		['a list of objects with only an unnamed new field', [{ id: 'f', label: 'Issues', type: 'object', list: true, fields: [{ id: 'x', label: '', type: 'text' }] }], 'Output field “Issues”: an object needs at least one field.'],
		['21 fields of the objects', [{ id: 'f', label: 'Issues', type: 'object', list: true, fields: Array.from({ length: 21 }, (_, i) => ({ id: `x${i}`, label: `F${i}`, type: 'text' })) }], 'Output field “Issues”: an object has at most 20 fields.'],
		['a label over 100 characters', [{ id: 'f', label: 'L'.repeat(101), type: 'yes_no' }], `Output field “${'L'.repeat(101)}”: the label must be 1 to 100 characters.`],
		['a description over 500 characters', [{ id: 'f', label: 'Done', type: 'yes_no', description: 'd'.repeat(501) }], 'Output field “Done”: the description must be at most 500 characters.'],
		['a field of the objects with a long description', [{ id: 'f', label: 'Issues', type: 'object', list: true, fields: [{ id: 'x', label: 'Id', type: 'number', description: 'd'.repeat(501) }] }], 'Output field “Issues” field “Id”: the description must be at most 500 characters.'],
		['a NUL character', [{ id: 'f', label: 'Issues', type: 'object', list: true, fields: [{ id: 'x', label: 'I\u0000d', type: 'number' }] }], 'Output field “Issues” field “I\u0000d”: must not contain a NUL character.'],
		['21 fields', Array.from({ length: 21 }, (_, i) => ({ id: `f${i}`, label: `F${i}`, type: 'text' })), 'A step declares at most 20 output fields. Remove one to save.']
	] as [string, OutputFieldDraft[], string][])('pauses saving on %s', (_, fields, want) => {
		expect(problem(st(fields))).toBe(want);
	});

	it('the fake server refuses what the server does, in its words', async () => {
		const server = workflowStepsServer([step('a', 0)], []);
		const refused = async (output_fields: unknown) => {
			try {
				await server.steps.patch('a', { output_fields } as never);
			} catch (e) {
				return (e as ApiError).problem?.detail ?? String(e);
			}
			return 'accepted';
		};
		const f = (extra: Partial<OutputField> = {}) => ({ name: 'issues', label: 'Issues', type: 'object', list: true, description: '', ...extra });
		const s = (extra: Record<string, unknown> = {}) => ({ name: 'id', label: 'Id', type: 'number', description: '', ...extra });
		expect(await refused([f()])).toBe('output field "issues": an object needs at least one field');
		expect(await refused([f({ fields: Array.from({ length: 21 }, (_, i) => s({ name: `f${i}` })) as never })])).toBe('output field "issues": an object has at most 20 fields');
		expect(await refused([f({ fields: [s({ type: 'object' })] as never })])).toBe('output field "issues" field "id": an object cannot hold another object; declare it with fields of text, number or yes_no, each of which may be a list');
		expect(await refused([f({ fields: [s(), s()] as never })])).toBe('output field "issues" field "id" is declared twice');
		expect(await refused([f({ fields: [s({ label: ' ' })] as never })])).toBe('output field "issues" field 0: the label must be 1 to 100 characters');
		expect(await refused([f({ fields: [s({ name: 'Id' })] as never })])).toBe('output field "issues" field 0: name "Id" must be a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters');
		expect(await refused([f({ type: 'yes_no', fields: [s()] as never })])).toBe('output field "issues": only an object field has fields');
		expect(await refused([f({ type: 'date' as never })])).toBe('output field "issues": type must be one of text, number, yes_no, object');
		expect(await refused([f({ type: 'yes_no', description: 'd'.repeat(501) })])).toBe('output_fields[0]: the description must be at most 500 characters');
		expect(await refused([f({ fields: [s({ label: ' Id ' })] as never })])).toBe('accepted');
		expect(stored(server)![0].fields).toEqual([s()]);
	});
});

describe('suggestions into a list of objects (IMM-3245)', () => {
	const steps = [
		step('a', 0, { name: 'Find', output_fields: [issues] }),
		step('fe', 1, { name: 'For each fe', kind: 'for_each', prompt: '', list_path: 'steps.find.output.issues', concurrency: 1, call_workflow_id: W, input_map: { item: '{{item}}' } } as Partial<WorkflowStep>),
		step('b', 2, { name: 'Report' })
	];
	const links = [link('l1', 'a', 'fe'), link('l2', 'fe', 'b')];

	it('loads a for-each over a list of objects, and its mapping offers item.<field>', () => {
		const { flow, ids, editable, reasons } = fromServer(steps, links);
		expect({ editable, reasons }).toEqual({ editable: true, reasons: [] });
		const row = flow.rows.find((r) => r.forEach)!;
		expect(row.forEach!.fieldId).toBe('saved-a-issues');
		const values = bodyValues(flow, row.id, [], (id) => ids.fields.get(id));
		expect(values.filter((v) => v.source === 'item').map((v) => [v.path, v.type])).toEqual([
			['item', 'object'],
			['item.id', 'number'],
			['item.urgent', 'yes_no'],
			['item_index', 'number']
		]);
		expect(planSave(flow, { steps, links }, ids)).toEqual({ ops: [] });
	});

	it('offers a list of objects and a yes/no field to a later step’s {{ list, with their types', () => {
		const { flow, ids } = fromServer([step('a', 0, { name: 'Find', output_fields: [issues, done] }), step('b', 1, { name: 'Report' })], [link('l1', 'a', 'b')]);
		const values = stepValues(flow, 'b', [], (id) => ids.fields.get(id));
		expect(values.filter((v) => v.group === 'Find').map((v) => [v.path, v.type])).toEqual([
			['steps.find.answer', 'text'],
			['steps.find.output.issues', 'object_list'],
			['steps.find.output.done', 'yes_no']
		]);
		expect(values.find((v) => v.path === 'steps.find.output.issues')!.itemFields).toEqual([
			{ name: 'id', label: 'Id', type: 'number' },
			{ name: 'urgent', label: 'Urgent', type: 'yes_no' }
		]);
	});
});

describe('every base type as a list or not (IMM-3274)', () => {
	const base = ['text', 'number', 'yes_no', 'object'] as const;
	const combos = base.flatMap((type) => [false, true].map((list) => ({ type, list })));
	const label = ({ type, list }: { type: string; list: boolean }) => `${type}${list ? ' list' : ''}`;
	const fieldOf = ({ type, list }: { type: (typeof base)[number]; list: boolean }): OutputField => ({
		name: `${type}${list ? '_list' : ''}`,
		label: label({ type, list }),
		type,
		...(list ? { list: true } : {}),
		description: '',
		...(type === 'object' ? { fields: [{ name: 'n', label: 'N', type: 'number' as const, description: '' }, { name: 'tags', label: 'Tags', type: 'text' as const, list: true, description: '' }] } : {})
	});

	it('loads all eight, saves nothing without an edit, and saves a new one in the new form', async () => {
		const server = workflowStepsServer([step('a', 0, { output_fields: combos.map(fieldOf) })], []);
		const st = open(server);
		expect(fieldsOfStep(st).map((f) => [f.type, f.list === true])).toEqual(combos.map((c) => [c.type, c.list]));
		expect(plan(st)).toEqual([]);
		// A new list of numbers beside them.
		setFields(st, (fs) => [...fs, { id: 'new', label: 'Scores', type: 'number', list: true }]);
		await saveAndReload(server, st);
		expect(stored(server)!.at(-1)).toEqual({ name: 'scores', label: 'Scores', type: 'number', list: true, description: '' });
		expect(fieldsOfStep(st).at(-1)).toMatchObject({ type: 'number', list: true });
	});

	it('loads the legacy list types as text and objects with list set, and writes them back in the new form only on an edit', async () => {
		const legacy = [
			{ name: 'ids', label: 'Ids', type: 'text_list', description: '' },
			{ name: 'parts', label: 'Parts', type: 'object_list', description: '', fields: [{ name: 'tags', label: 'Tags', type: 'text_list', description: '' }] }
		] as OutputField[];
		const server = workflowStepsServer([step('a', 0, { output_fields: legacy })], []);
		const st = open(server);
		expect(fieldsOfStep(st)).toMatchObject([{ type: 'text', list: true }, { type: 'object', list: true, fields: [{ type: 'text', list: true }] }]);
		// No edit, no write: a stored legacy declaration is not rewritten by a save.
		expect(plan(st)).toEqual([]);
	});

	it('offers a for-each every list type, and an item of text, number or yes/no', () => {
		const fields = [fieldOf({ type: 'number', list: true }), fieldOf({ type: 'yes_no', list: true }), fieldOf({ type: 'text', list: false })];
		const { flow, ids } = fromServer([step('a', 0, { name: 'Find', output_fields: fields }), step('b', 1, { name: 'Report' })], [link('l1', 'a', 'b')]);
		const values = stepValues(flow, 'b', [], (id) => ids.fields.get(id));
		expect(values.filter((v) => v.group === 'Find').map((v) => [v.path, v.type])).toEqual([
			['steps.find.answer', 'text'],
			['steps.find.output.number_list', 'number_list'],
			['steps.find.output.yes_no_list', 'yes_no_list'],
			['steps.find.output.text', 'text']
		]);
	});
});
