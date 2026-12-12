import { describe, it, expect } from 'vitest';
import { inputMapProblem, keepMap, mappingRows, mappingWarnings, mapValueProblem, removeMapKey, setMapValue, unmappedRequired } from './inputMap';
import { bodyValues } from './prompts';
import { addForEach, addStep, updateStep, type Flow } from './flow';

// IMM-3227: the input mapping's rules, as the server's cleanInputMap and its missing_input and undeclared_input warnings.

const inputs = [
	{ name: 'issue', label: 'Issue', required: true },
	{ name: 'note', label: 'Note', required: false }
];

describe('input mapping (IMM-3227)', () => {
	it('lists the declared inputs in order, then leftovers', () => {
		expect(mappingRows({ old: 'x', issue: '{{item}}' }, inputs)).toEqual([
			{ name: 'issue', label: 'Issue', required: true, declared: true, value: '{{item}}' },
			{ name: 'note', label: 'Note', required: false, declared: true, value: '' },
			{ name: 'old', label: 'old', required: false, declared: false, value: 'x' }
		]);
	});

	it('counts a required input of only spaces as unmapped, as the server does', () => {
		expect(unmappedRequired({ issue: '  ' }, inputs)).toEqual(['issue']);
		expect(unmappedRequired({ issue: 'x' }, inputs)).toEqual([]);
	});

	it('warns in the server’s words', () => {
		expect(mappingWarnings('Call', 'Fix', { old: 'x' }, inputs)).toEqual(['step "Call" does not map the required input "issue" of "Fix"', 'step "Call" maps the input "old", which "Fix" does not declare']);
	});

	it('takes a blank value out, and refuses a 21st key', () => {
		expect(setMapValue({ a: 'x' }, 'a', '')).toEqual({});
		const m = { a: 'x' };
		expect(setMapValue(m, 'b', '')).toBe(m);
		expect(setMapValue(m, 'a', 'x')).toBe(m);
		const full = Object.fromEntries(Array.from({ length: 20 }, (_, i) => [`k${i}`, 'x']));
		expect(setMapValue(full, 'k21', 'x')).toBeNull();
		expect(setMapValue(full, 'k0', 'y')).toMatchObject({ k0: 'y' });
		expect(removeMapKey({ a: 'x', b: 'y' }, 'a')).toEqual({ b: 'y' });
	});

	it('checks a value as the server does', () => {
		expect(mapValueProblem('{{item.title}} and {{steps.a.output.x}}')).toBe('');
		expect(mapValueProblem('x'.repeat(2000))).toBe('');
		expect(mapValueProblem('x'.repeat(2001))).toBe('is over 2000 characters. Shorten it');
		expect(mapValueProblem('a\u0000')).toBe("can't contain a NUL character. Remove it");
		expect(mapValueProblem('{{')).toContain('never closed');
		expect(inputMapProblem('S', { b: '{{', a: '{{x' })).toBe('The input a of “S” has a {{ that is never closed. Close it with }} to save.');
	});

	it('refuses a key that is not an input name, as the server does', () => {
		const why = (k: string) => inputMapProblem('S', { [k]: 'x' });
		expect(why('issue_2')).toBeNull();
		expect(why('a'.repeat(40))).toBeNull();
		for (const bad of ['Issue', '2issue', '_issue', 'is-sue', 'is sue', '', 'a'.repeat(41)]) expect(why(bad)).toContain('which is not an input name');
		// In sorted key order, as the server checks: a bad key before a bad value.
		expect(inputMapProblem('S', { b: '{{', A: 'x' })).toBe('“S” maps A, which is not an input name (a lowercase letter, then lowercase letters, digits or underscores, at most 40 characters). Remove it to save.');
	});

	it('keeps a mapping through a new pick, its own values winning, the start left out at the cap', () => {
		expect(keepMap({ item: '{{item}}' }, { issue: 'x' })).toEqual({ item: '{{item}}', issue: 'x' });
		expect(keepMap({ item: '{{item}}' }, { item: 'mine' })).toEqual({ item: 'mine' });
		const full = Object.fromEntries(Array.from({ length: 20 }, (_, i) => [`k${i}`, 'x']));
		expect(keepMap({ item: '{{item}}' }, full)).toEqual(full);
	});

	it('offers a call-form for-each’s mapping the item and the steps before the for-each', () => {
		let f: Flow = { rows: [{ id: 'row-1', steps: [{ id: 'q', title: 'Find', prompt: '', outcomes: [{ id: 'o', label: null, fields: [{ id: 'f', label: 'Issues', type: 'text', list: true }] }] }] }] };
		f = addForEach(f, 'q', 'f');
		f = addStep(f, null);
		const after = f.rows.at(-1)!.steps[0].id;
		f = updateStep(f, after, { title: 'After' });
		const fe = f.rows.find((r) => r.forEach)!;
		const paths = bodyValues(f, fe.id, [{ id: 'i', name: 'topic', label: 'Topic', required: false, description: '' }]).map((v) => v.path);
		expect(paths).toContain('topic');
		expect(paths).toContain('item');
		expect(paths).toContain('item_index');
		expect(paths.some((p) => p.startsWith('steps.find.'))).toBe(true);
		expect(paths.some((p) => p.startsWith('steps.after.'))).toBe(false);
		expect(bodyValues(f, 'row-1', [])).toEqual([]);
	});
});
