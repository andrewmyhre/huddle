import { describe, it, expect } from 'vitest';
import { panelLeft, panelOffset, within } from './panelPosition';

describe('field hover panel position (IMM-3270)', () => {
	it('centres the panel on a wide step', () => {
		expect(panelLeft(200, { left: 0, right: 600 })).toBe(200);
	});

	it('keeps a panel as wide as the step inside it, a margin from each edge, or at the left when wider', () => {
		expect(panelLeft(292, { left: 0, right: 300 })).toBe(4);
		expect(panelLeft(400, { left: 10, right: 300 })).toBe(14);
	});

	it('never lets the right edge pass the step when the panel fits', () => {
		for (const [w, l, r] of [[120, 50, 260], [250, 0, 300], [170, 300, 480]]) {
			const left = panelLeft(w, { left: l, right: r });
			expect(left + w).toBeLessThanOrEqual(r - 4);
			expect(left).toBeGreaterThanOrEqual(l + 4);
		}
	});

	it('cuts the step to the visible width', () => {
		expect(within({ left: -100, right: 500 }, { left: 0, right: 390 })).toEqual({ left: 0, right: 390 });
		expect(within({ left: 500, right: 600 }, { left: 0, right: 390 })).toEqual({ left: 500, right: 500 });
	});

	it('is an offset from the field row, which may sit left or right of the step centre', () => {
		// step 0-600, panel 200 wide: left edge at 200; a row at x=330 puts it 130 to the row's left.
		expect(panelOffset(330, 200, { left: 0, right: 600 }, { left: 0, right: 1000 })).toBe(-130);
		// the same step on a 390px screen: kept on the screen.
		expect(panelOffset(20, 380, { left: 0, right: 600 }, { left: 0, right: 390 })).toBe(-15);
	});
});
