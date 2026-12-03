import { describe, it, expect, beforeEach } from 'vitest';
import { sessionViewOptions, storedRowFields, DEFAULT_ROW_FIELDS } from './sessionViewOptions.svelte';
import { SessionSelection } from './sessionSelection.svelte';
import { orgSelection } from './orgSelection.svelte';
import type { Organization } from '$lib/api';

const org = { id: 'o-1', slug: 'acme', name: 'Acme', created_at: '', updated_at: '' } as Organization;

beforeEach(() => {
	localStorage.clear();
	orgSelection.clear();
	sessionViewOptions.reset();
});

describe('the row fields (view options)', () => {
	it('show organization, project, model and branch until one is turned off', () => {
		expect(sessionViewOptions.fields()).toEqual(DEFAULT_ROW_FIELDS);
		expect(DEFAULT_ROW_FIELDS).toEqual(['organization', 'project', 'model', 'branch']);
	});

	it('toggle one off and back on, keeping the row order, and remember it per user', () => {
		orgSelection.load('u-1', [org]);
		sessionViewOptions.toggle('project');
		expect(sessionViewOptions.fields()).toEqual(['organization', 'model', 'branch']);
		expect(localStorage.getItem('huddle.sessions.fields.u-1')).toBe('["organization","model","branch"]');
		sessionViewOptions.toggle('project');
		expect(sessionViewOptions.fields()).toEqual(['organization', 'project', 'model', 'branch']);
	});

	it('can turn every field off, and that choice is stored (not read as "none stored")', () => {
		orgSelection.load('u-1', [org]);
		for (const f of ['organization', 'project', 'model', 'branch'] as const) sessionViewOptions.toggle(f);
		expect(sessionViewOptions.fields()).toEqual([]);
		sessionViewOptions.reset();
		expect(sessionViewOptions.fields()).toEqual([]);
		expect(storedRowFields('u-1')).toEqual([]);
	});

	it('applies a stored choice on load, and does not leak it to another user or after sign-out', () => {
		localStorage.setItem('huddle.sessions.fields.u-1', '["model"]');
		orgSelection.load('u-1', [org]);
		expect(sessionViewOptions.fields()).toEqual(['model']);
		orgSelection.load('u-2', [org]);
		expect(sessionViewOptions.fields()).toEqual(DEFAULT_ROW_FIELDS);
		orgSelection.clear();
		expect(sessionViewOptions.fields()).toEqual(DEFAULT_ROW_FIELDS);
	});

	it('keeps a choice made before the viewer is known, and stores it only under a known id', () => {
		sessionViewOptions.toggle('model');
		expect(sessionViewOptions.fields()).toEqual(['organization', 'project', 'branch']);
		expect(localStorage.length).toBe(0);
		orgSelection.load('u-1', [org]);
		expect(sessionViewOptions.fields()).toEqual(['organization', 'project', 'branch']);
	});

	it('ignores an unreadable or blocked store', () => {
		localStorage.setItem('huddle.sessions.fields.u-1', 'not json');
		expect(storedRowFields('u-1')).toBeNull();
		localStorage.setItem('huddle.sessions.fields.u-1', '{"a":1}');
		expect(storedRowFields('u-1')).toBeNull();
		expect(storedRowFields(null)).toBeNull();
		localStorage.setItem('huddle.sessions.fields.u-1', '["model","bogus"]');
		expect(storedRowFields('u-1')).toEqual(['model']);
	});
});

describe('SessionSelection', () => {
	it('picks and unpicks by id, and counts', () => {
		const s = new SessionSelection();
		s.pick('a', true);
		s.pick('b', true);
		expect(s.count).toBe(2);
		s.pick('a', false);
		expect(Object.keys(s.picked)).toEqual(['b']);
	});
	it('picks all of some ids and leaves the others alone', () => {
		const s = new SessionSelection();
		s.pick('x', true);
		s.pickAll(['a', 'b'], true);
		expect(s.count).toBe(3);
		s.pickAll(['a', 'b'], false);
		expect(Object.keys(s.picked)).toEqual(['x']);
	});
	it('prunes ids that left the list, and does nothing when none did', () => {
		const s = new SessionSelection();
		s.pickAll(['a', 'b', 'c'], true);
		const before = s.picked;
		s.prune(['a', 'b', 'c', 'd']);
		expect(s.picked).toBe(before);
		s.prune(['b']);
		expect(Object.keys(s.picked)).toEqual(['b']);
	});
	it('leaving select mode clears the picks; clear does too', () => {
		const s = new SessionSelection();
		s.toggle();
		expect(s.on).toBe(true);
		s.pick('a', true);
		s.toggle();
		expect(s.on).toBe(false);
		expect(s.count).toBe(0);
		s.pick('a', true);
		s.clear();
		expect(s.count).toBe(0);
	});
});
