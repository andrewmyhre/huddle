import { describe, it, expect, beforeEach } from 'vitest';
import { rememberSignInReturn, takeSignInReturn } from './signInReturn';

beforeEach(() => sessionStorage.clear());

describe('signInReturn', () => {
	it('gives back the remembered path once', () => {
		rememberSignInReturn('/projects/research?tab=files&file=docs%2Fa.md');
		expect(takeSignInReturn()).toBe('/projects/research?tab=files&file=docs%2Fa.md');
		expect(takeSignInReturn()).toBeNull();
	});

	it('is null when nothing was remembered', () => {
		expect(takeSignInReturn()).toBeNull();
	});

	it('never remembers or returns another origin', () => {
		for (const p of ['https://evil.example/', '//evil.example/x', '/\\evil.example', 'projects/x']) {
			rememberSignInReturn(p);
			expect(takeSignInReturn()).toBeNull();
			sessionStorage.setItem('huddle.signInReturn', p);
			expect(takeSignInReturn()).toBeNull();
		}
	});
});
