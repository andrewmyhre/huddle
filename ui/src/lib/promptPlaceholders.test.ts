import { describe, expect, it } from 'vitest';
import { applySuggestion, filterSuggestions, findOpenPlaceholder, placeholderNames, unknownPlaceholders, type PromptSuggestion } from './promptPlaceholders';

const list: PromptSuggestion[] = [
	{ name: 'issue', label: 'Issue id' },
	{ name: 'branch', label: 'Branch name' },
	{ name: 'tissue_note', label: 'Note' }
];

describe('findOpenPlaceholder', () => {
	it('finds a bare {{ before the caret', () => {
		expect(findOpenPlaceholder('Fix {{', 6)).toEqual({ start: 4, end: 6, filter: '' });
	});
	it('reads the typed filter and skips leading spaces', () => {
		expect(findOpenPlaceholder('a {{is', 6)).toEqual({ start: 2, end: 6, filter: 'is' });
		expect(findOpenPlaceholder('a {{  is', 8)?.filter).toBe('is');
	});
	it('takes an existing }} after the caret into the span', () => {
		expect(findOpenPlaceholder('x {{}} y', 4)).toEqual({ start: 2, end: 6, filter: '' });
		expect(findOpenPlaceholder('x {{is }} y', 6)).toEqual({ start: 2, end: 9, filter: 'is' });
	});
	it('takes a lone } after the caret, as an auto-closing editor leaves', () => {
		expect(findOpenPlaceholder('x {{}', 4)?.end).toBe(5);
	});
	it('takes the rest of a name and its }} when the caret is inside a placeholder', () => {
		expect(findOpenPlaceholder('a {{na}} b', 6)).toEqual({ start: 2, end: 8, filter: 'na' });
		expect(findOpenPlaceholder('a {{name}} b', 6)).toEqual({ start: 2, end: 10, filter: 'na' });
		expect(findOpenPlaceholder('{{ foo }}', 2)).toEqual({ start: 0, end: 9, filter: '' });
	});
	it('does not swallow a name that has no }} after it', () => {
		expect(findOpenPlaceholder('{{ foo bar', 2)?.end).toBe(2);
	});
	it('leaves text after the caret alone', () => {
		expect(findOpenPlaceholder('x {{ rest', 4)?.end).toBe(4);
	});
	it('is closed once the placeholder was closed before the caret', () => {
		expect(findOpenPlaceholder('{{issue}} and', 13)).toBeNull();
		expect(findOpenPlaceholder('{{issue}', 8)).toBeNull();
	});
	it('is closed by a newline', () => {
		expect(findOpenPlaceholder('{{is\nsue', 8)).toBeNull();
	});
	it('uses the nearest {{ when an earlier one is closed', () => {
		expect(findOpenPlaceholder('{{a}} then {{b', 14)).toEqual({ start: 11, end: 14, filter: 'b' });
	});
	it('does nothing for a single brace, a caret inside the pair, or a bad caret', () => {
		expect(findOpenPlaceholder('a {', 3)).toBeNull();
		expect(findOpenPlaceholder('{{', 1)).toBeNull();
		expect(findOpenPlaceholder('', 0)).toBeNull();
		expect(findOpenPlaceholder('ab', 5)).toBeNull();
	});
	it('opens at the last two braces of three', () => {
		expect(findOpenPlaceholder('{{{', 3)?.start).toBe(1);
	});
});

describe('applySuggestion', () => {
	it('replaces the typed span with {{name}} and puts the caret after it', () => {
		const text = 'Fix {{is more';
		expect(applySuggestion(text, findOpenPlaceholder(text, 8)!, 'issue')).toEqual({ text: 'Fix {{issue}} more', caret: 13 });
	});
	it('does not duplicate an existing }}', () => {
		const text = 'a {{is}} b';
		expect(applySuggestion(text, findOpenPlaceholder(text, 6)!, 'issue')).toEqual({ text: 'a {{issue}} b', caret: 11 });
	});
	it('replaces a whole placeholder the caret was inside', () => {
		const text = 'a {{name}} b';
		expect(applySuggestion(text, findOpenPlaceholder(text, 6)!, 'issue')).toEqual({ text: 'a {{issue}} b', caret: 11 });
	});
	it('inserts into an empty {{', () => {
		expect(applySuggestion('{{', findOpenPlaceholder('{{', 2)!, 'x')).toEqual({ text: '{{x}}', caret: 5 });
	});
});

describe('filterSuggestions', () => {
	it('returns everything for a blank filter', () => {
		expect(filterSuggestions(list, '  ')).toEqual(list);
	});
	it('lists name prefixes first, then names or labels containing it', () => {
		expect(filterSuggestions(list, 'is').map((s) => s.name)).toEqual(['issue', 'tissue_note']);
		expect(filterSuggestions(list, 'NAME').map((s) => s.name)).toEqual(['branch']);
	});
	it('returns nothing when nothing matches', () => {
		expect(filterSuggestions(list, 'zzz')).toEqual([]);
	});
});

describe('placeholders', () => {
	it('finds names the way the server does, once each', () => {
		expect(placeholderNames('{{a}} {{ b_1 }} {{a}} {{A}} {{1x}} {{steps.x.y}} {{ }}')).toEqual(['a', 'b_1']);
	});
	it('reports the names that are not known', () => {
		expect(unknownPlaceholders('{{issue}} {{nope}} {{nope}}', ['issue'])).toEqual(['nope']);
		expect(unknownPlaceholders('plain', [])).toEqual([]);
	});
});
