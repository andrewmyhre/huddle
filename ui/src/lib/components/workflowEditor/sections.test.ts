import { describe, it, expect } from 'vitest';
import { moveRow, moveStep, type Flow } from './flow';
import { sectionKey, searchFlow, stepKey } from './search';
import { startKey } from './serverFlow';
import { addProblem, addSection, bandAt, bandsOf, fromServerSections, INITIAL_KEY, MAX_SECTIONS, placedRow, settleMove, shownBands, moveSection, removeSection, sameSections, settleSections, toServerSections, updateSection, type SectionDraft } from './sections';

const step = (id: string) => ({ id, title: id, prompt: '', outcomes: [] });
const flow = (...ids: string[]): Flow => ({ rows: ids.map((id) => ({ id: `row-${id}`, steps: [step(id)] })) });
const sec = (key: string, first: string, extra: Partial<SectionDraft> = {}): SectionDraft => ({ key, name: key, color: 'blue', first, ...extra });

describe('sections model (IMM-3259)', () => {
	it('places each section at the row of its step, in row order, one per row', () => {
		const f = flow('a', 'b', 'c');
		const bands = bandsOf(f, [sec('two', 'c'), sec('one', 'a'), sec('dup', 'a'), sec('gone', 'zzz')]);
		expect(bands.map((b) => [b.section.key, b.rowId, b.index])).toEqual([['one', 'row-a', 0], ['two', 'row-c', 2]]);
		expect(bandAt(bands, 1)?.section.key).toBe('one');
		expect(bandAt(bandsOf(f, [sec('x', 'b')]), 0)).toBeNull();
	});

	it('adds a section with the next default name and the next palette colour, or none where one starts', () => {
		const f = flow('a', 'b', 'c');
		const first = addSection(f, [], 'row-b');
		expect(first.map((s) => [s.name, s.color, s.first])).toEqual([['Section 2', 'blue', 'b']]);
		const second = addSection(f, first, 'row-c');
		expect(second.map((s) => [s.name, s.color])).toEqual([['Section 2', 'blue'], ['Section 3', 'green']]);
		expect(addSection(f, second, 'row-c')).toBe(second);
		expect(addProblem(f, second, 'row-c')).toBe('A section already starts here.');
		// The first row's section names the default, so it is the first.
		expect(addSection(f, [], 'row-a')[0].name).toBe('Section 1');
		const many = Array.from({ length: MAX_SECTIONS }, (_, i) => sec(`s${i}`, 'a'));
		expect(addProblem(f, many, 'row-b')).toContain('at most 50');
	});

	it('shows an initial section above the first, only once there is a section', () => {
		const f = flow('a', 'b', 'c');
		expect(shownBands(f, [])).toEqual([]);
		expect(shownBands(f, [sec('x', 'a')]).map((b) => b.section.key)).toEqual(['x']);
		const shown = shownBands(f, [sec('x', 'b')]);
		expect(shown.map((b) => [b.section.key, b.section.name, b.index])).toEqual([[INITIAL_KEY, 'Section 1', 0], ['x', 'x', 1]]);
		// Its default name is the lowest one no section has.
		expect(shownBands(f, [sec('x', 'b', { name: 'Section 1' })])[0].section.name).toBe('Section 2');
	});

	it('names a new section by the sections shown after it, then the lowest free name', () => {
		const f = flow('a', 'b', 'c', 'd');
		// Initial section named (a real section at the top), then another: "Section 2".
		expect(addSection(f, [sec('i', 'a', { name: 'Intro' })], 'row-c').at(-1)?.name).toBe('Section 2');
		// None, then one below the top: the initial one is shown too, so "Section 2".
		expect(addSection(f, [], 'row-c')[0].name).toBe('Section 2');
		// Taken names are skipped.
		expect(addSection(f, [sec('i', 'a', { name: 'Section 2' })], 'row-c').at(-1)?.name).toBe('Section 3');
		// Two shown with the initial one: the next is the third.
		expect(addSection(f, [sec('x', 'b', { name: 'Section 2' })], 'row-d').at(-1)?.name).toBe('Section 3');
	});

	it('renames, recolours, moves and removes; a blank name or a colour outside the palette is not taken', () => {
		const f = flow('a', 'b', 'c');
		const list = [sec('one', 'a'), sec('two', 'c')];
		expect(updateSection(list, 'one', { name: '  Gather data ' })[0].name).toBe('Gather data');
		expect(updateSection(list, 'one', { name: '   ' })).toBe(list);
		expect(updateSection(list, 'one', { name: 'x'.repeat(61) })).toBe(list);
		expect(updateSection(list, 'one', { color: 'teal' })[0].color).toBe('teal');
		expect(updateSection(list, 'one', { color: 'chartreuse' })).toBe(list);
		expect(moveSection(f, list, 'two', 'row-b')[1].first).toBe('b');
		expect(moveSection(f, list, 'two', 'row-a')).toBe(list);
		expect(removeSection(list, 'one').map((s) => s.key)).toEqual(['two']);
	});

	it('follows the server rule when a first step leaves the top level: next row, else dropped', () => {
		const list = [sec('one', 'a'), sec('two', 'b')];
		// The first step goes: it moves to the next row, unless that already starts a section, which drops it.
		expect(settleSections(list, flow('a', 'b', 'c'), flow('b', 'c')).map((s) => [s.key, s.first])).toEqual([['two', 'b']]);
		expect(settleSections([sec('one', 'a')], flow('a', 'b', 'c'), flow('b', 'c')).map((s) => [s.key, s.first])).toEqual([['one', 'b']]);
		// The last step goes: nothing follows, so the section is dropped.
		expect(settleSections([sec('one', 'c')], flow('a', 'b', 'c'), flow('a', 'b'))).toEqual([]);
		// Nothing left the top level: unchanged.
		const same = flow('a', 'b');
		expect(settleSections(list, same, { rows: [...same.rows].reverse() })).toBe(list);
	});

	it('maps to the server by step id in row order, sends ids only for known sections, and waits for steps not saved yet', () => {
		const f = flow('a', 'b', 'c');
		const ids = new Map([['a', 'A'], ['b', 'B']]);
		const out = toServerSections(f, [sec('two', 'c'), sec('one', 'a', { id: 'S1' }), sec('old', 'b', { id: 'S9' })], ids, new Set(['S1']));
		expect(out.list).toEqual([{ id: 'S1', name: 'one', color: 'blue', first_step_id: 'A' }, { name: 'old', color: 'blue', first_step_id: 'B' }]);
		expect(out.keys).toEqual(['one', 'old']);
		expect(out.complete).toBe(false);
		expect(sameSections(out.list.slice(0, 1), [{ id: 'S1', name: 'one', color: 'blue', first_step_id: 'A' }])).toBe(true);
		expect(sameSections(out.list, [])).toBe(false);
	});

	it('reads the sections back by editor key, a hidden start included', () => {
		const ids = new Map([['a', 'A'], [startKey('row-p'), 'P']]);
		expect(fromServerSections([{ id: 'S1', name: 'Gather', color: 'teal', first_step_id: 'A' }, { id: 'S2', name: 'Fan out', color: 'pink', first_step_id: 'P' }], ids).map((s) => [s.key, s.first])).toEqual([['S1', 'a'], ['S2', startKey('row-p')]]);
		expect(fromServerSections(null, ids)).toEqual([]);
	});

	it('starts a section at the step\'s own key when a server step has a plain and a hidden editor key, in either order', () => {
		const list = [{ id: 'S1', name: 'Gather', color: 'teal', first_step_id: 'P' }];
		const hiddenFirst = new Map([[startKey('row-p'), 'P'], ['p', 'P']]);
		const plainFirst = new Map([['p', 'P'], [startKey('row-p'), 'P']]);
		expect(fromServerSections(list, hiddenFirst)[0].first).toBe('p');
		expect(fromServerSections(list, plainFirst)[0].first).toBe('p');
		// Only a hidden key: that one.
		expect(fromServerSections(list, new Map([[startKey('row-p'), 'P']]))[0].first).toBe(startKey('row-p'));
	});

	it('is found by the search, by name, before its first row', () => {
		const f = flow('a', 'b');
		f.rows[0].steps[0].title = 'Fetch';
		f.rows[1].steps[0].title = 'Gather more';
		const list = [sec('one', 'b', { name: 'Gather data' })];
		expect(searchFlow(f, 'gather', undefined, list)).toEqual([sectionKey('one'), stepKey('b')]);
		expect(searchFlow(f, 'gather')).toEqual([stepKey('b')]);
	});
});

describe('sections follow a drop by position (IMM-3277)', () => {
	// a, b | c, d | e: "one" at a, "two" at c, "three" at e.
	const f = flow('a', 'b', 'c', 'd', 'e');
	const list = [sec('one', 'a'), sec('two', 'c'), sec('three', 'e')];
	const firsts = (l: SectionDraft[]) => l.map((s) => [s.key, s.first]);
	const dropStep = (id: string, before: string | null, section?: string) => {
		const target = { kind: 'row' as const, before, ...(section ? { section } : {}) };
		const next = moveStep(f, id, target);
		return settleMove(list, f, next, placedRow(next, id), section);
	};

	it('joins the section above when dropped above a section\'s first row, and that section when dropped below its label', () => {
		expect(firsts(dropStep('a', 'row-c'))).toEqual([['one', 'b'], ['two', 'c'], ['three', 'e']]);
		expect(firsts(dropStep('b', 'row-c', 'two'))).toEqual([['one', 'a'], ['two', 'b'], ['three', 'e']]);
	});

	it('starts a section at its next row when its first row moves away, and removes one left with no rows', () => {
		expect(firsts(dropStep('c', 'row-e'))).toEqual([['one', 'a'], ['two', 'd'], ['three', 'e']]);
		const lone = flow('a', 'b', 'c');
		const sections = [sec('one', 'a'), sec('two', 'c')];
		const next = moveStep(lone, 'c', { kind: 'row', before: 'row-b' });
		expect(firsts(settleMove(sections, lone, next, placedRow(next, 'c')))).toEqual([['one', 'a']]);
	});

	it('takes the first and last place of a section, and of the flow', () => {
		expect(firsts(dropStep('e', 'row-c', 'two'))).toEqual([['one', 'a'], ['two', 'e']]);
		expect(firsts(dropStep('a', null))).toEqual([['one', 'b'], ['two', 'c'], ['three', 'e']]);
		expect(firsts(dropStep('b', 'row-a'))).toEqual([['one', 'b'], ['two', 'c'], ['three', 'e']]);
	});

	it('moves a whole row between sections the same way', () => {
		const next = moveRow(f, 'row-d', { kind: 'row', before: 'row-e', section: 'three' });
		expect(firsts(settleMove(list, f, next, 'row-d', 'three'))).toEqual([['one', 'a'], ['two', 'c'], ['three', 'd']]);
	});

	it('does not send a step that left a vanished section back: it stays where it is dropped', () => {
		// "two" holds only c; c is dropped into a group beside a (section one): two goes.
		const g = flow('a', 'c', 'e');
		const sections = [sec('one', 'a'), sec('two', 'c'), sec('three', 'e')];
		const grouped = moveStep(g, 'c', { kind: 'beside', stepId: 'a', side: 'after' });
		const afterGroup = settleMove(sections, g, grouped, null);
		expect(firsts(afterGroup)).toEqual([['one', 'a'], ['three', 'e']]);
		// Dragged out again, below "three"'s label: it joins three, and no "two" comes back.
		const out = moveStep(grouped, 'c', { kind: 'row', before: null });
		expect(firsts(settleMove(afterGroup, grouped, out, placedRow(out, 'c')))).toEqual([['one', 'a'], ['three', 'e']]);
		const into = moveStep(grouped, 'c', { kind: 'row', before: 'row-' + 'e', section: 'three' });
		expect(firsts(settleMove(afterGroup, grouped, into, placedRow(into, 'c'), 'three'))).toEqual([['one', 'a'], ['three', 'c']]);
	});

	it('keeps the sections when nothing moves, and when there are none', () => {
		expect(settleMove(list, f, f, null)).toBe(list);
		expect(settleMove([], f, moveStep(f, 'a', { kind: 'row', before: null }), 'x')).toEqual([]);
		const back = moveStep(f, 'c', { kind: 'row', before: 'row-d' });
		expect(settleMove(list, f, back, placedRow(back, 'c'))).toBe(list);
	});

	it('moves a step out of a for-each body into a section by its hint, and a for-each row that starts a section up into the one above', () => {
		const fe = { id: 'row-fe', steps: [], forEach: { stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-x', steps: [step('x')] }] } };
		const g: Flow = { rows: [{ id: 'row-a', steps: [step('a')] }, fe, { id: 'row-c', steps: [step('c')] }, { id: 'row-d', steps: [step('d')] }] };
		const sections = [sec('one', 'a'), sec('two', 'c')];
		const out = (hint: string) => {
			const next = moveStep(g, 'x', { kind: 'row', before: 'row-d', section: hint });
			return firsts(settleMove(sections, g, next, placedRow(next, 'x'), hint));
		};
		// x lands between c and d, in the section named, whichever its place by order.
		expect(out('two')).toEqual([['one', 'a'], ['two', 'c']]);
		const above = moveStep(g, 'x', { kind: 'row', before: 'row-c', section: 'one' });
		expect(firsts(settleMove(sections, g, above, placedRow(above, 'x'), 'one'))).toEqual([['one', 'a'], ['two', 'c']]);
		const below = moveStep(g, 'x', { kind: 'row', before: 'row-c', section: 'two' });
		expect(firsts(settleMove(sections, g, below, placedRow(below, 'x'), 'two'))).toEqual([['one', 'a'], ['two', 'x']]);
		// A for-each that starts "two", dropped back just above itself with "one" as the section: it joins one, and two starts at the next row, c.
		const starts = [sec('one', 'a'), sec('two', 'row-fe')];
		const same = moveRow(g, 'row-fe', { kind: 'row', before: 'row-c', section: 'one' });
		expect(firsts(settleMove(starts, g, same, 'row-fe', 'one'))).toEqual([['one', 'a'], ['two', 'c']]);
	});

	it('moves a parallel group that starts the flow, and its first row, between sections', () => {
		const group = { id: 'row-g', mode: 'parallel' as const, steps: [step('p'), step('q')] };
		const g: Flow = { rows: [group, { id: 'row-b', steps: [step('b')] }, { id: 'row-c', steps: [step('c')] }] };
		const sections = [sec('one', startKey('row-g')), sec('two', 'c')];
		// The group (one's first row) goes into "two" below its label: one starts at b, two at the group.
		const into = moveRow(g, 'row-g', { kind: 'row', before: 'row-c', section: 'two' });
		expect(firsts(settleMove(sections, g, into, 'row-g', 'two'))).toEqual([['one', 'b'], ['two', 'p']]);
		// A step taken out of the group to the end of "one" (above two's label) leaves the group where it is.
		const out = moveStep(g, 'p', { kind: 'row', before: 'row-c', section: 'one' });
		expect(firsts(settleMove(sections, g, out, placedRow(out, 'p'), 'one'))).toEqual([['one', startKey('row-g')], ['two', 'c']]);
	});

	it('puts a step dropped at the very top in the unnamed top, or the first section when it starts there', () => {
		const withInitial = [sec('two', 'c')];
		const next = moveStep(f, 'd', { kind: 'row', before: 'row-a' });
		expect(firsts(settleMove(withInitial, f, next, placedRow(next, 'd')))).toEqual([['two', 'c']]);
		const second = moveStep(f, 'd', { kind: 'row', before: 'row-c', section: INITIAL_KEY });
		expect(firsts(settleMove(withInitial, f, second, 'row-d', INITIAL_KEY))).toEqual([['two', 'c']]);
		const top = moveStep(f, 'd', { kind: 'row', before: 'row-a' });
		expect(firsts(settleMove(list, f, top, placedRow(top, 'd')))).toEqual([['one', 'd'], ['two', 'c'], ['three', 'e']]);
	});
});
