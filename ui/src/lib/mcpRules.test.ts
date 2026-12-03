import { describe, expect, it } from 'vitest';
import { mcpHeaderProblem, mcpHost, mcpNameProblem, mcpUrlProblem } from './mcpRules';

describe('mcpNameProblem (the API rule: ^[a-z]([a-z0-9]|_[a-z0-9])*$, at most 20, not huddle)', () => {
	it.each(['monarch', 'a', 'my_server2', 'a'.repeat(20)])('accepts %s', (n) => expect(mcpNameProblem(n)).toBeNull());

	it.each([
		['', /Enter a name/],
		['a'.repeat(21), /at most 20/],
		['1abc', /starts with a lower-case letter/],
		['_abc', /starts with a lower-case letter/],
		['abc_', /does not end with an underscore/],
		['a__b', /no double underscore/],
		['Abc', /starts with a lower-case letter/],
		['ab-c', /lower-case letters, digits and single underscores/],
		['huddle', /reserved/]
	])('refuses %j with its reason', (n, reason) => expect(mcpNameProblem(n)).toMatch(reason));
});

describe('mcpUrlProblem (https, no credentials, no query)', () => {
	it('accepts an https address with a path, and a ? that is only in the fragment', () => {
		expect(mcpUrlProblem('https://api.monarch.com/mcp')).toBeNull();
		expect(mcpUrlProblem('https://api.monarch.com/mcp#a?b')).toBeNull();
	});

	it.each([
		['', /Enter the server/],
		['monarch', /not a web address/],
		['http://api.monarch.com/mcp', /https:\/\//],
		['https://user:pw@api.monarch.com/mcp', /user name or password/],
		['https://user@api.monarch.com/mcp', /user name or password/],
		['https://:pw@api.monarch.com/mcp', /user name or password/],
		['https://api.monarch.com/mcp?token=1', /query string/],
		['https://api.monarch.com/mcp?', /query string/]
	])('refuses %j with its reason', (u, reason) => expect(mcpUrlProblem(u)).toMatch(reason));
});

describe('mcpHeaderProblem', () => {
	it('accepts a token and refuses the rest', () => {
		expect(mcpHeaderProblem('X-Api-Key')).toBeNull();
		expect(mcpHeaderProblem('')).toMatch(/Enter the header/);
		expect(mcpHeaderProblem('Bad Header')).toMatch(/header name is/);
		expect(mcpHeaderProblem('a'.repeat(65))).toMatch(/at most 64/);
	});
});

describe('mcpHost', () => {
	it('is the host with its port, and the input when it is not a url', () => {
		expect(mcpHost('https://api.monarch.com/mcp')).toBe('api.monarch.com');
		expect(mcpHost('https://x.example:8443/a')).toBe('x.example:8443');
		expect(mcpHost('nonsense')).toBe('nonsense');
	});
});
