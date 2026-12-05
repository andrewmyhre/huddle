import { describe, it, expect, beforeEach, vi } from 'vitest';
import { orgSelection, orgFromPath, STORAGE_PREFIX } from './orgSelection.svelte';
import type { Organization } from '$lib/api';
import { orgNotice, ORG_NOTICE_MS } from './orgNotice.svelte';

const org = (id: string, slug: string): Organization => ({ id, slug, name: slug, created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' });
const a = org('a', 'acme');
const b = org('b', 'bolt');

beforeEach(() => {
	localStorage.clear();
	orgSelection.clear();
});

describe('orgSelection (IMM-2599)', () => {
	it('selects the only organization without asking', () => {
		orgSelection.load('u1', [a]);
		expect(orgSelection.selected?.id).toBe('a');
		expect(orgSelection.mustChoose).toBe(false);
	});

	it('selects nothing with several, and asks the user to choose', () => {
		orgSelection.load('u1', [a, b]);
		expect(orgSelection.selected).toBeNull();
		expect(orgSelection.mustChoose).toBe(true);
	});

	it('selects the personal organization with no stored choice, with one or several shared ones (IMM-2736)', () => {
		const mine: Organization = { ...org('mine', 'u-0123456789ab'), personal: true };
		orgSelection.load('u1', [mine, a]);
		expect(orgSelection.selected?.id).toBe('mine');
		expect(orgSelection.mustChoose).toBe(false);
		orgSelection.clear();
		orgSelection.load('u1', [mine, a, b]);
		expect(orgSelection.selected?.id).toBe('mine');
		expect(orgSelection.mustChoose).toBe(false);
	});

	it("never picks another user's personal organization, which the user sees only as a project member (IMM-2737)", () => {
		const theirs: Organization = { ...org('theirs', 'u-ffffffffffff'), personal: true, created_by: 'u2' };
		orgSelection.load('u1', [theirs, a]);
		expect(orgSelection.selected).toBeNull();
		expect(orgSelection.mustChoose).toBe(true);
	});

	it('keeps a stored choice over the personal organization, and still asks when none is personal', () => {
		const mine: Organization = { ...org('mine', 'u-0123456789ab'), personal: true };
		localStorage.setItem(STORAGE_PREFIX + 'u1', 'b');
		orgSelection.load('u1', [mine, a, b]);
		expect(orgSelection.selected?.id).toBe('b');
		orgSelection.clear();
		localStorage.clear();
		orgSelection.load('u1', [a, b]);
		expect(orgSelection.mustChoose).toBe(true);
	});

	it('does not ask a user in no organization', () => {
		orgSelection.load('u1', []);
		expect(orgSelection.mustChoose).toBe(false);
		expect(orgSelection.selected).toBeNull();
	});

	it('keeps a choice per user across a reload', () => {
		orgSelection.load('u1', [a, b]);
		orgSelection.select('b');
		expect(localStorage.getItem(STORAGE_PREFIX + 'u1')).toBe('b');
		orgSelection.clear();
		orgSelection.load('u1', [a, b]);
		expect(orgSelection.selected?.id).toBe('b');
		orgSelection.load('u2', [a, b]);
		expect(orgSelection.selected).toBeNull();
	});

	it('drops a stored organization the user no longer belongs to', () => {
		localStorage.setItem(STORAGE_PREFIX + 'u1', 'gone');
		orgSelection.load('u1', [a, b]);
		expect(orgSelection.selected).toBeNull();
		expect(localStorage.getItem(STORAGE_PREFIX + 'u1')).toBeNull();
	});

	it('ignores an organization that is not the user\'s', () => {
		orgSelection.load('u1', [a, b]);
		orgSelection.select('zzz');
		expect(orgSelection.selected).toBeNull();
	});

	it('selects by slug, and ignores an unknown slug', () => {
		orgSelection.load('u1', [a, b]);
		orgSelection.selectBySlug('nope');
		expect(orgSelection.selected).toBeNull();
		orgSelection.selectBySlug('bolt');
		expect(orgSelection.selected?.id).toBe('b');
	});

	it('works with a blocked store', () => {
		const get = vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		const set = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		orgSelection.load('u1', [a, b]);
		orgSelection.select('a');
		expect(orgSelection.selected?.id).toBe('a');
		get.mockRestore();
		set.mockRestore();
	});
});

describe('orgFromPath', () => {
	const orgs = [a, b];
	it('reads /orgs/{slug}, with or without a tab', () => {
		expect(orgFromPath('/orgs/bolt', orgs, false)).toBe('bolt');
		expect(orgFromPath('/orgs/bolt/providers', orgs, false)).toBe('bolt');
	});
	it('reads the long project form only when the instance has several organizations', () => {
		expect(orgFromPath('/bolt/web/activity/s1', orgs, true)).toBe('bolt');
		expect(orgFromPath('/bolt/web/activity/s1', orgs, false)).toBeNull();
	});
	it('reads a personal organization in the long form even with one shared organization (IMM-2736)', () => {
		const mine = org('mine', 'u-0123456789ab');
		expect(orgFromPath('/u-0123456789ab/general/activity/s1', [a, mine], false)).toBe('u-0123456789ab');
		expect(orgFromPath('/u-0123456789ab', [a, mine], false)).toBeNull();
	});
	it('never reads a page name as an organization, even one with that slug', () => {
		const pageOrgs = [org('q', 'activity'), org('p', 'projects')];
		expect(orgFromPath('/activity/x', pageOrgs, true)).toBeNull();
		expect(orgFromPath('/projects/x', pageOrgs, true)).toBeNull();
	});
	it('does not read a page, a lone slug or an unknown organization', () => {
		expect(orgFromPath('/orgs', orgs, true)).toBeNull();
		expect(orgFromPath('/orgs/nope', orgs, true)).toBeNull();
		expect(orgFromPath('/projects/x', orgs, true)).toBeNull();
		expect(orgFromPath('/bolt', orgs, true)).toBeNull();
		expect(orgFromPath('/', orgs, true)).toBeNull();
	});
});

describe('the organization filter on a main menu change (IMM-2715)', () => {
	it('starts over: A to B to A does not bring back a filter chosen under A', async () => {
		const { orgFilter } = await import('$lib/orgFilter.svelte');
		localStorage.clear();
		orgFilter.reset();
		const orgs = [{ id: 'o-1', slug: 'a', name: 'A' }, { id: 'o-2', slug: 'b', name: 'B' }] as never;
		orgSelection.load('u-1', orgs);
		orgSelection.select('o-1');
		orgFilter.choose('u-1', 'o-1', 'all');
		orgSelection.select('o-2');
		orgSelection.select('o-1');
		expect(orgFilter.scope('u-1', 'o-1', ['o-1', 'o-2'])).toBe('o-1');
		// Choosing the organization already selected is not a change.
		orgFilter.choose('u-1', 'o-1', 'all');
		orgSelection.select('o-1');
		expect(orgFilter.scope('u-1', 'o-1', ['o-1', 'o-2'])).toBe('all');
	});
});

describe('the notice for an implicit change (IMM-2796)', () => {
	beforeEach(() => orgNotice.clear());

	it('selectBySlug to another organization says so; select, the same organization and a first pick do not', () => {
		orgSelection.load('u1', [a, b]);
		orgSelection.selectBySlug('acme');
		expect(orgNotice.message).toBeNull();
		orgSelection.select('b');
		orgSelection.selectBySlug('bolt');
		expect(orgNotice.message).toBeNull();
		orgSelection.selectBySlug('acme');
		expect(orgNotice.message).toBe('Switched to acme');
	});

	it('is cleared when the person then picks an organization', () => {
		orgSelection.load('u1', [a, b]);
		orgSelection.select('b');
		orgSelection.selectBySlug('acme');
		expect(orgNotice.message).toBe('Switched to acme');
		orgSelection.select('b');
		expect(orgNotice.message).toBeNull();
	});

	it('goes by itself after a while', () => {
		vi.useFakeTimers();
		try {
			orgNotice.show('x');
			vi.advanceTimersByTime(ORG_NOTICE_MS - 1);
			expect(orgNotice.message).toBe('x');
			vi.advanceTimersByTime(1);
			expect(orgNotice.message).toBeNull();
		} finally {
			vi.useRealTimers();
		}
	});
});

describe('noUser', () => {
	it('is unknown by default, kept by clear(why), and dropped by load and by loadFailed', () => {
		expect(orgSelection.noUser).toBeNull();
		orgSelection.clear('signed-out');
		expect(orgSelection.noUser).toBe('signed-out');
		orgSelection.load('u', [a]);
		expect(orgSelection.noUser).toBeNull();
		orgSelection.clear('error');
		expect(orgSelection.noUser).toBe('error');
		orgSelection.loadFailed('u');
		expect(orgSelection.noUser).toBeNull();
		orgSelection.clear('error');
		orgSelection.clear();
		expect(orgSelection.noUser).toBeNull();
	});
});
