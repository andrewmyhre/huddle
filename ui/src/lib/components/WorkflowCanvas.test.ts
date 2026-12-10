import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import WorkflowCanvas from './WorkflowCanvas.svelte';
import { ApiError } from '$lib/api';
import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { workflowGroupsRegistry, type WorkflowGroup, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
import { workflowLinksRegistry, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';

// The canvas graph editor (IMM-3038), on Svelte Flow (IMM-3168). The registries are replaced. Svelte Flow draws the
// nodes and edges under happy-dom once it can measure them, which happy-dom cannot: a narrow stub below measures every
// element at a fixed size (and so puts every handle at one point, which is fine: the tests read what is drawn and
// what is written, never where). A drag cannot be performed under happy-dom either (Svelte Flow's drag and its
// connection line read layout), so the canvas's handlers are called with the arguments Svelte Flow gives them: the
// mock of SvelteFlow below keeps the props the canvas passed it.

const flowSpy = vi.hoisted(() => ({ props: null as Record<string, any> | null }));
vi.mock('@xyflow/svelte', async () => {
	const actual = await vi.importActual<typeof import('@xyflow/svelte')>('@xyflow/svelte');
	const SvelteFlow = (anchor: unknown, props: Record<string, any>) => {
		flowSpy.props = props;
		return (actual.SvelteFlow as any)(anchor, props);
	};
	return { ...actual, SvelteFlow };
});

// The ceiling read (IMM-3094) is the Admin's: anyone else gets no hint, and a test must not reach the network.
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMe: vi.fn().mockResolvedValue(null),
		getResourceCeiling: vi.fn().mockRejectedValue(new Error('not the Admin')) };
});
vi.mock('$lib/api/workflowSteps', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowStepsRegistry: vi.fn() };
});
vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn(() => ({ list: vi.fn(async () => workflowList) })) };
});
vi.mock('$lib/api/workflowLinks', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowLinksRegistry: vi.fn() };
});
vi.mock('$lib/api/workflowGroups', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowGroupsRegistry: vi.fn() };
});

/** Svelte Flow measures a node when its ResizeObserver fires and the element has a size; happy-dom has neither. */
class MeasuringResizeObserver {
	constructor(private cb: ResizeObserverCallback) {}
	observe(el: Element) {
		this.cb([{ target: el } as ResizeObserverEntry], this as unknown as ResizeObserver);
	}
	unobserve() {}
	disconnect() {}
}
const sizeOf = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetWidth');
const sizeOfH = Object.getOwnPropertyDescriptor(HTMLElement.prototype, 'offsetHeight');
beforeAll(() => {
	vi.stubGlobal('ResizeObserver', MeasuringResizeObserver);
	Object.defineProperty(HTMLElement.prototype, 'offsetWidth', { configurable: true, get: () => 100 });
	Object.defineProperty(HTMLElement.prototype, 'offsetHeight', { configurable: true, get: () => 100 });
});
afterAll(() => {
	vi.unstubAllGlobals();
	if (sizeOf) Object.defineProperty(HTMLElement.prototype, 'offsetWidth', sizeOf);
	else delete (HTMLElement.prototype as any).offsetWidth;
	if (sizeOfH) Object.defineProperty(HTMLElement.prototype, 'offsetHeight', sizeOfH);
	else delete (HTMLElement.prototype as any).offsetHeight;
});

const stepsMock = vi.mocked(workflowStepsRegistry);
const linksMock = vi.mocked(workflowLinksRegistry);
const ORG = '33333333-3333-4333-8333-333333333333';
const WF = '11111111-1111-4111-8111-111111111111';
const step = (over: Partial<WorkflowStep> = {}): WorkflowStep =>
	({
		id: 's1',
		workflow_id: WF,
		name: 'Code',
		prompt: 'write the change',
		answers: [
			{ id: 'a-done', label: 'done', condition: 'when the change is finished' },
			{ id: 'a-stuck', label: 'stuck', condition: '' }
		],
		skill: '',
		position: 0,
		canvas_x: 100,
		canvas_y: 100,
		...over
	}) as WorkflowStep;
const two = () => [step(), step({ id: 's2', name: 'Check', prompt: '', answers: [], position: 1, canvas_x: 700, canvas_y: 100 })];


const groupsMock = vi.mocked(workflowGroupsRegistry);
const grp = (over: Partial<WorkflowGroup> = {}): WorkflowGroup => ({ id: 'g1', workflow_id: WF, label: 'Plan', color: 'blue', created_by: 'u1', updated_by: 'u1', created_at: '2026-12-01T00:00:00Z', updated_at: '2026-12-01T00:00:00Z', ...over }) as WorkflowGroup;
/** The groups of the workflow (IMM-3170): none unless a test lists some. */
function stubGroups(list: WorkflowGroup[] = [], over: Partial<WorkflowGroupsRegistry> = {}) {
	const reg: WorkflowGroupsRegistry = {
		list: vi.fn(async () => list),
		create: vi.fn(async (b) => grp({ id: 'g-new', label: b.label, color: b.color ?? 'gray' })),
		patch: vi.fn(async (id, b) => grp({ id, ...b })),
		remove: vi.fn(async () => undefined),
		...over
	};
	groupsMock.mockReturnValue(reg);
	return reg;
}

const linkRow = (over: Partial<WorkflowStepLink>): WorkflowStepLink => ({ id: 'l1', workflow_id: WF, from_step_id: 's1', answer_id: 'a-done', to_step_id: 's2', ...over }) as WorkflowStepLink;
let linkList: WorkflowStepLink[];
let workflowList: unknown[] = [];
function stub(over: Partial<WorkflowStepsRegistry> = {}, linkOver: Partial<WorkflowLinksRegistry> = {}, validation: { ok: boolean; warnings: { kind: string; step_id: string; message: string }[] } = { ok: true, warnings: [] }) {
	const links: WorkflowLinksRegistry = {
		list: vi.fn(async () => ({ links: linkList, validation: validation as never })),
		set: vi.fn(async (from, answer, to) => linkRow({ id: 'new', from_step_id: from, answer_id: answer, to_step_id: to })),
		remove: vi.fn(async () => undefined),
		...linkOver
	};
	linksMock.mockReturnValue(links);
	stubGroups();
	const reg: WorkflowStepsRegistry = {
		list: vi.fn(async () => two()),
		create: vi.fn(async (b) => step({ id: 's3', name: b.name })),
		patch: vi.fn(async (id, b) => step({ id, name: b.name ?? 'x' })),
		remove: vi.fn(async () => undefined),
		setLayout: vi.fn(async () => two()),
		...over
	};
	stepsMock.mockReturnValue(reg);
	return { reg, links };
}

const mount = (canManage: boolean, extra: Record<string, unknown> = {}) => render(WorkflowCanvas, { orgID: ORG, workflowID: WF, canManage, ...extra });
const ready = async () => await screen.findByTestId('graph');
const node = (selector: string) => {
	const el = document.querySelector(selector) as HTMLElement;
	expect(el).toBeTruthy();
	return el;
};
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);

// ---- what Svelte Flow does, as the canvas sees it ----------------------------------------------------------------
const flow = () => flowSpy.props as Record<string, any>;
const flowNode = (id: string) => (flow().nodes as any[]).find((n) => n.id === id);
const flowEdge = (id: string) => (flow().edges as any[]).find((e) => e.id === id);
const mouse = (target?: Element) => ({ target: target ?? null }) as unknown as MouseEvent;
/** A drop on an input handle: Svelte Flow calls onbeforeconnect with the connection, and the canvas makes the write itself. */
const connect = (source: string, sourceHandle: string, target: string) => flow().onbeforeconnect({ source, sourceHandle, target, targetHandle: 'in' });
/** A drag from an output ended on nothing (or on a card, with `over`): Svelte Flow reports the end. */
const dropOnEmpty = (nodeId: string, handleId: string, x: number, y: number, over?: Element) => {
	flow().onconnectstart?.(mouse(), { nodeId, handleId, handleType: 'source' });
	flow().onconnectend(mouse(over), { isValid: false, toHandle: null, toNode: null, fromHandle: { nodeId, id: handleId, type: 'source' }, to: { x, y } });
};
const select = async () => await fireEvent.click(screen.getByRole('button', { name: 'Link from done of Code to Check' }));
/** Drag an end of a link and drop it on a handle (or on nothing, when `to` is a point). */
function dragEnd(linkId: string, end: 'source' | 'target', to: { source: string; sourceHandle: string; target: string } | { x: number; y: number }, over?: Element) {
	const old = flowEdge(linkId);
	flow().onreconnectstart(mouse(), old, end);
	if ('x' in to) {
		flow().onconnectend(mouse(over), { isValid: false, toHandle: null, toNode: null, fromHandle: { nodeId: end === 'target' ? old.source : old.target, id: end === 'target' ? old.sourceHandle : old.targetHandle, type: end === 'target' ? 'source' : 'target' }, to });
		flow().onreconnectend(mouse(over), old, end === 'target' ? 'source' : 'target', { isValid: false, toHandle: null, toNode: null, to });
	} else {
		flow().onbeforereconnect({ ...old, ...to, targetHandle: 'in' }, old);
		flow().onreconnectend(mouse(), old, end === 'target' ? 'source' : 'target', { isValid: true, toHandle: {}, toNode: {}, to: { x: 0, y: 0 } });
	}
}

beforeEach(() => {
	vi.clearAllMocks();
	linkList = [];
	workflowList = [];
	flowSpy.props = null;
});
afterEach(cleanup);

describe('rendering', () => {
	it('draws a card per step with its name, prompt preview, an input handle, an output per answer and Any last, and a link as a line', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		expect((screen.getByLabelText('Name of step 1') as HTMLInputElement).value).toBe('Code');
		expect(screen.getByText('write the change')).toBeTruthy();
		const outs = [...document.querySelectorAll('[data-card="s1"] [data-node="out"]')].map((n) => (n as HTMLElement).dataset.answer);
		expect(outs).toEqual(['a-done', 'a-stuck', 'any']);
		expect(document.querySelectorAll('[data-node="in"][data-step="s2"]').length).toBe(1);
		await waitFor(() => expect(document.querySelectorAll('[data-link="l1"]').length).toBe(1));
		// The Start node replaces the first step's chip and Make first; it is linked to the first step.
		expect(document.querySelectorAll('[data-start]').length).toBe(1);
		expect(document.querySelectorAll('[data-link="edge-start"]').length).toBe(1);
		expect(screen.queryByRole('button', { name: /^Make first/ })).toBeNull();
		expect(screen.getByRole('button', { name: 'Output Any of Code' })).toBeTruthy();
	});

	it('builds the flow from Svelte Flow node and edge types: a card per step, a link per linked output', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: null, to_step_id: 's2' })];
		stub();
		mount(true);
		await ready();
		expect(flow().nodes.map((n: any) => [n.id, n.type])).toEqual([['__start', 'start'], ['s1', 'prompt'], ['s2', 'prompt']]);
		expect(flow().edges.map((e: any) => [e.id, e.source, e.sourceHandle, e.target, e.targetHandle, e.type])).toEqual([
			['edge-start', '__start', 'out', 's1', 'in', 'link'],
			['l1', 's1', 'a-done', 's2', 'in', 'link'],
			['l2', 's1', 'any', 's2', 'in', 'link']
		]);
		// Only the handle starts a move, so the rest of a card stays selectable.
		expect(flowNode('s1').dragHandle).toBe('.handle');
	});

	it('keeps the theme: no dot grid, and the editor is a surface with a light border', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		expect(canvas.querySelector('.svelte-flow__background')).toBeNull();
		expect(canvas.querySelector('.svelte-flow__minimap, .svelte-flow__controls')).toBeNull();
	});

	it('shows the server’s warnings on the card they are about', async () => {
		stub({}, {}, { ok: false, warnings: [{ kind: 'no_exit', step_id: 's2', message: 'Check has no way out' }] });
		mount(false);
		await ready();
		expect(within(document.querySelector('[data-card="s2"]') as HTMLElement).getByText('Check has no way out')).toBeTruthy();
		expect(document.querySelector('[data-card="s1"] .card-warning')).toBeNull();
	});

	it('lays out unplaced steps by depth from the first step, and never moves a placed one', async () => {
		linkList = [linkRow({})];
		stub({ list: vi.fn(async () => [step({ canvas_x: null, canvas_y: null }), step({ id: 's2', name: 'Check', answers: [], position: 1, canvas_x: null, canvas_y: null }), step({ id: 's3', name: 'Placed', answers: [], position: 2, canvas_x: 5, canvas_y: 7 })]) });
		mount(false);
		await ready();
		expect(flowNode('s1').position.x).toBe(0);
		expect(flowNode('s2').position.x).toBeGreaterThan(flowNode('s1').position.x);
		expect(flowNode('s3').position).toEqual({ x: 5, y: 7 });
	});
});

describe('answers', () => {
	it('adds an answer with its condition from the + button, keeping the existing answers by id', async () => {
		const { reg } = stub({ patch: vi.fn(async (id) => step({ id, answers: [...step().answers!, { id: 'a-new', label: 'blocked', condition: 'when it cannot go on' }] })) });
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Code' }));
		await fireEvent.input(screen.getByLabelText('Label'), { target: { value: 'blocked' } });
		await fireEvent.input(screen.getByLabelText(/^Condition/), { target: { value: 'when it cannot go on' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect(reg.patch).toHaveBeenCalledWith('s1', {
			answers: [
				{ id: 'a-done', label: 'done' },
				{ id: 'a-stuck', label: 'stuck' },
				{ label: 'blocked', condition: 'when it cannot go on' }
			]
		});
	});

	it('adding an answer on the graph sends no target, shows no follow-step select and marks the new output', async () => {
		const withNew = step({ answers: [...step().answers!, { id: 'a-new', label: 'blocked', condition: '' }] });
		let added = false;
		const { reg, links } = stub({
			patch: vi.fn(async () => ((added = true), withNew)),
			list: vi.fn(async () => (added ? [withNew, two()[1]] : two()))
		});
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Code' }));
		expect(screen.queryByLabelText(/Next step/)).toBeNull();
		await fireEvent.input(screen.getByLabelText('Label'), { target: { value: 'blocked' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect(links.set).not.toHaveBeenCalled();
		await waitFor(() => expect(node('[data-answer="a-new"]').classList.contains('fresh')).toBe(true));
		expect(node('[data-answer="a-done"]').classList.contains('fresh')).toBe(false);
	});

	it('the new-answer note says where an unlinked answer goes: Any’s target, or the end when Any is unlinked', async () => {
		linkList = [];
		stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Code' }));
		expect(screen.getByText(/Until then the run ends here\./)).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		cleanup();
		linkList = [linkRow({ id: 'any1', answer_id: null, to_step_id: 's2' })];
		stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Code' }));
		expect(screen.getByText(/Until then it follows Any \(Check\)\./)).toBeTruthy();
	});

	it('an existing output keeps its Next steps picker in its own dialog', async () => {
		stub();
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		expect(screen.getByRole('group', { name: 'Next steps' })).toBeTruthy();
		expect(screen.getByRole('checkbox', { name: 'Check' })).toBeTruthy();
	});

	it('tapping an output opens its label, condition and delete; removing sends the other answers only', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		expect((screen.getByLabelText('Label') as HTMLInputElement).value).toBe('done');
		expect((screen.getByLabelText(/^Condition/) as HTMLTextAreaElement).value).toBe('when the change is finished');
		await fireEvent.click(screen.getByRole('button', { name: 'Remove answer' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { answers: [{ id: 'a-stuck', label: 'stuck' }] }));
	});

	it('the Enter key on an output opens the same dialog', async () => {
		stub();
		mount(true);
		await ready();
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Output done of Code' }), { key: 'Enter' });
		expect(screen.getByRole('alertdialog', { name: 'Answer done of Code' })).toBeTruthy();
	});

	it('a click that ends a link drag is not a tap: it opens no dialog', async () => {
		stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-done"]');
		flow().onconnectstart(mouse(), { nodeId: 's1', handleId: 'a-done', handleType: 'source' });
		flow().onconnectend(mouse(), { isValid: true, toHandle: {}, toNode: {}, fromHandle: { nodeId: 's1', id: 'a-done', type: 'source' }, to: { x: 0, y: 0 } });
		await fireEvent.click(out);
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('gives Any no remove, label or condition', async () => {
		stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Output Any of Code' }));
		expect(screen.getByRole('alertdialog', { name: 'Any of Code' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Remove answer' })).toBeNull();
		expect(screen.queryByLabelText('Label')).toBeNull();
	});
});

describe('links', () => {
	it('dropping an output on another card’s input handle creates the link with the right ids, and adds no edge of its own', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		expect(connect('s1', 'a-stuck', 's2')).toBeNull();
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		expect(links.set).toHaveBeenCalledTimes(1);
	});

	it('an Any output links with a null answer id', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		connect('s1', 'any', 's2');
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', null, 's2'));
	});

	it('tapping a link offers Remove link, which deletes that link', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		await select();
		await fireEvent.click(screen.getByRole('button', { name: 'Remove link' }));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l1'));
	});

	it('the Enter key on a link selects it', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		await fireEvent.keyDown(screen.getByRole('button', { name: 'Link from done of Code to Check' }), { key: 'Enter' });
		expect(screen.getByRole('button', { name: 'Remove link' })).toBeTruthy();
	});

	it('the output’s dialog picks the target without dragging', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Check' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's2'));
	});

	it('shows the server’s words when a link is refused', async () => {
		stub({}, { set: vi.fn(async () => Promise.reject(problem(422, 'cannot link across workflows'))) });
		mount(true);
		await ready();
		connect('s1', 'a-done', 's2');
		expect((await screen.findByRole('alert')).textContent).toContain('cannot link across workflows');
	});
});

describe('positions', () => {
	it('moving a card by its handle saves the new place with one layout call', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 200, y: 180 } } });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(1));
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's1', x: 200, y: 180 }]);
	});

	it('several moves inside the quiet period go in one request', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 200, y: 180 } } });
		flow().onnodedragstop({ targetNode: { id: 's2', position: { x: 900, y: 80 } } });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(1));
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's1', x: 200, y: 180 }, { id: 's2', x: 900, y: 80 }]);
	});

	it('a card dropped where it was writes nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 100, y: 100 } } });
		await new Promise((r) => setTimeout(r, 600));
		expect(reg.setLayout).not.toHaveBeenCalled();
	});

	it('moves only start from the handle, and not before the tap threshold', async () => {
		stub();
		mount(true);
		await ready();
		expect(flow().nodeDragThreshold).toBe(6);
		expect(flow().connectionDragThreshold).toBe(6);
		expect(flowNode('s1').dragHandle).toBe('.handle');
		expect(flowNode('s1').draggable).toBe(true);
	});

	it('on a refused layout (422) shows the server’s words, refetches the steps and puts the card back', async () => {
		const { reg } = stub({ setLayout: vi.fn(async () => Promise.reject(problem(422, 'a step is not of this workflow'))) });
		mount(true);
		await ready();
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 150, y: 150 } } });
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
		expect((await screen.findByRole('alert')).textContent).toContain('a step is not of this workflow');
		expect(flowNode('s1').position).toEqual({ x: 100, y: 100 });
	});
});

describe('steps', () => {
	it('edits the name inline', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.change(screen.getByLabelText('Name of step 1'), { target: { value: 'Build' } });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { name: 'Build' }));
	});

	it('refuses an empty name and puts the old one back', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const input = screen.getByLabelText('Name of step 1') as HTMLInputElement;
		await fireEvent.change(input, { target: { value: '   ' } });
		expect(reg.patch).not.toHaveBeenCalled();
		expect(input.value).toBe('Code');
		expect((await screen.findByRole('alert')).textContent).toContain('Give the step a name.');
	});

	it('opens the prompt in a dialog with a 20000 character limit and saves it', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[0]);
		const box = screen.getByLabelText('Prompt') as HTMLTextAreaElement;
		expect(box.maxLength).toBe(20000);
		await fireEvent.input(box, { target: { value: 'new prompt' } });
		await fireEvent.change(screen.getByLabelText(/^Profile/), { target: { value: '__other__' } });
		await fireEvent.input(screen.getByLabelText('Profile (optional) name'), { target: { value: ' reviewer ' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save prompt' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { prompt: 'new prompt', skill: '', profile: 'reviewer' }));
	});

	it('declares the outputs of a step in the prompt dialog, with a type menu and no JSON (IMM-3176)', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[0]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output' }));
		await fireEvent.input(screen.getByLabelText('Output 1 label'), { target: { value: 'Issue ids' } });
		await fireEvent.change(screen.getByLabelText('Output 1 type'), { target: { value: 'text_list' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output' }));
		await fireEvent.input(screen.getByLabelText('Output 2 label'), { target: { value: 'Ready' } });
		await fireEvent.change(screen.getByLabelText('Output 2 type'), { target: { value: 'yes_no' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save prompt' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		expect((reg.patch as ReturnType<typeof vi.fn>).mock.calls[0][1].output_fields).toEqual([
			{ name: 'issue_ids', label: 'Issue ids', type: 'text_list', description: '' },
			{ name: 'ready', label: 'Ready', type: 'yes_no', description: '' }
		]);
	});

	it('offers the workflow inputs when {{ is typed in the prompt dialog, and Escape closes the list before the dialog', async () => {
		const { reg } = stub();
		mount(true, { inputs: [{ name: 'issue', label: 'Issue id', required: true, description: '' }] });
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[0]);
		const box = screen.getByLabelText('Prompt') as HTMLTextAreaElement;
		box.value = 'Fix {{';
		box.setSelectionRange(6, 6);
		await fireEvent.input(box);
		await fireEvent.keyDown(box, { key: 'Escape' });
		expect(box.getAttribute('aria-expanded')).toBe('false');
		expect(screen.getByRole('button', { name: 'Save prompt' })).toBeTruthy();
		box.setSelectionRange(6, 6);
		await fireEvent.input(box);
		await fireEvent.keyDown(box, { key: 'Enter' });
		expect(box.value).toBe('Fix {{issue}}');
		await fireEvent.click(screen.getByRole('button', { name: 'Save prompt' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', expect.objectContaining({ prompt: 'Fix {{issue}}' })));
	});

	it('adds a step from an empty workflow', async () => {
		const { reg } = stub({ list: vi.fn(async () => []) });
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'Step 1' }));
	});
});

describe('a reader', () => {
	it('sees the graph with no edit controls and no connectable handles', async () => {
		linkList = [linkRow({})];
		stub();
		mount(false);
		await ready();
		expect(screen.getByText('Code')).toBeTruthy();
		expect(screen.queryByRole('textbox')).toBeNull();
		for (const name of [/Add a step/, /Add an answer/, /Edit prompt/, /Make first/, /Delete/, /^Output/, /^Move/, /^Remove/]) expect(screen.queryByRole('button', { name })).toBeNull();
		expect(document.querySelector('[data-handle]')).toBeNull();
		// The handles are there only as the anchors the lines run to: none can start or take a link.
		expect(document.querySelectorAll('.svelte-flow__handle').length).toBeGreaterThan(0);
		expect(document.querySelectorAll('.svelte-flow__handle.connectable, .svelte-flow__handle.connectionindicator').length).toBe(0);
		// Pan and zoom stay, as they change nothing.
		expect(screen.getByRole('button', { name: 'Fit' })).toBeTruthy();
	});

	it('cannot drag, connect or select a link, so nothing is written', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(false);
		await ready();
		expect(flow().nodesDraggable).toBe(false);
		expect(flow().nodesConnectable).toBe(false);
		expect(flowNode('s1').draggable).toBe(false);
		expect(flowNode('s1').connectable).toBe(false);
		expect(flowNode('__start').draggable).toBe(false);
		expect(flowEdge('l1').focusable).toBe(false);
		// Even if Svelte Flow reported a gesture, the canvas writes nothing for a reader.
		connect('s1', 'a-done', 's2');
		dropOnEmpty('s1', 'a-done', 900, 500);
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 5, y: 5 } } });
		flow().onedgeclick({ edge: flowEdge('l1'), event: mouse() });
		await new Promise((r) => setTimeout(r, 600));
		expect(links.set).not.toHaveBeenCalled();
		expect(reg.setLayout).not.toHaveBeenCalled();
		expect(reg.create).not.toHaveBeenCalled();
		expect(document.querySelectorAll('[data-relink]').length).toBe(0);
		expect(screen.queryByRole('button', { name: 'Remove link' })).toBeNull();
	});
});

describe('the view', () => {
	it('opens fitted, is bounded in zoom and does not zoom on a double-click (that creates a step)', async () => {
		stub();
		mount(true);
		await ready();
		expect(flow().fitView).toBe(true);
		expect(flow().minZoom).toBe(0.25);
		expect(flow().maxZoom).toBe(2);
		expect(flow().zoomOnDoubleClick).toBe(false);
		expect(flow().deleteKey).toBeNull();
	});
});

describe('review fixes', () => {
	it('shows a refused prompt save inside the open dialog, in the server’s words', async () => {
		stub({ patch: vi.fn(async () => Promise.reject(problem(422, 'prompt is too long'))) });
		mount(true);
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[0]);
		await fireEvent.click(screen.getByRole('button', { name: 'Save prompt' }));
		const dialog = await screen.findByRole('alertdialog');
		expect((await within(dialog).findByRole('alert')).textContent).toContain('prompt is too long');
	});

	it('shows a refused answer save inside its dialog', async () => {
		stub({ patch: vi.fn(async () => Promise.reject(problem(422, 'label already used'))) });
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add an answer to Code' }));
		await fireEvent.input(screen.getByLabelText('Label'), { target: { value: 'x' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect((await within(await screen.findByRole('alertdialog')).findByRole('alert')).textContent).toContain('label already used');
	});

	it('a rename keeps the page mounted and an unsaved move', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const view = screen.getByTestId('graph');
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 130, y: 130 } } });
		await fireEvent.change(screen.getByLabelText('Name of step 1'), { target: { value: 'Build' } });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
		expect(screen.getByTestId('graph')).toBe(view);
		expect(flowNode('s1').position).toEqual({ x: 130, y: 130 });
	});

	it('sends a move still waiting for its save when the view is left', async () => {
		const { reg } = stub();
		const r = mount(true);
		await ready();
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 120, y: 110 } } });
		r.unmount();
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's1', x: 120, y: 110 }]);
	});

	it('takes a drop within 44 screen pixels of a handle at any zoom', async () => {
		stub();
		mount(true);
		await ready();
		// Svelte Flow reads the radius in world pixels, so it grows as the view zooms out.
		flow().viewport = { x: 0, y: 0, zoom: 1 };
		await waitFor(() => expect(flow().connectionRadius).toBe(44));
		flow().viewport = { x: 0, y: 0, zoom: 0.5 };
		await waitFor(() => expect(flow().connectionRadius).toBe(88));
	});
});

// IMM-3042: the polish pass. Each test names the change it pins.
describe('creating on the canvas', () => {
	const pane = () => node('.svelte-flow__pane');

	it('double-clicking empty canvas creates a step with its input handle at that point, then saves its place', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		flow().viewport = { x: 0, y: 0, zoom: 1 };
		await fireEvent.dblClick(pane(), { clientX: 900, clientY: 500 });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(1));
		expect(reg.create).toHaveBeenCalledTimes(1);
		expect(reg.create).toHaveBeenCalledWith({ name: 'Step 3' });
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 900, y: 500 - 26 }]);
		expect(links.set).not.toHaveBeenCalled();
	});

	it('a double-click on a card, or by a reader, creates nothing', async () => {
		const { reg } = stub();
		const r = mount(true);
		await ready();
		await fireEvent.dblClick(node('[data-card="s1"]'), { clientX: 150, clientY: 150 });
		expect(reg.create).not.toHaveBeenCalled();
		r.unmount();
		mount(false);
		await ready();
		await fireEvent.dblClick(pane(), { clientX: 900, clientY: 500 });
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('dragging an output to empty canvas creates a step there, linked from that output: one create, one link, one layout write', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		dropOnEmpty('s1', 'a-stuck', 1500, 300);
		await waitFor(() => expect(links.set).toHaveBeenCalledTimes(1));
		expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's3');
		expect(reg.create).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 1500, y: 274 }]);
	});

	it('Any dragged to empty canvas links with a null answer id', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		dropOnEmpty('s1', 'any', 1500, 300);
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', null, 's3'));
	});

	it('dropping an output on a card, on a handle that refuses it, or after a link was made creates nothing', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		dropOnEmpty('s1', 'a-done', 200, 200, node('[data-card="s1"]'));
		flow().onconnectend(mouse(), { isValid: true, toHandle: {}, toNode: {}, fromHandle: { nodeId: 's1', id: 'a-done', type: 'source' }, to: { x: 1, y: 1 } });
		flow().onconnectend(mouse(), { isValid: false, toHandle: { nodeId: 's1', id: 'in', type: 'target' }, toNode: {}, fromHandle: { nodeId: 's1', id: 'a-done', type: 'source' }, to: { x: 1, y: 1 } });
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.create).not.toHaveBeenCalled();
		expect(links.set).not.toHaveBeenCalled();
	});
});

describe('the Start node', () => {
	it('dragging its output to a card makes that card first through position 0', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		connect('__start', 'out', 's2');
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s2', { position: 0 }));
		expect(reg.patch).toHaveBeenCalledTimes(1);
	});

	it('dragging it to the card that is already first writes nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		connect('__start', 'out', 's1');
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.patch).not.toHaveBeenCalled();
	});

	it('dragging it to empty canvas creates a step there and makes it first', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		dropOnEmpty('__start', 'out', 1500, 300);
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { position: 0 }));
		expect(reg.create).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 1500, y: 274 }]);
	});

	it('is moved by its body and its place is kept in this browser, per workflow', async () => {
		localStorage.removeItem(`huddle.workflow-start.${WF}`);
		const { reg } = stub();
		mount(true);
		await ready();
		const x0 = flowNode('__start').position.x;
		const y0 = flowNode('__start').position.y;
		expect(flowNode('__start').dragHandle).toBeUndefined();
		flow().onnodedragstop({ targetNode: { id: '__start', position: { x: x0 + 50, y: y0 + 30 } } });
		expect(JSON.parse(localStorage.getItem(`huddle.workflow-start.${WF}`) ?? 'null')).toEqual({ x: x0 + 50, y: y0 + 30 });
		await waitFor(() => expect(flowNode('__start').position).toEqual({ x: x0 + 50, y: y0 + 30 }));
		// It has no row: nothing was written to the server.
		expect(reg.setLayout).not.toHaveBeenCalled();
		expect(reg.patch).not.toHaveBeenCalled();
		localStorage.removeItem(`huddle.workflow-start.${WF}`);
	});

	it('reads its saved place for this workflow', async () => {
		localStorage.setItem(`huddle.workflow-start.${WF}`, JSON.stringify({ x: -300, y: 12 }));
		stub();
		mount(true);
		await ready();
		expect(flowNode('__start').position).toEqual({ x: -300, y: 12 });
		localStorage.removeItem(`huddle.workflow-start.${WF}`);
	});

	it('is shown to a reader, who cannot drag it or link from it', async () => {
		const { reg } = stub();
		mount(false);
		await ready();
		expect(document.querySelector('[data-start]')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Output of Start' })).toBeNull();
		expect(flowNode('__start').draggable).toBe(false);
		connect('__start', 'out', 's2');
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.patch).not.toHaveBeenCalled();
	});
});

describe('End', () => {
	it('has no End node: an unlinked output already ends the run', async () => {
		stub();
		mount(true);
		await ready();
		expect(document.querySelector('[data-end]')).toBeNull();
		expect(document.querySelectorAll('[data-node="in"]').length).toBe(2);
		expect(screen.queryByText('End')).toBeNull();
	});

	it('“Ends the run” in the output dialog posts a link with a null target', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-stuck"]'));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Ends the run' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', null));
	});

	it('draws an explicit End link as a marker on its output and draws no line for it', async () => {
		linkList = [linkRow({ id: 'e1', answer_id: 'a-stuck', to_step_id: null })];
		stub();
		mount(true);
		await ready();
		const card = within(document.querySelector('[data-card="s1"]') as HTMLElement);
		expect(card.getAllByRole('img', { name: 'Ends the run' }).length).toBe(1);
		expect(document.querySelector('[data-link="e1"]')).toBeNull();
		expect(flowEdge('e1')).toBeUndefined();
		// The marker sits on the output that ends, not on its neighbours.
		expect(node('[data-answer="a-stuck"]').parentElement?.querySelector('.end-mark')).toBeTruthy();
		expect(node('[data-answer="a-done"]').parentElement?.querySelector('.end-mark')).toBeNull();
	});

	it('shows the End marker to a reader too', async () => {
		linkList = [linkRow({ id: 'e1', answer_id: null, to_step_id: null })];
		stub();
		mount(false);
		await ready();
		expect(within(node('[data-card="s1"]')).getAllByRole('img', { name: 'Ends the run' }).length).toBe(1);
	});
});

describe('card controls', () => {
	it('removes an answer from its own hover control, sending the other answers only', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Remove answer done of Code' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { answers: [{ id: 'a-stuck', label: 'stuck' }] }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('a tap on the hidden remove control before it is revealed removes nothing; after the reveal it does', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const button = screen.getByRole('button', { name: 'Remove answer done of Code' });
		// A touch tap (detail 1) on the invisible hit area only reveals.
		await fireEvent.click(button, { detail: 1 });
		expect(reg.patch).not.toHaveBeenCalled();
		expect((node('[data-answer="a-done"]').parentElement as HTMLElement).classList.contains('revealed')).toBe(true);
		await fireEvent.click(button, { detail: 1 });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { answers: [{ id: 'a-stuck', label: 'stuck' }] }));
	});

	it('a mouse over the row reveals its remove control', async () => {
		stub();
		mount(true);
		await ready();
		const row = node('[data-answer="a-done"]').parentElement as HTMLElement;
		await fireEvent.pointerEnter(row, { pointerType: 'mouse' });
		expect(row.classList.contains('revealed')).toBe(true);
		await fireEvent.pointerLeave(row, { pointerType: 'mouse' });
		expect(row.classList.contains('revealed')).toBe(false);
	});

	it('a tap on an output’s label reveals its remove control (touch has no hover)', async () => {
		stub();
		mount(true);
		await ready();
		const row = node('[data-answer="a-done"]').parentElement as HTMLElement;
		expect(row.classList.contains('revealed')).toBe(false);
		await fireEvent.click(within(row).getByText('done'));
		expect(row.classList.contains('revealed')).toBe(true);
		await fireEvent.click(within(row).getByText('done'));
		expect(row.classList.contains('revealed')).toBe(false);
	});

	it('the corner × deletes the step only after the confirmation', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Code' }));
		expect(reg.remove).not.toHaveBeenCalled();
		expect(screen.getByRole('alertdialog', { name: 'Delete Code?' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete step' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('s1'));
	});

	it('cancelling the confirmation deletes nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Check' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(reg.remove).not.toHaveBeenCalled();
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('the + that adds an output sits on the output column, with a name', async () => {
		stub();
		mount(true);
		await ready();
		const plus = screen.getByRole('button', { name: 'Add an answer to Code' });
		expect(plus.textContent).toBe('+');
		expect(plus.parentElement?.classList.contains('plus')).toBe(true);
	});

	it('the controls inside a card do not start a move or a pan of the canvas', async () => {
		stub();
		mount(true);
		await ready();
		for (const name of ['Delete Code', 'Add an answer to Code', 'Remove answer done of Code']) expect(screen.getByRole('button', { name }).classList.contains('nodrag')).toBe(true);
		expect(screen.getByLabelText('Name of step 1').classList.contains('nodrag')).toBe(true);
	});
});

describe('a gesture that creates a step and then fails', () => {
	const warn = /A step was created/;

	it('reloads the workflow and says a step was created when its place cannot be saved', async () => {
		const { reg } = stub({ setLayout: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await fireEvent.dblClick(node('.svelte-flow__pane'), { clientX: 900, clientY: 500 });
		expect((await screen.findByRole('alert')).textContent).toMatch(warn);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('does the same when the link from the output cannot be made', async () => {
		const { reg } = stub({}, { set: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		dropOnEmpty('s1', 'a-stuck', 1500, 300);
		expect((await screen.findByRole('alert')).textContent).toMatch(warn);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('does the same when Start’s new step cannot be made first', async () => {
		const { reg } = stub({ patch: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		dropOnEmpty('__start', 'out', 1500, 300);
		expect((await screen.findByRole('alert')).textContent).toMatch(warn);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('a failure before anything is created does not claim a step was', async () => {
		const { reg } = stub({ create: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await fireEvent.dblClick(node('.svelte-flow__pane'), { clientX: 900, clientY: 500 });
		expect((await screen.findByRole('alert')).textContent).not.toMatch(warn);
		expect(reg.list).toHaveBeenCalledTimes(1);
	});
});

describe('keeping the other answers when one is removed', () => {
	it('sends the others without a condition key, which the server reads as keep (docs/workflows.md, Answer condition)', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Remove answer stuck of Code' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { answers: [{ id: 'a-done', label: 'done' }] }));
		const sent = vi.mocked(reg.patch).mock.calls[0][1].answers as Record<string, unknown>[];
		expect('condition' in sent[0]).toBe(false);
	});
});

describe('the glyph toolbar', () => {
	it('has an accessible name on every glyph button, for a manager and a reader', async () => {
		stub();
		const r = mount(true);
		await ready();
		const bar = screen.getByRole('toolbar');
		for (const name of ['Add a step', 'Zoom out', 'Zoom in', 'Fit']) expect(within(bar).getByRole('button', { name })).toBeTruthy();
		for (const b of within(bar).getAllByRole('button')) expect((b.getAttribute('aria-label') ?? '').length).toBeGreaterThan(0);
		r.unmount();
		mount(false);
		await ready();
		const readerBar = screen.getByRole('toolbar');
		expect(within(readerBar).queryByRole('button', { name: 'Add a step' })).toBeNull();
		expect(within(readerBar).getAllByRole('button').length).toBe(3);
	});
});

// IMM-3045: grabbing either end of a link and dropping it elsewhere.
describe('rerouting a link by its ends', () => {
	const three = () => [...two(), step({ id: 's3', name: 'Ship', prompt: '', answers: [], position: 2, canvas_x: 1300, canvas_y: 100 })];

	it('shows the end handles only while the link is selected, never to a reader', async () => {
		linkList = [linkRow({})];
		stub();
		const r = mount(true);
		await ready();
		expect(document.querySelectorAll('[data-relink]').length).toBe(0);
		await select();
		await waitFor(() => expect([...document.querySelectorAll('[data-relink]')].map((h) => (h as HTMLElement).dataset.relink)).toEqual(['source', 'target']));
		r.unmount();
		mount(false);
		await ready();
		expect(document.querySelectorAll('[data-relink]').length).toBe(0);
		expect(screen.queryByRole('button', { name: /^Link from/ })).toBeNull();
	});

	it('a mouse over a link shows its end handles, and leaving hides them', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		flow().onedgepointerenter({ edge: flowEdge('l1'), event: { pointerType: 'mouse' } });
		await waitFor(() => expect(document.querySelectorAll('[data-relink]').length).toBe(2));
		flow().onedgepointerleave({ edge: flowEdge('l1'), event: { pointerType: 'mouse' } });
		await waitFor(() => expect(document.querySelectorAll('[data-relink]').length).toBe(0));
	});

	it('a click on empty canvas drops the selection', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		await select();
		await waitFor(() => expect(document.querySelectorAll('[data-relink]').length).toBe(2));
		flow().onpaneclick({ event: mouse() });
		await waitFor(() => expect(document.querySelectorAll('[data-relink]').length).toBe(0));
	});

	it('dragging the target end to another card’s input handle re-links that output to it, and nothing else', async () => {
		linkList = [linkRow({})];
		const { links } = stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		dragEnd('l1', 'target', { source: 's1', sourceHandle: 'a-done', target: 's3' });
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3'));
		expect(links.set).toHaveBeenCalledTimes(1);
		expect(links.remove).not.toHaveBeenCalled();
	});

	it('dragging the target end to empty canvas creates a step there linked from that output', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'target', { x: 1500, y: 600 });
		await waitFor(() => expect(links.set).toHaveBeenCalledTimes(1));
		expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3');
		expect(reg.create).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 1500, y: 574 }]);
	});

	it('dropping the target end back on its own target, or on a card body, writes nothing', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'target', { source: 's1', sourceHandle: 'a-done', target: 's2' });
		dragEnd('l1', 'target', { x: 800, y: 300 }, node('[data-card="s2"]'));
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
		expect(links.remove).not.toHaveBeenCalled();
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('dragging the source end to another output moves the link: the new output gets the target first, then the old one is cleared (IMM-3045)', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l1'));
		expect(vi.mocked(links.set).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(links.remove).mock.invocationCallOrder[0]);
	});

	it('the source end can move to an output on another card, Any included', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's2', sourceHandle: 'any', target: 's2' });
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s2', null, 's2'));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l1'));
	});

	it('moving onto an output that already goes elsewhere asks first, and Move link replaces it', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's3' })];
		const { links } = stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		const dialog = await screen.findByRole('alertdialog');
		expect(dialog.textContent).toMatch(/stuck of Code already goes to Ship; that link is replaced/);
		expect(dialog.textContent).toMatch(/done of Code will end the run/);
		expect(links.remove).not.toHaveBeenCalled();
		expect(links.set).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Move link' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l1'));
	});

	it('cancelling the confirmation changes nothing', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's3' })];
		const { links } = stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		await screen.findByRole('alertdialog');
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await new Promise((r) => setTimeout(r, 50));
		expect(links.remove).not.toHaveBeenCalled();
		expect(links.set).not.toHaveBeenCalled();
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('moving onto an output that already goes to the same target needs no confirmation', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's2' })];
		const { links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('a source dropped on nothing, or on its own output, writes nothing', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'source', { x: 1500, y: 600 });
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-done', target: 's2' });
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
		expect(links.remove).not.toHaveBeenCalled();
		expect(reg.create).not.toHaveBeenCalled();
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('when the new link cannot be made, nothing is cleared: the old link stays', async () => {
		linkList = [linkRow({})];
		const { links } = stub({}, { set: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		expect((await screen.findByRole('alert')).textContent).not.toMatch(/new link was made/);
		expect(links.remove).not.toHaveBeenCalled();
	});

	it('when the old output cannot be cleared after the new link was made, it says so and reloads', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub({}, { remove: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		expect((await screen.findByRole('alert')).textContent).toMatch(/new link was made, but the old output could not be cleared/);
		expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2');
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('a failed re-read after a good move is not reported as a half-made move', async () => {
		linkList = [linkRow({})];
		const list = vi.fn().mockResolvedValueOnce({ links: linkList, validation: { ok: true, warnings: [] } }).mockRejectedValue(problem(500));
		stub({}, { list });
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
		expect((await screen.findByRole('alert')).textContent).not.toMatch(/new link was made/);
	});

	it('the confirmation says an answer left unlinked will follow Any when Any is linked', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's3' }), linkRow({ id: 'l3', answer_id: null, to_step_id: 's3' })];
		stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: 's1', sourceHandle: 'a-stuck', target: 's2' });
		expect((await screen.findByRole('alertdialog')).textContent).toMatch(/done of Code will follow Any \(Ship\)/);
	});

	it('moving Any’s link confirms even onto an unlinked output, and says the unlinked answers will end the run', async () => {
		linkList = [linkRow({ id: 'l3', answer_id: null, to_step_id: 's2' })];
		const { links } = stub();
		mount(true);
		await ready();
		dragEnd('l3', 'source', { source: 's2', sourceHandle: 'any', target: 's2' });
		const dialog = await screen.findByRole('alertdialog');
		expect(dialog.textContent).toMatch(/unlinked answers of Code \(done, stuck\) will end the run/);
		expect(links.set).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Move link' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s2', null, 's2'));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l3'));
	});

	it('a source end cannot be dropped on Start’s output', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		dragEnd('l1', 'source', { source: '__start', sourceHandle: 'out', target: 's2' });
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
		expect(links.remove).not.toHaveBeenCalled();
	});

	it('Start’s link can be re-targeted: the new card becomes first, and only the target end is offered', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		flow().onedgeclick({ edge: flowEdge('edge-start'), event: mouse() });
		await waitFor(() => expect([...document.querySelectorAll('[data-relink]')].map((h) => (h as HTMLElement).dataset.relink)).toEqual(['target']));
		dragEnd('edge-start', 'target', { source: '__start', sourceHandle: 'out', target: 's2' });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s2', { position: 0 }));
	});

	it('Start’s target end dropped on empty canvas creates a first step; back on the first card writes nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		dragEnd('edge-start', 'target', { source: '__start', sourceHandle: 'out', target: 's1' });
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.patch).not.toHaveBeenCalled();
		dragEnd('edge-start', 'target', { x: 1500, y: 600 });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { position: 0 }));
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 1500, y: 574 }]);
	});
});

describe('canvas drags do not select text (IMM-3050)', () => {
	const root = () => document.documentElement.classList.contains('drag-no-select');

	it('keeps the page unselectable from the start of a link drag to its end', async () => {
		stub();
		mount(true);
		await ready();
		expect(root()).toBe(false);
		flow().onconnectstart(mouse(), { nodeId: 's1', handleId: 'a-done', handleType: 'source' });
		expect(root()).toBe(true);
		flow().onconnectend(mouse(), { isValid: true, toHandle: {}, toNode: {}, fromHandle: { nodeId: 's1', id: 'a-done', type: 'source' }, to: { x: 0, y: 0 } });
		expect(root()).toBe(false);
	});

	it('does the same for a card move, a pan and the drag of a link end', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		flow().onnodedragstart();
		expect(root()).toBe(true);
		flow().onnodedragstop({ targetNode: null });
		expect(root()).toBe(false);
		flow().onmovestart();
		expect(root()).toBe(true);
		flow().onmoveend();
		expect(root()).toBe(false);
		flow().onreconnectstart(mouse(), flowEdge('l1'), 'target');
		flow().onconnectstart(mouse(), { nodeId: 's1', handleId: 'a-done', handleType: 'source' });
		expect(root()).toBe(true);
		flow().onreconnectend(mouse(), flowEdge('l1'), 'source', { isValid: true, toHandle: {}, toNode: {}, to: { x: 0, y: 0 } });
		expect(root()).toBe(false);
	});

	it('a window blur clears it mid-drag', async () => {
		stub();
		mount(true);
		await ready();
		flow().onnodedragstart();
		expect(root()).toBe(true);
		await fireEvent.blur(window);
		expect(root()).toBe(false);
	});

	it('clears it when the canvas is torn down mid-drag', async () => {
		stub();
		const r = mount(true);
		await ready();
		flow().onnodedragstart();
		expect(root()).toBe(true);
		r.unmount();
		expect(root()).toBe(false);
	});

	it('a click on the background blurs a focused title so the rename commits', async () => {
		stub();
		mount(true);
		await ready();
		const title = screen.getByLabelText('Name of step 1') as HTMLInputElement;
		title.focus();
		expect(document.activeElement).toBe(title);
		flow().onpaneclick({ event: mouse() });
		expect(document.activeElement).not.toBe(title);
	});

	it('shows the current profile without a mark when the lists are unknown', async () => {
		const { reg } = stub();
		mount(true, { loadSkills: async () => null, loadProfiles: async () => null });
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[0]);
		const sel = screen.getByLabelText(/^Profile/) as HTMLSelectElement;
		const opts = [...sel.options].map((o) => o.textContent);
		expect(opts.join()).not.toContain('not in this organization');
		expect(opts[0]).toBe('None');
		expect(reg.patch).not.toHaveBeenCalled();
	});
});

describe('a touch drop (the end event targets the handle the touch began on)', () => {
	it('creates a step on empty canvas even though the event target is a handle inside a card', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		const handle = node('[data-answer="a-stuck"]');
		dropOnEmpty('s1', 'a-stuck', 1500, 300, handle);
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's3'));
		expect(reg.create).toHaveBeenCalledTimes(1);
	});

	it('does the same for Start and for a link\u2019s target end', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(true);
		await ready();
		dropOnEmpty('__start', 'out', 1500, 300, node('[data-node="out"][data-step="__start"]'));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { position: 0 }));
		await new Promise((r) => setTimeout(r, 100));
		dragEnd('l1', 'target', { x: 1500, y: 600 }, node('[data-answer="a-done"]'));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3'));
	});

	it('still creates nothing when the point is over a card and the target is a handle', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		dropOnEmpty('s1', 'a-done', 200, 200, node('[data-answer="a-done"]'));
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.create).not.toHaveBeenCalled();
	});
});

describe('guards and clean-up', () => {
	it('a second drop while a write is in flight is ignored', async () => {
		let release: () => void = () => {};
		const { links } = stub({}, { set: vi.fn(() => new Promise<any>((r) => (release = () => r(linkRow({}))))) });
		mount(true);
		await ready();
		connect('s1', 'a-done', 's2');
		await waitFor(() => expect(links.set).toHaveBeenCalledTimes(1));
		connect('s1', 'a-stuck', 's2');
		dropOnEmpty('s1', 'any', 1500, 300);
		expect(links.set).toHaveBeenCalledTimes(1);
		release();
	});

	it('a refused rename puts the server name back in the field', async () => {
		stub({ patch: vi.fn(async () => Promise.reject(problem(422, 'name taken'))) });
		mount(true);
		await ready();
		const input = screen.getByLabelText('Name of step 1') as HTMLInputElement;
		await fireEvent.change(input, { target: { value: 'Build' } });
		await screen.findByRole('alert');
		await waitFor(() => expect(input.value).toBe('Code'));
	});

	it('deleting a step forgets its unsaved place', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 300, y: 300 } } });
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Code' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete step' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('s1'));
		await new Promise((r) => setTimeout(r, 600));
		expect(reg.setLayout).not.toHaveBeenCalledWith(expect.arrayContaining([expect.objectContaining({ id: 's1' })]));
	});
});

// ---- visual step groups (IMM-3170) ------------------------------------------------------------------------------

describe('step groups', () => {
	const ship = () => step({ id: 's3', name: 'Ship', prompt: '', answers: [], position: 2, canvas_x: 1500, canvas_y: 100 });
	const grouped = () => [step({ group_id: 'g1' }), step({ id: 's2', name: 'Check', prompt: '', answers: [], position: 1, canvas_x: 700, canvas_y: 100, group_id: 'g1' }), ship()];
	const withGroups = (list: WorkflowGroup[] = [grp()], over: Partial<WorkflowStepsRegistry> = {}) => {
		const s = stub({ list: vi.fn(async () => grouped()), ...over });
		const g = stubGroups(list);
		return { ...s, groups: g };
	};
	beforeEach(() => localStorage.clear());

	it('draws a labelled box around the member cards, under them, and none for an empty group', async () => {
		withGroups([grp(), grp({ id: 'g-empty', label: 'Later' })]);
		mount(true);
		await ready();
		const box = await waitFor(() => {
			const n = flowNode('group:g1');
			expect(n).toBeTruthy();
			return n;
		});
		// s1 is 312 tall and s2 224: the box is the members' bounding box, padded, with a head above.
		expect(box.position).toEqual({ x: 76, y: 36 });
		expect(box.width).toBe(912);
		expect(box.height).toBe(400);
		expect(box.draggable).toBe(false);
		expect(flowNode('group:g-empty')).toBeUndefined();
		expect((flow().nodes as any[]).findIndex((n) => n.id === 'group:g1')).toBeLessThan((flow().nodes as any[]).findIndex((n) => n.id === 's1'));
		expect((screen.getByLabelText('Name of group Plan') as HTMLInputElement).value).toBe('Plan');
		expect(flowNode('s1').hidden).toBe(false);
	});

	it('shows a reader the group’s name as text, with no controls but collapse', async () => {
		withGroups();
		mount(false);
		await ready();
		await waitFor(() => expect(screen.getByText('Plan')).toBeTruthy());
		expect(screen.queryByLabelText('Name of group Plan')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Delete group Plan' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Group steps' })).toBeNull();
		expect(screen.getByRole('button', { name: 'Collapse group Plan' })).toBeTruthy();
	});

	it('collapses to one box, hides the members, ends outer links on the box and drops inner ones, and remembers it in this browser', async () => {
		linkList = [linkRow({ id: 'l-in', from_step_id: 's1', answer_id: 'a-done', to_step_id: 's2' }), linkRow({ id: 'l-out', from_step_id: 's2', answer_id: null, to_step_id: 's3' })];
		withGroups();
		mount(true);
		await ready();
		await waitFor(() => expect(flowNode('group:g1')).toBeTruthy());
		expect(flowEdge('l-in')).toBeTruthy();
		expect(flowEdge('l-out')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Collapse group Plan' }));
		await waitFor(() => expect(flowNode('s1').hidden).toBe(true));
		expect(flowNode('s2').hidden).toBe(true);
		expect(flowNode('s3').hidden).toBe(false);
		const box = flowNode('group:g1');
		expect(box.data.collapsed).toBe(true);
		expect(box.width).toBe(264);
		expect(box.height).toBe(64);
		expect(box.position).toEqual({ x: 76, y: 36 });
		expect(flowEdge('l-in')).toBeUndefined();
		expect(flowEdge('grouped:l-in')).toBeUndefined();
		expect(flowEdge('l-out')).toBeUndefined();
		const out = flowEdge('grouped:l-out');
		expect(out).toMatchObject({ source: 'group:g1', sourceHandle: 'out', target: 's3', targetHandle: 'in' });
		expect(out.data.grouped).toBe(true);
		// Start's link goes to the group that holds the first step.
		expect(flowEdge('edge-start')).toMatchObject({ source: '__start', target: 'group:g1' });
		expect(JSON.parse(localStorage.getItem(`huddle.workflow-groups-collapsed.${WF}`) ?? '[]')).toEqual(['g1']);
		// A rerouted line is not a link a person can pick or remove.
		expect(out.focusable).toBe(false);
		await fireEvent.click(screen.getByRole('button', { name: 'Expand group Plan' }));
		await waitFor(() => expect(flowNode('s1').hidden).toBe(false));
		expect(flowEdge('l-out')).toBeTruthy();
		expect(localStorage.getItem(`huddle.workflow-groups-collapsed.${WF}`)).toBeNull();
	});

	it('opens collapsed when this browser remembers it, and writes nothing to the server for it', async () => {
		localStorage.setItem(`huddle.workflow-groups-collapsed.${WF}`, JSON.stringify(['g1']));
		const { reg, groups } = withGroups();
		mount(false);
		await ready();
		await waitFor(() => expect(flowNode('s1')?.hidden).toBe(true));
		expect(reg.patch).not.toHaveBeenCalled();
		expect(groups.patch).not.toHaveBeenCalled();
	});

	it('a card dropped inside the box joins the group', async () => {
		const { reg } = withGroups();
		mount(true);
		await ready();
		await waitFor(() => expect(flowNode('group:g1')).toBeTruthy());
		flow().onnodedragstop({ targetNode: { id: 's3', position: { x: 300, y: 150 } } });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { group_id: 'g1' }));
	});

	it('a card dropped outside the box of its group leaves it', async () => {
		const { reg } = withGroups();
		mount(true);
		await ready();
		await waitFor(() => expect(flowNode('group:g1')).toBeTruthy());
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 1500, y: 900 } } });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { group_id: null }));
	});

	it('a member moved inside its own box, or a card moved outside every box, writes no membership', async () => {
		const { reg } = withGroups();
		mount(true);
		await ready();
		await waitFor(() => expect(flowNode('group:g1')).toBeTruthy());
		flow().onnodedragstop({ targetNode: { id: 's1', position: { x: 710, y: 110 } } });
		flow().onnodedragstop({ targetNode: { id: 's3', position: { x: 1500, y: 900 } } });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(1));
		expect(reg.patch).not.toHaveBeenCalled();
	});

	it('creates a group from the toolbar, putting the chosen steps in it', async () => {
		const { reg, groups } = withGroups();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Group steps' }));
		const dialog = screen.getByRole('alertdialog', { name: 'Group steps' });
		await fireEvent.input(within(dialog).getByLabelText('Name'), { target: { value: '  Release  ' } });
		await fireEvent.change(within(dialog).getByLabelText('Colour'), { target: { value: 'green' } });
		await fireEvent.click(within(dialog).getByLabelText(/^Ship/));
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Create group' }));
		await waitFor(() => expect(groups.create).toHaveBeenCalledWith({ label: 'Release', color: 'green' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { group_id: 'g-new' }));
		expect(reg.patch).toHaveBeenCalledTimes(1);
	});

	it('refuses a blank group name', async () => {
		const { groups } = withGroups();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Group steps' }));
		const dialog = screen.getByRole('alertdialog', { name: 'Group steps' });
		await fireEvent.input(within(dialog).getByLabelText('Name'), { target: { value: '  ' } });
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Create group' }));
		expect((await within(dialog).findByRole('alert')).textContent).toContain('Give the group a name.');
		expect(groups.create).not.toHaveBeenCalled();
	});

	it('renames and recolours a group from its head, and deletes it only after the confirmation', async () => {
		const { groups } = withGroups();
		mount(true);
		await ready();
		const name = (await screen.findByLabelText('Name of group Plan')) as HTMLInputElement;
		await fireEvent.change(name, { target: { value: ' Build ' } });
		await waitFor(() => expect(groups.patch).toHaveBeenCalledWith('g1', { label: 'Build' }));
		await fireEvent.change(screen.getByLabelText('Colour of group Plan'), { target: { value: 'amber' } });
		await waitFor(() => expect(groups.patch).toHaveBeenCalledWith('g1', { color: 'amber' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete group Plan' }));
		expect(groups.remove).not.toHaveBeenCalled();
		const dialog = screen.getByRole('alertdialog', { name: 'Delete group Plan?' });
		expect(dialog.textContent).toContain('Its steps and their links stay');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete group' }));
		await waitFor(() => expect(groups.remove).toHaveBeenCalledWith('g1'));
	});

	it('shows the server’s words when a group write is refused', async () => {
		const { groups } = withGroups();
		(groups.patch as any).mockRejectedValueOnce(problem(422, 'label must be at most 100 characters'));
		mount(true);
		await ready();
		await fireEvent.change(await screen.findByLabelText('Name of group Plan'), { target: { value: 'x' } });
		expect((await screen.findByRole('alert')).textContent).toContain('label must be at most 100 characters');
	});

	it('puts a step in a group, or takes it out, from the prompt dialog (the path with no dragging)', async () => {
		const { reg } = withGroups();
		mount(true);
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[2]);
		const pick = screen.getByLabelText('Group (optional)') as HTMLSelectElement;
		expect(pick.value).toBe('');
		await fireEvent.change(pick, { target: { value: 'g1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save prompt' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { prompt: '', skill: '', profile: '', group_id: 'g1' }));
	});

	it('does not offer a group choice when the workflow has no groups, and the unchanged choice is not sent', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getAllByRole('button', { name: /^Edit prompt/ })[0]);
		expect(screen.queryByLabelText('Group (optional)')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Save prompt' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalled());
		expect((reg.patch as any).mock.calls[0][1]).not.toHaveProperty('group_id');
	});

	it('still draws the steps when the groups cannot be read', async () => {
		stub();
		stubGroups([], { list: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await waitFor(() => expect(flowNode('s1')).toBeTruthy());
		expect(flowNode('group:g1')).toBeUndefined();
	});

	it('keeps the remembered collapse state when the groups cannot be read', async () => {
		localStorage.setItem(`huddle.workflow-groups-collapsed.${WF}`, JSON.stringify(['g1']));
		stub();
		stubGroups([], { list: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await waitFor(() => expect(flowNode('s1')).toBeTruthy());
		expect(JSON.parse(localStorage.getItem(`huddle.workflow-groups-collapsed.${WF}`) ?? '[]')).toEqual(['g1']);
	});
});

// ---- IMM-3169: step kinds and parallel links ---------------------------------------------------------------------------
const kindSteps = () => [
	step(),
	step({ id: 's2', name: 'Check', prompt: '', answers: [], position: 1, canvas_x: 700, canvas_y: 100 }),
	step({ id: 'j1', name: 'Wait', kind: 'join', prompt: '', answers: [], position: 2, canvas_x: 1000, canvas_y: 100 } as Partial<WorkflowStep>),
	step({ id: 'w1', name: 'Run child', kind: 'sub_workflow', call_workflow_id: 'wf-child', input_map: { topic: '{{subject}}' }, prompt: '', answers: [{ id: 'a-pass', label: 'pass', condition: '' }], position: 3, canvas_x: 1300, canvas_y: 100 } as Partial<WorkflowStep>),
	step({ id: 'f1', name: 'Each leaf', kind: 'for_each', call_workflow_id: 'wf-child', list_path: 'steps.split.output', concurrency: 3, prompt: '', answers: [], position: 4, canvas_x: 1600, canvas_y: 100 } as Partial<WorkflowStep>)
];
const outsOf = (id: string) => [...document.querySelectorAll(`[data-card="${id}"] [data-node="out"]`)].map((n) => (n as HTMLElement).dataset.answer);

describe('step kinds on the canvas (IMM-3169)', () => {
	it('draws a node component per kind: Any only on a join and a for-each, answers and Any on a sub-workflow', async () => {
		workflowList = [{ id: 'wf-child', name: 'Child flow', inputs: [{ name: 'topic', label: 'Topic', required: true }] }];
		stub({ list: vi.fn(async () => kindSteps()) });
		mount(true);
		await ready();
		expect(flow().nodes.map((n: any) => [n.id, n.type])).toEqual([['__start', 'start'], ['s1', 'prompt'], ['s2', 'prompt'], ['j1', 'join'], ['w1', 'sub_workflow'], ['f1', 'for_each']]);
		expect(outsOf('j1')).toEqual(['any']);
		expect(outsOf('f1')).toEqual(['any']);
		expect(outsOf('w1')).toEqual(['a-pass', 'any']);
		expect(document.querySelector('[data-card="j1"] .plus')).toBeNull();
		expect(document.querySelector('[data-card="f1"] .plus')).toBeNull();
		expect(document.querySelector('[data-card="w1"] .plus')).toBeTruthy();
		expect(document.querySelector('[data-card="j1"]')?.textContent).toContain('Waits for every branch');
		await waitFor(() => expect(document.querySelector('[data-card="w1"]')?.textContent).toContain('Runs Child flow.'));
		expect(document.querySelector('[data-card="f1"]')?.textContent).toContain('Runs Child flow for each item of steps.split.output, 3 at a time.');
		expect(document.querySelector('[data-card="j1"] [data-kind-label="join"]')).toBeTruthy();
		// The card is as tall as its rows: a join has the Any row only.
		expect(flowNode('j1').height).toBe(52 + 84 + 44);
	});

	it('adds a step of the chosen kind from the toolbar', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.change(screen.getByLabelText('Kind of step to add'), { target: { value: 'for_each' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'For each 3', kind: 'for_each' }));
		// The editor is busy (and the picker disabled) until the write and the reads after it finish.
		await waitFor(() => expect((screen.getByLabelText('Kind of step to add') as HTMLSelectElement).disabled).toBe(false));
		await fireEvent.change(screen.getByLabelText('Kind of step to add'), { target: { value: 'prompt' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(reg.create).toHaveBeenLastCalledWith({ name: 'Step 3' }));
	});

	it('edits a sub-workflow: the workflow picker, one mapping field per input of the chosen workflow', async () => {
		workflowList = [
			{ id: 'wf-child', name: 'Child flow', inputs: [{ name: 'topic', label: 'Topic', required: true }, { name: 'depth', label: 'Depth', required: false }] },
			{ id: 'wf-other', name: 'Other flow', inputs: [] }
		];
		const { reg } = stub({ list: vi.fn(async () => kindSteps()) });
		mount(true, { inputs: [{ name: 'subject', label: 'Subject', description: '', required: true }] });
		await ready();
		await waitFor(() => expect(document.querySelector('[data-card="w1"]')?.textContent).toContain('Runs Child flow.'));
		await fireEvent.click(screen.getByRole('button', { name: 'Edit workflow of Run child' }));
		const pick = screen.getByLabelText('Workflow to run') as HTMLSelectElement;
		expect([...pick.options].map((o) => o.text)).toEqual(['None chosen', 'Child flow', 'Other flow']);
		expect((screen.getByLabelText('Topic (required)') as HTMLTextAreaElement).value).toBe('{{subject}}');
		await fireEvent.input(screen.getByLabelText('Depth'), { target: { value: 'two' } });
		expect(screen.queryByLabelText('List to go over')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('w1', { call_workflow_id: 'wf-child', input_map: { topic: '{{subject}}', depth: 'two' } }));
	});

	it('edits a for-each: the list, concurrency 1 to 4, and its own mapping', async () => {
		workflowList = [{ id: 'wf-child', name: 'Child flow', inputs: [{ name: 'issue', label: 'Issue', required: true }] }];
		// Check declares a list and is linked before Each leaf, so the list is offered from the menu, not typed.
		linkList = [linkRow({ id: 'lc', from_step_id: 's2', answer_id: null, to_step_id: 'f1' })];
		const withList = kindSteps();
		withList[1] = step({ id: 's2', name: 'Check', prompt: '', answers: [], position: 1, canvas_x: 700, canvas_y: 100, output_fields: [{ name: 'leaves', label: 'Leaves', type: 'object_list', fields: [{ name: 'title', label: 'Title', type: 'text' }] }] } as Partial<WorkflowStep>);
		const { reg } = stub({ list: vi.fn(async () => withList) });
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit loop of Each leaf' }));
		const conc = screen.getByLabelText('Items at once') as HTMLSelectElement;
		expect([...conc.options].map((o) => o.value)).toEqual(['1', '2', '3', '4']);
		expect(conc.value).toBe('3');
		await fireEvent.change(conc, { target: { value: '4' } });
		const list = screen.getByLabelText('List to go over') as HTMLSelectElement;
		// The saved path no step offers any more stays visible, marked, so it can be replaced.
		expect([...list.options].map((o) => o.text)).toEqual(['Choose a list…', '(no longer available) steps.split.output', 'Leaves (list of objects)']);
		await fireEvent.change(list, { target: { value: 'steps.check.output.leaves' } });
		// The item's fields follow the chosen list: pick one into the input instead of typing a path.
		await fireEvent.change(screen.getByLabelText('Insert value'), { target: { value: 'item.title' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('f1', { call_workflow_id: 'wf-child', input_map: { issue: '{{item.title}}' }, list_path: 'steps.check.output.leaves', concurrency: 4 }));
	});

	it('shows the server’s warnings on the card of a new kind', async () => {
		stub({ list: vi.fn(async () => kindSteps()) }, {}, { ok: false, warnings: [{ kind: 'no_callee', step_id: 'w1', message: 'Run child has no workflow to run' }] });
		mount(false);
		await ready();
		expect(document.querySelector('[data-card="w1"]')?.textContent).toContain('Run child has no workflow to run');
	});
});

describe('parallel links on the canvas (IMM-3169)', () => {
	const threeSteps = () => [...two(), step({ id: 's3', name: 'Docs', prompt: '', answers: [], position: 2, canvas_x: 700, canvas_y: 500 })];

	it('a second link drawn from an output adds a branch instead of replacing the first', async () => {
		linkList = [linkRow({})];
		const { links } = stub({ list: vi.fn(async () => threeSteps()) });
		mount(true);
		await ready();
		connect('s1', 'a-done', 's3');
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3', true));
	});

	it('drawing a link to a step the output already reaches changes nothing', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		connect('s1', 'a-done', 's2');
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
	});

	it('the first link of an output is still a plain set (no add)', async () => {
		const { links } = stub({ list: vi.fn(async () => threeSteps()) });
		mount(true);
		await ready();
		connect('s1', 'a-done', 's3');
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3'));
	});

	it('draws one edge per link of a split', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', to_step_id: 's3' })];
		stub({ list: vi.fn(async () => threeSteps()) });
		mount(true);
		await ready();
		expect(flow().edges.filter((e: any) => e.sourceHandle === 'a-done').map((e: any) => [e.id, e.target])).toEqual([['l1', 's2'], ['l2', 's3']]);
	});

	it('removing one link of a split removes only that link', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', to_step_id: 's3' })];
		const { links } = stub({ list: vi.fn(async () => threeSteps()) });
		mount(true);
		await ready();
		flow().onedgeclick({ edge: flowEdge('l2'), event: mouse() });
		await fireEvent.click(await screen.findByRole('button', { name: 'Remove link' }));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l2'));
		expect(links.remove).toHaveBeenCalledTimes(1);
	});

	it('moving one end of a split link swaps that branch: an add, then a remove of that link only', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', to_step_id: 's3' })];
		const four = [...threeSteps(), step({ id: 's4', name: 'Lint', prompt: '', answers: [], position: 3, canvas_x: 1000, canvas_y: 500 })];
		const { links } = stub({ list: vi.fn(async () => four) });
		mount(true);
		await ready();
		dragEnd('l2', 'target', { source: 's1', sourceHandle: 'a-done', target: 's4' });
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l2'));
		expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's4', true);
	});

	it('the output dialog picks several next steps: the first is a set, the rest add, and End is exclusive', async () => {
		const { links } = stub({ list: vi.fn(async () => threeSteps()) });
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Check' }));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Docs' }));
		expect(screen.getByText('These steps run in parallel.')).toBeTruthy();
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Ends the run' }));
		expect((screen.getByRole('checkbox', { name: 'Check' }) as HTMLInputElement).checked).toBe(false);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Check' }));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Docs' }));
		expect((screen.getByRole('checkbox', { name: 'Ends the run' }) as HTMLInputElement).checked).toBe(false);
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledTimes(2));
		expect(links.set).toHaveBeenNthCalledWith(1, 's1', 'a-done', 's2');
		expect(links.set).toHaveBeenNthCalledWith(2, 's1', 'a-done', 's3', true);
	});

	it('unchecking one next step in the dialog removes only that link', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', to_step_id: 's3' })];
		const { links } = stub({ list: vi.fn(async () => threeSteps()) });
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		expect((screen.getByRole('checkbox', { name: 'Docs' }) as HTMLInputElement).checked).toBe(true);
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Docs' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l2'));
		expect(links.remove).toHaveBeenCalledTimes(1);
		expect(links.set).not.toHaveBeenCalled();
	});

	it('a failure part-way through a multi-write save reloads the links, rebuilds the picker and keeps the dialog', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', to_step_id: 's3' })];
		const four = [...threeSteps(), step({ id: 's4', name: 'Lint', prompt: '', answers: [], position: 3, canvas_x: 1000, canvas_y: 500 })];
		const { links } = stub({ list: vi.fn(async () => four) }, {
			set: vi.fn(async (from, answer, to) => {
				linkList = [...linkList, linkRow({ id: 'l3', from_step_id: from, answer_id: answer, to_step_id: to })];
				return linkRow({ id: 'l3' });
			}),
			remove: vi.fn(async () => Promise.reject(problem(500, 'boom')))
		});
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Docs' }));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Lint' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		// The add ran first and succeeded; the remove then failed.
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l2'));
		expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's4', true);
		await waitFor(() => expect((screen.getByRole('checkbox', { name: 'Lint' }) as HTMLInputElement).checked).toBe(true));
		// Rebuilt from the reload: Docs is still linked on the server, so it is checked again.
		await waitFor(() => expect((screen.getByRole('checkbox', { name: 'Docs' }) as HTMLInputElement).checked).toBe(true));
		expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy();
		expect((await screen.findAllByRole('alert')).length).toBeGreaterThan(0);
	});

	it('a refused add keeps the dialog open with the picker rebuilt from the reload and the server’s words', async () => {
		linkList = [linkRow({})];
		const { links } = stub({ list: vi.fn(async () => threeSteps()) }, { set: vi.fn(async () => Promise.reject(problem(409, 'that target is already linked'))) });
		mount(true);
		await ready();
		await fireEvent.click(node('[data-answer="a-done"]'));
		await fireEvent.click(screen.getByRole('checkbox', { name: 'Docs' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3', true));
		expect((await screen.findAllByText(/that target is already linked/)).length).toBeGreaterThan(0);
		// The dialog is still open and the picker shows what the server has: Check only.
		expect((screen.getByRole('checkbox', { name: 'Check' }) as HTMLInputElement).checked).toBe(true);
		expect((screen.getByRole('checkbox', { name: 'Docs' }) as HTMLInputElement).checked).toBe(false);
		expect(links.remove).not.toHaveBeenCalled();
	});
});

// ---- IMM-3179: approval gates ------------------------------------------------------------------------------------------
describe('approval gates on the canvas (IMM-3179)', () => {
	const gateSteps = () => [
		step(),
		step({ id: 'g1', name: 'Review', kind: 'approval', prompt: 'Ship it?', answers: [{ id: 'a-ok', label: 'Approve', condition: '' }], show_outputs: ['steps.code.output'], skill: '', profile: '', position: 1, canvas_x: 700, canvas_y: 100 } as Partial<WorkflowStep>)
	];

	it('draws an Approval node with its message and answers, and saves the gate dialog', async () => {
		const { reg } = stub({ list: vi.fn(async () => gateSteps()) });
		mount(true);
		await ready();
		expect(flow().nodes.find((n: any) => n.id === 'g1')?.type).toBe('approval');
		expect(outsOf('g1')).toEqual(['a-ok', 'any']);
		expect(document.querySelector('[data-card="g1"]')?.textContent).toContain('Ship it?');
		await fireEvent.click(screen.getByRole('button', { name: /Edit gate\s*Review/ }));
		expect(screen.getByText('Gate of Review')).toBeTruthy();
		await fireEvent.input(screen.getByLabelText('Message'), { target: { value: 'Ship it now?' } });
		await fireEvent.click(screen.getByLabelText('Code: everything it returned') as HTMLInputElement);
		await fireEvent.click(screen.getByRole('button', { name: 'Save gate' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('g1', expect.objectContaining({ prompt: 'Ship it now?', show_outputs: [] })));
		const body = (reg.patch as ReturnType<typeof vi.fn>).mock.calls[0][1];
		expect(body).not.toHaveProperty('skill');
		expect(body).not.toHaveProperty('profile');
	});
});
