import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import FlowGraph from './FlowGraph.svelte';
import { YIELD_HINT, type ForEach, type Flow, type Row, type StepNode } from './flow';
import type { ForEachCalls } from './ForEachBody.svelte';
import { callKey } from './serverFlow';

// IMM-3228 (ADR 0006 3.5): the Yield toggle on body cards, a nested for-each and a join, and the for-each's summary.

const st = (id: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title: id.toUpperCase(), prompt: '', outcomes: [], ...extra });
const each = (name: string, body?: Row[], extra: Partial<ForEach> = {}): ForEach => ({ stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name, body, ...extra });

const calls = (): ForEachCalls => ({
	workflows: vi.fn(async () => [{ id: 'wf-1', name: 'Implement', inputs: [{ name: 'item' }] }]),
	steps: vi.fn(async () => ['Plan', 'Build']),
	href: (id: string) => `/wf/${id}`,
	open: vi.fn(async () => null),
	create: vi.fn(async () => null)
});

function setup(flow: Flow, extra: Record<string, unknown> = {}) {
	const props = {
		flow,
		onchange: vi.fn(),
		ondelete: vi.fn(),
		onmove: vi.fn(),
		onmoverow: vi.fn(),
		onadd: vi.fn(),
		onrowchange: vi.fn(),
		onforeach: vi.fn(),
		onremoveforeach: vi.fn(),
		ongiveoutcomes: vi.fn(),
		onyield: vi.fn(),
		onrowyield: vi.fn(),
		onunyieldcall: vi.fn(),
		calls: calls(),
		...extra
	};
	const r = render(FlowGraph, props);
	return { ...props, rerender: r.rerender };
}

/** A at the top; Outer's body holds Plan, a gate, a Workflow step, a parallel group of C and D, and Inner holding E. */
const flow = (body: Partial<Record<'plan' | 'gate' | 'wf' | 'join' | 'inner', boolean>> = {}): Flow => ({
	rows: [
		{ id: 'row-1', steps: [st('a')] },
		{
			id: 'row-2',
			steps: [],
			forEach: each('Outer', [
				{ id: 'row-3', steps: [st('plan', { title: 'Plan', ...(body.plan ? { yield: true } : {}) })] },
				{ id: 'row-4', steps: [st('gate', { title: 'Check', kind: 'approval', outcomes: [{ id: 'g1', label: 'Approve', fields: [] }], ...(body.gate ? { yield: true } : {}) })] },
				{ id: 'row-5', steps: [st('wf', { title: 'Implement', kind: 'workflow', callWorkflowId: null, inputMap: {}, ...(body.wf ? { yield: true } : {}) })] },
				{ id: 'row-6', steps: [st('c'), st('d')], mode: 'parallel', ...(body.join ? { joinYield: true } : {}) },
				{ id: 'row-7', steps: [], forEach: each('Inner', [{ id: 'row-8', steps: [st('e')] }], body.inner ? { yield: true } : {}) }
			])
		}
	]
});

describe('the Yield toggle (IMM-3228)', () => {
	afterEach(cleanup);

	it('shows on each body card, pressed while it yields, and sends the flip', async () => {
		const p = setup(flow({ plan: true }));
		const plan = screen.getByRole('button', { name: 'Yield Plan' });
		expect(plan.getAttribute('aria-pressed')).toBe('true');
		for (const name of ['Check', 'Implement', 'C', 'D', 'E']) expect(screen.getByRole('button', { name: `Yield ${name}` }).getAttribute('aria-pressed')).toBe('false');
		await fireEvent.click(plan);
		expect(p.onyield).toHaveBeenLastCalledWith('plan', false);
		await fireEvent.click(screen.getByRole('button', { name: 'Yield Check' }));
		expect(p.onyield).toHaveBeenLastCalledWith('gate', true);
		await fireEvent.click(screen.getByRole('button', { name: 'Yield Implement' }));
		expect(p.onyield).toHaveBeenLastCalledWith('wf', true);
	});

	it('is hidden at the top level: a top-level step, for-each and parallel group have none', () => {
		setup({ rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [st('b'), st('c')], mode: 'parallel' }, { id: 'row-3', steps: [], forEach: each('Top', [{ id: 'row-4', steps: [st('x')] }]) }] });
		expect(screen.queryByRole('button', { name: /^Yield (A|B|C|Top|the join)/ })).toBeNull();
		// The body's step has one.
		expect(screen.getByRole('button', { name: 'Yield X' })).toBeTruthy();
	});

	it('marks a yielding card with the glyph and its tooltip', () => {
		setup(flow({ plan: true, gate: true, wf: true }));
		const marks = screen.getAllByTestId('yield-mark');
		expect(marks).toHaveLength(3);
		expect(marks.every((m) => m.getAttribute('title') === YIELD_HINT)).toBe(true);
		expect(YIELD_HINT).toBe('Adds this step’s output to the for-each’s yields');
	});

	it('toggles a nested for-each’s and a parallel group’s join yield from their frames', async () => {
		const p = setup(flow({ inner: true }));
		const inner = screen.getByRole('button', { name: 'Yield Inner' });
		expect(inner.getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(inner);
		expect(p.onrowyield).toHaveBeenLastCalledWith('row-7', false);
		const join = screen.getByRole('button', { name: 'Yield the join of C, D' });
		expect(join.getAttribute('aria-pressed')).toBe('false');
		await fireEvent.click(join);
		expect(p.onrowyield).toHaveBeenLastCalledWith('row-6', true);
	});

	it('has no join toggle on a sequential group in a body', () => {
		const f = flow();
		const body = f.rows[1].forEach!.body!;
		body[3] = { ...body[3], mode: 'sequential' };
		setup(f);
		expect(screen.queryByRole('button', { name: /^Yield the join/ })).toBeNull();
	});

	it('shows no toggles read-only, but the marks stay', () => {
		setup(flow({ plan: true, join: true, inner: true }), { readonly: true });
		expect(screen.queryByRole('button', { name: /^Yield / })).toBeNull();
		expect(screen.getAllByTestId('yield-mark')).toHaveLength(3);
	});
});

describe('the for-each’s yields summary (IMM-3228)', () => {
	afterEach(cleanup);
	const summaries = () => screen.getAllByTestId('foreach-yields').map((s) => [s.textContent?.trim(), s.classList.contains('none')]);

	it('says Yields nothing, dim, with no yielding step, and names what yields in order', async () => {
		const p = setup(flow());
		expect(summaries()).toEqual([
			['Yields nothing', true],
			['Yields nothing', true]
		]);
		await p.rerender({ flow: flow({ plan: true, wf: true, join: true, inner: true }) });
		expect(summaries()[0]).toEqual(['Yields: Plan, Implement, Join, Inner', false]);
	});

	it('shows none on a call form, whose output is its items', () => {
		setup({ rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [], forEach: each('Each', undefined, { workflowId: 'wf-1' }) }] });
		expect(screen.queryByTestId('foreach-yields')).toBeNull();
	});
});

describe('the call form’s yield (IMM-3228, ADR 0006 3.6)', () => {
	afterEach(cleanup);
	const callFlow = (yields: boolean): Flow => ({
		rows: [
			{ id: 'row-1', steps: [st('a')] },
			{ id: 'row-2', steps: [], forEach: each('Each', [{ id: 'row-3', steps: [st(callKey('row-2'), { title: 'Workflow step', kind: 'workflow', callWorkflowId: 'wf-1', inputMap: {}, ...(yields ? { yield: true } : {}) })] }]) }
		]
	});

	it('draws the call card with a pressed toggle that turns it into a body', async () => {
		const p = setup(callFlow(true));
		const card = screen.getByTestId('call-card');
		const toggle = within(card).getByRole('button', { name: 'Yield Workflow step' });
		expect(toggle.getAttribute('aria-pressed')).toBe('true');
		expect(within(card).getByTestId('yield-mark').getAttribute('title')).toContain('Turn Yield off to make it a body step');
		await fireEvent.click(toggle);
		expect(p.onunyieldcall).toHaveBeenCalledWith('row-2');
	});

	it('once not yielding, draws a body’s Workflow step that says it saves as a body', async () => {
		setup(callFlow(false));
		expect(screen.queryByTestId('call-card')).toBeNull();
		const card = screen.getByTestId('workflow-step-card');
		expect(within(card).getByTestId('call-form-note').textContent).toContain('saves as a body step');
		expect(within(card).getByRole('button', { name: 'Yield Workflow step' }).getAttribute('aria-pressed')).toBe('false');
	});

	it('gives no note to another Workflow step that does not yield', () => {
		setup(flow());
		expect(screen.queryByTestId('call-form-note')).toBeNull();
	});
});

describe('the Yield menu item (IMM-3269)', () => {
	afterEach(cleanup);

	it('is in a body step\'s More actions menu, flips the yield, and is absent at the top level', async () => {
		const p = setup(flow({ plan: true }));
		const cards = screen.getAllByTestId('step-card');
		// The top-level step A has no Yield, in its menu or its toolbar.
		await fireEvent.click(within(cards[0]).getByRole('button', { name: /More actions/ }));
		expect(within(cards[0]).queryByTestId('yield-item')).toBeNull();
		// Plan yields: its menu offers to stop, and clicking sends the flip.
		const plan = cards.find((c) => within(c).queryByRole('button', { name: 'Yield Plan' }))!;
		await fireEvent.click(within(plan).getByRole('button', { name: /More actions/ }));
		const item = within(plan).getByRole('menuitemcheckbox', { name: 'Stop yielding' });
		expect(item.getAttribute('aria-checked')).toBe('true');
		await fireEvent.click(item);
		expect(p.onyield).toHaveBeenLastCalledWith('plan', false);
		// Check does not yield: its menu offers to yield.
		const gate = cards.find((c) => within(c).queryByRole('button', { name: 'Yield Check' }))!;
		await fireEvent.click(within(gate).getByRole('button', { name: /More actions/ }));
		await fireEvent.click(within(gate).getByRole('menuitemcheckbox', { name: 'Yield' }));
		expect(p.onyield).toHaveBeenLastCalledWith('gate', true);
	});

	it('is disabled, saying why, on a step that promotes a variable', async () => {
		const promoted = flow();
		const plan = (promoted.rows[1].forEach!.body![0].steps[0]) as StepNode;
		plan.outcomes = [{ id: 'o1', label: 'Done', fields: [{ id: 'f1', name: 'v', variable: true }] }] as StepNode['outcomes'];
		const p = setup(promoted);
		const card = screen.getAllByTestId('step-card').find((c) => within(c).queryByRole('button', { name: 'Yield Plan' }))!;
		await fireEvent.click(within(card).getByRole('button', { name: /More actions/ }));
		const item = within(card).getByRole('menuitemcheckbox', { name: 'Yield' });
		expect(item.getAttribute('aria-disabled')).toBe('true');
		expect(item.getAttribute('title')).toMatch(/promotes a variable/);
		await fireEvent.click(item);
		expect(p.onyield).not.toHaveBeenCalled();
	});
});
