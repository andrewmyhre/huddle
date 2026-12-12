import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/svelte';
import FlowGraph from './FlowGraph.svelte';
import { DEPTH_HINT, type ForEach, type Flow, type Row, type StepNode } from './flow';
import type { ForEachCalls } from './ForEachBody.svelte';

// IMM-3224: for-each bodies drawn as nested flows, and dragging into and out of them.

const st = (id: string, extra: Partial<StepNode> = {}): StepNode => ({ id, title: id, prompt: '', outcomes: [], ...extra });
const each = (name: string, body?: Row[], extra: Partial<ForEach> = {}): ForEach => ({ stepId: 'a', fieldId: 'f', concurrency: 1, workflowId: null, inputMap: {}, name, body, ...extra });

const calls = (): ForEachCalls => ({
	workflows: vi.fn(async () => [{ id: 'wf-1', name: 'Implement', inputs: [{ name: 'item' }] }]),
	steps: vi.fn(async () => ['Plan', 'Build']),
	href: (id: string) => `/wf/${id}`,
	open: vi.fn(async () => null),
	create: vi.fn(async () => null),
	classic: '/classic'
});

function setup(flow: Flow, extra: Record<string, unknown> = {}) {
	const props = {
		flow,
		onchange: vi.fn(),
		ondelete: vi.fn(),
		onmove: vi.fn(),
		onmoverow: vi.fn(),
		onadd: vi.fn(),
		onaddapproval: vi.fn(),
		onaddworkflow: vi.fn(),
		onrowchange: vi.fn(),
		onforeach: vi.fn(),
		onremoveforeach: vi.fn(),
		ongiveoutcomes: vi.fn(),
		calls: calls(),
		...extra
	};
	render(FlowGraph, props);
	return props;
}

/** Lays the graph out for a drag: each element a box by its data attribute, the rest at nothing. */
function layout(boxes: Record<string, [number, number, number, number]>) {
	vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
		const el = this as HTMLElement;
		const key =
			el.getAttribute('aria-label') === 'Workflow steps'
				? 'graph'
				: el.dataset.body !== undefined
					? `body:${el.dataset.body}`
					: el.dataset.stepId !== undefined
						? `step:${el.dataset.stepId}`
						: el.dataset.rowId !== undefined
							? `row:${el.dataset.rowId}`
							: '';
		const [left, top, right, bottom] = boxes[key] ?? [0, 0, 0, 0];
		return { left, top, right, bottom, width: right - left, height: bottom - top, x: left, y: top, toJSON: () => ({}) } as DOMRect;
	});
}

const press = (el: Element, x: number, y: number) => fireEvent.pointerDown(el, { clientX: x, clientY: y, button: 0, pointerType: 'mouse' });
const moveTo = (x: number, y: number) => fireEvent.pointerMove(window, { clientX: x, clientY: y });
const release = () => fireEvent.pointerUp(window);

describe('for-each bodies drawn as nested flows (IMM-3224)', () => {
	afterEach(() => {
		cleanup();
		vi.restoreAllMocks();
	});

	const nested = (): Flow => ({
		rows: [
			{ id: 'row-1', steps: [st('a')] },
			{ id: 'row-2', steps: [], forEach: each('Outer', [{ id: 'row-3', steps: [st('b'), st('c')], mode: 'sequential' }, { id: 'row-4', steps: [], forEach: each('Inner', [{ id: 'row-5', steps: [st('w', { kind: 'workflow', callWorkflowId: null, inputMap: {} })] }]) }]) },
			{ id: 'row-6', steps: [st('d')] }
		]
	});

	it('draws a body as its own flow: Start, its rows (groups and a nested for-each) and its add buttons', async () => {
		const props = setup(nested());
		const outer = screen.getByRole('list', { name: 'Steps of Outer, run for each item of a missing list' });
		const bodies = screen.getAllByTestId('foreach-body-flow');
		expect(bodies.map((b) => b.dataset.body)).toEqual(['row-2', 'row-4']);
		expect(bodies.map((b) => b.dataset.depth)).toEqual(['1', '2']);
		expect(within(bodies[0]).getAllByText('Start')).toHaveLength(2);
		// The group in the body is a group as at the top level.
		expect(within(outer).getByRole('listitem', { name: 'Sequential group of 2 steps' }).dataset.scope).toBe('row-2');
		// The nested body holds the Workflow step, which has no workflow yet.
		const card = within(bodies[1]).getByTestId('workflow-step-card');
		expect(card.textContent).toContain('Pick a workflow');
		// Each scope adds to itself.
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step to Inner' }));
		expect(props.onadd).toHaveBeenLastCalledWith('row-4');
		await fireEvent.click(screen.getByRole('button', { name: 'Add an approval to Outer' }));
		expect(props.onaddapproval).toHaveBeenLastCalledWith('row-2');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a Workflow step to Outer' }));
		expect(props.onaddworkflow).toHaveBeenLastCalledWith('row-2');
		await fireEvent.click(screen.getByRole('button', { name: '+ Add step' }));
		expect(props.onadd).toHaveBeenLastCalledWith(null);
		// IMM-3226: at the top level too, now that a save writes Workflow steps.
		await fireEvent.click(screen.getByRole('button', { name: '+ Workflow step' }));
		expect(props.onaddworkflow).toHaveBeenLastCalledWith(null);
	});

	it('shows an empty body as a drop target, beside the picker for the call form', () => {
		setup({ rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [], forEach: each('Each') }] });
		expect(screen.getByTestId('body-drop').textContent).toContain('Drop steps here');
		expect(screen.getByText('Pick a workflow to run for each item')).toBeTruthy();
	});

	it('shows the call form as the body’s one Workflow card, yielding, with Open and no drop target', async () => {
		setup({ rows: [{ id: 'row-1', steps: [st('a')] }, { id: 'row-2', steps: [], forEach: each('Each', undefined, { workflowId: 'wf-1', inputMap: { item: '{{item}}' } }) }] });
		const card = screen.getByTestId('call-card');
		expect(card.textContent).toContain('Workflow');
		expect(card.textContent).toContain('Yields');
		expect(await within(card).findByText('Implement')).toBeTruthy();
		expect(within(card).getByRole('link', { name: 'Open' }).getAttribute('href')).toBe('/wf/wf-1');
		expect(screen.queryByTestId('body-drop')).toBeNull();
	});

	it('shows a Workflow step’s called workflow by name, with Open, and Yields when it yields', async () => {
		setup({ rows: [{ id: 'row-1', steps: [], forEach: each('Each', [{ id: 'row-2', steps: [st('w', { kind: 'workflow', callWorkflowId: 'wf-1', inputMap: {}, yield: true })] }]) }] });
		const card = screen.getByTestId('workflow-step-card');
		expect(await within(card).findByText('Implement')).toBeTruthy();
		expect(within(card).getByRole('link', { name: 'Open' }).getAttribute('href')).toBe('/wf/wf-1');
		expect(card.textContent).toContain('Yields');
	});

	it('only reads a body when read-only: no adds, no drop target, no grips', () => {
		setup(nested(), { readonly: true });
		expect(screen.getAllByTestId('foreach-body-flow')).toHaveLength(2);
		expect(screen.queryByRole('button', { name: /Add/ })).toBeNull();
		expect(screen.queryByRole('button', { name: /^Drag/ })).toBeNull();
	});

	it('gives containers a grip that names them', () => {
		setup(nested());
		expect(screen.getByRole('button', { name: 'Drag Outer to move it' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Drag Inner to move it' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Drag Group of 2 steps to move it' })).toBeTruthy();
	});
});

describe('dragging into and out of bodies (IMM-3224)', () => {
	afterEach(() => {
		cleanup();
		vi.restoreAllMocks();
	});

	// a at the top (y 0-100); the for-each row-2 (y 140-700) whose body (y 200-680) holds b (300-400); d (740-840).
	const flow = (): Flow => ({
		rows: [
			{ id: 'row-1', steps: [st('a')] },
			{ id: 'row-2', steps: [], forEach: each('Each', [{ id: 'row-3', steps: [st('b')] }]) },
			{ id: 'row-4', steps: [st('d')] }
		]
	});
	const boxes: Record<string, [number, number, number, number]> = {
		graph: [0, 0, 600, 900],
		'row:row-1': [200, 0, 400, 100],
		'step:a': [200, 0, 400, 100],
		'row:row-2': [100, 140, 500, 700],
		'body:row-2': [150, 200, 450, 680],
		'row:row-3': [200, 300, 400, 400],
		'step:b': [200, 300, 400, 400],
		'row:row-4': [200, 740, 400, 840],
		'step:d': [200, 740, 400, 840]
	};

	it('drops a top-level step into a body, as its last row', async () => {
		layout(boxes);
		const props = setup(flow());
		await press(screen.getByRole('button', { name: 'Drag a to group or move it' }), 300, 50);
		await moveTo(300, 600);
		await release();
		expect(props.onmove).toHaveBeenCalledWith('a', { kind: 'row', before: null, scope: 'row-2' });
	});

	it('drops a body step out to the top level', async () => {
		layout(boxes);
		const props = setup(flow());
		await press(screen.getByRole('button', { name: 'Drag b to group or move it' }), 300, 350);
		await moveTo(300, 720);
		await release();
		expect(props.onmove).toHaveBeenCalledWith('b', { kind: 'row', before: 'row-4' });
	});

	it('previews the drop in the body while dragging', async () => {
		layout(boxes);
		setup(flow());
		await press(screen.getByRole('button', { name: 'Drag d to group or move it' }), 300, 790);
		await moveTo(300, 250);
		const body = screen.getByTestId('foreach-body-flow');
		// The slot where d will land is in the body, before b.
		const cells = [...body.querySelectorAll<HTMLElement>('[data-step-id]')].map((c) => c.dataset.stepId);
		expect(cells).toEqual(['d', 'b']);
		expect(body.querySelector('[data-slot]')).not.toBeNull();
		await fireEvent.keyDown(window, { key: 'Escape' });
	});

	it('moves a container by its grip into a body', async () => {
		layout({ ...boxes, 'row:row-5': [100, 860, 500, 900], 'body:row-5': [0, 0, 0, 0] });
		const f = flow();
		f.rows.push({ id: 'row-5', steps: [], forEach: each('Other') });
		const props = setup(f);
		await press(screen.getByRole('button', { name: 'Drag Other to move it' }), 300, 870);
		await moveTo(300, 250);
		await release();
		expect(props.onmoverow).toHaveBeenCalledWith('row-5', { kind: 'row', before: 'row-3', scope: 'row-2' });
	});

	it('refuses a container drop that nests too deep, saying why', async () => {
		// Four bodies deep, the deepest at y 200-680; a top-level for-each with a body of its own at y 740-840.
		let rows: Row[] = [{ id: 'row-z', steps: [st('z')] }];
		for (let d = 4; d >= 1; d--) rows = [{ id: `fe-${d}`, steps: [], forEach: each(`Level ${d}`, rows) }];
		const f: Flow = { rows: [...rows, { id: 'row-x', steps: [], forEach: each('Extra') }] };
		layout({ graph: [0, 0, 600, 900], 'body:fe-4': [150, 200, 450, 680], 'row:row-x': [100, 740, 500, 840] });
		const props = setup(f);
		await press(screen.getByRole('button', { name: 'Drag Extra to move it' }), 300, 750);
		await moveTo(300, 400);
		expect(screen.getByTestId('drop-hint').textContent).toBe(DEPTH_HINT);
		expect(screen.getByRole('status').textContent).toBe(DEPTH_HINT);
		await release();
		expect(props.onmoverow).not.toHaveBeenCalled();
	});
});
