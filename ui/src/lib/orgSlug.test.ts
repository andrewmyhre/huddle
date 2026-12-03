import { describe, it, expect } from 'vitest';
import { slugFromName, slugProblem } from './orgSlug';

describe('slugProblem', () => {
	it('accepts what the server accepts', () => {
		for (const ok of ['a', 'acme', 'acme-2', 'a1', 'a'.repeat(40)]) expect(slugProblem(ok)).toBeNull();
	});

	it('refuses what the server refuses, each with its own reason', () => {
		expect(slugProblem('')).toBe('Enter a slug.');
		expect(slugProblem('a'.repeat(41))).toBe('Use at most 40 characters.');
		expect(slugProblem('1acme')).toBe('Start with a lowercase letter.');
		expect(slugProblem('-acme')).toBe('Start with a lowercase letter.');
		expect(slugProblem('acme-')).toBe('Do not end with a hyphen.');
		expect(slugProblem('acMe')).toBe('Use only lowercase letters, digits and hyphens.');
		expect(slugProblem('ac me')).toBe('Use only lowercase letters, digits and hyphens.');
		expect(slugProblem('ac_me')).toBe('Use only lowercase letters, digits and hyphens.');
	});
});

describe('slugFromName', () => {
	it('makes a valid slug from ordinary names', () => {
		expect(slugFromName('Acme Inc')).toBe('acme-inc');
		expect(slugFromName('  Café  Noir! ')).toBe('cafe-noir');
		expect(slugFromName('2nd Team')).toBe('nd-team');
		expect(slugFromName('a'.repeat(60))).toBe('a'.repeat(40));
		expect(slugFromName('a'.repeat(39) + ' b')).toBe('a'.repeat(39));
	});

	it('is empty when nothing usable is left', () => {
		expect(slugFromName('123 !!!')).toBe('');
		expect(slugFromName('')).toBe('');
	});
});
