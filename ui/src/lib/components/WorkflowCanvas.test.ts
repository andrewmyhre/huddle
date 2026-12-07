import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import WorkflowCanvas from './WorkflowCanvas.svelte';
import { ApiError } from '$lib/api';
import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { workflowLinksRegistry, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';

// The canvas graph editor (IMM-3038). The registries are replaced; a viewport has no size under happy-dom, so
// the view stays at pan 0, zoom 1 and a client point is a world point. Node places are read from data-cx/data-cy.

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
vi.mock('$lib/api/workflowLinks', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowLinksRegistry: vi.fn() };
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

const linkRow = (over: Partial<WorkflowStepLink>): WorkflowStepLink => ({ id: 'l1', workflow_id: WF, from_step_id: 's1', answer_id: 'a-done', to_step_id: 's2', ...over }) as WorkflowStepLink;
let linkList: WorkflowStepLink[];
function stub(over: Partial<WorkflowStepsRegistry> = {}, linkOver: Partial<WorkflowLinksRegistry> = {}, validation: { ok: boolean; warnings: { kind: string; step_id: string; message: string }[] } = { ok: true, warnings: [] }) {
	const links: WorkflowLinksRegistry = {
		list: vi.fn(async () => ({ links: linkList, validation: validation as never })),
		set: vi.fn(async (from, answer, to) => linkRow({ id: 'new', from_step_id: from, answer_id: answer, to_step_id: to })),
		remove: vi.fn(async () => undefined),
		...linkOver
	};
	linksMock.mockReturnValue(links);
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
const at = (el: HTMLElement) => ({ clientX: Number(el.dataset.cx), clientY: Number(el.dataset.cy), pointerId: 1 });
/** Drag from `from` to a point on the canvas. */
async function dragTo(from: HTMLElement, to: { clientX: number; clientY: number }) {
	const canvas = screen.getByTestId('graph');
	await fireEvent.pointerDown(from, at(from));
	await fireEvent.pointerMove(canvas, { ...to, pointerId: 1 });
	await fireEvent.pointerUp(canvas, { ...to, pointerId: 1 });
}
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);

beforeEach(() => {
	vi.clearAllMocks();
	linkList = [];
});
afterEach(cleanup);

describe('rendering', () => {
	it('draws a card per step with its name, prompt preview, an input node, an output per answer and Any last, and a link as a curve', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		expect((screen.getByLabelText('Name of step 1') as HTMLInputElement).value).toBe('Code');
		expect(screen.getByText('write the change')).toBeTruthy();
		const outs = [...document.querySelectorAll('[data-card="s1"] [data-node="out"]')].map((n) => (n as HTMLElement).dataset.answer);
		expect(outs).toEqual(['a-done', 'a-stuck', 'any']);
		expect(document.querySelectorAll('[data-node="in"][data-step="s2"]').length).toBe(1);
		expect(document.querySelectorAll('[data-link="l1"]').length).toBe(1);
		// The Start node replaces the first step's chip and Make first; it is linked to the first step.
		expect(document.querySelectorAll('[data-start]').length).toBe(1);
		expect(document.querySelectorAll('[data-link="start"]').length).toBe(1);
		expect(screen.queryByRole('button', { name: /^Make first/ })).toBeNull();
		expect(screen.getByRole('button', { name: 'Output Any of Code' })).toBeTruthy();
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
		stub({ list: vi.fn(async () => [step({ canvas_x: null, canvas_y: null }), step({ id: 's2', name: 'Check', answers: [], position: 1, canvas_x: null, canvas_y: null })]) });
		mount(false);
		await ready();
		const x = (id: string) => parseFloat((document.querySelector(`[data-card="${id}"]`) as HTMLElement).style.left);
		expect(x('s1')).toBe(0);
		expect(x('s2')).toBeGreaterThan(x('s1'));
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

	it('the new-answer note says where an unlinked answer goes: Any\u2019s target, or the end when Any is unlinked', async () => {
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

	it('an existing output keeps its Next step select in its own dialog', async () => {
		stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-done"]');
		await fireEvent.pointerDown(out, at(out));
		await fireEvent.pointerUp(screen.getByTestId('graph'), at(out));
		expect(screen.getByLabelText(/Next step/)).toBeTruthy();
	});

	it('tapping an output opens its label, condition and delete; removing sends the other answers only', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-done"]');
		await fireEvent.pointerDown(out, at(out));
		await fireEvent.pointerUp(screen.getByTestId('graph'), at(out));
		expect((screen.getByLabelText('Label') as HTMLInputElement).value).toBe('done');
		expect((screen.getByLabelText(/^Condition/) as HTMLTextAreaElement).value).toBe('when the change is finished');
		await fireEvent.click(screen.getByRole('button', { name: 'Remove answer' }));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s1', { answers: [{ id: 'a-stuck', label: 'stuck' }] }));
	});

	it('gives Any no remove, label or condition', async () => {
		stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Output Any of Code' }), {});
		const any = node('[data-node="out"][data-answer="any"]');
		await fireEvent.pointerDown(any, at(any));
		await fireEvent.pointerUp(screen.getByTestId('graph'), at(any));
		expect(screen.getByRole('alertdialog', { name: 'Any of Code' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Remove answer' })).toBeNull();
		expect(screen.queryByLabelText('Label')).toBeNull();
	});
});

describe('links', () => {
	it('dragging an output onto another card’s input node creates the link with the right ids', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		await dragTo(node('[data-answer="a-stuck"]'), at(node('[data-node="in"][data-step="s2"]')));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		expect(links.set).toHaveBeenCalledTimes(1);
	});

	it('tapping a link offers Remove link, which deletes that link', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Link from done of Code to Check' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Remove link' }));
		await waitFor(() => expect(links.remove).toHaveBeenCalledWith('l1'));
	});

	it('the output’s popover picks the target without dragging', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-done"]');
		await fireEvent.pointerDown(out, at(out));
		await fireEvent.pointerUp(screen.getByTestId('graph'), at(out));
		await fireEvent.change(screen.getByLabelText('Next step'), { target: { value: 's2' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's2'));
	});

	it('shows the server’s words when a link is refused', async () => {
		stub({}, { set: vi.fn(async () => Promise.reject(problem(422, 'cannot link across workflows'))) });
		mount(true);
		await ready();
		await dragTo(node('[data-answer="a-done"]'), at(node('[data-node="in"][data-step="s2"]')));
		expect((await screen.findByRole('alert')).textContent).toContain('cannot link across workflows');
	});
});

describe('positions', () => {
	it('moving a card by its handle saves the new place with one layout call', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const handle = node('[data-handle="s1"]');
		await fireEvent.pointerDown(handle, { clientX: 10, clientY: 10, pointerId: 1 });
		await fireEvent.pointerMove(screen.getByTestId('graph'), { clientX: 60, clientY: 40, pointerId: 1 });
		await fireEvent.pointerMove(screen.getByTestId('graph'), { clientX: 110, clientY: 90, pointerId: 1 });
		await fireEvent.pointerUp(screen.getByTestId('graph'), { clientX: 110, clientY: 90, pointerId: 1 });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(1));
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's1', x: 200, y: 180 }]);
	});

	it('a press on the card body, not the handle, moves nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const card = node('[data-card="s1"]');
		await fireEvent.pointerDown(card, { clientX: 10, clientY: 10, pointerId: 1 });
		await fireEvent.pointerMove(screen.getByTestId('graph'), { clientX: 90, clientY: 90, pointerId: 1 });
		await fireEvent.pointerUp(screen.getByTestId('graph'), { clientX: 90, clientY: 90, pointerId: 1 });
		await new Promise((r) => setTimeout(r, 600));
		expect(reg.setLayout).not.toHaveBeenCalled();
	});

	it('on a refused layout (422) shows the server’s words and refetches the steps', async () => {
		const { reg } = stub({ setLayout: vi.fn(async () => Promise.reject(problem(422, 'a step is not of this workflow'))) });
		mount(true);
		await ready();
		const handle = node('[data-handle="s1"]');
		await fireEvent.pointerDown(handle, { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(screen.getByTestId('graph'), { clientX: 50, clientY: 50, pointerId: 1 });
		await fireEvent.pointerUp(screen.getByTestId('graph'), { clientX: 50, clientY: 50, pointerId: 1 });
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
		expect((await screen.findByRole('alert')).textContent).toContain('a step is not of this workflow');
		expect(parseFloat(node('[data-card="s1"]').style.left)).toBe(100);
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

	it('adds a step from an empty workflow', async () => {
		const { reg } = stub({ list: vi.fn(async () => []) });
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(reg.create).toHaveBeenCalledWith({ name: 'Step 1' }));
	});
});

describe('a reader', () => {
	it('sees the graph with no edit controls', async () => {
		linkList = [linkRow({})];
		stub();
		mount(false);
		await ready();
		expect(screen.getByText('Code')).toBeTruthy();
		expect(screen.queryByRole('textbox')).toBeNull();
		for (const name of [/Add a step/, /Add an answer/, /Edit prompt/, /Make first/, /Delete/, /^Output/, /^Link from/, /^Move/]) expect(screen.queryByRole('button', { name })).toBeNull();
		expect(document.querySelector('[data-handle]')).toBeNull();
		// Pan and zoom stay, as they change nothing.
		expect(screen.getByRole('button', { name: 'Fit' })).toBeTruthy();
	});

	it('cannot start a drag, so nothing is written', async () => {
		const { reg, links } = stub();
		mount(false);
		await ready();
		await dragTo(node('[data-answer="a-done"]'), at(node('[data-node="in"][data-step="s2"]')));
		expect(links.set).not.toHaveBeenCalled();
		expect(reg.setLayout).not.toHaveBeenCalled();
	});
});

describe('the view', () => {
	it('pans by dragging empty canvas and zooms with the buttons', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		const world = canvas.querySelector('.world') as HTMLElement;
		await fireEvent.pointerDown(canvas, { clientX: 5, clientY: 5, pointerId: 1 });
		await fireEvent.pointerMove(canvas, { clientX: 45, clientY: 25, pointerId: 1 });
		await fireEvent.pointerUp(canvas, { clientX: 45, clientY: 25, pointerId: 1 });
		expect(world.style.transform).toContain('translate(40px, 20px)');
		await fireEvent.click(screen.getByRole('button', { name: 'Zoom in' }));
		expect(world.style.transform).toContain('scale(1.25)');
	});
});

describe('review fixes', () => {
	const canvas = () => screen.getByTestId('graph');
	const scale = () => parseFloat(/scale\(([\d.]+)\)/.exec((canvas().querySelector('.world') as HTMLElement).style.transform)![1]);
	async function zoomTo(button: 'Zoom in' | 'Zoom out', times: number) {
		for (let i = 0; i < times; i++) await fireEvent.click(screen.getByRole('button', { name: button }));
	}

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

	it('a cancelled link drag creates no link', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-stuck"]');
		const to = at(node('[data-node="in"][data-step="s2"]'));
		await fireEvent.pointerDown(out, at(out));
		await fireEvent.pointerMove(canvas(), { ...to, pointerId: 1 });
		await fireEvent.pointerCancel(canvas(), { ...to, pointerId: 1 });
		await fireEvent.pointerUp(canvas(), { ...to, pointerId: 1 });
		expect(links.set).not.toHaveBeenCalled();
	});

	it('a cancelled tap opens no dialog', async () => {
		stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-done"]');
		await fireEvent.pointerDown(out, at(out));
		await fireEvent.pointerCancel(canvas(), at(out));
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('a cancelled card move writes nothing and puts the card back', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas(), { clientX: 50, clientY: 50, pointerId: 1 });
		await fireEvent.pointerCancel(canvas(), { clientX: 50, clientY: 50, pointerId: 1 });
		await new Promise((r) => setTimeout(r, 600));
		expect(reg.setLayout).not.toHaveBeenCalled();
		expect(parseFloat(node('[data-card="s1"]').style.left)).toBe(100);
	});

	it('a rename keeps the page mounted and an unsaved move', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const view = canvas();
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas(), { clientX: 30, clientY: 30, pointerId: 1 });
		await fireEvent.pointerUp(canvas(), { clientX: 30, clientY: 30, pointerId: 1 });
		await fireEvent.change(screen.getByLabelText('Name of step 1'), { target: { value: 'Build' } });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
		expect(canvas()).toBe(view);
		expect(parseFloat(node('[data-card="s1"]').style.left)).toBe(130);
	});

	it('sends a move still waiting for its save when the view is left', async () => {
		const { reg } = stub();
		const r = mount(true);
		await ready();
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas(), { clientX: 20, clientY: 10, pointerId: 1 });
		await fireEvent.pointerUp(canvas(), { clientX: 20, clientY: 10, pointerId: 1 });
		r.unmount();
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's1', x: 120, y: 110 }]);
	});

	it('a drop within 44 screen pixels of an input node links it at any zoom', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		await zoomTo('Zoom out', 3);
		const z = scale();
		expect(z).toBeLessThan(0.6);
		const inn = at(node('[data-node="in"][data-step="s2"]'));
		// 30 screen pixels off: 59 world pixels, beyond the old 30 world pixel radius.
		await dragTo(node('[data-answer="a-stuck"]'), { clientX: inn.clientX * z + 30, clientY: inn.clientY * z, pointerId: 1 } as never);
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
	});

	it('moves a card by the world delta at zoom 0.5 and 2, so the screen delta is divided by the zoom', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await zoomTo('Zoom out', 3);
		const lo = scale();
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas(), { clientX: 100, clientY: 50, pointerId: 1 });
		await fireEvent.pointerUp(canvas(), { clientX: 100, clientY: 50, pointerId: 1 });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(1));
		const first = vi.mocked(reg.setLayout).mock.calls[0][0][0];
		expect(first.x).toBeCloseTo(100 + 100 / lo, 6);
		expect(first.y).toBeCloseTo(100 + 50 / lo, 6);
		await zoomTo('Zoom in', 7);
		expect(scale()).toBe(2);
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas(), { clientX: 100, clientY: 50, pointerId: 1 });
		await fireEvent.pointerUp(canvas(), { clientX: 100, clientY: 50, pointerId: 1 });
		await waitFor(() => expect(reg.setLayout).toHaveBeenCalledTimes(2));
		const second = vi.mocked(reg.setLayout).mock.calls[1][0][0];
		expect(second.x).toBeCloseTo(100 + 50, 6);
		expect(second.y).toBeCloseTo(100 + 25, 6);
	});
});

// IMM-3042: the polish pass. Each test names the change it pins; the mutant that breaks it is in the commit message.
describe('creating on the canvas', () => {
	const canvas = () => screen.getByTestId('graph');

	it('double-clicking empty canvas creates a step with its input node at that point, then saves its place', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		await fireEvent.dblClick(canvas(), { clientX: 900, clientY: 500 });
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
		await fireEvent.dblClick(canvas(), { clientX: 900, clientY: 500 });
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('dragging an output to empty canvas creates a step there, linked from that output: one create, one link, one layout write', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		await dragTo(node('[data-answer="a-stuck"]'), { clientX: 1500, clientY: 300 });
		await waitFor(() => expect(links.set).toHaveBeenCalledTimes(1));
		expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's3');
		expect(reg.create).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 1500, y: 274 }]);
	});

	it('dropping an output on its own card creates nothing', async () => {
		const { reg, links } = stub();
		mount(true);
		await ready();
		await dragTo(node('[data-answer="a-done"]'), { clientX: 200, clientY: 200 });
		expect(reg.create).not.toHaveBeenCalled();
		expect(links.set).not.toHaveBeenCalled();
	});
});

describe('the Start node', () => {
	const startOut = () => node('[data-node="out"][data-step="__start"]');

	it('dragging its output to a card makes that card first through position 0', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await dragTo(startOut(), at(node('[data-node="in"][data-step="s2"]')));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s2', { position: 0 }));
		expect(reg.patch).toHaveBeenCalledTimes(1);
	});

	it('dragging it to the card that is already first writes nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await dragTo(startOut(), at(node('[data-node="in"][data-step="s1"]')));
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.patch).not.toHaveBeenCalled();
	});

	it('dragging it to empty canvas creates a step there and makes it first', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await dragTo(startOut(), { clientX: 1500, clientY: 300 });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { position: 0 }));
		expect(reg.create).toHaveBeenCalledTimes(1);
		expect(reg.setLayout).toHaveBeenCalledWith([{ id: 's3', x: 1500, y: 274 }]);
	});

	it('is moved by its body and its place is kept in this browser, per workflow', async () => {
		localStorage.removeItem(`huddle.workflow-start.${WF}`);
		const { reg } = stub();
		mount(true);
		await ready();
		const start = node('[data-start]');
		const x0 = parseFloat(start.style.left);
		await fireEvent.pointerDown(node('.start-body'), { clientX: 10, clientY: 10, pointerId: 1 });
		await fireEvent.pointerMove(screen.getByTestId('graph'), { clientX: 60, clientY: 40, pointerId: 1 });
		await fireEvent.pointerUp(screen.getByTestId('graph'), { clientX: 60, clientY: 40, pointerId: 1 });
		expect(parseFloat(start.style.left)).toBe(x0 + 50);
		expect(JSON.parse(localStorage.getItem(`huddle.workflow-start.${WF}`) ?? 'null')).toEqual({ x: x0 + 50, y: parseFloat(start.style.top) });
		// It has no row: nothing was written to the server.
		expect(reg.setLayout).not.toHaveBeenCalled();
		expect(reg.patch).not.toHaveBeenCalled();
		localStorage.removeItem(`huddle.workflow-start.${WF}`);
	});

	it('is shown to a reader, who cannot drag it', async () => {
		const { reg } = stub();
		mount(false);
		await ready();
		expect(document.querySelector('[data-start]')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Output of Start' })).toBeNull();
		await dragTo(node('[data-node="out"][data-step="__start"]'), at(node('[data-node="in"][data-step="s2"]')));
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

	it('“Ends the run” in the output dialog posts a link with a null target, and the output wears an end marker, not a line', async () => {
		const { links } = stub();
		mount(true);
		await ready();
		const out = node('[data-answer="a-stuck"]');
		await fireEvent.pointerDown(out, at(out));
		await fireEvent.pointerUp(screen.getByTestId('graph'), at(out));
		await fireEvent.change(screen.getByLabelText('Next step'), { target: { value: 'end' } });
		expect((screen.getByRole('option', { name: 'Ends the run' }) as HTMLOptionElement).value).toBe('end');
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
		// The marker sits on the output that ends, not on its neighbours.
		expect(node('[data-answer="a-stuck"]').parentElement?.querySelector('.end-mark')).toBeTruthy();
		expect(node('[data-answer="a-done"]').parentElement?.querySelector('.end-mark')).toBeNull();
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

	it('the + that adds an output is a small node on the output column, with a name', async () => {
		stub();
		mount(true);
		await ready();
		const plus = screen.getByRole('button', { name: 'Add an answer to Code' });
		expect(plus.classList.contains('node')).toBe(true);
		expect(plus.textContent).toBe('+');
		expect(plus.parentElement?.classList.contains('plus')).toBe(true);
	});
});

describe('a gesture that creates a step and then fails', () => {
	const warn = /A step was created/;

	it('reloads the workflow and says a step was created when its place cannot be saved', async () => {
		const { reg } = stub({ setLayout: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await fireEvent.dblClick(screen.getByTestId('graph'), { clientX: 900, clientY: 500 });
		expect((await screen.findByRole('alert')).textContent).toMatch(warn);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('does the same when the link from the output cannot be made', async () => {
		const { reg } = stub({}, { set: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await dragTo(node('[data-answer="a-stuck"]'), { clientX: 1500, clientY: 300 });
		expect((await screen.findByRole('alert')).textContent).toMatch(warn);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('does the same when Start’s new step cannot be made first', async () => {
		const { reg } = stub({ patch: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await dragTo(node('[data-node="out"][data-step="__start"]'), { clientX: 1500, clientY: 300 });
		expect((await screen.findByRole('alert')).textContent).toMatch(warn);
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
	});

	it('a failure before anything is created does not claim a step was', async () => {
		const { reg } = stub({ create: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await fireEvent.dblClick(screen.getByTestId('graph'), { clientX: 900, clientY: 500 });
		expect((await screen.findByRole('alert')).textContent).not.toMatch(warn);
		expect(reg.list).toHaveBeenCalledTimes(1);
	});
});

describe('moves use the tap threshold', () => {
	it('a 3px wobble on a card handle or the Start body moves and saves nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		const canvas = screen.getByTestId('graph');
		const startBefore = node('[data-start]').style.left;
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas, { clientX: 3, clientY: 0, pointerId: 1 });
		await fireEvent.pointerUp(canvas, { clientX: 3, clientY: 0, pointerId: 1 });
		await fireEvent.pointerDown(node('.start-body'), { clientX: 0, clientY: 0, pointerId: 1 });
		await fireEvent.pointerMove(canvas, { clientX: 3, clientY: 0, pointerId: 1 });
		await fireEvent.pointerUp(canvas, { clientX: 3, clientY: 0, pointerId: 1 });
		await new Promise((r) => setTimeout(r, 600));
		expect(reg.setLayout).not.toHaveBeenCalled();
		expect(parseFloat(node('[data-card="s1"]').style.left)).toBe(100);
		expect(node('[data-start]').style.left).toBe(startBefore);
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
	const canvas = () => screen.getByTestId('graph');
	const three = () => [...two(), step({ id: 's3', name: 'Ship', prompt: '', answers: [], position: 2, canvas_x: 1300, canvas_y: 100 })];
	const handle = (end: 'source' | 'target') => node(`[data-relink="${end}"]`);
	const select = async () => await fireEvent.click(screen.getByRole('button', { name: 'Link from done of Code to Check' }));
	const inOf = (id: string) => at(node(`[data-node="in"][data-step="${id}"]`));
	const outOf = (step: string, answer: string) => at(node(`[data-node="out"][data-step="${step}"][data-answer="${answer}"]`));

	it('shows the end handles only while the link is selected, never to a reader', async () => {
		linkList = [linkRow({})];
		stub();
		const r = mount(true);
		await ready();
		expect(document.querySelectorAll('[data-relink]').length).toBe(0);
		await select();
		expect([...document.querySelectorAll('[data-relink]')].map((h) => (h as HTMLElement).dataset.relink)).toEqual(['source', 'target']);
		// 44px: the invisible hit circle has a radius of 22 world pixels.
		expect(document.querySelector('.handle-hit')?.getAttribute('r')).toBe('22');
		r.unmount();
		mount(false);
		await ready();
		expect(document.querySelectorAll('[data-relink]').length).toBe(0);
		expect(document.querySelectorAll('[data-link-hit]').length).toBe(0);
	});

	it('dragging the target end to another card’s input node re-links that output to it, and nothing else', async () => {
		linkList = [linkRow({})];
		const { links } = stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		await select();
		await dragTo(handle('target'), inOf('s3'));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-done', 's3'));
		expect(links.set).toHaveBeenCalledTimes(1);
		expect(links.remove).not.toHaveBeenCalled();
	});

	it('dragging the target end to empty canvas creates a step there linked from that output', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(true);
		await ready();
		await select();
		await dragTo(handle('target'), { clientX: 1500, clientY: 600 });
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
		await select();
		await dragTo(handle('target'), inOf('s2'));
		await dragTo(handle('target'), { clientX: 800, clientY: 300 });
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
		expect(links.remove).not.toHaveBeenCalled();
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('dragging the source end to another output moves the link: the new output gets the target first, then the old one is cleared', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		expect(links.remove).toHaveBeenCalledWith('l1');
		expect(vi.mocked(links.set).mock.invocationCallOrder[0]).toBeLessThan(vi.mocked(links.remove).mock.invocationCallOrder[0]);
	});

	it('the source end can move to an output on another card, Any included', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s2', 'any'));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s2', null, 's2'));
		expect(links.remove).toHaveBeenCalledWith('l1');
	});

	it('moving onto an output that already goes elsewhere asks first, and Move link replaces it', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's3' })];
		const { links } = stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
		const dialog = await screen.findByRole('alertdialog');
		expect(dialog.textContent).toMatch(/stuck of Code already goes to Ship; that link is replaced/);
		expect(dialog.textContent).toMatch(/done of Code will end the run/);
		expect(links.remove).not.toHaveBeenCalled();
		expect(links.set).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Move link' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		expect(links.remove).toHaveBeenCalledWith('l1');
	});

	it('cancelling the confirmation changes nothing', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's3' })];
		const { links } = stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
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
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s1', 'a-stuck', 's2'));
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('a cancelled drag of either end, a tap on a handle, or a source dropped on nothing writes nothing', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub();
		mount(true);
		await ready();
		await select();
		for (const end of ['source', 'target'] as const) {
			const h = handle(end);
			const to = end === 'source' ? outOf('s1', 'a-stuck') : inOf('s2');
			await fireEvent.pointerDown(h, at(h));
			await fireEvent.pointerMove(canvas(), { ...to, pointerId: 1 });
			await fireEvent.pointerCancel(canvas(), { ...to, pointerId: 1 });
			await fireEvent.pointerUp(canvas(), { ...to, pointerId: 1 });
		}
		const t = handle('target');
		await fireEvent.pointerDown(t, at(t));
		await fireEvent.pointerUp(canvas(), { ...at(t), pointerId: 1 });
		await dragTo(handle('source'), { clientX: 1500, clientY: 600 });
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
		expect(links.remove).not.toHaveBeenCalled();
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('when the new link cannot be made, nothing is cleared: the old link stays', async () => {
		linkList = [linkRow({})];
		const { links } = stub({}, { set: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
		expect((await screen.findByRole('alert')).textContent).not.toMatch(/new link was made/);
		expect(links.remove).not.toHaveBeenCalled();
	});

	it('when the old output cannot be cleared after the new link was made, it says so and reloads', async () => {
		linkList = [linkRow({})];
		const { reg, links } = stub({}, { remove: vi.fn(async () => Promise.reject(problem(500))) });
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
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
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
		await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
		expect((await screen.findByRole('alert')).textContent).not.toMatch(/new link was made/);
	});

	it('the confirmation says an answer left unlinked will follow Any when Any is linked', async () => {
		linkList = [linkRow({}), linkRow({ id: 'l2', answer_id: 'a-stuck', to_step_id: 's3' }), linkRow({ id: 'l3', answer_id: null, to_step_id: 's3' })];
		stub({ list: vi.fn(async () => three()) });
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-stuck'));
		expect((await screen.findByRole('alertdialog')).textContent).toMatch(/done of Code will follow Any \(Ship\)/);
	});

	it('moving Any’s link confirms even onto an unlinked output, and says the unlinked answers will end the run', async () => {
		linkList = [linkRow({ id: 'l3', answer_id: null, to_step_id: 's2' })];
		const { links } = stub();
		mount(true);
		await ready();
		await fireEvent.click(screen.getByRole('button', { name: 'Link from Any of Code to Check' }));
		await dragTo(handle('source'), outOf('s2', 'any'));
		const dialog = await screen.findByRole('alertdialog');
		expect(dialog.textContent).toMatch(/unlinked answers of Code \(done, stuck\) will end the run/);
		expect(links.set).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Move link' }));
		await waitFor(() => expect(links.set).toHaveBeenCalledWith('s2', null, 's2'));
		expect(links.remove).toHaveBeenCalledWith('l3');
	});

	it('dropping the source end on its own output sends nothing', async () => {
		linkList = [linkRow({})];
		const { links } = stub();
		mount(true);
		await ready();
		await select();
		await dragTo(handle('source'), outOf('s1', 'a-done'));
		await new Promise((r) => setTimeout(r, 50));
		expect(links.set).not.toHaveBeenCalled();
		expect(links.remove).not.toHaveBeenCalled();
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('keeps a 44 screen pixel hit area at zoom 0.5, and the source never overlaps the target on a short link', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		for (let i = 0; i < 3; i++) await fireEvent.click(screen.getByRole('button', { name: 'Zoom out' }));
		await select();
		const z = 1 / 1.25 ** 3;
		const rs = [...document.querySelectorAll('.handle-hit')].map((c) => Number(c.getAttribute('r')));
		expect(rs.length).toBe(2);
		for (const r of rs) expect(r * z).toBeGreaterThanOrEqual(22 - 0.01);
		const [s, t] = [...document.querySelectorAll('[data-relink]')].map((g) => g as HTMLElement);
		const gap = Math.hypot(Number(t.dataset.cx) - Number(s.dataset.cx), Number(t.dataset.cy) - Number(s.dataset.cy));
		expect(gap).toBeGreaterThan(rs[0] + rs[1] - 0.01);
	});

	it('on a short link the source handle shrinks so it cannot steal the target', async () => {
		linkList = [linkRow({})];
		stub({ list: vi.fn(async () => [step(), step({ id: 's2', name: 'Check', prompt: '', answers: [], position: 1, canvas_x: 400, canvas_y: 232 })]) });
		mount(true);
		await ready();
		await select();
		const hs = [...document.querySelectorAll('[data-relink]')].map((g) => g as HTMLElement);
		const t = hs.find((h) => h.dataset.relink === 'target')!;
		const tr = Number(t.querySelector('.handle-hit')!.getAttribute('r'));
		expect(tr).toBe(22);
		const s = hs.find((h) => h.dataset.relink === 'source');
		if (s) {
			const sr = Number(s.querySelector('.handle-hit')!.getAttribute('r'));
			const gap = Math.hypot(Number(t.dataset.cx) - Number(s.dataset.cx), Number(t.dataset.cy) - Number(s.dataset.cy));
			expect(sr + tr).toBeLessThanOrEqual(gap + 0.01);
			expect(sr).toBeLessThan(22);
		}
	});

	it('a second finger on empty canvas while an end is held does not clear the selection', async () => {
		linkList = [linkRow({})];
		stub();
		mount(true);
		await ready();
		await select();
		const h = handle('target');
		await fireEvent.pointerDown(h, at(h));
		await fireEvent.pointerMove(canvas(), { clientX: 900, clientY: 700, pointerId: 1 });
		await fireEvent.pointerDown(canvas(), { clientX: 5, clientY: 5, pointerId: 2 });
		await fireEvent.pointerCancel(canvas(), { clientX: 900, clientY: 700, pointerId: 1 });
		expect(document.querySelectorAll('[data-relink]').length).toBe(2);
	});

	it('Start’s link can be re-targeted: the new card becomes first, and only the target end is offered', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(node('[data-link-hit="start"]'));
		expect([...document.querySelectorAll('[data-relink]')].map((h) => (h as HTMLElement).dataset.relink)).toEqual(['target']);
		await dragTo(handle('target'), inOf('s2'));
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s2', { position: 0 }));
		expect(reg.patch).toHaveBeenCalledTimes(1);
	});

	it('Start’s target end dropped on empty canvas creates a first step; back on the first card writes nothing', async () => {
		const { reg } = stub();
		mount(true);
		await ready();
		await fireEvent.click(node('[data-link-hit="start"]'));
		await dragTo(handle('target'), inOf('s1'));
		await new Promise((r) => setTimeout(r, 50));
		expect(reg.patch).not.toHaveBeenCalled();
		await dragTo(handle('target'), { clientX: 1500, clientY: 600 });
		await waitFor(() => expect(reg.patch).toHaveBeenCalledWith('s3', { position: 0 }));
	});
});

describe('canvas drags do not select text (IMM-3050)', () => {
	const root = () => document.documentElement.classList.contains('drag-no-select');
	const down = async (el: Element, init: PointerEventInit = {}) => !(await fireEvent.pointerDown(el, { pointerId: 1, button: 0, ...init }));

	afterEach(() => document.documentElement.classList.remove('drag-no-select'));

	it('prevents the default of a pointerdown on the background, a card handle and an output', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		expect(await down(canvas)).toBe(true);
		await fireEvent.pointerUp(canvas, { pointerId: 1 });
		expect(await down(node('[data-handle="s1"]'))).toBe(true);
		await fireEvent.pointerUp(canvas, { pointerId: 1 });
		expect(await down(node('[data-node="out"][data-step="s1"]'))).toBe(true);
	});

	it('leaves a form field inside the canvas alone, and a non-primary button', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		expect(await down(node('input.title'))).toBe(false);
		expect(root()).toBe(false);
		expect(await down(canvas, { button: 2 })).toBe(false);
		expect(root()).toBe(false);
	});

	it('marks the page unselectable during a drag and clears it on pointerup', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		expect(root()).toBe(false);
		await fireEvent.pointerDown(node('[data-handle="s1"]'), { pointerId: 1, button: 0 });
		expect(root()).toBe(true);
		await fireEvent.pointerUp(canvas, { pointerId: 1 });
		expect(root()).toBe(false);
	});

	it('clears it on pointercancel', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0 });
		expect(root()).toBe(true);
		await fireEvent.pointerCancel(canvas, { pointerId: 1 });
		expect(root()).toBe(false);
	});

	it('clears it when the canvas is torn down mid-drag', async () => {
		stub();
		const { unmount } = mount(true);
		const canvas = await ready();
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0 });
		expect(root()).toBe(true);
		unmount();
		expect(root()).toBe(false);
	});
});

describe('canvas drags: review fixes (IMM-3050)', () => {
	const root = () => document.documentElement.classList.contains('drag-no-select');
	afterEach(() => document.documentElement.classList.remove('drag-no-select'));

	it('lets fields inside the canvas stay selectable (iOS cannot focus a user-select:none field)', async () => {
		const { readFileSync } = await import('node:fs');
		const src = readFileSync('src/lib/components/WorkflowCanvas.svelte', 'utf8');
		const m = /(\.viewport :global\(input\),[^{]*)\{([^}]*)\}/.exec(src);
		const rule = m?.[2] ?? '';
		expect(m?.[1]).toContain('textarea');
		expect(rule).toContain('-webkit-user-select: text');
		expect(rule).toMatch(/(^|[\s;])user-select: text/);
	});

	it('a pinch whose second finger lifts outside the canvas leaves the page selectable', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0, clientX: 10, clientY: 10 });
		await fireEvent.pointerDown(canvas, { pointerId: 2, button: 0, clientX: 50, clientY: 50 });
		expect(root()).toBe(true);
		await fireEvent.pointerUp(window, { pointerId: 2 });
		expect(root()).toBe(false);
	});

	it('a window pointercancel for a lost finger clears it too', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0 });
		await fireEvent.pointerDown(canvas, { pointerId: 2, button: 0 });
		await fireEvent.pointerCancel(window, { pointerId: 2 });
		expect(root()).toBe(false);
	});

	it('a window blur clears it mid-drag', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0 });
		expect(root()).toBe(true);
		await fireEvent.blur(window);
		expect(root()).toBe(false);
	});

	it('lostpointercapture clears it once the gesture is gone', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0 });
		await fireEvent.pointerDown(canvas, { pointerId: 2, button: 0 });
		await fireEvent.pointerUp(canvas, { pointerId: 2 });
		document.documentElement.classList.add('drag-no-select');
		await fireEvent(window, new Event('lostpointercapture'));
		expect(root()).toBe(false);
	});

	it('a background pan blurs a focused title so the rename commits', async () => {
		stub();
		mount(true);
		const canvas = await ready();
		const title = node('input.title') as HTMLInputElement;
		title.focus();
		expect(document.activeElement).toBe(title);
		await fireEvent.pointerDown(canvas, { pointerId: 1, button: 0 });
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
