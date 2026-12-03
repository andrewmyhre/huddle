import { describe, expect, it } from 'vitest';
import { inv } from '$lib/testing/invitationFixtures';
import { badgeText, invitationCount, invitationsIn, invitationTitle, newArrivals } from './invitations';

describe('invitations (IMM-2609)', () => {
	it('keeps the selected organization own invitations in the server order, and none without a selection', () => {
		const other = { id: 'o-2', slug: 'bolt', name: 'Bolt' };
		const all = [inv('a'), inv('b', { organization: other }), inv('c')];
		expect(invitationsIn(all, 'o-1').map((i) => i.session_id)).toEqual(['a', 'c']);
		expect(invitationsIn(all, 'o-2').map((i) => i.session_id)).toEqual(['b']);
		expect(invitationsIn(all, null)).toEqual([]);
	});

	it('names what arrived between two reads, by session, and nothing for a repeat or a removal', () => {
		expect(newArrivals([inv('a')], [inv('b'), inv('a')]).map((i) => i.session_id)).toEqual(['b']);
		expect(newArrivals([inv('a'), inv('b')], [inv('a')])).toEqual([]);
		expect(newArrivals([], [inv('a')]).map((i) => i.session_id)).toEqual(['a']);
	});

	it('words the count and the title, singular for one', () => {
		expect(invitationCount(1)).toBe('1 invitation');
		expect(invitationCount(2)).toBe('2 invitations');
		expect(invitationTitle(1)).toBe('! 1 invitation');
		expect(invitationTitle(3)).toBe('! 3 invitations');
		expect(invitationTitle(0)).toBeNull();
	});

	it('draws a count up to 9 and 9+ beyond, so it fits the button', () => {
		expect([1, 9, 10, 40].map(badgeText)).toEqual(['1', '9', '9+', '9+']);
	});
});
