import { beforeEach, describe, expect, it, vi } from 'vitest';
import { forgetLastSession, readLastSession, writeLastSession } from './lastSession';

beforeEach(() => localStorage.clear());

describe('lastSession', () => {
	it('round-trips per user and organization', () => {
		writeLastSession('u', 'o', { session: 's', project: 'p' });
		expect(readLastSession('u', 'o')).toEqual({ session: 's', project: 'p' });
		expect(readLastSession('u', 'x')).toBeNull();
		expect(readLastSession('v', 'o')).toBeNull();
		forgetLastSession('u', 'o');
		expect(readLastSession('u', 'o')).toBeNull();
	});

	it('reads junk as nothing', () => {
		for (const raw of ['not json', 'null', '"x"', '{"session":""}', '{"session":1,"project":"p"}']) {
			localStorage.setItem('huddle.lastSession.u.o', raw);
			expect(readLastSession('u', 'o')).toBeNull();
		}
	});

	it('never throws on a blocked store', () => {
		const boom = () => {
			throw new Error('blocked');
		};
		vi.stubGlobal('localStorage', { getItem: boom, setItem: boom, removeItem: boom });
		try {
			expect(readLastSession('u', 'o')).toBeNull();
			expect(() => writeLastSession('u', 'o', { session: 's', project: 'p' })).not.toThrow();
			expect(() => forgetLastSession('u', 'o')).not.toThrow();
		} finally {
			vi.unstubAllGlobals();
		}
	});
});
