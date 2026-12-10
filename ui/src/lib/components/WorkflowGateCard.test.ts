import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent } from '@testing-library/svelte';
import WorkflowGateCard from './WorkflowGateCard.svelte';
import { deriveRunGraph, stateLabel } from '$lib/workflowRunState';
import { showOutputOptions, DEFAULT_GATE_ANSWERS, takesAnswers } from '$lib/workflowKinds';

const gate = {
	id: 'e1',
	step_id: 's1',
	step_name: 'Sign off',
	status: 'waiting',
	request: { message: 'Ship build 7?', outputs: [{ path: 'steps.build.output.url', value: 'https://x.test/7' }] }
} as never;
const step = {
	id: 's1',
	answers: [
		{ id: 'a1', label: 'Approve' },
		{ id: 'a2', label: 'Rework' }
	],
	output_fields: [
		{ name: 'ticket', label: 'Ticket', type: 'text' },
		{ name: 'urgent', label: 'Urgent', type: 'yes_no' }
	]
};

describe('WorkflowGateCard (IMM-3179)', () => {
	it('shows the message and chosen outputs, and sends the answer with comment and fields', async () => {
		const onanswer = vi.fn();
		render(WorkflowGateCard, { gate, step, canAnswer: true, onanswer });
		expect(screen.getByText('Waiting for you: Sign off')).toBeTruthy();
		expect(screen.getByTestId('gate-message').textContent).toBe('Ship build 7?');
		expect(screen.getByText('https://x.test/7')).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Ticket'), { target: { value: 'T-1' } });
		await fireEvent.input(screen.getByLabelText(/Comment/), { target: { value: ' looks good ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Rework' }));
		expect(onanswer).toHaveBeenCalledWith('a2', 'looks good', { ticket: 'T-1', urgent: false });
	});

	it('gives a reader the card without buttons', () => {
		render(WorkflowGateCard, { gate, step, canAnswer: false, onanswer: vi.fn() });
		expect(screen.queryByRole('button', { name: 'Approve' })).toBeNull();
		expect(screen.getByText(/Waiting for approval: Sign off/)).toBeTruthy();
	});
});

describe('gate state and editor helpers', () => {
	it('derives a waiting step on a live run and cancels it when the run ended', () => {
		const snapshot = { steps: [{ id: 's1', kind: 'approval' }], links: [] } as never;
		const steps = [{ id: 'e1', step_id: 's1', status: 'waiting' }] as never;
		expect(deriveRunGraph({ status: 'waiting', snapshot, steps }).steps.s1.state).toBe('waiting');
		expect(deriveRunGraph({ status: 'cancelled', snapshot, steps }).steps.s1.state).toBe('cancelled');
		expect(stateLabel.waiting).toBe('Waiting for approval');
	});

	it('derives a sub-workflow step as waiting while its child waits at a gate', () => {
		const snapshot = { steps: [{ id: 's1', kind: 'sub_workflow' }], links: [] } as never;
		const steps = [{ id: 'e1', step_id: 's1', status: 'running' }] as never;
		const children = [{ parent_step_execution_id: 'e1', status: 'waiting' }] as never;
		expect(deriveRunGraph({ status: 'waiting', snapshot, steps, children }).steps.s1.state).toBe('waiting');
		expect(deriveRunGraph({ status: 'running', snapshot, steps, children: [{ parent_step_execution_id: 'e1', status: 'running' }] as never }).steps.s1.state).toBe('running');
	});

	it('offers earlier outputs and starts a gate with answers', () => {
		const opts = showOutputOptions([{ id: 'b', name: 'Build', output_fields: [{ name: 'url', label: 'URL', type: 'text' }] } as never, { id: 'g', name: 'Gate' } as never], 'g');
		expect(opts.map((o) => o.path)).toEqual(['steps.build.output', 'steps.build.output.url']);
		expect(DEFAULT_GATE_ANSWERS.length).toBeGreaterThan(0);
		expect(takesAnswers('approval')).toBe(true);
	});
});
