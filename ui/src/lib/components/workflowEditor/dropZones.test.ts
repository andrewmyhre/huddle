import { describe, it, expect } from 'vitest';
import { targetAt, type Snapshot } from './dropZones';

// A column: row-1 (a, 100 tall at y 0-100), row-2 a group (b at x 0-200, c at x 240-440, y 140-240), row-3 (d, 280-380).
const snap: Snapshot = {
	width: 440,
	cards: [
		{ stepId: 'a', box: { left: 120, right: 320, top: 0, bottom: 100 } },
		{ stepId: 'b', box: { left: 0, right: 200, top: 140, bottom: 240 } },
		{ stepId: 'c', box: { left: 240, right: 440, top: 140, bottom: 240 } },
		{ stepId: 'd', box: { left: 120, right: 320, top: 280, bottom: 380 } }
	],
	rows: [
		{ rowId: 'row-1', centre: 50 },
		{ rowId: 'row-2', centre: 190 },
		{ rowId: 'row-3', centre: 330 }
	]
};

describe('drop zones (IMM-3184)', () => {
	it('is beside a card only level with its middle, on the nearer side, a little past its edge', () => {
		expect(targetAt(snap, 300, 190)).toEqual({ kind: 'beside', stepId: 'c', side: 'before' });
		expect(targetAt(snap, 212, 190)).toEqual({ kind: 'beside', stepId: 'b', side: 'after' });
		expect(targetAt(snap, 230, 190)).toEqual({ kind: 'beside', stepId: 'c', side: 'before' });
		expect(targetAt(snap, 10, 190)).toEqual({ kind: 'beside', stepId: 'b', side: 'before' });
		expect(targetAt(snap, 330, 50)).toEqual({ kind: 'beside', stepId: 'a', side: 'after' });
		expect(targetAt(snap, 390, 50)).toEqual({ kind: 'row', before: 'row-2' });
	});

	it('gives the top and bottom fifth of a card, and the gaps, to "a row of its own" at the nearest place', () => {
		expect(targetAt(snap, 220, 120)).toEqual({ kind: 'row', before: 'row-2' });
		expect(targetAt(snap, 100, 145)).toEqual({ kind: 'row', before: 'row-2' });
		expect(targetAt(snap, 100, 235)).toEqual({ kind: 'row', before: 'row-3' });
		expect(targetAt(snap, 200, 260)).toEqual({ kind: 'row', before: 'row-3' });
		expect(targetAt(snap, 200, 500)).toEqual({ kind: 'row', before: null });
		expect(targetAt(snap, 200, -40)).toEqual({ kind: 'row', before: 'row-1' });
	});

	it('targets nothing far outside the graph', () => {
		expect(targetAt(snap, 600, 190)).toBeNull();
		expect(targetAt(snap, -100, 190)).toBeNull();
	});

	it('is the same answer for the same point, whatever the preview shows (it reads only the snapshot)', () => {
		const a = targetAt(snap, 300, 190);
		for (let i = 0; i < 5; i++) expect(targetAt(snap, 300, 190)).toEqual(a);
	});
});

describe('drop zones in for-each bodies (IMM-3224)', () => {
	// row-1 (a, y 0-100); row-2 a for-each (y 140-700) whose body (y 200-680) holds row-3 (b, 220-320) and row-4, a
	// nested for-each (360-660) whose empty body is y 400-640; row-5 (d, 740-840).
	const nested: Snapshot = {
		width: 600,
		cards: [
			{ stepId: 'a', box: { left: 200, right: 400, top: 0, bottom: 100 } },
			{ stepId: 'b', box: { left: 200, right: 400, top: 220, bottom: 320 } },
			{ stepId: 'd', box: { left: 200, right: 400, top: 740, bottom: 840 } }
		],
		rows: [
			{ rowId: 'row-1', centre: 50 },
			{ rowId: 'row-2', centre: 420 },
			{ rowId: 'row-3', centre: 270, scope: 'row-2' },
			{ rowId: 'row-4', centre: 510, scope: 'row-2' },
			{ rowId: 'row-5', centre: 790 }
		],
		bodies: [
			{ scope: 'row-2', box: { left: 100, right: 500, top: 200, bottom: 680 }, depth: 1 },
			{ scope: 'row-4', box: { left: 150, right: 450, top: 400, bottom: 640 }, depth: 2 }
		]
	};

	it('puts a row in the deepest body under the point, before that body’s next row', () => {
		expect(targetAt(nested, 300, 210)).toEqual({ kind: 'row', before: 'row-3', scope: 'row-2' });
		expect(targetAt(nested, 300, 340)).toEqual({ kind: 'row', before: 'row-4', scope: 'row-2' });
		expect(targetAt(nested, 300, 670)).toEqual({ kind: 'row', before: null, scope: 'row-2' });
		// The nested body is empty: its only place.
		expect(targetAt(nested, 300, 500)).toEqual({ kind: 'row', before: null, scope: 'row-4' });
	});

	it('is beside a body card level with it, and at the top level outside every body', () => {
		expect(targetAt(nested, 410, 270)).toEqual({ kind: 'beside', stepId: 'b', side: 'after' });
		expect(targetAt(nested, 300, 120)).toEqual({ kind: 'row', before: 'row-2' });
		// In the for-each's frame but outside its body: the top level.
		expect(targetAt(nested, 300, 690)).toEqual({ kind: 'row', before: 'row-5' });
		expect(targetAt(nested, 50, 300)).toEqual({ kind: 'row', before: 'row-2' });
	});

	it('offers a dragged container rows only', () => {
		expect(targetAt(nested, 410, 270, true)).toEqual({ kind: 'row', before: 'row-4', scope: 'row-2' });
		expect(targetAt(nested, 330, 50, true)).toEqual({ kind: 'row', before: 'row-2' });
		expect(targetAt(nested, 900, 50, true)).toBeNull();
	});
});

describe('drop zones at a section boundary (IMM-3277)', () => {
	const sectioned: Snapshot = {
		width: 440,
		cards: [],
		rows: [
			{ rowId: 'row-1', centre: 50 },
			{ rowId: 'row-2', centre: 250, section: 'two', labelBottom: 170 }
		]
	};

	it('is in the section above above the label, and in the section below it, below the label', () => {
		expect(targetAt(sectioned, 200, 150)).toEqual({ kind: 'row', before: 'row-2' });
		expect(targetAt(sectioned, 200, 190)).toEqual({ kind: 'row', before: 'row-2', section: 'two' });
	});

	it('is the end of the last section past the last row', () => {
		expect(targetAt(sectioned, 200, 400)).toEqual({ kind: 'row', before: null });
	});
});

