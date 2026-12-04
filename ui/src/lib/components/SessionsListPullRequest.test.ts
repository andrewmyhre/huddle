import { describe, it, expect, afterEach } from 'vitest';
import { cleanup, render } from '@testing-library/svelte';

import SessionsList from './SessionsList.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import { sessionRow } from '$lib/testing/sessionFixtures';

// IMM-2954: a session's GitHub pull request is a chip under its row, outside the row's own link.
const controller = { rows: [], loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
const props = (rows: ReturnType<typeof sessionRow>[]) => ({ controller, rows, loaded: true, invites: [], onjoined: () => {} });
const pr = { number: 42, url: 'https://github.com/acme/web/pull/42', repository: 'acme/web', state: 'open', checks: 'failure' } as const;
const chip = (id: string) => document.querySelector(`li[data-id="${id}"] [data-testid="pr-chip"]`) as HTMLAnchorElement | null;
afterEach(cleanup);

describe('the pull request chip on a session row (IMM-2954)', () => {
	it('shows number, state and checks as text and links to GitHub', () => {
		render(SessionsList, props([sessionRow({ id: 'a', pull_request: pr })]));
		expect(chip('a')!.textContent).toBe('#42 · Open · checks failed');
		expect(chip('a')!.getAttribute('href')).toBe('https://github.com/acme/web/pull/42');
		expect(chip('a')!.getAttribute('rel')).toBe('noopener noreferrer');
		expect(chip('a')!.dataset.checks).toBe('failure');
	});

	it('is not inside the row link, which would nest a link in a link', () => {
		render(SessionsList, props([sessionRow({ id: 'a', pull_request: pr })]));
		expect(chip('a')!.closest('a.row')).toBeNull();
	});

	it('shows only the number for a reported pull request with no state yet, and Draft for a draft', () => {
		render(SessionsList, props([sessionRow({ id: 'a', pull_request: { number: 7, url: 'https://github.com/acme/web/pull/7', repository: 'acme/web' } }), sessionRow({ id: 'b', pull_request: { ...pr, draft: true, checks: 'pending' } })]));
		expect(chip('a')!.textContent).toBe('#7');
		expect(chip('b')!.textContent).toBe('#42 · Draft · checks running');
	});

	it('shows no chip without a pull request, and none for a url that is not github.com', () => {
		render(SessionsList, props([sessionRow({ id: 'a' }), sessionRow({ id: 'b', pull_request: { ...pr, url: 'javascript:alert(1)' } })]));
		expect(chip('a')).toBeNull();
		expect(chip('b')).toBeNull();
	});
});
