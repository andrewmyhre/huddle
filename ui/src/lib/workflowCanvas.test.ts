import { describe, expect, it } from 'vitest';
import { CARD_W, INPUT_Y, STUB, anchorSizes, cardHeight, cardRect, dropRadius, handleReach, outputY, pathHits, pathMid, route, segmentHits, type Point, type Rect } from './workflowCanvas';

// The route of a link (IMM-3042): out of an output eastward, into an input from the west, right angles only, and
// around the cards rather than through them.

const step = { answers: [{ id: 'a', label: 'done' }] } as never;
const place = (at: Point): { rect: Rect; out: Point; inp: Point } => ({ rect: cardRect(step, at, 0), out: { x: at.x + CARD_W, y: at.y + outputY(0) }, inp: { x: at.x, y: at.y + INPUT_Y } });
const axisAligned = (pts: Point[]) => pts.every((p, i) => i === 0 || p.x === pts[i - 1].x || p.y === pts[i - 1].y);

describe('route', () => {
	it('goes east out of the output and in from the west, bending at right angles only', () => {
		const src = place({ x: 100, y: 100 });
		const tgt = place({ x: 700, y: 300 });
		const pts = route(src.out, tgt.inp, [src.rect, tgt.rect]);
		expect(pts[0]).toEqual(src.out);
		expect(pts[pts.length - 1]).toEqual(tgt.inp);
		expect(pts[1].y).toBe(src.out.y);
		expect(pts[1].x).toBeGreaterThan(src.out.x);
		expect(pts[pts.length - 2].y).toBe(tgt.inp.y);
		expect(pts[pts.length - 2].x).toBeLessThan(tgt.inp.x);
		expect(axisAligned(pts)).toBe(true);
		expect(pathHits(pts, [src.rect, tgt.rect])).toBe(false);
	});

	it('never passes through either card when the target is to the left of the source', () => {
		const src = place({ x: 700, y: 100 });
		const tgt = place({ x: 100, y: 100 });
		const obstacles = [src.rect, tgt.rect];
		// Control: the straight Z a naive route would take does run through both cards.
		const mx = (src.out.x + tgt.inp.x) / 2;
		expect(pathHits([src.out, { x: mx, y: src.out.y }, { x: mx, y: tgt.inp.y }, tgt.inp], obstacles)).toBe(true);
		const pts = route(src.out, tgt.inp, obstacles);
		expect(pathHits(pts, obstacles)).toBe(false);
		// East out of the output, around above or below, in from the west.
		expect(pts[1]).toEqual({ x: src.out.x + STUB, y: src.out.y });
		expect(pts[pts.length - 2]).toEqual({ x: tgt.inp.x - STUB, y: tgt.inp.y });
		const around = pts.slice(2, -2).map((p) => p.y);
		expect(around.length).toBeGreaterThan(0);
		const lane = around[0];
		expect(lane < tgt.rect.y || lane > tgt.rect.y + tgt.rect.h).toBe(true);
		expect(lane < src.rect.y || lane > src.rect.y + src.rect.h).toBe(true);
		expect(axisAligned(pts)).toBe(true);
	});

	it('goes around a card that stands in the gap between the two', () => {
		const src = place({ x: 100, y: 100 });
		const tgt = place({ x: 1100, y: 100 });
		const mid = cardRect(step, { x: 550, y: 60 }, 0);
		const obstacles = [src.rect, tgt.rect, mid];
		const pts = route(src.out, tgt.inp, obstacles);
		expect(pathHits(pts, obstacles)).toBe(false);
		expect(pts.length).toBeGreaterThan(4);
	});

	it('takes the short Z when nothing is in the way, with its vertical inside the gap', () => {
		const src = place({ x: 100, y: 100 });
		const tgt = place({ x: 700, y: 400 });
		const pts = route(src.out, tgt.inp, [src.rect, tgt.rect]);
		expect(pts.length).toBe(4);
		expect(pts[1].x).toBeGreaterThan(src.rect.x + CARD_W);
		expect(pts[1].x).toBeLessThan(tgt.rect.x);
	});

	it('draws a line even when every route is blocked, by taking the shortest', () => {
		const a = { x: 0, y: 0 };
		const b = { x: 10, y: 0 };
		const pts = route(a, b, [{ x: -1000, y: -1000, w: 3000, h: 2000 }]);
		expect(pts[0]).toEqual(a);
		expect(pts[pts.length - 1]).toEqual(b);
	});
});

describe('geometry', () => {
	it('segmentHits counts the open inside only: touching an edge is clear', () => {
		const r = { x: 10, y: 10, w: 10, h: 10 };
		expect(segmentHits({ x: 0, y: 15 }, { x: 30, y: 15 }, r)).toBe(true);
		expect(segmentHits({ x: 0, y: 10 }, { x: 30, y: 10 }, r)).toBe(false);
		expect(segmentHits({ x: 20, y: 0 }, { x: 20, y: 30 }, r)).toBe(false);
	});

	it('pathMid is half way along the path', () => {
		expect(pathMid([{ x: 0, y: 0 }, { x: 10, y: 0 }, { x: 10, y: 30 }])).toEqual({ x: 10, y: 10 });
	});

	it('cardRect uses the card height', () => {
		expect(cardRect(step, { x: 1, y: 2 }, 1).h).toBe(cardHeight(step, 1));
	});
});

describe('the reach of a handle', () => {
	it('is 44 screen pixels across at any zoom and never under 44 world pixels', () => {
		expect(handleReach(1)).toBe(44);
		expect(handleReach(2)).toBe(44);
		expect(handleReach(0.5)).toBe(88);
		expect(dropRadius(1)).toBe(44);
		expect(dropRadius(0.5)).toBe(88);
	});

	it('shrinks the source handle on a short link so it cannot steal the target', () => {
		expect(anchorSizes(200, 1)).toEqual({ source: 44, target: 44 });
		const short = anchorSizes(30, 1);
		expect(short.target).toBe(44);
		// The two boxes touch and no more: the gap is half of each.
		expect(30 - short.source / 2 - short.target / 2).toBe(0);
		expect(short.source).toBeLessThan(44);
		expect(anchorSizes(5, 1).source).toBe(0);
	});
});
