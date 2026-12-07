import { describe, it, expect, afterEach } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';

import SessionsList from './SessionsList.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import { sessionRow } from '$lib/testing/sessionFixtures';

// IMM-3101: a sub-agent's row says whose it is, with a link to the parent.
const controller = { rows: [], loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
const props = (rows: ReturnType<typeof sessionRow>[]) => ({ controller, rows, loaded: true, invites: [], onjoined: () => {} });
afterEach(cleanup);

describe('a sub-agent row (IMM-3101)', () => {
	it('names its parent by title and links to it', () => {
		render(SessionsList, props([sessionRow({ id: 'p', title: 'Ship it' }), sessionRow({ id: 'k', title: 'coder: IMM-3097 parent tools', parent_session_id: 'p' })]));
		const line = screen.getByTestId('row-sub-agent-of');
		expect(line.textContent).toBe('sub-agent of Ship it');
		expect(line.querySelector('a')!.getAttribute('href')).toContain('p');
	});

	it('has no such line on a session no parent started', () => {
		render(SessionsList, props([sessionRow({ id: 'p', title: 'Ship it' })]));
		expect(screen.queryByTestId('row-sub-agent-of')).toBeNull();
	});
});
