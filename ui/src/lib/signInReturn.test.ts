import { describe, it, expect, beforeEach } from 'vitest';
import { rememberSignInReturn, takeSignInReturn, RETURN_TTL_MS } from './signInReturn';

const KEY = 'huddle.signInReturn';
beforeEach(() => sessionStorage.clear());

describe('signInReturn', () => {
	it('gives back the remembered path once', () => {
		rememberSignInReturn('/projects/research?tab=files&file=docs%2Fa.md', 1000);
		expect(takeSignInReturn(2000)).toBe('/projects/research?tab=files&file=docs%2Fa.md');
		expect(takeSignInReturn(2000)).toBeNull();
	});

	it('is null when nothing was remembered, or the entry is not one', () => {
		expect(takeSignInReturn()).toBeNull();
		sessionStorage.setItem(KEY, '/projects/x');
		expect(takeSignInReturn()).toBeNull();
		sessionStorage.setItem(KEY, JSON.stringify({ path: '/projects/x', at: '0' }));
		expect(takeSignInReturn(0)).toBeNull();
		sessionStorage.setItem(KEY, JSON.stringify({ path: '/projects/x' }));
		expect(takeSignInReturn(0)).toBeNull();
		expect(sessionStorage.getItem(KEY)).toBeNull();
	});

	it('expires: an abandoned sign-in does not steer a later visit', () => {
		rememberSignInReturn('/projects/x', 0);
		expect(takeSignInReturn(RETURN_TTL_MS)).toBe('/projects/x');
		rememberSignInReturn('/projects/x', 0);
		expect(takeSignInReturn(RETURN_TTL_MS + 1)).toBeNull();
		expect(sessionStorage.getItem(KEY)).toBeNull();
		rememberSignInReturn('/projects/x', 5000);
		expect(takeSignInReturn(4000)).toBeNull();
	});

	it('never remembers or returns another origin', () => {
		for (const p of ['https://evil.example/', '//evil.example/x', '/\\evil.example', 'projects/x']) {
			rememberSignInReturn(p, 0);
			expect(takeSignInReturn(0)).toBeNull();
			sessionStorage.setItem(KEY, JSON.stringify({ path: p, at: 0 }));
			expect(takeSignInReturn(0)).toBeNull();
		}
	});
});
