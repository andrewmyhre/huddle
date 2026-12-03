import { afterEach, describe, expect, it } from 'vitest';
import { cleanup, render, screen } from '@testing-library/svelte';
import ProjectTabs from './ProjectTabs.svelte';

// IMM-2557: the tabs link where the page says (hrefOf). IMM-2554: there is no project page of their own to go to.
afterEach(cleanup);

describe('ProjectTabs links', () => {
	it('show Chat, Files and Participants, linked by hrefOf, keeping the page scroll', () => {
		render(ProjectTabs, { props: { hrefOf: (t: string) => `/x?tab=${t}` } });
		const links = screen.getAllByRole('link');
		expect(links.map((a) => a.getAttribute('href'))).toEqual(['/x?tab=chat', '/x?tab=files', '/x?tab=participants']);
		expect(links.every((a) => a.hasAttribute('data-sveltekit-noscroll'))).toBe(true);
	});

	it('has no back arrow: the breadcrumb is the one way back (IMM-2797)', () => {
		render(ProjectTabs, { props: { hrefOf: (t: string) => `/x?tab=${t}` } });
		expect(screen.queryByRole('link', { name: 'Back to projects' })).toBeNull();
	});

	it('can show a subset, and mark the current tab', () => {
		render(ProjectTabs, { props: { tabs: ['files'], current: 'files', hrefOf: (t: string) => `/x?tab=${t}` } });
		const links = screen.getAllByRole('link');
		expect(links).toHaveLength(1);
		expect(links[0].getAttribute('aria-current')).toBe('page');
	});
});

describe('ProjectTabs counts (IMM-2607)', () => {
	it('shows a number on the tab that has one, and says it after the label for a screen reader', () => {
		render(ProjectTabs, { props: { counts: { participants: 3 }, hrefOf: (t: string) => `/x?tab=${t}` } });
		expect(screen.getByRole('link', { name: /Participants\s*,\s*3/ })).toBeTruthy();
		expect(screen.getByTestId('tab-count-participants').textContent?.trim()).toBe(', 3');
		expect(screen.queryByTestId('tab-count-chat')).toBeNull();
	});

	it('shows 0 as a number, and nothing while the count is not known', () => {
		const { unmount } = render(ProjectTabs, { props: { counts: { participants: 0 }, hrefOf: (t: string) => `/x?tab=${t}` } });
		expect(screen.getByTestId('tab-count-participants')).toBeTruthy();
		unmount();
		render(ProjectTabs, { props: { counts: {}, hrefOf: (t: string) => `/x?tab=${t}` } });
		expect(screen.queryByTestId('tab-count-participants')).toBeNull();
	});
});
