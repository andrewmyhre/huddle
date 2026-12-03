import { describe, it, expect } from 'vitest';
import { anchorBelow } from './anchorBelow';

const rect = (o: Partial<DOMRect>) => ({ left: 0, top: 0, right: 0, bottom: 0, width: 0, height: 0, x: 0, y: 0, toJSON: () => ({}), ...o }) as DOMRect;
function menuOf(width: number, height: number) {
	const el = document.createElement('div');
	el.getBoundingClientRect = () => rect({ width, height });
	return el;
}
const px = (el: HTMLElement, p: string) => el.style.getPropertyValue(p);

describe('anchorBelow', () => {
	it('puts the menu just below the trigger with its right edge on the trigger right edge', () => {
		const m = menuOf(192, 150);
		anchorBelow(m, rect({ left: 220, right: 264, top: 100, bottom: 144 }), 1000, 800);
		expect(px(m, 'top')).toBe('148px');
		expect(px(m, 'left')).toBe('72px');
		expect(px(m, 'bottom')).toBe('auto');
		expect(px(m, 'position')).toBe('fixed');
		expect(px(m, 'margin')).toBe('0px');
	});

	it('shifts right when the menu would leave the left edge, and left when it would leave the right edge', () => {
		const a = menuOf(192, 100);
		anchorBelow(a, rect({ left: 0, right: 44, top: 0, bottom: 44 }), 1000, 800);
		expect(px(a, 'left')).toBe('8px');
		const b = menuOf(192, 100);
		anchorBelow(b, rect({ left: 1000, right: 1100, top: 0, bottom: 44 }), 1000, 800);
		expect(px(b, 'left')).toBe('800px');
	});

	it('at phone width keeps the menu inside the window', () => {
		const m = menuOf(192, 100);
		anchorBelow(m, rect({ left: 300, right: 344, top: 10, bottom: 54 }), 360, 640);
		expect(px(m, 'left')).toBe('152px');
		expect(px(m, 'max-width')).toBe('344px');
	});

	it('flips above the trigger when there is no room below and more above', () => {
		const m = menuOf(192, 150);
		anchorBelow(m, rect({ left: 220, right: 264, top: 700, bottom: 744 }), 1000, 800);
		expect(px(m, 'bottom')).toBe('104px');
		expect(px(m, 'top')).toBe('auto');
	});

	it('stays below, and scrolls inside, when neither side has room but below has more', () => {
		const m = menuOf(192, 900);
		anchorBelow(m, rect({ left: 220, right: 264, top: 100, bottom: 144 }), 1000, 800);
		expect(px(m, 'top')).toBe('148px');
		expect(px(m, 'max-height')).toBe('644px');
	});
});
