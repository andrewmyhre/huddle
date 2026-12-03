import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import SharedGlyph from './SharedGlyph.svelte';
import SessionsList from './SessionsList.svelte';
import type { SessionsController } from '$lib/sessionsController.svelte';
import { PARTICIPANTS_ICON } from '$lib/routing';
import { sessionRow as row } from '$lib/testing/sessionFixtures';

afterEach(cleanup);

describe('SharedGlyph (IMM-2713)', () => {
	it('draws nothing for a solo or unknown count', () => {
		for (const count of [undefined, 0, 1]) {
			const { container, unmount } = render(SharedGlyph, { count });
			expect(container.querySelector('[data-testid="shared-glyph"]')).toBeNull();
			unmount();
		}
	});

	it('draws the Participants tab path with a tooltip and a text alternative for two or more', () => {
		const { container } = render(SharedGlyph, { count: 3 });
		const g = container.querySelector('[data-testid="shared-glyph"]')!;
		expect(g.getAttribute('title')).toBe('Shared with 3 people');
		expect(g.querySelector('path')?.getAttribute('d')).toBe(PARTICIPANTS_ICON);
		expect(g.querySelector('svg')?.getAttribute('aria-hidden')).toBe('true');
		expect(screen.getByText('Shared with 3 people').classList.contains('visually-hidden')).toBe(true);
	});
});

describe('the sessions list marks shared rows only', () => {
	it('SessionsList: the shared row has the glyph and says so, the solo one has none', () => {
		const rows = [row({ id: 'a', title: 'Alone', participant_count: 1 }), row({ id: 'b', title: 'Together', participant_count: 2 })];
		const controller = { loaded: true, capped: false, error: null, joiningIDs: [], declineIDs: [], invitationErrors: {} } as unknown as SessionsController;
		const { container } = render(SessionsList, { controller, rows, loaded: true, invites: [], onjoined: () => {} });
		const glyphs = container.querySelectorAll('[data-testid="shared-glyph"]');
		expect(glyphs).toHaveLength(1);
		expect(container.querySelector('li[data-id="b"]')!.contains(glyphs[0])).toBe(true);
		expect(screen.getByText('Shared with 2 people')).toBeTruthy();
	});
});
