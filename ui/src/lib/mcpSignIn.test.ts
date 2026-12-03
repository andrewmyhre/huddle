import { describe, expect, it } from 'vitest';
import { ApiError } from '$lib/api';
import { isSecureAddress, keepPastedAddress } from './mcpSignIn';

const err = (status: number, problem: object = {}) => new ApiError(status, 'POST x', { status, title: 'x', ...problem } as never);

describe('isSecureAddress', () => {
	it('accepts a plain https address only', () => {
		expect(isSecureAddress('https://auth.example.com/authorize?state=a')).toBe(true);
		expect(isSecureAddress('http://auth.example.com/')).toBe(false);
		expect(isSecureAddress('javascript:alert(1)')).toBe(false);
		expect(isSecureAddress('https://user:pw@auth.example.com/')).toBe(false);
		expect(isSecureAddress('https://user@auth.example.com/')).toBe(false);
		expect(isSecureAddress('not a url')).toBe(false);
	});
});

describe('keepPastedAddress', () => {
	it('keeps the address only for a plain 422', () => {
		expect(keepPastedAddress(err(422, { detail: 'not the loopback address' }))).toBe(true);
		expect(keepPastedAddress(err(422, { code: 'oauth_refused' }))).toBe(false);
		expect(keepPastedAddress(err(410))).toBe(false);
		expect(keepPastedAddress(err(502))).toBe(false);
		expect(keepPastedAddress(new Error('x'))).toBe(false);
	});
});
