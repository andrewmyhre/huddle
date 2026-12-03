import { describe, expect, it } from 'vitest';
import { sessionRow } from '$lib/testing/sessionFixtures';
import { tabActivity, tabTitle } from './tabTitle';

describe('tabActivity (IMM-2577)', () => {
	it('is waiting when the root agent or a sub-agent waits on a person', () => {
		expect(tabActivity(sessionRow({ state: 'waiting', status: 'running' }))).toBe('waiting');
		expect(tabActivity(sessionRow({ state: 'running', status: 'running', attention: true }))).toBe('waiting');
	});

	it('is working for running, queued, and a lost or stopping run still in flight', () => {
		for (const state of ['running', 'queued', 'lost', 'stopping'] as const) expect(tabActivity(sessionRow({ state, status: 'running' }))).toBe('working');
	});

	it('a lost or stopping run that was waiting is working, since nobody can answer it', () => {
		expect(tabActivity(sessionRow({ state: 'lost', status: 'running', attention: true }))).toBe('working');
	});

	it('is none for an ended session, which sessionState would call working', () => {
		for (const state of ['stopped', 'failed', 'interrupted'] as const) expect(tabActivity(sessionRow({ state, status: state }))).toBeNull();
	});

	it('is none for an idle session, unread or not, and for no row', () => {
		expect(tabActivity(sessionRow({ state: 'idle', status: 'idle' }))).toBeNull();
		expect(tabActivity({ ...sessionRow({ state: 'idle', status: 'idle' }), unread: true })).toBeNull();
		expect(tabActivity(null)).toBeNull();
		expect(tabActivity(undefined)).toBeNull();
	});
});

describe('tabActivity while starting (IMM-2722)', () => {
	it('marks the tab as working', () => {
		expect(tabActivity(sessionRow({ state: 'starting', status: 'running' }))).toBe('working');
	});
});

describe('tabTitle', () => {
	it('prefixes a dot while working and an exclamation mark while waiting, and leaves the title alone otherwise', () => {
		expect(tabTitle(null)).toBe('Huddle');
		expect(tabTitle('working')).toBe('● Huddle');
		expect(tabTitle('waiting')).toBe('! Huddle');
		expect(tabTitle('working', 'Other')).toBe('● Other');
	});
});

describe('tabTitle with invitations (IMM-2609)', () => {
	it('says how many invitations wait, over the open session marker, and is plain again with none', () => {
		expect(tabTitle(null, undefined, 1)).toBe('! 1 invitation');
		expect(tabTitle('working', undefined, 2)).toBe('! 2 invitations');
		expect(tabTitle('working', undefined, 0)).toBe('● Huddle');
		expect(tabTitle(null)).toBe('Huddle');
	});
});
