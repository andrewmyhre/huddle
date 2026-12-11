import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import { ApiError } from '$lib/api';
import { workflowRunsRegistry, type ProjectWorkflow, type WorkflowRunDetail, type WorkflowRunsRegistry } from '$lib/api/workflowRuns';
import RunDialog from './RunDialog.svelte';

vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowRunsRegistry: vi.fn() };
});

const runs = { start: vi.fn() };
const registryMock = vi.mocked(workflowRunsRegistry);
const research = { id: 'p-1', name: 'Research', slug: 'research', organization_slug: 'acme' };
const ops = { id: 'p-2', name: 'Ops', slug: 'ops', organization_slug: 'acme' };
const workflow: ProjectWorkflow = {
	id: 'w-1',
	name: 'Issue flow',
	description: '',
	inputs: [
		{ name: 'issue', label: 'Issue id', required: true, description: '' },
		{ name: 'note', label: 'Note', required: false, description: '' }
	]
};
const started = { id: 'r-1', status: 'pending' } as WorkflowRunDetail;

function show(o: Partial<{ projects: (typeof research)[]; workflow: ProjectWorkflow; flush: () => Promise<string | null> }> = {}) {
	const onstarted = vi.fn();
	const oncancel = vi.fn();
	const flush = o.flush ?? vi.fn().mockResolvedValue(null);
	render(RunDialog, { props: { projects: o.projects ?? [research], workflow: o.workflow ?? workflow, flush, onstarted, oncancel } });
	return { onstarted, oncancel, flush };
}

const start = () => screen.getByRole('button', { name: 'Start run' }) as HTMLButtonElement;

describe('the editor’s Run dialog (IMM-3212)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		registryMock.mockReturnValue(runs as unknown as WorkflowRunsRegistry);
		runs.start.mockResolvedValue(started);
	});

	it('preselects the only project, so it goes straight to the inputs', () => {
		show();
		expect(screen.queryByLabelText('Project to run it in')).toBeNull();
		expect(screen.getByLabelText(/Issue id/)).toBeTruthy();
	});

	it('asks for the project when more than one qualifies, then runs in the one picked', async () => {
		const { onstarted } = show({ projects: [research, ops] });
		const select = screen.getByLabelText('Project to run it in') as HTMLSelectElement;
		expect([...select.options].map((o) => o.textContent)).toEqual(['Research', 'Ops']);
		await fireEvent.change(select, { target: { value: 'p-2' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Next' }));
		await fireEvent.input(screen.getByLabelText(/Issue id/), { target: { value: 'IMM-1' } });
		await fireEvent.click(start());
		await waitFor(() => expect(onstarted).toHaveBeenCalledWith(ops, started));
		expect(registryMock).toHaveBeenCalledWith('p-2');
	});

	it('holds Start until every required input is filled; optional ones may stay blank', async () => {
		const { onstarted } = show();
		expect(start().disabled).toBe(true);
		await fireEvent.input(screen.getByLabelText(/Issue id/), { target: { value: '   ' } });
		expect(start().disabled).toBe(true);
		await fireEvent.input(screen.getByLabelText(/Issue id/), { target: { value: 'IMM-7' } });
		expect(start().disabled).toBe(false);
		await fireEvent.click(start());
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', { issue: 'IMM-7' }));
		expect(onstarted).toHaveBeenCalledWith(research, started);
	});

	it('with no inputs, Start is ready at once', async () => {
		show({ workflow: { ...workflow, inputs: [] } });
		expect(screen.getByText('This workflow takes no inputs.')).toBeTruthy();
		await fireEvent.click(start());
		await waitFor(() => expect(runs.start).toHaveBeenCalledWith('w-1', {}));
	});

	it('flushes the save queue before starting', async () => {
		const order: string[] = [];
		const flush = vi.fn(async () => (order.push('flush'), null));
		runs.start.mockImplementation(async () => (order.push('start'), started));
		show({ workflow: { ...workflow, inputs: [] }, flush });
		await fireEvent.click(start());
		await waitFor(() => expect(order).toEqual(['flush', 'start']));
	});

	it('does not start when the save fails, and says why', async () => {
		const { onstarted } = show({ workflow: { ...workflow, inputs: [] }, flush: vi.fn().mockResolvedValue('The steps were not saved.') });
		await fireEvent.click(start());
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('The run was not started');
		expect(alert.textContent).toContain('The steps were not saved.');
		expect(runs.start).not.toHaveBeenCalled();
		expect(onstarted).not.toHaveBeenCalled();
		expect(start().disabled).toBe(false);
	});

	it('shows a 422’s details (a blocking warning as kind:step_id) and stays open', async () => {
		runs.start.mockRejectedValue(
			new ApiError(422, 'POST x', {
				detail: 'the workflow cannot run: no_exit',
				errors: [{ location: 'no_exit:s-1', message: 'a loop with no way out' }]
			} as ConstructorParameters<typeof ApiError>[2])
		);
		const { onstarted } = show({ workflow: { ...workflow, inputs: [] } });
		await fireEvent.click(start());
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('no_exit:s-1: a loop with no way out');
		expect(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Start run' })).toBeTruthy();
		expect(onstarted).not.toHaveBeenCalled();
	});

	it('Cancel closes without starting', async () => {
		const { oncancel } = show();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(oncancel).toHaveBeenCalled();
		expect(runs.start).not.toHaveBeenCalled();
	});
});
