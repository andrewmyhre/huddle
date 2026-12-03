import { describe, expect, it, vi } from 'vitest';
import { ApiError, type LabPermissionRequest } from '$lib/api';
import { allowAll, allowAllMessage, pendingToAllow, promptSummary } from './allowAll';

const req = (id: string, over: Partial<LabPermissionRequest> = {}): LabPermissionRequest =>
	({ request_id: id, tool_call_id: 'c', tool_name: 'Bash', input_json: '{"command":"npm test"}', input_truncated: false, answered: false, suggestions: [], always_allow: [], ...over }) as LabPermissionRequest;

describe('pendingToAllow (IMM-2582)', () => {
	it('lists the unanswered prompts only, in order', () => {
		const held = new Map([
			['a', req('a')],
			['b', req('b', { answered: true })],
			['c', req('c')]
		]);
		expect(pendingToAllow(held).map((p) => p.request_id)).toEqual(['a', 'c']);
	});
});

describe('promptSummary', () => {
	it('names the tool and its command, path or address', () => {
		expect(promptSummary(req('a'))).toBe('Bash: npm test');
		expect(promptSummary(req('a', { tool_name: 'Write', input_json: '{"file_path":"/w/a.txt","content":"x"}' }))).toBe('Write: /w/a.txt');
		expect(promptSummary(req('a', { tool_name: 'WebFetch', input_json: '{"url":"https://x.example/a"}' }))).toBe('WebFetch: https://x.example/a');
	});
	it('shows the text of an input that is not JSON, and the start of one that was cut, marked truncated', () => {
		expect(promptSummary(req('a', { input_json: 'not json' }))).toBe('Bash: not json');
		expect(promptSummary(req('a', { input_json: '{"command":"npm ru', input_truncated: true }))).toBe('Bash: npm ru (truncated)');
		expect(promptSummary(req('a', { input_json: '{"description":"x","file_path":"/w/a\\"b', input_truncated: true, tool_name: 'Write' }))).toBe('Write: /w/a\\"b (truncated)');
		expect(promptSummary(req('a', { input_json: '{"zzz":"abc', input_truncated: true }))).toBe('Bash: {"zzz":"abc (truncated)');
	});
	it('shows the whole input when it is JSON with none of the usual fields', () => {
		expect(promptSummary(req('a', { tool_name: 'mcp__x__y', input_json: '{"zzz":"abc"}' }))).toBe('mcp__x__y: {"zzz":"abc"}');
	});
	it('says the tool alone when there is no input', () => {
		expect(promptSummary(req('a', { input_json: '' }))).toBe('Bash');
	});
	it('cuts a long command to one line', () => {
		const s = promptSummary(req('a', { input_json: JSON.stringify({ command: `echo ${'x'.repeat(300)}\nrm -rf` }) }));
		expect(s.length).toBeLessThan(140);
		expect(s).not.toContain('\n');
		expect(s.endsWith('...')).toBe(true);
	});
});

describe('allowAll', () => {
	it('allows every request in order, each with allow true', async () => {
		const allow = vi.fn().mockResolvedValue(true);
		const r = await allowAll(['a', 'b', 'c'], allow);
		expect(allow.mock.calls).toEqual([['a', { allow: true }], ['b', { allow: true }], ['c', { allow: true }]]);
		expect(r).toEqual({ allowed: ['a', 'b', 'c'], skipped: [], failed: [] });
	});

	it('skips a request that is no longer pending (409 or 404) and carries on', async () => {
		const allow = vi.fn(async (id: string) => {
			if (id === 'b') throw new ApiError(409, 'POST x');
			if (id === 'c') throw new ApiError(404, 'POST x');
			return true;
		});
		const r = await allowAll(['a', 'b', 'c', 'd'], allow);
		expect(r).toEqual({ allowed: ['a', 'd'], skipped: ['b', 'c'], failed: [] });
	});

	it('stops at a 403 and reports it and the rest as failed, sending no more', async () => {
		const allow = vi.fn(async (id: string) => {
			if (id === 'b') throw new ApiError(403, 'POST x');
			return true;
		});
		const r = await allowAll(['a', 'b', 'c'], allow);
		expect(allow).toHaveBeenCalledTimes(2);
		expect(r.allowed).toEqual(['a']);
		expect(r.failed.map((f) => f.id)).toEqual(['b', 'c']);
		expect(r.failed[0].reason).toContain('permission');
	});

	it('reports any other failure and carries on', async () => {
		const allow = vi.fn(async (id: string) => {
			if (id === 'a') throw new Error('network');
			return true;
		});
		const r = await allowAll(['a', 'b'], allow);
		expect(r.allowed).toEqual(['b']);
		expect(r.failed.map((f) => f.id)).toEqual(['a']);
	});

	it('does not count a send that returned without sending (false) as allowed', async () => {
		const allow = vi.fn(async (id: string) => id !== 'a');
		const r = await allowAll(['a', 'b'], allow);
		expect(r.allowed).toEqual(['b']);
		expect(r.failed.map((f) => f.id)).toEqual(['a']);
	});

	it('says what happened in a sentence', () => {
		expect(allowAllMessage({ allowed: ['a', 'b'], skipped: [], failed: [] })).toBe('Allowed 2.');
		expect(allowAllMessage({ allowed: ['a'], skipped: ['b'], failed: [] })).toBe('Allowed 1. 1 no longer waiting, skipped.');
		expect(allowAllMessage({ allowed: [], skipped: [], failed: [{ id: 'a', reason: 'No.' }] })).toBe('Allowed 0. 1 not allowed: No.');
	});
});
