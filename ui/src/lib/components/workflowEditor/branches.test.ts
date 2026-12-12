import { describe, expect, it } from 'vitest';
import type { WorkflowRunStep } from '$lib/api/workflowRuns';
import { assignLanes, branches, routeKey, takenRoute, takenRoutes, thenKind, type Branch } from './branches';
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
			['review:o-stop', 'end', 'Stop', null, null, 1, 1]
		]);
	});

	it('gives connectors whose spans touch their own lanes, shortest nearest the cards, per side', () => {
		const lanes = Object.fromEntries(branches(flow()).map((b) => [b.key, b.lane]));
		// Approve (rows 1 to 3) is shorter than Plan's own (0 to 3), so it takes the inner lane.
		expect(lanes).toEqual({ 'plan:any': 1, 'review:o-ok': 0, 'review:o-again': 0, 'review:o-stop': 0 });
		const span = (key: string, from: number, to: number): Branch => ({ key, stepId: key, outcomeId: null, label: '', kind: 'forward', target: 'x', targetRow: 'x', scope: null, from, to, side: 'right', lane: 0 });
		// Spans that do not touch share a lane; touching rows at the ends count as touching.
		expect(assignLanes([span('a', 0, 1), span('b', 2, 3), span('c', 1, 2)]).map((b) => b.lane)).toEqual([0, 0, 1]);
	});

	it('labels a step’s own route Any beside named outcomes, and draws nothing for a parallel group or a Repeat', () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('a', [out('o1', 'Yes')], 'end')] },
				{ id: 'row-2', steps: [node('b', [out('o2', 'Go', 'end')]), node('c')], mode: 'parallel' },
				{ id: 'row-3', steps: [node('d', [out('o3', 'Done', 'end')])], repeat: { untilOutcomeId: 'o3' } }
			]
		};
		expect(branches(f).map((b) => [b.key, b.label])).toEqual([['a:any', 'Any']]);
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
