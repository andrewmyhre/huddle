import { describe, it, expect, vi } from 'vitest';
import { followLink, ALL_PROJECTS_HREF } from './menuAccordion';
import { sessionRow as row } from '$lib/testing/sessionFixtures';

describe('the links', () => {
	it('go to the Projects page', () => {
		expect(ALL_PROJECTS_HREF).toBe('/projects');
	});
});

describe('followLink', () => {
	const click = (o: Partial<MouseEvent> = {}) => ({ defaultPrevented: false, button: 0, metaKey: false, ctrlKey: false, shiftKey: false, altKey: false, preventDefault: vi.fn(), ...o }) as unknown as MouseEvent;

	it('takes a plain left click: prevents the default and goes without scrolling', () => {
		const go = vi.fn();
		const e = click();
		expect(followLink(e, go, '/x')).toBe(true);
		expect(e.preventDefault).toHaveBeenCalled();
		expect(go).toHaveBeenCalledWith('/x', { noScroll: true });
	});

	it('leaves a modified or a middle click to the browser', () => {
		for (const o of [{ metaKey: true }, { ctrlKey: true }, { shiftKey: true }, { altKey: true }, { button: 1 }, { defaultPrevented: true }]) {
			const go = vi.fn();
			const e = click(o);
			expect(followLink(e, go, '/x'), JSON.stringify(o)).toBe(false);
			expect(go).not.toHaveBeenCalled();
			expect(e.preventDefault).not.toHaveBeenCalled();
		}
	});
});
