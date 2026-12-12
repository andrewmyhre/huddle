import { describe, expect, it } from 'vitest';
import type { WorkflowRunStep } from '$lib/api/workflowRuns';
import { assignLanes, branches, fallsThrough, parseRoute, routeKey, takenRoute, takenRoutes, thenKind, type Branch } from './branches';
import type { CardRun } from './runGraph';
import type { Flow, Outcome, StepNode, Then } from './flow';

const out = (id: string, label: string | null, then?: Then): Outcome => ({ id, label, fields: [], ...(then ? { then } : {}) });
const node = (id: string, outcomes: Outcome[] = [], then?: Then): StepNode => ({ id, title: id[0].toUpperCase() + id.slice(1), prompt: '', outcomes, ...(then ? { then } : {}) });

/** IMM-3238: Plan, Review (Approve on to Ship, Again back to Plan, Stop ends), Docs, Ship; Plan's own route jumps to Ship. */
const flow = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [node('plan', [], { step: 'ship' })] },
		{ id: 'row-2', steps: [node('review', [out('o-ok', 'Approve', { step: 'ship' }), out('o-again', 'Again', { loop: 'plan' }), out('o-stop', 'Stop', 'end'), out('o-next', 'Later')])] },
		{ id: 'row-3', steps: [node('docs')] },
		{ id: 'row-4', steps: [node('ship')] }
	]
});

describe('branches (IMM-3238)', () => {
	it('names each target kind', () => {
		expect([undefined, 'next', 'end', { step: 'a' }, { loop: 'a' }].map((t) => thenKind(t as Then | undefined))).toEqual(['next', 'next', 'end', 'forward', 'back']);
	});

	it('draws every route that is not next, labelled with its outcome, with its span and target row', () => {
		const list = branches(flow());
		expect(list.map((b) => [b.key, b.kind, b.label, b.target, b.targetRow, b.from, b.to])).toEqual([
			['plan:any', 'forward', '', 'ship', 'row-4', 0, 3],
			['review:o-ok', 'forward', 'Approve', 'ship', 'row-4', 1, 3],
			['review:o-again', 'back', 'Again', 'plan', 'row-1', 1, 0],
			// IMM-3251: End is the scope's End node, one past its last row.
			['review:o-stop', 'end', 'Stop', null, null, 1, 4]
		]);
	});

	it('gives connectors whose spans touch their own lanes, shortest nearest the cards, per side', () => {
		const lanes = Object.fromEntries(branches(flow()).map((b) => [b.key, b.lane]));
		// Approve (rows 1 to 3) is shorter than Plan's own (0 to 3), so it takes the inner lane. IMM-3251: Stop's End runs
		// down the left, outside Again's loop it touches at Review (see the next test).
		expect(lanes).toEqual({ 'plan:any': 1, 'review:o-ok': 0, 'review:o-again': 0, 'review:o-stop': 1 });
		const span = (key: string, from: number, to: number): Branch => ({ key, stepId: key, outcomeId: null, label: '', kind: 'forward', target: 'x', targetRow: 'x', scope: null, from, to, side: 'right', lane: 0 });
		// Spans that do not touch share a lane; touching rows at the ends count as touching.
		expect(assignLanes([span('a', 0, 1), span('b', 2, 3), span('c', 1, 2)]).map((b) => b.lane)).toEqual([0, 0, 1]);
	});

	it('IMM-3251: runs a scope’s Ends down one shared lane, on the side whose lanes they cross fewer times', () => {
		const sides = (f: Flow) => Object.fromEntries(branches(f).map((b) => [b.key, `${b.side} ${b.lane}`]));
		// On the right, Stop's run out of Review would cross Plan's lane (rows 0 to 3, past Review); on the left it meets
		// only Again, which ends at Review. So the left.
		expect(sides(flow())).toEqual({ 'plan:any': 'right 1', 'review:o-ok': 'right 0', 'review:o-again': 'left 0', 'review:o-stop': 'left 1' });
		// No crossing either way: the right, outside the jump. Every End of the scope shares the lane.
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('a', [out('a-no', 'No', 'end'), out('a-go', 'Go', { step: 'c' })])] },
				{ id: 'row-2', steps: [node('b')] },
				{ id: 'row-3', steps: [node('c', [], 'end')] }
			]
		};
		expect(sides(f)).toEqual({ 'a:a-no': 'right 1', 'a:a-go': 'right 0', 'c:any': 'right 1' });
		// A Stop out of B would cross Go's lane on the right (Go runs past B), so then they all take the left.
		f.rows[1].steps[0] = node('b', [], 'end');
		expect(sides(f)).toEqual({ 'a:a-no': 'left 0', 'a:a-go': 'right 0', 'b:any': 'left 0', 'c:any': 'left 0' });
	});

	it('IMM-3251: reads a route key back, a step id holding a colon (a call form’s) included', () => {
		expect(parseRoute(routeKey('plan', 'o-1'))).toEqual({ stepId: 'plan', outcomeId: 'o-1' });
		expect(parseRoute(routeKey('row-2:call', null))).toEqual({ stepId: 'row-2:call', outcomeId: null });
	});

	it('labels a step’s own route Other beside named outcomes, and draws nothing for a parallel group or a Repeat', () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('a', [out('o1', 'Yes')], 'end')] },
				{ id: 'row-2', steps: [node('b', [out('o2', 'Go', 'end')]), node('c')], mode: 'parallel' },
				{ id: 'row-3', steps: [node('d', [out('o3', 'Done', 'end')])], repeat: { untilOutcomeId: 'o3' } }
			]
		};
		expect(branches(f).map((b) => [b.key, b.label])).toEqual([['a:any', 'Other']]);
	});

	it('keeps a body’s branches in its own scope', () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('list')] },
				{ id: 'row-2', steps: [], forEach: { stepId: 'list', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [node('x')] }, { id: 'row-4', steps: [node('y', [], { loop: 'x' })] }] } }
			]
		};
		expect(branches(f).map((b) => [b.key, b.kind, b.scope, b.targetRow, b.from, b.to])).toEqual([['y:any', 'back', 'row-2', 'row-3', 1, 0]]);
	});

	it('reads the route a run took from its latest execution’s answer', () => {
		const step = flow().rows[1].steps[0];
		const card = (answer: string) => ({ last: { answer } as WorkflowRunStep }) as CardRun;
		expect(takenRoute(step, undefined)).toBeUndefined();
		expect(takenRoute(step, card(''))).toBeUndefined();
		expect(takenRoute(step, card('again'))).toBe('o-again');
		// Any, or an answer no outcome has, took the step's own route.
		expect(takenRoute(step, card('Any'))).toBeNull();
		expect([...takenRoutes(flow(), { review: card('Stop'), plan: card('Any') })]).toEqual([routeKey('plan', null), routeKey('review', 'o-stop')]);
	});

	it('matches the run’s answer by its answer id when the execution has one, and by its label otherwise', () => {
		const step = flow().rows[1].steps[0];
		const card = (answer: string, answer_id?: string) => ({ last: { answer, ...(answer_id ? { answer_id } : {}) } as WorkflowRunStep }) as CardRun;
		const answerOf = (id: string) => ({ 'o-ok': 'a-ok', 'o-again': 'a-again' })[id];
		// Renamed since the run: the label no longer matches, the id still does.
		expect(takenRoute(step, card('Old name', 'a-again'), answerOf)).toBe('o-again');
		// The id wins over a label that names another outcome.
		expect(takenRoute(step, card('Approve', 'a-again'), answerOf)).toBe('o-again');
		// An id no outcome has, or no map of ids: the label decides.
		expect(takenRoute(step, card('Stop', 'a-gone'), answerOf)).toBe('o-stop');
		expect(takenRoute(step, card('Approve', 'a-again'))).toBe('o-ok');
		expect([...takenRoutes(flow(), { review: card('Old name', 'a-ok') }, answerOf)]).toEqual([routeKey('review', 'o-ok')]);
	});
});

describe('fallsThrough (IMM-3278)', () => {
	const st = (id: string, outcomes: { id: string; label: string | null; fields: never[]; then?: Then }[] = [], then?: Then) => ({ id, title: id, prompt: '', outcomes, ...(then ? { then } : {}) });
	it('follows a plain step: its own route without named outputs, any named output going Next with them', () => {
		expect(fallsThrough({ id: 'r', steps: [st('a')] })).toBe(true);
		expect(fallsThrough({ id: 'r', steps: [st('a', [], 'end')] })).toBe(false);
		expect(fallsThrough({ id: 'r', steps: [st('a', [], { step: 'x' })] })).toBe(false);
		expect(fallsThrough({ id: 'r', steps: [st('a', [{ id: 'o', label: 'Yes', fields: [], then: 'end' }, { id: 'p', label: 'No', fields: [] }])] })).toBe(true);
		// Any (the step's own route) is still Next, and the agent may answer Any: the line stays.
		expect(fallsThrough({ id: 'r', steps: [st('a', [{ id: 'o', label: 'Yes', fields: [], then: 'end' }, { id: 'p', label: 'No', fields: [], then: { loop: 'a' } }])] })).toBe(true);
		expect(fallsThrough({ id: 'r', steps: [st('a', [{ id: 'o', label: 'Yes', fields: [], then: 'end' }, { id: 'p', label: 'No', fields: [], then: { loop: 'a' } }], 'end')] })).toBe(false);
	});
	it('counts only a gate\'s answers, which have no Any', () => {
		const gate = (then: Then) => ({ ...st('g', [{ id: 'o', label: 'Approve', fields: [], then }, { id: 'p', label: 'Request changes', fields: [], then: 'end' as Then }]), kind: 'approval' as const });
		expect(fallsThrough({ id: 'r', steps: [gate('end')] })).toBe(false);
		expect(fallsThrough({ id: 'r', steps: [gate('next')] })).toBe(true);
	});
	it('always holds for containers and groups', () => {
		expect(fallsThrough({ id: 'r', steps: [st('a', [], 'end'), st('b', [], 'end')], mode: 'parallel' })).toBe(true);
		expect(fallsThrough({ id: 'r', steps: [st('a'), st('b', [{ id: 'o', label: 'Stop', fields: [], then: 'end' }])], mode: 'sequential' })).toBe(true);
		expect(fallsThrough({ id: 'r', steps: [], forEach: { stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'E' } })).toBe(true);
	});
});
