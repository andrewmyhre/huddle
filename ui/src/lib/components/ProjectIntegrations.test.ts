import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectIntegrations from './ProjectIntegrations.svelte';
import { ApiError } from '$lib/api';
import {
	linkIntegrationResource,
	listIntegrationCandidates,
	listProjectIntegrations,
	unlinkIntegrationResource,
	type ProjectIntegrationLink
} from '$lib/api/integrations';

vi.mock('$lib/api/integrations', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listProjectIntegrations: vi.fn(), listIntegrationCandidates: vi.fn(), linkIntegrationResource: vi.fn(), unlinkIntegrationResource: vi.fn() };
});

const listMock = vi.mocked(listProjectIntegrations);
const candMock = vi.mocked(listIntegrationCandidates);
const linkMock = vi.mocked(linkIntegrationResource);
const unlinkMock = vi.mocked(unlinkIntegrationResource);

const PROJECT = '44444444-4444-4444-8444-444444444444';
const slack = { kind: 'slack', name: 'Slack', description: '' };
const link = (over: Partial<ProjectIntegrationLink> = {}): ProjectIntegrationLink => ({
	id: '22222222-2222-4222-8222-222222222222',
	kind: 'slack',
	resource_kind: 'channel',
	resource_id: 'C1',
	resource_label: '#general',
	created_by: 'u-1',
	created_at: '2026-12-01T00:00:00Z',
	...over
});

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue({ links: [], linkable: [slack] });
	candMock.mockResolvedValue([
		{ resource_kind: 'channel', resource_id: 'C1', resource_label: '#general', linked: false },
		{ resource_kind: 'channel', resource_id: 'C2', resource_label: '#ops', linked: false }
	]);
});
afterEach(cleanup);

const mount = (canManage: boolean) => render(ProjectIntegrations, { projectID: PROJECT, canManage });

describe('project integrations tab (IMM-2999)', () => {
	it('says nothing can be linked yet, and who installs integrations, while the organization has none', async () => {
		listMock.mockResolvedValue({ links: [], linkable: [] });
		mount(true);
		expect((await screen.findByText(/Nothing to link yet/)).textContent).toContain('Integrations tab');
		expect(screen.queryByRole('form', { name: 'Link a resource' })).toBeNull();
		expect(listMock).toHaveBeenCalledWith(undefined, PROJECT);
	});

	it('lists the links for a member, with no controls and without asking the provider for anything', async () => {
		listMock.mockResolvedValue({ links: [link()], linkable: [slack] });
		mount(false);
		const list = await screen.findByRole('list', { name: 'Linked resources' });
		expect(within(list).getByText('#general')).toBeTruthy();
		expect(within(list).getByText('Slack')).toBeTruthy();
		expect(screen.queryByRole('button', { name: /Unlink/ })).toBeNull();
		expect(screen.queryByRole('form', { name: 'Link a resource' })).toBeNull();
		expect(screen.getByText(/Only a Project Manager can change them/)).toBeTruthy();
		expect(candMock).not.toHaveBeenCalled();
	});

	it('links a resource the kind offers: asks for the candidates when the kind is chosen, sends the pair, and lists it', async () => {
		linkMock.mockResolvedValue(link({ resource_id: 'C2', resource_label: '#ops' }));
		mount(true);
		await screen.findByRole('form', { name: 'Link a resource' });
		expect(candMock).not.toHaveBeenCalled();
		await fireEvent.change(screen.getByLabelText('Integration'), { target: { value: 'slack' } });
		await waitFor(() => expect(candMock).toHaveBeenCalledWith(undefined, PROJECT, 'slack'));
		const resource = (await screen.findByLabelText('Resource')) as HTMLSelectElement;
		await fireEvent.change(resource, { target: { value: resource.options[2].value } });
		await fireEvent.click(screen.getByRole('button', { name: 'Link' }));
		await waitFor(() => expect(linkMock).toHaveBeenCalledTimes(1));
		expect(linkMock).toHaveBeenCalledWith(undefined, PROJECT, { kind: 'slack', resource_kind: 'channel', resource_id: 'C2' });
		expect(await screen.findByText('#ops linked.')).toBeTruthy();
		expect(within(screen.getByRole('list', { name: 'Linked resources' })).getByRole('button', { name: 'Unlink #ops' })).toBeTruthy();
		// It is no longer offered.
		expect(Array.from((screen.getByLabelText('Resource') as HTMLSelectElement).options).map((o) => o.textContent)).not.toContain('#ops (channel)');
	});

	it('does not offer what is already linked', async () => {
		candMock.mockResolvedValue([
			{ resource_kind: 'channel', resource_id: 'C1', resource_label: '#general', linked: true },
			{ resource_kind: 'channel', resource_id: 'C2', resource_label: '#ops', linked: false }
		]);
		mount(true);
		await screen.findByRole('form', { name: 'Link a resource' });
		await fireEvent.change(screen.getByLabelText('Integration'), { target: { value: 'slack' } });
		const labels = Array.from(((await screen.findByLabelText('Resource')) as HTMLSelectElement).options).map((o) => o.textContent);
		expect(labels).toEqual(['Choose one', '#ops (channel)']);
	});

	it('unlinks a resource and shows it gone', async () => {
		listMock.mockResolvedValue({ links: [link()], linkable: [slack] });
		unlinkMock.mockResolvedValue(undefined);
		mount(true);
		await screen.findByRole('list', { name: 'Linked resources' });
		await fireEvent.click(screen.getByRole('button', { name: /Unlink/ }));
		await waitFor(() => expect(unlinkMock).toHaveBeenCalledWith(undefined, PROJECT, link().id));
		expect(await screen.findByText('#general unlinked.')).toBeTruthy();
		expect(screen.queryByRole('list', { name: 'Linked resources' })).toBeNull();
	});

	it('shows the server’s reason when it refuses a link, and when the provider cannot be reached', async () => {
		linkMock.mockRejectedValue(new ApiError(422, 'x', { title: 'x', status: 422, detail: 'that resource is not available to link' } as never));
		mount(true);
		await screen.findByRole('form', { name: 'Link a resource' });
		await fireEvent.change(screen.getByLabelText('Integration'), { target: { value: 'slack' } });
		const resource = (await screen.findByLabelText('Resource')) as HTMLSelectElement;
		await fireEvent.change(resource, { target: { value: resource.options[1].value } });
		await fireEvent.click(screen.getByRole('button', { name: 'Link' }));
		expect((await screen.findByRole('alert')).textContent).toBe('that resource is not available to link');
		candMock.mockRejectedValue(new ApiError(502, 'x', { title: 'x', status: 502, detail: 'the integration could not list its resources: down' } as never));
		await fireEvent.change(screen.getByLabelText('Integration'), { target: { value: '' } });
		await fireEvent.change(screen.getByLabelText('Integration'), { target: { value: 'slack' } });
		await waitFor(() => expect(screen.getAllByRole('alert').map((a) => a.textContent).join(' ')).toContain('could not list its resources'));
	});
});
