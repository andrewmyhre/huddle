import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';
import SessionStream from '../SessionStream.svelte';
import WorkflowNotice from './WorkflowNotice.svelte';
import { sessionStream } from '$lib/agentEvent';
import type { LabEvent } from '$lib/api';
import { workflowNoticeOf, type WorkflowNoticeCode } from '$lib/workflowNotice';

afterEach(cleanup);

const view = (code: WorkflowNoticeCode, text: string, data: object) => ({ code, text, data });
const notice = (seq: number, code: string, text: string, workflow?: object): LabEvent =>
	({ seq, kind: 'notice', received_at: `2026-11-18T00:00:${String(seq).padStart(2, '0')}Z`, event: { notice: { code, text, workflow } } }) as unknown as LabEvent;
const tool = (seq: number, id: string): LabEvent[] => [
	{ seq, kind: 'agent_event', received_at: '2026-11-18T00:00:00Z', event: { agent_event: { agent_id: 'a', tool_started: { tool_call_id: id, name: 'Bash', input_summary: 'ls' } } } } as unknown as LabEvent
];

describe('WorkflowNotice elements (IMM-3093)', () => {
	it('renders the step header', () => {
		const { getByTestId } = render(WorkflowNotice, { notice: view('workflow_step_started', 'x', { step: 'Build', step_number: 2, step_count: 5 }) });
		expect(getByTestId('workflow-step').textContent?.trim()).toBe('Step 2 of 5: Build');
	});

	it('renders the branch line, and the end of the run when no step follows', () => {
		const a = render(WorkflowNotice, { notice: view('workflow_step_answered', 'x', { answer: 'Looks fine', next_step: 'Build' }) });
		expect(a.getByTestId('workflow-branch').textContent?.replace(/\s+/g, ' ').trim()).toBe('Answer: Looks fine, next: Build');
		cleanup();
		const b = render(WorkflowNotice, { notice: view('workflow_step_answered', 'x', { answer: 'Any' }) });
		expect(b.getByTestId('workflow-branch').textContent).toContain('the run ends');
	});

	it('names the parallel branch a step ran in (IMM-3165)', () => {
		const a = render(WorkflowNotice, { notice: view('workflow_step_started', 'x', { step: 'Build', step_number: 2, step_count: 5, branch: '3.0' }) });
		expect(a.getByTestId('workflow-step').textContent?.replace(/\s+/g, ' ').trim()).toBe('Step 2 of 5: Build (Branch 1 of split 4)');
		cleanup();
		const b = render(WorkflowNotice, { notice: view('workflow_step_answered', 'x', { answer: 'Ok', branch: '3.0' }) });
		expect(b.getByTestId('workflow-branch').textContent?.replace(/\s+/g, ' ').trim()).toBe('Answer: Ok, the branch ends (Branch 1 of split 4)');
		cleanup();
		const c = render(WorkflowNotice, { notice: view('workflow_step_answered', 'x', { answer: 'Ok', next_step: 'B, C' }) });
		expect(c.getByTestId('workflow-branch').textContent?.replace(/\s+/g, ' ').trim()).toBe('Answer: Ok, next: B, C');
	});

	it('renders the run start card with its inputs, or none', () => {
		const a = render(WorkflowNotice, { notice: view('workflow_run_started', 'x', { workflow: 'Ship', inputs: [{ label: 'Repository', value: 'huddle' }] }) });
		expect(a.getByTestId('workflow-run-start').textContent).toContain('Ship');
		expect(a.getByTestId('workflow-inputs').textContent).toContain('Repository');
		expect(a.getByTestId('workflow-inputs').textContent).toContain('huddle');
		cleanup();
		const b = render(WorkflowNotice, { notice: view('workflow_run_started', 'x', { workflow: 'Ship' }) });
		expect(b.queryByTestId('workflow-inputs')).toBeNull();
		expect(b.getByTestId('workflow-run-start').textContent).toContain('No inputs');
	});

	it('renders the run completion card', () => {
		const { getByTestId } = render(WorkflowNotice, { notice: view('workflow_run_finished', 'x', { workflow: 'Ship', outcome: 'finished', steps_run: 3 }) });
		expect(getByTestId('workflow-run-end').textContent).toContain('Workflow run finished: Ship');
		expect(getByTestId('workflow-outcome').textContent).toBe('Outcome: finished, 3 steps run');
	});

	it('renders a failed or cancelled completion with its reason', () => {
		const a = render(WorkflowNotice, { notice: view('workflow_run_finished', 'x', { workflow: 'Ship', outcome: 'failed', steps_run: 2, reason: 'step "Build" failed: boom' }) });
		expect(a.getByTestId('workflow-run-end').textContent).toContain('Workflow run failed: Ship');
		expect(a.getByTestId('workflow-outcome').textContent).toBe('Outcome: failed, 2 steps run');
		expect(a.getByTestId('workflow-reason').textContent).toBe('Reason: step "Build" failed: boom');
		cleanup();
		const b = render(WorkflowNotice, { notice: view('workflow_run_finished', 'x', { workflow: 'Ship', outcome: 'cancelled', steps_run: 1, reason: 'cancelled' }) });
		expect(b.getByTestId('workflow-run-end').textContent).toContain('Workflow run cancelled: Ship');
		expect(b.getByTestId('workflow-outcome').textContent).toContain('Outcome: cancelled');
		cleanup();
		const c = render(WorkflowNotice, { notice: view('workflow_run_finished', 'x', { workflow: 'Ship', outcome: 'finished', steps_run: 1 }) });
		expect(c.queryByTestId('workflow-reason')).toBeNull();
	});
});

describe('workflow notices in SessionStream', () => {
	it('shows each notice as its own element, never folded into a tool run', () => {
		const events = [
			notice(1, 'workflow_run_started', 's', { workflow: 'Ship', inputs: [{ label: 'Repo', value: 'h' }] }),
			notice(2, 'workflow_step_started', 's', { step: 'Review', step_number: 1, step_count: 2 }),
			...tool(3, 't1'),
			...tool(4, 't2'),
			notice(5, 'workflow_step_answered', 's', { answer: 'Fine', next_step: 'Build' }),
			notice(6, 'workflow_run_finished', 's', { workflow: 'Ship', outcome: 'finished' })
		];
		const entries = sessionStream([], events, false);
		expect(entries.map(workflowNoticeOf).filter(Boolean).map((v) => v!.code)).toEqual([
			'workflow_run_started',
			'workflow_step_started',
			'workflow_step_answered',
			'workflow_run_finished'
		]);
		const { container } = render(SessionStream, { entries });
		for (const id of ['workflow-run-start', 'workflow-step', 'workflow-branch', 'workflow-run-end']) {
			expect(container.querySelectorAll(`[data-testid="${id}"]`)).toHaveLength(1);
		}
	});

	it('leaves an ordinary session unchanged', () => {
		const events = [notice(1, 'egress_skipped', 'Some egress was skipped'), notice(2, 'goal_changed', 'Ada set the goal: ship')];
		const { container } = render(SessionStream, { entries: sessionStream([], events, false) });
		expect(container.querySelectorAll('li[data-type="notice"]')).toHaveLength(2);
		expect(container.querySelector('li.workflow')).toBeNull();
		expect(container.querySelector('[data-workflow-notice]')).toBeNull();
		expect(container.textContent).toContain('Some egress was skipped');
		expect(container.querySelectorAll('li[data-type="notice"] button.arrow')).toHaveLength(2);
	});
});
