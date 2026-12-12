import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/svelte';
import { workflowRunsRegistry } from '$lib/api/workflowRuns';
import WorkflowRunView from './WorkflowRunView.svelte';

// The run page for child runs (IMM-3181): the breadcrumb up to the top run and a for-each step's items list.
vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = await importOriginal<typeof import('$lib/api/workflowRuns')>();
	return { ...actual, workflowRunsRegistry: vi.fn() };
});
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

const get = vi.fn();
beforeEach(() => {
	vi.mocked(workflowRunsRegistry).mockReturnValue({ get } as never);
});
const base = { status: 'finished', started_by: 'u', created_at: '2026-12-09T10:00:00Z', inputs: {}, error: '', snapshot: { name: 'x', description: '', workflow_id: 'w', inputs: [], steps: [], links: [] }, steps: [], children: [] };
const href = (id: string) => `/p?tab=workflows&run=${id}`;
const show = (runID: string) => render(WorkflowRunView, { props: { projectID: 'p1', runID, back: '/p?tab=workflows', runHref: href, pollMs: 100000 } });

describe('the run page of a child run (IMM-3181)', () => {
	it('shows a breadcrumb from the runs list through every ancestor to this run', async () => {
		const runs: Record<string, unknown> = {
			top: { ...base, id: 'top', workflow_name: 'Deliver' },
			mid: { ...base, id: 'mid', workflow_name: 'Split', parent_run_id: 'top', root_run_id: 'top' },
			leaf: { ...base, id: 'leaf', workflow_name: 'Issue flow', parent_run_id: 'mid', root_run_id: 'top' }
		};
		get.mockImplementation(async (id: string) => runs[id]);
		show('leaf');
		const nav = await screen.findByRole('navigation', { name: 'Run ancestry' });
		await within(nav).findByText('Deliver');
		const links = within(nav).getAllByRole('link');
		expect(links.map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
			['Runs', '/p?tab=workflows'],
			['Deliver', '/p?tab=workflows&run=top'],
			['Split', '/p?tab=workflows&run=mid']
		]);
		expect(within(nav).getByText('Issue flow').getAttribute('aria-current')).toBe('page');
	});

	it('shows no breadcrumb on a top run', async () => {
		get.mockResolvedValue({ ...base, id: 'top', workflow_name: 'Deliver' });
		show('top');
		await screen.findByRole('heading', { name: 'Deliver' });
		expect(screen.queryByRole('navigation', { name: 'Run ancestry' })).toBeNull();
	});

	it('expands a for-each step into its items with status and a link to each item run', async () => {
		const output = { answer: 'Any', output: { count: 3, finished: 1, failed: 1, skipped: 1, items: [{ index: 0, run_id: 'c1', status: 'finished' }, { index: 1, run_id: 'c2', status: 'failed' }, { index: 2, status: 'skipped' }] } };
		get.mockResolvedValue({
			...base,
			id: 'top',
			workflow_name: 'Deliver',
			snapshot: { ...base.snapshot, steps: [{ id: 'each', name: 'Burn down', kind: 'for_each', answers: [], position: 0 }] },
			steps: [{ id: 'e1', seq: 0, step_id: 'each', step_name: 'Burn down', step_kind: 'for_each', status: 'finished', answer: 'Any', error: '', output }],
			children: [
				{ id: 'c1', parent_step_execution_id: 'e1', item_index: 0, status: 'finished', workflow_name: 'Issue flow', error: '', depth: 1 },
				{ id: 'c2', parent_step_execution_id: 'e1', item_index: 1, status: 'failed', workflow_name: 'Issue flow', error: '', depth: 1 }
			]
		});
		show('top');
		const items = await screen.findByTestId('item-runs');
		expect(items.querySelector('summary')?.textContent).toContain('1 of 3 done, 1 failed, 1 skipped');
		const rows = within(items).getAllByRole('listitem');
		expect(rows.map((r) => r.textContent?.replace(/\s+/g, ' ').trim())).toEqual(['Item 1: finished Open run of item 1', 'Item 2: failed Open run of item 2', 'Item 3: skipped']);
		expect(within(rows[1]).getByRole('link').getAttribute('href')).toBe('/p?tab=workflows&run=c2');
	});
});

describe('the run page’s permission mode chip (IMM-3236)', () => {
	it('names a run in Auto', async () => {
		get.mockResolvedValue({ ...base, id: 'top', workflow_name: 'Deliver', permission_mode: 'auto' });
		show('top');
		expect((await screen.findByTestId('run-mode-chip')).textContent).toBe('Permission mode: Auto');
	});

	it('names a run in Auto-accept edits', async () => {
		get.mockResolvedValue({ ...base, id: 'top', workflow_name: 'Deliver', permission_mode: 'accept_edits' });
		show('top');
		expect((await screen.findByTestId('run-mode-chip')).textContent).toBe('Permission mode: Auto-accept edits');
	});

	it('shows nothing for Ask or an inherited mode (null)', async () => {
		for (const permission_mode of ['ask', null]) {
			get.mockResolvedValue({ ...base, id: 'top', workflow_name: 'Deliver', permission_mode });
			show('top');
			await screen.findByRole('heading', { name: 'Deliver' });
			expect(screen.queryByTestId('run-mode-chip')).toBeNull();
			cleanup();
		}
	});
});

describe('the run page’s graph (IMM-3248)', () => {
	it('draws the snapshot on the editor graph, and lists the steps when it can’t be drawn', async () => {
		const step = (id: string, name: string, position: number) => ({ id, name, position, prompt: '', answers: [] });
		get.mockResolvedValue({ ...base, id: 'top', workflow_name: 'Deliver', snapshot: { ...base.snapshot, steps: [step('a', 'Code', 0)] }, steps: [{ id: 'e1', seq: 0, step_id: 'a', step_name: 'Code', status: 'finished', answer: 'Any', error: '' }] });
		show('top');
		expect(await screen.findByTestId('run-graph')).toBeTruthy();
		cleanup();
		get.mockResolvedValue({ ...base, id: 'top', workflow_name: 'Deliver', snapshot: { ...base.snapshot, steps: [step('a', 'Code', 0), step('a', 'Again', 1)] }, steps: [] });
		show('top');
		expect((await screen.findByTestId('run-steps-fallback')).textContent).toContain('Code');
		expect(screen.queryByTestId('run-graph')).toBeNull();
	});
});
