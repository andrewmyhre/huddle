import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import type { WorkflowRunDetail, WorkflowRunStep } from '$lib/api/workflowRuns';
import FlowGraph, { type GraphRun } from './FlowGraph.svelte';
import ThenControl from './ThenControl.svelte';
import { runGraph } from './runGraph';
import { thenChoices, type Flow, type Outcome, type StepNode, type Then } from './flow';
import { BRANCHES, BranchView } from './branchView.svelte';

const out = (id: string, label: string | null, then?: Then): Outcome => ({ id, label, fields: [], ...(then ? { then } : {}) });
const node = (id: string, outcomes: Outcome[] = [], then?: Then): StepNode => ({ id, title: id[0].toUpperCase() + id.slice(1), prompt: '', outcomes, ...(then ? { then } : {}) });

/** IMM-3238: Plan, Review (Approve on to Ship, Again back to Plan, Stop ends, Later next), Docs, Ship. */
const flow = (): Flow => ({
	rows: [
		{ id: 'row-1', steps: [node('plan')] },
		{ id: 'row-2', steps: [node('review', [out('o-ok', 'Approve', { step: 'ship' }), out('o-again', 'Again', { loop: 'plan' }), out('o-stop', 'Stop', 'end'), out('o-later', 'Later')])] },
		{ id: 'row-3', steps: [node('docs')] },
		{ id: 'row-4', steps: [node('ship')] }
	]
});

function graph(f: Flow, extra: Record<string, unknown> = {}) {
	const onthen = vi.fn();
	render(FlowGraph, { flow: f, onthen, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn(), ...extra });
	return { onthen };
}

const drawn = () => [...document.querySelectorAll<SVGGElement>('[data-testid="branches"] [data-branch]')];

describe('the then control (IMM-3238)', () => {
	afterEach(cleanup);

	const choices = () => thenChoices(flow(), 'review');

	it('shows Next as a dim link that opens a focused picker of Next, End, later steps and earlier steps', async () => {
		const onthen = vi.fn();
		render(ThenControl, { name: 'Later', choices: choices(), onthen });
		const link = screen.getByRole('button', { name: 'Then, after Later: Next. Change' });
		expect(link.textContent).toBe('Then: Next');
		expect(screen.queryByRole('combobox')).toBeNull();

		await fireEvent.click(link);
		const select = screen.getByRole('combobox', { name: 'Then, after Later' }) as HTMLSelectElement;
		// Keyboard: the link is a button, and opening it puts the focus on the picker.
		expect(document.activeElement).toBe(select);
		expect(select.value).toBe('next');
		expect(select.dataset.thenKind).toBe('next');
		const plain = [...select.children].filter((c) => c.tagName === 'OPTION').map((c) => c.textContent);
		expect(plain).toEqual(['Next', 'End']);
		const groups = [...select.querySelectorAll('optgroup')].map((g) => [g.label, [...g.querySelectorAll('option')].map((o) => o.textContent)]);
		// Go to: only later rows of the scope; Back to: earlier ones, its own row included.
		expect(groups).toEqual([
			['Go to step…', ['→ Docs', '→ Ship']],
			['Back to step…', ['↺ Plan', '↺ Review']]
		]);

		for (const [value, then] of [
			['end', 'end'],
			['to:ship', { step: 'ship' }],
			['to:plan', { loop: 'plan' }],
			['to:review', { loop: 'review' }],
			['next', 'next']
		] as const) {
			await fireEvent.change(select, { target: { value } });
			expect(onthen).toHaveBeenLastCalledWith(then);
		}
	});

	it('shows a picked target as a chip of its kind, and only reads it when read-only', () => {
		render(ThenControl, { name: 'Again', value: { loop: 'plan' }, choices: choices(), onthen: vi.fn() });
		const chip = screen.getByRole('combobox', { name: 'Then, after Again' }) as HTMLSelectElement;
		expect(chip.dataset.thenKind).toBe('back');
		expect(chip.selectedOptions[0].textContent).toBe('↺ Plan');
		cleanup();

		render(ThenControl, { name: 'Approve', value: { step: 'ship' }, choices: choices(), readonly: true });
		const ro = screen.getByRole('combobox', { name: 'Then, after Approve' }) as HTMLSelectElement;
		expect(ro.disabled).toBe(true);
		expect(ro.dataset.thenKind).toBe('forward');
		cleanup();

		// Read-only and Next: nothing, so a card in run mode stays clean.
		render(ThenControl, { name: 'Later', choices: choices(), readonly: true });
		expect(screen.queryByRole('button')).toBeNull();
		expect(screen.queryByRole('combobox')).toBeNull();
	});

	it('clears the card it highlighted when it loses focus, even after a new target was picked', async () => {
		const view = new BranchView();
		const { rerender } = render(ThenControl, { props: { name: 'Again', value: { loop: 'plan' }, choices: choices(), onthen: vi.fn() }, context: new Map([[BRANCHES, view]]) });
		const chip = screen.getByRole('combobox', { name: 'Then, after Again' });
		await fireEvent.focus(chip);
		expect(view.hover).toBe('plan');
		// Picked while focused: the value is now Ship, but Plan is what was lit.
		await rerender({ value: { step: 'ship' } });
		await fireEvent.blur(chip);
		expect(view.hover).toBeNull();
		// Its tooltip names the route and its target.
		await rerender({ value: 'end' });
		expect(chip.getAttribute('title')).toBe('Again: End');
	});

	it('limits a body step’s picker to its body', async () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('list')] },
				{ id: 'row-2', steps: [], forEach: { stepId: 'list', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [node('x')] }, { id: 'row-4', steps: [node('y')] }] } },
				{ id: 'row-5', steps: [node('after')] }
			]
		};
		render(ThenControl, { name: 'Y', value: 'end', choices: thenChoices(f, 'y'), onthen: vi.fn() });
		const labels = [...screen.getByRole('combobox').querySelectorAll('option')].map((o) => o.textContent);
		expect(labels).toEqual(['Next', 'End', '↺ X', '↺ Y']);
	});
});

describe('drawn branches (IMM-3238)', () => {
	afterEach(cleanup);

	it('draws a forward connector, a loop back and an End marker, each labelled, in lanes, and none for Next', async () => {
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		const g = drawn().map((x) => [x.dataset.branch, x.dataset.kind, x.dataset.lane, x.dataset.target ?? null, x.querySelector('text')?.textContent ?? null]);
		expect(g).toEqual([
			['review:o-ok', 'forward', '0', 'ship', 'Approve'],
			['review:o-again', 'back', '0', 'plan', 'Again'],
			// End's label (the outcome's name, then the End marker) shows when the step is the last card of its row: here it is alone.
			['review:o-stop', 'end', '0', null, 'Stop · End']
		]);
		for (const x of drawn()) {
			expect(x.querySelector('path.line')?.getAttribute('d')).toMatch(/^M/);
			expect(x.querySelector('path.head')).not.toBeNull();
		}
		// Each drawn branch starts at its row's chip.
		expect(document.querySelectorAll('[data-route="review:o-ok"][data-then-kind="forward"]')).toHaveLength(1);
		expect(document.querySelectorAll('[data-route="review:o-later"]')[0]?.tagName).toBe('BUTTON');
	});

	it('draws a step’s own route too, in a lane of its own beside a connector it overlaps', async () => {
		const f = flow();
		f.rows[0].steps[0] = node('plan', [], { step: 'ship' });
		graph(f);
		await vi.waitFor(() => expect(drawn()).toHaveLength(4));
		const lanes = Object.fromEntries(drawn().map((x) => [x.dataset.branch, x.dataset.lane]));
		expect(lanes['plan:any']).toBe('1');
		expect(lanes['review:o-ok']).toBe('0');
	});

	it('draws nothing without onthen, as for a flow loaded read-only with a reason', async () => {
		render(FlowGraph, { flow: flow(), readonly: true, onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() });
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByTestId('branches')).toBeNull();
		expect(document.querySelector('[data-route]')).toBeNull();
	});

	it('on a phone draws no lanes, and each branch shows as a chip on its row', async () => {
		graph(flow(), { phone: true });
		await new Promise((r) => setTimeout(r, 20));
		expect(screen.queryByTestId('branches')).toBeNull();
		const chip = (name: string) => screen.getByRole('combobox', { name: `Then, after ${name}` }) as HTMLSelectElement;
		expect([chip('Approve'), chip('Again'), chip('Stop')].map((c) => [c.dataset.thenKind, c.selectedOptions[0].textContent])).toEqual([
			['forward', '→ Ship'],
			['back', '↺ Plan'],
			['end', 'End']
		]);
	});

	it('highlights the target card while a chip or a connector is hovered', async () => {
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		const cell = (id: string) => document.querySelector<HTMLElement>(`[data-step-id="${id}"]`)!;
		expect(document.querySelector('[data-branch-target]')).toBeNull();

		const chip = screen.getByRole('combobox', { name: 'Then, after Again' });
		await fireEvent.pointerEnter(chip);
		expect(cell('plan').hasAttribute('data-branch-target')).toBe(true);
		await fireEvent.pointerLeave(chip);
		expect(cell('plan').hasAttribute('data-branch-target')).toBe(false);
		// Focus does the same, for a keyboard.
		await fireEvent.focus(chip);
		expect(cell('plan').hasAttribute('data-branch-target')).toBe(true);
		await fireEvent.blur(chip);

		const line = drawn().find((x) => x.dataset.branch === 'review:o-ok')!;
		await fireEvent.pointerEnter(line);
		expect(cell('ship').hasAttribute('data-branch-target')).toBe(true);
		expect(line.classList.contains('hovered')).toBe(true);
		await fireEvent.pointerLeave(line);
		expect(document.querySelector('[data-branch-target]')).toBeNull();
	});

	it('in run mode highlights the connector and the chip of the answer the latest execution chose', async () => {
		const f = flow();
		const ids = new Map(['plan', 'review', 'docs', 'ship'].map((id) => [id, id]));
		const snapshot = { steps: [...ids.keys()].map((id, i) => ({ id, name: id, position: i, kind: 'prompt' })), links: [] } as unknown as WorkflowRunDetail['snapshot'];
		const exec = (step: string, seq: number, answer: string) => ({ id: `x-${seq}`, seq, step_id: step, step_name: step, step_kind: 'prompt', status: 'finished', answer, error: '', branch: '', created_at: '' }) as WorkflowRunStep;
		// Review ran twice: Again first, then Approve; the latest counts.
		const steps = [exec('plan', 0, 'Any'), exec('review', 1, 'Again'), exec('plan', 2, 'Any'), exec('review', 3, 'Approve')];
		const g = runGraph(f, (id) => ids.get(id), { status: 'running', snapshot, steps, children: [] } as unknown as WorkflowRunDetail);
		const run: GraphRun = { graph: g, now: 0, menu: createRawSnippet(() => ({ render: () => '<p>menu</p>' })) };
		graph(f, { run, readonly: true });
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		expect(drawn().filter((x) => x.hasAttribute('data-taken')).map((x) => x.dataset.branch)).toEqual(['review:o-ok']);
		const review = within(document.querySelector<HTMLElement>('[data-step-id="review"]')!);
		expect(review.getByRole('combobox', { name: 'Then, after Approve' }).hasAttribute('data-taken')).toBe(true);
		expect(review.getByRole('combobox', { name: 'Then, after Again' }).hasAttribute('data-taken')).toBe(false);
	});
});

/**
 * IMM-3238: connector geometry. jsdom lays nothing out, so each test gives the boxes: the graph's, each row's (by row
 * id), each card's (by step id) and each chip's (by route key), in px from the graph's top left.
 */
describe('branch geometry (IMM-3238)', () => {
	type Rect = { left: number; top: number; width: number; height: number };
	const rect = (left: number, top: number, width: number, height: number): Rect => ({ left, top, width, height });
	type Layout = { width?: number; rows: Record<string, Rect>; cells: Record<string, Rect>; routes: Record<string, Rect> };
	let current: Layout = { rows: {}, cells: {}, routes: {} };
	let added: string[] = [];

	function layout(l: Layout) {
		current = l;
		vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			const el = this as HTMLElement;
			const c = current;
			const r =
				(el.classList.contains('graph') ? rect(0, 0, c.width ?? 800, 1000) : undefined) ??
				(el.dataset?.route !== undefined ? c.routes[el.dataset.route] : el.dataset?.stepId !== undefined ? c.cells[el.dataset.stepId] : el.dataset?.rowId !== undefined ? c.rows[el.dataset.rowId] : undefined) ??
				rect(0, 0, 0, 0);
			return { x: r.left, y: r.top, left: r.left, top: r.top, width: r.width, height: r.height, right: r.left + r.width, bottom: r.top + r.height, toJSON: () => ({}) } as DOMRect;
		});
	}

	/** A ResizeObserver that records what it watches; `fire` runs its callback as a resize would. */
	class FakeObserver {
		static last: FakeObserver | undefined;
		watched = new Set<Element>();
		constructor(private cb: ResizeObserverCallback) {
			FakeObserver.last = this;
		}
		observe(el: Element) {
			this.watched.add(el);
		}
		unobserve(el: Element) {
			this.watched.delete(el);
		}
		disconnect() {
			this.watched.clear();
		}
		fire() {
			this.cb([], this as unknown as ResizeObserver);
		}
	}

	/** Gives every element `getAnimations`, as a browser has, returning `list()`. */
	function animations(list: () => Animation[]) {
		Object.defineProperty(Element.prototype, 'getAnimations', { configurable: true, value: list });
		added.push('getAnimations');
	}

	afterEach(() => {
		cleanup();
		vi.restoreAllMocks();
		vi.unstubAllGlobals();
		for (const k of added) delete (Element.prototype as unknown as Record<string, unknown>)[k];
		added = [];
		FakeObserver.last = undefined;
	});

	const line = (key: string) => drawn().find((x) => x.dataset.branch === key)?.querySelector('path.line')?.getAttribute('d');

	/** Plan, Review, Docs, Ship: each row 300-500 across, 60 high, 100 apart; Review's chips 10 apart down its card. */
	const plain = (width?: number): Layout => {
		const rows = Object.fromEntries([1, 2, 3, 4].map((i) => [`row-${i}`, rect(300, i * 100, 200, 60)]));
		return {
			width,
			rows,
			cells: { plan: rows['row-1'], review: rows['row-2'], docs: rows['row-3'], ship: rows['row-4'] },
			routes: { 'review:o-ok': rect(320, 210, 80, 10), 'review:o-again': rect(320, 220, 80, 10), 'review:o-stop': rect(320, 230, 80, 10) }
		};
	};

	it('runs a forward jump down a lane right of the scope and a loop up one left of it, into the target rows', async () => {
		layout(plain());
		graph(flow());
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		// Lane 0 is ROOM (12) past the widest row; the target is met 20 below its row's top.
		expect(line('review:o-ok')).toBe('M500 215H512V420H500');
		expect(line('review:o-again')).toBe('M300 225H288V120H300');
		expect(line('review:o-stop')).toBe('M500 235h12');
		expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(false);
	});

	it('leaves a sequential group under its row only from a middle card, each exit at its own height', async () => {
		const f: Flow = {
			rows: [
				{ id: 'row-1', steps: [node('plan')] },
				{
					id: 'row-2',
					mode: 'sequential',
					steps: [node('a', [out('o-go', 'Go', { step: 'c' })]), node('b', [out('o-go', 'Go', { step: 'c' }), out('o-back', 'Back', { loop: 'plan' })])]
				},
				{ id: 'row-3', steps: [node('c')] }
			]
		};
		// The group 200-600 with 16px padding round its cards: A 216-376, B 424-584; its bottom at 200.
		layout({
			rows: { 'row-1': rect(300, 0, 200, 60), 'row-2': rect(200, 100, 400, 100), 'row-3': rect(300, 300, 200, 60) },
			cells: { plan: rect(300, 0, 200, 60), a: rect(216, 124, 160, 60), b: rect(424, 124, 160, 60), c: rect(300, 300, 200, 60) },
			routes: { 'a:o-go': rect(230, 140, 60, 10), 'b:o-go': rect(440, 150, 60, 10), 'b:o-back': rect(440, 160, 60, 10) }
		});
		graph(f);
		await vi.waitFor(() => expect(drawn()).toHaveLength(3));
		// A has B to its right: down to 6 under the row (lane 0), then across to the lane.
		expect(line('a:o-go')).toBe('M376 145h6V206H612V320H500');
		// B is the last card (its edge, not the row's padded one, decides): straight out to its lane, the next one over.
		expect(line('b:o-go')).toBe('M584 155H622V320H500');
		// B's loop back has A to its left: under the row, half a step lower than the forward exit, so they never share a y.
		expect(line('b:o-back')).toBe('M424 165h-6V209H188V20H300');
	});

	/** List, a for-each over [X, Y] (Y loops back to X), After; List skips to After. */
	const nested = (): Flow => ({
		rows: [
			{ id: 'row-1', steps: [node('list', [out('o-skip', 'Skip', { step: 'after' })])] },
			{ id: 'row-2', steps: [], forEach: { stepId: 'list', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name: 'Each', body: [{ id: 'row-3', steps: [node('x')] }, { id: 'row-4', steps: [node('y', [out('o-again', 'Again', { loop: 'x' })])] }] } },
			{ id: 'row-5', steps: [node('after')] }
		]
	});
	const nestedLayout = (frameLeft = 150): Layout => {
		const rows = { 'row-1': rect(300, 0, 200, 60), 'row-2': rect(frameLeft, 100, 650 - frameLeft, 300), 'row-3': rect(250, 160, 300, 60), 'row-4': rect(250, 260, 300, 60), 'row-5': rect(300, 500, 200, 60) };
		return {
			rows,
			cells: { list: rows['row-1'], x: rows['row-3'], y: rows['row-4'], after: rows['row-5'] },
			routes: { 'list:o-skip': rect(320, 20, 80, 10), 'y:o-again': rect(270, 280, 80, 10) }
		};
	};

	it('draws a body’s lanes inside its for-each, which makes room for them, and the outer lanes outside the frame', async () => {
		layout(nestedLayout());
		graph(nested());
		await vi.waitFor(() => expect(drawn()).toHaveLength(2));
		// The body reserves ROOM and a lane on the left for its one loop back, and nothing on the right.
		const body = document.querySelector<HTMLElement>('[data-body="row-2"]')!;
		expect(body.style.paddingLeft).toBe('22px');
		expect(body.style.paddingRight).toBe('');
		// Y's loop runs 12 left of the body's rows, inside the frame (150).
		expect(line('y:o-again')).toBe('M250 285H238V180H250');
		// List's jump runs 12 right of the for-each's frame (650), not of the body's rows.
		expect(line('list:o-skip')).toBe('M500 25H662V520H500');
	});

	it('draws no lanes, only chips, when they would leave the graph or a body’s frame', async () => {
		layout(plain(505));
		graph(flow());
		await vi.waitFor(() => expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(true));
		expect(screen.queryByTestId('branches')).toBeNull();
		expect(screen.getByRole('combobox', { name: 'Then, after Approve' })).not.toBeNull();
		cleanup();

		// The frame's left edge (245) is inside where the body's lane would run (238).
		layout(nestedLayout(245));
		graph(nested());
		await vi.waitFor(() => expect(document.querySelector('.graph')!.hasAttribute('data-branches-cramped')).toBe(true));
		expect(screen.queryByTestId('branches')).toBeNull();
	});

	it('watches each row, and draws again when one is resized', async () => {
		vi.stubGlobal('ResizeObserver', FakeObserver);
		layout(plain());
		graph(flow());
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M500 215H512V420H500'));
		const ro = FakeObserver.last!;
		for (const row of document.querySelectorAll('[data-row-id]')) expect(ro.watched.has(row)).toBe(true);
		expect(ro.watched.has(document.querySelector('.graph')!)).toBe(true);

		// Ship's row moves down (a card above it grew taller): only a row's size changed, so the observer is what tells.
		const l = plain();
		l.rows['row-4'] = l.cells.ship = rect(300, 500, 200, 60);
		current = l;
		ro.fire();
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M500 215H512V520H500'));
	});

	it('draws again where the cards end up once their move animation finishes', async () => {
		let pending: Animation[] = [];
		animations(() => pending);
		layout(plain());
		const props = { flow: flow(), onthen: vi.fn(), onchange: vi.fn(), ondelete: vi.fn(), onmove: vi.fn(), onadd: vi.fn(), onrowchange: vi.fn(), onforeach: vi.fn(), onremoveforeach: vi.fn(), ongiveoutcomes: vi.fn() };
		const { rerender } = render(FlowGraph, props);
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M500 215H512V420H500'));

		// An edit starts a move: the cards still read where they were (the flip transform), until it ends.
		let finish = () => {};
		pending = [{ finished: new Promise<Animation>((r) => (finish = () => r(pending[0]))) } as Animation];
		await rerender({ ...props, flow: flow() });
		await new Promise((r) => setTimeout(r, 10));
		expect(line('review:o-ok')).toBe('M500 215H512V420H500');

		const l = plain();
		l.rows['row-4'] = l.cells.ship = rect(300, 500, 200, 60);
		current = l;
		finish();
		await vi.waitFor(() => expect(line('review:o-ok')).toBe('M500 215H512V520H500'));
	});

	it('hides the dim Then: Next links of a card that is not hovered or focused only with quietNext', async () => {
		graph(flow());
		const link = screen.getByRole('button', { name: 'Then, after Later: Next. Change' });
		expect(link.classList.contains('next-link')).toBe(true);
		expect(document.querySelector('.graph')!.classList.contains('quiet-next')).toBe(false);
		cleanup();

		graph(flow(), { quietNext: true });
		expect(document.querySelector('.graph')!.classList.contains('quiet-next')).toBe(true);
	});
});
