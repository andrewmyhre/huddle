import { describe, it, expect, afterEach } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import { readFile } from 'node:fs/promises';

import SessionsList from './SessionsList.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import { DEFAULT_ROW_FIELDS } from '$lib/sessionViewOptions.svelte';
import { sessionRow } from '$lib/testing/sessionFixtures';

// IMM-2953: the session's branch is a chip at the end of line 2 of its row.
const controller = { rows: [], loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
const props = (rows: ReturnType<typeof sessionRow>[], o: Record<string, unknown> = {}) => ({ controller, rows, loaded: true, invites: [], onjoined: () => {}, ...o });
const chip = (id: string) => document.querySelector(`li[data-id="${id}"] [data-testid="row-branch"]`) as HTMLElement | null;
afterEach(cleanup);

describe('the branch on a session row (IMM-2953)', () => {
	it('shows the branch as a chip, with the full name as its title', () => {
		render(SessionsList, props([sessionRow({ id: 'a', branch: 'feat/x' })]));
		expect(chip('a')!.textContent).toBe('feat/x');
		expect(chip('a')!.getAttribute('title')).toBe('feat/x');
		expect(screen.getByTestId('row-details').textContent).toBe('Acme · Web · claude-3-opus');
	});

	it('shows nothing when the branch is empty or absent', () => {
		render(SessionsList, props([sessionRow({ id: 'a', branch: '' }), sessionRow({ id: 'b' })]));
		expect(chip('a')).toBeNull();
		expect(chip('b')).toBeNull();
	});

	it('keeps a very long branch whole in the title and crops it in CSS with an ellipsis', async () => {
		const long = 'feature/' + 'very-long-branch-name-'.repeat(11);
		render(SessionsList, props([sessionRow({ id: 'a', branch: long })]));
		expect(chip('a')!.getAttribute('title')).toBe(long);
		expect(chip('a')!.textContent).toBe(long);
		const css = /\.branch \{([^}]*)\}/.exec(await readFile('src/lib/components/SessionsList.svelte', 'utf8'))![1];
		expect(css).toMatch(/text-overflow: ellipsis;/);
		expect(css).toMatch(/white-space: nowrap;/);
		expect(css).toMatch(/overflow: hidden;/);
		expect(css).toMatch(/max-width: 60%;/);
		expect(css).toMatch(/min-width: 0;/);
	});

	it('renders the branch as text, never as HTML', () => {
		const evil = '<img src=x onerror=alert(1)>';
		render(SessionsList, props([sessionRow({ id: 'a', branch: evil })]));
		expect(chip('a')!.textContent).toBe(evil);
		expect(chip('a')!.getAttribute('title')).toBe(evil);
		expect(chip('a')!.querySelector('*')).toBeNull();
		expect(document.querySelector('li[data-id="a"] img')).toBeNull();
	});

	it('is a row field: left off when the view options leave it out, and alone on line 2 when it is the only one', () => {
		const rows = [sessionRow({ id: 'a', branch: 'main' })];
		const { unmount } = render(SessionsList, props(rows, { fields: DEFAULT_ROW_FIELDS.filter((f) => f !== 'branch') }));
		expect(chip('a')).toBeNull();
		expect(screen.getByTestId('row-details')).toBeTruthy();
		unmount();
		render(SessionsList, props(rows, { fields: ['branch'] }));
		expect(chip('a')!.textContent).toBe('main');
		expect(screen.queryByTestId('row-details')).toBeNull();
	});
});
