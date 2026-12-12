import { describe, it, expect, vi, afterEach, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen } from '@testing-library/svelte';
import Navigator, { TAB_KEY } from './Navigator.svelte';
import { overviewOf, scrollFor, viewportRect, OVERVIEW_WIDTH, connectionsOf, elbow, measureGraph, measuredOverview, uniformScale, type Viewport, type Measured } from './overview';
import type { Flow, Row, StepNode } from './flow';
import type { SectionDraft } from './sections';

const step = (id: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title: id, prompt: '', outcomes: [], ...extra });
const single = (id: string): Row => ({ id: `row-${id}`, steps: [step(id)] });
const flow: Flow = {
	rows: [
		single('a'),
		{ id: 'par', steps: [step('p'), step('q')], mode: 'parallel' },
		single('c'),
		{ id: 'fe', steps: [], forEach: { stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'each', body: [single('x'), { id: 'seq', steps: [step('y'), step('z')], mode: 'sequential' }] } },
		{ id: 'rp', steps: [step('r1'), step('r2')], repeat: { untilOutcomeId: null } },
		single('d')
	]
};
const sections: SectionDraft[] = [
	{ key: 's1', name: 'Intake', color: 'teal', first: 'a' },
	{ key: 's2', name: 'Ship', color: 'amber', first: 'c' }
];

describe('overviewOf (IMM-3260)', () => {
	const o = overviewOf(flow, sections);
	const step_ = (id: string) => o.blocks.find((b) => b.stepId === id)!;

	it('stacks rows in graph order, top to bottom', () => {
		const ys = ['a', 'p', 'c', 'x', 'y', 'r1', 'd'].map((id) => step_(id).y);
		expect(ys).toEqual([...ys].sort((a, b) => a - b));
		expect(new Set(ys).size).toBe(ys.length);
	});

	it('puts a parallel group side by side and a sequential group and a Repeat stacked', () => {
		expect(step_('p').y).toBe(step_('q').y);
		expect(step_('q').x).toBeGreaterThan(step_('p').x);
		expect(step_('y').x).toBe(step_('z').x);
		expect(step_('z').y).toBeGreaterThan(step_('y').y);
		expect(step_('r2').y).toBeGreaterThan(step_('r1').y);
		expect(o.blocks.filter((b) => b.kind === 'repeat')).toHaveLength(1);
	});

	it('indents a for-each body inside its box', () => {
		const fe = o.blocks.find((b) => b.kind === 'foreach')!;
		expect(step_('x').x).toBeGreaterThan(step_('c').x);
		expect(step_('x').x + step_('x').w).toBeLessThan(step_('c').x + step_('c').w);
		for (const id of ['x', 'y', 'z']) {
			const s = step_(id);
			expect(s.y).toBeGreaterThanOrEqual(fe.y);
			expect(s.y + s.h).toBeLessThanOrEqual(fe.y + fe.h);
		}
	});

	it('has a full-width band per section, from its first row to the next section, and the first one reaching up to the top', () => {
		expect(o.bands.map((b) => [b.key, b.color])).toEqual([['s1', 'teal'], ['s2', 'amber']]);
		expect(o.bands[0].y).toBe(0);
		expect(o.bands[0].y + o.bands[0].h).toBeCloseTo(o.bands[1].y);
		expect(o.bands[1].y + o.bands[1].h).toBeCloseTo(o.height);
		expect(o.width).toBe(OVERVIEW_WIDTH);
		// A first section below the top leaves the rows above it as the initial section, drawn like the graph's.
		const late = overviewOf(flow, [sections[1]]);
		expect(late.bands.map((b) => b.key)).toEqual(['__initial', 's2']);
		expect(late.bands[0].y).toBe(0);
		expect(late.bands[1].y + late.bands[1].h).toBeCloseTo(late.height);
		expect(overviewOf(flow, []).bands).toEqual([]);
	});

	it('marks gates and draws an empty flow as nothing', () => {
		expect(overviewOf({ rows: [{ id: 'g', steps: [step('g1', { kind: 'approval' })] }] }, []).blocks[0].kind).toBe('gate');
		expect(overviewOf({ rows: [] }, []).blocks).toEqual([]);
	});
});

describe('viewportRect and scrollFor (IMM-3260)', () => {
	const v: Viewport = { scrollTop: 500, scrollLeft: 0, clientWidth: 800, clientHeight: 400, scrollWidth: 800, scrollHeight: 2000 };
	it('maps the visible part to the overview', () => {
		expect(viewportRect(v, { width: 100, height: 200 })).toEqual({ x: 0, y: 50, w: 100, h: 40 });
	});
	it('keeps the rectangle inside the overview, and whole when nothing scrolls', () => {
		expect(viewportRect({ ...v, scrollTop: 5000 }, { width: 100, height: 200 }).y).toBe(160);
		expect(viewportRect({ ...v, scrollHeight: 300 }, { width: 100, height: 200 })).toEqual({ x: 0, y: 0, w: 100, h: 200 });
	});
	it('centres the view on a point, clamped to the scrollable range', () => {
		expect(scrollFor(0.5, 0.5, v)).toEqual({ left: 0, top: 800 });
		expect(scrollFor(0, 0, v).top).toBe(0);
		expect(scrollFor(1, 1, v).top).toBe(1600);
	});
});

/** A scroller with a size, and the scroll position it was given. */
function scroller(over: Partial<Viewport> = {}) {
	const root = document.createElement('div');
	const m: Viewport = { scrollTop: 0, scrollLeft: 0, clientWidth: 600, clientHeight: 400, scrollWidth: 600, scrollHeight: 2000, ...over };
	for (const k of Object.keys(m) as (keyof Viewport)[]) {
		if (k === 'scrollTop' || k === 'scrollLeft') continue;
		Object.defineProperty(root, k, { get: () => m[k], configurable: true });
	}
	let top = m.scrollTop;
	Object.defineProperty(root, 'scrollTop', { get: () => top, set: (n) => (top = n), configurable: true });
	root.scrollTo = ((o: ScrollToOptions) => (top = o.top ?? top)) as typeof root.scrollTo;
	document.body.append(root);
	return root;
}

describe('Navigator Overview tab (IMM-3260)', () => {
	beforeEach(() => localStorage.clear());
	afterEach(() => {
		cleanup();
		document.body.innerHTML = '';
		vi.unstubAllGlobals();
	});

	const mm = () => screen.getByTestId('overview');
	/** The minimap has no layout in jsdom: give it a width and a box. */
	function sized(width = 200) {
		Object.defineProperty(HTMLElement.prototype, 'clientWidth', { get: () => width, configurable: true });
	}
	afterEach(() => delete (HTMLElement.prototype as { clientWidth?: number }).clientWidth);

	it('is the tab shown when none was kept, and the kept tab wins', async () => {
		sized();
		render(Navigator, { flow, sections, scroller: scroller() });
		expect(screen.getByRole('tab', { name: 'Overview' }).getAttribute('aria-selected')).toBe('true');
		expect(mm()).toBeTruthy();
		await fireEvent.click(screen.getByRole('tab', { name: 'Outline' }));
		expect(screen.queryByTestId('overview')).toBeNull();
		expect(screen.getByTestId('outline')).toBeTruthy();
		expect(localStorage.getItem(TAB_KEY)).toBe('outline');
		cleanup();
		render(Navigator, { flow, sections, scroller: scroller() });
		expect(screen.getByTestId('outline')).toBeTruthy();
		await fireEvent.click(screen.getByRole('tab', { name: 'Overview' }));
		expect(localStorage.getItem(TAB_KEY)).toBe('overview');
	});

	it('draws a block per step and a band per section, and the viewport rectangle at the scroll position', async () => {
		sized();
		const root = scroller({ scrollTop: 500 });
		render(Navigator, { flow, sections, scroller: root });
		await Promise.resolve();
		expect(mm().querySelectorAll('rect.b.step')).toHaveLength(10);
		expect(mm().querySelectorAll('rect.band')).toHaveLength(2);
		const vp = screen.getByTestId('overview-viewport');
		const ov = overviewOf(flow, sections);
		const scale = Math.min(200 / ov.width, 288 / ov.height);
		expect(parseFloat(vp.style.top)).toBeCloseTo(((500 / 2000) * ov.height) * scale, 3);
		expect(parseFloat(vp.style.height)).toBeCloseTo(((400 / 2000) * ov.height) * scale, 3);
		// It follows the scroll.
		root.scrollTop = 1000;
		root.dispatchEvent(new Event('scroll'));
		await Promise.resolve();
		expect(parseFloat(vp.style.top)).toBeCloseTo(((1000 / 2000) * ov.height) * scale, 3);
	});

	it('scrolls the graph to a pressed point and follows a drag', async () => {
		sized();
		const root = scroller();
		render(Navigator, { flow, sections, scroller: root });
		const ov = overviewOf(flow, sections);
		const scale = Math.min(200 / ov.width, 288 / ov.height);
		const h = ov.height * scale;
		mm().getBoundingClientRect = () => ({ top: 0, left: 0, bottom: h, right: 200, width: 200, height: h, x: 0, y: 0, toJSON: () => ({}) });
		await fireEvent.pointerDown(mm(), { clientX: 10, clientY: h / 2, button: 0 });
		expect(root.scrollTop).toBeCloseTo(1000 - 200, 0);
		await fireEvent.pointerMove(mm(), { clientX: 10, clientY: h });
		expect(root.scrollTop).toBe(1600);
		await fireEvent.pointerUp(mm());
		await fireEvent.pointerMove(mm(), { clientX: 10, clientY: 0 });
		expect(root.scrollTop).toBe(1600);
	});

	it('takes its listeners away when it goes', () => {
		sized();
		const root = scroller();
		const add = vi.spyOn(root, 'addEventListener');
		const remove = vi.spyOn(root, 'removeEventListener');
		const disconnect = vi.fn();
		vi.stubGlobal('ResizeObserver', class { observe() {} disconnect = disconnect; });
		render(Navigator, { flow, sections, scroller: root });
		expect(add).toHaveBeenCalledWith('scroll', expect.any(Function), expect.anything());
		cleanup();
		expect(remove).toHaveBeenCalledWith('scroll', expect.any(Function));
		expect(disconnect).toHaveBeenCalled();
	});

	it('shows a step\'s run state on its block', () => {
		sized();
		const run = { cards: { a: { state: 'finished' }, p: { state: 'failed' } }, rows: {}, changed: false, ended: false, follow: [] } as never;
		render(Navigator, { flow, sections, scroller: scroller(), run });
		expect([...mm().querySelectorAll('rect[data-run-state]')].map((r) => r.getAttribute('data-run-state'))).toEqual(['finished', 'failed']);
	});
});

describe('IMM-3267 true proportions and connections', () => {
	afterEach(() => {
		cleanup();
		document.body.innerHTML = '';
	});

	it('scales uniformly: by width, or by the smaller of width and height', () => {
		expect(uniformScale({ width: 400, height: 1000 }, 200)).toBe(0.5);
		expect(uniformScale({ width: 400, height: 1000 }, 200, 100)).toBe(0.1);
		expect(uniformScale({ width: 0, height: 10 }, 200)).toBe(0);
	});

	it('draws a straight line in line and an elbow otherwise', () => {
		expect(elbow([5, 0], [5, 10])).toEqual([[5, 0], [5, 10]]);
		expect(elbow([0, 0], [10, 10])).toEqual([[0, 0], [0, 5], [10, 5], [10, 10]]);
	});

	it('connects rows, splits and joins a parallel group, and the for-each body', () => {
		const f: Flow = { rows: [single('a'), { id: 'par', steps: [step('p'), step('q')], mode: 'parallel' }, { id: 'fe', steps: [], forEach: { stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'e', body: [single('x')] } }] };
		const rows = new Map([['row-a', { x: 0, y: 0, w: 10, h: 5 }], ['par', { x: 0, y: 10, w: 10, h: 5 }], ['fe', { x: 0, y: 20, w: 10, h: 9 }], ['row-x', { x: 1, y: 22, w: 8, h: 5 }]]);
		const steps = new Map([['a', rows.get('row-a')!], ['p', { x: 0, y: 10, w: 4, h: 5 }], ['q', { x: 6, y: 10, w: 4, h: 5 }], ['x', rows.get('row-x')!]]);
		const lines = connectionsOf(f, rows, steps, 2);
		const count = (k: string) => lines.filter((l) => l.kind === k).length;
		expect(count('main')).toBe(2);
		expect(count('split')).toBe(2);
		expect(count('join')).toBe(2);
		expect(count('foreach')).toBe(2);
	});

	it('leaves out the line into a row when the row before never falls through, and draws a routed End', () => {
		const f: Flow = { rows: [{ id: 'row-a', steps: [step('a', { then: 'end' })] }, single('b')] };
		const rows = new Map([['row-a', { x: 0, y: 0, w: 10, h: 5 }], ['row-b', { x: 0, y: 10, w: 10, h: 5 }]]);
		const steps = new Map([['a', rows.get('row-a')!], ['b', rows.get('row-b')!]]);
		const lines = connectionsOf(f, rows, steps, 2);
		expect(lines.filter((l) => l.kind === 'main')).toHaveLength(0);
		expect(lines.filter((l) => l.kind === 'route')).toHaveLength(1);
	});

	it('falls back to the model layout without measurement (jsdom)', () => {
		const root = document.createElement('div');
		document.body.append(root);
		expect(measureGraph(root)).toBeNull();
		const o = overviewOf(flow, sections);
		expect(o.measured).toBe(false);
		expect(o.width).toBe(OVERVIEW_WIDTH);
	});

	it('measures rows and cards relative to the scroll content and maps the viewport exactly', () => {
		const root = document.createElement('div');
		const rect = (x: number, y: number, w: number, h: number) => () => ({ left: x, top: y, width: w, height: h, right: x + w, bottom: y + h, x, y, toJSON() {} }) as DOMRect;
		root.getBoundingClientRect = rect(100, 50, 300, 200);
		Object.defineProperty(root, 'scrollWidth', { value: 320 });
		Object.defineProperty(root, 'scrollHeight', { value: 2000 });
		root.scrollTop = 0;
		Object.defineProperty(root, 'scrollTop', { value: 400, writable: true });
		root.innerHTML = '<ul><li data-row-id="row-a"><div data-step-id="a"></div></li></ul>';
		(root.querySelector('[data-row-id]') as HTMLElement).getBoundingClientRect = rect(110, 100, 280, 60);
		(root.querySelector('[data-step-id]') as HTMLElement).getBoundingClientRect = rect(120, 110, 200, 40);
		document.body.append(root);
		const m = measureGraph(root)!;
		expect(m.rows['row-a']).toEqual({ x: 10, y: 450, w: 280, h: 60 });
		expect(m.steps.a).toEqual({ x: 20, y: 460, w: 200, h: 40 });
		const o = measuredOverview({ rows: [single('a')] }, [], m as Measured);
		expect(o.measured).toBe(true);
		expect(o.blocks.find((b) => b.stepId === 'a')).toMatchObject({ x: 20, y: 460, w: 200, h: 40 });
		const v = viewportRect({ scrollTop: 400, scrollLeft: 0, clientWidth: 300, clientHeight: 200, scrollWidth: 320, scrollHeight: 2000 }, o);
		expect(v.y).toBeCloseTo(400);
		expect(v.h).toBeCloseTo(200);
	});
});
