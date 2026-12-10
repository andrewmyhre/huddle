import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/svelte';
import Page from './+page.svelte';
import { ApiError, listOrganizations } from '$lib/api';
import { workflowsRegistry, type Workflow, type WorkflowsRegistry } from '$lib/api/workflows';
import { acme } from '$lib/testing/orgFixtures';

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

const orgsMock = vi.mocked(listOrganizations);
const registryMock = vi.mocked(workflowsRegistry);

const flow = { id: '11111111-1111-4111-8111-111111111111', organization_id: acme.id, name: 'Issue flow' } as Workflow;

function registry(get: WorkflowsRegistry['get']) {
	registryMock.mockReturnValue({ get } as WorkflowsRegistry);
}

describe('workflow editor page (IMM-3184)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		orgsMock.mockResolvedValue([acme]);
	});

	it('shows the workflow title above the graph area', async () => {
		registry(vi.fn().mockResolvedValue(flow));
		render(Page);
		expect(await screen.findByRole('heading', { level: 1, name: 'Issue flow' })).toBeTruthy();
		const graph = screen.getByRole('region', { name: 'Workflow graph' });
		expect(graph.dataset.testid).toBe('workflow-graph');
		expect(registryMock).toHaveBeenCalledWith(acme.id);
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
