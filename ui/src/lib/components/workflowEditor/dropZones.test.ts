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
	into: [],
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

	it('drops into an empty for-each body, with some reach around it', () => {
		const s: Snapshot = { ...snap, into: [{ rowId: 'fe', box: { left: 120, right: 320, top: 400, bottom: 460 } }] };
		expect(targetAt(s, 200, 430)).toEqual({ kind: 'into', rowId: 'fe' });
		expect(targetAt(s, 200, 390)).toEqual({ kind: 'into', rowId: 'fe' });
	});

	it('is the same answer for the same point, whatever the preview shows (it reads only the snapshot)', () => {
		const a = targetAt(snap, 300, 190);
		for (let i = 0; i < 5; i++) expect(targetAt(snap, 300, 190)).toEqual(a);
	});
});
