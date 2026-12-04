import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import WorkflowInputs from './WorkflowInputs.svelte';
import { ApiError } from '$lib/api';
import { workflowsRegistry } from '$lib/api/workflows';

// The declared-inputs editor on the workflow page (IMM-3036).
vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn() };
});
const regMock = vi.mocked(workflowsRegistry);
const patch = vi.fn();
const input = { name: 'issue', label: 'Issue id', required: true, description: 'The Linear id' };

beforeEach(() => {
	vi.clearAllMocks();
	regMock.mockReturnValue({ patch } as never);
});
afterEach(cleanup);

describe('the inputs editor', () => {
	it('adds, edits and removes inputs and sends the whole list in one PATCH', async () => {
		patch.mockResolvedValue({ inputs: [{ ...input, label: 'Issue' }, { name: 'note', label: 'Note', required: false, description: '' }] });
		render(WorkflowInputs, { props: { orgID: 'o', workflowID: 'w', inputs: [input, { name: 'gone', label: 'Gone', required: false, description: '' }], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: /^Remove input.*2/ }));
		await fireEvent.input(screen.getAllByLabelText('Label')[0], { target: { value: ' Issue ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add input' }));
		await fireEvent.input(screen.getAllByLabelText('Name')[1], { target: { value: 'note' } });
		await fireEvent.input(screen.getAllByLabelText('Label')[1], { target: { value: 'Note' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save inputs' }));
		await waitFor(() =>
			expect(patch).toHaveBeenCalledWith('w', {
				inputs: [
					{ name: 'issue', label: 'Issue', required: true, description: 'The Linear id' },
					{ name: 'note', label: 'Note', required: false, description: '' }
				]
			})
		);
		expect((await screen.findByRole('status')).textContent).toContain('Inputs saved');
	});

	it('shows the server’s words for a refusal and keeps the rows', async () => {
		patch.mockRejectedValue(new ApiError(422, 'PATCH x', { type: 'about:blank', detail: 'inputs[0].name: must start with a lowercase letter' }));
		render(WorkflowInputs, { props: { orgID: 'o', workflowID: 'w', inputs: [input], canManage: true } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save inputs' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('must start with a lowercase letter');
		expect(screen.getAllByLabelText('Name')).toHaveLength(1);
	});

	it('is read-only without manage rights', () => {
		render(WorkflowInputs, { props: { orgID: 'o', workflowID: 'w', inputs: [input], canManage: false } });
		expect(screen.queryByRole('button', { name: 'Save inputs' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Add input' })).toBeNull();
		expect(screen.getByText('Issue id')).toBeTruthy();
	});
});
