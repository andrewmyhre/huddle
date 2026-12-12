import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import WorkflowOutputs from './WorkflowOutputs.svelte';
import { ApiError } from '$lib/api';
import { workflowsRegistry } from '$lib/api/workflows';
import { workflowStepsRegistry } from '$lib/api/workflowSteps';
import { stepSlug } from '$lib/api/workflowOutputs';
import { availableValues, outputValues } from '$lib/workflowValues';

const outputSources = (st: unknown[], callee: Record<string, unknown[]> = {}) => outputValues(availableValues({ steps: st as never, workflows: Object.entries(callee).map(([id, outputs]) => ({ id, outputs })) as never })).map((o) => ({ from: o.path }));

// The workflow outputs form (IMM-3177): sources are chosen from menus, never typed.
vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn() };
});
vi.mock('$lib/api/workflowSteps', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowStepsRegistry: vi.fn() };
});
const patch = vi.fn();
const get = vi.fn();
const list = vi.fn();
const steps = [
	{ id: 's1', name: 'Assess size', kind: 'prompt', output_fields: [{ name: 'issue_ids', label: 'Issue ids', type: 'text_list' }] },
	{ id: 's2', name: 'Push PR', kind: 'prompt', output_fields: [{ name: 'pr_url', label: 'PR link', type: 'text' }] },
	{ id: 's3', name: 'Free', kind: 'prompt', output_fields: [] },
	{ id: 's4', name: 'Run child', kind: 'sub_workflow', call_workflow_id: 'wc', output_fields: [] }
];

beforeEach(() => {
	vi.clearAllMocks();
	vi.mocked(workflowsRegistry).mockReturnValue({ patch, get } as never);
	vi.mocked(workflowStepsRegistry).mockReturnValue({ list } as never);
	list.mockResolvedValue(steps);
	get.mockResolvedValue({ outputs: [{ name: 'merged', label: 'Merged', type: 'yes_no', from: 'x' }] });
});
afterEach(cleanup);

describe('the sources the steps offer', () => {
	it('offers answers and declared fields, the callee outputs and not a free step’s fields', () => {
		const from = outputSources(steps as never, { wc: [{ name: 'merged', label: 'Merged', type: 'yes_no', description: '', from: 'x' }] }).map((s) => s.from);
		expect(from).toContain('steps.assess_size.output.issue_ids');
		expect(from).toContain('steps.free.answer');
		expect(from).toContain('steps.run_child.output.merged');
		expect(from.filter((f) => f.startsWith('steps.free.output'))).toHaveLength(0);
		expect(stepSlug('2. Review it!')).toBe('2_review_it');
	});
	it('leaves out a step whose name another step shares', () => {
		const dup = [steps[0], { ...steps[0], id: 'x', name: 'assess size' }];
		expect(outputSources(dup as never)).toEqual([]);
	});
});

describe('the outputs form', () => {
	it('adds an output by choosing its source from a menu and sends the type with it', async () => {
		patch.mockResolvedValue({ outputs: [{ name: 'pull_request', label: 'Pull request', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' }] });
		const onsaved = vi.fn();
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [], canManage: true, onsaved } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add output' }));
		await fireEvent.input(screen.getByLabelText('Label'), { target: { value: 'Pull request' } });
		const menu = screen.getByLabelText(/Taken from/);
		await waitFor(() => expect(within(menu).getAllByRole('option').length).toBeGreaterThan(3));
		expect(within(menu).getByRole('option', { name: 'PR link (text)' })).toBeTruthy();
		await fireEvent.change(menu, { target: { value: 'steps.push_pr.output.pr_url' } });
		expect(screen.getByText(/Type: text/)).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Save outputs' }));
		await waitFor(() =>
			expect(patch).toHaveBeenCalledWith('w', { outputs: [{ name: 'pull_request', label: 'Pull request', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' }] })
		);
		expect((await screen.findByRole('status')).textContent).toContain('Outputs saved');
		expect(onsaved).toHaveBeenCalled();
	});

	it('flags a row with no source and keeps Save disabled until it is fixed', async () => {
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add output' }));
		await fireEvent.input(screen.getByLabelText('Label'), { target: { value: 'Result' } });
		expect(screen.getByRole('alert').textContent).toContain('Choose where');
		expect((screen.getByRole('button', { name: 'Save outputs' }) as HTMLButtonElement).disabled).toBe(true);
		const menu = screen.getByLabelText(/Taken from/);
		await waitFor(() => expect(within(menu).getAllByRole('option').length).toBeGreaterThan(3));
		await fireEvent.change(menu, { target: { value: 'steps.push_pr.output.pr_url' } });
		expect((screen.getByRole('button', { name: 'Save outputs' }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('lets the name be edited, validates it, and sends it', async () => {
		patch.mockResolvedValue({ outputs: [] });
		const o = { name: 'pr', label: 'PR', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' as const };
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [o], canManage: true } });
		const name = screen.getByLabelText(/Name a caller reads it by/);
		await fireEvent.input(name, { target: { value: 'Bad Name' } });
		expect(screen.getByRole('alert').textContent).toContain('lowercase letter');
		expect((screen.getByRole('button', { name: 'Save outputs' }) as HTMLButtonElement).disabled).toBe(true);
		await fireEvent.input(name, { target: { value: 'pull_request' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save outputs' }));
		await waitFor(() => expect(patch).toHaveBeenCalledWith('w', { outputs: [{ name: 'pull_request', label: 'PR', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' }] }));
	});

	it('reads the steps again when a source menu is opened', async () => {
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add output' }));
		await waitFor(() => expect(list).toHaveBeenCalledTimes(1));
		list.mockResolvedValue([...steps, { id: 's9', name: 'Deploy', kind: 'prompt', output_fields: [{ name: 'url', label: 'Live URL', type: 'text' }] }]);
		await fireEvent.focus(screen.getByLabelText(/Taken from/));
		expect(await screen.findByRole('option', { name: 'Live URL (text)' })).toBeTruthy();
	});

	it('shows the server’s words for a refusal and keeps the rows', async () => {
		patch.mockRejectedValue(new ApiError(422, 'PATCH x', { type: 'about:blank', detail: 'outputs[0]: type mismatch' }));
		const o = { name: 'a', label: 'A', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' as const };
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [o], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save outputs' }));
		expect((await screen.findByRole('alert')).textContent).toContain('type mismatch');
		expect(screen.getAllByLabelText('Label')).toHaveLength(1);
	});

	it('sends each row’s own type, even when two rows share a source (IMM-3249)', async () => {
		patch.mockResolvedValue({ outputs: [] });
		const a = { name: 'a', label: 'A', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' as const };
		const b = { name: 'b', label: 'B', description: '', from: 'steps.push_pr.output.pr_url', type: 'number' as const };
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [a, b], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save outputs' }));
		await waitFor(() =>
			expect(patch).toHaveBeenCalledWith('w', {
				outputs: [
					{ name: 'a', label: 'A', description: '', from: 'steps.push_pr.output.pr_url', type: 'text' },
					{ name: 'b', label: 'B', description: '', from: 'steps.push_pr.output.pr_url', type: 'number' }
				]
			})
		);
	});

	it('offers an approval gate’s comment as a source (IMM-3249)', async () => {
		list.mockResolvedValue([...steps, { id: 's5', name: 'Sign off', kind: 'approval', output_fields: [] }]);
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add output' }));
		const menu = screen.getByLabelText(/Taken from/);
		await waitFor(() => expect(within(menu).getByRole('option', { name: 'Comment (text)' })).toBeTruthy());
		expect((within(menu).getByRole('option', { name: 'Comment (text)' }) as HTMLOptionElement).value).toBe('steps.sign_off.output.comment');
	});

	it('does not offer the comment of a gate inside a for-each body (IMM-3253)', async () => {
		list.mockResolvedValue([...steps, { id: 's5', name: 'Sign off', kind: 'approval', parent_step_id: 'loop', output_fields: [] }]);
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add output' }));
		const menu = screen.getByLabelText(/Taken from/);
		await waitFor(() => expect(list).toHaveBeenCalled());
		await waitFor(() => expect(within(menu).getAllByRole('option').length).toBeGreaterThan(1));
		expect(within(menu).queryByRole('option', { name: 'Comment (text)' })).toBeNull();
	});

	it('marks an output whose step was deleted and is read-only without manage rights', async () => {
		const gone = { name: 'a', label: 'A', description: '', from: 'steps.deleted.output.x', type: 'text' as const };
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [gone], canManage: true } });
		expect(await screen.findByRole('option', { name: /no longer available/ })).toBeTruthy();
		cleanup();
		render(WorkflowOutputs, { props: { orgID: 'o', workflowID: 'w', outputs: [gone], canManage: false } });
		expect(screen.queryByRole('button', { name: 'Save outputs' })).toBeNull();
		expect(screen.getByText('A')).toBeTruthy();
	});
});
