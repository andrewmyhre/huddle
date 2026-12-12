import { describe, it, expect, vi, beforeEach } from 'vitest';
import { narrow, NARROW_QUERY } from '$lib/narrow.svelte';
import { fireEvent, render, screen, within } from '@testing-library/svelte';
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

describe('workflow editor page: navigator (IMM-3257)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
		localStorage.clear();
		// IMM-3260: Overview is the tab shown when none is kept; these read the Outline.
		localStorage.setItem('huddle.workflowEditor.navTab', 'outline');
		vi.mocked(getMe).mockResolvedValue(null);
	});

	it('shows the outline of the workflow\'s sections below the inputs, and clicking one scrolls the graph to it', async () => {
		setup();
		render(Page);
		const outline = await screen.findByTestId('outline');
		expect(screen.getByTestId('navigator')).toBeTruthy();
		const items = within(outline).getAllByRole('treeitem');
		expect(items.map((i) => i.querySelector('.name')!.textContent)).toEqual(['Gather data', 'Consolidate']);
		const label = document.querySelector<HTMLElement>('[data-section="S2"]')!;
		label.scrollIntoView = vi.fn();
		await fireEvent.click(items[1]);
		expect(label.scrollIntoView).toHaveBeenCalled();
		expect(label.hasAttribute('data-nav-flash')).toBe(true);
	});

	it('is left out on a narrow screen', async () => {
		vi.stubGlobal('matchMedia', (q: string) => ({ matches: q === NARROW_QUERY, addEventListener: () => {}, removeEventListener: () => {} }));
		narrow.current = true;
		try {
			setup();
			render(Page);
			await screen.findAllByTestId('section-band');
			expect(screen.queryByTestId('navigator')).toBeNull();
		} finally {
			narrow.current = false;
			vi.unstubAllGlobals();
		}
	});
});
