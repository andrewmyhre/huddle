import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import WorkflowRunGraph from './WorkflowRunGraph.svelte';

// The run's graph on the new editor's FlowGraph (IMM-3248). Behaviours ported from the xyflow graph's tests (IMM-3174).
const goto = vi.fn();
vi.mock('$app/navigation', () => ({ goto: (...a: unknown[]) => goto(...a) }));
afterEach(() => {
	cleanup();
	goto.mockReset();
});

const snapshot = {
	name: 'Flow',
	description: '',
	workflow_id: 'w',
	inputs: [],
	steps: [
		{ id: 'a', name: 'Code', position: 0, prompt: 'write it', profile: '', skill: '', answers: [{ id: 'ok', label: 'ok', condition: '' }] },
		{ id: 'b', name: 'Review', position: 1, prompt: '', profile: '', skill: '', answers: [] },
		{ id: 'c', name: 'Ship', position: 2, prompt: '', profile: '', skill: '', answers: [] }
	],
	links: [
		{ from_step_id: 'a', answer_id: 'ok', to_step_id: 'b' },
		{ from_step_id: 'b', to_step_id: 'c' }
	]
};
const ex = (step_id: string, status: string, over: Record<string, unknown> = {}) => ({ id: step_id + status, step_id, step_name: step_id, status, answer: '', error: '', seq: 0, ...over });
const show = (status: string, steps: unknown[], snap: unknown = snapshot, extra: Record<string, unknown> = {}) => render(WorkflowRunGraph, { props: { run: { id: 'top', status, snapshot: snap, steps, ...extra } as any } });
const card = (id: string) => document.querySelector(`[data-step-id="${id}"] [data-testid="step-card"]`) as HTMLElement;

describe('WorkflowRunGraph', () => {
	it('draws the snapshot steps on the editor graph, read-only, with no editing controls', async () => {
		show('pending', []);
		expect(await screen.findByText('Code')).toBeTruthy();
		expect(screen.getByText('Review')).toBeTruthy();
		expect(screen.getByTestId('run-graph')).toBeTruthy();
		expect(screen.queryByTestId('run-steps-fallback')).toBeNull();
		expect(screen.queryByRole('button', { name: /Delete|Add a step|Edit prompt/ })).toBeNull();
		expect(card('a').dataset.runState).toBe('pending');
	});

	it('shows a finished step, an unreached one skipped, and a count of its rounds', async () => {
		show('finished', [ex('a', 'finished', { answer: 'ok', answer_id: 'ok', seq: 0 }), ex('b', 'finished', { answer: 'Any', seq: 1 }), ex('a', 'finished', { id: 'a2', answer: 'ok', answer_id: 'ok', seq: 2 })]);
		expect(card('a').dataset.runState).toBe('finished');
		expect(within(card('a')).getByTestId('run-rounds').textContent).toBe('×2');
		expect(card('c').dataset.runState).toBe('skipped');
	});

	it('shows a failed step, and links its hover menu to the session', async () => {
		show('failed', [ex('a', 'failed', { error: 'harness died', session_id: 'sess-9' })]);
		expect(card('a').dataset.runState).toBe('failed');
		await fireEvent.pointerEnter(card('a'));
		await fireEvent.focusIn(card('a'));
		const menu = await screen.findByTestId('run-step-menu');
		expect(menu.textContent).toContain('harness died');
		await fireEvent.click(within(menu).getByRole('button', { name: /agent stream/i }));
		expect(goto).toHaveBeenCalledWith(expect.stringContaining('sess-9'));
	});

	it('marks the running step, and the others pending', () => {
		show('running', [ex('a', 'running')]);
		expect(card('a').dataset.runState).toBe('running');
		expect(card('b').dataset.runState).toBe('pending');
	});

	it('marks the route a run took out of a step', async () => {
		show('finished', [ex('a', 'finished', { answer: 'ok', answer_id: 'ok' })], { ...snapshot, links: [{ from_step_id: 'a', answer_id: 'ok' }] });
		await screen.findByText('Code');
		expect(screen.getAllByTestId('flow-end').length).toBeGreaterThan(0);
		expect(document.querySelectorAll('[data-testid="output-node"]').length).toBeGreaterThan(0);
	});
});

describe('WorkflowRunGraph with parallel branches (IMM-3169)', () => {
	const snap = {
		...snapshot,
		steps: [
			{ id: 'p', name: 'Plan', kind: 'prompt', prompt: 'plan', answers: [] },
			{ id: 'x', name: 'Build', kind: 'prompt', prompt: 'build', answers: [] },
			{ id: 'y', name: 'Test', kind: 'prompt', prompt: 'test', answers: [] },
			{ id: 'j', name: 'Wait', kind: 'join', answers: [] }
		],
		links: [
			{ from_step_id: 'p', to_step_id: 'x' },
			{ from_step_id: 'p', to_step_id: 'y' },
			{ from_step_id: 'x', to_step_id: 'j' },
			{ from_step_id: 'y', to_step_id: 'j' }
		]
	};

	it('says how many steps run at once, and names them', async () => {
		show('running', [ex('p', 'finished'), ex('x', 'running'), ex('y', 'running')], snap);
		expect(screen.getByTestId('run-parallel').textContent).toBe('2 steps running in parallel: Build, Test.');
	});

	it('does not claim parallelism for a single running step', () => {
		show('running', [ex('p', 'finished'), ex('x', 'running')], snap);
		expect(screen.queryByTestId('run-parallel')).toBeNull();
	});
});

describe('WorkflowRunGraph for-each items and child runs (IMM-3181, IMM-3229)', () => {
	const plan = { id: 'plan', name: 'Plan', position: 0, prompt: 'plan', answers: [], output_fields: [{ name: 'items', label: 'Items', type: 'text_list' }] };
	const snap = {
		name: 'Deliver',
		description: '',
		workflow_id: 'w',
		inputs: [],
		steps: [plan, { id: 'each', name: 'Burn down', kind: 'for_each', position: 1, prompt: '', answers: [], list_path: 'steps.plan.output.items', call_workflow_id: '00000000-0000-4000-8000-00000000bbbb', call_workflow_name: 'Issue flow' }],
		links: [{ from_step_id: 'plan', to_step_id: 'each' }]
	};
	const kid = (id: string, exec: string, status: string, item_index = 0) => ({ id, parent_step_execution_id: exec, item_index, status, workflow_name: 'Issue flow', error: '', depth: 1 });
	const output = { answer: 'Any', output: { count: 3, finished: 1, failed: 1, skipped: 1, items: [{ index: 0, run_id: 'c1', status: 'finished' }, { index: 1, run_id: 'c2', status: 'failed' }, { index: 2, status: 'skipped' }] } };

	it('shows a for-each with its progress and a strip of items', async () => {
		render(WorkflowRunGraph, {
			props: {
				run: { id: 'top', status: 'finished', snapshot: snap, steps: [ex('plan', 'finished'), ex('each', 'finished', { id: 'e1', step_kind: 'for_each', output })], children: [kid('c1', 'e1', 'finished', 0), kid('c2', 'e1', 'failed', 1)] } as any,
				runHref: (id: string) => `/runs/${id}`
			}
		});
		expect((await screen.findByTestId('frame-run')).textContent).toContain('1 of 3 items done');
		expect(screen.getByTestId('frame-run').textContent).toContain('1 failed');
	});

	it('links the item that needs an answer to its child run', async () => {
		render(WorkflowRunGraph, {
			props: {
				run: { id: 'top', status: 'waiting', snapshot: snap, steps: [ex('each', 'running', { id: 'e1', step_kind: 'for_each' })], children: [kid('c1', 'e1', 'waiting', 0)] } as any,
				runHref: (id: string) => `/runs/${id}`
			}
		});
		const link = await screen.findByTestId('frame-run-waiting');
		expect(link.getAttribute('href')).toBe('/runs/c1');
	});

	it('reads the selected item’s child run and polls it while live', async () => {
		const bodySnap = { ...snap, steps: [plan, { id: 'each', name: 'Burn down', kind: 'for_each', position: 1, prompt: '', answers: [], call_workflow_id: null, list_path: 'steps.plan.output.items', body: { steps: [{ id: 'in', name: 'Inner', kind: 'prompt', position: 2, prompt: 'go', answers: [] }], links: [] } }] };
		const childSnap = { name: 'Body', description: '', workflow_id: 'w2', inputs: [], steps: [{ id: 'in', name: 'Inner', kind: 'prompt', position: 0, prompt: 'go', answers: [] }], links: [] };
		const read = vi.fn(async (id: string) => ({ id, status: 'running', snapshot: childSnap, steps: [ex('in', 'running')], children: [] }) as any);
		render(WorkflowRunGraph, {
			props: {
				run: { id: 'top', status: 'running', snapshot: bodySnap, steps: [ex('each', 'running', { id: 'e1', step_kind: 'for_each' })], children: [kid('c1', 'e1', 'running', 0)] } as any,
				read
			}
		});
		await waitFor(() => expect(read).toHaveBeenCalledWith('c1'));
		await waitFor(() => expect(card('in').dataset.runState).toBe('running'));
	});
});

describe('WorkflowRunGraph fallback list (IMM-3248)', () => {
	// A for-each whose body holds an unbalanced flow is one the editor can't represent: the list stands in.
	const bad = {
		...snapshot,
		steps: [
			{ id: 'a', name: 'Code', position: 0, prompt: '', answers: [] },
			{ id: 'a', name: 'Dup', position: 1, prompt: '', answers: [] }
		],
		links: []
	};

	it('lists the steps in order with their states and session links, and says why', () => {
		show('failed', [ex('a', 'failed', { session_id: 'sess-1' })], bad);
		expect(screen.queryByTestId('run-graph')).toBeNull();
		const list = screen.getByTestId('run-steps-fallback');
		expect(list.textContent).toContain("The run's snapshot can't be shown");
		const items = within(list).getAllByRole('listitem');
		expect(items.map((i) => i.querySelector('strong')?.textContent)).toEqual(['Code', 'Dup']);
		expect(items[0].textContent).toContain('Failed');
		expect(within(items[0]).getByRole('link').getAttribute('href')).toContain('sess-1');
	});

	it('is never blank for a snapshot with no steps', () => {
		show('finished', [], { ...snapshot, steps: [], links: [] });
		expect(screen.getByTestId('run-steps-fallback').textContent).toContain('no steps');
	});
});
