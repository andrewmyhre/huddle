import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { dropSessionDrafts, DRAFTS_KEY, MAX_AGE_MS, MAX_CHARS, MAX_ENTRIES, dropDraft, followUpKey, loadDraft, newSessionKey, saveDraft } from './drafts';

beforeEach(() => localStorage.clear());
afterEach(() => vi.restoreAllMocks());

describe('draft store', () => {
	it('keeps a draft per key, not shared between sessions or users', () => {
		saveDraft(followUpKey('u1', 'a'), 'for a');
		saveDraft(followUpKey('u1', 'b'), 'for b');
		saveDraft(followUpKey('u2', 'a'), 'other user');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('for a');
		expect(loadDraft(followUpKey('u1', 'b'))).toBe('for b');
		expect(loadDraft(followUpKey('u2', 'a'))).toBe('other user');
		expect(loadDraft(newSessionKey('u1', 'a'))).toBe('');
	});

	it('keeps nothing without a user', () => {
		expect(followUpKey(undefined, 'a')).toBeNull();
		saveDraft(null, 'x');
		expect(localStorage.getItem(DRAFTS_KEY)).toBeNull();
		expect(loadDraft(null)).toBe('');
	});

	it('a blank text drops the draft', () => {
		saveDraft('k', 'x');
		saveDraft('k', '  \n');
		expect(loadDraft('k')).toBe('');
		expect(localStorage.getItem(DRAFTS_KEY)).toBeNull();
	});

	it('dropDraft with a text drops only that text', () => {
		saveDraft('k', 'newer');
		dropDraft('k', 'older');
		expect(loadDraft('k')).toBe('newer');
		dropDraft('k', 'newer');
		expect(loadDraft('k')).toBe('');
	});

	it('dropSessionDrafts removes that session for every user and nothing else', () => {
		saveDraft(followUpKey('u1', 'a'), 'x');
		saveDraft(followUpKey('u2', 'a'), 'y');
		saveDraft(followUpKey('u1', 'ab'), 'keep');
		saveDraft(newSessionKey('u1', 'a'), 'keep too');
		dropSessionDrafts('a');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		expect(loadDraft(followUpKey('u2', 'a'))).toBe('');
		expect(loadDraft(followUpKey('u1', 'ab'))).toBe('keep');
		expect(loadDraft(newSessionKey('u1', 'a'))).toBe('keep too');
	});

	// IMM-2662: a follow-up draft saved before the rename sits under `<user>/c/<id>` in localStorage.
	const legacyDraft = (user: string, id: string, t: string, at = Date.now()) =>
		localStorage.setItem(DRAFTS_KEY, JSON.stringify({ ...JSON.parse(localStorage.getItem(DRAFTS_KEY) ?? '{}'), [`${user}/c/${id}`]: { t, at } }));

	it('reads a follow-up draft saved under the old conversation key', () => {
		expect(followUpKey('u1', 'a')).toBe('u1/s/a');
		legacyDraft('u1', 'a', 'unsent');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('unsent');
		expect(loadDraft(followUpKey('u2', 'a'))).toBe('');
		expect(loadDraft(newSessionKey('u1', 'a'))).toBe('');
	});

	it('prefers the new key, and a save moves the draft off the old key', () => {
		legacyDraft('u1', 'a', 'old text');
		saveDraft(followUpKey('u1', 'a'), 'new text');
		expect(Object.keys(JSON.parse(localStorage.getItem(DRAFTS_KEY)!))).toEqual(['u1/s/a']);
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('new text');
	});

	it('drops a draft held under the old key, honouring the only-text guard', () => {
		legacyDraft('u1', 'a', 'sent text');
		dropDraft(followUpKey('u1', 'a'), 'other');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('sent text');
		dropDraft(followUpKey('u1', 'a'), 'sent text');
		expect(localStorage.getItem(DRAFTS_KEY)).toBeNull();
	});

	it('dropSessionDrafts also removes drafts under the old key', () => {
		legacyDraft('u1', 'a', 'x');
		legacyDraft('u1', 'ab', 'keep');
		dropSessionDrafts('a');
		expect(loadDraft(followUpKey('u1', 'a'))).toBe('');
		expect(loadDraft(followUpKey('u1', 'ab'))).toBe('keep');
	});

	it('cuts a long draft to the cap', () => {
		saveDraft('k', 'x'.repeat(MAX_CHARS + 50));
		expect(loadDraft('k')).toHaveLength(MAX_CHARS);
	});

	it('forgets a draft older than 30 days', () => {
		saveDraft('k', 'old', 1000);
		expect(loadDraft('k', 1000 + MAX_AGE_MS)).toBe('old');
		expect(loadDraft('k', 1001 + MAX_AGE_MS)).toBe('');
	});

	it('keeps only the most recent drafts', () => {
		for (let i = 0; i < MAX_ENTRIES + 5; i++) saveDraft(`k${i}`, 't', 1000 + i);
		expect(Object.keys(JSON.parse(localStorage.getItem(DRAFTS_KEY)!))).toHaveLength(MAX_ENTRIES);
		expect(loadDraft('k0', 2000)).toBe('');
		expect(loadDraft(`k${MAX_ENTRIES + 4}`, 2000)).toBe('t');
	});

	it('survives corrupt stored data', () => {
		localStorage.setItem(DRAFTS_KEY, '{not json');
		expect(loadDraft('k')).toBe('');
		saveDraft('k', 'fresh');
		expect(loadDraft('k')).toBe('fresh');
		localStorage.setItem(DRAFTS_KEY, '[1]');
		expect(loadDraft('k')).toBe('');
	});

	it('a storage that throws never throws out', () => {
		vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => {
			throw new Error('full');
		});
		vi.spyOn(Storage.prototype, 'removeItem').mockImplementation(() => {
			throw new Error('blocked');
		});
		expect(() => saveDraft('k', 'x')).not.toThrow();
		expect(() => dropDraft('k')).not.toThrow();
		expect(loadDraft('k')).toBe('');
	});
});
