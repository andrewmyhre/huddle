import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import type { WorkflowRunStep } from '$lib/api/workflowRuns';
import RunStepMenu from './RunStepMenu.svelte';
import type { CardRun } from './runGraph';
import { stateLabel, type StepRunState } from '$lib/workflowRunState';

// IMM-3213: a step's hover menu in run mode.

function card(state: StepRunState, last?: Partial<WorkflowRunStep>, rounds = last ? 1 : 0): CardRun {
	const e = last ? ({ id: 'x-1', seq: 0, step_id: 's1', step_name: 'Plan', step_kind: 'prompt', status: 'running', answer: '', error: '', branch: '', created_at: '', ...last } as WorkflowRunStep) : undefined;
	return { serverId: 's1', state, label: stateLabel[state], rounds, executions: e ? [e] : [], last: e, view: { state, count: rounds, answer: '', error: '', chosen: [] } };
}

describe('RunStepMenu (IMM-3213)', () => {
	afterEach(cleanup);

	it('shows the status, the times and duration, the round, the outcome and a short output', () => {
		const now = Date.parse('2026-12-11T10:05:00Z');
		render(RunStepMenu, {
			title: 'Plan',
			card: card('finished', { status: 'finished', started_at: '2026-12-11T10:00:00Z', finished_at: '2026-12-11T10:01:05Z', answer: 'Done', output: { answer: 'Done', output: { summary: 'ok' } } }, 2),
			now
		});
		const menu = screen.getByTestId('run-step-menu');
		expect(within(menu).getByTestId('run-step-state').textContent).toBe('Done');
		const facts = [...menu.querySelectorAll('dt')].map((d) => `${d.textContent}=${d.nextElementSibling?.textContent}`);
		expect(facts).toContain('Took=1m 05s');
		expect(facts).toContain('Round=2');
		expect(facts).toContain('Outcome=Done');
		expect(facts.some((f) => f.startsWith('Started='))).toBe(true);
		expect(facts.some((f) => f.startsWith('Finished='))).toBe(true);
		// The stored {answer, output} shows its output, not collapsed when short.
		expect(JSON.parse(screen.getByTestId('run-step-output').textContent ?? '')).toEqual({ summary: 'ok' });
		expect(menu.querySelector('details')).toBeNull();
	});

	it('collapses long output, and shows an error instead of output', () => {
		const long = 'line\n'.repeat(20);
		const { unmount } = render(RunStepMenu, { title: 'Plan', card: card('finished', { status: 'finished', output: { output: long } }), now: 0 });
		const details = screen.getByTestId('run-step-menu').querySelector('details');
		expect(details?.open).toBe(false);
		expect(details?.querySelector('summary')?.textContent).toBe('Output');
		unmount();
		render(RunStepMenu, { title: 'Plan', card: card('failed', { status: 'failed', error: 'The agent gave up', output: { output: 'x' } }), now: 0 });
		expect(screen.getByTestId('run-step-error').textContent).toBe('The agent gave up');
		expect(screen.queryByTestId('run-step-output')).toBeNull();
	});

	it('shows the time so far while running, and nothing but a note before the step starts', () => {
		const { unmount } = render(RunStepMenu, { title: 'Plan', card: card('running', { started_at: '2026-12-11T10:00:00Z' }), now: Date.parse('2026-12-11T10:00:42Z') });
		const facts = [...screen.getByTestId('run-step-menu').querySelectorAll('dt')].map((d) => `${d.textContent}=${d.nextElementSibling?.textContent}`);
		expect(facts).toContain('Running for=42s');
		unmount();
		render(RunStepMenu, { title: 'Plan', card: card('skipped'), now: 0 });
		expect(screen.getByTestId('run-step-menu').textContent).toContain('The run ended before this step.');
	});

	it('offers the agent stream only for an execution with a session, calling back with it', async () => {
		const onstream = vi.fn();
		const c = card('running', { session_id: 'sess-1' });
		const { unmount } = render(RunStepMenu, { title: 'Plan', card: c, now: 0, onstream });
		await fireEvent.click(screen.getByRole('button', { name: 'Open agent stream' }));
		expect(onstream).toHaveBeenCalledWith(c.last, 'sess-1');
		unmount();
		render(RunStepMenu, { title: 'Plan', card: card('running', {}), now: 0, onstream });
		expect(screen.queryByRole('button', { name: 'Open agent stream' })).toBeNull();
	});

	it("shows a waiting gate's question and answers, with an optional comment, and sends the one picked", async () => {
		const onanswer = vi.fn();
		const step = { id: 's1', answers: [{ id: 'yes', label: 'Approve' }, { id: 'no', label: 'Reject' }], output_fields: [] };
		render(RunStepMenu, {
			title: 'Sign off',
			card: card('waiting', { status: 'waiting', step_kind: 'approval', request: { message: 'Ship it?' } }),
			now: 0,
			gate: { step, busy: false, error: null, onanswer }
		});
		expect(screen.getByTestId('gate-message').textContent).toBe('Ship it?');
		await fireEvent.input(screen.getByLabelText('Comment (optional)'), { target: { value: ' looks good ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Approve' }));
		expect(onanswer).toHaveBeenCalledWith('yes', 'looks good', {});
		expect(screen.getByRole('button', { name: 'Reject' })).toBeTruthy();
	});

	it('shows a gate failure such as Already answered, once the gate no longer waits', () => {
		render(RunStepMenu, {
			title: 'Sign off',
			card: card('finished', { status: 'finished', step_kind: 'approval', answer: 'Approve' }),
			now: 0,
			gate: { step: undefined, busy: false, error: 'Already answered.', onanswer: vi.fn() }
		});
		expect(screen.getByRole('alert').textContent).toBe('Already answered.');
		expect(screen.queryByTestId('gate-card')).toBeNull();
	});
});
