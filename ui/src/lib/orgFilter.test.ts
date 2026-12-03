import { beforeEach, describe, expect, it, vi } from 'vitest';
import { ALL_ORGANIZATIONS, FILTER_PREFIX, orgFilter } from './orgFilter.svelte';

// IMM-2715: the organization filter's value and where it is kept.
const ids = ['o-1', 'o-2'];

beforeEach(() => {
	localStorage.clear();
	orgFilter.reset();
});

describe('the organization filter value', () => {
	it('is the main menu organization until a choice is made, and null with none selected', () => {
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
		expect(orgFilter.scope('u-1', null, ids)).toBeNull();
	});

	it('is the chosen scope, All Organizations included, while the main menu organization is the one it was chosen under', () => {
		orgFilter.choose('u-1', 'o-1', ALL_ORGANIZATIONS);
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe(ALL_ORGANIZATIONS);
		orgFilter.choose('u-1', 'o-1', 'o-2');
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-2');
	});

	it('resets to the current organization when the main menu organization changes', () => {
		orgFilter.choose('u-1', 'o-1', ALL_ORGANIZATIONS);
		expect(orgFilter.scope('u-1', 'o-2', ids)).toBe('o-2');
	});

	it('drops a chosen organization the user no longer belongs to', () => {
		orgFilter.choose('u-1', 'o-1', 'o-9');
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
	});

	it('is kept per device and per user', () => {
		orgFilter.choose('u-1', 'o-1', ALL_ORGANIZATIONS);
		expect(JSON.parse(localStorage.getItem(FILTER_PREFIX + 'u-1')!)).toEqual({ base: 'o-1', scope: ALL_ORGANIZATIONS });
		expect(orgFilter.scope('u-2', 'o-1', ids)).toBe('o-1');
		// A reload: the memory is gone, the store remains.
		orgFilter.reset();
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe(ALL_ORGANIZATIONS);
	});

	it('ignores a damaged stored value', () => {
		localStorage.setItem(FILTER_PREFIX + 'u-1', '{nope');
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
		localStorage.setItem(FILTER_PREFIX + 'u-1', '{"base":1}');
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
	});

	it('keeps the choice for the session when the store is blocked entirely', () => {
		const blocked = { getItem: () => { throw new Error('blocked'); }, setItem: () => { throw new Error('blocked'); }, removeItem: () => { throw new Error('blocked'); } };
		vi.stubGlobal('localStorage', blocked);
		try {
			expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
			orgFilter.choose('u-1', 'o-1', ALL_ORGANIZATIONS);
			expect(orgFilter.scope('u-1', 'o-1', ids)).toBe(ALL_ORGANIZATIONS);
			orgFilter.clear('u-1');
			expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
		} finally {
			vi.unstubAllGlobals();
		}
	});

	it('does not let a stale stored value shadow a newer one when reads work and writes fail', () => {
		orgFilter.choose('u-1', 'o-1', ALL_ORGANIZATIONS);
		const real = localStorage;
		vi.stubGlobal('localStorage', { getItem: (k: string) => real.getItem(k), setItem: () => { throw new Error('blocked'); }, removeItem: (k: string) => real.removeItem(k) });
		try {
			orgFilter.choose('u-1', 'o-1', 'o-2');
			expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-2');
		} finally {
			vi.unstubAllGlobals();
		}
	});

	it('does not bring a choice back when the main menu organization goes A to B and back to A', () => {
		orgFilter.choose('u-1', 'o-1', ALL_ORGANIZATIONS);
		orgFilter.clear('u-1');
		expect(orgFilter.scope('u-1', 'o-2', ids)).toBe('o-2');
		expect(orgFilter.scope('u-1', 'o-1', ids)).toBe('o-1');
		expect(localStorage.getItem(FILTER_PREFIX + 'u-1')).toBeNull();
	});

	it('records nothing without a user or an organization', () => {
		orgFilter.choose(null, 'o-1', ALL_ORGANIZATIONS);
		orgFilter.choose('u-1', null, ALL_ORGANIZATIONS);
		expect(localStorage.length).toBe(0);
	});
});
