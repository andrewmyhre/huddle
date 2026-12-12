import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import FlowGraph, { type GraphRun } from './FlowGraph.svelte';
import { runGraph } from './runGraph';
import { rowKey, searchFlow, stepKey } from './search';
import type { Flow } from './flow';

/** IMM-3256: the graph's search marks: matches, the current one (scrolled into view), and dimmed cards. */
const node = (id: string, title: string) => ({ id, title, prompt: '', outcomes: [] });
const flow: Flow = {
	rows: [
		{ id: 'row-1', steps: [node('a', 'Plan')] },
		{ id: 'row-2', steps: [node('b', 'Build'), node('c', 'Check')], mode: 'parallel' },
		{ id: 'row-3', steps: [node('d', 'Plan again')] }
	]
};
const props = { onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() };
const cell = (id: string) => document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!;

describe('graph search marks (IMM-3256)', () => {
	let scrolled: Element[];
	beforeEach(() => {
		scrolled = [];
		Element.prototype.scrollIntoView = vi.fn(function (this: Element) {
			scrolled.push(this);
		});
	});
	afterEach(cleanup);

	it('marks nothing without a search', () => {
		render(FlowGraph, { flow, ...props });
		expect(document.querySelectorAll('[data-search]')).toHaveLength(0);
	});

	it('rings the current match, marks the others, dims every other card, and scrolls the current one into view', async () => {
		const hits = searchFlow(flow, 'plan');
		expect(hits).toEqual([stepKey('a'), stepKey('d')]);
		const view = render(FlowGraph, { flow, ...props, search: { hits: new Set(hits), current: hits[0] } });
		expect(cell('a').dataset.search).toBe('current');
		expect(cell('d').dataset.search).toBe('match');
		expect(cell('b').dataset.search).toBe('dim');
		expect(cell('c').dataset.search).toBe('dim');
		// Dimmed, not hidden.
		expect(screen.getAllByTestId('step-card')).toHaveLength(4);
		await waitFor(() => expect(scrolled).toEqual([cell('a')]));

		// The next match: the ring moves and that one scrolls into view.
		await view.rerender({ flow, ...props, search: { hits: new Set(hits), current: hits[1] } });
		expect(cell('a').dataset.search).toBe('match');
		expect(cell('d').dataset.search).toBe('current');
		await waitFor(() => expect(scrolled.at(-1)).toBe(cell('d')));
	});

	it('marks a matched group’s label, and dims no label', async () => {
		const hits = searchFlow(flow, 'parallel');
		render(FlowGraph, { flow, ...props, search: { hits: new Set(hits), current: rowKey('row-2') } });
		const label = screen.getByRole('group', { name: 'How this group runs' });
		expect(label.dataset.search).toBe('current');
		expect(cell('b').dataset.search).toBe('dim');
		await waitFor(() => expect(scrolled).toEqual([label]));
	});

	it('dims every card when nothing matches', () => {
		render(FlowGraph, { flow, ...props, search: { hits: new Set<string>(), current: null } });
		expect(['a', 'b', 'c', 'd'].map((id) => cell(id).dataset.search)).toEqual(['dim', 'dim', 'dim', 'dim']);
		expect(scrolled).toEqual([]);
	});

	it('in run mode marks the graph as a run, so a dimmed card keeps its run tone and badge', () => {
		const snapshot = { steps: ['a', 'b', 'c', 'd'].map((id, i) => ({ id, name: id, position: i, kind: 'prompt' })), links: [] } as unknown as WorkflowRunDetail['snapshot'];
		const steps = [{ id: 'x-1', seq: 0, step_id: 'a', step_name: 'a', step_kind: 'prompt', status: 'finished', answer: '', error: '', branch: '', created_at: '' }] as WorkflowRunStep[];
		const graph = runGraph(flow, (id) => id, { status: 'running', snapshot, steps, children: [] } as unknown as WorkflowRunDetail);
		const run: GraphRun = { graph, now: 0, menu: createRawSnippet(() => ({ render: () => '<p>menu</p>' })) };
		const hits = searchFlow(flow, 'build');
		render(FlowGraph, { flow, readonly: true, run, ...props, search: { hits: new Set(hits), current: hits[0] } });
		expect(document.querySelector('.graph')?.hasAttribute('data-run-shown')).toBe(true);
		expect(cell('a').dataset.search).toBe('dim');
		expect(cell('b').dataset.search).toBe('current');
		// The run state and badge are still drawn on a dimmed card.
		expect(cell('a').querySelector<HTMLElement>('[data-testid="step-card"]')?.dataset.runState).toBe('finished');
		expect(cell('a').querySelector('[data-testid="run-badge"]')).not.toBeNull();
	});
});
