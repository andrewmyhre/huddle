import { describe, expect, it } from 'vitest';
import { EDGE_ZONE, MAX_SPEED, edgeSpeed } from './autoscroll';

describe('edgeSpeed (IMM-3272)', () => {
	it('is 0 away from the edges', () => {
		expect(edgeSpeed(300, 0, 600)).toBe(0);
		expect(edgeSpeed(EDGE_ZONE, 0, 600)).toBe(0);
		expect(edgeSpeed(600 - EDGE_ZONE, 0, 600)).toBe(0);
	});

	it('scrolls up near the top and down near the bottom', () => {
		expect(edgeSpeed(10, 0, 600)).toBeLessThan(0);
		expect(edgeSpeed(590, 0, 600)).toBeGreaterThan(0);
	});

	it('is faster the closer to the edge, and caps at the maximum at or past it', () => {
		expect(edgeSpeed(10, 0, 600)).toBeLessThan(edgeSpeed(30, 0, 600));
		expect(edgeSpeed(590, 0, 600)).toBeGreaterThan(edgeSpeed(570, 0, 600));
		expect(edgeSpeed(0, 0, 600)).toBe(-MAX_SPEED);
		expect(edgeSpeed(-50, 0, 600)).toBe(-MAX_SPEED);
		expect(edgeSpeed(700, 0, 600)).toBe(MAX_SPEED);
	});

	it('is offset by the box, and 0 for an empty one', () => {
		expect(edgeSpeed(110, 100, 700)).toBeLessThan(0);
		expect(edgeSpeed(400, 100, 700)).toBe(0);
		expect(edgeSpeed(5, 10, 10)).toBe(0);
	});
});
