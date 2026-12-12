import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { tick } from 'svelte';
import Navigator, { NAV_COLLAPSED_KEY, TAB_KEY } from './Navigator.svelte';
import { outlineOf } from './outline';
import type { Flow, Row, StepNode } from './flow';
import type { SectionDraft } from './sections';

const step = (id: string, title = id): StepNode => ({ id, title, prompt: '', outcomes: [] });
const single = (id: string): Row => ({ id: `row-${id}`, steps: [step(id)] });

/**
 * Intake: a plain step and a parallel group (Plan, Build, Test); Ship: a for-each with a body holding a sequential group and
 * a nested Repeat, then a plain step.
 */
const flow: Flow = {
	rows: [
		single('a'),
		{ id: 'g1', steps: [step('p', 'Plan'), step('b', 'Build'), step('t', 'Test')], mode: 'parallel' },
		single('c'),
		{
			id: 'fe',
			steps: [],
			forEach: {
				stepId: 'a',
				fieldId: 'f',
				concurrency: 1,
				workflowId: null,
				inputMap: {},
				name: 'each',
				body: [{ id: 'g2', steps: [step('x', 'Draft'), step('y', 'Review')], mode: 'sequential' }, { id: 'rp', steps: [step('r1', 'Write'), step('r2', 'Check')], repeat: { untilOutcomeId: null } }, single('z')]
			}
		},
		single('d')
	]
};
const sections: SectionDraft[] = [
	{ key: 's1', name: 'Intake', color: 'teal', first: 'a' },
	{ key: 's2', name: 'Ship', color: 'amber', first: 'c' }
];

describe('outlineOf (IMM-3257)', () => {
	it('has sections as headings, with their containers nested as in the graph, labelled by kind and first steps', () => {
		const o = outlineOf(flow, sections);
		expect(o.map((s) => [s.label, s.kind, s.color, s.count])).toEqual([
			['Intake', 'section', 'teal', 4],
			['Ship', 'section', 'amber', 7]
		]);
		expect(o[0].children.map((c) => [c.label, c.count])).toEqual([['Parallel: Plan, Build, …', 3]]);
		const fe = o[1].children[0];
		expect([fe.kind, fe.label, fe.count]).toEqual(['foreach', 'For each: Draft', 5]);
		expect(fe.children.map((c) => [c.kind, c.label, c.count])).toEqual([
			['group', 'Sequential: Draft, Review', 2],
			['repeat', 'Repeat: Write, Check', 2]
		]);
	});

	it('lists the rows above the first section as the initial section, and has no sections heading without sections', () => {
		const o = outlineOf(flow, [{ key: 's2', name: 'Ship', color: 'amber', first: 'c' }]);
		expect(o.map((s) => s.label)).toEqual(['Section 1', 'Ship']);
		expect(o[0].sectionKey).toBe('__initial');
		expect(outlineOf(flow, []).map((i) => i.label)).toEqual(['Parallel: Plan, Build, …', 'For each: Draft']);
	});
});

/** A scroller whose targets sit at the given tops, in pixels from its own top. */
function scrollerFor(tops: Record<string, number>) {
	const root = document.createElement('div');
	root.getBoundingClientRect = () => ({ top: 0, bottom: 500, left: 0, right: 500, width: 500, height: 500, x: 0, y: 0, toJSON: () => ({}) });
	for (const [id, top] of Object.entries(tops)) {
		const el = document.createElement('div');
		if (id.startsWith('s')) el.setAttribute('data-section', id);
		else el.setAttribute('data-row-id', id);
		el.getBoundingClientRect = () => ({ top, bottom: top + 50, left: 0, right: 0, width: 0, height: 50, x: 0, y: top, toJSON: () => ({}) });
		el.scrollIntoView = vi.fn();
		root.append(el);
	}
	document.body.append(root);
	return root;
}
const TOPS = { s1: 10, g1: 100, s2: 400, fe: 500, g2: 560, rp: 700 };

describe('Navigator (IMM-3257)', () => {
	beforeEach(() => {
		localStorage.clear();
		// IMM-3260: Overview is the tab shown when none is kept; these read the Outline.
		localStorage.setItem(TAB_KEY, 'outline');
		vi.useFakeTimers({ toFake: ['requestAnimationFrame', 'cancelAnimationFrame', 'setTimeout', 'clearTimeout'] });
	});
	afterEach(() => {
		cleanup();
		vi.useRealTimers();
		document.body.innerHTML = '';
	});

	const setup = (tops: Record<string, number> = TOPS) => {
		const scroller = scrollerFor(tops);
		render(Navigator, { flow, sections, scroller });
		return scroller;
	};
	const items = () => within(screen.getByTestId('outline')).getAllByRole('treeitem');
	const names = () => items().map((i) => i.querySelector('.name')!.textContent);

	it('offers Overview then Outline, with the kept tab selected', () => {
		setup();
		const tabs = screen.getAllByRole('tab');
		expect(tabs.map((t) => [t.textContent, t.getAttribute('aria-selected')])).toEqual([
			['Overview', 'false'],
			['Outline', 'true']
		]);
		expect(screen.getByRole('tabpanel')).toBeTruthy();
	});

	it('draws the tree with levels, step counts and the section colour', () => {
		setup();
		expect(names()).toEqual(['Intake', 'Parallel: Plan, Build, …', 'Ship', 'For each: Draft', 'Sequential: Draft, Review', 'Repeat: Write, Check']);
		expect(items().map((i) => i.getAttribute('aria-level'))).toEqual(['1', '2', '1', '2', '3', '3']);
		expect(items().map((i) => i.querySelector('.count')!.textContent)).toEqual(['4', '3', '7', '5', '2', '2']);
		expect(items()[0].getAttribute('style')).toContain('var(--tone-teal)');
		expect(items()[3].querySelector('svg.fe')).toBeTruthy();
		expect(items()[5].querySelector('svg.rp')).toBeTruthy();
	});

	it('clicking an item scrolls the graph to it and outlines it for a moment', async () => {
		const scroller = setup();
		const target = scroller.querySelector<HTMLElement>('[data-row-id="g2"]')!;
		await fireEvent.click(items()[4]);
		expect(target.scrollIntoView).toHaveBeenCalledOnce();
		expect(target.hasAttribute('data-nav-flash')).toBe(true);
		vi.advanceTimersByTime(1700);
		expect(target.hasAttribute('data-nav-flash')).toBe(false);
		// A section goes to its label.
		await fireEvent.click(items()[2]);
		expect(scroller.querySelector<HTMLElement>('[data-section="s2"]')!.scrollIntoView).toHaveBeenCalled();
	});

	it('marks the item in view as the graph scrolls (scroll-spy), and falls back to a closed parent', async () => {
		const scroller = setup();
		vi.advanceTimersByTime(50);
		await tick();
		const cur = () => items().filter((i) => i.getAttribute('aria-current') === 'location').map((i) => i.querySelector('.name')!.textContent);
		expect(cur()).toEqual(['Intake']);
		// Scroll so the for-each body's group is at the top.
		for (const [id, top] of Object.entries(TOPS)) {
			const el = scroller.querySelector<HTMLElement>(`[data-section="${id}"], [data-row-id="${id}"]`)!;
			el.getBoundingClientRect = () => ({ top: top - 540, bottom: top - 490, left: 0, right: 0, width: 0, height: 50, x: 0, y: top - 540, toJSON: () => ({}) });
		}
		scroller.dispatchEvent(new Event('scroll'));
		vi.advanceTimersByTime(50);
		await tick();
		expect(cur()).toEqual(['Sequential: Draft, Review']);
		// Close the for-each: its child in view is shown as the for-each.
		items()[3].focus();
		await fireEvent.keyDown(items()[3], { key: 'ArrowLeft' });
		await tick();
		expect(cur()).toEqual(['For each: Draft']);
	});

	it('is a keyboard tree: arrows move, Right and Left open and close, Enter goes there', async () => {
		const scroller = setup();
		const key = async (i: number, k: string) => {
			await fireEvent.keyDown(items()[i], { key: k });
			await tick();
			await Promise.resolve();
		};
		expect(items().filter((i) => i.tabIndex === 0)).toHaveLength(1);
		await key(0, 'ArrowDown');
		expect(document.activeElement).toBe(items()[1]);
		await key(1, 'End');
		expect(document.activeElement).toBe(items().at(-1));
		await key(3, 'ArrowLeft');
		expect(items()[3].getAttribute('aria-expanded')).toBe('false');
		expect(names()).toEqual(['Intake', 'Parallel: Plan, Build, …', 'Ship', 'For each: Draft']);
		await key(3, 'ArrowRight');
		expect(items()[3].getAttribute('aria-expanded')).toBe('true');
		await key(3, 'ArrowRight');
		expect(document.activeElement).toBe(items()[4]);
		await key(4, 'ArrowLeft');
		expect(document.activeElement).toBe(items()[3]);
		await key(3, 'Enter');
		expect(scroller.querySelector<HTMLElement>('[data-row-id="fe"]')!.scrollIntoView).toHaveBeenCalled();
	});

	it('remembers the collapsed state and the tab', async () => {
		setup();
		await fireEvent.click(screen.getByRole('button', { name: 'Collapse navigator' }));
		expect(screen.queryByTestId('outline')).toBeNull();
		expect(localStorage.getItem(NAV_COLLAPSED_KEY)).toBe('1');
		expect(localStorage.getItem(TAB_KEY)).toBe('outline');
		await fireEvent.click(screen.getByRole('tab', { name: 'Outline' }));
		expect(localStorage.getItem(TAB_KEY)).toBe('outline');
		cleanup();
		render(Navigator, { flow, sections, scroller: scrollerFor(TOPS) });
		expect(screen.queryByTestId('outline')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Expand navigator' }));
		expect(screen.getByTestId('outline')).toBeTruthy();
		expect(localStorage.getItem(NAV_COLLAPSED_KEY)).toBe('0');
	});

	it('follows edits', async () => {
		const scroller = scrollerFor(TOPS);
		const { rerender } = render(Navigator, { flow, sections, scroller });
		await rerender({ flow: { rows: [single('a'), { id: 'g9', steps: [step('m', 'Alpha'), step('n', 'Beta')] }] }, sections: [], scroller });
		expect(names()).toEqual(['Parallel: Alpha, Beta']);
	});
});
