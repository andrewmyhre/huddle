import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import pageSource from './+page.svelte?raw';
import graphSource from '$lib/components/workflowEditor/FlowGraph.svelte?raw';
import { beforeNavigate, goto } from '$app/navigation';
import { ApiError, getMe, getSession, listOrganizations, listProjects, listRequests, listSessionEvents, listSessionPage, type Me, type Project, type Session } from '$lib/api';
import { workflowRunsRegistry, type WorkflowRunDetail } from '$lib/api/workflowRuns';
import { workflowsRegistry, type Workflow, type WorkflowsRegistry } from '$lib/api/workflows';
import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { workflowLinksRegistry, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowGroupsRegistry, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
import { acme, other, research } from '$lib/testing/orgFixtures';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';
import { narrow, NARROW_QUERY } from '$lib/narrow.svelte';
import { reactiveParams } from '$lib/testing/reactiveParams.svelte';
import { storedSwitches } from '$lib/components/workflowEditor/serverFlow';

const route = vi.hoisted(() => ({ page: { params: { org: 'acme', workflowID: '11111111-1111-4111-8111-111111111111' } } }));
vi.mock('$app/state', () => route);
vi.mock('$app/navigation', () => ({ goto: vi.fn(), beforeNavigate: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	// IMM-3212: the Run button's projects: none unless a test gives some.
	// IMM-3214: the agent stream popout's session reads, stubbed per test.
	// IMM-3236: the Run form's project default mode, Ask unless a test says otherwise.
	return {
		...actual,
		listOrganizations: vi.fn(),
		getMe: vi.fn(async () => null),
		listProjects: vi.fn(async () => []),
		getSession: vi.fn(),
		listSessionEvents: vi.fn(),
		listSessionPage: vi.fn(),
		listRequests: vi.fn(),
		getProjectPermissionMode: vi.fn(async () => ({ mode: 'ask', source: 'default', ownMode: null, inheritedMode: 'ask', inheritedSource: 'default' }))
	};
});
vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn() };
});

vi.mock('$lib/api/workflowRuns', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowRunsRegistry: vi.fn() };
});

vi.mock('$lib/api/workflowSteps', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowStepsRegistry: vi.fn() };
});
vi.mock('$lib/api/workflowLinks', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowLinksRegistry: vi.fn() };
});
vi.mock('$lib/api/workflowGroups', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowGroupsRegistry: vi.fn() };
});

const orgsMock = vi.mocked(listOrganizations);
const registryMock = vi.mocked(workflowsRegistry);
const stepsMock = vi.mocked(workflowStepsRegistry);
const linksMock = vi.mocked(workflowLinksRegistry);
const groupsMock = vi.mocked(workflowGroupsRegistry);

/** No step groups (IMM-3190), for the tests that do not use the fake server's. */
function noGroups() {
	groupsMock.mockReturnValue({ list: vi.fn().mockResolvedValue([]), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowGroupsRegistry);
}

const flow = { id: '11111111-1111-4111-8111-111111111111', organization_id: acme.id, name: 'Issue flow' } as Workflow;

function registry(get: WorkflowsRegistry['get']) {
	registryMock.mockReturnValue({ get } as WorkflowsRegistry);
}

function step(id: string, name: string, position: number, extra: Partial<WorkflowStep> = {}): WorkflowStep {
	return {
		id,
		name,
		prompt: '',
		position,
		kind: 'prompt',
		answers: [],
		output_fields: [],
		...extra
	} as WorkflowStep;
}
function link(id: string, from: string, to: string | null): WorkflowStepLink {
	return {
		id,
		from_step_id: from,
		to_step_id: to,
		answer_id: null
	} as WorkflowStepLink;
}

/** The steps and links registries, holding the given graph. */
function graph(steps: WorkflowStep[] = [], links: WorkflowStepLink[] = []) {
	let n = 0;
	const api = {
		list: vi.fn().mockResolvedValue(steps),
		create: vi.fn(async (body: { name: string; prompt?: string }) =>
			step(`new-${++n}`, body.name, steps.length, {
				prompt: body.prompt ?? ''
			})
		),
		patch: vi.fn(async (id: string, body: object) => ({ ...steps.find((s) => s.id === id)!, ...body }) as WorkflowStep),
		remove: vi.fn().mockResolvedValue(undefined)
	};
	const linksApi = {
		list: vi.fn().mockResolvedValue({ links, validation: { ok: true, warnings: [] } }),
		set: vi.fn(async (from: string, _a: string | null, to: string | null) => link(`link-${++n}`, from, to)),
		remove: vi.fn().mockResolvedValue(undefined)
	};
	stepsMock.mockReturnValue(api as unknown as WorkflowStepsRegistry);
	linksMock.mockReturnValue(linksApi as unknown as WorkflowLinksRegistry);
	return { steps: api, links: linksApi };
}

describe('workflow editor page (IMM-3184)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		noGroups();
		orgsMock.mockResolvedValue([acme]);
		graph();
	});

	it('shows the workflow title above the graph area', async () => {
		registry(vi.fn().mockResolvedValue(flow));
		render(Page);
		expect(await screen.findByRole('heading', { level: 1, name: 'Issue flow' })).toBeTruthy();
		const graph = screen.getByRole('region', { name: 'Workflow graph' });
		expect(graph.dataset.testid).toBe('workflow-graph');
		expect(registryMock).toHaveBeenCalledWith(acme.id);
	});

	it('draws Start, then a placeholder first step, in order with no positions to drag', async () => {
		registry(vi.fn().mockResolvedValue(flow));
		render(Page);
		await screen.findByRole('heading', { level: 1, name: 'Issue flow' });
		const steps = within(screen.getByRole('list', { name: 'Workflow steps' })).getAllByTestId('flow-node');
		expect(steps.map((s) => s.dataset.kind)).toEqual(['start', 'step']);
		expect(steps[0].textContent).toContain('Start');
		expect(steps[1].textContent).toContain('First step');
		expect(steps.every((s) => !s.hasAttribute('draggable') && s.style.cssText === '')).toBe(true);
	});

	it('edits a step in place and deletes it, leaving Start', async () => {
		registry(vi.fn().mockResolvedValue(flow));
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit title: First step' }));
		const input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: 'Plan' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		expect(screen.getByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
		const left = within(screen.getByRole('list', { name: 'Workflow steps' })).getAllByTestId('flow-node');
		expect(left.map((s) => s.dataset.kind)).toEqual(['start']);
	});

	it('draws no graph until the workflow loads', async () => {
		registry(vi.fn().mockRejectedValue(new ApiError(404, 'GET')));
		render(Page);
		await screen.findByRole('alert');
		expect(screen.queryByRole('list', { name: 'Workflow steps' })).toBeNull();
	});

	it('says so when the workflow cannot be read', async () => {
		registry(vi.fn().mockRejectedValue(new ApiError(404, 'GET')));
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('That workflow is already gone.');
	});

	it('says so when the organization is not found', async () => {
		orgsMock.mockResolvedValue([]);
		registry(vi.fn());
		render(Page);
		expect(await screen.findByText('There is no such organization, or you are not in it.')).toBeTruthy();
	});
});

describe('workflow editor page: load and save (IMM-3189)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		noGroups();
		orgsMock.mockResolvedValue([acme]);
		registry(vi.fn().mockResolvedValue(flow));
	});

	const stepTitles = () =>
		within(screen.getByRole('list', { name: 'Workflow steps' }))
			.getAllByTestId('flow-node')
			.filter((s) => s.dataset.kind === 'step')
			.map((s) => s.textContent ?? '');

	async function rename(from: string, to: string) {
		await fireEvent.click(await screen.findByRole('button', { name: `Edit title: ${from}` }));
		const input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: to } });
		await fireEvent.keyDown(input, { key: 'Enter' });
	}

	it('loads a sequence of steps in link order', async () => {
		const api = graph([step('a', 'Plan', 1), step('b', 'Build', 0)], [link('l1', 'b', 'a')]);
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Build' });
		expect(stepTitles().map((t) => (t.includes('Build') ? 'Build' : t.includes('Plan') ? 'Plan' : t))).toEqual(['Build', 'Plan']);
		expect(stepsMock).toHaveBeenCalledWith(acme.id, flow.id);
		expect(linksMock).toHaveBeenCalledWith(acme.id, flow.id);
		expect(api.steps.list).toHaveBeenCalled();
		expect(screen.queryByRole('note')).toBeNull();
	});

	it('saves an edit at once and says so (IMM-3201)', async () => {
		const api = graph([step('a', 'Plan', 0)]);
		render(Page);
		await rename('Plan', 'Plan it');
		await waitFor(() => expect(api.steps.patch).toHaveBeenCalledWith('a', { name: 'Plan it' }), { timeout: 2000 });
		expect((await screen.findByTestId('save-status')).textContent).toContain('Saved');
	});

	it('creates the placeholder step only once it is edited, then links a new step after it', async () => {
		const api = graph();
		render(Page);
		await rename('First step', 'Plan');
		await waitFor(
			() =>
				expect(api.steps.create).toHaveBeenCalledWith({
					name: 'Plan',
					kind: 'prompt',
					prompt: ''
				}),
			{ timeout: 2000 }
		);
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(api.links.set).toHaveBeenCalledWith('new-1', null, 'new-2'), { timeout: 2000 });
		expect(api.steps.create).toHaveBeenCalledTimes(2);
	});

	it('saves each committed change at once, with no timer, and not while typing (IMM-3201)', async () => {
		const api = graph([step('a', 'Plan', 0)]);
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Plan' });
		vi.useFakeTimers({ toFake: ['setTimeout', 'setInterval'] });
		try {
			await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
			const input = screen.getByRole('textbox', { name: 'Step title' });
			await fireEvent.input(input, { target: { value: 'Plan it' } });
			expect(api.steps.patch).not.toHaveBeenCalled();
			await fireEvent.keyDown(input, { key: 'Enter' });
			expect(api.steps.patch).toHaveBeenCalledWith('a', { name: 'Plan it' });
			expect(vi.getTimerCount()).toBe(0);
		} finally {
			vi.useRealTimers();
		}
	});

	it('shows a failed save with Retry', async () => {
		const api = graph([step('a', 'Plan', 0)]);
		api.steps.patch.mockRejectedValueOnce(new ApiError(409, 'PATCH'));
		render(Page);
		await rename('Plan', 'Plan it');
		await fireEvent.blur(window);
		const status = await screen.findByTestId('save-status');
		await waitFor(() => expect(status.textContent).toContain('A step with that name already exists in this workflow.'));
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await waitFor(() => expect(status.textContent).toContain('Saved'));
		expect(api.steps.patch).toHaveBeenCalledTimes(2);
	});

	it('loads read-only with the reason when the step groups cannot be read (IMM-3190)', async () => {
		registry(vi.fn().mockResolvedValue(flow));
		const api = graph([step('a', 'Plan', 0), step('b', 'Build', 1)], [link('l1', 'a', 'b')]);
		groupsMock.mockReturnValue({ list: vi.fn().mockRejectedValue(new ApiError(500, 'GET')), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowGroupsRegistry);
		render(Page);
		const note = await screen.findByRole('note');
		expect(note.textContent).toContain("The workflow's step groups couldn't be read, so it's shown read-only");
		// IMM-3247: no way to the classic editor (being retired), and Export YAML instead.
		expect(within(note).queryByRole('link')).toBeNull();
		expect(within(note).getByRole('button', { name: 'Export YAML' })).toBeTruthy();
		expect(stepTitles()).toHaveLength(2);
		expect(screen.queryByRole('textbox')).toBeNull();
		await fireEvent.blur(window);
		expect(screen.queryByTestId('save-status')).toBeNull();
		expect(api.steps.patch).not.toHaveBeenCalled();
	});

	it('shows a graph it cannot draw read-only, naming why, with nothing to edit', async () => {
		const fields = [{ name: 'summary', label: 'Summary', type: 'text' as const, description: '' }];
		const api = graph([step('a', 'Plan', 0, { output_fields: fields }), step('b', 'Build', 1), step('c', 'Check', 2)], [link('l1', 'a', 'b'), link('l2', 'a', 'c')]);
		render(Page);
		const note = await screen.findByRole('note');
		// IMM-3247: the reason in plain words, and Export YAML where the classic editor's link was.
		expect(note.textContent).toContain("“Build”, “Check” start at once without being exactly one parallel group, which the new editor can't show yet. It's shown read-only.");
		expect(within(note).queryByRole('link')).toBeNull();
		expect(within(note).getByRole('button', { name: 'Export YAML' })).toBeTruthy();
		expect(stepTitles()).toHaveLength(3);
		expect(stepTitles()[0]).toContain('Plan');
		expect(stepTitles()[0]).toContain('Summary');
		// No way in to edit: no buttons in the graph (titles, prompts, outputs, actions, ghosts, Add step) but the output
		// nodes (IMM-3250), focusable, with no menu and no target claimed, since the editor can't tell where they go.
		const list = screen.getByRole('list', { name: 'Workflow steps' });
		expect(within(list).queryAllByRole('button').map((b) => [b.getAttribute('aria-label'), b.getAttribute('aria-haspopup')])).toEqual([
			['Output of Plan', null],
			['Output of Build', null],
			['Output of Check', null]
		]);
		expect(screen.queryByTestId('step-actions')).toBeNull();
		expect(screen.queryByRole('textbox')).toBeNull();
		await fireEvent.click(screen.getByText('Plan'));
		expect(screen.queryByRole('textbox')).toBeNull();
		await fireEvent.blur(window);
		expect(screen.queryByTestId('save-status')).toBeNull();
		expect(api.steps.patch).not.toHaveBeenCalled();
		expect(api.steps.create).not.toHaveBeenCalled();
	});

	it('saves a step’s two outcomes as answers with their fields, and reloads them (IMM-3197)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0, { output_fields: [{ name: 'summary', label: 'Summary', type: 'text', description: '' }] })]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		const { unmount } = render(Page);
		await screen.findByRole('button', { name: 'Edit field: Summary, Text' });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Plan' }));
		const name = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.input(name, { target: { value: 'Rejected' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to output Rejected' }));
		const fieldName = await screen.findByRole('textbox', { name: 'Field name' });
		await fireEvent.input(fieldName, { target: { value: 'Reason' } });
		await fireEvent.keyDown(fieldName, { key: 'Enter' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		// Answers first, then the fields naming them; then, saved at once on its own (IMM-3201), the new field.
		expect(server.calls.map((c) => [c[0], Object.keys(c[2] as object)])).toEqual([
			['patch', ['answers']],
			['patch', ['output_fields']],
			['patch', ['output_fields']]
		]);
		const held = server.state().steps[0];
		expect(held.answers!.map((a) => a.label)).toEqual(['Done', 'Rejected']);
		expect(held.output_fields!.map((f) => [f.name, f.answer_id])).toEqual([
			['summary', held.answers![0].id],
			['reason', held.answers![1].id]
		]);
		unmount();
		// Reloaded: both outcomes with their fields, editable.
		render(Page);
		await screen.findByRole('button', { name: 'Edit output: Done' });
		expect(screen.queryByRole('note')).toBeNull();
		const rejected = screen.getByRole('group', { name: 'Output Rejected' });
		expect(within(rejected).getByRole('button', { name: 'Edit field: Reason, Text' })).toBeTruthy();
		const done = screen.getByRole('group', { name: 'Output Done' });
		expect(within(done).getByRole('button', { name: 'Edit field: Summary, Text' })).toBeTruthy();
	});

	it('shows a step with answers and shared fields read-only (IMM-3197)', async () => {
		const fields = [
			{ name: 'summary', label: 'Summary', type: 'text' as const, description: '' },
			{ name: 'reason', label: 'Reason', type: 'text' as const, description: '', answer_id: 'ans-no' }
		];
		graph([step('a', 'Plan', 0, { answers: [{ id: 'ans-no', label: 'Rejected', condition: '' }], output_fields: fields })]);
		render(Page);
		expect((await screen.findByRole('note')).textContent).toContain("can't show yet");
		expect(screen.queryByRole('button', { name: 'Edit title: Plan' })).toBeNull();
	});

	it('finishes a step left between the two writes from the save journal on reload (IMM-3197)', async () => {
		const done = '00000000-0000-4000-8000-0000000000d1';
		const summary = { name: 'summary', label: 'Summary', type: 'text' as const, description: '' };
		const answers = [
			{ id: done, label: 'Done', condition: '' },
			{ id: '00000000-0000-4000-8000-0000000000d2', label: 'Rejected', condition: '' }
		];
		const server = workflowStepsServer([step('a', 'Plan', 0, { answers, output_fields: [summary] })]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		const key = `huddle.workflowEditor.saveJournal.${flow.id}`;
		localStorage.setItem(key, JSON.stringify({ a: { summary: 'Done' }, gone: { x: 'Done' } }));
		render(Page);
		const outcome = await screen.findByRole('group', { name: 'Output Done' });
		expect(within(outcome).getByRole('button', { name: 'Edit field: Summary, Text' })).toBeTruthy();
		expect(screen.queryByRole('note')).toBeNull();
		// Unsaved as loaded: the second write follows, and the journal empties.
		await waitFor(() => expect(server.state().steps[0].output_fields).toEqual([{ ...summary, answer_id: done }]), { timeout: 2000 });
		expect(server.calls.map((c) => [c[0], Object.keys(c[2] as object)])).toEqual([['patch', ['output_fields']]]);
		await waitFor(() => expect(localStorage.getItem(key)).toBeNull());
	});

	it('loads and saves when the browser blocks site storage (IMM-3197)', async () => {
		const real = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')!;
		Object.defineProperty(globalThis, 'localStorage', {
			get() {
				throw new DOMException('blocked', 'SecurityError');
			},
			configurable: true
		});
		try {
			const server = workflowStepsServer([step('a', 'Plan', 0)]);
			stepsMock.mockReturnValue(server.steps);
			linksMock.mockReturnValue(server.links);
			render(Page);
			expect(await screen.findByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
			expect(screen.queryByRole('alert')).toBeNull();
			await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan' }));
			const input = await screen.findByRole('textbox', { name: 'Step title' });
			await fireEvent.input(input, { target: { value: 'Plan B' } });
			await fireEvent.keyDown(input, { key: 'Enter' });
			await fireEvent.blur(window);
			await waitFor(() => expect(server.state().steps[0].name).toBe('Plan B'), { timeout: 2000 });
		} finally {
			Object.defineProperty(globalThis, 'localStorage', real);
		}
	});

	it('shows the same step read-only on reload with no journal (IMM-3197)', async () => {
		localStorage.clear();
		const answers = [{ id: '00000000-0000-4000-8000-0000000000d1', label: 'Done', condition: '' }];
		const server = workflowStepsServer([step('a', 'Plan', 0, { answers, output_fields: [{ name: 'summary', label: 'Summary', type: 'text', description: '' }] })]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		render(Page);
		expect((await screen.findByRole('note')).textContent).toContain("can't show yet");
		await fireEvent.blur(window);
		expect(server.calls).toEqual([]);
	});

	it('pauses while a new outcome is named, and saves nothing when it is cancelled (IMM-3197)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0, { output_fields: [{ name: 'summary', label: 'Summary', type: 'text', description: '' }] })]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		render(Page);
		await screen.findByRole('button', { name: 'Edit field: Summary, Text' });
		await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Plan' }));
		const name = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Name every output to save.'));
		expect(server.calls).toEqual([]);
		await fireEvent.keyDown(name, { key: 'Escape' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(server.calls).toEqual([]);
		expect(screen.queryByRole('button', { name: 'Edit output: Done' })).toBeNull();
	});

	it('saves a parallel group made by dragging, and loads the same group back (IMM-3190)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0), step('b', 'Build', 1), step('c', 'Docs', 2)], [link('l1', 'a', 'b'), link('l2', 'b', 'c')]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		// jsdom lays nothing out: each step's card is a 200 by 100 box, a row apart, in a 400 wide graph.
		const top: Record<string, number> = { a: 0, b: 200, c: 400 };
		const rect = vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			const el = this as HTMLElement;
			const id = el.dataset.stepId ?? el.querySelector<HTMLElement>('[data-step-id]')?.dataset.stepId;
			const y = id !== undefined && !el.matches('ol') ? top[id] : 0;
			const [w, h] = el.matches('ol') ? [400, 600] : [200, 100];
			return { left: 0, top: y, right: w, bottom: y + h, width: w, height: h, x: 0, y, toJSON: () => ({}) } as DOMRect;
		});
		try {
			const { unmount } = render(Page);
			const grip = await screen.findByRole('button', { name: 'Drag Docs to group or move it' });
			await fireEvent.pointerDown(grip, { clientX: 100, clientY: 450, pointerType: 'mouse', button: 0 });
			// Beside Build, on its right: Docs joins Build's row, a parallel group.
			await fireEvent.pointerMove(window, { clientX: 230, clientY: 250, buttons: 1, pointerType: 'mouse' });
			await fireEvent.pointerUp(window, { clientX: 230, clientY: 250, buttons: 1, pointerType: 'mouse' });
			expect(await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' })).toBeTruthy();
			await fireEvent.blur(window);
			await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
			const held = server.state();
			expect(held.groups.map((g) => g.label)).toEqual(['Group 1']);
			expect(held.steps.map((s) => [s.name, s.kind])).toEqual([
				['Plan', 'prompt'],
				['Build', 'prompt'],
				['Docs', 'prompt'],
				['Join: Group 1', 'join']
			]);
			unmount();
			// Reloaded: the same group, editable, its join not drawn.
			render(Page);
			const group = await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' });
			expect(within(group).getByRole('button', { name: 'Edit title: Build' })).toBeTruthy();
			expect(within(group).getByRole('button', { name: 'Edit title: Docs' })).toBeTruthy();
			expect((within(group).getByRole('combobox', { name: 'Continue when' }) as HTMLSelectElement).value).toBe('all_succeed');
			expect(screen.queryByRole('note')).toBeNull();
			expect(screen.queryByRole('button', { name: 'Edit title: Join: Group 1' })).toBeNull();
		} finally {
			rect.mockRestore();
		}
	});

	it('saves First to finish on a parallel group’s join, and loads it back (IMM-3193)', async () => {
		const G = 'bbbbbbbb-0000-4000-8000-000000000001';
		const inG = { group_id: G };
		const server = workflowStepsServer(
			[step('a', 'Plan', 0), step('b', 'Build', 1, inG), step('c', 'Docs', 2, inG), step('j', 'Join: Group 1', 3, { kind: 'join', prompt: '' })],
			[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j')],
			[{ id: G, label: 'Group 1', color: 'gray' } as never]
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		const { unmount } = render(Page);
		const group = await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' });
		await fireEvent.change(within(group).getByRole('combobox', { name: 'Continue when' }), { target: { value: 'first' } });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		// Only the hidden join changes.
		expect(server.calls).toEqual([['patch', 'j', { join_rule: 'first' }]]);
		expect(server.state().steps.find((s) => s.id === 'j')!.join_rule).toBe('first');
		unmount();
		render(Page);
		const back = await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' });
		expect((within(back).getByRole('combobox', { name: 'Continue when' }) as HTMLSelectElement).value).toBe('first');
		expect(screen.queryByRole('note')).toBeNull();
	});

	it('makes a Repeat from the step menu, saves it as a loop, and loads the same Repeat back (IMM-3194)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0), step('b', 'Review', 1), step('c', 'Ship', 2)], [link('l1', 'a', 'b'), link('l2', 'b', 'c')]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'More actions for Review' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Repeat' }));
		const box = screen.getByRole('listitem', { name: 'Repeat of 1 step until an output is picked, then back to Review' });
		await fireEvent.blur(window);
		// No outcome to stop on yet: saving pauses.
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Give “Review” outputs'));
		await fireEvent.click(within(box).getByRole('button', { name: 'Give Review the outputs Done and Try again' }));
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		const held = server.state();
		const name = (id: string | null) => (id === null ? 'End' : held.steps.find((s) => s.id === id)!.name);
		const review = held.steps.find((s) => s.name === 'Review')!;
		expect(review.answers!.map((a) => a.label)).toEqual(['Done', 'Try again']);
		expect(held.links.map((l) => `${name(l.from_step_id)}${l.answer_id ? ' [Done]' : ''} > ${name(l.to_step_id)}`).sort()).toEqual(['Plan > Review', 'Review > Review', 'Review [Done] > Ship']);
		expect(held.links.find((l) => l.answer_id)!.answer_id).toBe(review.answers![0].id);
		unmount();
		// Reloaded: the same Repeat, editable, waiting for Done.
		render(Page);
		const back = await screen.findByRole('listitem', { name: 'Repeat of 1 step until Done, then back to Review' });
		expect(within(back).getByRole('button', { name: 'Edit title: Review' })).toBeTruthy();
		expect((within(back).getByRole('combobox', { name: 'Repeat until' }) as HTMLSelectElement).value).toBe(`saved-answer-${review.answers![0].id}`);
		expect(screen.queryByRole('note')).toBeNull();
	});

	it('saves a Repeat that is the last row with an End link, so the server finds no loop without a way out (IMM-3194)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0), step('b', 'Review', 1)], [link('l1', 'a', 'b')]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'More actions for Review' }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Repeat' }));
		const box = screen.getByRole('listitem', { name: 'Repeat of 1 step until an output is picked, then back to Review' });
		await fireEvent.click(within(box).getByRole('button', { name: 'Give Review the outputs Done and Try again' }));
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		const { links, steps } = server.state();
		const review = steps.find((s) => s.name === 'Review')!;
		const end = links.find((l) => l.from_step_id === review.id && l.answer_id !== null && l.to_step_id === null);
		expect(end).toBeTruthy();
		expect((await server.links.list()).validation.warnings).toEqual([]);
		// Without the End link the Done answer follows Any back round the loop: nothing ends the run, for Review or for Plan leading in.
		await server.links.remove(end!.id);
		const warnings = (await server.links.list()).validation.warnings;
		expect((warnings ?? []).map((w) => [w.kind, w.step_id])).toEqual([['no_exit', steps[0].id], ['no_exit', review.id]]);
	});

	it('loads a workflow whose step is alone in a group editable (IMM-3247)', async () => {
		graph([step('a', 'Plan', 0), step('b', 'Build', 1, { group_id: 'g1' })], [link('l1', 'a', 'b')]);
		render(Page);
		expect(await screen.findByRole('button', { name: 'Edit title: Build' })).toBeTruthy();
		expect(screen.queryByRole('note')).toBeNull();
	});

	it('asks before leaving with edits not yet saved, and not once they are', async () => {
		const api = graph([step('a', 'Plan', 0), step('b', 'Build', 1)], [link('l1', 'a', 'b')]);
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Plan' });
		const leave = () => {
			const e = new Event('beforeunload', { cancelable: true });
			window.dispatchEvent(e);
			return e.defaultPrevented;
		};
		expect(leave()).toBe(false);
		// Being saved: leaving asks.
		let landed = () => {};
		api.steps.patch.mockImplementationOnce(async (id: string, body: object) => {
			await new Promise<void>((r) => (landed = r));
			return { ...step('a', 'Plan', 0), ...body } as WorkflowStep;
		});
		await rename('Plan', 'Plan it');
		expect(leave()).toBe(true);
		landed();
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(api.steps.patch).toHaveBeenCalledWith('a', { name: 'Plan it' });
		expect(leave()).toBe(false);
		// Paused on a problem: still unsaved.
		await rename('Build', 'plan it');
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Rename one to save.'));
		expect(leave()).toBe(true);
		// Failed: still unsaved.
		api.steps.patch.mockRejectedValueOnce(new ApiError(500, 'PATCH'));
		await rename('plan it', 'Build it');
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		expect(leave()).toBe(true);
	});
});

describe('workflow editor page: for-each calls a workflow (IMM-3191)', () => {
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const NEW = '00000000-0000-4000-8000-00000000bbbb';
	const fix = { id: W, organization_id: acme.id, name: 'Fix one issue', inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const items = { name: 'items', label: 'Items', type: 'text_list' as const, description: '' };
	const gotoMock = vi.mocked(goto);
	/** Every write, to both registries, in order. */
	let order: string[];

	beforeEach(() => {
		vi.clearAllMocks();
		order = [];
		orgsMock.mockResolvedValue([acme]);
	});

	/** This workflow's steps on a fake server, the called workflows' steps, and the organization's workflows. */
	function setup(all: Workflow[] = [flow, fix]) {
		const server = workflowStepsServer([step('a', 'Find issues', 0, { output_fields: [items] })], [], [], { workflows: [W, NEW] });
		const steps = server.steps;
		// IMM-3201: writes held until released (to act while one is in flight), and writes that fail, by kind.
		let gate: Promise<void> | null = null;
		const failing: Record<string, number> = { 'step create': 0, 'step patch': 0 };
		const write = (what: string, fn: (...a: never[]) => Promise<unknown>) =>
			(async (...a: never[]) => {
				order.push(what);
				if (gate) await gate;
				if (failing[what] > 0) {
					failing[what]--;
					throw new ApiError(500, what === 'step create' ? 'POST' : 'PATCH');
				}
				return fn(...a);
			}) as never;
		const hold = () => {
			let release = () => {};
			gate = new Promise((r) => (release = r));
			return () => {
				gate = null;
				release();
			};
		};
		const tracked = { ...steps, create: write('step create', steps.create), patch: write('step patch', steps.patch) } as WorkflowStepsRegistry;
		const childSteps = { list: vi.fn().mockResolvedValue([step('x2', 'Fix it', 1), step('x1', 'Read the issue', 0)]) } as unknown as WorkflowStepsRegistry;
		stepsMock.mockImplementation((_org, id) => (id === flow.id ? tracked : childSteps));
		linksMock.mockReturnValue(server.links);
		const workflows = {
			get: vi.fn(async (id: string) => all.find((w) => w.id === id) ?? Promise.reject(new ApiError(404, 'GET'))),
			list: vi.fn(async () => all),
			create: vi.fn(async (body: { name: string }) => {
				order.push('workflow create');
				return { id: NEW, organization_id: acme.id, name: body.name, inputs: [] } as unknown as Workflow;
			})
		};
		registryMock.mockReturnValue(workflows as unknown as WorkflowsRegistry);
		return { server, workflows, failing, hold };
	}

	async function addForEach() {
		await fireEvent.click(await screen.findByRole('button', { name: 'For each item of Items' }));
		return screen.getByRole('listitem', { name: 'For each item of Items' });
	}

	it('picks an existing workflow, saves it as a for_each step with the item mapped, and opens it with ?parent=', async () => {
		const { server } = setup();
		render(Page);
		const container = await addForEach();
		await fireEvent.click(await within(container).findByRole('button', { name: 'Fix one issue' }));
		const preview = await within(container).findByRole('list', { name: 'Steps of Fix one issue' });
		expect(within(preview).getAllByRole('listitem').map((li) => li.textContent)).toEqual(['Read the issue', 'Fix it']);
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(server.state().steps[1]).toMatchObject({
			name: 'For each Items',
			kind: 'for_each',
			list_path: 'steps.find_issues.output.items',
			concurrency: 1,
			call_workflow_id: W,
			input_map: { issue: '{{item}}' }
		});
		expect(server.state().links.map((l) => [l.from_step_id, l.to_step_id])).toEqual([['a', server.state().steps[1].id]]);
		await fireEvent.click(within(container).getByRole('link', { name: 'Open' }));
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/orgs/acme/workflows/${W}/editor?parent=${flow.id}`));
	});

	it('New workflow… saves this workflow first, creates one with an item input, maps it, and opens it with ?parent=', async () => {
		const { server, workflows } = setup([flow, fix, { ...flow, id: 'other', name: 'issue flow · for each items' }]);
		render(Page);
		const container = await addForEach();
		await fireEvent.click(await within(container).findByRole('button', { name: 'New workflow…' }));
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/orgs/acme/workflows/${NEW}/editor?parent=${flow.id}`));
		expect(workflows.create).toHaveBeenCalledWith({ name: 'Issue flow · for each Items 2', inputs: [{ name: 'item', label: 'Item', required: true }] });
		// The parent's for-each is on the server before the new workflow is made, then it is pointed at it.
		expect(order).toEqual(['step create', 'workflow create', 'step patch']);
		expect(server.state().steps[1]).toMatchObject({ kind: 'for_each', call_workflow_id: NEW, input_map: { item: '{{item}}' } });
	});

	it('does not create or navigate when the parent cannot be saved, and says why', async () => {
		const { workflows, failing } = setup();
		// IMM-3201: the for-each's own save at once fails, and so does the one New workflow… makes first.
		failing['step create'] = 2;
		render(Page);
		const container = await addForEach();
		await fireEvent.click(await within(container).findByRole('button', { name: 'New workflow…' }));
		expect((await within(container).findByRole('alert')).textContent).toContain('The server refused that (500). Please try again.');
		expect(workflows.create).not.toHaveBeenCalled();
		expect(gotoMock).not.toHaveBeenCalled();
	});

	it('does not navigate while saving is paused', async () => {
		const { workflows } = setup();
		render(Page);
		const container = await addForEach();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Find issues' }));
		const input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: '!!' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		await fireEvent.click(await within(container).findByRole('button', { name: 'New workflow…' }));
		expect((await within(container).findByRole('alert')).textContent).toContain('Give “!!” a name with a letter or a digit');
		expect(workflows.create).not.toHaveBeenCalled();
		expect(gotoMock).not.toHaveBeenCalled();
	});

	it('says the new workflow was made when its link cannot be saved yet', async () => {
		const { workflows, failing } = setup();
		const made = workflows.create.getMockImplementation()!;
		workflows.create.mockImplementation(async (body) => {
			// The second save, pointing the for-each at the new workflow, fails: at once and when tried again (IMM-3201).
			failing['step patch'] = 2;
			return made(body);
		});
		render(Page);
		const container = await addForEach();
		await fireEvent.click(await within(container).findByRole('button', { name: 'New workflow…' }));
		const alert = await within(container).findByRole('alert');
		expect(alert.textContent).toContain('The server refused that (500). Please try again.');
		expect(alert.textContent).toContain('Issue flow · for each Items was created; its link will save when the editor can save.');
		expect(gotoMock).not.toHaveBeenCalled();
	});

	describe('moving to another workflow in the app with edits not saved', () => {
		const page = route.page as { params: { org: string; workflowID: string }; url?: URL };
		const here = new URL(`http://localhost/orgs/acme/workflows/${flow.id}/editor?parent=${W}`);
		type Nav = { type: string; willUnload: boolean; delta?: number; from: { url: URL }; to: { url: URL } | null; cancel: () => void };
		const guard = () => vi.mocked(beforeNavigate).mock.calls.at(-1)![0] as unknown as (n: Nav) => void;
		const nav = (href: string, extra: Partial<Nav> = {}): Nav => ({ type: 'link', willUnload: false, from: { url: here }, to: { url: new URL(href, here) }, cancel: vi.fn(), ...extra });
		const back = `/orgs/acme/workflows/${W}/editor`;
		beforeEach(() => {
			page.url = here;
			gotoMock.mockImplementation(async () => void order.push('goto'));
			// jsdom has no confirm: declined unless a test says otherwise (IMM-3191).
			vi.stubGlobal('confirm', vi.fn(() => false));
		});
		afterEach(() => {
			vi.unstubAllGlobals();
			delete page.url;
			gotoMock.mockReset();
		});

		async function renameFirst(to: string) {
			await fireEvent.click(await screen.findByRole('button', { name: 'Edit title: Find issues' }));
			const input = screen.getByRole('textbox', { name: 'Step title' });
			await fireEvent.input(input, { target: { value: to } });
			await fireEvent.keyDown(input, { key: 'Enter' });
		}

		it('saves before following the parent link, then follows it', async () => {
			const { server, hold } = setup();
			render(Page);
			const link = await screen.findByRole('link', { name: 'Fix one issue' });
			expect(link.getAttribute('href')).toBe(back);
			const release = hold();
			await renameFirst('Find them');
			const n = nav(back);
			guard()(n);
			expect(n.cancel).toHaveBeenCalled();
			release();
			await waitFor(() => expect(gotoMock).toHaveBeenCalled());
			expect(String(gotoMock.mock.calls[0][0])).toBe(`http://localhost${back}`);
			expect(order).toEqual(['step patch', 'goto']);
			expect(server.state().steps[0].name).toBe('Find them');
		});

		it('saves before going Back in the browser, then goes back', async () => {
			const { hold } = setup();
			const go = vi.spyOn(history, 'go').mockImplementation(() => {});
			render(Page);
			const release = hold();
			await renameFirst('Find them');
			const n = nav(back, { type: 'popstate', delta: -1 });
			guard()(n);
			expect(n.cancel).toHaveBeenCalled();
			release();
			await waitFor(() => expect(go).toHaveBeenCalledWith(-1));
			expect(order).toEqual(['step patch']);
			expect(gotoMock).not.toHaveBeenCalled();
			go.mockRestore();
		});

		it('stays, saying why, while saving is paused', async () => {
			setup();
			render(Page);
			await addForEach();
			await renameFirst('!!');
			const n = nav(back);
			guard()(n);
			expect(n.cancel).toHaveBeenCalled();
			const why = await screen.findByText(/Give “!!” a name with a letter or a digit/, { selector: '[role="alert"]' });
			expect(why.closest('header')).toBeTruthy();
			expect(gotoMock).not.toHaveBeenCalled();
		});

		it('saves a step added to a for-each body before leaving, in the body (IMM-3226)', async () => {
			const { server, hold } = setup();
			render(Page);
			await addForEach();
			await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
			order = [];
			const release = hold();
			await fireEvent.click(screen.getByRole('button', { name: 'Add a step to For each Items' }));
			const n = nav(back);
			guard()(n);
			expect(n.cancel).toHaveBeenCalled();
			release();
			await waitFor(() => expect(gotoMock).toHaveBeenCalled());
			expect(order).toEqual(['step create', 'goto']);
			const fe = server.state().steps.find((s) => s.kind === 'for_each')!;
			expect(server.state().steps.find((s) => s.name === 'New step')).toMatchObject({ parent_step_id: fe.id });
		});

		it('asks to leave anyway when saving is paused: yes goes without saving (IMM-3191)', async () => {
			setup();
			const ask = vi.fn((_message: string) => true);
			vi.stubGlobal('confirm', ask);
			render(Page);
			await addForEach();
			await renameFirst('!!');
			guard()(nav(back));
			await waitFor(() => expect(gotoMock).toHaveBeenCalled());
			expect(ask.mock.calls[0][0]).toMatch(/Give “!!” a name.* Leave anyway and lose these edits\?$/);
			expect(order).not.toContain('step patch');
			const again = nav(back);
			guard()(again);
			expect(again.cancel).not.toHaveBeenCalled();
		});

		it('stays with the reason when leaving anyway is declined (IMM-3191)', async () => {
			setup();
			const ask = vi.fn((_message: string) => false);
			vi.stubGlobal('confirm', ask);
			render(Page);
			await addForEach();
			await renameFirst('!!');
			guard()(nav(back));
			await screen.findByText(/Give “!!” a name with a letter or a digit/, { selector: '[role="alert"]' });
			expect(ask).toHaveBeenCalled();
			expect(gotoMock).not.toHaveBeenCalled();
		});

		/** Every write of a step edits the title again while it is being written, `times` times (IMM-3191). */
		function editDuringSaves(times: number) {
			const make = stepsMock.getMockImplementation()!;
			let n = 0;
			let name = 'Find them';
			stepsMock.mockImplementation((org, id) => {
				const reg = make(org, id) as WorkflowStepsRegistry;
				if (id !== flow.id) return reg;
				const patch = reg.patch;
				return {
					...reg,
					patch: (async (...a: Parameters<typeof patch>) => {
						// IMM-3201: the save starts as the edit commits; the next edit comes once the page has drawn it.
						await new Promise((r) => setTimeout(r, 0));
						if (n++ < times) {
							const next = `${name} ${n}`;
							await fireEvent.click(screen.getByRole('button', { name: `Edit title: ${name}` }));
							const input = screen.getByRole('textbox', { name: 'Step title' });
							await fireEvent.input(input, { target: { value: next } });
							await fireEvent.keyDown(input, { key: 'Enter' });
							name = next;
						}
						return patch(...a);
					}) as typeof patch
				};
			});
		}

		it('saves again once when an edit lands while saving, then moves (IMM-3191)', async () => {
			setup();
			editDuringSaves(1);
			render(Page);
			await renameFirst('Find them');
			guard()(nav(back));
			await waitFor(() => expect(gotoMock).toHaveBeenCalled());
			expect(order.filter((o) => o === 'step patch').length).toBe(2);
		});

		it('waits while edits keep landing while saving, each saved, then moves (IMM-3201)', async () => {
			setup();
			editDuringSaves(5);
			const ask = vi.fn((_message: string) => false);
			vi.stubGlobal('confirm', ask);
			render(Page);
			await renameFirst('Find them');
			guard()(nav(back));
			await waitFor(() => expect(gotoMock).toHaveBeenCalled());
			expect(order.filter((o) => o === 'step patch').length).toBe(6);
			expect(ask).not.toHaveBeenCalled();
		});

		it('lets a move through with nothing to save, and leaving the app to beforeunload', async () => {
			setup();
			render(Page);
			await screen.findByRole('button', { name: 'Edit title: Find issues' });
			const n = nav(back);
			guard()(n);
			expect(n.cancel).not.toHaveBeenCalled();
			await renameFirst('Find them');
			const out = nav('https://example.com/', { type: 'leave', willUnload: true });
			guard()(out);
			expect(out.cancel).not.toHaveBeenCalled();
		});
	});

	describe('opened from a parent', () => {
		const page = route.page as { params: { org: string; workflowID: string }; url?: URL };
		const parentID = flow.id;
		beforeEach(() => {
			page.params = { org: 'acme', workflowID: W };
			page.url = new URL(`http://localhost/orgs/acme/workflows/${W}/editor?parent=${parentID}`);
		});
		afterEach(() => {
			page.params = { org: 'acme', workflowID: flow.id };
			delete page.url;
		});

		it('shows the parent’s name before its own, linking back to the parent’s editor', async () => {
			setup();
			render(Page);
			expect(await screen.findByRole('heading', { level: 1, name: 'Fix one issue' })).toBeTruthy();
			const back = await screen.findByRole('link', { name: 'Issue flow' });
			expect(back.getAttribute('href')).toBe(`/orgs/acme/workflows/${parentID}/editor`);
			expect(back.closest('header')?.textContent).toMatch(/Issue flow\s*›\s*Fix one issue/);
		});

		it('ignores a ?parent= that is not a workflow id', async () => {
			setup();
			page.url = new URL(`http://localhost/orgs/acme/workflows/${W}/editor?parent=..%2F..%2Fadmin`);
			render(Page);
			await screen.findByRole('heading', { level: 1, name: 'Fix one issue' });
			expect(screen.queryByRole('link', { name: 'Back' })).toBeNull();
			expect(screen.queryByText('›')).toBeNull();
		});

		it('links Back when the parent cannot be read', async () => {
			setup([fix]);
			render(Page);
			await screen.findByRole('heading', { level: 1, name: 'Fix one issue' });
			expect((await screen.findByRole('link', { name: 'Back' })).getAttribute('href')).toBe(`/orgs/acme/workflows/${parentID}/editor`);
		});
	});
});

describe('workflow editor page: Workflow step inputs (IMM-3227)', () => {
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const fix = { id: W, organization_id: acme.id, name: 'Fix one issue', inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	/** Find issues, then a Workflow step calling Fix one issue with nothing mapped, on the fake server. */
	function setup() {
		const server = workflowStepsServer(
			[step('a', 'Find issues', 0, { prompt: 'Find them' }), step('w', 'Call', 1, { kind: 'sub_workflow', call_workflow_id: W, input_map: {} } as Partial<WorkflowStep>)],
			[link('l1', 'a', 'w')],
			[],
			{ workflows: [W] }
		);
		const childSteps = { list: vi.fn().mockResolvedValue([step('x1', 'Read the issue', 0)]) } as unknown as WorkflowStepsRegistry;
		stepsMock.mockImplementation((_org, id) => (id === flow.id ? server.steps : childSteps));
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue({ get: vi.fn(async (id: string) => [flow, fix].find((w) => w.id === id) ?? Promise.reject(new ApiError(404, 'GET'))), list: vi.fn(async () => [flow, fix]) } as unknown as WorkflowsRegistry);
		return server;
	}

	const card = () => screen.getByTestId('workflow-step-card');
	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const mapped = (server: ReturnType<typeof setup>) => server.state().steps.find((s) => s.id === 'w')!.input_map;

	it('maps an input on the card, saves it as a PATCH with undo and redo, and reloads it; a save with no edit writes nothing', async () => {
		const server = setup();
		const { unmount } = render(Page);
		const value = await screen.findByRole('button', { name: /^Value of issue:/ });
		expect(within(card()).getByTestId('call-warnings').textContent).toBe('step "Call" does not map the required input "issue" of "Fix one issue"');
		await fireEvent.click(value);
		const box = card().querySelector('textarea')!;
		await fireEvent.input(box, { target: { value: 'From {{steps.find_issues.answer}}' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await fireEvent.blur(window);
		await waitFor(() => expect(mapped(server)).toEqual({ issue: 'From {{steps.find_issues.answer}}' }));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(server.calls).toEqual([['patch', 'w', { input_map: { issue: 'From {{steps.find_issues.answer}}' } }]]);
		expect(within(card()).queryByTestId('call-warnings')).toBeNull();
		// The chip reads an earlier step's value.
		const chip = within(card()).getByRole('button', { name: /^Value of issue:/ }).querySelector('.chip') as HTMLElement;
		expect(chip.dataset.kind).toBe('step');

		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(mapped(server)).toEqual({}));
		await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(mapped(server)).toEqual({ issue: 'From {{steps.find_issues.answer}}' }));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		unmount();

		// Reloaded: the value is there, and a save with no edit writes nothing.
		const writes = server.calls.length;
		render(Page);
		const back = await screen.findByRole('button', { name: /^Value of issue:/ });
		expect(back.textContent).toBe('From {{steps.find_issues.answer}}');
		expect(screen.queryByRole('note')).toBeNull();
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('removes a leftover key, saving the whole new map', async () => {
		const server = setup();
		await server.steps.patch('w', { input_map: { issue: 'x', old: 'y' } });
		const writes = server.calls.length;
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Remove the mapping of old, no longer an input' }));
		await fireEvent.blur(window);
		await waitFor(() => expect(mapped(server)).toEqual({ issue: 'x' }));
		expect(server.calls.slice(writes)).toEqual([['patch', 'w', { input_map: { issue: 'x' } }]]);
	});

	it('pauses saving on a value the server would refuse, saying which input', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: /^Value of issue:/ }));
		const box = card().querySelector('textarea')!;
		await fireEvent.input(box, { target: { value: 'Hi {{name' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('The input issue of “Call” has a {{ that is never closed'));
		expect(server.calls).toEqual([]);
	});
});

describe('workflow editor page: a Workflow step’s Change and New workflow… (IMM-3227)', () => {
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const T = '00000000-0000-4000-8000-00000000cccc';
	const NEW = '00000000-0000-4000-8000-00000000bbbb';
	const fix = { id: W, organization_id: acme.id, name: 'Fix one issue', inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const triage = { id: T, organization_id: acme.id, name: 'Triage', inputs: [{ name: 'item', label: 'Item', required: true, description: '' }] } as unknown as Workflow;
	const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
	const gotoMock = vi.mocked(goto);

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	/** A Workflow step `w` called Call, at the top level after Find issues, or in a for-each body; PATCHes can be made to fail. */
	function setup(call: string | null, inputMap: Record<string, string>, inBody: boolean) {
		const w = step('w', 'Call', 2, { kind: 'sub_workflow', call_workflow_id: call, input_map: inputMap, ...(inBody ? { parent_step_id: 'fe' } : {}) } as Partial<WorkflowStep>);
		const server = inBody
			? workflowStepsServer(
					[step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>), step('fe', 'For each Items', 1, { kind: 'for_each', prompt: '', list_path: 'steps.find.output.items', concurrency: 1, call_workflow_id: null, input_map: {} } as Partial<WorkflowStep>), w],
					[link('l1', 'find', 'fe')],
					[],
					{ workflows: [W, T, NEW] }
				)
			: workflowStepsServer([step('a', 'Find issues', 0, { prompt: 'Find them' }), w], [link('l1', 'a', 'w')], [], { workflows: [W, T, NEW] });
		const failing = { patch: 0 };
		const steps = {
			...server.steps,
			patch: (async (...a: Parameters<typeof server.steps.patch>) => {
				if (failing.patch > 0) {
					failing.patch--;
					throw new ApiError(500, 'PATCH');
				}
				return server.steps.patch(...a);
			}) as typeof server.steps.patch
		} as WorkflowStepsRegistry;
		const childSteps = { list: vi.fn().mockResolvedValue([step('x1', 'Read the issue', 0)]) } as unknown as WorkflowStepsRegistry;
		stepsMock.mockImplementation((_org, id) => (id === flow.id ? steps : childSteps));
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		const all = [flow, fix, triage];
		const workflows = {
			get: vi.fn(async (id: string) => all.find((x) => x.id === id) ?? Promise.reject(new ApiError(404, 'GET'))),
			list: vi.fn(async () => all),
			create: vi.fn(async (body: { name: string }) => ({ id: NEW, organization_id: acme.id, name: body.name, inputs: [] }) as unknown as Workflow)
		};
		registryMock.mockReturnValue(workflows as unknown as WorkflowsRegistry);
		return { server, workflows, failing };
	}

	const card = () => screen.getByTestId('workflow-step-card');
	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const call = (server: ReturnType<typeof setup>['server']) => {
		const s = server.state().steps.find((x) => x.id === 'w')!;
		return { call_workflow_id: s.call_workflow_id, input_map: s.input_map };
	};
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

	it('keeps the map through Change and a new pick, and undo and redo restore both the workflow and the map', async () => {
		const { server } = setup(W, { issue: 'x' }, true);
		render(Page);
		await fireEvent.click(await within(await screen.findByTestId('workflow-step-card')).findByRole('button', { name: 'Change' }));
		await fireEvent.click(await within(card()).findByRole('button', { name: 'Triage' }));
		// The kept key Triage does not declare is a leftover; the item is added for the body.
		expect(await within(card()).findByRole('button', { name: 'Remove the mapping of issue, no longer an input' })).toBeTruthy();
		await fireEvent.blur(window);
		await waitFor(() => expect(call(server)).toEqual({ call_workflow_id: T, input_map: { item: '{{item}}', issue: 'x' } }));
		await saved();

		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(call(server)).toEqual({ call_workflow_id: W, input_map: { issue: 'x' } }));
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(call(server)).toEqual({ call_workflow_id: T, input_map: { item: '{{item}}', issue: 'x' } }));
		await saved();
	});

	it('New workflow… outside a body names it after the workflow and the step, adds no input, and opens it with ?parent=', async () => {
		const { server, workflows } = setup(null, {}, false);
		render(Page);
		await fireEvent.click(await within(await screen.findByTestId('workflow-step-card')).findByRole('button', { name: 'New workflow…' }));
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/orgs/acme/workflows/${NEW}/editor?parent=${flow.id}`));
		expect(workflows.create).toHaveBeenCalledWith({ name: `${flow.name} · Call` });
		expect(call(server)).toEqual({ call_workflow_id: NEW, input_map: {} });
	});

	it('New workflow… in a body adds the item input and maps it, keeping the map Change kept', async () => {
		const { server, workflows } = setup(null, { note: 'y' }, true);
		render(Page);
		await fireEvent.click(await within(await screen.findByTestId('workflow-step-card')).findByRole('button', { name: 'New workflow…' }));
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/orgs/acme/workflows/${NEW}/editor?parent=${flow.id}`));
		expect(workflows.create).toHaveBeenCalledWith({ name: `${flow.name} · Call`, inputs: [{ name: 'item', label: 'Item', required: true }] });
		expect(call(server)).toEqual({ call_workflow_id: NEW, input_map: { item: '{{item}}', note: 'y' } });
	});

	it('says the new workflow was made when its link cannot be saved yet, and does not open it', async () => {
		const { workflows, failing } = setup(null, {}, false);
		const made = workflows.create.getMockImplementation()!;
		workflows.create.mockImplementation(async (body) => {
			// The second save, pointing the step at the new workflow, fails: at once and when tried again (IMM-3201).
			failing.patch = 2;
			return made(body);
		});
		render(Page);
		await fireEvent.click(await within(await screen.findByTestId('workflow-step-card')).findByRole('button', { name: 'New workflow…' }));
		const alert = await within(card()).findByRole('alert');
		expect(alert.textContent).toContain('The server refused that (500). Please try again.');
		expect(alert.textContent).toContain(`${flow.name} · Call was created; its link will save when the editor can save.`);
		expect(gotoMock).not.toHaveBeenCalled();
	});
});

describe('workflow editor page: inputs (IMM-3199)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;

	const renameKey = `huddle.workflowEditor.renameJournal.${flow.id}`;
	const rewritten = 'Fix {{ticket}} now, not {{issue_id}} or {{steps.issue.output.x}}; again {{ ticket }}';

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	afterEach(() => {
		vi.unstubAllGlobals();
		narrow.current = false;
	});

	/** This workflow and its steps on the fake server. */
	function setup(prompt = 'Fix {{issue}} now, not {{issue_id}} or {{steps.issue.output.x}}; again {{ issue }}') {
		const server = workflowStepsServer([step('a', 'Plan', 0, { prompt })], [], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		return server;
	}

	const panel = () => screen.findByRole('complementary', { name: 'Inputs' });

	async function name(textbox: HTMLElement, value: string) {
		await fireEvent.input(textbox, { target: { value } });
		await fireEvent.keyDown(textbox, { key: 'Enter' });
	}

	it('adds an input and renames one, rewriting the prompts, both saved; a reload shows them', async () => {
		const server = setup();
		const { unmount } = render(Page);
		const side = await panel();
		await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
		await name(await within(side).findByRole('textbox', { name: 'Input name' }), 'customer_name');
		await fireEvent.blur(window);
		await waitFor(() => expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue', 'customer_name']));
		expect((server.state().workflow?.inputs ?? [])[1]).toEqual({ name: 'customer_name', label: 'Customer name', required: true, description: '' });

		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
		await name(within(side).getByRole('textbox', { name: 'Input name' }), 'ticket');
		await fireEvent.blur(window);
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{ticket}} now, not {{issue_id}} or {{steps.issue.output.x}}; again {{ ticket }}'));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect((server.state().workflow?.inputs ?? []).map((i) => [i.name, i.label])).toEqual([
			['ticket', 'Ticket'],
			['customer_name', 'Customer name']
		]);
		expect(server.calls.map((c) => c[0])).toEqual(['workflow', 'workflow', 'patch']);
		expect(server.calls[2][2]).toEqual({ prompt: 'Fix {{ticket}} now, not {{issue_id}} or {{steps.issue.output.x}}; again {{ ticket }}' });

		unmount();
		render(Page);
		const again = await panel();
		const rows = within(again).getAllByTestId('input-row');
		expect(rows.map((r) => r.querySelector('.name')?.textContent)).toEqual(['ticket', 'customer_name']);
		// No prompt mentions customer_name yet.
		expect(rows.map((r) => r.classList.contains('unused'))).toEqual([false, true]);
	});

	/** Renames issue to ticket; the inputs save, the prompt write fails (IMM-3199). */
	async function renameWithPromptFailing(server: ReturnType<typeof setup>) {
		const side = await panel();
		server.failNext(new ApiError(500, 'PATCH'), 'patch');
		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
		await name(within(side).getByRole('textbox', { name: 'Input name' }), 'ticket');
		await fireEvent.blur(window);
		const status = await screen.findByTestId('save-status');
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['ticket']);
		expect(server.state().steps[0].prompt).toContain('{{issue}}');
		expect(JSON.parse(localStorage.getItem(renameKey)!)).toEqual([{ from: 'issue', to: 'ticket' }]);
		// Not opened from a parent: no hint about one.
		expect(screen.queryByTestId('inputs-note')).toBeNull();
		return status;
	}

	it('a rename whose prompt write fails converges on Retry, then clears its journal (IMM-3199)', async () => {
		const server = setup();
		render(Page);
		const status = await renameWithPromptFailing(server);
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await waitFor(() => expect(status.textContent).toContain('Saved'));
		expect(server.state().steps[0].prompt).toBe(rewritten);
		expect(localStorage.getItem(renameKey)).toBeNull();
	});

	it('a reload after a rename whose prompt write failed finishes the rewrite and saves it (IMM-3199)', async () => {
		const server = setup();
		const { unmount } = render(Page);
		await renameWithPromptFailing(server);
		unmount();
		server.calls.length = 0;
		render(Page);
		await panel();
		await waitFor(() => expect(server.state().steps[0].prompt).toBe(rewritten), { timeout: 2000 });
		expect(server.calls.map((c) => c[0])).toEqual(['patch']);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(localStorage.getItem(renameKey)).toBeNull();
	});

	it('drops a stale rename journal on load and writes nothing (IMM-3199)', async () => {
		const server = setup();
		// issue is still declared: the inputs never changed, so the prompts are right as they are.
		localStorage.setItem(renameKey, JSON.stringify([{ from: 'issue', to: 'ticket' }]));
		render(Page);
		await panel();
		await waitFor(() => expect(localStorage.getItem(renameKey)).toBeNull());
		await fireEvent.blur(window);
		expect(server.calls).toEqual([]);
	});

	it('saves an input edit while the steps are paused on a problem, which still shows (IMM-3199)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0, { prompt: '{{issue}}' }), step('b', 'Build', 1)], [link('l1', 'a', 'b')], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		render(Page);
		const side = await panel();
		// Two steps called the same, ignoring case: the steps wait.
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Build' }));
		const title = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(title, { target: { value: 'plan' } });
		await fireEvent.keyDown(title, { key: 'Enter' });
		await fireEvent.click(within(side).getByRole('checkbox', { name: 'Required: issue' }));
		await fireEvent.blur(window);
		await waitFor(() => expect((server.state().workflow?.inputs ?? [])[0].required).toBe(false));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Rename one to save.'));
		expect(server.calls.map((c) => c[0])).toEqual(['workflow']);
		expect(server.state().steps[1].name).toBe('Build');
	});

	it('keeps a rename waiting while the steps are paused, then writes inputs and prompts together (IMM-3199)', async () => {
		const server = workflowStepsServer([step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' }), step('b', 'Build', 1)], [link('l1', 'a', 'b')], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		render(Page);
		const side = await panel();
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Build' }));
		const title = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(title, { target: { value: 'plan' } });
		await fireEvent.keyDown(title, { key: 'Enter' });
		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
		await name(within(side).getByRole('textbox', { name: 'Input name' }), 'ticket');
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Rename one to save.'));
		expect(screen.getByTestId('save-status').textContent).toContain('renamed input waits');
		// Nothing was sent: the server still declares issue, and the prompt still says it.
		expect(server.calls).toEqual([]);
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue']);
		// Clear the problem: both land, and the journal goes.
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: plan' }));
		const again = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(again, { target: { value: 'Build' } });
		await fireEvent.keyDown(again, { key: 'Enter' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['ticket']);
		expect(server.state().steps[0].prompt).toBe('Fix {{ticket}}');
		expect(localStorage.getItem(renameKey)).toBeNull();
	});

	it('a committed prompt that writes {{customer}} creates the input, not per keystroke; both save and a reload shows them (IMM-3200)', async () => {
		const server = setup('Fix {{issue}}');
		const { unmount } = render(Page);
		const side = await panel();
		const names = () => within(side).getAllByTestId('input-row').map((r) => r.querySelector('.name')?.textContent);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit prompt' }));
		const area = screen.getByRole('combobox', { name: 'Step prompt' });
		await fireEvent.input(area, { target: { value: 'Fix {{issue}} for {{customer}}' } });
		// Not per keystroke: nothing until the prompt is committed.
		expect(names()).toEqual(['issue']);
		await fireEvent.blur(area);
		expect(names()).toEqual(['issue', 'customer']);
		expect([...screen.getByTestId('prompt-text').querySelectorAll('.chip')].map((c) => c.getAttribute('data-kind'))).toEqual(['input', 'input']);
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(server.state().workflow?.inputs).toEqual([
			{ name: 'issue', label: 'Issue', required: true, description: '' },
			{ name: 'customer', label: 'Customer', required: true, description: '' }
		]);
		expect(server.state().steps[0].prompt).toBe('Fix {{issue}} for {{customer}}');
		expect(server.calls.map((c) => c[0])).toEqual(['workflow', 'patch']);

		unmount();
		render(Page);
		const again = await panel();
		expect(within(again).getAllByTestId('input-row').map((r) => r.querySelector('.name')?.textContent)).toEqual(['issue', 'customer']);
		expect(within(again).getAllByTestId('input-row').map((r) => r.classList.contains('unused'))).toEqual([false, false]);
	});

	it('the one-tap fix rewrites an invalid placeholder and creates its input (IMM-3200)', async () => {
		const server = setup('Fix {{issue}} for {{Customer Name}}');
		render(Page);
		const side = await panel();
		await fireEvent.click(await screen.findByRole('button', { name: 'Use {{customer_name}}' }));
		expect(within(side).getAllByTestId('input-row').map((r) => r.querySelector('.name')?.textContent)).toEqual(['issue', 'customer_name']);
		await fireEvent.blur(window);
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{issue}} for {{customer_name}}'));
		await waitFor(() => expect((server.state().workflow?.inputs ?? []).map((i) => [i.name, i.label])).toEqual([['issue', 'Issue'], ['customer_name', 'Customer name']]));
	});

	it('opened from a parent, {{item}} and {{item_index}} are made inputs like any name; {{item.x}} is not (IMM-3200)', async () => {
		const page = route.page as { url?: URL };
		page.url = new URL(`http://localhost/orgs/acme/workflows/${flow.id}/editor?parent=00000000-0000-4000-8000-00000000aaaa`);
		try {
			setup('Fix {{issue}}');
			render(Page);
			const side = await panel();
			await fireEvent.click(await screen.findByRole('button', { name: 'Edit prompt' }));
			const area = screen.getByRole('combobox', { name: 'Step prompt' });
			await fireEvent.input(area, { target: { value: 'Do {{item}} at {{item_index}} for {{who}} on {{item.title}}' } });
			await fireEvent.blur(area);
			expect(within(side).getAllByTestId('input-row').map((r) => r.querySelector('.name')?.textContent)).toEqual(['issue', 'item', 'item_index', 'who']);
			expect([...screen.getByTestId('prompt-text').querySelectorAll('.chip')].map((c) => c.getAttribute('data-kind'))).toEqual(['input', 'input', 'input', 'invalid']);
		} finally {
			delete page.url;
		}
	});

	it('opened from a parent, a rename says to update the parent’s for-each map (IMM-3199)', async () => {
		const page = route.page as { url?: URL };
		page.url = new URL(`http://localhost/orgs/acme/workflows/${flow.id}/editor?parent=00000000-0000-4000-8000-00000000aaaa`);
		try {
			setup();
			render(Page);
			const side = await panel();
			expect(within(side).queryByTestId('inputs-note')).toBeNull();
			await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
			await name(within(side).getByRole('textbox', { name: 'Input name' }), 'ticket');
			expect(within(side).getByTestId('inputs-note').textContent).toBe("The parent's for-each maps issue; update it there.");
		} finally {
			delete page.url;
		}
	});

	it('shows a refused inputs save with Retry', async () => {
		const server = setup();
		render(Page);
		const side = await panel();
		server.failNext(new ApiError(500, 'PATCH'));
		await fireEvent.click(within(side).getByRole('checkbox', { name: 'Required: issue' }));
		await fireEvent.blur(window);
		const status = await screen.findByTestId('save-status');
		await waitFor(() => expect(status.textContent).toContain('The inputs were not saved.'));
		expect((server.state().workflow?.inputs ?? [])[0].required).toBe(true);
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await waitFor(() => expect(status.textContent).toContain('Saved'));
		expect((server.state().workflow?.inputs ?? [])[0].required).toBe(false);
	});

	it('floats the inputs over the graph’s top-right corner, the graph keeping its full width (IMM-3209)', async () => {
		setup();
		render(Page);
		const side = await panel();
		const float = screen.getByTestId('editor-panel');
		expect(float.contains(side)).toBe(true);
		// Over the graph, below the title bar: not a column beside the graph, not in the header.
		expect(float.closest('.body')).toBeTruthy();
		expect(float.closest('header')).toBeNull();
		expect(screen.getByTestId('workflow-graph').contains(float)).toBe(false);
		expect(pageSource).toMatch(/\.float \{[^}]*position: absolute;[^}]*top: [^;]+;[^}]*right: [^;]+;[^}]*max-height: [^;]+;/);
		expect(pageSource).toMatch(/\.graph-area \{[^}]*width: 100%;/);
		// No Inputs button or sheet any more.
		expect(screen.queryByRole('button', { name: /^Inputs \(/ })).toBeNull();
		expect(screen.queryByRole('dialog')).toBeNull();
	});

	it('on a phone the panel starts as a pill with no names; expanded, inputs are added there, with no sheet (IMM-3209)', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		const server = setup();
		render(Page);
		const side = await panel();
		expect(screen.queryByRole('button', { name: /^Inputs \(/ })).toBeNull();
		expect(screen.queryByRole('dialog')).toBeNull();
		// IMM-3209 (owner 2026-12-11): collapsed on a phone is a pill, Undo, Redo and "Inputs N" in a row, no names.
		expect(side.classList.contains('pill')).toBe(true);
		expect(within(side).queryAllByTestId('input-row')).toHaveLength(0);
		// IMM-3256: unless the search is open, whose field goes under the toolbar.
		expect(pageSource).toMatch(/\.float:has\(:global\(\.inputs-panel\.pill\)\):not\(:has\(:global\(\.editor-search\)\)\) \{[^}]*flex-direction: row;/);
		// The graph's first row starts below the pill.
		expect(pageSource).toMatch(/@media \(max-width: 760px\) \{\s*\.graph-area \{\s*--flow-pad-top: [^;]+;/);
		expect(graphSource).toMatch(/padding: var\(--flow-pad-top, 2\.5rem\) /);
		expect(within(side).queryByRole('button', { name: 'Add an input' })).toBeNull();
		// The toolbar is in the panel, above the inputs, collapsed or not.
		const bar = screen.getByRole('group', { name: 'Editor' });
		expect(screen.getByTestId('editor-panel').contains(bar)).toBe(true);
		const expand = within(side).getByRole('button', { name: 'Expand inputs (1)' });
		await fireEvent.click(expand);
		await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
		await name(await within(side).findByRole('textbox', { name: 'Input name' }), 'Repo URL');
		await fireEvent.blur(window);
		await waitFor(() => expect((server.state().workflow?.inputs ?? []).map((i) => [i.name, i.label])).toEqual([['issue', 'Issue'], ['repo_url', 'Repo url']]));
		// Escape while naming only cancels; nothing else closes.
		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
		await fireEvent.keyDown(within(side).getByRole('textbox', { name: 'Input name' }), { key: 'Escape' });
		expect(within(side).getByRole('button', { name: 'Edit input name: issue' })).toBeTruthy();
	});

	it('read-only shows the inputs with nothing to edit', async () => {
		const server = setup();
		groupsMock.mockReturnValue({ list: vi.fn().mockRejectedValue(new ApiError(500, 'GET')) } as unknown as WorkflowGroupsRegistry);
		render(Page);
		const side = await panel();
		await screen.findByRole('note');
		expect(within(side).getAllByTestId('input-row').map((r) => r.querySelector('.name')?.textContent)).toEqual(['issue']);
		expect(within(side).queryByRole('button', { name: 'Add an input' })).toBeNull();
		expect(within(side).queryByRole('toolbar')).toBeNull();
		await fireEvent.blur(window);
		expect(server.calls).toEqual([]);
	});
});

describe('workflow editor page: undo, redo and the toolbar (IMM-3201)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const renameKey = `huddle.workflowEditor.renameJournal.${flow.id}`;
	const A1 = '00000000-0000-4000-8000-0000000000a1';
	const A2 = '00000000-0000-4000-8000-0000000000a2';

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	afterEach(() => {
		vi.unstubAllGlobals();
		narrow.current = false;
	});

	/** Plan then Build on the fake server, with the workflow's one input. */
	function setup(steps: WorkflowStep[] = [step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' }), step('b', 'Build', 1)], links: WorkflowStepLink[] = [link('l1', 'a', 'b')]) {
		const server = workflowStepsServer(steps, links, [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		return server;
	}

	const toolbar = () => screen.findByRole('group', { name: 'Editor' });
	const button = (name: 'Undo' | 'Redo') => within(screen.getByRole('group', { name: 'Editor' })).getByRole('button', { name }) as HTMLButtonElement;
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

	async function retitle(from: string, to: string) {
		await fireEvent.click(await screen.findByRole('button', { name: `Edit title: ${from}` }));
		const input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: to } });
		await fireEvent.keyDown(input, { key: 'Enter' });
	}

	it('undo saves the old value and redo the new; the buttons are disabled with nothing to do, a new change clears redo', async () => {
		const server = setup();
		render(Page);
		const bar = await toolbar();
		// IMM-3209: at the top of the floating panel, above the inputs.
		const float = screen.getByTestId('editor-panel');
		expect(float.contains(bar)).toBe(true);
		expect(bar.compareDocumentPosition(within(float).getByTestId('inputs-panel')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		// IMM-3209: square icons, not text glyphs.
		expect([...bar.querySelectorAll('button[aria-label="Undo"] svg, button[aria-label="Redo"] svg')].map((i) => [i.getAttribute('width'), i.getAttribute('height')])).toEqual([
			['16', '16'],
			['16', '16']
		]);
		expect(button('Undo').disabled).toBe(true);
		expect(button('Redo').disabled).toBe(true);
		expect(button('Undo').title).toBe('Undo (Ctrl+Z)');
		expect(button('Redo').title).toBe('Redo (Ctrl+Y)');
		// IMM-3201 review: the shortcuts are announced too.
		expect(button('Undo').getAttribute('aria-keyshortcuts')).toBe('Control+Z Meta+Z');
		expect(button('Redo').getAttribute('aria-keyshortcuts')).toBe('Control+Shift+Z Meta+Shift+Z Control+Y');
		await retitle('Plan', 'Plan it');
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));
		expect(button('Undo').disabled).toBe(false);
		expect(button('Redo').disabled).toBe(true);

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan'));
		await saved();
		expect(screen.getByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
		expect(button('Undo').disabled).toBe(true);
		expect(button('Redo').disabled).toBe(false);

		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));
		expect(button('Redo').disabled).toBe(true);

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan'));
		await retitle('Build', 'Make');
		await waitFor(() => expect(server.state().steps[1].name).toBe('Make'));
		expect(button('Redo').disabled).toBe(true);
		expect(button('Undo').disabled).toBe(false);
	});

	it('a prompt that creates {{customer}} saves at once; one undo takes back the prompt and the input, one redo puts both back (IMM-3201)', async () => {
		const server = setup();
		render(Page);
		await toolbar();
		const side = screen.getByTestId('inputs-panel');
		const names = () => within(side).getAllByTestId('input-row').map((r) => r.querySelector('.name')?.textContent);
		const serverNames = () => (server.state().workflow?.inputs ?? []).map((i) => i.name);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit prompt' }));
		const area = screen.getByRole('combobox', { name: 'Step prompt' });
		await fireEvent.input(area, { target: { value: 'Fix {{issue}} for {{customer}}' } });
		await fireEvent.blur(area);
		expect(names()).toEqual(['issue', 'customer']);
		// Saved at once, no window blur: the inputs PATCH and the step write in the one save.
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{issue}} for {{customer}}'));
		await waitFor(() => expect(serverNames()).toEqual(['issue', 'customer']));
		await saved();

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{issue}}'));
		await waitFor(() => expect(serverNames()).toEqual(['issue']));
		await saved();
		expect(names()).toEqual(['issue']);
		// One entry: nothing left to undo.
		expect(button('Undo').disabled).toBe(true);

		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{issue}} for {{customer}}'));
		await waitFor(() => expect(serverNames()).toEqual(['issue', 'customer']));
		await saved();
		expect(names()).toEqual(['issue', 'customer']);
		expect(button('Redo').disabled).toBe(true);
	});

	it('the one-tap slug fix and the input it creates are one undo entry (IMM-3201)', async () => {
		const server = setup([step('a', 'Plan', 0, { prompt: 'Fix {{issue}} for {{Customer Name}}' }), step('b', 'Build', 1)]);
		render(Page);
		await toolbar();
		const serverNames = () => (server.state().workflow?.inputs ?? []).map((i) => i.name);
		await fireEvent.click(await screen.findByRole('button', { name: 'Use {{customer_name}}' }));
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{issue}} for {{customer_name}}'));
		await waitFor(() => expect(serverNames()).toEqual(['issue', 'customer_name']));
		await saved();

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{issue}} for {{Customer Name}}'));
		await waitFor(() => expect(serverNames()).toEqual(['issue']));
		expect(button('Undo').disabled).toBe(true);
	});

	it('undo of a delete re-creates the step with the settings the editor does not show, its answers’ conditions and its link', async () => {
		const server = setup([
			step('a', 'Plan', 0, {
				prompt: 'Think',
				skill: 'review',
				profile: 'big',
				memory_limit: '2Gi',
				cpu_limit: '1',
				answers: [
					{ id: A1, label: 'Approved', condition: 'When the plan holds' },
					{ id: A2, label: 'Rejected', condition: '' }
				]
			} as Partial<WorkflowStep>),
			step('b', 'Build', 1)
		]);
		render(Page);
		await toolbar();
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete Plan' }));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Build']));
		await saved();

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan', 'Build']));
		await saved();
		const back = server.state().steps[0];
		expect(back.id).not.toBe('a');
		expect(back).toMatchObject({ prompt: 'Think', skill: 'review', profile: 'big', memory_limit: '2Gi', cpu_limit: '1' });
		expect(back.answers!.map((a) => [a.label, a.condition])).toEqual([
			['Approved', 'When the plan holds'],
			['Rejected', '']
		]);
		expect(server.state().links.map((l) => [l.from_step_id, l.to_step_id])).toEqual([[back.id, 'b']]);

		// Deleted again by redo and brought back again by undo: the same settings.
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Build']));
		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan', 'Build']));
		await saved();
		expect(server.state().steps[0]).toMatchObject({ skill: 'review', profile: 'big' });
		expect(server.state().steps[0].answers!.map((a) => a.condition)).toEqual(['When the plan holds', '']);
	});

	it('a new step that takes a deleted step’s place is created plain; undoing back to the deleted one restores its settings', async () => {
		const server = setup([step('a', 'Plan', 0), step('b', 'Build', 1, { skill: 'builder' } as Partial<WorkflowStep>)]);
		render(Page);
		await toolbar();
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete Build' }));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
		await saved();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(server.state().steps).toHaveLength(2));
		await saved();
		expect(server.state().steps[1].skill ?? '').toBe('');

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
		await saved();
		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan', 'Build']));
		await saved();
		expect(server.state().steps[1].skill).toBe('builder');
	});

	it('Ctrl or Cmd+Z undoes, Ctrl+Shift+Z and Ctrl+Y redo; in a text field they are the browser’s', async () => {
		const server = setup();
		render(Page);
		await toolbar();
		await retitle('Plan', 'Plan it');
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));

		expect(await fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })).toBe(false);
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan'));
		await fireEvent.keyDown(document.body, { key: 'Z', ctrlKey: true, shiftKey: true });
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));
		await fireEvent.keyDown(document.body, { key: 'z', metaKey: true });
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan'));
		await fireEvent.keyDown(document.body, { key: 'y', ctrlKey: true });
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));
		await saved();

		// Editing a title: Ctrl+Z is left to the text field.
		const writes = server.calls.length;
		await fireEvent.click(screen.getByRole('button', { name: 'Edit title: Plan it' }));
		const input = screen.getByRole('textbox', { name: 'Step title' });
		expect(await fireEvent.keyDown(input, { key: 'z', ctrlKey: true })).toBe(true);
		expect(screen.getByRole('textbox', { name: 'Step title' })).toBe(input);
		expect(server.calls.length).toBe(writes);
		expect(button('Redo').disabled).toBe(true);

		// IMM-3201 review: nor in a select, or while an input method composes.
		await fireEvent.keyDown(input, { key: 'Escape' });
		const select = document.createElement('select');
		document.body.append(select);
		expect(await fireEvent.keyDown(select, { key: 'z', ctrlKey: true })).toBe(true);
		select.remove();
		expect(await fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true, isComposing: true })).toBe(true);
		expect(server.calls.length).toBe(writes);
		expect(button('Redo').disabled).toBe(true);
	});

	it('read-only has no editing toolbar (IMM-3256: Search alone) and takes no shortcut', async () => {
		const server = setup();
		groupsMock.mockReturnValue({ list: vi.fn().mockRejectedValue(new ApiError(500, 'GET')) } as unknown as WorkflowGroupsRegistry);
		render(Page);
		await screen.findByRole('note');
		expect(within(screen.getByRole('group', { name: 'Editor' })).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Search']);
		// IMM-3209: the floating panel still shows the inputs.
		expect(within(screen.getByTestId('editor-panel')).getAllByTestId('input-row')).toHaveLength(1);
		expect(await fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })).toBe(true);
		expect(await fireEvent.keyDown(document.body, { key: 'y', ctrlKey: true })).toBe(true);
		expect(server.calls).toEqual([]);
	});

	it('on a phone the toolbar sits at the top of the collapsed floating panel, not in the title bar (IMM-3209)', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		setup();
		render(Page);
		const bar = await toolbar();
		expect(bar.closest('header')).toBeNull();
		expect(screen.getByTestId('editor-panel').contains(bar)).toBe(true);
		expect(screen.getByRole('button', { name: 'Expand inputs (1)' })).toBeTruthy();
	});

	it('undo of an input rename restores the input and the prompts, journalled as the reverse rename', async () => {
		const server = setup();
		render(Page);
		const side = await screen.findByRole('complementary', { name: 'Inputs' });
		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
		const textbox = within(side).getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(textbox, { target: { value: 'ticket' } });
		await fireEvent.keyDown(textbox, { key: 'Enter' });
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{ticket}}'));
		await saved();
		expect(localStorage.getItem(renameKey)).toBeNull();

		// The undo's prompt write fails: the inputs are back to issue, the prompt still says ticket, the journal says so.
		server.failNext(new ApiError(500, 'PATCH'), 'patch');
		await fireEvent.click(button('Undo'));
		const status = screen.getByTestId('save-status');
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		// IMM-3201 review: the status text is the live region; Retry sits beside it, not in it.
		expect(status.getAttribute('role')).toBe('status');
		expect(within(status).queryByRole('button')).toBeNull();
		expect(status.textContent).toContain('Please try again.');
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue']);
		expect(server.state().steps[0].prompt).toBe('Fix {{ticket}}');
		expect(JSON.parse(localStorage.getItem(renameKey)!)).toEqual([{ from: 'ticket', to: 'issue' }]);
		expect(within(side).getByRole('button', { name: 'Edit input name: issue' })).toBeTruthy();

		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await saved();
		expect(server.state().steps[0].prompt).toBe('Fix {{issue}}');
		expect(localStorage.getItem(renameKey)).toBeNull();

		// Redo renames again, prompts too.
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps[0].prompt).toBe('Fix {{ticket}}'));
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['ticket']);
	});

	it('a held-back input edit that is not a rename does not say the renamed input waits (IMM-3199 review)', async () => {
		const server = setup();
		render(Page);
		const side = await screen.findByRole('complementary', { name: 'Inputs' });
		// A rename whose inputs land and whose prompt write fails: it stays journalled.
		server.failNext(new ApiError(500, 'PATCH'), 'patch');
		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: issue' }));
		const textbox = within(side).getByRole('textbox', { name: 'Input name' });
		await fireEvent.input(textbox, { target: { value: 'ticket' } });
		await fireEvent.keyDown(textbox, { key: 'Enter' });
		const status = screen.getByTestId('save-status');
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		// The steps pause on a problem, then an input edit that is no rename waits with them.
		await retitle('Build', 'plan');
		await waitFor(() => expect(status.textContent).toContain('Rename one to save.'));
		await fireEvent.click(within(side).getByRole('checkbox', { name: 'Required: ticket' }));
		await waitFor(() => expect(status.textContent).toContain('Rename one to save.'));
		expect(status.textContent).not.toContain('renamed input waits');
	});

	it('a change that changes nothing (a type set to the type it has) is neither kept nor saved (IMM-3201 review)', async () => {
		const server = setup([step('a', 'Plan', 0, { output_fields: [{ name: 'summary', label: 'Summary', type: 'text', description: '' }] } as Partial<WorkflowStep>), step('b', 'Build', 1)]);
		render(Page);
		await toolbar();
		const tools = await screen.findByRole('toolbar', { name: 'Field Summary' });
		await fireEvent.click(within(tools).getByRole('button', { name: 'Text field' }));
		expect(button('Undo').disabled).toBe(true);
		expect(screen.getByTestId('save-status').textContent?.trim()).toBe('');
		expect(server.calls).toEqual([]);
		// A real change is kept.
		await fireEvent.click(within(tools).getByRole('button', { name: 'Number field' }));
		await waitFor(() => expect(server.state().steps[0].output_fields![0].type).toBe('number'));
		expect(button('Undo').disabled).toBe(false);
	});

	it('undoing back to the start of a workflow that had no steps leaves it with none on the server; redo writes the step again (IMM-3201 review)', async () => {
		const server = setup([], []);
		render(Page);
		await toolbar();
		await retitle('First step', 'Plan');
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
		await saved();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(server.state().steps).toHaveLength(2));
		await saved();

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
		await saved();
		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps).toEqual([]));
		await saved();
		// The placeholder is shown again, and not written.
		expect(screen.getByRole('button', { name: 'Edit title: First step' })).toBeTruthy();
		expect(server.state().steps).toEqual([]);

		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
		await saved();
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps).toHaveLength(2));
		await saved();
		await fireEvent.click(button('Undo'));
		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps).toEqual([]));
		await saved();
	});

	describe('undo with saves in flight, failing, and of deletes (IMM-3201 review)', () => {
		const W = '22222222-2222-4222-8222-222222222222';
		const names = (server: ReturnType<typeof setup>) => server.state().steps.map((s) => s.name);
		/** The links as names: `From [answer] > To`. */
		const links = (server: ReturnType<typeof setup>) => {
			const held = server.state();
			const name = (id: string | null) => (id === null ? 'End' : held.steps.find((s) => s.id === id)!.name);
			const answer = (id: string | null) => (id === null ? '' : ` [${held.steps.flatMap((s) => s.answers ?? []).find((a) => a.id === id)!.label}]`);
			return held.links.map((l) => `${name(l.from_step_id)}${answer(l.answer_id)} > ${name(l.to_step_id)}`).sort();
		};
		/** The steps' writes, held while `hold()`'s release is not called: to act while a save is in flight. */
		function gated(server: ReturnType<typeof setup>) {
			let gate: Promise<void> | null = null;
			const wrap = <F extends (...a: never[]) => Promise<unknown>>(fn: F) => (async (...a: Parameters<F>) => {
				if (gate) await gate;
				return fn(...a);
			}) as unknown as F;
			stepsMock.mockReturnValue({ ...server.steps, create: wrap(server.steps.create), patch: wrap(server.steps.patch), remove: wrap(server.steps.remove) } as WorkflowStepsRegistry);
			return () => {
				let release = () => {};
				gate = new Promise((r) => (release = r));
				return () => {
					gate = null;
					release();
				};
			};
		}

		it('undo while a save is running: the server ends as the undone flow', async () => {
			const server = setup();
			const hold = gated(server);
			render(Page);
			await toolbar();
			const release = hold();
			await retitle('Plan', 'Plan it');
			await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saving'));
			await fireEvent.click(button('Undo'));
			expect(screen.getByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
			release();
			await waitFor(() => expect(names(server)).toEqual(['Plan', 'Build']));
			await saved();
			expect(names(server)).toEqual(['Plan', 'Build']);
			expect(button('Redo').disabled).toBe(false);
		});

		it('undo after a failed save, then Retry: the server ends as the undone flow', async () => {
			const server = setup();
			render(Page);
			await toolbar();
			server.failNext(new ApiError(500, 'PATCH'), 'patch');
			await retitle('Plan', 'Plan it');
			await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
			server.failNext(new ApiError(500, 'PATCH'), 'patch');
			await retitle('Build', 'Make');
			await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
			expect(names(server)).toEqual(['Plan', 'Build']);

			// Undo takes back Make; its save, of Plan it, fails too.
			server.failNext(new ApiError(500, 'PATCH'), 'patch');
			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
			expect(names(server)).toEqual(['Plan', 'Build']);
			await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
			await saved();
			expect(names(server)).toEqual(['Plan it', 'Build']);
			expect(screen.getByRole('button', { name: 'Edit title: Plan it' })).toBeTruthy();
			expect(screen.getByRole('button', { name: 'Edit title: Build' })).toBeTruthy();
		});

		it('two deletes are undone in order, each with its place and links', async () => {
			const server = setup([step('a', 'Plan', 0), step('b', 'Build', 1), step('c', 'Ship', 2)], [link('l1', 'a', 'b'), link('l2', 'b', 'c')]);
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Delete Build' }));
			await waitFor(() => expect(names(server)).toEqual(['Plan', 'Ship']));
			await saved();
			await fireEvent.click(screen.getByRole('button', { name: 'Delete Ship' }));
			await waitFor(() => expect(names(server)).toEqual(['Plan']));
			await saved();

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(names(server)).toEqual(['Plan', 'Ship']));
			await saved();
			expect(links(server)).toEqual(['Plan > Ship']);
			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(names(server)).toEqual(['Plan', 'Build', 'Ship']));
			await saved();
			expect(links(server)).toEqual(['Build > Ship', 'Plan > Build']);
			expect(button('Undo').disabled).toBe(true);
		});

		it('deleting a Repeat’s last step and undoing it restores the step, its until and the loop', async () => {
			const server = setup(
				[step('a', 'Plan', 0), step('b', 'Review', 1, { answers: [{ id: A1, label: 'Done', condition: '' }, { id: A2, label: 'Try again', condition: '' }] } as Partial<WorkflowStep>), step('c', 'Ship', 2)],
				[link('l1', 'a', 'b'), link('l2', 'b', 'b'), { ...link('l3', 'b', 'c'), answer_id: A1 }]
			);
			render(Page);
			await toolbar();
			expect(await screen.findByRole('listitem', { name: 'Repeat of 1 step until Done, then back to Review' })).toBeTruthy();
			await fireEvent.click(screen.getByRole('button', { name: 'Delete Review' }));
			await waitFor(() => expect(names(server)).toEqual(['Plan', 'Ship']));
			await saved();
			expect(screen.queryByRole('listitem', { name: /^Repeat/ })).toBeNull();

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(names(server)).toEqual(['Plan', 'Review', 'Ship']));
			await saved();
			const box = screen.getByRole('listitem', { name: 'Repeat of 1 step until Done, then back to Review' });
			const review = server.state().steps[1];
			expect((within(box).getByRole('combobox', { name: 'Repeat until' }) as HTMLSelectElement).selectedOptions[0].textContent).toBe('Done');
			expect(review.answers!.map((a) => a.label)).toEqual(['Done', 'Try again']);
			expect(links(server)).toEqual(['Plan > Review', 'Review > Review', 'Review [Done] > Ship']);
		});

		it('deleting a for-each’s list source and undoing it leaves the for-each resolving its list', async () => {
			const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
			const server = setup(
				[
					step('a', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>),
					step('fe', 'For each Items', 1, { kind: 'for_each', prompt: '', list_path: 'steps.find.output.items', concurrency: 1, call_workflow_id: W, input_map: { item: '{{item}}' } } as Partial<WorkflowStep>),
					step('c', 'Ship', 2)
				],
				[link('l1', 'a', 'fe'), link('l2', 'fe', 'c')]
			);
			render(Page);
			await toolbar();
			expect(await screen.findByRole('listitem', { name: 'For each item of Items' })).toBeTruthy();
			await fireEvent.click(screen.getByRole('button', { name: 'Delete Find' }));
			// Its list gone, the for-each holds the save back: nothing is written.
			await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('“For each Items” has lost its list.'));
			expect(screen.getByRole('listitem', { name: 'For each item of a missing list' })).toBeTruthy();
			expect(server.calls).toEqual([]);

			// Undo brings the step back (re-created from its kept record, as any undone delete is) and the list with it.
			await fireEvent.click(button('Undo'));
			await saved();
			expect(screen.getByRole('listitem', { name: 'For each item of Items' })).toBeTruthy();
			const find = server.state().steps.find((s) => s.name === 'Find')!;
			expect(find.output_fields!.map((f) => f.name)).toEqual(['items']);
			expect(server.state().steps.find((s) => s.kind === 'for_each')).toMatchObject({ list_path: 'steps.find.output.items', call_workflow_id: W });
			expect(links(server)).toEqual(['Find > For each Items', 'For each Items > Ship']);
		});
	});

	describe('for-each bodies (IMM-3224)', () => {
		const W = '33333333-3333-4333-8333-333333333333';
		const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
		const forEach = (call: string | null) =>
			step('fe', 'For each Items', 1, { kind: 'for_each', prompt: '', list_path: 'steps.find.output.items', concurrency: 1, call_workflow_id: call, input_map: call ? { item: '{{item}}' } : {} } as Partial<WorkflowStep>);
		/** IMM-3226: every link on the server as [from, to]. */
		const linkPairs = (server: ReturnType<typeof setup>) => server.state().links.map((l) => [l.from_step_id, l.to_step_id]);
		const titles = () => [...document.querySelectorAll('[data-step-id]')].map((c) => c.querySelector('[aria-label^="Edit title: "]')?.getAttribute('aria-label')?.slice('Edit title: '.length));

		it('undo of a deleted body step that was saved at the top level re-creates it with its hidden settings', async () => {
			const server = setup(
				[
					step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>),
					forEach(null),
					step('s', 'Plan', 2, { prompt: 'Think', skill: 'review', profile: 'big', memory_limit: '2Gi', cpu_limit: '1', answers: [{ id: A1, label: 'Approved', condition: 'When the plan holds' }] } as Partial<WorkflowStep>)
				],
				[link('l1', 'find', 'fe'), link('l2', 'fe', 's')]
			);
			// jsdom lays nothing out: Find, then the for-each with its empty body, then Plan.
			const boxes: Record<string, [number, number, number, number]> = { graph: [0, 0, 600, 1200], 'step:find': [200, 0, 400, 100], 'row:row-2': [100, 140, 500, 700], 'body:row-2': [150, 200, 450, 680], 'step:s': [200, 740, 400, 840] };
			const rect = vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
				const el = this as HTMLElement;
				const key = el.getAttribute('aria-label') === 'Workflow steps' ? 'graph' : el.dataset.body !== undefined ? `body:${el.dataset.body}` : el.dataset.stepId !== undefined ? `step:${el.dataset.stepId}` : el.dataset.rowId !== undefined ? `row:${el.dataset.rowId}` : '';
				const [left, top, right, bottom] = boxes[key] ?? [0, 0, 0, 0];
				return { left, top, right, bottom, width: right - left, height: bottom - top, x: left, y: top, toJSON: () => ({}) } as DOMRect;
			});
			try {
				render(Page);
				await toolbar();
				// 1. Plan dragged into the empty body: IMM-3226 saves the move as a parent_step_id PATCH.
				await fireEvent.pointerDown(await screen.findByRole('button', { name: 'Drag Plan to group or move it' }), { clientX: 300, clientY: 790, pointerType: 'mouse', button: 0 });
				await fireEvent.pointerMove(window, { clientX: 300, clientY: 600, buttons: 1, pointerType: 'mouse' });
				await fireEvent.pointerUp(window, { clientX: 300, clientY: 600, buttons: 1, pointerType: 'mouse' });
				// The click that ends the drag, which the graph swallows.
				await fireEvent.click(document.body);
				expect(within(screen.getByTestId('foreach-body-flow')).getByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
				await waitFor(() => expect(server.state().steps.find((s) => s.id === 's')).toMatchObject({ parent_step_id: 'fe' }));
				await saved();
				// The for-each's link to Plan is cut first: a link never crosses scopes.
				expect(linkPairs(server)).toEqual([['find', 'fe']]);
				// 2. Deleted from the body: the save deletes Plan.
				await fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
				await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Find', 'For each Items']));
				await saved();
				// 3. Undo: Plan is back in the body, re-created there with the settings the editor does not show.
				await fireEvent.click(button('Undo'));
				await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Find', 'For each Items', 'Plan']));
				await saved();
				const create = server.calls.filter((c) => c[0] === 'create').at(-1)!;
				expect(create[1]).toMatchObject({ name: 'Plan', prompt: 'Think', skill: 'review', profile: 'big', memory_limit: '2Gi', cpu_limit: '1', parent_step_id: 'fe' });
				const plan = () => server.state().steps.find((s) => s.name === 'Plan')!;
				expect(plan()).toMatchObject({ parent_step_id: 'fe', skill: 'review', profile: 'big', memory_limit: '2Gi', cpu_limit: '1' });
				expect(plan().answers!.map((a) => [a.label, a.condition])).toEqual([['Approved', 'When the plan holds']]);
				// 4. Undo again: Plan moves back out to the top level, after the for-each, its id kept.
				const id = plan().id;
				await fireEvent.click(button('Undo'));
				await waitFor(() => expect(plan()).toMatchObject({ id, parent_step_id: null }));
				await saved();
				expect(linkPairs(server)).toEqual([['find', 'fe'], ['fe', id]]);
				// 5. Redo: in the body again.
				await fireEvent.click(button('Redo'));
				await waitFor(() => expect(plan()).toMatchObject({ id, parent_step_id: 'fe' }));
				await saved();
				expect(linkPairs(server)).toEqual([['find', 'fe']]);
			} finally {
				rect.mockRestore();
			}
		});

		it('converting the call form saves the body (ADR 0006 3.6), and undoing saves the call form again (IMM-3226)', async () => {
			const server = setup([step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>), forEach(W)], [link('l1', 'find', 'fe')]);
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add a step to For each Items' }));
			// The call became the body's Workflow step, beside the new step: the call step is made at the top level, the
			// for-each's call cleared, the new step made in its body, then the call step moved in.
			expect(within(screen.getByTestId('foreach-body-flow')).getByRole('button', { name: 'Delete Workflow step' })).toBeTruthy();
			await waitFor(() => expect(server.state().steps).toHaveLength(4));
			await saved();
			expect(server.calls.map((c) => c[0])).toEqual(['create', 'patch', 'create', 'patch', 'link']);
			expect(server.calls[1]).toEqual(['patch', 'fe', { call_workflow_id: null, input_map: {} }]);
			const call = server.state().steps.find((s) => s.kind === 'sub_workflow')!;
			expect(call).toMatchObject({ name: 'Workflow step', parent_step_id: 'fe', call_workflow_id: W, input_map: { item: '{{item}}' } });
			expect(server.state().steps.find((s) => s.name === 'New step')).toMatchObject({ parent_step_id: 'fe' });
			expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: null, input_map: {} });
			// Undo: IMM-3239: one write gives the for-each its call back and deletes the body steps with it.
			server.calls.length = 0;
			// It expects the body it loaded: the call step and the new step.
			const body = server.state().steps.filter((s) => s.parent_step_id === 'fe').map((s) => s.id);
			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W, input_map: { item: '{{item}}' } }));
			await saved();
			expect(body).toHaveLength(2);
			expect(server.calls).toEqual([['patch', 'fe', { call_workflow_id: W, input_map: { item: '{{item}}' }, replace_body: true, expect_body: body }]]);
			expect(server.state().steps.map((s) => s.id)).toEqual(['find', 'fe']);
			// IMM-3225: the loaded call form is the body's one Workflow step again, drawn as the call card.
			expect(within(screen.getByTestId('foreach-body-flow')).getByTestId('call-card')).toBeTruthy();
			expect(within(screen.getByTestId('foreach-body-flow')).queryAllByTestId('workflow-step-card')).toHaveLength(0);
		});

		it('a loaded call form keeps Change: another workflow saves as the for-each’s call_workflow_id, and undo brings the first back (IMM-3225)', async () => {
			const W2 = '44444444-4444-4444-8444-444444444444';
			const server = setup([step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>), forEach(W)], [link('l1', 'find', 'fe')]);
			const named = (id: string, name: string) => ({ id, organization_id: acme.id, name, inputs: [{ name: 'item', label: 'Item', required: true, description: '' }] }) as unknown as Workflow;
			registryMock.mockReturnValue({ ...server.workflow, list: vi.fn(async () => [named(W, 'Fix one'), named(W2, 'Fix two')]) } as unknown as WorkflowsRegistry);
			render(Page);
			await toolbar();
			const body = () => within(screen.getByTestId('foreach-body-flow'));
			// Drawn as the call card, as before: what it runs, its preview, and Change.
			await waitFor(() => expect(body().getByTestId('call-card').textContent).toContain('Fix one'));
			expect(body().getByRole('list', { name: 'Steps of Fix one' })).toBeTruthy();
			await fireEvent.click(body().getByRole('button', { name: 'Change' }));
			await fireEvent.click(await body().findByRole('button', { name: 'Fix two' }));
			await waitFor(() => expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W2, input_map: { item: '{{item}}' } }));
			await saved();
			expect(server.calls.filter((c) => c[0] === 'patch').every((c) => c[1] === 'fe')).toBe(true);
			expect(server.calls.filter((c) => c[0] === 'create' || c[0] === 'remove')).toEqual([]);
			await waitFor(() => expect(body().getByTestId('call-card').textContent).toContain('Fix two'));
			// Undo the pick, then Change: Fix one again, on the server too.
			await fireEvent.click(button('Undo'));
			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W, input_map: { item: '{{item}}' } }));
			await saved();
			expect(body().getByTestId('call-card').textContent).toContain('Fix one');
			expect(button('Undo').disabled).toBe(true);
		});

		it('opens a saved body editable, and a rename there saves (IMM-3226)', async () => {
			const server = setup([step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>), forEach(null), step('b', 'Read it', 2, { parent_step_id: 'fe' } as Partial<WorkflowStep>)], [link('l1', 'find', 'fe')]);
			render(Page);
			await toolbar();
			expect(screen.queryByRole('note')).toBeNull();
			expect(within(screen.getByTestId('foreach-body-flow')).getByRole('button', { name: 'Edit title: Read it' })).toBeTruthy();
			await retitle('Read it', 'Read them');
			await waitFor(() => expect(server.state().steps.find((s) => s.id === 'b')).toMatchObject({ name: 'Read them', parent_step_id: 'fe' }));
			await saved();
			expect(server.calls).toEqual([['patch', 'b', { name: 'Read them' }]]);
		});

		it('each edit inside a body is its own undo entry', async () => {
			setup([step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>), forEach(null)], [link('l1', 'find', 'fe')]);
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add a step to For each Items' }));
			await retitle('New step', 'Read it');
			await fireEvent.click(screen.getByRole('button', { name: 'Add a step to For each Items' }));
			expect(titles()).toEqual(['Find', 'Read it', 'New step']);
			await fireEvent.click(button('Undo'));
			expect(titles()).toEqual(['Find', 'Read it']);
			await fireEvent.click(button('Undo'));
			expect(titles()).toEqual(['Find', 'New step']);
			await fireEvent.click(button('Undo'));
			expect(titles()).toEqual(['Find']);
			expect(button('Undo').disabled).toBe(true);
		});
	});

	describe('an item added and then named is one undo entry (IMM-3201 review)', () => {
		const summary = { name: 'summary', label: 'Summary', type: 'text', description: '' } as const;
		const withOutputs = () => setup([step('a', 'Plan', 0, { prompt: 'Fix {{issue}}', output_fields: [summary] } as Partial<WorkflowStep>), step('b', 'Build', 1)]);
		const answers = (server: ReturnType<typeof setup>) => (server.state().steps[0].answers ?? []).map((a) => a.label);
		const fieldLabels = (server: ReturnType<typeof setup>) => (server.state().steps[0].output_fields ?? []).map((f) => f.label);
		const inputNames = (server: ReturnType<typeof setup>) => (server.state().workflow?.inputs ?? []).map((i) => i.name);

		it('an outcome: one undo takes the add and its name away whole; cancelled, it leaves no entry', async () => {
			const server = withOutputs();
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add an output to Plan' }));
			await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Output name' }), { key: 'Escape' });
			await saved();
			expect(button('Undo').disabled).toBe(true);
			expect(screen.queryByRole('button', { name: /^Edit outcome/ })).toBeNull();

			await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Plan' }));
			const name = await screen.findByRole('textbox', { name: 'Output name' });
			await fireEvent.input(name, { target: { value: 'Approved' } });
			await fireEvent.keyDown(name, { key: 'Enter' });
			await waitFor(() => expect(answers(server)).toContain('Approved'));
			await saved();

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(answers(server)).toEqual([]));
			await saved();
			expect(screen.queryByRole('button', { name: /^Edit outcome/ })).toBeNull();
			expect(screen.getByRole('button', { name: 'Edit field: Summary, Text' })).toBeTruthy();
			expect(button('Undo').disabled).toBe(true);
		});

		it('a field: one undo takes the add and its name away whole; cancelled, it leaves no entry', async () => {
			const server = withOutputs();
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add a field to Plan' }));
			await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Field name' }), { key: 'Escape' });
			expect(button('Undo').disabled).toBe(true);
			expect(server.calls).toEqual([]);

			await fireEvent.click(screen.getByRole('button', { name: 'Add a field to Plan' }));
			const name = await screen.findByRole('textbox', { name: 'Field name' });
			await fireEvent.input(name, { target: { value: 'Risk' } });
			await fireEvent.keyDown(name, { key: 'Enter' });
			await waitFor(() => expect(fieldLabels(server)).toEqual(['Summary', 'Risk']));
			await saved();

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(fieldLabels(server)).toEqual(['Summary']));
			await saved();
			expect(screen.queryByRole('button', { name: /^Edit field: (Unnamed field|Risk)/ })).toBeNull();
			expect(button('Undo').disabled).toBe(true);
		});

		it('an input: one undo takes the add and its name away whole; cancelled, it leaves no entry', async () => {
			const server = setup();
			render(Page);
			await toolbar();
			const side = screen.getByRole('complementary', { name: 'Inputs' });
			await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
			await fireEvent.keyDown(within(side).getByRole('textbox', { name: 'Input name' }), { key: 'Escape' });
			expect(button('Undo').disabled).toBe(true);

			await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
			const name = within(side).getByRole('textbox', { name: 'Input name' });
			await fireEvent.input(name, { target: { value: 'customer' } });
			await fireEvent.keyDown(name, { key: 'Enter' });
			await waitFor(() => expect(inputNames(server)).toEqual(['issue', 'customer']));
			await saved();

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(inputNames(server)).toEqual(['issue']));
			await saved();
			expect(within(side).getAllByTestId('input-row')).toHaveLength(1);
			expect(button('Undo').disabled).toBe(true);
		});

		it('Undo pressed while a new outcome is named takes the add back and nothing else, leaving no blank', async () => {
			const server = withOutputs();
			render(Page);
			await toolbar();
			await retitle('Plan', 'Plan it');
			await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));
			await saved();

			await fireEvent.click(screen.getByRole('button', { name: 'Add an output to Plan it' }));
			const name = await screen.findByRole('textbox', { name: 'Output name' });
			await fireEvent.input(name, { target: { value: 'Appr' } });
			expect(button('Redo').disabled).toBe(true);
			// The press keeps focus in the name, so it is neither committed nor cancelled before the undo.
			expect(await fireEvent.pointerDown(button('Undo'))).toBe(false);
			await fireEvent.click(button('Undo'));
			await saved();
			expect(screen.queryByRole('textbox', { name: 'Output name' })).toBeNull();
			expect(screen.queryByRole('button', { name: /^Edit outcome/ })).toBeNull();
			expect(answers(server)).toEqual([]);
			// The retitle is still there, and still the one change to undo.
			expect(server.state().steps[0].name).toBe('Plan it');
			expect(button('Undo').disabled).toBe(false);
			expect(button('Redo').disabled).toBe(true);
			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(server.state().steps[0].name).toBe('Plan'));
			expect(button('Undo').disabled).toBe(true);
			// Outside naming, a press on Undo moves focus as any button does.
			expect(await fireEvent.pointerDown(button('Redo'))).toBe(true);
		});
	});

	describe('an edit while a new item is named finishes the name first (IMM-3201 review)', () => {
		const summary = { name: 'summary', label: 'Summary', type: 'text', description: '' } as const;
		const withOutputs = () => setup([step('a', 'Plan', 0, { prompt: 'Fix {{issue}}', output_fields: [summary] } as Partial<WorkflowStep>), step('b', 'Build', 1)]);
		const answers = (server: ReturnType<typeof setup>) => (server.state().steps.find((s) => s.name === 'Plan')!.answers ?? []).map((a) => a.label);
		const fieldLabels = (server: ReturnType<typeof setup>) => (server.state().steps.find((s) => s.name === 'Plan')!.output_fields ?? []).map((f) => f.label);
		const inputNames = (server: ReturnType<typeof setup>) => (server.state().workflow?.inputs ?? []).map((i) => i.name);
		const status = () => screen.getByTestId('save-status').textContent ?? '';
		/** The steps in a server step group (a group record is kept when emptied, so its members say whether there is one). */
		const grouped = (server: ReturnType<typeof setup>) => server.state().steps.filter((s) => s.group_id).map((s) => s.name);
		/** Nothing blank is left: no name being edited, no unnamed outcome, field or input, and saving is not paused. */
		async function noBlank() {
			await saved();
			expect(screen.queryByRole('textbox', { name: /^(Output|Field|Input) name$/ })).toBeNull();
			expect(screen.queryByRole('button', { name: /Unnamed (outcome|field|input)/ })).toBeNull();
			expect(status()).not.toContain('Name every');
		}

		/** jsdom lays nothing out: each step's card is a 200 by 100 box, a row apart, in a 400 wide graph. */
		function layout(top: Record<string, number>) {
			return vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
				const el = this as HTMLElement;
				const id = el.dataset.stepId ?? el.querySelector<HTMLElement>('[data-step-id]')?.dataset.stepId;
				const y = id !== undefined && !el.matches('ol') ? (top[id] ?? 0) : 0;
				const [w, h] = el.matches('ol') ? [400, 600] : [200, 100];
				return { left: 0, top: y, right: w, bottom: y + h, width: w, height: h, x: 0, y, toJSON: () => ({}) } as DOMRect;
			});
		}

		/** Drags Build beside Plan, on its right: the two become a parallel group. The grip keeps focus where it is. */
		async function dragBuildBesidePlan() {
			const grip = screen.getByRole('button', { name: 'Drag Build to group or move it' });
			expect(await fireEvent.pointerDown(grip, { clientX: 100, clientY: 250, pointerType: 'mouse', button: 0 })).toBe(false);
			await fireEvent.pointerMove(window, { clientX: 230, clientY: 50, buttons: 1, pointerType: 'mouse' });
			await fireEvent.pointerUp(window, { clientX: 230, clientY: 50, buttons: 1, pointerType: 'mouse' });
			// The graph swallows the click that ends a drag until the next task: let it pass, as a person's next press would.
			await new Promise((r) => setTimeout(r, 0));
		}

		it('an outcome named after a drag began: the drag is one entry, the add and its name the one before it', async () => {
			const server = withOutputs();
			const rect = layout({ a: 0, b: 200 });
			try {
				render(Page);
				await toolbar();
				await fireEvent.click(await screen.findByRole('button', { name: 'Add an output to Plan' }));
				const name = await screen.findByRole('textbox', { name: 'Output name' });
				await fireEvent.input(name, { target: { value: 'Approved' } });
				await dragBuildBesidePlan();
				expect(await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' })).toBeTruthy();
				await waitFor(() => expect(grouped(server)).toEqual(['Plan', 'Build']));
				await noBlank();
				expect(answers(server)).toEqual(['Done', 'Approved']);

				// One Undo takes the drag back and nothing else.
				await fireEvent.click(button('Undo'));
				await waitFor(() => expect(grouped(server)).toEqual([]));
				await noBlank();
				expect(screen.queryByRole('listitem', { name: 'Parallel group of 2 steps' })).toBeNull();
				expect(answers(server)).toEqual(['Done', 'Approved']);
				expect(screen.getByRole('button', { name: 'Edit output: Approved' })).toBeTruthy();

				// The next takes the outcome away whole: no blank one comes back.
				await fireEvent.click(button('Undo'));
				await waitFor(() => expect(answers(server)).toEqual([]));
				await noBlank();
				expect(screen.queryByRole('button', { name: /^Edit outcome/ })).toBeNull();
				expect(fieldLabels(server)).toEqual(['Summary']);
				expect(button('Undo').disabled).toBe(true);

				// Redo puts them back in order.
				await fireEvent.click(button('Redo'));
				await waitFor(() => expect(answers(server)).toEqual(['Done', 'Approved']));
				await fireEvent.click(button('Redo'));
				await waitFor(() => expect(grouped(server)).toEqual(['Plan', 'Build']));
				await noBlank();
			} finally {
				rect.mockRestore();
			}
		});

		it('an outcome left unnamed when a drag began: the add is dropped, the drag is the one entry', async () => {
			const server = withOutputs();
			const rect = layout({ a: 0, b: 200 });
			try {
				render(Page);
				await toolbar();
				await fireEvent.click(await screen.findByRole('button', { name: 'Add an output to Plan' }));
				await screen.findByRole('textbox', { name: 'Output name' });
				await dragBuildBesidePlan();
				expect(await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' })).toBeTruthy();
				await waitFor(() => expect(grouped(server)).toEqual(['Plan', 'Build']));
				await noBlank();
				expect(answers(server)).toEqual([]);
				expect(screen.queryByRole('button', { name: /^Edit outcome/ })).toBeNull();

				await fireEvent.click(button('Undo'));
				await waitFor(() => expect(grouped(server)).toEqual([]));
				await noBlank();
				expect(screen.queryByRole('button', { name: /^Edit outcome/ })).toBeNull();
				expect(answers(server)).toEqual([]);
				expect(button('Undo').disabled).toBe(true);
			} finally {
				rect.mockRestore();
			}
		});

		it('a field named after another step was deleted: the delete is one entry, the add and its name the one before it', async () => {
			const server = withOutputs();
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add a field to Plan' }));
			const name = await screen.findByRole('textbox', { name: 'Field name' });
			await fireEvent.input(name, { target: { value: 'Risk' } });
			// Delete keeps focus in the name, so it does not blur it.
			const del = screen.getByRole('button', { name: 'Delete Build' });
			expect(await fireEvent.pointerDown(del)).toBe(false);
			await fireEvent.click(del);
			await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
			await noBlank();
			expect(fieldLabels(server)).toEqual(['Summary', 'Risk']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan', 'Build']));
			await noBlank();
			expect(fieldLabels(server)).toEqual(['Summary', 'Risk']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(fieldLabels(server)).toEqual(['Summary']));
			await noBlank();
			expect(server.state().steps.map((s) => s.name)).toEqual(['Plan', 'Build']);
			expect(button('Undo').disabled).toBe(true);
		});

		it('an input named after a group’s mode changed: the mode is one entry, the add and its name the one before it', async () => {
			const G = 'bbbbbbbb-0000-4000-8000-000000000001';
			const inG = { group_id: G };
			const server = workflowStepsServer(
				[step('a', 'Plan', 0), step('b', 'Build', 1, inG), step('c', 'Docs', 2, inG), step('j', 'Join: Group 1', 3, { kind: 'join', prompt: '' })],
				[link('l1', 'a', 'b'), link('l2', 'a', 'c'), link('l3', 'b', 'j'), link('l4', 'c', 'j')],
				[{ id: G, label: 'Group 1', color: 'gray' } as never],
				{ workflow: declared }
			);
			stepsMock.mockReturnValue(server.steps);
			linksMock.mockReturnValue(server.links);
			groupsMock.mockReturnValue(server.groups);
			registryMock.mockReturnValue(server.workflow);
			render(Page);
			await toolbar();
			const group = await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' });
			const side = screen.getByRole('complementary', { name: 'Inputs' });
			await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
			await fireEvent.input(within(side).getByRole('textbox', { name: 'Input name' }), { target: { value: 'customer' } });
			await fireEvent.click(within(group).getByRole('button', { name: 'Sequential' }));
			expect(await screen.findByRole('listitem', { name: 'Sequential group of 2 steps' })).toBeTruthy();
			await waitFor(() => expect(inputNames(server)).toEqual(['issue', 'customer']));
			await noBlank();

			await fireEvent.click(button('Undo'));
			expect(await screen.findByRole('listitem', { name: 'Parallel group of 2 steps' })).toBeTruthy();
			await noBlank();
			expect(inputNames(server)).toEqual(['issue', 'customer']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(inputNames(server)).toEqual(['issue']));
			await noBlank();
			expect(within(side).getAllByTestId('input-row')).toHaveLength(1);
			expect(screen.getByRole('listitem', { name: 'Parallel group of 2 steps' })).toBeTruthy();
			expect(button('Undo').disabled).toBe(true);
		});

		it('an input left unnamed when another step was deleted: the add is dropped, the delete is the one entry', async () => {
			const server = setup();
			render(Page);
			await toolbar();
			const side = screen.getByRole('complementary', { name: 'Inputs' });
			await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
			await fireEvent.click(screen.getByRole('button', { name: 'Delete Build' }));
			await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan']));
			await noBlank();
			expect(inputNames(server)).toEqual(['issue']);
			expect(within(side).getAllByTestId('input-row')).toHaveLength(1);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(server.state().steps.map((s) => s.name)).toEqual(['Plan', 'Build']));
			await noBlank();
			expect(within(side).getAllByTestId('input-row')).toHaveLength(1);
			expect(button('Undo').disabled).toBe(true);
		});

		it('removing another field of the step while an outcome is named: two entries, each undone whole', async () => {
			const server = withOutputs();
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add an output to Plan' }));
			await fireEvent.input(await screen.findByRole('textbox', { name: 'Output name' }), { target: { value: 'Approved' } });
			const remove = screen.getByRole('button', { name: 'Remove field Summary' });
			expect(await fireEvent.pointerDown(remove)).toBe(false);
			await fireEvent.click(remove);
			await waitFor(() => expect(fieldLabels(server)).toEqual([]));
			await noBlank();
			expect(answers(server)).toEqual(['Done', 'Approved']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(fieldLabels(server)).toEqual(['Summary']));
			await noBlank();
			expect(answers(server)).toEqual(['Done', 'Approved']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(answers(server)).toEqual([]));
			await noBlank();
			expect(screen.getByRole('button', { name: 'Edit field: Summary, Text' })).toBeTruthy();
			expect(button('Undo').disabled).toBe(true);
		});

		it('retyping the field being named is part of its add: still one entry with its name', async () => {
			const server = withOutputs();
			render(Page);
			await toolbar();
			await fireEvent.click(await screen.findByRole('button', { name: 'Add a field to Plan' }));
			const name = await screen.findByRole('textbox', { name: 'Field name' });
			const list = within(screen.getByRole('toolbar', { name: 'Field Unnamed field' })).getByRole('button', { name: 'Make Unnamed field a list' });
			await fireEvent.pointerDown(list);
			await fireEvent.click(list);
			// Still being named: the retype did not finish (and so drop) the empty name.
			expect(screen.getByRole('textbox', { name: 'Field name' })).toBe(name);
			await fireEvent.input(name, { target: { value: 'Risks' } });
			await fireEvent.keyDown(name, { key: 'Enter' });
			await waitFor(() => expect(fieldLabels(server)).toEqual(['Summary', 'Risks']));
			await noBlank();
			expect(server.state().steps[0].output_fields!.find((f) => f.label === 'Risks')).toMatchObject({ type: 'text', list: true });

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(fieldLabels(server)).toEqual(['Summary']));
			await noBlank();
			expect(button('Undo').disabled).toBe(true);
		});

		it('Required on another input while one is named: two entries, each undone whole', async () => {
			const server = setup();
			render(Page);
			await toolbar();
			const side = screen.getByRole('complementary', { name: 'Inputs' });
			await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
			await fireEvent.input(within(side).getByRole('textbox', { name: 'Input name' }), { target: { value: 'customer' } });
			const required = within(side).getByRole('checkbox', { name: 'Required: issue' });
			expect(await fireEvent.pointerDown(required)).toBe(false);
			await fireEvent.click(required);
			await waitFor(() => expect(server.state().workflow?.inputs?.find((i) => i.name === 'issue')?.required).toBe(false));
			await noBlank();
			expect(inputNames(server)).toEqual(['issue', 'customer']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(server.state().workflow?.inputs?.find((i) => i.name === 'issue')?.required).toBe(true));
			await noBlank();
			expect(inputNames(server)).toEqual(['issue', 'customer']);

			await fireEvent.click(button('Undo'));
			await waitFor(() => expect(inputNames(server)).toEqual(['issue']));
			await noBlank();
			expect(button('Undo').disabled).toBe(true);
		});
	});
});

describe('workflow editor page: Run and Stop (IMM-3212)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const ops: Project = { ...research, id: '55555555-5555-4555-8555-555555555555', name: 'Ops', slug: 'ops' };
	const elsewhere: Project = { ...research, id: '66666666-6666-4666-8666-666666666666', name: 'Elsewhere', slug: 'elsewhere', organization_id: other.id, organization_slug: 'other' };
	/** A Contributor in Research and in another organization's project; nothing in Ops. */
	const me = { roles: [{ role: 'Contributor', domain: research.id }, { role: 'Contributor', domain: elsewhere.id }] } as unknown as Me;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(me);
		vi.mocked(listProjects).mockResolvedValue([research, ops, elsewhere]);
	});

	/** Plan on the fake server (or the steps given), with the workflow's one required input; its runs are Research's. */
	function setup(steps: WorkflowStep[] = [step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' })], links: WorkflowStepLink[] = [], canCreatePermissionRules = true) {
		const server = workflowStepsServer(steps, links, [], { workflow: declared, canCreatePermissionRules });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		vi.mocked(workflowRunsRegistry).mockReturnValue(server.runs);
		return server;
	}

	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const runButton = async () => (await screen.findByRole('button', { name: 'Run workflow' })) as HTMLButtonElement;

	async function startRun() {
		await fireEvent.click(await runButton());
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
	}

	it('runs in the only project of this organization where the person may run and read runs, then shows Stop and the run', async () => {
		const server = setup();
		render(Page);
		const run = await runButton();
		expect(run.title).toBe('Run workflow');
		await fireEvent.click(run);
		// Research only: Ops has no role and Elsewhere is another organization's, so there is no project step.
		expect(screen.queryByLabelText('Project to run it in')).toBeNull();
		const start = screen.getByRole('button', { name: 'Start run' }) as HTMLButtonElement;
		expect(start.disabled).toBe(true);
		await fireEvent.input(within(screen.getByRole('alertdialog')).getByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(start);
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		expect(vi.mocked(workflowRunsRegistry)).toHaveBeenCalledWith(research.id);
		expect(server.calls.filter((c) => c[0] === 'run-start')).toEqual([['run-start', flow.id, { issue: 'IMM-1' }]]);
		expect(screen.queryByRole('alertdialog')).toBeNull();
		// IMM-3213: the run bar replaced IMM-3212's run line.
		const line = screen.getByTestId('editor-run-bar');
		expect(line.textContent).toContain('Run pending');
		expect(line.textContent).toContain('in Research');
		expect(within(line).getByRole('link', { name: 'Open run' }).getAttribute('href')).toMatch(/^\/projects\/research\?tab=workflows&run=[0-9a-f-]+&org=acme$/);
	});

	it('holds Run, saying why, when no project qualifies', async () => {
		setup();
		vi.mocked(listProjects).mockResolvedValue([ops, elsewhere]);
		render(Page);
		const run = await runButton();
		// Held, not disabled: it takes focus and its reason is its description; a click opens nothing.
		expect(run.disabled).toBe(false);
		expect(run.getAttribute('aria-disabled')).toBe('true');
		expect(run.title).toContain('None of your projects in this organization');
		expect(document.getElementById(run.getAttribute('aria-describedby') ?? '')?.textContent).toContain('None of your projects in this organization');
		run.focus();
		expect(document.activeElement).toBe(run);
		await fireEvent.click(run);
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});

	it('gives focus back to the one Run and Stop button after starting and after stopping', async () => {
		setup();
		render(Page);
		const button = await runButton();
		button.focus();
		await startRun();
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBe(button));
		await waitFor(() => expect(document.activeElement).toBe(button));
		expect(button.dataset.testid).toBe('editor-stop');
		await fireEvent.click(button);
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Stop run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Run workflow' })).toBe(button));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(document.activeElement).toBe(button);
		expect(button.dataset.testid).toBe('editor-run');
	});

	it('a double click on Start starts one run', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await runButton());
		await fireEvent.input(within(await screen.findByRole('alertdialog')).getByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		const start = screen.getByRole('button', { name: 'Start run' });
		void fireEvent.click(start);
		void fireEvent.click(start);
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		expect(server.calls.filter((c) => c[0] === 'run-start')).toHaveLength(1);
	});

	it('reads nothing once the page is gone, even for a start that answers after', async () => {
		const server = setup();
		let answer: (d: WorkflowRunDetail) => void = () => {};
		const start = vi.fn(() => new Promise<WorkflowRunDetail>((r) => (answer = r)));
		const get = vi.fn(server.runs.get);
		vi.mocked(workflowRunsRegistry).mockReturnValue({ ...server.runs, start, get });
		const { unmount } = render(Page);
		await startRun();
		await waitFor(() => expect(start).toHaveBeenCalled());
		unmount();
		vi.useFakeTimers();
		try {
			answer({ id: 'r-late', workflow_id: flow.id, status: 'pending', steps: [] } as unknown as WorkflowRunDetail);
			await vi.advanceTimersByTimeAsync(10000);
			expect(get).not.toHaveBeenCalled();
		} finally {
			vi.useRealTimers();
		}
	});

	it('keyboard undo and redo do nothing while the Run dialog or the Stop confirm is open', async () => {
		const server = setup();
		render(Page);
		await screen.findByRole('group', { name: 'Editor' });
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit title: Plan' }));
		const title = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(title, { target: { value: 'Plan it' } });
		await fireEvent.keyDown(title, { key: 'Enter' });
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));

		await fireEvent.click(await runButton());
		await screen.findByRole('alertdialog');
		expect(await fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })).toBe(true);
		await fireEvent.input(within(screen.getByRole('alertdialog')).getByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		expect(server.state().steps[0].name).toBe('Plan it');

		await fireEvent.click(tools().getByRole('button', { name: 'Stop run' }));
		await screen.findByRole('alertdialog', { name: 'Stop this run?' });
		expect(await fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true })).toBe(true);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.state().steps[0].name).toBe('Plan it');
	});

	it('keeps the run status live region mounted before any run', async () => {
		setup();
		render(Page);
		await runButton();
		const status = within(screen.getByTestId('editor-run-bar')).getByRole('status');
		expect(status.textContent).toBe('');
		await startRun();
		await waitFor(() => expect(status.textContent).toBe('Run pending'));
		expect(status.isConnected).toBe(true);
	});

	it('saves pending edits before starting: a failed save starts nothing and says why', async () => {
		const server = setup();
		render(Page);
		await screen.findByRole('group', { name: 'Editor' });
		server.failNext(new ApiError(500, 'PATCH'), 'patch');
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit title: Plan' }));
		const title = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(title, { target: { value: 'Plan it' } });
		await fireEvent.keyDown(title, { key: 'Enter' });
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		server.failNext(new ApiError(500, 'PATCH'), 'patch');
		await startRun();
		const dialog = screen.getByRole('alertdialog');
		await waitFor(() => expect(within(dialog).getByRole('alert').textContent).toContain('The run was not started'));
		expect(server.calls.some((c) => c[0] === 'run-start')).toBe(false);
		expect(tools().queryByRole('button', { name: 'Stop run' })).toBeNull();

		// The next try saves, then starts.
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		const kinds = server.calls.map((c) => c[0]);
		expect(kinds.lastIndexOf('patch')).toBeLessThan(kinds.indexOf('run-start'));
		expect(server.state().steps[0].name).toBe('Plan it');
	});

	it('shows a 422 from the server in the dialog', async () => {
		const server = setup();
		vi.mocked(workflowRunsRegistry).mockReturnValue({
			...server.runs,
			start: vi.fn().mockRejectedValue(new ApiError(422, 'POST', { detail: 'the workflow cannot run: unreachable', errors: [{ location: 'unreachable:a', message: 'no link reaches Plan' }] } as ConstructorParameters<typeof ApiError>[2]))
		});
		render(Page);
		await startRun();
		const alert = await within(screen.getByRole('alertdialog')).findByRole('alert');
		expect(alert.textContent).toContain('unreachable:a: no link reaches Plan');
		expect(tools().queryByRole('button', { name: 'Stop run' })).toBeNull();
	});

	it('starts a workflow with a for-each body, its snapshot holding the body (IMM-3229; refused before IMM-3220)', async () => {
		const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
		const server = setup(
			[
				step('a', 'Plan', 0, { prompt: 'Fix {{issue}}', output_fields: [items] } as Partial<WorkflowStep>),
				step('fe', 'For each Items', 1, { kind: 'for_each', prompt: '', list_path: 'steps.plan.output.items', concurrency: 1, call_workflow_id: null, input_map: {} } as Partial<WorkflowStep>),
				step('b', 'Do', 2, { prompt: 'Do {{item}}', parent_step_id: 'fe' } as Partial<WorkflowStep>)
			],
			[link('l1', 'a', 'fe')]
		);
		render(Page);
		await startRun();
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		expect(server.calls.filter((c) => c[0] === 'run-start')).toHaveLength(1);
		const run = await server.runs.get(server.runIds()[0]);
		expect(run.snapshot?.steps?.map((s) => s.id)).toEqual(['a', 'fe']);
		expect(run.snapshot?.steps?.[1].body?.steps?.map((s) => s.id)).toEqual(['b']);
	});

	it('Stop asks first, cancels the run and turns back into Run', async () => {
		const server = setup();
		render(Page);
		await startRun();
		const stop = await waitFor(() => tools().getByRole('button', { name: 'Stop run' }));
		await fireEvent.click(stop);
		const confirm = screen.getByRole('alertdialog', { name: 'Stop this run?' });
		// Cancel keeps it running.
		await fireEvent.click(within(confirm).getByRole('button', { name: 'Cancel' }));
		expect(server.calls.some((c) => c[0] === 'run-cancel')).toBe(false);
		await fireEvent.click(tools().getByRole('button', { name: 'Stop run' }));
		await fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Stop run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Run workflow' })).toBeTruthy());
		expect(server.calls.filter((c) => c[0] === 'run-cancel')).toHaveLength(1);
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(screen.getByTestId('editor-run-bar').textContent).toContain('Run cancelled');
	});

	it('turns back into Run when a poll finds the run ended', async () => {
		const server = setup();
		render(Page);
		await startRun();
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		const href = within(screen.getByTestId('editor-run-bar')).getByRole('link', { name: 'Open run' }).getAttribute('href') ?? '';
		// The Stop confirm is open when the run ends: it closes.
		await fireEvent.click(tools().getByRole('button', { name: 'Stop run' }));
		await screen.findByRole('alertdialog', { name: 'Stop this run?' });
		server.setRunStatus(new URLSearchParams(href.split('?')[1]).get('run') ?? '', 'finished');
		// The next 3s poll reads it.
		await waitFor(() => expect(tools().getByRole('button', { name: 'Run workflow' })).toBeTruthy(), { timeout: 5000 });
		expect(screen.getByTestId('editor-run-bar').textContent).toContain('Run finished');
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(server.calls.some((c) => c[0] === 'run-cancel')).toBe(false);
	}, 10000);

	it('IMM-3236: starts the run in the permission mode picked, and the run bar names it', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await runButton());
		const dialog = within(await screen.findByRole('alertdialog'));
		await fireEvent.input(dialog.getByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		const mode = dialog.getByLabelText('Permission mode') as HTMLSelectElement;
		// A Contributor in Research may read the default and choose Auto.
		await waitFor(() => expect(mode.options[0].textContent).toBe('Project default (Ask)'));
		expect([...mode.options].filter((o) => o.disabled)).toEqual([]);
		await fireEvent.change(mode, { target: { value: 'auto' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		expect(server.calls.filter((c) => c[0] === 'run-start')).toEqual([['run-start', flow.id, { issue: 'IMM-1' }, 'auto']]);
		expect(within(screen.getByTestId('editor-run-bar')).getByTestId('run-mode-chip').textContent).toBe('Permission mode: Auto');
	});

	it('IMM-3242: a start in Auto the server refuses (403, no PermissionRules: Create) keeps the dialog open with its words, and no run', async () => {
		// The page thinks the Contributor may choose Auto; the server, which decides, says no (a right lost since the page loaded).
		const server = setup(undefined, undefined, false);
		render(Page);
		await fireEvent.click(await runButton());
		const dialog = within(await screen.findByRole('alertdialog'));
		await fireEvent.input(dialog.getByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.change(dialog.getByLabelText('Permission mode'), { target: { value: 'auto' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		const why = 'starting a workflow run in Auto or Auto-accept edits needs PermissionRules: Create in the project, as turning that mode on for a session does';
		expect((await dialog.findByRole('alert')).textContent).toBe(`That run was not started: ${why}`);
		expect(server.runIds()).toEqual([]);
		expect(screen.getByRole('alertdialog')).toBeTruthy();
		expect(tools().getByRole('button', { name: 'Run workflow' })).toBeTruthy();
	});

	it('IMM-3236: a run on the project default sends no mode and shows no chip', async () => {
		const server = setup();
		render(Page);
		await startRun();
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		expect(server.calls.filter((c) => c[0] === 'run-start')).toEqual([['run-start', flow.id, { issue: 'IMM-1' }]]);
		expect(screen.queryByTestId('run-mode-chip')).toBeNull();
	});
});

describe('workflow editor page: the run on the graph (IMM-3213)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const me = { roles: [{ role: 'Contributor', domain: research.id }] } as unknown as Me;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(me);
		vi.mocked(listProjects).mockResolvedValue([research]);
	});

	/** Plan then Review on the fake server; its runs are Research's. */
	function setup() {
		const server = workflowStepsServer([step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' }), step('b', 'Review', 1, { prompt: 'Check it' })], [link('l1', 'a', 'b')], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		const get = vi.fn(server.runs.get);
		vi.mocked(workflowRunsRegistry).mockReturnValue({ ...server.runs, get });
		return { server, get };
	}

	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const bar = () => screen.getByTestId('editor-run-bar');
	const cardOf = (title: string) => screen.getAllByTestId('step-card').find((c) => c.textContent?.includes(title))!;

	async function startRun() {
		await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
	}

	const exec = (id: string, stepID: string, seq: number, status: string, extra: object = {}) => ({ id, seq, step_id: stepID, step_name: stepID, step_kind: 'prompt', status, answer: '', error: '', branch: '', created_at: '', ...extra });

	it('locks editing while the run is shown: no edits, no adding, no input edits, no undo', async () => {
		const { server } = setup();
		render(Page);
		// An edit first, so there is something to undo.
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit title: Plan' }));
		const title = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(title, { target: { value: 'Plan it' } });
		await fireEvent.keyDown(title, { key: 'Enter' });
		await waitFor(() => expect(server.state().steps[0].name).toBe('Plan it'));
		expect((tools().getByRole('button', { name: 'Undo' }) as HTMLButtonElement).disabled).toBe(false);

		await startRun();
		expect(screen.queryByRole('button', { name: 'Edit title: Plan it' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Add a step' })).toBeNull();
		expect(screen.queryByTestId('step-actions')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Add an input' })).toBeNull();
		expect((tools().getByRole('button', { name: 'Undo' }) as HTMLButtonElement).disabled).toBe(true);
		await fireEvent.keyDown(document.body, { key: 'z', ctrlKey: true });
		await new Promise((r) => setTimeout(r, 50));
		expect(server.state().steps[0].name).toBe('Plan it');
		// Each card is in the run: pending until the engine starts it.
		expect(cardOf('Plan it').dataset.runState).toBe('pending');
		expect(bar().textContent).toContain('Run pending');
	});

	it('Back to editing leaves run mode and keeps reading a live run, so Stop stays right', async () => {
		const { server, get } = setup();
		render(Page);
		await startRun();
		await fireEvent.click(within(bar()).getByRole('button', { name: 'Back to editing' }));
		expect(within(bar()).queryByRole('button', { name: 'Back to editing' })).toBeNull();
		expect(screen.getByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
		expect(cardOf('Plan').dataset.runState).toBeUndefined();
		expect((tools().getByRole('button', { name: 'Stop run' }) as HTMLButtonElement).dataset.testid).toBe('editor-stop');
		// The run ends in the background: the next poll turns Stop back into Run.
		const reads = get.mock.calls.length;
		server.setRunStatus(server.runIds()[0], 'finished');
		await waitFor(() => expect(tools().getByRole('button', { name: 'Run workflow' })).toBeTruthy(), { timeout: 5000 });
		expect(get.mock.calls.length).toBeGreaterThan(reads);
		expect(screen.getByRole('button', { name: 'Edit title: Plan' })).toBeTruthy();
	}, 10000);

	it('after Back to editing keeps a status line under the toolbar: status, Open run, a read error, and Show run back', async () => {
		const { server, get } = setup();
		render(Page);
		await startRun();
		expect(screen.queryByTestId('editor-run-line')).toBeNull();
		await fireEvent.click(within(bar()).getByRole('button', { name: 'Back to editing' }));
		const line = () => screen.getByTestId('editor-run-line');
		const id = server.runIds()[0];
		expect(within(line()).getByRole('status').textContent).toMatch(/^Run (pending|running)$/);
		expect(within(line()).getByRole('link', { name: 'Open run' }).getAttribute('href')).toContain(`run=${id}`);
		expect(within(line()).queryByRole('alert')).toBeNull();

		// A read that fails says so on the line.
		get.mockRejectedValueOnce(new ApiError(500, 'GET'));
		await waitFor(() => expect(within(line()).getByRole('alert').textContent).not.toBe(''), { timeout: 5000 });

		// Show run goes back to run mode: the bar again, the cards in the run, no line.
		await fireEvent.click(within(line()).getByRole('button', { name: 'Show run' }));
		expect(within(bar()).getByRole('button', { name: 'Back to editing' })).toBeTruthy();
		expect(cardOf('Plan').dataset.runState).toBeDefined();
		expect(screen.queryByTestId('editor-run-line')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Edit title: Plan' })).toBeNull();

		// An ended run keeps its line after Back to editing too, with its final status.
		server.setRunStatus(id, 'finished');
		await waitFor(() => expect(tools().getByRole('button', { name: 'Run workflow' })).toBeTruthy(), { timeout: 5000 });
		await fireEvent.click(within(bar()).getByRole('button', { name: 'Back to editing' }));
		expect(within(line()).getByRole('status').textContent).toBe('Run finished');
		expect(line().dataset.runStatus).toBe('finished');
	}, 15000);

	it("draws the executions on the cards as the run is polled, then stops reading once it ends, keeping its last state", async () => {
		const { server, get } = setup();
		render(Page);
		await startRun();
		const id = server.runIds()[0];
		const ids = server.state().steps.map((s) => s.id);
		server.advanceRun(id, { status: 'running', steps: [exec('x0', ids[0], 0, 'finished', { session_id: 'sess-1', output: { answer: 'Any', output: { plan: 'done' } } }), exec('x1', ids[1], 1, 'running', { started_at: new Date().toISOString() })] as never });
		await waitFor(() => expect(cardOf('Review').dataset.runState).toBe('running'), { timeout: 5000 });
		expect(cardOf('Plan').dataset.runState).toBe('finished');
		expect(bar().textContent).toContain('Run running');
		expect(within(bar()).queryByRole('note')).toBeNull();

		// The hover menu: its state, its output, and the agent stream (IMM-3214: opened in the popout, tested below).
		await fireEvent.pointerEnter(cardOf('Plan').parentElement!, { pointerType: 'mouse' });
		const menu = screen.getByRole('region', { name: 'Run details for Plan' });
		expect(within(menu).getByTestId('run-step-state').textContent).toBe('Done');
		expect(within(menu).getByTestId('run-step-output').textContent).toContain('"plan": "done"');
		expect(within(menu).getByRole('button', { name: 'Open agent stream' })).toBeTruthy();

		server.advanceRun(id, { status: 'failed', steps: [exec('x0', ids[0], 0, 'finished'), exec('x1', ids[1], 1, 'failed', { error: 'boom' })] as never });
		await waitFor(() => expect(cardOf('Review').dataset.runState).toBe('failed'), { timeout: 5000 });
		expect(bar().textContent).toContain('Run failed');
		const reads = get.mock.calls.length;
		await new Promise((r) => setTimeout(r, 3500));
		expect(get.mock.calls.length).toBe(reads);
		// Still shown until Back to editing, which is now the obvious action.
		expect(cardOf('Review').dataset.runState).toBe('failed');
		expect(within(bar()).getByRole('button', { name: 'Back to editing' }).classList.contains('primary')).toBe(true);
	}, 15000);

	it('says the workflow changed when the run’s snapshot does not match the editor’s steps', async () => {
		const { server } = setup();
		render(Page);
		await startRun();
		const id = server.runIds()[0];
		const snap = server.state().steps;
		server.advanceRun(id, { status: 'running', snapshot: { steps: [snap[0], { ...snap[1], id: 'someone-else' }], links: [] } as never, steps: [exec('x0', snap[0].id, 0, 'running')] as never });
		await waitFor(() => expect(within(bar()).getByRole('note').textContent).toBe('The workflow changed since this run started; some steps may not show their state.'), { timeout: 5000 });
		expect(cardOf('Plan').dataset.runState).toBe('running');
		expect(cardOf('Review').dataset.runState).toBeUndefined();
	}, 10000);

	it('does not say the workflow changed for a call-form for-each, and shows its items on the for-each (IMM-3225)', async () => {
		const W = '33333333-3333-4333-8333-333333333333';
		const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
		const fe = step('fe', 'For each Items', 1, { kind: 'for_each', prompt: '', list_path: 'steps.plan.output.items', concurrency: 1, call_workflow_id: W, input_map: { item: '{{item}}' } } as Partial<WorkflowStep>);
		const server = workflowStepsServer([step('a', 'Plan', 0, { prompt: 'Fix {{issue}}', output_fields: [items] } as Partial<WorkflowStep>), fe], [link('l1', 'a', 'fe')], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		vi.mocked(workflowRunsRegistry).mockReturnValue(server.runs);
		render(Page);
		await startRun();
		const id = server.runIds()[0];
		const children = [0, 1].map((i) => ({ id: `child-${i}`, parent_step_execution_id: 'x1', item_index: i, status: i === 0 ? 'finished' : 'running', workflow_name: 'Each', error: '' }));
		server.advanceRun(id, { status: 'running', steps: [exec('x0', 'a', 0, 'finished'), { ...exec('x1', 'fe', 1, 'running'), step_kind: 'for_each' }] as never, children: children as never });
		await waitFor(() => expect(screen.getByTestId('frame-run').textContent).toContain('1 of 2 items done'), { timeout: 5000 });
		expect(within(bar()).queryByRole('note')).toBeNull();
		expect(within(screen.getByTestId('foreach-body-flow')).getByTestId('call-card')).toBeTruthy();
		// IMM-3229: the strip, on the running item by default, and the call card shows that item's run of the callee.
		const pills = within(screen.getByRole('listbox', { name: 'Items of For each Items' })).getAllByRole('option');
		expect(pills.map((p) => p.getAttribute('aria-selected'))).toEqual(['false', 'true']);
		expect(screen.getByTestId('call-run').textContent).toContain('Item 2: running');
		expect(within(screen.getByTestId('call-run')).getByRole('link', { name: 'Open run of item 2' }).getAttribute('href')).toContain('run=child-1');
		await fireEvent.click(pills[0]);
		expect(screen.getByTestId('call-run').textContent).toContain('Item 1: done');
		expect(within(screen.getByTestId('call-run')).getByRole('link', { name: 'Open run of item 1' }).getAttribute('href')).toContain('run=child-0');
	}, 10000);

	describe('a for-each with a body (IMM-3229)', () => {
		/** Plan lists items; for each, Build then Check (a gate when it runs). */
		function bodied() {
			const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
			const server = workflowStepsServer(
				[
					step('a', 'Plan', 0, { prompt: 'Fix {{issue}}', output_fields: [items] } as Partial<WorkflowStep>),
					step('fe', 'Each issue', 1, { kind: 'for_each', prompt: '', list_path: 'steps.plan.output.items', concurrency: 2, call_workflow_id: null, input_map: {} } as Partial<WorkflowStep>),
					step('b', 'Build', 2, { prompt: 'Build {{item}}', parent_step_id: 'fe' } as Partial<WorkflowStep>),
					step('c', 'Check', 3, { prompt: 'Is it right?', parent_step_id: 'fe' } as Partial<WorkflowStep>)
				],
				[link('l1', 'a', 'fe'), link('l2', 'b', 'c')],
				[],
				{ workflow: declared }
			);
			stepsMock.mockReturnValue(server.steps);
			linksMock.mockReturnValue(server.links);
			groupsMock.mockReturnValue(server.groups);
			registryMock.mockReturnValue(server.workflow);
			const get = vi.fn(server.runs.get);
			vi.mocked(workflowRunsRegistry).mockReturnValue({ ...server.runs, get });
			return { server, get };
		}
		const strip = () => screen.getByRole('listbox', { name: 'Items of Each issue' });
		const pills = () => within(strip()).getAllByRole('option');

		it('shows the items, draws the body from the selected item’s run, switches on a pick, and answers a gate in the body', async () => {
			const { server, get } = bodied();
			render(Page);
			await startRun();
			const id = server.runIds()[0];
			// The engine starts the for-each: item 1 done, item 2 building.
			const k0 = server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 0, item: 'alpha', status: 'finished' });
			const k1 = server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 1, item: 'beta' });
			server.advanceRun(k0, { status: 'finished', steps: [exec('y0', 'b', 0, 'finished', { output: { answer: 'Any', output: { built: 'alpha' } } }), exec('y1', 'c', 1, 'finished')] as never });
			server.advanceRun(k1, { status: 'running', steps: [exec('z0', 'b', 0, 'running', { session_id: 'sess-b', started_at: new Date().toISOString() })] as never });
			server.advanceRun(id, { status: 'running', steps: [exec('x0', 'a', 0, 'finished'), { ...exec('x1', 'fe', 1, 'running'), step_kind: 'for_each' }] as never });

			// The running item is selected, and the body's cards are its run's.
			await waitFor(() => expect(pills()).toHaveLength(2), { timeout: 5000 });
			expect(pills().map((p) => p.getAttribute('aria-label'))).toEqual(['Item 1, done: alpha', 'Item 2, running: beta']);
			expect(pills().map((p) => p.getAttribute('aria-selected'))).toEqual(['false', 'true']);
			await waitFor(() => expect(cardOf('Build').dataset.runState).toBe('running'), { timeout: 5000 });
			expect(cardOf('Check').dataset.runState).toBe('pending');
			expect(within(bar()).queryByRole('note')).toBeNull();
			expect(get.mock.calls.some((c) => c[0] === k1)).toBe(true);
			expect(get.mock.calls.some((c) => c[0] === k0)).toBe(false);

			// The body step's hover menu is its item run's, with its agent stream.
			await fireEvent.pointerEnter(cardOf('Build').parentElement!, { pointerType: 'mouse' });
			const menu = screen.getByRole('region', { name: 'Run details for Build' });
			expect(within(menu).getByTestId('run-step-state').textContent).toBe('Running');
			expect(within(menu).getByRole('button', { name: 'Open agent stream' })).toBeTruthy();
			await fireEvent.pointerLeave(cardOf('Build').parentElement!, { pointerType: 'mouse' });

			// Picking item 1 reads its run and shows it.
			await fireEvent.click(pills()[0]);
			await waitFor(() => expect(cardOf('Check').dataset.runState).toBe('finished'));
			expect(cardOf('Build').dataset.runState).toBe('finished');
			expect(get.mock.calls.some((c) => c[0] === k0)).toBe(true);
			await fireEvent.pointerEnter(cardOf('Build').parentElement!, { pointerType: 'mouse' });
			expect(within(screen.getByRole('region', { name: 'Run details for Build' })).getByTestId('run-step-output').textContent).toContain('"built": "alpha"');
			await fireEvent.pointerLeave(cardOf('Build').parentElement!, { pointerType: 'mouse' });

			// The keyboard moves back to item 2, whose Check now waits as a gate.
			const answers = [{ id: 'approve', label: 'Approve' }, { id: 'reject', label: 'Reject' }];
			const child = await server.runs.get(k1);
			const snap = child.snapshot!;
			server.advanceRun(k1, {
				status: 'waiting',
				snapshot: { ...snap, steps: snap.steps!.map((s) => (s.id === 'c' ? { ...s, answers } : s)) } as never,
				steps: [exec('z0', 'b', 0, 'finished'), exec('g1', 'c', 1, 'waiting', { step_kind: 'approval', request: { message: 'Is beta right?' } })] as never
			});
			server.advanceRun(id, { status: 'running' });
			pills()[0].focus();
			await fireEvent.keyDown(pills()[0], { key: 'ArrowRight' });
			await waitFor(() => expect(pills()[1].getAttribute('aria-selected')).toBe('true'));
			expect(document.activeElement).toBe(pills()[1]);
			await waitFor(() => expect(cardOf('Check').dataset.runState).toBe('waiting'), { timeout: 5000 });

			// Answered on the item's run, from the body step's hover menu.
			await fireEvent.pointerEnter(cardOf('Check').parentElement!, { pointerType: 'mouse' });
			const gate = screen.getByRole('region', { name: 'Run details for Check' });
			expect(within(gate).getByTestId('gate-message').textContent).toBe('Is beta right?');
			await fireEvent.click(within(gate).getByRole('button', { name: 'Approve' }));
			await waitFor(() => expect(cardOf('Check').dataset.runState).toBe('finished'));
			expect(server.calls.filter((c) => c[0] === 'run-answer')).toEqual([['run-answer', k1, 'g1', { answer_id: 'approve', output: {} }]]);
		}, 30000);

		/** A run started, its for-each with item 1 done and item 2 running, item 2 shown. */
		async function twoItems() {
			const b = bodied();
			render(Page);
			await startRun();
			const id = b.server.runIds()[0];
			const k0 = b.server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 0, item: 'alpha', status: 'finished' });
			const k1 = b.server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 1, item: 'beta' });
			b.server.advanceRun(k0, { status: 'finished', steps: [exec('y0', 'b', 0, 'finished'), exec('y1', 'c', 1, 'finished')] as never });
			b.server.advanceRun(k1, { status: 'running', steps: [exec('z0', 'b', 0, 'running', { started_at: new Date().toISOString() })] as never });
			b.server.advanceRun(id, { status: 'running', steps: [exec('x0', 'a', 0, 'finished'), { ...exec('x1', 'fe', 1, 'running'), step_kind: 'for_each' }] as never });
			await waitFor(() => expect(pills()).toHaveLength(2), { timeout: 5000 });
			return { ...b, id, k0, k1 };
		}

		it('says Already answered when a gate in an item’s run was answered first (409), and reads that run again', async () => {
			const { server, id, k1 } = await twoItems();
			await waitFor(() => expect(cardOf('Build').dataset.runState).toBe('running'), { timeout: 5000 });
			const answers = [{ id: 'approve', label: 'Approve' }, { id: 'reject', label: 'Reject' }];
			const snap = (await server.runs.get(k1)).snapshot!;
			server.advanceRun(k1, {
				status: 'waiting',
				snapshot: { ...snap, steps: snap.steps!.map((s) => (s.id === 'c' ? { ...s, answers } : s)) } as never,
				steps: [exec('z0', 'b', 0, 'finished'), exec('g1', 'c', 1, 'waiting', { step_kind: 'approval', request: { message: 'Is beta right?' } })] as never
			});
			server.advanceRun(id, { status: 'running' });
			await waitFor(() => expect(cardOf('Check').dataset.runState).toBe('waiting'), { timeout: 5000 });
			await fireEvent.pointerEnter(cardOf('Check').parentElement!, { pointerType: 'mouse' });
			const gate = screen.getByRole('region', { name: 'Run details for Check' });
			// Someone else answers it first.
			await server.runs.answerGate(k1, 'g1', { answer_id: 'reject' });
			await fireEvent.click(within(gate).getByRole('button', { name: 'Approve' }));
			await waitFor(() => expect(screen.getByRole('region', { name: 'Run details for Check' }).textContent).toContain('Already answered.'));
			expect(cardOf('Check').dataset.runState).toBe('finished');
		}, 15000);

		it('stops reading the item’s run on Back to editing', async () => {
			const { get, k1 } = await twoItems();
			await waitFor(() => expect(cardOf('Build').dataset.runState).toBe('running'), { timeout: 5000 });
			await fireEvent.click(within(bar()).getByRole('button', { name: 'Back to editing' }));
			const reads = () => get.mock.calls.filter((c) => c[0] === k1).length;
			const before = reads();
			await new Promise((r) => setTimeout(r, 3500));
			expect(reads()).toBe(before);
		}, 15000);

		it('notes on the for-each an item’s run it cannot read (403), and stops reading it', async () => {
			const b = bodied();
			const k1Get = vi.fn(b.server.runs.get);
			render(Page);
			await startRun();
			const id = b.server.runIds()[0];
			const k1 = b.server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 1, item: 'beta' });
			vi.mocked(workflowRunsRegistry).mockReturnValue({
				...b.server.runs,
				get: vi.fn(async (runID: string) => {
					if (runID !== k1) return b.get(runID);
					await k1Get(runID);
					throw new ApiError(403, 'GET x');
				})
			});
			b.server.advanceRun(id, { status: 'running', steps: [exec('x0', 'a', 0, 'finished'), { ...exec('x1', 'fe', 1, 'running'), step_kind: 'for_each' }] as never });
			const note = await screen.findByTestId('child-run-error', {}, { timeout: 5000 });
			expect(note.textContent).toContain("Couldn't read item 2's run.");
			expect(within(screen.getByTestId('foreach-body-flow')).getByTestId('child-run-error')).toBe(note);
			// The top run's next read keeps it.
			const top = b.get.mock.calls.filter((c) => c[0] === id).length;
			await waitFor(() => expect(b.get.mock.calls.filter((c) => c[0] === id).length).toBeGreaterThan(top), { timeout: 5000 });
			expect(screen.getByTestId('child-run-error')).toBe(note);
			expect(k1Get).toHaveBeenCalledTimes(1);
		}, 15000);
	});

	describe('a waiting gate', () => {
		/** Plan waits as a gate with Approve and Reject (the editor shows a prompt card for its id). */
		async function waiting() {
			const s = setup();
			render(Page);
			await startRun();
			const id = s.server.runIds()[0];
			const snap = s.server.state().steps;
			const gateStep = { ...snap[0], answers: [{ id: 'approve', label: 'Approve' }, { id: 'reject', label: 'Reject' }] };
			s.server.advanceRun(id, { status: 'waiting', snapshot: { steps: [gateStep, snap[1]], links: [] } as never, steps: [exec('g1', snap[0].id, 0, 'waiting', { step_kind: 'approval', request: { message: 'Ship it?' } })] as never });
			await waitFor(() => expect(cardOf('Plan').dataset.runState).toBe('waiting'), { timeout: 5000 });
			expect(bar().textContent).toContain('Run waiting for approval');
			expect(within(cardOf('Plan')).getByTestId('run-badge').textContent).toContain('Needs answer');
			await fireEvent.pointerEnter(cardOf('Plan').parentElement!, { pointerType: 'mouse' });
			return { ...s, id, menu: screen.getByRole('region', { name: 'Run details for Plan' }) };
		}

		it('is answered from its hover menu, with a comment', async () => {
			const { server, menu, id } = await waiting();
			expect(within(menu).getByTestId('gate-message').textContent).toBe('Ship it?');
			await fireEvent.input(within(menu).getByLabelText('Comment (optional)'), { target: { value: 'ok' } });
			await fireEvent.click(within(menu).getByRole('button', { name: 'Approve' }));
			await waitFor(() => expect(cardOf('Plan').dataset.runState).toBe('finished'));
			expect(server.calls.filter((c) => c[0] === 'run-answer')).toEqual([['run-answer', id, 'g1', { answer_id: 'approve', comment: 'ok', output: {} }]]);
			expect(bar().textContent).toContain('Run running');
		}, 10000);

		it('sends a second gate’s answer while the first is still in flight, so no click is dropped', async () => {
			const s = setup();
			render(Page);
			await startRun();
			const id = s.server.runIds()[0];
			const snap = s.server.state().steps;
			const answers = [{ id: 'approve', label: 'Approve' }, { id: 'reject', label: 'Reject' }];
			s.server.advanceRun(id, {
				status: 'waiting',
				snapshot: { steps: [{ ...snap[0], answers }, { ...snap[1], answers }], links: [] } as never,
				steps: [exec('g1', snap[0].id, 0, 'waiting', { step_kind: 'approval', request: { message: 'Plan ok?' } }), exec('g2', snap[1].id, 1, 'waiting', { step_kind: 'approval', request: { message: 'Review ok?' } })] as never
			});
			await waitFor(() => expect(cardOf('Review').dataset.runState).toBe('waiting'), { timeout: 5000 });
			// Each answer is held until released.
			const sent: string[] = [];
			let release: () => void = () => {};
			const held = new Promise<void>((r) => (release = r));
			vi.mocked(workflowRunsRegistry).mockReturnValue({
				...s.server.runs,
				get: s.get,
				answerGate: vi.fn(async (runID: string, executionID: string, body: Parameters<typeof s.server.runs.answerGate>[2]) => {
					sent.push(executionID);
					await held;
					return s.server.runs.answerGate(runID, executionID, body);
				})
			});
			await fireEvent.pointerEnter(cardOf('Plan').parentElement!, { pointerType: 'mouse' });
			await fireEvent.click(within(screen.getByRole('region', { name: 'Run details for Plan' })).getByRole('button', { name: 'Approve' }));
			await fireEvent.pointerEnter(cardOf('Review').parentElement!, { pointerType: 'mouse' });
			await fireEvent.click(within(screen.getByRole('region', { name: 'Run details for Review' })).getByRole('button', { name: 'Approve' }));
			expect(sent).toEqual(['g1', 'g2']);
			release();
			await waitFor(() => expect(cardOf('Review').dataset.runState).not.toBe('waiting'), { timeout: 5000 });
			expect(cardOf('Plan').dataset.runState).not.toBe('waiting');
		}, 15000);

		it('says Already answered when someone answered first (409), and reads the run again', async () => {
			const { server, menu, id } = await waiting();
			await server.runs.answerGate(id, 'g1', { answer_id: 'reject' });
			await fireEvent.click(within(menu).getByRole('button', { name: 'Approve' }));
			await waitFor(() => expect(screen.getByRole('region', { name: 'Run details for Plan' }).textContent).toContain('Already answered.'));
			expect(cardOf('Plan').dataset.runState).toBe('finished');
			expect(within(screen.getByRole('region', { name: 'Run details for Plan' })).queryByRole('button', { name: 'Approve' })).toBeNull();
		}, 10000);
	});
});

describe('workflow editor page: the agent stream popout (IMM-3214)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const me = { roles: [{ role: 'Contributor', domain: research.id }] } as unknown as Me;

	/** EventSource, faked as the session tests do: each opened stream, and whether it was closed. */
	class FakeES {
		static all: FakeES[] = [];
		closed = false;
		constructor(public url: string) {
			FakeES.all.push(this);
		}
		addEventListener() {}
		close() {
			this.closed = true;
		}
	}
	const openStreams = () => FakeES.all.filter((e) => !e.closed);
	const sessionOf = (id: string) => ({ session: { id, title: id, status: 'running', provider_name: 'P', model: 'm', updated_at: '2026-01-01T00:00:00Z' } as unknown as Session, messages: [], view: { roots: [] } }) as never;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(me);
		vi.mocked(listProjects).mockResolvedValue([research]);
		FakeES.all = [];
		vi.stubGlobal('EventSource', FakeES);
		vi.mocked(getSession).mockImplementation(async (_c, _p, id) => sessionOf(id));
		vi.mocked(listSessionEvents).mockResolvedValue({ events: [], next_after_seq: 0 } as never);
		vi.mocked(listSessionPage).mockResolvedValue({ sessions: [] } as never);
		vi.mocked(listRequests).mockResolvedValue({ requests: [] } as never);
	});
	afterEach(() => {
		vi.unstubAllGlobals();
	});

	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const bar = () => screen.getByTestId('editor-run-bar');
	const cardOf = (title: string) => screen.getAllByTestId('step-card').find((c) => c.textContent?.includes(title))!;
	const panel = () => screen.queryByTestId('stream-panel');
	const exec = (id: string, stepID: string, seq: number, status: string, extra: object = {}) => ({ id, seq, step_id: stepID, step_name: stepID, step_kind: 'prompt', status, answer: '', error: '', branch: '', created_at: '', ...extra });

	/** Plan and Review, run in Research; both steps have run with a session each. */
	async function running() {
		const server = workflowStepsServer([step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' }), step('b', 'Review', 1, { prompt: 'Check it' })], [link('l1', 'a', 'b')], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		vi.mocked(workflowRunsRegistry).mockReturnValue(server.runs);
		const view = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		const ids = server.state().steps.map((s) => s.id);
		server.advanceRun(server.runIds()[0], { status: 'running', steps: [exec('x0', ids[0], 0, 'finished', { session_id: 'sess-1' }), exec('x1', ids[1], 1, 'running', { session_id: 'sess-2', started_at: new Date().toISOString() })] as never });
		await waitFor(() => expect(cardOf('Review').dataset.runState).toBe('running'), { timeout: 5000 });
		return view;
	}

	async function openFrom(title: string) {
		await fireEvent.pointerEnter(cardOf(title).parentElement!, { pointerType: 'mouse' });
		const button = within(screen.getByRole('region', { name: `Run details for ${title}` })).getByRole('button', { name: 'Open agent stream' });
		button.focus();
		await fireEvent.click(button);
		return button;
	}

	it('opens a body step’s stream from its item’s run, and keeps it while the highlight follows the item (IMM-3229)', async () => {
		const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;
		const server = workflowStepsServer(
			[
				step('a', 'Plan', 0, { prompt: 'Fix {{issue}}', output_fields: [items] } as Partial<WorkflowStep>),
				step('fe', 'Each issue', 1, { kind: 'for_each', prompt: '', list_path: 'steps.plan.output.items', concurrency: 2, call_workflow_id: null, input_map: {} } as Partial<WorkflowStep>),
				step('b', 'Build', 2, { prompt: 'Build {{item}}', parent_step_id: 'fe' } as Partial<WorkflowStep>)
			],
			[link('l1', 'a', 'fe')],
			[],
			{ workflow: declared }
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		vi.mocked(workflowRunsRegistry).mockReturnValue(server.runs);
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		const id = server.runIds()[0];
		const k0 = server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 0, item: 'alpha', status: 'finished' });
		const k1 = server.startItemRun(id, { execution: 'x1', forEachStepID: 'fe', index: 1, item: 'beta' });
		server.advanceRun(k0, { status: 'finished', steps: [exec('y0', 'b', 0, 'finished', { session_id: 'sess-a' })] as never });
		server.advanceRun(k1, { status: 'running', steps: [exec('z0', 'b', 0, 'running', { session_id: 'sess-b', started_at: new Date().toISOString() })] as never });
		server.advanceRun(id, { status: 'running', steps: [exec('x0', 'a', 0, 'finished', { session_id: 'sess-1' }), { ...exec('x1', 'fe', 1, 'running'), step_kind: 'for_each' }] as never });
		await waitFor(() => expect(cardOf('Build').dataset.runState).toBe('running'), { timeout: 5000 });

		await openFrom('Build');
		expect(panel()!.dataset.sessionId).toBe('sess-b');
		expect(cardOf('Build').hasAttribute('data-streaming')).toBe(true);

		// Item 1's Build is another execution: the popout keeps item 2's session and the highlight goes off.
		const pills = () => within(screen.getByRole('listbox', { name: 'Items of Each issue' })).getAllByRole('option');
		await fireEvent.click(pills()[0]);
		await waitFor(() => expect(cardOf('Build').dataset.runState).toBe('finished'), { timeout: 5000 });
		expect(panel()!.dataset.sessionId).toBe('sess-b');
		expect(cardOf('Build').hasAttribute('data-streaming')).toBe(false);
		// Back on item 2, it is highlighted again.
		await fireEvent.click(pills()[1]);
		await waitFor(() => expect(cardOf('Build').dataset.runState).toBe('running'), { timeout: 5000 });
		expect(cardOf('Build').hasAttribute('data-streaming')).toBe(true);
	}, 20000);

	it('opens over the graph, switches to another step, stays across Back to editing and Show run, and closes', async () => {
		await running();
		const opener = await openFrom('Plan');
		expect(panel()!.dataset.sessionId).toBe('sess-1');
		expect(within(panel()!).getByRole('heading', { name: /Plan/ })).toBeTruthy();
		expect(within(panel()!).getByRole('link', { name: 'Open in Sessions' }).getAttribute('href')).toBe('/?session=sess-1');
		expect(screen.getByTestId('workflow-graph').contains(panel())).toBe(false);
		expect(vi.mocked(getSession)).toHaveBeenCalledWith(expect.anything(), research.id, 'sess-1', expect.anything());
		await waitFor(() => expect(openStreams()).toHaveLength(1));
		await waitFor(() => expect(panel()!.contains(document.activeElement)).toBe(true));
		// The card whose stream is open is highlighted.
		expect(cardOf('Plan').hasAttribute('data-streaming')).toBe(true);
		expect(cardOf('Review').hasAttribute('data-streaming')).toBe(false);

		// Another step's stream switches the panel: one panel, one stream, the highlight moves.
		await fireEvent.pointerLeave(cardOf('Plan').parentElement!, { pointerType: 'mouse' });
		await openFrom('Review');
		expect(screen.getAllByTestId('stream-panel')).toHaveLength(1);
		expect(panel()!.dataset.sessionId).toBe('sess-2');
		expect(FakeES.all[0].closed).toBe(true);
		await waitFor(() => expect(openStreams()).toHaveLength(1));
		expect(openStreams()[0].url).toContain('/sessions/sess-2/');
		expect(cardOf('Review').hasAttribute('data-streaming')).toBe(true);
		expect(cardOf('Plan').hasAttribute('data-streaming')).toBe(false);

		// Back to editing and Show run keep it open.
		await fireEvent.click(within(bar()).getByRole('button', { name: 'Back to editing' }));
		expect(panel()!.dataset.sessionId).toBe('sess-2');
		await fireEvent.click(within(screen.getByTestId('editor-run-line')).getByRole('button', { name: 'Show run' }));
		expect(panel()!.dataset.sessionId).toBe('sess-2');
		expect(cardOf('Review').hasAttribute('data-streaming')).toBe(true);

		// Close: gone, its stream closed, focus back to where it was opened from (the first opener, or its card's badge).
		await fireEvent.click(within(panel()!).getByRole('button', { name: 'Close' }));
		expect(panel()).toBeNull();
		expect(openStreams()).toHaveLength(0);
		expect(cardOf('Review').hasAttribute('data-streaming')).toBe(false);
		const back = document.activeElement as HTMLElement;
		expect(back === opener || back.classList.contains('run-badge')).toBe(true);
	}, 20000);

	it('Esc inside the panel closes it and focus goes back', async () => {
		await running();
		const opener = await openFrom('Plan');
		await waitFor(() => expect(panel()!.contains(document.activeElement)).toBe(true));
		await fireEvent.keyDown(document.activeElement!, { key: 'Escape' });
		expect(panel()).toBeNull();
		const back = document.activeElement as HTMLElement;
		expect(back === opener || (back.classList.contains('run-badge') && cardOf('Plan').contains(back))).toBe(true);
	}, 15000);

	it('leaving the editor tears it down', async () => {
		const { unmount } = await running();
		await openFrom('Plan');
		await waitFor(() => expect(openStreams()).toHaveLength(1));
		unmount();
		expect(openStreams()).toHaveLength(0);
	}, 15000);

	it('on a phone it is a full-screen sheet with Close', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		narrow.current = true;
		try {
			await running();
			// A phone taps the card's run badge for its menu (a sheet); its Open agent stream opens the popout.
			await fireEvent.click(within(cardOf('Plan')).getByTestId('run-badge'));
			await fireEvent.click(await screen.findByRole('button', { name: 'Open agent stream' }));
			const sheet = panel()!;
			expect(sheet.classList.contains('sheet')).toBe(true);
			expect(sheet.getAttribute('aria-modal')).toBe('true');
			expect(within(sheet).queryByRole('button', { name: /Resize/ })).toBeNull();
			await fireEvent.click(within(sheet).getByRole('button', { name: 'Close' }));
			expect(panel()).toBeNull();
		} finally {
			narrow.current = false;
		}
	}, 15000);

	it('opening it closes the step hover menu, even one pinned by a click, and focus lands in the panel', async () => {
		await running();
		// Pinned: the badge's click keeps the menu open after the pointer leaves.
		await fireEvent.click(within(cardOf('Plan')).getByTestId('run-badge'));
		await openFrom('Plan');
		expect(panel()!.dataset.sessionId).toBe('sess-1');
		expect(screen.queryByRole('region', { name: 'Run details for Plan' })).toBeNull();
		await waitFor(() => expect(panel()!.contains(document.activeElement)).toBe(true));
		expect(screen.queryByRole('region', { name: 'Run details for Plan' })).toBeNull();
	}, 15000);

	it('on a phone, opening it closes the step sheet, focus lands in it, and the page behind is inert until it closes', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		narrow.current = true;
		try {
			await running();
			await fireEvent.click(within(cardOf('Plan')).getByTestId('run-badge'));
			await fireEvent.click(await screen.findByRole('button', { name: 'Open agent stream' }));
			const sheet = panel()!;
			expect(screen.queryByRole('dialog', { name: 'Run details for Plan' })).toBeNull();
			await waitFor(() => expect(sheet.contains(document.activeElement)).toBe(true));
			expect(screen.getByTestId('workflow-graph').closest('[inert]')).not.toBeNull();
			expect(sheet.closest('[inert]')).toBeNull();
			await fireEvent.click(within(sheet).getByRole('button', { name: 'Close' }));
			expect(panel()).toBeNull();
			expect(document.querySelector('[inert]')).toBeNull();
			// Focus goes back to the card's badge (its sheet, the opener, is gone).
			expect((document.activeElement as HTMLElement).classList.contains('run-badge')).toBe(true);
		} finally {
			narrow.current = false;
		}
	}, 15000);

	it('loading another workflow closes it and its stream', async () => {
		const page = route.page as { params: { org: string; workflowID: string } };
		const before = page.params;
		const params = reactiveParams({ ...before });
		page.params = params;
		try {
			await running();
			await openFrom('Plan');
			await waitFor(() => expect(openStreams()).toHaveLength(1));
			params.workflowID = '22222222-2222-4222-8222-222222222222';
			await waitFor(() => expect(panel()).toBeNull());
			expect(openStreams()).toHaveLength(0);
		} finally {
			page.params = before;
		}
	}, 15000);
});

describe('workflow editor page: approval steps (IMM-3230)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const me = { roles: [{ role: 'Contributor', domain: research.id }] } as unknown as Me;
	const APPROVE = 'aaaaaaaa-0000-4000-8000-000000000001';
	const CHANGES = 'aaaaaaaa-0000-4000-8000-000000000002';

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(me);
		vi.mocked(listProjects).mockResolvedValue([research]);
	});

	/** IMM-3230: Plan, then the gate Sign off, then Review, on the fake server; its runs are Research's. */
	function setup(withGate = true) {
		const gate = step('g', 'Sign off', 1, {
			kind: 'approval',
			prompt: 'Ship {{issue}}?',
			answers: [
				{ id: APPROVE, label: 'Approve', condition: '' },
				{ id: CHANGES, label: 'Request changes', condition: '' }
			],
			show_outputs: ['steps.plan.output']
		} as Partial<WorkflowStep>);
		const steps = withGate ? [step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' }), gate, step('b', 'Review', 2, { prompt: 'Check it' })] : [step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' })];
		const links = withGate ? [link('l1', 'a', 'g'), link('l2', 'g', 'b')] : [];
		const server = workflowStepsServer(steps, links, [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		const get = vi.fn(server.runs.get);
		vi.mocked(workflowRunsRegistry).mockReturnValue({ ...server.runs, get });
		return { server, get };
	}

	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const cardOf = (title: string) => screen.getAllByTestId('step-card').find((c) => c.textContent?.includes(title))!;
	const button = (name: 'Undo' | 'Redo') => tools().getByRole('button', { name }) as HTMLButtonElement;
	const gates = (server: ReturnType<typeof workflowStepsServer>) => server.state().steps.filter((s) => s.kind === 'approval');

	it('loads a workflow with a gate editable, its card an Approval, with Run offered', async () => {
		setup();
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Sign off' });
		expect(screen.queryByRole('note')).toBeNull();
		expect(cardOf('Sign off').dataset.kind).toBe('approval');
		// IMM-3252: editable, its kind is the type selector's.
		expect(within(cardOf('Sign off')).getByTestId('kind-trigger').textContent?.trim()).toBe('Approval');
		expect(await screen.findByRole('button', { name: 'Run workflow' })).toBeTruthy();
	});

	/** IMM-3252: picks a kind from a step's type selector. */
	async function pickKind(title: string, kind: 'Regular step' | 'Approval gate' | 'Workflow step') {
		await fireEvent.click(screen.getByRole('button', { name: new RegExp(`^Type of ${title}: `) }));
		await fireEvent.click(screen.getByRole('menuitemradio', { name: kind }));
	}
	const kinds = (server: ReturnType<typeof workflowStepsServer>) => server.state().steps.map((s) => [s.name, s.kind]);
	const linkNames = (server: ReturnType<typeof workflowStepsServer>) => {
		const { steps, links } = server.state();
		const name = (id: string | null) => (id === null ? 'End' : steps.find((s) => s.id === id)!.name);
		return links.map((l) => `${name(l.from_step_id)} > ${name(l.to_step_id)}`).sort();
	};

	it("IMM-3252: '+' adds a regular step; its type selector makes it a gate, saved as a new step; undo makes it a step again and redo a gate", async () => {
		const { server } = setup(false);
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Add a step' }));
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt'], ['New step', 'prompt']]));
		const made = server.state().steps[1].id;
		await pickKind('New step', 'Approval gate');
		await waitFor(() => expect(gates(server).map((s) => [s.name, s.answers!.map((a) => a.label)])).toEqual([['New step', ['Approve', 'Request changes']]]));
		expect(server.state().steps.map((s) => s.id)).not.toContain(made);
		expect(server.calls.find((c) => c[0] === 'create' && (c[1] as { kind: string }).kind === 'approval')![1]).toMatchObject({ kind: 'approval', answers: [{ label: 'Approve' }, { label: 'Request changes' }] });
		// IMM-3230: linked after Plan.
		expect(server.state().links.map((l) => [l.from_step_id, l.to_step_id])).toEqual([['a', gates(server)[0].id]]);
		// The card is a gate now, with focus back on its selector.
		expect(within(cardOf('New step')).getByTestId('kind-trigger').textContent?.trim()).toBe('Approval');
		expect(document.activeElement).toBe(within(cardOf('New step')).getByTestId('kind-trigger'));

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt'], ['New step', 'prompt']]));
		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt']]));
		await fireEvent.click(button('Redo'));
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt'], ['New step', 'approval']]));
		expect(screen.getByRole('button', { name: 'Edit title: New step' })).toBeTruthy();
	});

	it('IMM-3252: a gate switched to a Workflow step keeps its links; one undo brings the gate back whole, message and shown outputs too', async () => {
		const { server } = setup();
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Sign off' });
		const links = ['Plan > Sign off', 'Sign off > Review'];
		expect(linkNames(server)).toEqual(links);
		await pickKind('Sign off', 'Workflow step');
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt'], ['Sign off', 'sub_workflow'], ['Review', 'prompt']]));
		expect(linkNames(server)).toEqual(links);
		expect(server.state().steps[1]).toMatchObject({ prompt: '', output_fields: [], call_workflow_id: null });
		expect(server.state().steps[1].answers!.map((a) => a.label)).toEqual(['Approve', 'Request changes']);
		// A Workflow step is another card: focus is on its selector.
		const wfCard = screen.getByTestId('workflow-step-card');
		expect(document.activeElement).toBe(within(wfCard).getByTestId('kind-trigger'));

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt'], ['Sign off', 'approval'], ['Review', 'prompt']]));
		expect(server.state().steps[1]).toMatchObject({ prompt: 'Ship {{issue}}?', show_outputs: ['steps.plan.output'] });
		expect(linkNames(server)).toEqual(links);
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(kinds(server)[1]).toEqual(['Sign off', 'sub_workflow']));
		expect(linkNames(server)).toEqual(links);
		// Saved: nothing more is written without an edit.
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toMatch(/Saved/));
		const writes = server.calls.length;
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('IMM-3252: a switch whose link write fails leaves the old step and its links; Retry finishes it with nothing lost', async () => {
		const { server } = setup();
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Sign off' });
		server.failNext(new ApiError(500, 'POST'), 'link');
		await pickKind('Sign off', 'Regular step');
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		// The new step is made; the old one, renamed out of its way, still holds every link.
		expect(kinds(server)).toEqual([['Plan', 'prompt'], ['Replaced: Sign off', 'approval'], ['Review', 'prompt'], ['Sign off', 'prompt']]);
		expect(linkNames(server)).toEqual(['Plan > Replaced: Sign off', 'Replaced: Sign off > Review']);
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await waitFor(() => expect(kinds(server)).toEqual([['Plan', 'prompt'], ['Sign off', 'prompt'], ['Review', 'prompt']]));
		expect(linkNames(server)).toEqual(['Plan > Sign off', 'Sign off > Review']);
		expect(server.state().steps[1]).toMatchObject({ prompt: 'Ship {{issue}}?' });
		expect(server.state().steps[1].answers!.map((a) => a.label)).toEqual(['Approve', 'Request changes']);
	});

	it('IMM-3252: the type selector is not offered in run mode', async () => {
		setup();
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Sign off' });
		expect(screen.getAllByTestId('kind-trigger')).toHaveLength(3);
		await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		await waitFor(() => expect(screen.queryByRole('button', { name: 'Edit title: Sign off' })).toBeNull());
		expect(screen.queryByTestId('kind-trigger')).toBeNull();
		expect(within(cardOf('Sign off')).getByTestId('step-kind').textContent?.trim()).toBe('Approval');
	});

	it('edits a gate’s answers with undo and redo, each saved', async () => {
		const { server } = setup();
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Sign off' });
		const answers = within(cardOf('Sign off').parentElement!).getByTestId('gate-answers');
		await fireEvent.click(within(answers).getByRole('button', { name: 'Edit answer: Request changes' }));
		const name = screen.getByRole('textbox', { name: 'Answer name' });
		await fireEvent.input(name, { target: { value: 'Rework' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		const labels = () => gates(server)[0].answers!.map((a) => [a.id, a.label]);
		await waitFor(() => expect(labels()).toEqual([[APPROVE, 'Approve'], [CHANGES, 'Rework']]));
		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(labels()).toEqual([[APPROVE, 'Approve'], [CHANGES, 'Request changes']]));
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(labels()).toEqual([[APPROVE, 'Approve'], [CHANGES, 'Rework']]));
		// IMM-3230: the shown output is kept by every write.
		expect(gates(server)[0].show_outputs).toEqual(['steps.plan.output']);
	});

	it('runs a workflow with a gate: the card needs an answer, the answer is sent, and the run goes on to the next step', async () => {
		const { server } = setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
		const id = server.runIds()[0];
		// IMM-3230: the run's snapshot has the gate as saved, with its answers.
		const snap = server.state().steps;
		expect(snap.map((s) => s.kind)).toEqual(['prompt', 'approval', 'prompt']);
		const exec = (eid: string, stepID: string, seq: number, status: string, extra: object = {}) => ({ id: eid, seq, step_id: stepID, step_name: stepID, step_kind: 'prompt', status, answer: '', error: '', branch: '', created_at: '', ...extra });
		server.advanceRun(id, { status: 'waiting', steps: [exec('x0', 'a', 0, 'finished'), exec('g1', 'g', 1, 'waiting', { step_kind: 'approval', request: { message: 'Ship IMM-1?' } })] as never });
		await waitFor(() => expect(cardOf('Sign off').dataset.runState).toBe('waiting'), { timeout: 5000 });
		expect(within(cardOf('Sign off')).getByTestId('run-badge').textContent).toContain('Needs answer');

		await fireEvent.pointerEnter(cardOf('Sign off').parentElement!, { pointerType: 'mouse' });
		const menu = screen.getByRole('region', { name: 'Run details for Sign off' });
		expect(within(menu).getByTestId('gate-message').textContent).toBe('Ship IMM-1?');
		await fireEvent.click(within(menu).getByRole('button', { name: 'Approve' }));
		await waitFor(() => expect(cardOf('Sign off').dataset.runState).toBe('finished'));
		expect(server.calls.filter((c) => c[0] === 'run-answer')).toEqual([['run-answer', id, 'g1', { answer_id: APPROVE, output: {} }]]);

		// IMM-3230: the engine follows the answer to Review.
		const run = await server.runs.get(id);
		server.advanceRun(id, { status: 'running', steps: [...(run.steps ?? []), exec('x2', 'b', 2, 'running', { started_at: new Date().toISOString() })] as never });
		await waitFor(() => expect(cardOf('Review').dataset.runState).toBe('running'), { timeout: 5000 });
		expect(screen.getByTestId('editor-run-bar').textContent).toContain('Run running');
	}, 15000);
});

describe('workflow editor page: route by answer (IMM-3237)', () => {
	const APPROVE = 'aaaaaaaa-0000-4000-8000-000000000001';
	const CHANGES = 'aaaaaaaa-0000-4000-8000-000000000002';

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		registry(vi.fn().mockResolvedValue(flow));
	});

	/** Plan, then a classic gate: Approve on to Ship (by Any), Request changes back to Plan, on the fake server. */
	function setup() {
		const gate = step('g', 'Sign off', 1, {
			kind: 'approval',
			prompt: 'Ship it?',
			answers: [
				{ id: APPROVE, label: 'Approve', condition: '' },
				{ id: CHANGES, label: 'Request changes', condition: '' }
			]
		} as Partial<WorkflowStep>);
		const server = workflowStepsServer(
			[step('plan', 'Plan', 0, { prompt: 'Plan it' }), gate, step('ship', 'Ship', 2, { prompt: 'Ship it' })],
			[link('l1', 'plan', 'g'), link('l2', 'g', 'ship'), { ...link('l3', 'g', 'plan'), answer_id: CHANGES }]
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		return server;
	}

	/** IMM-3250: an output's node, by its accessible name ("Output Approve, goes to Ship"). */
	const node = (name: string) => screen.findByRole('button', { name });
	/** IMM-3250: picks a target from an output node's menu. */
	async function pick(name: string, item: string) {
		await fireEvent.click(await node(name));
		await fireEvent.click(await screen.findByRole('menuitemradio', { name: item }));
	}

	it('loads a classic gate editable, saves a changed target as one link, and a reload then a save with no edit writes nothing', async () => {
		const server = setup();
		const { unmount } = render(Page);
		// IMM-3250: each answer's node says where it goes.
		await node('Output Approve, goes to the next step');
		expect(screen.queryByRole('note')).toBeNull();
		await node('Output Request changes, goes back to Plan');
		// Each answer says where it goes, so the gate does not claim every answer continues.
		expect(screen.queryByTestId('gate-continues')).toBeNull();

		await pick('Output Approve, goes to the next step', 'End');
		await waitFor(() => expect(server.calls).toEqual([['link', 'g', APPROVE, null]]));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		unmount();

		const writes = server.calls.length;
		render(Page);
		await node('Output Approve, ends the run');
		await node('Output Request changes, goes back to Plan');
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('IMM-3238: sets targets with the node menu, saves, and draws their connectors again after a reload', async () => {
		const server = setup();
		const drawn = () => [...document.querySelectorAll<SVGGElement>('[data-testid="branches"] [data-branch]')].map((g) => [g.querySelector('text')?.textContent, g.dataset.kind]);
		const { unmount } = render(Page);
		// Loaded: Request changes loops back to Plan.
		await waitFor(() => expect(drawn()).toEqual([['Request changes', 'back']]));

		await pick('Output Approve, goes to the next step', 'End');
		await waitFor(() => expect(server.calls).toEqual([['link', 'g', APPROVE, null]]));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		await waitFor(() => expect(drawn()).toEqual([['Approve', 'end'], ['Request changes', 'back']]));
		unmount();

		render(Page);
		await waitFor(() => expect(drawn()).toEqual([['Approve', 'end'], ['Request changes', 'back']]));
		expect((await node('Output Approve, ends the run')).dataset.thenKind).toBe('end');
	});

	it('undoes and redoes a target change, saving each', async () => {
		const server = setup();
		render(Page);
		await pick('Output Request changes, goes back to Plan', 'Next');
		await waitFor(() => expect(server.state().links.some((l) => l.answer_id === CHANGES)).toBe(false));
		const tools = within(screen.getByRole('group', { name: 'Editor' }));
		await fireEvent.click(tools.getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(server.state().links.find((l) => l.answer_id === CHANGES)?.to_step_id).toBe('plan'));
		await node('Output Request changes, goes back to Plan');
		await fireEvent.click(tools.getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(server.state().links.some((l) => l.answer_id === CHANGES)).toBe(false));
	});

	it('IMM-3251: drags an output onto End, then back onto the next step, each one undo entry, saving each', async () => {
		const server = setup();
		render(Page);
		const drag = async (from: HTMLElement, to: Element) => {
			await fireEvent.pointerDown(from, { clientX: 10, clientY: 10, button: 0, pointerType: 'mouse' });
			await fireEvent.pointerMove(to, { clientX: 10, clientY: 200, buttons: 1, pointerType: 'mouse' });
			await fireEvent.pointerUp(to, { clientX: 10, clientY: 200, buttons: 1, pointerType: 'mouse' });
			// The click that ends a drag is swallowed until the next task; a person's next click comes later than that.
			await new Promise((r) => setTimeout(r, 0));
		};
		await drag(await node('Output Approve, goes to the next step'), document.querySelector('[data-end=""]')!);
		await waitFor(() => expect(server.calls).toEqual([['link', 'g', APPROVE, null]]));
		await node('Output Approve, ends the run');
		expect(screen.getByTestId('connect-announce').textContent).toBe('Output Approve now ends the run');
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

		const tools = within(screen.getByRole('group', { name: 'Editor' }));
		await fireEvent.click(tools.getByRole('button', { name: 'Undo' }));
		await node('Output Approve, goes to the next step');
		await fireEvent.click(tools.getByRole('button', { name: 'Redo' }));
		await node('Output Approve, ends the run');
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

		// Back onto Ship, where it would go anyway: Next again.
		await drag(await node('Output Approve, ends the run'), document.querySelector('[data-step-id="ship"]')!);
		await node('Output Approve, goes to the next step');
		await fireEvent.click(tools.getByRole('button', { name: 'Undo' }));
		await node('Output Approve, ends the run');
	});
});

describe('workflow editor page: a step’s own route, its Any (IMM-3237 review)', () => {
	const DONE = 'aaaaaaaa-0000-4000-8000-000000000011';
	const AGAIN = 'aaaaaaaa-0000-4000-8000-000000000012';

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		registry(vi.fn().mockResolvedValue(flow));
	});

	function serve(steps: WorkflowStep[], links: WorkflowStepLink[]) {
		const server = workflowStepsServer(steps, links);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		return server;
	}

	/** IMM-3250: an output's node, by its accessible name, and a target picked from its menu. */
	const node = (name: string) => screen.findByRole('button', { name });
	async function pick(name: string, item: string) {
		await fireEvent.click(await node(name));
		await fireEvent.click(await screen.findByRole('menuitemradio', { name: item }));
	}
	const anyOf = (server: ReturnType<typeof serve>, from: string) => server.state().links.filter((l) => l.from_step_id === from && l.answer_id === null).map((l) => l.to_step_id);

	it('loads two answers and an Any loop back with the Any route shown beside the answers', async () => {
		// Review: Done on to Ship (its own link), Again ends, and Any (or a missing or unknown answer) back to Plan.
		const review = step('review', 'Review', 1, {
			prompt: 'Review it',
			answers: [
				{ id: DONE, label: 'Done', condition: '' },
				{ id: AGAIN, label: 'Again', condition: '' }
			]
		} as Partial<WorkflowStep>);
		serve(
			[step('plan', 'Plan', 0, { prompt: 'Plan it' }), review, step('ship', 'Ship', 2, { prompt: 'Ship it' })],
			[link('l1', 'plan', 'review'), link('l2', 'review', 'plan'), { ...link('l3', 'review', 'ship'), answer_id: DONE }, { ...link('l4', 'review', null), answer_id: AGAIN }, link('l5', 'ship', null)]
		);
		render(Page);
		// IMM-3250: each answer's node, and Any's as a subtle "other" node, since it has a target of its own.
		await node('Output Done, goes to the next step');
		await node('Output Again, ends the run');
		await node('Other output of Review, goes back to Plan');
		expect(screen.getByTestId('other-output').textContent).toContain('Other');
	});

	it('keeps a step’s own loop back shown and saved when it is given an outcome', async () => {
		const server = serve([step('plan', 'Plan', 0, { prompt: 'Plan it' }), step('review', 'Review', 1, { prompt: 'Review it', output_fields: [{ name: 'summary', label: 'Summary', type: 'text', description: '' }] }), step('ship', 'Ship', 2, { prompt: 'Ship it' })], [link('l1', 'plan', 'review'), link('l2', 'review', 'plan')]);
		render(Page);
		// IMM-3250: its only output is implicit, unlabelled, and its node is the step's own route.
		await node('Output of Review, goes back to Plan');

		await fireEvent.click(await screen.findByRole('button', { name: 'Add an output to Review' }));
		const name = await screen.findByRole('textbox', { name: 'Output name' });
		await fireEvent.input(name, { target: { value: 'Approved' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		await waitFor(() => expect(server.state().steps.find((s) => s.id === 'review')?.answers?.map((a) => a.label)).toContain('Approved'));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

		await node('Other output of Review, goes back to Plan');
		expect(screen.queryByRole('button', { name: /^Output of Review/ })).toBeNull();
		// Any still loops back; each named outcome goes on to Ship by a link of its own.
		expect(anyOf(server, 'review')).toEqual(['plan']);
		const answers = server.state().steps.find((s) => s.id === 'review')!.answers!;
		for (const a of answers) expect(server.state().links.filter((l) => l.answer_id === a.id).map((l) => l.to_step_id)).toEqual(['ship']);
	});

	it('gives a plain step one implicit node going to Next, whose menu picks End, then Next, then End again', async () => {
		const server = serve([step('plan', 'Plan', 0, { prompt: 'Plan it' }), step('ship', 'Ship', 1, { prompt: 'Ship it' })], [link('l1', 'plan', 'ship')]);
		render(Page);
		const plan = await node('Output of Plan, goes to the next step');
		expect(plan.getAttribute('aria-haspopup')).toBe('menu');

		await pick('Output of Plan, goes to the next step', 'End');
		// End: no Any link (an unlinked exit ends the run).
		await waitFor(() => expect(anyOf(server, 'plan')).toEqual([]));
		await pick('Output of Plan, ends the run', 'Next');
		await waitFor(() => expect(anyOf(server, 'plan')).toEqual(['ship']));
		await pick('Output of Plan, goes to the next step', 'End');
		await waitFor(() => expect(anyOf(server, 'plan')).toEqual([]));
	});
});

describe('workflow editor page: the yield toggle (IMM-3228)', () => {
	const W = '00000000-0000-4000-8000-00000000aaaa';
	const fix = { id: W, organization_id: acme.id, name: 'Fix one issue', inputs: [{ name: 'item', label: 'Item', required: true, description: '' }] } as unknown as Workflow;
	const items = { name: 'items', label: 'Items', type: 'text_list', description: '' } as const;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	/** Find, then a for-each over its items whose body is Plan and Build (or the call form of Fix one issue, or nothing), then Ship. */
	function setup(callForm = false, empty = false) {
		const fe = step('fe', 'For each Items', 1, { kind: 'for_each', prompt: '', list_path: 'steps.find.output.items', concurrency: 1, call_workflow_id: callForm ? W : null, input_map: callForm ? { item: '{{item}}' } : {} } as Partial<WorkflowStep>);
		const body = callForm || empty ? [] : [step('plan', 'Plan', 2, { parent_step_id: 'fe' } as Partial<WorkflowStep>), step('build', 'Build', 3, { parent_step_id: 'fe' } as Partial<WorkflowStep>)];
		const server = workflowStepsServer(
			[step('find', 'Find', 0, { output_fields: [items] } as Partial<WorkflowStep>), fe, ...body, step('ship', 'Ship', 4)],
			[link('l1', 'find', 'fe'), link('l2', 'fe', 'ship'), ...(callForm || empty ? [] : [link('l3', 'plan', 'build')])],
			[],
			{ workflows: [W] }
		);
		const childSteps = { list: vi.fn().mockResolvedValue([step('x1', 'Read the issue', 0)]) } as unknown as WorkflowStepsRegistry;
		stepsMock.mockImplementation((_org, id) => (id === flow.id ? server.steps : childSteps));
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue({ get: vi.fn(async (id: string) => [flow, fix].find((w) => w.id === id) ?? Promise.reject(new ApiError(404, 'GET'))), list: vi.fn(async () => [flow, fix]) } as unknown as WorkflowsRegistry);
		return server;
	}

	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const yields = (server: ReturnType<typeof setup>) => server.state().steps.filter((s) => s.yield).map((s) => s.name);
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

	it('turns yield on and off with undo and redo, saving each, and a reload with no edit writes nothing', async () => {
		const server = setup();
		const { unmount } = render(Page);
		const toggle = await screen.findByRole('button', { name: 'Yield Plan' });
		expect(screen.getByTestId('foreach-yields').textContent?.trim()).toBe('Yields nothing');
		await fireEvent.click(toggle);
		await waitFor(() => expect(yields(server)).toEqual(['Plan']));
		await saved();
		expect(server.calls).toEqual([['patch', 'plan', { yield: true }]]);
		expect(screen.getByTestId('foreach-yields').textContent?.trim()).toBe('Yields: Plan');
		expect(screen.getByRole('button', { name: 'Yield Plan' }).getAttribute('aria-pressed')).toBe('true');

		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(yields(server)).toEqual([]));
		expect(screen.getByTestId('foreach-yields').textContent?.trim()).toBe('Yields nothing');
		await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(yields(server)).toEqual(['Plan']));
		await fireEvent.click(screen.getByRole('button', { name: 'Yield Build' }));
		await waitFor(() => expect(yields(server)).toEqual(['Plan', 'Build']));
		await saved();
		unmount();

		const writes = server.calls.length;
		render(Page);
		const back = await screen.findByRole('button', { name: 'Yield Plan' });
		expect(back.getAttribute('aria-pressed')).toBe('true');
		expect(screen.getByTestId('foreach-yields').textContent?.trim()).toBe('Yields: Plan, Build');
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('has no toggle on a top-level step', async () => {
		setup();
		render(Page);
		await screen.findByRole('button', { name: 'Yield Plan' });
		expect(screen.queryByRole('button', { name: 'Yield Ship' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Yield Find' })).toBeNull();
	});

	it('turns a call form into a body through its toggle, saying so, and undo saves the call form back', async () => {
		const server = setup(true);
		render(Page);
		const card = await screen.findByTestId('call-card');
		await fireEvent.click(within(card).getByRole('button', { name: 'Yield Workflow step' }));
		await waitFor(() => expect(server.state().steps.find((s) => s.kind === 'sub_workflow')).toMatchObject({ parent_step_id: 'fe', yield: false, call_workflow_id: W }));
		await saved();
		expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: null });
		expect(screen.queryByTestId('call-card')).toBeNull();
		expect(screen.getByTestId('call-form-note').textContent).toContain('saves as a body step');

		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(server.state().steps.some((s) => s.kind === 'sub_workflow')).toBe(false));
		await saved();
		expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W, input_map: { item: '{{item}}' } });
		expect(screen.getByTestId('call-card')).toBeTruthy();
	});

	it('turns a call form picked and saved this session into a body in the IMM-3226 order, saying so, and Yield back on folds it back', async () => {
		const server = setup(false, true);
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Fix one issue' }));
		await waitFor(() => expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W }));
		await saved();
		server.calls.length = 0;
		// No reload: the call form is the editor's own, not one loaded as a one-step body.
		const card = await screen.findByTestId('call-card');
		await fireEvent.click(within(card).getByRole('button', { name: 'Yield Workflow step' }));
		await waitFor(() => expect(server.state().steps.find((s) => s.kind === 'sub_workflow')).toMatchObject({ parent_step_id: 'fe', yield: false, call_workflow_id: W }));
		await saved();
		// The call step is made first, carrying the call, before the for-each's call is cleared, then moved in.
		expect(server.calls.slice(0, 3).map((c) => [c[0], c[1] === 'fe' ? 'fe' : 'call'])).toEqual([
			['create', 'call'],
			['patch', 'fe'],
			['patch', 'call']
		]);
		expect(server.calls[1][2]).toMatchObject({ call_workflow_id: null });
		expect(screen.queryByTestId('call-card')).toBeNull();
		expect(screen.getByTestId('call-form-note').textContent).toContain('saves as a body step');

		await fireEvent.click(screen.getByRole('button', { name: 'Yield Workflow step' }));
		await waitFor(() => expect(server.state().steps.some((s) => s.kind === 'sub_workflow')).toBe(false));
		await saved();
		expect(server.state().steps.find((s) => s.id === 'fe')).toMatchObject({ call_workflow_id: W });
		expect(screen.getByTestId('call-card')).toBeTruthy();
		expect(screen.queryByTestId('call-form-note')).toBeNull();
	});
});

describe('workflow editor page: workflow variables (IMM-3234)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const summary = { name: 'summary', label: 'Summary', type: 'text', description: 'What it found' } as const;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	/** Plan (a Summary field, promoted or not), then Ship with `prompt`, on the fake server. */
	function setup(opts: { promoted?: boolean; prompt?: string; inputs?: Workflow['inputs'] } = {}) {
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [{ ...summary, ...(opts.promoted ? { variable: true } : {}) }] }), step('b', 'Ship', 1, { prompt: opts.prompt ?? '' })],
			[link('l1', 'a', 'b')],
			[],
			{ workflow: { ...declared, ...(opts.inputs ? { inputs: opts.inputs } : {}) } as Workflow }
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		return server;
	}

	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
	const varRows = () => within(screen.getByTestId('variables-list')).queryAllByTestId('variable-row');
	const promotedOn = (server: ReturnType<typeof setup>) => server.state().steps[0].output_fields?.[0].variable === true;

	it('promotes and un-promotes with undo and redo, each saved and listed; a reload shows it and a no-edit save writes nothing', async () => {
		const server = setup();
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		await waitFor(() => expect(promotedOn(server)).toBe(true));
		await saved();
		expect(server.calls).toEqual([['patch', 'a', { output_fields: [{ ...summary, variable: true }] }]]);
		expect(varRows().map((r) => r.querySelector('.var-name')?.textContent)).toEqual(['summary']);
		expect(varRows()[0].textContent).toContain('from Plan · Summary');
		expect(varRows()[0].textContent).toContain('What it found');

		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(promotedOn(server)).toBe(false));
		expect(varRows()).toHaveLength(0);
		await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(promotedOn(server)).toBe(true));
		await saved();
		unmount();

		const writes = server.calls.length;
		render(Page);
		expect((await screen.findByTestId('variable-mark')).textContent).toBe('{{summary}}');
		expect(screen.getByRole('button', { name: 'Make Summary a variable' }).getAttribute('aria-pressed')).toBe('true');
		expect(varRows()).toHaveLength(1);
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('refuses promoting a field named as an input, in the server’s words, writing nothing', async () => {
		const server = setup({ inputs: [{ name: 'summary', label: 'Summary', required: true, description: '' }] as Workflow['inputs'] });
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		expect((await screen.findByRole('alert')).textContent).toBe('output field "summary" cannot be a variable: the workflow has an input named "summary"');
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
	});

	it('offers the variable in a later step’s {{ list, draws it as a variable chip, and a typed {{summary}} creates no input', async () => {
		const server = setup({ promoted: true });
		render(Page);
		const cards = await screen.findAllByTestId('step-card');
		await fireEvent.click(within(cards[1]).getByRole('button', { name: 'Add a prompt' }));
		const box = within(cards[1]).getByRole('combobox', { name: 'Step prompt' }) as HTMLTextAreaElement;
		await fireEvent.input(box, { target: { value: 'Ship {{su' } });
		box.setSelectionRange(box.value.length, box.value.length);
		await fireEvent.click(box);
		const options = within(within(cards[1]).getByRole('listbox', { name: 'Values' })).getAllByRole('option');
		expect(options.map((o) => o.textContent?.replace(/\s+/g, ' ').trim())).toContain('Summary (from Plan) {{summary}}');
		await fireEvent.input(box, { target: { value: 'Ship {{summary}}' } });
		await fireEvent.blur(box);
		await waitFor(() => expect(server.state().steps[1].prompt).toBe('Ship {{summary}}'));
		await saved();
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue']);
		const chip = within(screen.getAllByTestId('step-card')[1]).getByText('{{summary}}');
		expect(chip.dataset.kind).toBe('variable');
		expect(chip.getAttribute('title')).toBe('Variable summary: Summary (from Plan)');
	});

	it('renames the variable with its field, rewriting {{old}} in the same save; undo brings both back', async () => {
		const server = setup({ promoted: true, prompt: 'Ship {{summary}}' });
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit field: Summary, Text' }));
		const box = screen.getByRole('textbox', { name: 'Field name' });
		await fireEvent.input(box, { target: { value: 'Gist' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await waitFor(() => expect(server.state().steps[1].prompt).toBe('Ship {{gist}}'));
		await saved();
		expect(server.state().steps[0].output_fields).toEqual([{ name: 'gist', label: 'Gist', type: 'text', description: 'What it found', variable: true }]);
		expect(varRows().map((r) => r.querySelector('.var-name')?.textContent)).toEqual(['gist']);

		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(server.state().steps[1].prompt).toBe('Ship {{summary}}'));
		await saved();
		expect(server.state().steps[0].output_fields).toEqual([{ ...summary, variable: true }]);
	});

	it('leaves a reader flagged when the variable is turned off, and adds no input for it', async () => {
		const server = setup({ promoted: true, prompt: 'Ship {{summary}}' });
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		await waitFor(() => expect(promotedOn(server)).toBe(false));
		await saved();
		const chip = within(screen.getAllByTestId('step-card')[1]).getByText('{{summary}}');
		expect(chip.dataset.kind).toBe('unknown');
		expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue']);
	});

	/**
	 * The first step write waits until the returned release, then fails, so the edits made meanwhile save together with
	 * the first in the one save that follows.
	 */
	function holdFirstPatch(server: ReturnType<typeof setup>) {
		let release = () => {};
		const gate = new Promise<void>((r) => (release = r));
		let first = true;
		stepsMock.mockReturnValue({
			...server.steps,
			patch: async (id: string, body: Parameters<typeof server.steps.patch>[1]) => {
				if (!first) return server.steps.patch(id, body);
				first = false;
				await gate;
				throw new ApiError(500, 'PATCH');
			}
		} as typeof server.steps);
		return () => release();
	}
	const panel = () => screen.findByRole('complementary', { name: 'Inputs' });
	async function typeName(textbox: HTMLElement, value: string) {
		await fireEvent.input(textbox, { target: { value } });
		await fireEvent.keyDown(textbox, { key: 'Enter' });
	}
	const issue = { name: 'issue', label: 'Issue', required: true, description: '' };

	it('un-promoting x and adding input x in one save writes the step before the inputs', async () => {
		const server = setup({ promoted: true });
		const release = holdFirstPatch(server);
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		const side = await panel();
		await fireEvent.click(within(side).getByRole('button', { name: 'Add an input' }));
		await typeName(await within(side).findByRole('textbox', { name: 'Input name' }), 'summary');
		release();
		await waitFor(() => expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue', 'summary']));
		await saved();
		expect(server.calls).toEqual([
			['patch', 'a', { output_fields: [summary] }],
			['workflow', { inputs: [issue, { name: 'summary', label: 'Summary', required: true, description: '' }] }]
		]);
	});

	it('an input swap with a promotion swap in one save: the inputs giving a name up, the step, then the input taking one', async () => {
		const gist = { name: 'gist', label: 'Gist', type: 'text', description: '' } as const;
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [{ ...summary, variable: true }, gist] }), step('b', 'Ship', 1)],
			[link('l1', 'a', 'b')],
			[],
			{ workflow: { ...declared, inputs: [issue, { name: 'gist', label: 'Gist', required: true, description: '' }] } as unknown as Workflow }
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		const release = holdFirstPatch(server as ReturnType<typeof setup>);
		render(Page);
		// Summary stops being a variable, input gist becomes summary, and Gist becomes a variable.
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		const side = await panel();
		await fireEvent.click(within(side).getByRole('button', { name: 'Edit input name: gist' }));
		await typeName(within(side).getByRole('textbox', { name: 'Input name' }), 'summary');
		await fireEvent.click(screen.getByRole('button', { name: 'Make Gist a variable' }));
		release();
		await waitFor(() => expect((server.state().workflow?.inputs ?? []).map((i) => i.name)).toEqual(['issue', 'summary']));
		await saved();
		expect(server.calls).toEqual([
			['workflow', { inputs: [issue] }],
			['patch', 'a', { output_fields: [summary, { ...gist, variable: true }] }],
			['workflow', { inputs: [issue, { name: 'summary', label: 'Summary', required: true, description: '' }] }]
		]);
	});

	const inputsKey = `huddle.workflowEditor.inputsJournal.${flow.id}`;
	const renameKey = `huddle.workflowEditor.renameJournal.${flow.id}`;
	const gistInput = { name: 'gist', label: 'Gist', required: true, description: 'The short take' };
	const inputsOn = (server: ReturnType<typeof setup>) => server.state().workflow?.inputs ?? [];
	/** Every step write fails, unrecorded, while the returned switch is on (it starts on). */
	function stepsDown(server: ReturnType<typeof setup>) {
		const down = { on: true };
		stepsMock.mockReturnValue({
			...server.steps,
			patch: async (id: string, body: Parameters<typeof server.steps.patch>[1]) => {
				if (down.on) throw new ApiError(500, 'PATCH');
				return server.steps.patch(id, body);
			}
		} as typeof server.steps);
		return down;
	}
	/** Summary (promoted) and Gist on Plan, then Ship, with inputs issue and gist, on the fake server. */
	function swapSetup() {
		const gist = { name: 'gist', label: 'Gist', type: 'text', description: '' } as const;
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [{ ...summary, variable: true }, gist] }), step('b', 'Ship', 1)],
			[link('l1', 'a', 'b')],
			[],
			{ workflow: { ...declared, inputs: [issue, gistInput] } as unknown as Workflow }
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		return { server: server as ReturnType<typeof setup>, gist };
	}
	async function renameInput(from: string, to: string) {
		const side = await panel();
		await fireEvent.click(within(side).getByRole('button', { name: `Edit input name: ${from}` }));
		await typeName(within(side).getByRole('textbox', { name: 'Input name' }), to);
	}
	const errored = () => waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());

	it('renaming an input onto a variable being un-promoted keeps it under its old name until the step lands; a retry finishes it', async () => {
		const server = setup({ promoted: true, inputs: [issue, gistInput] as Workflow['inputs'] });
		const down = stepsDown(server);
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		await errored();
		await renameInput('gist', 'summary');
		// The first inputs write lands, keeping the input as gist; the step write after it fails.
		await waitFor(() => expect(inputsOn(server)).toEqual([issue, { ...gistInput, label: 'Summary' }]));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('The server refused that'));
		expect(server.calls).toEqual([['workflow', { inputs: [issue, { ...gistInput, label: 'Summary' }] }]]);
		expect(JSON.parse(localStorage.getItem(renameKey)!)).toEqual([{ from: 'gist', to: 'summary' }]);

		down.on = false;
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await saved();
		const summaryInput = { ...gistInput, name: 'summary', label: 'Summary' };
		expect(inputsOn(server)).toEqual([issue, summaryInput]);
		expect(promotedOn(server)).toBe(false);
		expect(server.calls.slice(1)).toEqual([
			['patch', 'a', { output_fields: [summary] }],
			['workflow', { inputs: [issue, summaryInput] }]
		]);
		expect(localStorage.getItem(inputsKey)).toBeNull();
		expect(localStorage.getItem(renameKey)).toBeNull();

		// A save with no edit writes nothing, before and after a reload.
		const writes = server.calls.length;
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		unmount();
		render(Page);
		await panel();
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('a swap whose second inputs write dies is finished by the reload from the inputs journal', async () => {
		const { server, gist } = swapSetup();
		// The second workflow PATCH fails: the page is left after the first inputs write and the step write.
		let patches = 0;
		registryMock.mockReturnValue({
			...server.workflow,
			patch: async (...args: Parameters<typeof server.workflow.patch>) => {
				if (++patches === 2) throw new ApiError(500, 'PATCH');
				return server.workflow.patch(...args);
			}
		} as typeof server.workflow);
		// The three edits save together, after the first step write (held) fails.
		const release = holdFirstPatch(server);
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		await renameInput('gist', 'summary');
		await fireEvent.click(screen.getByRole('button', { name: 'Make Gist a variable' }));
		release();
		await waitFor(() => expect(patches).toBe(2));
		await errored();
		const summaryInput = { ...gistInput, name: 'summary', label: 'Summary' };
		expect(inputsOn(server)).toEqual([issue]);
		expect(server.state().steps[0].output_fields).toEqual([summary, { ...gist, variable: true }]);
		expect(JSON.parse(localStorage.getItem(inputsKey)!)).toEqual([issue, summaryInput]);
		unmount();

		registryMock.mockReturnValue(server.workflow);
		server.calls.length = 0;
		render(Page);
		await waitFor(() => expect(inputsOn(server)).toEqual([issue, summaryInput]));
		await saved();
		expect(server.calls).toEqual([['workflow', { inputs: [issue, summaryInput] }]]);
		expect(within(await panel()).getByRole('button', { name: 'Edit input name: summary' })).toBeTruthy();
		expect(localStorage.getItem(inputsKey)).toBeNull();
		expect(localStorage.getItem(renameKey)).toBeNull();
	});

	it('a swap left before its step write lands is put back under the old name on reload', async () => {
		const { server } = swapSetup();
		stepsDown(server);
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Make Summary a variable' }));
		await errored();
		await renameInput('gist', 'summary');
		await fireEvent.click(screen.getByRole('button', { name: 'Make Gist a variable' }));
		// The plan promotes gist, so the input can't stay as gist: the first write drops it, the journal keeps it.
		await waitFor(() => expect(inputsOn(server)).toEqual([issue]));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('The server refused that'));
		unmount();

		stepsMock.mockReturnValue(server.steps);
		server.calls.length = 0;
		render(Page);
		// summary is still promoted on the server; gist is free, so the input goes back as gist with what it had.
		const back = { ...gistInput, label: 'Summary' };
		await waitFor(() => expect(inputsOn(server)).toEqual([issue, back]));
		await saved();
		expect(server.calls).toEqual([['workflow', { inputs: [issue, back] }]]);
		expect(localStorage.getItem(inputsKey)).toBeNull();
	});

	it('finds the variable’s step from its row in the panel', async () => {
		setup({ promoted: true });
		render(Page);
		const row = (await screen.findAllByTestId('variable-row'))[0];
		await fireEvent.click(within(row).getByRole('button', { name: 'Show step Plan, where summary comes from' }));
		expect(document.querySelector('[data-step-id="a"]')?.hasAttribute('data-located')).toBe(true);
	});
});

describe('workflow editor page: a prompt step’s settings (IMM-3243)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	function setup(steps: WorkflowStep[] = [step('a', 'Plan', 0, { skill: 'review', cpu_limit: '2' }), step('b', 'Build', 1)]) {
		const server = workflowStepsServer(steps, [link('l1', 'a', 'b')], [], { workflow: flow });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		return server;
	}
	const button = (name: 'Undo' | 'Redo') => within(screen.getByRole('group', { name: 'Editor' })).getByRole('button', { name }) as HTMLButtonElement;
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
	async function open(title: string) {
		await fireEvent.click(await screen.findByRole('button', { name: `More actions for ${title}` }));
		await fireEvent.click(screen.getByRole('menuitem', { name: 'Settings' }));
		return screen.getByRole('group', { name: `Settings of ${title}` });
	}

	it('shows the loaded settings on the card, and a no-edit save writes nothing', async () => {
		const server = setup();
		render(Page);
		const summary = await screen.findByTestId('settings-summary');
		expect(summary.textContent).toBe('skill: review · 2 CPU');
		const panel = await open('Build');
		await fireEvent.click(within(panel).getByRole('button', { name: 'Done' }));
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
	});

	it('saves a setting as a PATCH of that field; undo and redo save it back; a reload holds it', async () => {
		const server = setup();
		const { unmount } = render(Page);
		const panel = await open('Build');
		// Names unknown (no Me to read lists with), so Other takes the profile.
		await fireEvent.change(within(panel).getByLabelText('Profile'), { target: { value: '__other__' } });
		const typed = within(panel).getByRole('textbox', { name: 'Profile name' });
		await fireEvent.input(typed, { target: { value: 'coder' } });
		await fireEvent.change(typed);
		await waitFor(() => expect(server.state().steps[1].profile).toBe('coder'));
		await saved();
		expect(server.calls).toEqual([['patch', 'b', { profile: 'coder' }]]);

		await fireEvent.click(button('Undo'));
		await waitFor(() => expect(server.state().steps[1].profile).toBe(''));
		expect(server.calls.at(-1)).toEqual(['patch', 'b', { profile: '' }]);
		await saved();
		await fireEvent.click(button('Redo'));
		await waitFor(() => expect(server.state().steps[1].profile).toBe('coder'));
		await saved();
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([
			['patch', 'b', { profile: 'coder' }],
			['patch', 'b', { profile: '' }],
			['patch', 'b', { profile: 'coder' }]
		]);

		unmount();
		render(Page);
		const summaries = await screen.findAllByTestId('settings-summary');
		expect(summaries.map((s) => s.textContent)).toEqual(['skill: review · 2 CPU', 'profile: coder']);
	});

	it('clears a limit with a null PATCH, and a value over the limits is said and not saved', async () => {
		const server = setup();
		render(Page);
		const panel = await open('Plan');
		const cpu = within(panel).getByLabelText('CPU limit');
		await fireEvent.input(cpu, { target: { value: '6' } });
		await fireEvent.change(cpu);
		expect(within(panel).getByTestId('settings-error').textContent).toBe('Not saved: CPU limit “6” is over the most allowed, 4.');
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
		await fireEvent.input(cpu, { target: { value: '' } });
		await fireEvent.change(cpu);
		await waitFor(() => expect(server.calls).toEqual([['patch', 'a', { cpu_limit: null }]]));
		expect(server.state().steps[0]).toMatchObject({ skill: 'review', cpu_limit: '' });
	});

	it('warns when a step has both a skill and a profile, and still saves it as the server does', async () => {
		const server = setup();
		render(Page);
		const panel = await open('Plan');
		await fireEvent.change(within(panel).getByLabelText('Profile'), { target: { value: '__other__' } });
		const typed = within(panel).getByRole('textbox', { name: 'Profile name' });
		await fireEvent.input(typed, { target: { value: 'coder' } });
		await fireEvent.change(typed);
		expect(within(panel).getByTestId('settings-both')).toBeTruthy();
		await waitFor(() => expect(server.state().steps[0]).toMatchObject({ skill: 'review', profile: 'coder' }));
	});
});

describe('workflow editor page: outputs, Export YAML and the back link (IMM-3246)', () => {
	const summary = { name: 'summary', label: 'Summary', type: 'text', description: '' };
	const declared = { ...flow, outputs: [{ name: 'summary', label: 'Summary', description: '', from: 'steps.plan.output.summary', type: 'text' }] } as unknown as Workflow;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
	});

	afterEach(() => {
		vi.restoreAllMocks();
		vi.unstubAllGlobals();
	});

	/** Plan (a summary field) then Ship, on the fake server, with the given workflow. */
	function setup(workflow: Workflow = declared) {
		const server = workflowStepsServer([step('a', 'Plan', 0, { output_fields: [summary] as WorkflowStep['output_fields'] }), step('b', 'Ship', 1)], [link('l1', 'a', 'b')], [], { workflow });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		return server;
	}

	const outputsList = () => screen.findByTestId('outputs-list');
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
	const stored = (server: ReturnType<typeof setup>) => server.state().workflow?.outputs ?? [];

	async function rename(list: HTMLElement, from: string, to: string) {
		await fireEvent.click(within(list).getByRole('button', { name: `Edit output name: ${from}` }));
		const box = within(list).getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(box, { target: { value: to } });
		await fireEvent.keyDown(box, { key: 'Enter' });
	}

	it('lists the outputs under the inputs and variables', async () => {
		setup();
		render(Page);
		const list = await outputsList();
		expect(screen.getByRole('complementary', { name: 'Inputs' }).contains(list)).toBe(true);
		const row = within(list).getByTestId('output-row');
		expect(within(row).getByRole('button', { name: 'Edit output name: summary' })).toBeTruthy();
		expect((within(row).getByRole('combobox', { name: 'Source of output summary' }) as HTMLSelectElement).value).toBe('steps.plan.output.summary');
	});

	it('adds an output: it waits for a source, saves through the workflow PATCH once chosen, and a reload shows it', async () => {
		const server = setup();
		const { unmount } = render(Page);
		const list = await outputsList();
		await fireEvent.click(within(list).getByRole('button', { name: 'Add an output' }));
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toBe('The outputs wait for output: Choose where this output is taken from.'));
		expect(server.calls).toEqual([]);
		// The add starts naming it.
		const box = within(list).getByRole('textbox', { name: 'Output name' });
		await fireEvent.input(box, { target: { value: 'shipped' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await fireEvent.change(within(list).getByRole('combobox', { name: 'Source of output shipped' }), { target: { value: 'steps.ship.answer' } });
		await saved();
		expect(server.calls).toEqual([
			[
				'workflow',
				{
					outputs: [
						{ name: 'summary', label: 'Summary', description: '', from: 'steps.plan.output.summary', type: 'text' },
						{ name: 'shipped', label: 'Shipped', description: '', from: 'steps.ship.answer', type: 'text' }
					]
				}
			]
		]);
		expect(stored(server).map((o) => [o.name, o.from, o.type])).toEqual([
			['summary', 'steps.plan.output.summary', 'text'],
			['shipped', 'steps.ship.answer', 'text']
		]);
		unmount();
		render(Page);
		const again = await outputsList();
		expect(within(again).getAllByTestId('output-row').map((r) => r.querySelector('.name')?.textContent)).toEqual(['summary', 'shipped']);
	});

	it('edits a description and removes an output; undo and redo step through them and each saves', async () => {
		const server = setup();
		render(Page);
		const list = await outputsList();
		await fireEvent.click(within(list).getByRole('button', { name: 'Edit description of output summary' }));
		const box = within(list).getByRole('textbox', { name: 'Output description' });
		await fireEvent.input(box, { target: { value: 'What the plan says' } });
		await fireEvent.blur(box);
		await waitFor(() => expect(stored(server)[0]?.description).toBe('What the plan says'));
		await saved();

		await fireEvent.click(within(list).getByRole('button', { name: 'Remove output summary' }));
		await waitFor(() => expect(stored(server)).toEqual([]));
		expect(within(list).getByText(/No outputs/)).toBeTruthy();

		await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(stored(server).map((o) => o.description)).toEqual(['What the plan says']));
		await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(stored(server)[0]?.description).toBe(''));
		expect(within(list).getByRole('button', { name: 'Edit description of output summary' }).textContent).toBe('Add a description');
		await fireEvent.click(screen.getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(stored(server)[0]?.description).toBe('What the plan says'));
		await saved();
		expect(server.calls.map((c) => c[0])).toEqual(['workflow', 'workflow', 'workflow', 'workflow', 'workflow']);
	});

	it('a save with no edit writes nothing', async () => {
		const server = setup();
		render(Page);
		await outputsList();
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
		expect(screen.getByTestId('save-status').textContent).toBe('');
	});

	it('shows the server’s refusal in its words and keeps the edit to retry', async () => {
		const server = setup();
		render(Page);
		const list = await outputsList();
		server.failNext(new ApiError(422, 'PATCH', { detail: 'outputs[0]: type mismatch: "steps.plan.output.summary" is a number, not "text"' } as ConstructorParameters<typeof ApiError>[2]), 'workflow');
		await rename(list, 'summary', 'plan_summary');
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('The outputs were not saved. That workflow was not saved: outputs[0]: type mismatch'));
		expect(stored(server)[0].name).toBe('summary');
		await fireEvent.click(screen.getByRole('button', { name: 'Retry' }));
		await saved();
		expect(stored(server).map((o) => [o.name, o.label])).toEqual([['plan_summary', 'Plan summary']]);
	});

	it('shows the server’s missing_output_source warning for an output whose step is gone, and holds the outputs until it is fixed', async () => {
		const server = setup({ ...flow, outputs: [{ name: 'old', label: 'Old', description: '', from: 'steps.gone.answer', type: 'text' }] } as unknown as Workflow);
		render(Page);
		const list = await outputsList();
		expect(within(list).getByTestId('output-warning').textContent).toBe('the workflow output "old" is taken from "steps.gone.answer", which is gone (the workflow has no step "gone"): choose its source again');
		expect(within(list).getByTestId('output-problem').textContent).toBe('Its source no longer exists: choose another.');
		await fireEvent.click(within(list).getByRole('button', { name: 'Edit description of output old' }));
		const box = within(list).getByRole('textbox', { name: 'Output description' });
		await fireEvent.input(box, { target: { value: 'x' } });
		await fireEvent.blur(box);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toBe('The outputs wait for old: Its source no longer exists: choose another.'));
		expect(server.calls).toEqual([]);
		await fireEvent.change(within(list).getByRole('combobox', { name: 'Source of output old' }), { target: { value: 'steps.plan.answer' } });
		await saved();
		expect(stored(server)).toEqual([{ name: 'old', label: 'Old', description: 'x', from: 'steps.plan.answer', type: 'text' }]);
		expect(within(list).queryByTestId('output-warning')).toBeNull();
	});

	it('never offers a for-each body step as a source (IMM-3240)', async () => {
		const items = { name: 'ids', label: 'Ids', type: 'text_list', description: '' };
		const server = workflowStepsServer(
			[step('a', 'Plan', 0, { output_fields: [items] as WorkflowStep['output_fields'] }), step('fe', 'Each', 1, { kind: 'for_each', list_path: 'steps.plan.output.ids' } as Partial<WorkflowStep>), step('x', 'Fix', 2, { parent_step_id: 'fe' } as Partial<WorkflowStep>)],
			[link('l1', 'a', 'fe')],
			[],
			{ workflow: { ...flow, outputs: [] } as unknown as Workflow }
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		render(Page);
		const list = await outputsList();
		await fireEvent.click(within(list).getByRole('button', { name: 'Add an output' }));
		await fireEvent.keyDown(within(list).getByRole('textbox', { name: 'Output name' }), { key: 'Enter' });
		const picker = within(list).getByRole('combobox', { name: 'Source of output output' }) as HTMLSelectElement;
		const values = [...picker.querySelectorAll('option')].map((o) => o.value).filter((v) => v !== '');
		expect(values).toContain('steps.each.output.count');
		expect(values.some((v) => v.startsWith('steps.fix.'))).toBe(false);
		// The fake server refuses one as the server does: outputs read the top scope.
		await expect(server.workflow.patch(flow.id, { outputs: [{ name: 'p', label: 'P', from: 'steps.fix.answer' }] })).rejects.toMatchObject({ status: 422 });
	});

	it('a step renamed takes its outputs’ sources with it, saved after the step; one undo takes back both (IMM-3249)', async () => {
		const server = setup();
		render(Page);
		const list = await outputsList();
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit title: Plan' }));
		const input = screen.getByRole('textbox', { name: 'Step title' });
		await fireEvent.input(input, { target: { value: 'Design' } });
		await fireEvent.keyDown(input, { key: 'Enter' });
		await saved();
		expect(server.calls.map((c) => c[0])).toEqual(['patch', 'workflow']);
		expect(stored(server).map((o) => o.from)).toEqual(['steps.design.output.summary']);
		expect((within(list).getByRole('combobox', { name: 'Source of output summary' }) as HTMLSelectElement).value).toBe('steps.design.output.summary');

		await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
		await saved();
		await waitFor(() => expect(stored(server).map((o) => o.from)).toEqual(['steps.plan.output.summary']));
		expect(server.state().steps.map((st) => st.name)).toEqual(['Plan', 'Ship']);
	});

	it('an output whose step comes back in the same save is sent after the step create (IMM-3249)', async () => {
		const server = setup();
		render(Page);
		const list = await outputsList();
		await fireEvent.click(within(list).getByRole('button', { name: 'Remove output summary' }));
		await waitFor(() => expect(stored(server)).toEqual([]));
		await saved();
		await fireEvent.click(await screen.findByRole('button', { name: 'Delete Plan' }));
		await waitFor(() => expect(server.state().steps.map((st) => st.name)).toEqual(['Ship']));
		await saved();
		// The first undo's create fails, so the second undo saves the step and the outputs together.
		server.failNext(new ApiError(500, 'POST'), 'create');
		await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		const from = server.calls.length;
		await fireEvent.click(screen.getByRole('button', { name: 'Undo' }));
		await saved();
		const kinds = server.calls.slice(from).map((c) => c[0]);
		expect(kinds).toContain('create');
		expect(kinds.lastIndexOf('create')).toBeLessThan(kinds.indexOf('workflow'));
		expect(server.state().steps.map((st) => st.name)).toEqual(['Plan', 'Ship']);
		expect(stored(server).map((o) => [o.name, o.from])).toEqual([['summary', 'steps.plan.output.summary']]);
	});

	it('Export YAML saves the edits first, then downloads the file under the server’s filename', async () => {
		const server = setup();
		const create = vi.fn(() => 'blob:export');
		vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: create, revokeObjectURL: vi.fn() }));
		const downloads: string[] = [];
		vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
			downloads.push(this.download);
		});
		render(Page);
		const list = await outputsList();
		// The PATCH fails once (a 500) so the edit is still waiting, on Retry, when Export is pressed.
		server.failNext(new ApiError(500, 'PATCH'), 'workflow');
		await rename(list, 'summary', 'plan_summary');
		await waitFor(() => expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy());
		await fireEvent.click(screen.getByRole('button', { name: 'Export YAML' }));
		await waitFor(() => expect(downloads).toEqual(['issue_flow.yaml']));
		expect(server.calls.map((c) => c[0])).toEqual(['workflow', 'workflow', 'export']);
		const file = (create.mock.calls as unknown as [Blob][])[0][0];
		expect(JSON.parse(await file.text()).outputs.map((o: { name: string }) => o.name)).toEqual(['plan_summary']);
		expect(screen.queryByTestId('export-error')).toBeNull();
	});

	it('Export YAML does not export while the edits can’t be saved, and says why', async () => {
		const server = setup();
		const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
		render(Page);
		const list = await outputsList();
		await fireEvent.click(within(list).getByRole('button', { name: 'Add an output' }));
		await fireEvent.keyDown(within(list).getByRole('textbox', { name: 'Output name' }), { key: 'Enter' });
		await fireEvent.click(screen.getByRole('button', { name: 'Export YAML' }));
		await waitFor(() => expect(screen.getByTestId('export-error').textContent).toBe("Not exported: this workflow's edits are not saved. The outputs wait for output: Choose where this output is taken from."));
		expect(server.calls.map((c) => c[0])).not.toContain('export');
		expect(click).not.toHaveBeenCalled();
	});

	it('exports a read-only workflow from the notice, saving nothing first (IMM-3247)', async () => {
		// Plan splits to Ship and Check, in no group: read-only.
		const server = workflowStepsServer([step('a', 'Plan', 0), step('b', 'Ship', 1), step('c', 'Check', 2)], [link('l1', 'a', 'b'), link('l2', 'a', 'c')], [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		vi.stubGlobal('URL', Object.assign(URL, { createObjectURL: vi.fn(() => 'blob:export'), revokeObjectURL: vi.fn() }));
		const downloads: string[] = [];
		vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
			downloads.push(this.download);
		});
		render(Page);
		const note = await screen.findByTestId('readonly-notice');
		expect(note.textContent).toContain("“Ship”, “Check” start at once without being exactly one parallel group");
		// The editing toolbar is not shown (IMM-3256: only Search is); Export YAML is, in the notice.
		expect(within(screen.getByTestId('editor-toolbar')).getAllByRole('button').map((b) => b.getAttribute('aria-label'))).toEqual(['Search']);
		await fireEvent.click(within(note).getByRole('button', { name: 'Export YAML' }));
		await waitFor(() => expect(downloads).toEqual(['issue_flow.yaml']));
		expect(server.calls.map((c) => c[0])).toEqual(['export']);
		expect(screen.queryByTestId('export-error')).toBeNull();
	});

	it('links back to the organization’s workflows', async () => {
		setup();
		render(Page);
		await outputsList();
		const back = screen.getByRole('link', { name: 'Back to workflows' });
		expect(back.getAttribute('href')).toBe('/orgs/acme/workflows');
		expect(back.closest('header')?.querySelector('h1')?.textContent).toBe('Issue flow');
	});
});

describe('workflow editor page: yes/no and list-of-objects fields (IMM-3245)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		registry(vi.fn().mockResolvedValue(flow));
		localStorage.clear();
	});

	const done = { name: 'done', label: 'Done', type: 'yes_no' as const, description: '' };
	const issues = { name: 'issues', label: 'Issues', type: 'object_list' as const, description: 'Every open issue', fields: [{ name: 'id', label: 'Id', type: 'number' as const, description: '' }] };
	function setup() {
		const server = workflowStepsServer([step('a', 'Find', 0, { output_fields: [done, issues] })]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		return server;
	}
	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const held = (server: ReturnType<typeof setup>) => server.state().steps[0].output_fields!;
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

	it('loads a workflow with them editable (once read-only), and a save with no edit writes nothing', async () => {
		const server = setup();
		render(Page);
		await screen.findByRole('button', { name: 'Edit field: Done, Yes/no' });
		expect(screen.queryByRole('note')).toBeNull();
		expect(screen.getByRole('button', { name: 'Edit field: Issues, Object list' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Edit description of Issues' }).textContent).toBe('Every open issue');
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
	});

	it('adds a field of the objects and a description, saved with undo and redo, and reloads them', async () => {
		const server = setup();
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Fields of each Issues item: 1 field' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to each Issues item' }));
		const name = await screen.findByRole('textbox', { name: 'Name of a field of each Issues item' });
		await fireEvent.input(name, { target: { value: 'Urgent' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		await fireEvent.change(screen.getByRole('combobox', { name: 'Type of Urgent' }), { target: { value: 'yes_no' } });
		await fireEvent.blur(window);
		await waitFor(() => expect(held(server)[1].fields).toEqual([issues.fields[0], { name: 'urgent', label: 'Urgent', type: 'yes_no', description: '' }]));
		await saved();
		await fireEvent.click(screen.getByRole('button', { name: 'Describe Done' }));
		const box = screen.getByRole('textbox', { name: 'Description of Done' });
		await fireEvent.input(box, { target: { value: 'Whether every issue is closed' } });
		await fireEvent.blur(box);
		await waitFor(() => expect(held(server)[0].description).toBe('Whether every issue is closed'));
		await saved();

		// Undo the description, then the type, then the add (its name with it: one entry); redo them all.
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(held(server)[0].description).toBe(''));
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(held(server)[1].fields!.map((f) => f.type)).toEqual(['number', 'text']));
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(held(server)[1].fields).toEqual(issues.fields));
		for (let i = 0; i < 3; i++) await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(held(server)[0].description).toBe('Whether every issue is closed'));
		await waitFor(() => expect(held(server)[1].fields!.map((f) => [f.name, f.type])).toEqual([['id', 'number'], ['urgent', 'yes_no']]));
		await saved();
		unmount();

		const writes = server.calls.length;
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Fields of each Issues item: 2 fields' }));
		expect((screen.getByRole('combobox', { name: 'Type of Id' }) as HTMLSelectElement).value).toBe('number');
		expect((screen.getByRole('combobox', { name: 'Type of Urgent' }) as HTMLSelectElement).value).toBe('yes_no');
		expect(screen.getByRole('button', { name: 'Edit description of Done' }).textContent).toBe('Whether every issue is closed');
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('pauses saving on a list of objects with no field, in the server’s words, and saves once it has one', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit field: Done, Yes/no' }));
		await fireEvent.keyDown(screen.getByRole('textbox', { name: 'Field name' }), { key: 'Escape' });
		await fireEvent.click(within(screen.getByRole('toolbar', { name: 'Field Done' })).getByRole('button', { name: 'Object field' }));
		await fireEvent.click(within(screen.getByRole('toolbar', { name: 'Field Done' })).getByRole('button', { name: 'Make Done a list' }));
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Output field “Done”: an object needs at least one field.'));
		expect(server.calls).toEqual([]);
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to each Done item' }));
		const name = await screen.findByRole('textbox', { name: 'Name of a field of each Done item' });
		await fireEvent.input(name, { target: { value: 'Step' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		await fireEvent.blur(window);
		await waitFor(() => expect(held(server)[0]).toEqual({ name: 'done', label: 'Done', type: 'object', list: true, description: '', fields: [{ name: 'step', label: 'Step', type: 'text', description: '' }] }));
	});
});

describe('workflow editor page: search (IMM-3256)', () => {
	const declared = { ...flow, inputs: [{ name: 'issue', label: 'Issue', required: true, description: '' }] } as unknown as Workflow;
	const me = { roles: [{ role: 'Contributor', domain: research.id }] } as unknown as Me;

	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(me);
		vi.mocked(listProjects).mockResolvedValue([research]);
		Element.prototype.scrollIntoView = vi.fn();
	});

	/** Plan, Review and Café check on the fake server; its runs are Research's. */
	function setup(steps = [step('a', 'Plan', 0, { prompt: 'Fix {{issue}}' }), step('b', 'Review', 1, { prompt: 'Check the plan' }), step('c', 'Café check', 2)], links = [link('l1', 'a', 'b'), link('l2', 'b', 'c')]) {
		const server = workflowStepsServer(steps, links, [], { workflow: declared });
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		vi.mocked(workflowRunsRegistry).mockReturnValue(server.runs);
		return server;
	}

	const searchButton = async () => within(await screen.findByTestId('editor-toolbar')).getByRole('button', { name: 'Search' });
	const field = () => screen.queryByRole('searchbox', { name: 'Search this workflow' }) as HTMLInputElement | null;
	const count = () => screen.getByTestId('editor-search-count').textContent;
	const marks = () => Object.fromEntries([...document.querySelectorAll<HTMLElement>('[data-step-id]')].map((c) => [c.querySelector('[data-testid="step-card"]')?.textContent?.match(/Plan|Review|Café check/)?.[0], c.dataset.search]));
	/** Types a query and waits out the debounce for the count it should give. */
	async function type(text: string, said: string) {
		await fireEvent.input(field()!, { target: { value: text } });
		await waitFor(() => expect(count()).toBe(said), { timeout: 2000 });
	}

	it('opens from the button left of Undo, under the toolbar and above the inputs, with focus in the field', async () => {
		setup();
		render(Page);
		const button = await searchButton();
		const tools = within(screen.getByTestId('editor-toolbar')).getAllByRole('button');
		expect(tools.indexOf(button)).toBe(tools.findIndex((b) => b.getAttribute('aria-label') === 'Undo') - 1);
		expect(field()).toBeNull();
		await fireEvent.click(button);
		await waitFor(() => expect(document.activeElement).toBe(field()));
		expect(button.getAttribute('aria-expanded')).toBe('true');
		// In the floating panel, after the toolbar and before the inputs.
		const panel = screen.getByTestId('editor-panel');
		const search = screen.getByTestId('editor-search');
		expect(search.parentElement).toBe(panel);
		expect(search.previousElementSibling?.classList.contains('float-tools')).toBe(true);
		// The always-mounted live region follows the search; the inputs come next.
		expect(search.nextElementSibling?.getAttribute('role')).toBe('status');
		expect(search.nextElementSibling?.nextElementSibling?.classList.contains('inputs-panel')).toBe(true);
	});

	it('finds steps, says n of m, and goes round the matches with Enter and Shift+Enter', async () => {
		setup();
		render(Page);
		await fireEvent.click(await searchButton());
		// Plan by its name, Review by its prompt.
		await type('plan', '1 of 2');
		expect(marks()).toEqual({ Plan: 'current', Review: 'match', 'Café check': 'dim' });
		await fireEvent.keyDown(field()!, { key: 'Enter' });
		expect(count()).toBe('2 of 2');
		expect(marks()).toEqual({ Plan: 'match', Review: 'current', 'Café check': 'dim' });
		await fireEvent.keyDown(field()!, { key: 'Enter' });
		expect(count()).toBe('1 of 2');
		await fireEvent.keyDown(field()!, { key: 'Enter', shiftKey: true });
		expect(count()).toBe('2 of 2');
		await waitFor(() => expect(vi.mocked(Element.prototype.scrollIntoView)).toHaveBeenCalled());
		const scrolledTo = vi.mocked(Element.prototype.scrollIntoView).mock.contexts.at(-1) as HTMLElement;
		expect(scrolledTo.dataset.stepId).toBe('b');
	});

	it('matches without accents, and says No matches', async () => {
		setup();
		render(Page);
		await fireEvent.click(await searchButton());
		await type('cafe', '1 of 1');
		expect(marks()['Café check']).toBe('current');
		await type('nothing like it', 'No matches');
	});

	it('clears and closes on the X and on Esc, focus back on the Search button, and nothing stays marked', async () => {
		setup();
		render(Page);
		const button = await searchButton();
		await fireEvent.click(button);
		await type('plan', '1 of 2');
		await fireEvent.click(screen.getByRole('button', { name: 'Clear and close search' }));
		await waitFor(() => expect(document.activeElement).toBe(button));
		expect(button.getAttribute('aria-expanded')).toBe('false');
		expect(document.querySelectorAll('[data-search]')).toHaveLength(0);
		await waitFor(() => expect(field()).toBeNull());

		// Opened again it starts empty; Esc closes it.
		await fireEvent.click(button);
		await waitFor(() => expect(document.activeElement).toBe(field()));
		expect(field()!.value).toBe('');
		await fireEvent.keyDown(field()!, { key: 'Escape' });
		await waitFor(() => expect(document.activeElement).toBe(button));
		await waitFor(() => expect(field()).toBeNull());

		// The button closes it too.
		await fireEvent.click(button);
		await waitFor(() => expect(field()).not.toBeNull());
		await fireEvent.click(button);
		expect(button.getAttribute('aria-expanded')).toBe('false');
	});

	it('opens on Ctrl+F or Cmd+F only while focus is in the editor', async () => {
		setup();
		render(Page);
		const button = await searchButton();
		// Nothing focused: the browser's find.
		(document.activeElement as HTMLElement | null)?.blur();
		const outside = new KeyboardEvent('keydown', { key: 'f', ctrlKey: true, bubbles: true, cancelable: true });
		document.body.dispatchEvent(outside);
		expect(outside.defaultPrevented).toBe(false);
		expect(field()).toBeNull();
		// Focus elsewhere on the page, outside the editor: the browser's find too.
		const other = document.createElement('button');
		document.body.appendChild(other);
		other.focus();
		const elsewhere = new KeyboardEvent('keydown', { key: 'f', metaKey: true, bubbles: true, cancelable: true });
		other.dispatchEvent(elsewhere);
		expect(elsewhere.defaultPrevented).toBe(false);
		expect(field()).toBeNull();
		other.remove();

		// Focus in the editor: Ctrl+F opens the search.
		button.focus();
		const inside = new KeyboardEvent('keydown', { key: 'f', ctrlKey: true, bubbles: true, cancelable: true });
		button.dispatchEvent(inside);
		expect(inside.defaultPrevented).toBe(true);
		await waitFor(() => expect(document.activeElement).toBe(field()));
		// Cmd+F from a card goes back into the open field.
		const card = screen.getByRole('button', { name: 'Edit title: Plan' });
		card.focus();
		await fireEvent.keyDown(card, { key: 'f', metaKey: true });
		expect(document.activeElement).toBe(field());
	});

	it('leaves Ctrl+F to the browser while a dialog is open in the editor', async () => {
		setup();
		render(Page);
		const button = await searchButton();
		button.focus();
		const dialog = document.createElement('div');
		dialog.setAttribute('role', 'dialog');
		screen.getByTestId('workflow-editor-page').appendChild(dialog);
		const blocked = new KeyboardEvent('keydown', { key: 'f', ctrlKey: true, bubbles: true, cancelable: true });
		button.dispatchEvent(blocked);
		expect(blocked.defaultPrevented).toBe(false);
		expect(field()).toBeNull();
		dialog.remove();
		const open = new KeyboardEvent('keydown', { key: 'f', ctrlKey: true, bubbles: true, cancelable: true });
		button.dispatchEvent(open);
		expect(open.defaultPrevented).toBe(true);
	});

	it('works in run mode, keeping each card’s run state', async () => {
		setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
		await fireEvent.input(await within(await screen.findByRole('alertdialog')).findByLabelText(/Issue/), { target: { value: 'IMM-1' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
		await waitFor(() => expect(within(screen.getByTestId('editor-toolbar')).getByRole('button', { name: 'Stop run' })).toBeTruthy());
		await fireEvent.click(await searchButton());
		await type('review', '1 of 1');
		expect(marks()).toEqual({ Plan: 'dim', Review: 'current', 'Café check': 'dim' });
		expect(document.querySelector('.graph')?.hasAttribute('data-run-shown')).toBe(true);
		const cards = screen.getAllByTestId('step-card');
		expect(cards.every((c) => c.dataset.runState !== undefined)).toBe(true);
	});

	it('works on a read-only workflow', async () => {
		// Plan splits to Ship and Check, in no group: read-only.
		setup([step('a', 'Plan', 0), step('b', 'Ship', 1), step('c', 'Check', 2)], [link('l1', 'a', 'b'), link('l2', 'a', 'c')]);
		render(Page);
		await screen.findByTestId('readonly-notice');
		await fireEvent.click(await searchButton());
		await fireEvent.input(field()!, { target: { value: 'ship' } });
		await waitFor(() => expect(count()).toBe('1 of 1'));
	});
});

describe('workflow editor page: conditions on outputs (IMM-3244)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		registry(vi.fn().mockResolvedValue(flow));
		localStorage.clear();
	});

	const YES = '00000000-0000-4000-8000-0000000032a1';
	const NO = '00000000-0000-4000-8000-0000000032a2';
	function setup() {
		const server = workflowStepsServer([
			step('a', 'Review', 0, { answers: [{ id: YES, label: 'Approved', condition: 'When it is fine' }, { id: NO, label: 'Rejected', condition: '' }] } as Partial<WorkflowStep>)
		]);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		return server;
	}
	const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
	const held = (server: ReturnType<typeof setup>) => server.state().steps[0].answers!.map((a) => a.condition);
	const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));

	it('shows a condition under its output, and a save with no edit writes nothing', async () => {
		const server = setup();
		render(Page);
		const line = await screen.findByRole('button', { name: 'Edit when to pick Approved: When it is fine' });
		expect(line.textContent).toBe('if When it is fine');
		expect(screen.getByRole('button', { name: 'Add when to pick Rejected' })).toBeTruthy();
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
	});

	it('edits, adds and clears conditions, saved with undo and redo, and reloads them', async () => {
		const server = setup();
		const { unmount } = render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit when to pick Approved: When it is fine' }));
		let box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		await fireEvent.input(box, { target: { value: 'When it looks good' } });
		await fireEvent.blur(box);
		await waitFor(() => expect(held(server)).toEqual(['When it looks good', '']));
		await saved();
		// The patch sends the answers by id, the changed condition only.
		expect(server.calls.at(-1)).toEqual(['patch', 'a', { answers: [{ id: YES, label: 'Approved', condition: 'When it looks good' }, { id: NO, label: 'Rejected' }] }]);

		await fireEvent.click(screen.getByRole('button', { name: 'Add when to pick Rejected' }));
		box = screen.getByRole('textbox', { name: 'When to pick Rejected' });
		await fireEvent.input(box, { target: { value: 'When it is broken' } });
		await fireEvent.keyDown(box, { key: 'Enter', ctrlKey: true });
		await waitFor(() => expect(held(server)).toEqual(['When it looks good', 'When it is broken']));
		await saved();

		await fireEvent.click(screen.getByRole('button', { name: 'Edit when to pick Approved: When it looks good' }));
		box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		await fireEvent.input(box, { target: { value: '' } });
		await fireEvent.blur(box);
		await waitFor(() => expect(held(server)).toEqual(['', 'When it is broken']));
		await saved();
		expect(screen.queryByRole('button', { name: /^Edit when to pick Approved/ })).toBeNull();

		// Undo the clear, the add and the edit; redo them all.
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(held(server)).toEqual(['When it looks good', 'When it is broken']));
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(held(server)).toEqual(['When it looks good', '']));
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(held(server)).toEqual(['When it is fine', '']));
		expect(screen.getByRole('button', { name: 'Edit when to pick Approved: When it is fine' })).toBeTruthy();
		for (let i = 0; i < 3; i++) await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(held(server)).toEqual(['', 'When it is broken']));
		await saved();
		unmount();

		const writes = server.calls.length;
		render(Page);
		expect((await screen.findByRole('button', { name: 'Edit when to pick Rejected: When it is broken' })).textContent).toBe('if When it is broken');
		expect(screen.getByRole('button', { name: 'Add when to pick Approved' })).toBeTruthy();
		await fireEvent.blur(window);
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls.length).toBe(writes);
	});

	it('pauses saving on a condition the server refuses, in its words, and saves once it is fixed', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Edit when to pick Approved: When it is fine' }));
		let box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		await fireEvent.input(box, { target: { value: 'x'.repeat(1001) } });
		expect(screen.getByRole('alert').textContent).toBe("An answer's condition must be at most 1000 characters.");
		await fireEvent.blur(box);
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain("Output “Approved”: an answer's condition must be at most 1000 characters."));
		expect(server.calls).toEqual([]);
		await fireEvent.click(screen.getByRole('button', { name: /^Edit when to pick Approved/ }));
		box = screen.getByRole('textbox', { name: 'When to pick Approved' });
		await fireEvent.input(box, { target: { value: 'x'.repeat(1000) } });
		await fireEvent.blur(box);
		await fireEvent.blur(window);
		await waitFor(() => expect(held(server)).toEqual(['x'.repeat(1000), '']));
	});
});

describe('workflow editor page: a step type switch left half done (IMM-3261)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		localStorage.clear();
		orgsMock.mockResolvedValue([acme]);
		registry(vi.fn().mockResolvedValue(flow));
	});

	/** Sign off was an approval, retired as Replaced: Sign off; its replacement, a regular step, was never made. */
	function halfDone() {
		const server = workflowStepsServer(
			[
				step('a', 'Plan', 0),
				step('old', 'Replaced: Sign off', 1, { kind: 'approval', prompt: 'Ship?', answers: [{ id: 'cccccccc-0000-4000-8000-000000000001', label: 'Approve', condition: '' }, { id: 'cccccccc-0000-4000-8000-000000000002', label: 'Request changes', condition: '' }] } as Partial<WorkflowStep>),
				step('r', 'Review', 2)
			],
			[link('l1', 'a', 'old'), link('l2', 'old', 'r')]
		);
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		storedSwitches(route.page.params.workflowID).write([
			{ from: 'old', name: 'Sign off', retired: 'Replaced: Sign off', variables: [], ops: [{ op: 'create', stepId: 'new', body: { name: 'Sign off', kind: 'prompt', prompt: 'Ship?' }, fieldNames: [] }] }
		]);
		return server;
	}
	const kinds = (server: ReturnType<typeof halfDone>) => server.state().steps.map((s) => [s.name, s.kind]);

	it('finishes it on load: the replacement made, the links moved, the old step removed, the journal cleared', async () => {
		const server = halfDone();
		render(Page);
		await screen.findByRole('button', { name: 'Edit title: Sign off' });
		expect(kinds(server)).toEqual([['Plan', 'prompt'], ['Sign off', 'prompt'], ['Review', 'prompt']]);
		expect(screen.queryByTestId('switch-notice')).toBeNull();
		expect(storedSwitches(route.page.params.workflowID).read()).toEqual([]);
	});

	it('says so, and writes nothing, when the page can only read the workflow', async () => {
		const server = halfDone();
		groupsMock.mockReturnValue({ list: vi.fn().mockRejectedValue(new ApiError(500, 'GET')), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowGroupsRegistry);
		render(Page);
		expect((await screen.findByTestId('switch-notice')).textContent).toContain('this page can only read the workflow');
		expect(server.calls.length).toBe(0);
		expect(storedSwitches(route.page.params.workflowID).read()).toHaveLength(1);
	});

	it('does not resume when another page holds the claim', async () => {
		const server = halfDone();
		expect(storedSwitches(route.page.params.workflowID).claim!('other-tab', Date.now(), 60_000)).toBe(true);
		render(Page);
		expect(await screen.findByTestId('switch-notice')).toBeTruthy();
		expect(server.calls.length).toBe(0);
		expect(storedSwitches(route.page.params.workflowID).read()).toHaveLength(1);
	});
});
