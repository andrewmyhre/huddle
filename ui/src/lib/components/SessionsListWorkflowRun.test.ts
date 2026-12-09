import { describe, it, expect, afterEach } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/svelte';

import SessionsList from './SessionsList.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import { sessionRow } from '$lib/testing/sessionFixtures';

// IMM-3173: a workflow run's step sessions sit under one line with the run's name and status, linking to the run.
const controller = { rows: [], loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
const props = (rows: ReturnType<typeof sessionRow>[]) => ({ controller, rows, loaded: true, invites: [], onjoined: () => {} });
const step = (id: string, seq: number, status = 'running') =>
	sessionRow({ id, title: `step ${seq}`, workflow_run: { run_id: 'run-1', workflow_name: 'Issue flow', status, step_name: `s${seq}`, seq } } as never);
afterEach(cleanup);

describe('workflow step sessions in the sessions list (IMM-3173)', () => {
	it('groups the steps of a run under a line with the workflow name and status, linking to the run', () => {
		render(SessionsList, props([step('b', 1), sessionRow({ id: 'plain', title: 'Ordinary' }), step('a', 0)]));
		const head = screen.getByTestId('run-heading');
		expect(head.textContent).toBe('Issue flow - Running');
		expect(head.getAttribute('href')).toContain('tab=workflows&run=run-1');
		const group = head.closest('li')!;
		const titles = within(group).getAllByTestId('row-time').length;
		expect(titles).toBe(2);
		expect(group.textContent!.indexOf('step 0')).toBeLessThan(group.textContent!.indexOf('step 1'));
		expect(group.textContent).not.toContain('Ordinary');
	});

	it('shows the run status the list last read', () => {
		render(SessionsList, props([step('a', 0, 'failed')]));
		expect(screen.getByTestId('run-heading').textContent).toBe('Issue flow - Failed');
	});

	it('lists a session with no workflow_run as an ordinary row, without a run line', () => {
		render(SessionsList, props([sessionRow({ id: 'plain', title: 'Ordinary' })]));
		expect(screen.queryByTestId('run-heading')).toBeNull();
		expect(screen.getByText('Ordinary')).toBeTruthy();
	});
});
