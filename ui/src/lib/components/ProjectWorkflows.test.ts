import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectWorkflows from './ProjectWorkflows.svelte';
import { goto } from '$app/navigation';
import { ApiError } from '$lib/api';
import WorkflowRunView from './WorkflowRunView.svelte';
import { workflowRunsRegistry } from '$lib/api/workflowRuns';

// The project's Workflows tab (IMM-3036): the Run form, the runs list and the run view, over mocked registries.
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowRunsRegistry: vi.fn() };
});

const project = { id: 'p-1', organization_id: 'o-1', slug: 'research', organization_slug: 'acme' };
const wf = {
	id: 'w-1',
	name: 'Issue flow',
	inputs: [
		{ name: 'issue', label: 'Issue id', required: true, description: '' },
		{ name: 'note', label: 'Note', required: false, description: 'Anything extra' }
	]
};
const run = (over: Record<string, unknown> = {}) => ({
	id: 'r-1',
	workflow_name: 'Issue flow',
	status: 'finished',
	started_by: 'andrew',
	created_at: '2026-12-04T10:00:00Z',
	finished_at: '2026-12-04T10:05:00Z',
	error: '',
	inputs: { issue: 'IMM-1' },
	snapshot: { inputs: [{ name: 'issue', label: 'Issue id' }] },
	steps: [],
	...over
});
const runs = { workflows: vi.fn(), page: vi.fn(), start: vi.fn(), get: vi.fn(), cancel: vi.fn(), list: vi.fn(), answerGate: vi.fn() };

beforeEach(() => {
	vi.clearAllMocks();
	vi.useRealTimers();
	runs.workflows.mockResolvedValue([wf]);
	vi.mocked(workflowRunsRegistry).mockReturnValue(runs as never);
	runs.page.mockResolvedValue({ runs: [], nextBefore: undefined });
});
afterEach(() => {
	cleanup();
	vi.useRealTimers();
});

const show = (o: Record<string, unknown> = {}) => render(ProjectWorkflows, { props: { project, canRun: true, canRead: true, ...o } });

describe('Run a workflow', () => {
	it('opens a form with the declared inputs (required marked) and starts with the values', async () => {
		runs.start.mockResolvedValue(run({ id: 'r-9', status: 'pending' }));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: /^Run Issue flow/ }));
		const dialog = screen.getByRole('alertdialog');
		expect(within(dialog).getByText('(required)')).toBeTruthy();
		await fireEvent.input(within(dialog).getByLabelText(/Issue id/), { target: { value: 'IMM-7' } });
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', { issue: 'IMM-7' }));
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/projects/research?tab=workflows&run=r-9&org=acme'));
	});

	it('shows a 422 in the server’s words and stays open', async () => {
		runs.start.mockRejectedValue(new ApiError(422, 'POST x', { type: 'about:blank', detail: 'workflow cannot start', errors: [{ location: 'no_exit:s1', message: 'a loop with no way out' }] }));
		show();
		await fireEvent.click(await screen.findByRole('button', { name: /^Run Issue flow/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('a loop with no way out');
		expect(screen.getByRole('alertdialog')).toBeTruthy();
		expect(goto).not.toHaveBeenCalled();
	});

	it('shows no Run button to a reader without Workflows: Run', async () => {
		show({ canRun: false });
		await screen.findByRole('list', { name: 'Workflow runs' }).catch(() => {});
		expect(screen.queryByRole('button', { name: /^Run/ })).toBeNull();
		expect(screen.queryByText('Run a workflow')).toBeNull();
	});
});

describe('the runs list', () => {
	it('lists newest first, pages with the cursor and filters by status', async () => {
		runs.page
			.mockResolvedValueOnce({ runs: [run({ id: 'r-2', workflow_name: 'Newest' })], nextBefore: 'cur1' })
			.mockResolvedValueOnce({ runs: [run({ id: 'r-1', workflow_name: 'Older' })], nextBefore: undefined })
			.mockResolvedValue({ runs: [], nextBefore: undefined });
		show();
		const list = await screen.findByRole('list', { name: 'Workflow runs' });
		expect(within(list).getByRole('link', { name: /Newest/ }).getAttribute('href')).toBe('/projects/research?tab=workflows&run=r-2&org=acme');
		expect(list.textContent).toContain('Started by andrew');
		await fireEvent.click(screen.getByRole('button', { name: 'Older runs' }));
		await waitFor(() => expect(runs.page).toHaveBeenLastCalledWith({ before: 'cur1' }));
		await waitFor(() => expect(screen.getAllByRole('link').map((a) => a.textContent).join('|')).toMatch(/Newest.*Older/));
		expect(screen.queryByRole('button', { name: 'Older runs' })).toBeNull();
		await fireEvent.change(screen.getByLabelText('Status'), { target: { value: 'failed' } });
		await waitFor(() => expect(runs.page).toHaveBeenLastCalledWith({ status: 'failed' }));
		expect((await screen.findByText('No failed runs.')).textContent).toBeTruthy();
	});
});

describe('the run view', () => {
	const detail = (over: Record<string, unknown> = {}) =>
		run({
			status: 'running',
			finished_at: undefined,
			steps: [
				{ id: 'e1', seq: 0, step_id: 's1', step_name: 'Code', status: 'finished', answer: 'done', output: { branch: 'x' }, session_id: 'sess-1', error: '' },
				{ id: 'e2', seq: 1, step_id: 's2', step_name: 'Review', status: 'running', answer: 'Any', session_id: 'sess-2', error: '' }
			],
			...over
		});

	it('renders inputs, each step with its answer, output and session link', async () => {
		runs.get.mockResolvedValue(detail());
		show({ run: 'r-1' });
		expect(await screen.findByRole('heading', { name: 'Issue flow' })).toBeTruthy();
		expect(screen.getByText('IMM-1')).toBeTruthy();
		const steps = within(screen.getByRole('list', { name: 'Step executions' })).getAllByRole('listitem');
		expect(steps).toHaveLength(2);
		expect(steps[0].textContent).toContain('Answer: done');
		expect(within(steps[0]).getByText(/"branch": "x"/)).toBeTruthy();
		expect(within(steps[0]).getByRole('link', { name: /Open session/ }).getAttribute('href')).toBe('/?session=sess-1');
		expect(steps[1].textContent).toContain('Answer: Any');
		expect(within(steps[1]).queryByText('Output')).toBeNull();
	});

	it('shows the values of the outputs the workflow declared, and says when a step never ran', async () => {
		runs.get.mockResolvedValue(
			detail({
				status: 'finished',
				snapshot: {
					inputs: [],
					outputs: [
						{ name: 'pr_url', label: 'Pull request', from: 'steps.push.output.pr_url', type: 'text' },
						{ name: 'notes', label: 'Notes', from: 'steps.docs.output.notes', type: 'text' }
					]
				},
				output: { answer: 'Any', output: { pr_url: 'https://example.test/pr/1', notes: null } }
			})
		);
		show({ run: 'r-1' });
		const list = await screen.findByRole('list', { name: 'Step executions' }).then(() => screen.getByLabelText('Run outputs'));
		expect(within(list).getByText('Pull request')).toBeTruthy();
		expect(within(list).getByText('https://example.test/pr/1')).toBeTruthy();
		expect(within(list).getByText(/No value: its step did not run/)).toBeTruthy();
	});

	it('says so when the outputs were too large to store', async () => {
		runs.get.mockResolvedValue(
			detail({
				status: 'finished',
				snapshot: { inputs: [], outputs: [{ name: 'big', label: 'Big', from: 'steps.a.output.big', type: 'text' }] },
				output: { answer: 'Any', output: {}, truncated: true }
			})
		);
		show({ run: 'r-1' });
		expect((await screen.findByText(/too large to store/)).textContent).toContain('64 KiB');
		expect(screen.queryByLabelText('Run outputs')).toBeNull();
	});

	it('shows no Outputs section for a workflow that declares none', async () => {
		runs.get.mockResolvedValue(detail({ output: { answer: 'Any', output: { note: 'x' } } }));
		show({ run: 'r-1' });
		await screen.findByRole('list', { name: 'Step executions' });
		expect(screen.queryByLabelText('Run outputs')).toBeNull();
	});

	it('cancels after a confirm', async () => {
		runs.get.mockResolvedValue(detail());
		runs.cancel.mockResolvedValue(detail({ status: 'cancelled' }));
		show({ run: 'r-1' });
		await fireEvent.click(await screen.findByRole('button', { name: 'Cancel run' }));
		expect(runs.cancel).not.toHaveBeenCalled();
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Cancel run' }));
		await waitFor(() => expect(runs.cancel).toHaveBeenCalledWith('r-1'));
		await waitFor(() => expect(screen.queryByRole('button', { name: 'Cancel run' })).toBeNull());
		expect(screen.getByText('cancelled')).toBeTruthy();
	});

	it('offers no Cancel to a reader, nor on a final run', async () => {
		runs.get.mockResolvedValue(detail());
		show({ run: 'r-1', canRun: false });
		await screen.findByRole('heading', { name: 'Issue flow' });
		expect(screen.queryByRole('button', { name: 'Cancel run' })).toBeNull();
		cleanup();
		runs.get.mockResolvedValue(detail({ status: 'finished' }));
		show({ run: 'r-1' });
		await screen.findByRole('heading', { name: 'Issue flow' });
		expect(screen.queryByRole('button', { name: 'Cancel run' })).toBeNull();
	});

	it('polls while running, stops once final and stops on destroy', async () => {
		vi.useFakeTimers();
		runs.get.mockResolvedValueOnce(detail()).mockResolvedValueOnce(detail()).mockResolvedValue(detail({ status: 'finished' }));
		const { unmount } = show({ run: 'r-1' });
		await vi.advanceTimersByTimeAsync(0);
		expect(runs.get).toHaveBeenCalledTimes(1);
		await vi.advanceTimersByTimeAsync(3000);
		expect(runs.get).toHaveBeenCalledTimes(2);
		await vi.advanceTimersByTimeAsync(3000);
		expect(runs.get).toHaveBeenCalledTimes(3);
		await vi.advanceTimersByTimeAsync(30000);
		expect(runs.get).toHaveBeenCalledTimes(3);
		unmount();
		cleanup();
		runs.get.mockResolvedValue(detail());
		const second = show({ run: 'r-1' });
		await vi.advanceTimersByTimeAsync(3000);
		const before = runs.get.mock.calls.length;
		second.unmount();
		await vi.advanceTimersByTimeAsync(30000);
		expect(runs.get).toHaveBeenCalledTimes(before);
	});

	it('says so for a run that is not there', async () => {
		runs.get.mockRejectedValue(new ApiError(404, 'GET x'));
		show({ run: 'nope' });
		expect((await screen.findByRole('alert')).textContent).toContain('no such run');
	});
});

describe('the run view under concurrency (IMM-3036 review)', () => {
	const done = (status: string) => run({ status, steps: [] });
	const deferred = <T,>() => {
		let resolve!: (v: T) => void;
		const promise = new Promise<T>((r) => (resolve = r));
		return { promise, resolve };
	};

	it('skips a poll tick while a read is pending', async () => {
		vi.useFakeTimers();
		const tick = deferred<unknown>();
		runs.get.mockResolvedValueOnce(done('running')).mockReturnValueOnce(tick.promise).mockResolvedValue(done('running'));
		render(WorkflowRunView, { props: { projectID: 'p-1', runID: 'r-1', back: '/b', pollMs: 1000 } });
		await vi.advanceTimersByTimeAsync(5000);
		// The load, then one tick whose read never answers: the next four ticks ask nothing.
		expect(runs.get).toHaveBeenCalledTimes(2);
		tick.resolve(done('running'));
		await vi.advanceTimersByTimeAsync(1000);
		expect(runs.get).toHaveBeenCalledTimes(3);
	});

	it('never lets a slow older answer overwrite a newer final one', async () => {
		vi.useFakeTimers();
		const slow = deferred<unknown>();
		runs.get.mockReturnValueOnce(Promise.resolve(done('running'))).mockReturnValueOnce(slow.promise).mockResolvedValue(done('finished'));
		const { rerender } = render(WorkflowRunView, { props: { projectID: 'p-1', runID: 'r-1', back: '/b', pollMs: 1000 } });
		await vi.advanceTimersByTimeAsync(1000);
		// The tick's read is pending; the same run is asked for again (a re-key) and answers final first.
		await rerender({ projectID: 'p-1', runID: 'r-1', back: '/b', pollMs: 1000 });
		await vi.advanceTimersByTimeAsync(0);
		slow.resolve(done('running'));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByText('finished')).toBeTruthy();
		expect(screen.queryByText('running')).toBeNull();
	});

	it('never lets a poll that was in flight overwrite a run just cancelled', async () => {
		vi.useFakeTimers();
		const slow = deferred<unknown>();
		runs.get.mockResolvedValueOnce(done('running')).mockReturnValueOnce(slow.promise).mockResolvedValue(done('cancelled'));
		runs.cancel.mockResolvedValue(done('cancelled'));
		render(WorkflowRunView, { props: { projectID: 'p-1', runID: 'r-1', back: '/b', pollMs: 1000, canRun: true } });
		await vi.advanceTimersByTimeAsync(1000);
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel run' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Cancel run' }));
		await vi.advanceTimersByTimeAsync(0);
		slow.resolve(done('running'));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByText('cancelled')).toBeTruthy();
		expect(screen.queryByText('running')).toBeNull();
	});

	it('refetches and resets for another run, ignoring a late answer for the old id', async () => {
		vi.useFakeTimers();
		const late = deferred<unknown>();
		runs.get.mockImplementation((id: string) => (id === 'r-1' ? late.promise : Promise.resolve(run({ id: 'r-2', workflow_name: 'Second flow', status: 'finished' }))));
		const { rerender } = render(WorkflowRunView, { props: { projectID: 'p-1', runID: 'r-1', back: '/b' } });
		await vi.advanceTimersByTimeAsync(0);
		await rerender({ projectID: 'p-1', runID: 'r-2', back: '/b' });
		await vi.advanceTimersByTimeAsync(0);
		expect(runs.get).toHaveBeenCalledWith('r-2');
		expect(screen.getByRole('heading', { name: 'Second flow' })).toBeTruthy();
		late.resolve(run({ id: 'r-1', workflow_name: 'First flow' }));
		await vi.advanceTimersByTimeAsync(0);
		expect(screen.getByRole('heading', { name: 'Second flow' })).toBeTruthy();
		expect(screen.queryByText('First flow')).toBeNull();
	});
});

describe('a gate waiting in a child run (IMM-3179)', () => {
	const gateSnap = { inputs: [], steps: [{ id: 'cg', name: 'Review', kind: 'approval', answers: [{ id: 'a1', label: 'Approve' }], output_fields: [] }], links: [] };
	it('shows a Waiting for you card on the top run, names the child and answers through the child run', async () => {
		const top = run({
			status: 'waiting', waiting_gates: 1,
			snapshot: { inputs: [], steps: [{ id: 's', name: 'Call', kind: 'sub_workflow', answers: [] }], links: [] },
			steps: [{ id: 'e-s', step_id: 's', step_name: 'Call', status: 'running' }],
			children: [{ id: 'c-1', workflow_name: 'Child flow', status: 'waiting', parent_step_execution_id: 'e-s', item_index: 0, depth: 1 }]
		});
		const child = run({ id: 'c-1', workflow_name: 'Child flow', status: 'waiting', waiting_gates: 1, snapshot: gateSnap, children: [],
			steps: [{ id: 'e-g', step_id: 'cg', step_name: 'Review', status: 'waiting', request: { message: 'ok?', outputs: [] } }] });
		runs.get.mockImplementation(async (id: string) => (id === 'c-1' ? child : top));
		runs.answerGate.mockResolvedValue(child);
		render(WorkflowRunView, { props: { projectID: 'p-1', runID: 'r-1', back: '/b', canRun: true, pollMs: 100000 } });
		expect(await screen.findByText(/Waiting for you: Review \(in Child flow\)/)).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Approve' }));
		await waitFor(() => expect(runs.answerGate).toHaveBeenCalledWith('c-1', 'e-g', expect.objectContaining({ answer_id: 'a1' })));
	});
});
