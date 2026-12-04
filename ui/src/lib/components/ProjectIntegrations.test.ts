import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectIntegrations from './ProjectIntegrations.svelte';
import { ApiError } from '$lib/api';
import {
	linkIntegrationResource,
	listIntegrationCandidates,
	listProjectIntegrations,
	removeProjectIntegrationConfig,
	setProjectIntegrationConfig,
	unlinkIntegrationResource,
	type ProjectConfigurableIntegration,
	type ProjectIntegrationLink
} from '$lib/api/integrations';

vi.mock('$lib/api/integrations', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listProjectIntegrations: vi.fn(), listIntegrationCandidates: vi.fn(), linkIntegrationResource: vi.fn(), unlinkIntegrationResource: vi.fn(), setProjectIntegrationConfig: vi.fn(), removeProjectIntegrationConfig: vi.fn() };
});

const listMock = vi.mocked(listProjectIntegrations);
const candMock = vi.mocked(listIntegrationCandidates);
const linkMock = vi.mocked(linkIntegrationResource);
const unlinkMock = vi.mocked(unlinkIntegrationResource);
const setConfigMock = vi.mocked(setProjectIntegrationConfig);
const removeConfigMock = vi.mocked(removeProjectIntegrationConfig);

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
	listMock.mockResolvedValue({ links: [], linkable: [slack], configurable: [] });
	candMock.mockResolvedValue([
		{ resource_kind: 'channel', resource_id: 'C1', resource_label: '#general', linked: false },
		{ resource_kind: 'channel', resource_id: 'C2', resource_label: '#ops', linked: false }
	]);
});
afterEach(cleanup);

const mount = (canManage: boolean) => render(ProjectIntegrations, { projectID: PROJECT, canManage });

describe('project integrations tab (IMM-2999)', () => {
	it('says nothing can be linked yet, and who installs integrations, while the organization has none', async () => {
		listMock.mockResolvedValue({ links: [], linkable: [], configurable: [] });
		mount(true);
		expect((await screen.findByText(/Nothing to link yet/)).textContent).toContain('Integrations tab');
		expect(screen.queryByRole('form', { name: 'Link a resource' })).toBeNull();
		expect(listMock).toHaveBeenCalledWith(undefined, PROJECT);
	});

	it('lists the links for a member, with no controls and without asking the provider for anything', async () => {
		listMock.mockResolvedValue({ links: [link()], linkable: [slack], configurable: [] });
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
		listMock.mockResolvedValue({ links: [link()], linkable: [slack], configurable: [] });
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

	describe('project-level settings (IMM-3025)', () => {
		const KEY = 'proj-api-key-do-not-show-0001';
		const configurable = (over: Partial<ProjectConfigurableIntegration> = {}): ProjectConfigurableIntegration => ({
			kind: 'slack',
			name: 'Slack',
			description: '',
			schema: {
				type: 'object',
				required: ['channel_prefix', 'api_key'],
				properties: {
					channel_prefix: { type: 'string', title: 'Channel prefix' },
					retries: { type: 'integer' },
					api_key: { type: 'string', writeOnly: true, title: 'API key' }
				}
			},
			configured: true,
			config: { channel_prefix: 'eng-', retries: 2 },
			secrets_set: ['api_key'],
			...over
		});
		const withConfig = (c: ProjectConfigurableIntegration) => listMock.mockResolvedValue({ links: [], linkable: [], configurable: [c] });

		it('shows a member the public values and which secrets are set, with no controls and no secret', async () => {
			withConfig(configurable());
			mount(false);
			const list = await screen.findByRole('list', { name: 'Slack settings' });
			expect(within(list).getByText('eng-')).toBeTruthy();
			expect(within(list).getByText('Set')).toBeTruthy();
			expect(screen.queryByRole('button', { name: /Edit|Configure/ })).toBeNull();
			expect(document.body.textContent).not.toContain(KEY);
		});

		it('saves a manager’s settings: typed values, the secret once, then no secret anywhere', async () => {
			withConfig(configurable({ configured: false, config: {}, secrets_set: [] }));
			setConfigMock.mockResolvedValue({ kind: 'slack', configured: true, config: { channel_prefix: 'ops-', retries: 3 }, secrets_set: ['api_key'] });
			mount(true);
			await screen.findByRole('list', { name: 'Slack settings' });
			expect(screen.getByText('Not configured')).toBeTruthy();
			await fireEvent.click(screen.getByRole('button', { name: /^Configure/ }));
			await fireEvent.input(screen.getByLabelText('Channel prefix'), { target: { value: 'ops-' } });
			await fireEvent.input(screen.getByLabelText('retries'), { target: { value: '3' } });
			await fireEvent.input(screen.getByLabelText('API key'), { target: { value: KEY } });
			expect((screen.getByLabelText('API key') as HTMLInputElement).type).toBe('password');
			await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
			await waitFor(() => expect(setConfigMock).toHaveBeenCalledTimes(1));
			expect(setConfigMock).toHaveBeenCalledWith(undefined, PROJECT, 'slack', { config: { channel_prefix: 'ops-', retries: 3 }, secrets: { api_key: KEY } });
			expect(await screen.findByText('Slack settings saved.')).toBeTruthy();
			expect(screen.getByText('Configured')).toBeTruthy();
			expect(document.body.textContent).not.toContain(KEY);
			expect(document.querySelectorAll('input[type="password"]').length).toBe(0);
		});

		it('keeps the stored secret when its input is left empty, with a Stored hint', async () => {
			withConfig(configurable());
			setConfigMock.mockResolvedValue({ kind: 'slack', configured: true, config: { channel_prefix: 'new-' }, secrets_set: ['api_key'] });
			mount(true);
			await screen.findByRole('list', { name: 'Slack settings' });
			await fireEvent.click(screen.getByRole('button', { name: /^Edit/ }));
			const key = screen.getByLabelText('API key') as HTMLInputElement;
			expect(key.value).toBe('');
			expect(key.placeholder).toBe('Stored. Leave empty to keep it.');
			await fireEvent.input(screen.getByLabelText('Channel prefix'), { target: { value: 'new-' } });
			await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
			await waitFor(() => expect(setConfigMock).toHaveBeenCalled());
			expect(setConfigMock.mock.calls[0][3]).toEqual({ config: { channel_prefix: 'new-', retries: 2 } });
		});

		it('removes the settings and shows the kind not configured; shows a refusal as it comes', async () => {
			withConfig(configurable());
			removeConfigMock.mockResolvedValue(undefined);
			mount(true);
			await screen.findByRole('list', { name: 'Slack settings' });
			await fireEvent.click(screen.getByRole('button', { name: /Remove settings/ }));
			await waitFor(() => expect(removeConfigMock).toHaveBeenCalledWith(undefined, PROJECT, 'slack'));
			expect(await screen.findByText('Slack settings removed.')).toBeTruthy();
			expect(screen.getByText('Not configured')).toBeTruthy();
			setConfigMock.mockRejectedValue(new ApiError(422, 'x', { title: 'x', status: 422, detail: '/retries: maximum: got 9, want 5' } as never));
			await fireEvent.click(screen.getByRole('button', { name: /^Configure/ }));
			await fireEvent.input(screen.getByLabelText('Channel prefix'), { target: { value: 'a' } });
			await fireEvent.input(screen.getByLabelText('API key'), { target: { value: KEY } });
			await fireEvent.click(screen.getByRole('button', { name: 'Save' }));
			expect((await screen.findByRole('alert')).textContent).toContain('maximum: got 9, want 5');
		});
	});
});
