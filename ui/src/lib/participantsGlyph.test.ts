import { describe, expect, it } from 'vitest';
import { isShared, sharedLabel, sharedNote } from './participantsGlyph';
import { PARTICIPANTS_ICON, PROJECT_TABS } from './routing';

// IMM-2713: more than one person in the session is shared; the pending invitee counts, the API's count says so.
describe('isShared', () => {
	it('is false for none, absent and one, true from two', () => {
		expect(isShared(undefined)).toBe(false);
		expect(isShared(0)).toBe(false);
		expect(isShared(1)).toBe(false);
		expect(isShared(2)).toBe(true);
		expect(isShared(7)).toBe(true);
	});
	it('words the text alternative with the count', () => {
		expect(sharedLabel(3)).toBe('Shared with 3 people');
		expect(sharedNote(3)).toBe(', Shared with 3 people');
		expect(sharedNote(1)).toBe('');
	});
	it('is the Participants tab icon', () => {
		expect(PROJECT_TABS.find((t) => t.id === 'participants')?.icon).toBe(PARTICIPANTS_ICON);
	});
});
