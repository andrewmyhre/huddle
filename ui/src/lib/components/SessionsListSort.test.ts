import { describe, it, expect, afterEach, beforeEach, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/svelte';

import SessionsList from './SessionsList.svelte';
import { orderSessions } from '$lib/sessionSort';
import { orgSelection } from '$lib/orgSelection.svelte';
import { sessionSort } from '$lib/sessionSortState.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import type { Organization } from '$lib/api';
import { sessionRow } from '$lib/testing/sessionFixtures';

// IMM-2860: a sort chosen before /me is read has no viewer to be stored under.
const controller = { rows: [], loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
const org = { id: 'o-1', slug: 'acme', name: 'Acme', created_at: '', updated_at: '' } as Organization;

beforeEach(() => {
	localStorage.clear();
	orgSelection.clear();
	sessionSort.reset();
});
afterEach(cleanup);

// IMM-2860, IMM-2873: a sort chosen before the viewer is known is kept (stored only by a later `choose`), and a
// remembered per-user sort applies as soon as the id is known, without the menu ever opening.
describe('the sort chosen before the viewer is known', () => {
	it('is kept in the shared state and not stored until a choose under a known id', () => {
		sessionSort.choose('name');
		expect(sessionSort.current()).toBe('name');
		expect(localStorage.length).toBe(0);
		orgSelection.load('u-1', [org]);
		expect(sessionSort.current()).toBe('name');
		expect(localStorage.length).toBe(0);
	});

	it('stores a choice under the known id, and a reload (fresh state) applies it with no menu open', () => {
		orgSelection.load('u-1', [org]);
		sessionSort.choose('updated');
		expect(sessionSort.current()).toBe('updated');
		expect(localStorage.getItem('huddle.sessions.sort.u-1')).toBe('updated');
		sessionSort.reset();
		expect(sessionSort.current()).toBe('updated');
	});

	it('applies a stored sort on page load, before anything is chosen or opened', () => {
		localStorage.setItem('huddle.sessions.sort.u-1', 'name');
		expect(sessionSort.current()).toBe('auto');
		orgSelection.load('u-1', [org]);
		expect(sessionSort.current()).toBe('name');
	});

	it('choose then current and storage agree, even when the stored value differed', () => {
		localStorage.setItem('huddle.sessions.sort.u-1', 'name');
		orgSelection.load('u-1', [org]);
		sessionSort.choose('updated');
		expect(sessionSort.current()).toBe('updated');
		expect(localStorage.getItem('huddle.sessions.sort.u-1')).toBe('updated');
	});

	it('does not leak one user\'s sort to another, nor after sign-out', () => {
		orgSelection.load('u-1', [org]);
		sessionSort.choose('name');
		orgSelection.load('u-2', [org]);
		expect(sessionSort.current()).toBe('auto');
		orgSelection.clear();
		expect(sessionSort.current()).toBe('auto');
		orgSelection.load('u-1', [org]);
		expect(sessionSort.current()).toBe('name');
	});
});

// IMM-2862, IMM-2918, IMM-2939: one list across organizations, with no organization groups. The page sorts and hands
// the rows over; the list draws them in the order given.
describe('the list across organizations', () => {
	const bolt = { id: 'o-2', slug: 'bolt', name: 'Bolt' };
	const rows = [
		sessionRow({ id: 'a1', title: 'Acme one', status: 'idle', state: 'idle', updated_at: '2026-11-20T10:00:00Z' }),
		sessionRow({ id: 'b1', title: 'Bolt one', organization: bolt, status: 'idle', state: 'idle', updated_at: '2026-11-20T09:00:00Z', model: 'claude-4' }),
		sessionRow({ id: 'b2', title: 'Bolt waits', organization: bolt, state: 'waiting', waiting: true })
	];
	const props = (o: Record<string, unknown> = {}) => ({ controller, rows: orderSessions(rows, 'auto'), loaded: true, invites: [], onjoined: () => {}, ...o });

	it('lists every organization with no headings, in the order it is given', () => {
		orgSelection.load('u-1', [org]);
		render(SessionsList, props());
		expect(screen.queryAllByRole('heading')).toHaveLength(0);
		expect(screen.getAllByRole('link').map((l) => l.closest('li')!.getAttribute('data-id'))).toEqual(['b2', 'a1', 'b1']);
		const reversed = [...rows].reverse();
		cleanup();
		render(SessionsList, props({ rows: reversed }));
		expect(screen.getAllByRole('link').map((l) => l.closest('li')!.getAttribute('data-id'))).toEqual(['b2', 'b1', 'a1']);
	});

	it('a row is the name and the time on line one, the organization, project and model on line two (IMM-2937 item 6)', () => {
		render(SessionsList, props({ rows: rows.map((r) => ({ ...r, updated_at: new Date(Date.now() - 3 * 3600_000).toISOString() })) }));
		const li = document.querySelector('li[data-id="b1"]')!;
		for (const sel of ['a', '.name', '[data-testid="row-time"]', '.orgname']) expect(li.querySelector(sel), sel).not.toBeNull();
		expect(li.querySelector('.orgname')!.textContent).toBe('Bolt · Web · claude-4');
		expect(li.querySelector('.line1 .name')!.textContent).toBe('Bolt one');
		expect(li.querySelector('[data-testid="row-time"]')!.textContent).toBe('3h');
		expect((li.querySelector('.line1') as HTMLElement).getAttribute('title')).toBe('Bolt one - Web');
	});

	it('rows are anchors to /?session=<id> and the selected one says so', () => {
		render(SessionsList, props({ selectedID: 'a1' }));
		const link = (id: string) => document.querySelector(`li[data-id="${id}"] a`) as HTMLAnchorElement;
		expect(link('a1').getAttribute('href')).toBe('/?session=a1');
		expect(link('a1').getAttribute('aria-current')).toBe('true');
		expect(link('b1').hasAttribute('aria-current')).toBe(false);
	});

	it('crops the one line with an ellipsis', async () => {
		const text = await (await import('node:fs/promises')).readFile('src/lib/components/SessionsList.svelte', 'utf8');
		const line = /\.line1 \{([^}]*)\}/.exec(text)![1];
		expect(line).toMatch(/white-space: nowrap;/);
		expect(line).toMatch(/text-overflow: ellipsis;/);
		expect(line).toMatch(/overflow: hidden;/);
	});

	it('says the list is cut at the cap, across all organizations', () => {
		render(SessionsList, props({ capped: true }));
		expect(screen.getByTestId('sessions-capped').textContent).toBe('Showing the latest 200');
	});

	it('shows what the pane\'s own read says: its failure, and the note of a dropped filter (IMM-2947)', () => {
		render(SessionsList, props({ error: 'Could not refresh the sessions. Retrying.', notice: 'There is no organization "x" you can see, so that filter was dropped.' }));
		expect(screen.getByRole('alert').textContent).toBe('Could not refresh the sessions. Retrying.');
		expect(screen.getByTestId('sessions-notice').textContent).toContain('no organization "x"');
		cleanup();
		render(SessionsList, props());
		expect(screen.queryByRole('alert')).toBeNull();
		expect(screen.queryByTestId('sessions-notice')).toBeNull();
	});

	it('offers Show more only when there is more history, disabled and saying so while it loads (IMM-2947)', async () => {
		const onmore = vi.fn();
		render(SessionsList, props({ more: { loading: false, onmore } }));
		await fireEvent.click(screen.getByRole('button', { name: 'Show more' }));
		expect(onmore).toHaveBeenCalledTimes(1);
		cleanup();
		render(SessionsList, props({ more: { loading: true, onmore } }));
		const b = screen.getByTestId('sessions-more') as HTMLButtonElement;
		expect(b.disabled).toBe(true);
		expect(b.textContent).toBe('Loading…');
		cleanup();
		render(SessionsList, props());
		expect(screen.queryByTestId('sessions-more')).toBeNull();
	});

	it('says there are no sessions when the loaded list is empty, and loading before it is', () => {
		render(SessionsList, props({ rows: [] }));
		expect(screen.getByText('No active sessions.')).toBeTruthy();
		cleanup();
		render(SessionsList, props({ rows: [], loaded: false }));
		expect(screen.getByRole('status').textContent).toBe('Loading sessions…');
	});
});

// IMM-2897: the row pips of working and starting sessions show the branded H.
describe('the working and starting pips show the H animation (IMM-2897)', () => {
	it('shows the H on a working row and a starting row, and no H on the others', () => {
		const rows = [
			sessionRow({ id: 'w', title: 'Working one' }),
			sessionRow({ id: 'st', title: 'Starting one', state: 'starting' }),
			sessionRow({ id: 'n', title: 'Needs input one', state: 'waiting' }),
			sessionRow({ id: 'i', title: 'Idle one', status: 'idle', state: 'idle' })
		];
		render(SessionsList, { controller, rows, loaded: true, invites: [], onjoined: () => {} });
		const pip = (id: string) => document.querySelector(`li[data-id="${id}"] .pip`)!;
		expect(pip('w').querySelector('svg[data-icon="running"]')).not.toBeNull();
		expect(pip('w').querySelector('.huddle-left')).not.toBeNull();
		// At 12px a stroke of 2 renders about 1px lines; the pip uses 3 so it reads as clearly as the old dot.
		expect(pip('w').querySelector('svg')!.getAttribute('stroke-width')).toBe('3');
		expect(pip('st').querySelector('svg[data-icon="running"]')).not.toBeNull();
		expect(pip('n').querySelector('svg')).toBeNull();
		expect(pip('i').querySelector('svg')).toBeNull();
	});
});
