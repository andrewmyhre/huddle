import { describe, it, expect, vi, beforeEach } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { getMe, listOrganizations, listProjects, type Me } from '$lib/api';
import { workflowRunsRegistry } from '$lib/api/workflowRuns';
import { workflowsRegistry, type Workflow } from '$lib/api/workflows';
import { workflowStepsRegistry, type WorkflowStep } from '$lib/api/workflowSteps';
import { workflowLinksRegistry, type WorkflowStepLink } from '$lib/api/workflowLinks';
import { workflowGroupsRegistry } from '$lib/api/workflowGroups';
import { acme, research } from '$lib/testing/orgFixtures';
import { workflowStepsServer } from '$lib/testing/workflowStepsServer';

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

const flow = { id: '11111111-1111-4111-8111-111111111111', organization_id: acme.id, name: 'Issue flow' } as Workflow;

function step(id: string, name: string, position: number): WorkflowStep {
	return { id, name, prompt: '', position, kind: 'prompt', answers: [], output_fields: [] } as unknown as WorkflowStep;
}
function link(id: string, from: string, to: string | null): WorkflowStepLink {
	return { id, from_step_id: from, to_step_id: to, answer_id: null } as WorkflowStepLink;
}

const stored = (server: ReturnType<typeof setup>) => (server.state().workflow?.sections ?? []).map((s) => [s.name, s.color, s.first_step_id]);
const writes = (server: ReturnType<typeof setup>, kind: string) => server.calls.filter((c) => c[0] === kind);
const saved = () => waitFor(() => expect(screen.getByTestId('save-status').textContent).toContain('Saved'));
const tools = () => within(screen.getByRole('group', { name: 'Editor' }));
const names = () => screen.getAllByTestId('section-label').map((l) => l.textContent?.trim());
const bandNames = () => screen.queryAllByTestId('section-label').map((l) => l.textContent?.trim());

/** Plan, Gather, Ship, Check in a line; Plan starts "Gather data" (teal) and Ship starts "Consolidate" (amber). */
const sectioned = {
	...flow,
	sections: [
		{ id: 'S1', name: 'Gather data', color: 'teal', first_step_id: 'a' },
		{ id: 'S2', name: 'Consolidate', color: 'amber', first_step_id: 'c' }
	]
} as unknown as Workflow;

function setup(workflow: Workflow = sectioned) {
	const server = workflowStepsServer(
		[step('a', 'Plan', 0), step('b', 'Gather', 1), step('c', 'Ship', 2), step('d', 'Check', 3)],
		[link('l1', 'a', 'b'), link('l2', 'b', 'c'), link('l3', 'c', 'd')],
		[],
		{ workflow }
	);
	stepsMock.mockReturnValue(server.steps);
	linksMock.mockReturnValue(server.links);
	groupsMock.mockReturnValue(server.groups);
	registryMock.mockReturnValue(server.workflow);
	vi.mocked(workflowRunsRegistry).mockReturnValue(server.runs);
	return server;
}

async function menuOf(title: string) {
	await fireEvent.click(screen.getByRole('button', { name: `More actions for ${title}` }));
	return screen.getByRole('menu', { name: 'More actions' });
}

describe('workflow editor page: sections (IMM-3259)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(null);
	});

	it('draws a band for each section from the workflow, and a save with no edit writes nothing', async () => {
		const server = setup();
		render(Page);
		await screen.findAllByTestId('section-band');
		expect(screen.getAllByTestId('section-band').map((b) => b.dataset.color)).toEqual(['teal', 'amber']);
		expect(names()).toEqual(['Gather data', 'Consolidate']);
		// Naming a section what it is called already is no edit.
		await fireEvent.click(within(screen.getByTestId('workflow-graph')).getByText('Gather data'));
		const box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await new Promise((r) => setTimeout(r, 50));
		expect(server.calls).toEqual([]);
		expect(tools().getByRole('button', { name: 'Undo' }).hasAttribute('disabled')).toBe(true);
	});

	it('shows no section label or band with no sections, and adding one at the first step names it "Section 1"', async () => {
		const server = setup(flow);
		render(Page);
		await screen.findByRole('button', { name: 'Add a section with a new step' });
		expect(screen.queryAllByTestId('section-band')).toHaveLength(0);
		expect(screen.queryAllByTestId('section-label')).toHaveLength(0);
		expect(screen.queryByRole('button', { name: 'Name this section' })).toBeNull();
		await fireEvent.click(within(await menuOf('Plan')).getByRole('menuitem', { name: 'New section here' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		await waitFor(() => expect(stored(server)).toEqual([['Section 1', 'blue', 'a']]));
		await saved();
		// A second one counts the sections shown.
		await fireEvent.click(within(await menuOf('Ship')).getByRole('menuitem', { name: 'New section here' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		await waitFor(() => expect(stored(server).map((x) => x[0])).toEqual(['Section 1', 'Section 2']));
	});

	it('shows the rows above the first section as an initial section once any exists; naming it makes it real and its label stays when another is added', async () => {
		const server = setup(flow);
		render(Page);
		await screen.findByRole('button', { name: 'Add a section with a new step' });
		await fireEvent.click(within(await menuOf('Ship')).getByRole('menuitem', { name: 'New section here' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		await waitFor(() => expect(stored(server)).toEqual([['Section 2', 'blue', 'c']]));
		await saved();
		// The initial section above it is shown with its own label.
		expect(bandNames()).toEqual(['Section 1', 'Section 2']);
		expect(screen.getAllByTestId('section-band')).toHaveLength(2);
		await fireEvent.click(within(screen.getByTestId('workflow-graph')).getByText('Section 1'));
		const box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Intro' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await waitFor(() => expect(stored(server)).toEqual([['Intro', 'gray', 'a'], ['Section 2', 'blue', 'c']]));
		await saved();
		// Its label stays, and is still editable, with another section added.
		await fireEvent.click(within(await menuOf('Check')).getByRole('menuitem', { name: 'New section here' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		await waitFor(() => expect(stored(server).map((x) => x[0])).toEqual(['Intro', 'Section 2', 'Section 3']));
		expect(bandNames()).toEqual(['Intro', 'Section 2', 'Section 3']);
	});

	it('names the next section "Section 2" after the initial one is named and a section is added', async () => {
		const server = setup(flow);
		render(Page);
		await screen.findByRole('button', { name: 'Add a section with a new step' });
		// One section over every row: the initial one, named.
		await fireEvent.click(within(await menuOf('Plan')).getByRole('menuitem', { name: 'New section here' }));
		const box = await screen.findByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Intro' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await waitFor(() => expect(stored(server)).toEqual([['Intro', 'blue', 'a']]));
		await saved();
		await fireEvent.click(within(await menuOf('Ship')).getByRole('menuitem', { name: 'New section here' }));
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		await waitFor(() => expect(stored(server).map((x) => x[0])).toEqual(['Intro', 'Section 2']));
		expect(bandNames()).toEqual(['Intro', 'Section 2']);
	});

	it('renames in place and saves through the workflow PATCH; undo and redo each go back and forth and save', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click((await screen.findAllByText('Gather data'))[0]);
		const box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Collect' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await waitFor(() => expect(stored(server)[0]).toEqual(['Collect', 'teal', 'a']));
		expect(writes(server, 'workflow')).toEqual([['workflow', { sections: [{ id: 'S1', name: 'Collect', color: 'teal', first_step_id: 'a' }, { id: 'S2', name: 'Consolidate', color: 'amber', first_step_id: 'c' }] }]]);
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(stored(server)[0][0]).toBe('Gather data'));
		expect(bandNames()[0]).toBe('Gather data');
		await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
		await waitFor(() => expect(stored(server)[0][0]).toBe('Collect'));
		expect(tools().getByRole('button', { name: 'Redo' }).hasAttribute('disabled')).toBe(true);
	});

	it('recolours from the palette with the keyboard, one undo entry', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Colour of section Gather data: Teal' }));
		const radios = within(await screen.findByRole('radiogroup', { name: 'Colour of section Gather data' })).getAllByRole('radio');
		await fireEvent.keyDown(radios[7], { key: 'ArrowLeft' });
		expect(document.activeElement).toBe(radios[6]);
		await fireEvent.click(radios[6]);
		await waitFor(() => expect(stored(server)[0]).toEqual(['Gather data', 'purple', 'a']));
		expect(screen.getAllByTestId('section-band')[0].dataset.color).toBe('purple');
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(stored(server)[0][1]).toBe('teal'));
		expect(tools().getByRole('button', { name: 'Undo' }).hasAttribute('disabled')).toBe(true);
	});

	it('adds a section at a step from its menu with the next name and colour, and a reload shows it', async () => {
		const server = setup();
		const { unmount } = render(Page);
		await screen.findAllByTestId('section-band');
		await fireEvent.click(within(await menuOf('Check')).getByRole('menuitem', { name: 'New section here' }));
		// Its name opens for editing; Enter keeps the default.
		await fireEvent.keyDown(await screen.findByRole('textbox', { name: 'Section name' }), { key: 'Enter' });
		await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'c'], ['Section 3', 'red', 'd']]));
		await saved();
		unmount();
		render(Page);
		await screen.findAllByTestId('section-band');
		expect(names()).toEqual(['Gather data', 'Consolidate', 'Section 3']);
	});

	it('adds a section with a new step from "+ Section" at the end, in one undo entry', async () => {
		const server = setup();
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: 'Add a section with a new step' }));
		await waitFor(() => expect(server.state().steps).toHaveLength(5));
		await waitFor(() => expect(stored(server)).toHaveLength(3));
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(server.state().steps).toHaveLength(4));
		await waitFor(() => expect(stored(server)).toHaveLength(2));
	});

	it('moves a boundary from a step menu, and deletes a section into the one above', async () => {
		const server = setup();
		render(Page);
		await screen.findAllByTestId('section-band');
		await fireEvent.click(within(await menuOf('Check')).getByRole('menuitem', { name: 'Start “Consolidate” here' }));
		await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'd']]));
		await saved();
		await fireEvent.click(screen.getByRole('button', { name: 'Colour of section Consolidate: Amber' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete section' }));
		await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 'a']]));
		expect(bandNames()).toEqual(['Gather data']);
		await saved();
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(stored(server)).toHaveLength(2));
		expect(bandNames()).toEqual(['Gather data', 'Consolidate']);
	});

	it('follows the server when a first step is deleted: the section moves to the next step, or is dropped with none', async () => {
		const server = setup();
		render(Page);
		await screen.findAllByTestId('section-band');
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
		await waitFor(() => expect(server.state().steps.map((s) => s.id)).toEqual(['b', 'c', 'd']));
		await saved();
		// The server moved "Gather data" to Gather; the page wrote no sections of its own.
		expect(stored(server)).toEqual([['Gather data', 'teal', 'b'], ['Consolidate', 'amber', 'c']]);
		expect(writes(server, 'workflow')).toEqual([]);
		expect(bandNames()).toEqual(['Gather data', 'Consolidate']);
		// Consolidate's step goes: the next step (Check) takes it.
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Ship' }));
		await waitFor(() => expect(server.state().steps.map((s) => s.id)).toEqual(['b', 'd']));
		await saved();
		expect(stored(server)).toEqual([['Gather data', 'teal', 'b'], ['Consolidate', 'amber', 'd']]);
		// Check is the last step: with no step after it the section is dropped.
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Check' }));
		await waitFor(() => expect(server.state().steps.map((s) => s.id)).toEqual(['b']));
		await saved();
		expect(stored(server)).toEqual([['Gather data', 'teal', 'b']]);
		expect(bandNames()).toEqual(['Gather data']);
		expect(writes(server, 'workflow')).toEqual([]);
	});

	it('takes the server\'s sections over the local rule when it moved one differently', async () => {
		// Two sections start at adjacent steps b and c; deleting b would move S1 onto c, which starts one: dropped.
		const server = setup({ ...flow, sections: [{ id: 'S1', name: 'One', color: 'blue', first_step_id: 'b' }, { id: 'S2', name: 'Two', color: 'red', first_step_id: 'c' }] } as unknown as Workflow);
		render(Page);
		await screen.findAllByTestId('section-band');
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Gather' }));
		await waitFor(() => expect(server.state().steps).toHaveLength(3));
		await saved();
		expect(stored(server)).toEqual([['Two', 'red', 'c']]);
		// Two now starts after Plan: the rows above it are shown as the initial section.
		expect(bandNames()).toEqual(['Section 1', 'Two']);
	});

	/** Holds the page's read of the workflow (after its step writes) until `release`, so a test can edit while a save awaits. */
	function holdReads(server: ReturnType<typeof setup>) {
		let release!: () => void;
		const gate = new Promise<void>((r) => (release = r));
		const get = server.workflow.get.bind(server.workflow);
		// Armed by `hold()`, once the page has loaded.
		let held = false;
		const spy = vi.spyOn(server.workflow, 'get').mockImplementation(async (...args: Parameters<typeof get>) => {
			if (held) await gate;
			return get(...args);
		});
		return { release, spy, hold: () => { held = true; spy.mockClear(); } };
	}

	it('keeps the server\'s move and the person\'s rename when a first step is deleted and a section renamed in one save, an edit landing while it awaits', async () => {
		const server = setup();
		const { release, spy, hold } = holdReads(server);
		render(Page);
		await screen.findAllByTestId('section-band');
		hold();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
		await waitFor(() => expect(spy).toHaveBeenCalled());
		// The save is awaiting the read-back: rename the section that moves, then another.
		await fireEvent.click(within(screen.getByTestId('workflow-graph')).getByText('Gather data'));
		let box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Collect' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		await fireEvent.click(within(screen.getByTestId('workflow-graph')).getByText('Consolidate'));
		box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Wrap up' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		release();
		await waitFor(() => expect(stored(server)).toEqual([['Collect', 'teal', 'b'], ['Wrap up', 'amber', 'c']]));
		await saved();
		expect(server.state().steps.map((x) => x.id)).toEqual(['b', 'c', 'd']);
		expect(bandNames()).toEqual(['Collect', 'Wrap up']);
		// Every write to the sections kept the server's move (b), never a section at the deleted step.
		for (const [, body] of writes(server, 'workflow')) expect((body as { sections: { first_step_id: string }[] }).sections.map((x) => x.first_step_id)).not.toContain('a');
	});

	it('respects the server\'s drop of a section when a rename is saved in the same go', async () => {
		const server = setup({ ...flow, sections: [{ id: 'S1', name: 'One', color: 'blue', first_step_id: 'b' }, { id: 'S2', name: 'Two', color: 'red', first_step_id: 'c' }] } as unknown as Workflow);
		const { release, spy, hold } = holdReads(server);
		render(Page);
		await screen.findAllByTestId('section-band');
		hold();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Gather' }));
		await waitFor(() => expect(spy).toHaveBeenCalled());
		await fireEvent.click(within(screen.getByTestId('workflow-graph')).getByText('Two'));
		const box = screen.getByRole('textbox', { name: 'Section name' });
		await fireEvent.input(box, { target: { value: 'Second' } });
		await fireEvent.keyDown(box, { key: 'Enter' });
		release();
		await waitFor(() => expect(stored(server)).toEqual([['Second', 'red', 'c']]));
		await saved();
		expect(server.state().steps).toHaveLength(3);
		expect(bandNames()).toEqual(['Section 1', 'Second']);
	});

	it('undoes a step delete after a save in which the server moved a section, putting it back at the restored step', async () => {
		const server = setup();
		render(Page);
		await screen.findAllByTestId('section-band');
		await fireEvent.click(screen.getByRole('button', { name: 'Delete Plan' }));
		await waitFor(() => expect(server.state().steps.map((x) => x.id)).toEqual(['b', 'c', 'd']));
		await saved();
		expect(stored(server)[0]).toEqual(['Gather data', 'teal', 'b']);
		await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
		await waitFor(() => expect(server.state().steps).toHaveLength(4));
		await saved();
		const plan = server.state().steps.find((x) => x.name === 'Plan')!;
		expect(stored(server)).toEqual([['Gather data', 'teal', plan.id], ['Consolidate', 'amber', 'c']]);
		expect(bandNames()).toEqual(['Gather data', 'Consolidate']);
		expect(tools().getByRole('button', { name: 'Undo' }).hasAttribute('disabled')).toBe(true);
	});

	it('shows the bands read-only with no editing (a workflow the editor cannot build)', async () => {
		// Plan splits to Ship and Check, in no group: read-only.
		const server = workflowStepsServer([step('a', 'Plan', 0), step('b', 'Ship', 1), step('c', 'Check', 2)], [link('l1', 'a', 'b'), link('l2', 'a', 'c')], [], {
			workflow: { ...flow, sections: [{ id: 'S1', name: 'Gather data', color: 'teal', first_step_id: 'a' }] } as unknown as Workflow
		});
		stepsMock.mockReturnValue(server.steps);
		linksMock.mockReturnValue(server.links);
		groupsMock.mockReturnValue(server.groups);
		registryMock.mockReturnValue(server.workflow);
		render(Page);
		await screen.findByTestId('readonly-notice');
		expect(bandNames()).toEqual(['Gather data']);
		expect(screen.queryByRole('button', { name: /^Colour of section/ })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Name this section' })).toBeNull();
		expect(server.calls).toEqual([]);
	});

	describe('in run mode', () => {
		const me = { roles: [{ role: 'Contributor', domain: research.id }] } as unknown as Me;

		it('shows the bands, with no editing', async () => {
			vi.mocked(getMe).mockResolvedValue(me);
			vi.mocked(listProjects).mockResolvedValue([research]);
			const server = setup();
			render(Page);
			await screen.findAllByTestId('section-band');
			await fireEvent.click(await screen.findByRole('button', { name: 'Run workflow' }));
			await fireEvent.click(screen.getByRole('button', { name: 'Start run' }));
			await waitFor(() => expect(tools().getByRole('button', { name: 'Stop run' })).toBeTruthy());
			expect(bandNames()).toEqual(['Gather data', 'Consolidate']);
			expect(screen.queryByRole('button', { name: /^Colour of section/ })).toBeNull();
			expect(screen.queryByRole('button', { name: 'Rename this section' })).toBeNull();
			expect(screen.queryByRole('button', { name: 'Add a section with a new step' })).toBeNull();
			expect(writes(server, 'workflow')).toEqual([]);
			cleanup();
		});
	});
});

describe('workflow editor page: moving steps between sections (IMM-3277)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		vi.mocked(getMe).mockResolvedValue(null);
	});

	/** jsdom lays nothing out: Plan, Gather, Ship, Check are 200 by 100 boxes 150 apart; each section's label ends at `labels[id]`. */
	function layout(labels: Record<string, number>) {
		const top: Record<string, number> = { a: 0, b: 150, c: 300, d: 450 };
		return vi.spyOn(Element.prototype, 'getBoundingClientRect').mockImplementation(function (this: Element) {
			const el = this as HTMLElement;
			const section = el.dataset.bandLabel;
			const id = el.dataset.stepId ?? el.querySelector<HTMLElement>('[data-step-id]')?.dataset.stepId;
			const y = section !== undefined ? (labels[section] ?? 0) - 30 : id !== undefined && !el.matches('ol') ? (top[id] ?? 0) : 0;
			const [w, h] = el.matches('ol') ? [400, 800] : section !== undefined ? [100, 30] : [200, 100];
			return { left: 0, top: y, right: w, bottom: y + h, width: w, height: h, x: 0, y, toJSON: () => ({}) } as DOMRect;
		});
	}

	async function drag(title: string, from: number, to: { x: number; y: number }) {
		const grip = screen.getByRole('button', { name: `Drag ${title} to group or move it` });
		await fireEvent.pointerDown(grip, { clientX: 100, clientY: from, pointerType: 'mouse', button: 0 });
		await fireEvent.pointerMove(window, { clientX: to.x, clientY: to.y, buttons: 1, pointerType: 'mouse' });
		await fireEvent.pointerUp(window, { clientX: to.x, clientY: to.y, buttons: 1, pointerType: 'mouse' });
		await new Promise((r) => setTimeout(r, 0));
	}

	const order = (server: ReturnType<typeof setup>) => server.state().steps.map((s) => s.id).join('');

	it('drops a step below a section\'s label into that section, and above the label into the one above, with the band showing which', async () => {
		const server = setup();
		const rect = layout({ S1: 30, S2: 285 });
		try {
			render(Page);
			await screen.findAllByTestId('section-band');
			// Gather (b) goes below Consolidate's label, ahead of Ship: it starts Consolidate, though the order is the same.
			await drag('Gather', 200, { x: 100, y: 290 });
			await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'b']]));
			expect(order(server)).toBe('abcd');
			await saved();
			// Check (d) goes in the gap above Ship, above the label: with no label to be below, it joins the section above (the
			// row before it, Gather, now in Consolidate), and Consolidate still starts at Gather.
			await drag('Check', 500, { x: 100, y: 265 });
			await waitFor(() => expect(order(server)).toBe('abdc'));
			await saved();
			expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'b']]);
		} finally {
			rect.mockRestore();
		}
	});

	it('drops a section\'s first row into the end of the section above from its own place, and undo restores it', async () => {
		// Sections A (Plan) and B (Gather, Ship, Check): Gather, B's first row, goes into the gap just above itself.
		const workflow = { ...flow, sections: [{ id: 'S1', name: 'A', color: 'teal', first_step_id: 'a' }, { id: 'S2', name: 'B', color: 'amber', first_step_id: 'b' }] } as unknown as Workflow;
		const server = setup(workflow);
		const rect = layout({ S1: 30, S2: 135 });
		try {
			render(Page);
			await screen.findAllByTestId('section-band');
			await drag('Gather', 200, { x: 100, y: 120 });
			await waitFor(() => expect(stored(server)).toEqual([['A', 'teal', 'a'], ['B', 'amber', 'c']]));
			expect(order(server)).toBe('abcd');
			await saved();
			await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
			await waitFor(() => expect(stored(server)).toEqual([['A', 'teal', 'a'], ['B', 'amber', 'b']]));
			expect(order(server)).toBe('abcd');
		} finally {
			rect.mockRestore();
		}
	});

	it('moves a section\'s first step away: its next row starts it; and a sole step leaving removes the section, the step staying where it is dropped', async () => {
		const workflow = { ...flow, sections: [{ id: 'S1', name: 'Gather data', color: 'teal', first_step_id: 'a' }, { id: 'S2', name: 'Consolidate', color: 'amber', first_step_id: 'c' }, { id: 'S3', name: 'Wrap up', color: 'pink', first_step_id: 'd' }] } as unknown as Workflow;
		const server = setup(workflow);
		const rect = layout({ S1: 30, S2: 285, S3: 435 });
		try {
			render(Page);
			await screen.findAllByTestId('section-band');
			// Wrap up holds only Check: dropped into a group beside Plan, Wrap up goes.
			await drag('Check', 500, { x: 230, y: 50 });
			// (Gather data now starts at the group's hidden start step, s1, the entry of its first row.)
			await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 's1'], ['Consolidate', 'amber', 'c']]));
			await saved();
			expect(bandNames()).toEqual(['Gather data', 'Consolidate']);
			// Dragged out to the end: it joins the last section, and Wrap up does not come back.
			await drag('Check', 50, { x: 100, y: 790 });
			await waitFor(() => expect(screen.queryByRole('listitem', { name: /Parallel group/ })).toBeNull());
			await saved();
			expect(order(server)).toBe('abcd');
			expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'c']]);
			expect(bandNames()).toEqual(['Gather data', 'Consolidate']);
			// Ship (c) starts Consolidate and goes up above Gather: Check (d) is Consolidate's next row.
			await drag('Ship', 350, { x: 100, y: 140 });
			await waitFor(() => expect(order(server)).toBe('acbd'));
			await saved();
			expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'd']]);
		} finally {
			rect.mockRestore();
		}
	});

	it('undoes and redoes a move with its rows and its sections together', async () => {
		const server = setup();
		const rect = layout({ S1: 30, S2: 285 });
		try {
			render(Page);
			await screen.findAllByTestId('section-band');
			await drag('Ship', 350, { x: 100, y: 140 });
			await waitFor(() => expect(order(server)).toBe('acbd'));
			await saved();
			expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'd']]);
			await fireEvent.click(tools().getByRole('button', { name: 'Undo' }));
			await waitFor(() => expect(order(server)).toBe('abcd'));
			await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'c']]));
			await fireEvent.click(tools().getByRole('button', { name: 'Redo' }));
			await waitFor(() => expect(order(server)).toBe('acbd'));
			await waitFor(() => expect(stored(server)).toEqual([['Gather data', 'teal', 'a'], ['Consolidate', 'amber', 'd']]));
		} finally {
			rect.mockRestore();
		}
	});
});
