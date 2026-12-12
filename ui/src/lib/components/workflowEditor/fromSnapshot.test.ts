import { describe, it, expect } from 'vitest';
import type { OutputField } from '$lib/api/outputFields';
import type { WorkflowStep } from '$lib/api/workflowSteps';
import type { WorkflowStepLink } from '$lib/api/workflowLinks';
import { bodyOf, type Row } from './flow';
import { fromSnapshot } from './fromSnapshot';
import { fromServer } from './serverFlow';

// IMM-3263: a run's snapshot loads as the editor's flow, the same as the live data it was taken from.

type Extra = Record<string, unknown>;
interface Spec {
	id: string;
	position: number;
	parent?: string;
	extra?: Extra;
	/** Snapshot only: this step's body is given by nested specs. */
	body?: { steps: Spec[]; links: L[] };
}
type L = [from: string, to: string | null, answer?: string];

const W = '00000000-0000-4000-8000-00000000aaaa';
const snapStep = (s: Spec): Record<string, unknown> => ({
	id: s.id,
	name: s.id.toUpperCase(),
	prompt: `do ${s.id}`,
	skill: '',
	profile: '',
	position: s.position,
	answers: [],
	...s.extra,
	...(s.body ? { body: { steps: s.body.steps.map(snapStep), links: s.body.links.map(snapLink) } } : {})
});
const snapLink = ([from, to, answer]: L) => ({ from_step_id: from, ...(to ? { to_step_id: to } : {}), ...(answer ? { answer_id: answer } : {}) });

/** The live rows the same workflow would have: bodies flattened with parent_step_id, every field present. */
function liveSteps(specs: Spec[], parent: string | null = null): WorkflowStep[] {
	return specs.flatMap((s) => [
		{
			id: s.id,
			workflow_id: W,
			name: s.id.toUpperCase(),
			prompt: `do ${s.id}`,
			skill: '',
			profile: '',
			memory_limit: '',
			memory_request: '',
			cpu_limit: '',
			position: s.position,
			answers: [],
			kind: 'prompt',
			call_workflow_id: null,
			input_map: {},
			list_path: '',
			concurrency: 0,
			join_rule: 'all_succeed',
			output_fields: [],
			show_outputs: null,
			canvas_x: null,
			canvas_y: null,
			group_id: null,
			yield: false,
			created_at: 'x',
			created_by: 'x',
			updated_at: 'x',
			updated_by: 'x',
			...s.extra,
			parent_step_id: parent
		} as WorkflowStep,
		...(s.body ? liveSteps(s.body.steps, s.id) : [])
	]);
}
const liveLinks = (links: L[]) => links.map(([f, t, a], i) => ({ id: `l${i}`, workflow_id: W, from_step_id: f, to_step_id: t, answer_id: a ?? null }) as WorkflowStepLink);
const flatLinks = (specs: Spec[], top: L[]): L[] => [...top, ...specs.flatMap((s) => (s.body ? flatLinks(s.body.steps, s.body.links) : []))];

/** Both sides of a fixture: what fromSnapshot gives for the snapshot and what fromServer gives for the live data. */
function both(specs: Spec[], links: L[], extra: Extra = {}) {
	const snapshot = { workflow_id: W, steps: specs.map(snapStep), links: links.map(snapLink), ...extra } as unknown as Parameters<typeof fromSnapshot>[0];
	const got = fromSnapshot(snapshot);
	const live = fromServer(liveSteps(specs), liveLinks(flatLinks(specs, links)));
	return { got, want: { flow: live.flow, ids: live.ids, reasons: live.reasons } };
}
function same(specs: Spec[], links: L[], extra: Extra = {}) {
	const r = both(specs, links, extra);
	expect(r.got.flow).toEqual(r.want.flow);
	expect(r.got.ids).toEqual(r.want.ids);
	expect(r.got.reasons).toEqual(r.want.reasons);
	return r;
}
const titles = (rows: Row[]) => rows.map((r) => r.steps.map((s) => s.title));

const A1 = '00000000-0000-4000-8000-0000000000a1';
const A2 = '00000000-0000-4000-8000-0000000000a2';
const items: OutputField = { name: 'items', label: 'Items', type: 'text_list', description: '' };
const answers = (...ids: string[]) => ids.map((id, i) => ({ id, label: i === 0 ? 'Yes' : 'No', condition: '' }));

describe('fromSnapshot', () => {
	it('loads a plain chain', () => {
		const { got } = same([{ id: 'a', position: 0 }, { id: 'b', position: 1 }, { id: 'c', position: 2 }], [['a', 'b'], ['b', 'c']]);
		expect(got.reasons).toEqual([]);
		expect(titles(got.flow.rows)).toEqual([['A'], ['B'], ['C']]);
		expect(got.ids.steps.get(got.flow.rows[1].steps[0].id)).toBe('b');
	});

	it('loads answer routes, including End', () => {
		const { got } = same(
			[
				{ id: 'a', position: 0, extra: { answers: answers(A1, A2) } },
				{ id: 'b', position: 1 },
				{ id: 'c', position: 2 }
			],
			[['a', 'c', A1], ['a', null, A2], ['a', 'b'], ['b', 'c']]
		);
		const a = got.flow.rows[0].steps[0];
		expect(a.outcomes.map((o) => o.then)).toEqual([{ step: got.flow.rows[2].steps[0].id }, 'end']);
		expect([...got.ids.answers.values()]).toEqual([A1, A2]);
	});

	it('loads a parallel split and join with its join_rule', () => {
		const { got } = same(
			[
				{ id: 'a', position: 0 },
				{ id: 'b', position: 1, extra: { group_id: 'g1' } },
				{ id: 'c', position: 2, extra: { group_id: 'g1' } },
				{ id: 'j', position: 3, extra: { kind: 'join', join_rule: 'first', name: 'J' } },
				{ id: 'z', position: 4 }
			],
			[['a', 'b'], ['a', 'c'], ['b', 'j'], ['c', 'j'], ['j', 'z']],
			{ groups: [{ id: 'g1', label: 'Fan', color: 'blue' }] }
		);
		const row = got.flow.rows[1];
		expect(row.mode).toBe('parallel');
		expect(row.waitFor).toBe('first');
		expect([...got.ids.groups.values()]).toEqual(['g1']);
	});

	it('loads a Repeat loop shape', () => {
		const { got } = same(
			[
				{ id: 'a', position: 0 },
				{ id: 'b', position: 1, extra: { answers: answers(A1, A2) } },
				{ id: 'z', position: 2 }
			],
			[['a', 'b'], ['b', 'a'], ['b', 'z', A1]]
		);
		expect(got.reasons).toEqual([]);
		expect(got.flow.rows.some((r) => r.repeat)).toBe(true);
	});

	it('loads an approval gate with show_outputs', () => {
		const { got } = same(
			[
				{ id: 'a', position: 0, extra: { output_fields: [items] } },
				{ id: 'g', position: 1, extra: { kind: 'approval', prompt: 'ok?', answers: answers(A1, A2), show_outputs: ['steps.a.output.items'] } }
			],
			[['a', 'g']]
		);
		const gate = got.flow.rows[1].steps[0];
		expect(gate.kind).toBe('approval');
		expect(gate.showOutputs).toEqual(['steps.a.output.items']);
	});

	it('loads a sub_workflow step', () => {
		const callee = '00000000-0000-4000-8000-00000000bbbb';
		const { got } = same(
			[
				{ id: 'a', position: 0 },
				{ id: 'w', position: 1, extra: { kind: 'sub_workflow', prompt: '', call_workflow_id: callee, call_workflow_name: 'Callee', input_map: { x: '{{a}}' } } }
			],
			[['a', 'w']]
		);
		const w = got.flow.rows[1].steps[0];
		expect(w.callWorkflowId).toBe(callee);
		expect(w.inputMap).toEqual({ x: '{{a}}' });
	});

	it('loads a call-form for-each', () => {
		const callee = '00000000-0000-4000-8000-00000000bbbb';
		const { got } = same(
			[
				{ id: 'a', position: 0, extra: { output_fields: [items] } },
				{ id: 'fe', position: 1, extra: { kind: 'for_each', prompt: '', name: 'Each', list_path: 'steps.a.output.items', concurrency: 2, call_workflow_id: callee, input_map: { i: '{{item}}' } } }
			],
			[['a', 'fe']]
		);
		expect(got.reasons).toEqual([]);
		expect(got.flow.rows[1].forEach?.concurrency).toBe(2);
	});

	it('loads a body for-each with a nested body and yield', () => {
		const inner: Spec = { id: 'in', position: 4, extra: { kind: 'for_each', prompt: '', list_path: 'steps.b.output.items', concurrency: 1, yield: true }, body: { steps: [{ id: 'd', position: 5, extra: { yield: true } }], links: [] } };
		const { got } = same(
			[
				{ id: 'a', position: 0, extra: { output_fields: [items] } },
				{
					id: 'fe',
					position: 1,
					extra: { kind: 'for_each', prompt: '', list_path: 'steps.a.output.items', concurrency: 1 },
					body: { steps: [{ id: 'b', position: 2, extra: { output_fields: [items] } }, { id: 'c', position: 3, extra: { yield: true } }, inner], links: [['b', 'c'], ['c', 'in']] }
				},
				{ id: 'z', position: 6 }
			],
			[['a', 'fe'], ['fe', 'z']]
		);
		expect(got.reasons).toEqual([]);
		const body = bodyOf(got.flow.rows[1].forEach!);
		expect(titles(body.filter((r) => !r.forEach))).toEqual([['B'], ['C']]);
		expect(body[1].steps[0].yield).toBe(true);
		const nested = body.find((r) => r.forEach)!;
		expect(nested.forEach!.yield).toBe(true);
		expect(titles(bodyOf(nested.forEach!))).toEqual([['D']]);
		expect(got.ids.steps.get(bodyOf(nested.forEach!)[0].steps[0].id)).toBe('d');
	});

	it('takes group membership when groups are present, and loads without them', () => {
		const specs = (g: string | null): Spec[] => [
			{ id: 'a', position: 0, extra: { group_id: g } },
			{ id: 'b', position: 1, extra: { group_id: g } }
		];
		const withGroups = same(specs('g1'), [['a', 'b']], { groups: [{ id: 'g1', label: 'Pair', color: 'red' }] });
		expect(withGroups.got.flow.rows).toHaveLength(1);
		expect(withGroups.got.flow.rows[0].mode).toBe('sequential');
		expect([...withGroups.got.ids.groups.values()]).toEqual(['g1']);
		const without = same(specs(null), [['a', 'b']]);
		expect(without.got.flow.rows).toHaveLength(2);
		expect(without.got.ids.groups.size).toBe(0);
	});

	it('loads an old run with no kinds, join rules or bodies as prompts', () => {
		const snapshot = {
			workflow_id: W,
			steps: [
				{ id: 'a', name: 'A', prompt: 'p', skill: '', profile: '', position: 0, answers: null },
				{ id: 'b', name: 'B', prompt: 'q', skill: '', profile: '', position: 1, answers: [] }
			],
			links: [{ from_step_id: 'a', to_step_id: 'b' }]
		} as unknown as Parameters<typeof fromSnapshot>[0];
		const got = fromSnapshot(snapshot);
		expect(got.reasons).toEqual([]);
		expect(titles(got.flow.rows)).toEqual([['A'], ['B']]);
		expect(got.flow.rows[0].steps[0].kind).toBeUndefined();
		const live = fromServer(liveSteps([{ id: 'a', position: 0 }, { id: 'b', position: 1 }]).map((s) => ({ ...s, prompt: s.id === 'a' ? 'p' : 'q' })), liveLinks([['a', 'b']]));
		expect(got.flow).toEqual(live.flow);
	});

	it('reports what it cannot show instead of throwing', () => {
		const dup = fromSnapshot({ workflow_id: W, steps: [snapStep({ id: 'a', position: 0 }), snapStep({ id: 'a', position: 1 })], links: [] } as never);
		expect(dup.flow.rows).toEqual([]);
		expect(dup.reasons).toHaveLength(1);
		const dangling = fromSnapshot({ workflow_id: W, steps: [snapStep({ id: 'a', position: 0 })], links: [{ from_step_id: 'gone', to_step_id: 'a' }] } as never);
		expect(dangling.reasons.length).toBeGreaterThan(0);
		const bad = fromSnapshot(null as never);
		expect(bad.flow.rows).toEqual([]);
		expect(fromSnapshot({ steps: null, links: null } as never).flow.rows).toEqual([]);
	});
});
