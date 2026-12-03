import { describe, expect, it } from 'vitest';
import { keepUnchanged, same } from './keepUnchanged';

describe('keepUnchanged (IMM-2823)', () => {
	it('hands back the shown object for a row equal in value, and the new one for a changed or new row', () => {
		const shown = new Map<string, { key: string; detail: string; tool?: { name: string } }>();
		const first = [{ key: 'a', detail: 'x', tool: { name: 'Bash' } }, { key: 'b', detail: 'y' }];
		expect(keepUnchanged(shown, first)).toEqual(first);
		const again = [{ key: 'a', detail: 'x', tool: { name: 'Bash' } }, { key: 'b', detail: 'changed' }, { key: 'c', detail: 'z' }];
		const out = keepUnchanged(shown, again);
		expect(out[0]).toBe(first[0]);
		expect(out[1]).toBe(again[1]);
		expect(out[2]).toBe(again[2]);
		expect(out.map((x) => x.detail)).toEqual(['x', 'changed', 'z']);
	});

	it('forgets rows no longer shown', () => {
		const shown = new Map<string, { key: string }>();
		keepUnchanged(shown, [{ key: 'a' }, { key: 'b' }]);
		keepUnchanged(shown, [{ key: 'b' }]);
		expect([...shown.keys()]).toEqual(['b']);
	});

	it('compares nested values, arrays and missing fields', () => {
		expect(same({ a: [1, { b: 2 }] }, { a: [1, { b: 2 }] }, 0)).toBe(true);
		expect(same({ a: [1, { b: 2 }] }, { a: [1, { b: 3 }] }, 0)).toBe(false);
		expect(same({ a: [1] }, { a: [1, 2] }, 0)).toBe(false);
		expect(same({ a: 1 }, { a: 1, b: undefined }, 0)).toBe(false);
		expect(same({ a: undefined }, { b: undefined }, 0)).toBe(false);
		expect(same([1], { 0: 1 }, 0)).toBe(false);
		expect(same(null, {}, 0)).toBe(false);
	});
});
