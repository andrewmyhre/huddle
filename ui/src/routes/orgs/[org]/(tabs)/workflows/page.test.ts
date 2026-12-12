import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { workflowsRegistry, type Workflow, type WorkflowsRegistry } from '$lib/api/workflows';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab, user, other } from '$lib/testing/orgFixtures';

vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn() };
});

const registryMock = vi.mocked(workflowsRegistry);
Element.prototype.scrollIntoView = vi.fn();

const flow: Workflow = {
	id: '11111111-1111-4111-8111-111111111111',
	organization_id: acme.id,
	name: 'Issue flow',
	description: 'code, review, ship',
	inputs: [],
	outputs: [],
	sections: [],
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-12-01T00:00:00Z',
	updated_at: '2026-12-01T00:00:00Z'
};

function stub(): WorkflowsRegistry {
	const reg = { list: vi.fn(async () => [flow]) } as unknown as WorkflowsRegistry;
	registryMock.mockReturnValue(reg);
	return reg;
}

beforeEach(() => vi.clearAllMocks());

const workflowManager = user([{ role: 'Workflow Manager', domain: `org:${acme.id}` }]);
const orgManager = user([{ role: 'Organization Manager', domain: `org:${acme.id}` }]);

describe('organization Workflows tab (IMM-2028)', () => {
	it.each([
		['a Workflow Manager', workflowManager],
		['an Organization Owner', acmeOwner]
	])('lists the organization’s workflows for %s, over the organization’s routes, with the controls', async (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		const list = await screen.findByRole('list', { name: 'Workflows' });
		expect(registryMock).toHaveBeenCalledWith(acme.id);
		expect(reg.list).toHaveBeenCalled();
		const link = within(list).getByRole('link', { name: 'Issue flow' });
		expect(link.getAttribute('href')).toBe(`/orgs/acme/workflows/${flow.id}/editor`);
		expect(screen.getByRole('button', { name: 'Add a workflow' })).toBeTruthy();
		expect(within(list).getByRole('button', { name: /Delete/ })).toBeTruthy();
		expect(within(list).getByRole('button', { name: /Edit/ })).toBeTruthy();
	});

	it.each([
		['an Organization Manager', orgManager],
		['an Organization Admin', acmeAdmin]
	])('lists them for %s, who read but do not write, with no controls', async (_n, me) => {
		stub();
		renderTab(Page, { me });
		const list = await screen.findByRole('list', { name: 'Workflows' });
		expect(within(list).getByRole('link', { name: 'Issue flow' })).toBeTruthy();
		expect(screen.queryByRole('button')).toBeNull();
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['a Workflow Manager of another organization', user([{ role: 'Workflow Manager', domain: `org:${other.id}` }])],
		['nobody signed in', null]
	])('says what it needs, and loads nothing, for %s', (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		expect(screen.getByRole('alert').textContent).toContain('needs a Workflow Manager');
		expect(screen.queryByRole('list', { name: 'Workflows' })).toBeNull();
		expect(reg.list).not.toHaveBeenCalled();
	});
});
