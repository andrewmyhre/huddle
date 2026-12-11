import { describe, it, expect, vi, beforeEach } from 'vitest';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { ApiError, listOrganizations } from '$lib/api';
import { workflowsRegistry, type Workflow, type WorkflowsRegistry } from '$lib/api/workflows';
import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { workflowLinksRegistry, type WorkflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowGroupsRegistry, type WorkflowGroupsRegistry } from '$lib/api/workflowGroups';
import { acme } from '$lib/testing/orgFixtures';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';

const route = vi.hoisted(() => ({ page: { params: { org: 'acme', workflowID: '11111111-1111-4111-8111-111111111111' } } }));
vi.mock('$app/state', () => route);
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listOrganizations: vi.fn() };
});
vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn() };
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

	it('saves an edit a moment later and says so', async () => {
		const api = graph([step('a', 'Plan', 0)]);
		render(Page);
		await rename('Plan', 'Plan it');
		expect(api.steps.patch).not.toHaveBeenCalled();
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
		await fireEvent.click(screen.getByRole('button', { name: '+ Add step' }));
		await waitFor(() => expect(api.links.set).toHaveBeenCalledWith('new-1', null, 'new-2'), { timeout: 2000 });
		expect(api.steps.create).toHaveBeenCalledTimes(2);
	});

	it('saves at once when the window loses focus', async () => {
		const api = graph([step('a', 'Plan', 0)]);
		render(Page);
		await rename('Plan', 'Plan it');
		await fireEvent.blur(window);
		expect(api.steps.patch).toHaveBeenCalledWith('a', { name: 'Plan it' });
	});

	it('shows a failed save with Retry', async () => {
		const api = graph([step('a', 'Plan', 0)]);
		api.steps.patch.mockRejectedValueOnce(new ApiError(409, 'PATCH'));
		render(Page);
		await rename('Plan', 'Plan it');
		await fireEvent.blur(window);
		const status = await screen.findByTestId('save-status');
		await waitFor(() => expect(status.textContent).toContain('A step with that name already exists in this workflow.'));
		await fireEvent.click(within(status).getByRole('button', { name: 'Retry' }));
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
		expect(within(note).getByRole('link', { name: 'open it in the classic editor.' }).getAttribute('href')).toBe(`/orgs/acme/workflows/${flow.id}`);
		expect(stepTitles()).toHaveLength(2);
		expect(screen.queryByRole('textbox')).toBeNull();
		await fireEvent.blur(window);
		expect(screen.queryByTestId('save-status')).toBeNull();
		expect(api.steps.patch).not.toHaveBeenCalled();
	});

	it('shows a graph it cannot draw read-only, pointing to the classic editor, with nothing to edit', async () => {
		const fields = [{ name: 'summary', label: 'Summary', type: 'text' as const, description: '' }];
		const api = graph([step('a', 'Plan', 0, { output_fields: fields }), step('b', 'Build', 1), step('c', 'Check', 2)], [link('l1', 'a', 'b'), link('l2', 'a', 'c')]);
		render(Page);
		const note = await screen.findByRole('note');
		expect(note.textContent).toContain("This workflow has parts the new editor can't show yet.");
		expect(within(note).getByRole('link', { name: 'Open it in the classic editor.' }).getAttribute('href')).toBe(`/orgs/acme/workflows/${flow.id}`);
		expect(stepTitles()).toHaveLength(3);
		expect(stepTitles()[0]).toContain('Plan');
		expect(stepTitles()[0]).toContain('Summary');
		// No way in to edit: no buttons in the graph at all (titles, prompts, outputs, actions, ghosts, Add step).
		const list = screen.getByRole('list', { name: 'Workflow steps' });
		expect(within(list).queryAllByRole('button')).toEqual([]);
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
		await fireEvent.click(screen.getByRole('button', { name: 'Add an outcome to Plan' }));
		const name = await screen.findByRole('textbox', { name: 'Outcome name' });
		await fireEvent.input(name, { target: { value: 'Rejected' } });
		await fireEvent.keyDown(name, { key: 'Enter' });
		await fireEvent.click(screen.getByRole('button', { name: 'Add a field to outcome Rejected' }));
		const fieldName = await screen.findByRole('textbox', { name: 'Field name' });
		await fireEvent.input(fieldName, { target: { value: 'Reason' } });
		await fireEvent.keyDown(fieldName, { key: 'Enter' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		// Answers first, then the fields naming them.
		expect(server.calls.map((c) => [c[0], Object.keys(c[2] as object)])).toEqual([
			['patch', ['answers']],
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
		await screen.findByRole('button', { name: 'Edit outcome: Done' });
		expect(screen.queryByRole('note')).toBeNull();
		const rejected = screen.getByRole('group', { name: 'Outcome Rejected' });
		expect(within(rejected).getByRole('button', { name: 'Edit field: Reason, Text' })).toBeTruthy();
		const done = screen.getByRole('group', { name: 'Outcome Done' });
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
		const outcome = await screen.findByRole('group', { name: 'Outcome Done' });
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
		await fireEvent.click(screen.getByRole('button', { name: 'Add an outcome to Plan' }));
		const name = await screen.findByRole('textbox', { name: 'Outcome name' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Name every outcome to save.'));
		expect(server.calls).toEqual([]);
		await fireEvent.keyDown(name, { key: 'Escape' });
		await fireEvent.blur(window);
		await waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
		expect(server.calls).toEqual([]);
		expect(screen.queryByRole('button', { name: 'Edit outcome: Done' })).toBeNull();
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
			await fireEvent.pointerMove(window, { clientX: 230, clientY: 250, pointerType: 'mouse' });
			await fireEvent.pointerUp(window, { clientX: 230, clientY: 250, pointerType: 'mouse' });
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
			expect(group.textContent).toContain('Continue when all succeed');
			expect(screen.queryByRole('note')).toBeNull();
			expect(screen.queryByRole('button', { name: 'Edit title: Join: Group 1' })).toBeNull();
		} finally {
			rect.mockRestore();
		}
	});

	it('shows a workflow with a grouped step read-only', async () => {
		graph([step('a', 'Plan', 0), step('b', 'Build', 1, { group_id: 'g1' })], [link('l1', 'a', 'b')]);
		render(Page);
		expect((await screen.findByRole('note')).textContent).toContain("can't show yet");
		expect(screen.queryByRole('button', { name: 'Edit title: Plan' })).toBeNull();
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
		// Waiting to save: leaving asks (and starts the save).
		await rename('Plan', 'Plan it');
		expect(leave()).toBe(true);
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
		await waitFor(() => expect(within(screen.getByTestId('save-status')).getByRole('button', { name: 'Retry' })).toBeTruthy());
		expect(leave()).toBe(true);
	});
});
