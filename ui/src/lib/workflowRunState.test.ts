import { describe, expect, it } from 'vitest';
import { deriveRunGraph } from './workflowRunState';

const A = 'step-a';
const B = 'step-b';
const C = 'step-c';
const ok = 'ans-ok';
const bad = 'ans-bad';
const snapshot = {
	steps: [
		{ id: A, name: 'Code', answers: [{ id: ok, label: 'ok', condition: '' }, { id: bad, label: 'bad', condition: '' }] },
		{ id: B, name: 'Review', answers: [] },
		{ id: C, name: 'Fix', answers: [] }
	],
	links: [
		{ from_step_id: A, answer_id: ok, to_step_id: B },
		{ from_step_id: A, answer_id: bad, to_step_id: C },
		{ from_step_id: C, to_step_id: A }
	]
};
const ex = (step_id: string, status: string, over: Record<string, unknown> = {}) => ({ id: `${step_id}-${Math.random()}`, step_id, step_name: step_id, status, answer: '', error: '', seq: 0, ...over });
const run = (status: string, steps: unknown[]) => ({ status, snapshot, steps }) as any;

describe('deriveRunGraph', () => {
	it('shows a run that has not started as pending, with nothing dimmed', () => {
		const g = deriveRunGraph(run('pending', []));
		expect(Object.values(g.steps).map((s) => s.state)).toEqual(['pending', 'pending', 'pending']);
		expect(g.links).toEqual(['open', 'open', 'open']);
		expect(g.start).toBe('open');
	});

	it('marks the running step, keeps later ones pending and does not dim open links', () => {
		const g = deriveRunGraph(run('running', [ex(A, 'running', { session_id: 's-1' })]));
		expect(g.steps[A]).toMatchObject({ state: 'running', count: 1, sessionID: 's-1' });
		expect(g.steps[B].state).toBe('pending');
		expect(g.start).toBe('taken');
		expect(g.links).toEqual(['open', 'open', 'open']);
	});

	it('follows the chosen answer: taken link highlighted, the other dimmed, the unreached step skipped once ended', () => {
		const g = deriveRunGraph(run('finished', [ex(A, 'finished', { answer: 'ok', answer_id: ok }), ex(B, 'finished', { answer: 'Any' })]));
		expect(g.steps[A]).toMatchObject({ state: 'finished', answer: 'ok', chosen: [ok] });
		expect(g.steps[B]).toMatchObject({ state: 'finished', chosen: ['any'] });
		expect(g.steps[C].state).toBe('skipped');
		expect(g.links).toEqual(['taken', 'dim', 'dim']);
	});

	it('dims the answer not chosen while the run is live, but not links of steps that have not answered', () => {
		const g = deriveRunGraph(run('running', [ex(A, 'finished', { answer: 'bad', answer_id: bad }), ex(C, 'running')]));
		expect(g.links).toEqual(['dim', 'taken', 'open']);
	});

	it('counts a step that ran more than once and takes the state of its latest run', () => {
		const g = deriveRunGraph(
			run('running', [ex(A, 'finished', { answer_id: bad }), ex(C, 'finished'), ex(A, 'running', { session_id: 's-2' })])
		);
		expect(g.steps[A]).toMatchObject({ state: 'running', count: 2, sessionID: 's-2' });
		expect(g.links[2]).toBe('taken');
	});

	it('falls back to the Any link when the chosen answer has none', () => {
		const g = deriveRunGraph(run('running', [ex(C, 'finished'), ex(A, 'running')]));
		expect(g.links[2]).toBe('taken');
	});

	it('shows a failed step with its reason, and what never ran as skipped', () => {
		const g = deriveRunGraph(run('failed', [ex(A, 'failed', { error: 'the harness died' })]));
		expect(g.steps[A]).toMatchObject({ state: 'failed', error: 'the harness died', chosen: [] });
		expect(g.steps[B].state).toBe('skipped');
		expect(g.links).toEqual(['dim', 'dim', 'dim']);
	});

	it('shows a cancelled run: the stopped step cancelled, the rest not reached', () => {
		const g = deriveRunGraph(run('cancelled', [ex(A, 'cancelled')]));
		expect(g.steps[A].state).toBe('cancelled');
		expect(g.steps[C].state).toBe('skipped');
	});

	it('tolerates a null snapshot list and null executions', () => {
		const g = deriveRunGraph({ status: 'pending', snapshot: { steps: null, links: null }, steps: null } as any);
		expect(g.steps).toEqual({});
		expect(g.links).toEqual([]);
	});

	it('does not dim the link a finished step is about to follow while the run is live', () => {
		const g = deriveRunGraph(run('running', [ex(A, 'finished', { answer: 'ok', answer_id: ok })]));
		expect(g.links).toEqual(['open', 'dim', 'open']);
	});

	it('shows a pending or running step of an ended run as cancelled', () => {
		const g = deriveRunGraph(run('cancelled', [ex(A, 'running')]));
		expect(g.steps[A].state).toBe('cancelled');
	});

	it('bolds Any, not the answer, when the answer has no link and the run followed Any', () => {
		const snap = { steps: snapshot.steps, links: [{ from_step_id: A, to_step_id: C }] };
		const g = deriveRunGraph({ status: 'running', snapshot: snap, steps: [ex(A, 'finished', { answer: 'ok', answer_id: ok }), ex(C, 'running')] } as any);
		expect(g.steps[A].chosen).toEqual(['any']);
		expect(g.links[0]).toBe('taken');
	});

	it('records the output the run ended through', () => {
		const snap = { steps: snapshot.steps, links: [{ from_step_id: A, answer_id: ok }] };
		const g = deriveRunGraph({ status: 'finished', snapshot: snap, steps: [ex(A, 'finished', { answer: 'ok', answer_id: ok })] } as any);
		expect(g.endedThrough).toEqual([`${A}:${ok}`]);
	});
});
