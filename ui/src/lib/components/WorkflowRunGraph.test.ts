import { afterAll, afterEach, beforeAll, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import WorkflowRunGraph from './WorkflowRunGraph.svelte';

// The run's graph (IMM-3174) under happy-dom: Svelte Flow measures nodes through a ResizeObserver and element sizes,
// which happy-dom lacks, so the same narrow stub the canvas test uses measures everything at a fixed size.
class MeasuringResizeObserver {
	constructor(private cb: ResizeObserverCallback) {}
	observe(el: Element) {
		this.cb([{ target: el } as ResizeObserverEntry], this as unknown as ResizeObserver);
	}
	unobserve() {}
	disconnect() {}
}
beforeAll(() => {
	vi.stubGlobal('ResizeObserver', MeasuringResizeObserver);
	Object.defineProperty(HTMLElement.prototype, 'offsetWidth', { configurable: true, get: () => 100 });
	Object.defineProperty(HTMLElement.prototype, 'offsetHeight', { configurable: true, get: () => 100 });
});
afterAll(() => vi.unstubAllGlobals());
afterEach(cleanup);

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
const show = (status: string, steps: unknown[]) => render(WorkflowRunGraph, { props: { run: { status, snapshot, steps } as any } });
const card = (id: string) => document.querySelector(`[data-card="${id}"]`) as HTMLElement;

describe('WorkflowRunGraph', () => {
	it('draws the snapshot steps read-only, with no editing controls', async () => {
		show('pending', []);
		expect(await screen.findByText('Code')).toBeTruthy();
		expect(screen.getByText('Review')).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Delete|Add an answer|Edit prompt/ })).toBeNull();
		expect(screen.queryByRole('textbox')).toBeNull();
		expect(card('a').dataset.runState).toBe('pending');
	});

	it('shows a finished step with its answer, a running one marked, an unreached one skipped, and a count', async () => {
		show('finished', [ex('a', 'finished', { answer: 'ok', answer_id: 'ok', session_id: 'sess-1' }), ex('b', 'finished', { answer: 'Any' }), ex('a', 'finished', { answer: 'ok', answer_id: 'ok' })]);
		await screen.findByText('Code');
		expect(card('a').dataset.runState).toBe('finished');
		expect(card('a').textContent).toContain('Answer: ok');
		expect(card('a').textContent).toContain('×2');
		expect(card('c').dataset.runState).toBe('skipped');
		expect(card('c').textContent).toContain('Not reached');
	});

	it('links a step to its session and shows a failed step with its reason', async () => {
		show('failed', [ex('a', 'failed', { error: 'harness died', session_id: 'sess-9' })]);
		await screen.findByText('Code');
		expect(card('a').dataset.runState).toBe('failed');
		expect(card('a').textContent).toContain('harness died');
		const link = card('a').querySelector('a.session') as HTMLAnchorElement;
		expect(link.getAttribute('href')).toContain('sess-9');
	});

	it('marks the running step', async () => {
		show('running', [ex('a', 'running')]);
		await screen.findByText('Code');
		expect(card('a').dataset.runState).toBe('running');
		expect(card('a').classList.contains('run-live')).toBe(true);
		expect(card('b').dataset.runState).toBe('pending');
	});

	it('marks an output that ends the run, and lights it when the run ended through it', async () => {
		const snap = { ...snapshot, links: [{ from_step_id: 'a', answer_id: 'ok' }] };
		render(WorkflowRunGraph, { props: { run: { status: 'finished', snapshot: snap, steps: [ex('a', 'finished', { answer: 'ok', answer_id: 'ok' })] } as any } });
		await screen.findByText('Code');
		const marks = card('a').querySelectorAll('.end-mark');
		expect(marks.length).toBeGreaterThan(0);
		expect(card('a').querySelectorAll('.end-mark.lit').length).toBe(1);
		expect(card('b').querySelectorAll('.end-mark.lit').length).toBe(0);
	});
});

describe('WorkflowRunGraph with parallel branches and the new kinds (IMM-3169)', () => {
	const snap = {
		...snapshot,
		steps: [
			{ id: 'p', name: 'Plan', kind: 'prompt', prompt: 'plan', answers: [] },
			{ id: 'x', name: 'Build', kind: 'prompt', prompt: 'build', answers: [] },
			{ id: 'y', name: 'Fan out', kind: 'for_each', call_workflow_name: 'Leaf flow', list_path: 'steps.plan.output', concurrency: 2, answers: [] },
			{ id: 'j', name: 'Wait', kind: 'join', answers: [] },
			{ id: 's', name: 'Call', kind: 'sub_workflow', call_workflow_name: 'Other', answers: [] }
		],
		links: [
			{ from_step_id: 'p', to_step_id: 'x' },
			{ from_step_id: 'p', to_step_id: 'y' },
			{ from_step_id: 'x', to_step_id: 'j' },
			{ from_step_id: 'y', to_step_id: 'j' },
			{ from_step_id: 'j', to_step_id: 's' }
		]
	};
	const showSplit = (status: string, steps: unknown[]) => render(WorkflowRunGraph, { props: { run: { status, snapshot: snap, steps } as any } });

	it('says how many steps run at once, and names them', async () => {
		showSplit('running', [ex('p', 'finished'), ex('x', 'running'), ex('y', 'running')]);
		await screen.findByText('Plan');
		expect(screen.getByTestId('run-parallel').textContent).toBe('2 steps running in parallel: Build, Fan out.');
		expect(card('x').dataset.runState).toBe('running');
		expect(card('y').dataset.runState).toBe('running');
	});

	it('does not claim parallelism for a single running step', async () => {
		showSplit('running', [ex('p', 'finished'), ex('x', 'running')]);
		await screen.findByText('Plan');
		expect(screen.queryByTestId('run-parallel')).toBeNull();
	});

	it('shows the branch of a step, and a card per kind, with the called workflow on a call step', async () => {
		showSplit('running', [ex('p', 'finished'), ex('x', 'running')]);
		await screen.findByText('Plan');
		expect(card('x').querySelector('[data-branch]')?.textContent).toBe('Branch 1 of 2');
		expect(card('y').querySelector('[data-branch]')?.textContent).toBe('Branch 2 of 2');
		expect(card('p').querySelector('[data-branch]')).toBeNull();
		expect(card('j').dataset.kind).toBe('join');
		expect(card('y').dataset.kind).toBe('for_each');
		expect(card('s').dataset.kind).toBe('sub_workflow');
		expect(card('j').querySelectorAll('[data-node="out"]').length).toBe(1);
	});

	describe('child runs and branches (IMM-3181)', () => {
		const snap2 = {
			name: 'Deliver',
			description: '',
			workflow_id: 'w',
			inputs: [],
			steps: [
				{ id: 'sub', name: 'Plan', kind: 'sub_workflow', position: 0, prompt: '', profile: '', skill: '', answers: [], call_workflow_name: 'Planner' },
				{ id: 'each', name: 'Burn down', kind: 'for_each', position: 1, prompt: '', profile: '', skill: '', answers: [], call_workflow_name: 'Issue flow' },
				{ id: 'x', name: 'X', kind: 'prompt', position: 2, prompt: '', profile: '', skill: '', answers: [] },
				{ id: 'y', name: 'Y', kind: 'prompt', position: 3, prompt: '', profile: '', skill: '', answers: [] },
				{ id: 'j', name: 'Join', kind: 'join', position: 4, prompt: '', profile: '', skill: '', answers: [] }
			],
			links: [
				{ from_step_id: 'sub', to_step_id: 'each' },
				{ from_step_id: 'each', to_step_id: 'x' },
				{ from_step_id: 'each', to_step_id: 'y' },
				{ from_step_id: 'x', to_step_id: 'j' },
				{ from_step_id: 'y', to_step_id: 'j' }
			]
		};
		const kid = (id: string, exec: string, status: string, item_index = 0) => ({ id, parent_step_execution_id: exec, item_index, status, workflow_name: 'Issue flow', error: '', depth: 1 });
		const showRun = (status: string, steps: unknown[], children: unknown[]) => render(WorkflowRunGraph, { props: { run: { status, snapshot: snap2, steps, children } as any, runHref: (id: string) => `/runs/${id}` } });

		it('links a sub-workflow node to its child run and shows its status', async () => {
			showRun('running', [ex('sub', 'running', { id: 'e-sub', step_kind: 'sub_workflow' })], [kid('c1', 'e-sub', 'running')]);
			await screen.findByText('Plan');
			expect(card('sub').querySelector('[data-testid="child-run"]')?.textContent).toContain('Issue flow: running');
			expect((card('sub').querySelector('a.session') as HTMLAnchorElement).getAttribute('href')).toBe('/runs/c1');
		});

		it('shows a for-each node\'s progress', async () => {
			showRun('running', [ex('each', 'running', { id: 'e-each', step_kind: 'for_each' })], [kid('c1', 'e-each', 'finished', 0), kid('c2', 'e-each', 'failed', 1), kid('c3', 'e-each', 'running', 2)]);
			await screen.findByText('Burn down');
			expect(card('each').querySelector('[data-testid="item-progress"]')?.textContent).toBe('1 of 3 so far done, 1 failed, 0 skipped, 1 running');
		});

		it('highlights every running branch and shows what the join waits for', async () => {
			showRun('running', [ex('x', 'running', { branch: '1.0' }), ex('y', 'running', { branch: '1.1' })], []);
			await screen.findByText('X');
			expect(card('x').classList.contains('run-live')).toBe(true);
			expect(card('y').classList.contains('run-live')).toBe(true);
			expect(card('x').querySelector('[data-branch]')?.textContent).toBe('Branch 1 of split 2');
			expect(screen.getByTestId('run-parallel').textContent).toContain('2 steps running in parallel');
			expect(card('j').querySelector('[data-testid="join-waiting"]')?.textContent).toBe('Waiting for 2 of 2 branches.');
		});
	});
});
