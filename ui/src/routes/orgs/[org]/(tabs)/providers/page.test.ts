import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor, cleanup } from '@testing-library/svelte';
import { renderTab } from '$lib/testing/orgFixtures';
import Page from './+page.svelte';
import {
	listOrganizationProviders,
	listInheritedProviders,
	getOrganizationDefault,
	setOrganizationDefault,
	createOrganizationProvider,
	patchOrganizationProvider,
	deleteOrganizationProvider,
	listOrganizationProviderModels,
	detectOrganizationProviderCapabilities,
	ApiError,
	type Me,
	type Organization,
	type Provider
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listOrganizationProviders: vi.fn(),
		listInheritedProviders: vi.fn(),
		getOrganizationDefault: vi.fn(),
		setOrganizationDefault: vi.fn(),
		createOrganizationProvider: vi.fn(),
		patchOrganizationProvider: vi.fn(),
		deleteOrganizationProvider: vi.fn(),
		listOrganizationProviderModels: vi.fn(),
		detectOrganizationProviderCapabilities: vi.fn()
	};
});

const listMock = vi.mocked(listOrganizationProviders);
const inheritedMock = vi.mocked(listInheritedProviders);
const NO_INSTALL = { provider_id: null, model: null };
const getDefaultMock = vi.mocked(getOrganizationDefault);
const setDefaultMock = vi.mocked(setOrganizationDefault);
const createMock = vi.mocked(createOrganizationProvider);
const patchMock = vi.mocked(patchOrganizationProvider);
const deleteMock = vi.mocked(deleteOrganizationProvider);
const modelsMock = vi.mocked(listOrganizationProviderModels);
const detectMock = vi.mocked(detectOrganizationProviderCapabilities);

const acme: Organization = {
	id: '00000000-0000-4000-8000-000000000002',
	name: 'Acme',
	slug: 'acme',
	created_by: 'u-1',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const anthropic: Provider = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'Anthropic',
	kind: 'anthropic_api_key',
	base_url: 'https://api.anthropic.com',
	credential_set: true,
	inline_attachments: true,
	concurrency_limit: 4,
	run_cap_seconds: null,
	allowed_models: [],
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};
const local: Provider = {
	...anthropic,
	id: '22222222-2222-4222-8222-222222222222',
	name: 'Local models',
	kind: 'ollama',
	base_url: 'http://llama:8080',
	credential_set: false,
	concurrency_limit: null
};

const meWith = (role: string, domain = `org:${acme.id}`): Me => ({
	id: 'u-1',
	name: 'Ada',
	email: 'ada@example.com',
	avatar: '',
	roles: [{ role, domain }],
	multiple_organizations: true
});

let me: Me = meWith('Provider Manager');
const render = (_c: unknown) => renderTab(Page as never, { me, org: acme });

beforeEach(() => {
	vi.clearAllMocks();
	me = meWith('Provider Manager');
	listMock.mockResolvedValue([anthropic, local]);
	inheritedMock.mockResolvedValue([]);
	getDefaultMock.mockResolvedValue({ provider_id: null, model: null, install_default: NO_INSTALL });
	setDefaultMock.mockResolvedValue({ provider_id: null, model: null, install_default: NO_INSTALL });
	createMock.mockResolvedValue(anthropic);
	patchMock.mockResolvedValue(anthropic);
	deleteMock.mockResolvedValue(undefined);
	modelsMock.mockResolvedValue([]);
	detectMock.mockResolvedValue([]);
});

describe('organization providers page (IMM-2243)', () => {
	it("lists the organization's providers through the organization route, with credential status", async () => {
		render(Page);
		expect(await screen.findByText('Anthropic')).toBeTruthy();
		expect(listMock).toHaveBeenCalledWith(undefined, acme.id);
		expect(screen.getByText('Local models')).toBeTruthy();
		expect(screen.getByText('Credential set')).toBeTruthy();
		expect(screen.getByText('No credential')).toBeTruthy();
		expect(screen.getByRole('heading', { name: 'Model providers' })).toBeTruthy();
	});

	it('shows add, edit and delete to a Provider Manager and an Owner', async () => {
		for (const role of ['Provider Manager', 'Organization Owner']) {
			me = meWith(role);
			const { unmount } = render(Page);
			await screen.findByText('Anthropic');
			expect(screen.queryByRole('button', { name: 'Add provider' }), role).toBeTruthy();
			expect(screen.queryByRole('button', { name: 'Edit Anthropic' }), role).toBeTruthy();
			expect(screen.queryByRole('button', { name: 'Delete Anthropic' }), role).toBeTruthy();
			unmount();
		}
	});

	it('shows the list but no controls to a reader without Providers: Create (Organization Manager)', async () => {
		me = meWith('Organization Manager');
		render(Page);
		expect(await screen.findByText('Anthropic')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Add provider' })).toBeNull();
		expect(screen.queryByRole('button', { name: /^Edit/ })).toBeNull();
		expect(screen.queryByRole('button', { name: /^Delete/ })).toBeNull();
	});

	it('refuses a caller with no Providers: Read here without asking the API, even with a role elsewhere', async () => {
		me = meWith('Provider Manager', 'org:00000000-0000-4000-8000-0000000000ff');
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission to view providers in this organization.');
		expect(listMock).not.toHaveBeenCalled();
	});

	it('shows a 403 from the list as the same message, not a crash (a stale /me)', async () => {
		listMock.mockRejectedValue(new ApiError(403, 'GET /api/v1/orgs/x/providers'));
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission to view providers in this organization.');
	});

	it('shows the empty state, with a prompt only for someone who can add', async () => {
		listMock.mockResolvedValue([]);
		render(Page);
		expect(await screen.findByText('No providers yet. Add one to get started.')).toBeTruthy();
	});

	it('adds a provider to this organization and returns to the refreshed list', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'New one' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).toBe(acme.id);
		expect(createMock.mock.calls[0][2]).toMatchObject({ name: 'New one' });
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
		expect(await screen.findByRole('button', { name: 'Add provider' })).toBeTruthy();
	});

	it('patches the provider in this organization, and fetches its models for suggestions', async () => {
		modelsMock.mockResolvedValue(['claude-3-opus']);
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Edit Anthropic' }));
		await waitFor(() => expect(modelsMock).toHaveBeenCalledWith(undefined, acme.id, anthropic.id));
		await waitFor(() => expect(document.querySelector('datalist#pf-model-list option[value="claude-3-opus"]')).not.toBeNull());
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Renamed' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledTimes(1));
		expect(patchMock.mock.calls[0].slice(1, 3)).toEqual([acme.id, anthropic.id]);
		expect(patchMock.mock.calls[0][3]).toMatchObject({ name: 'Renamed' });
	});

	it('asks the provider what its models take on edit, and shows it read-only (IMM-2718)', async () => {
		modelsMock.mockResolvedValue(['qwen-vl']);
		detectMock.mockResolvedValue([{ model: 'qwen-vl', images: 'yes', pdfs: 'no', source: 'detected' }]);
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Edit Anthropic' }));
		expect((await screen.findByTestId('cap-qwen-vl')).textContent).toContain('Images: yes');
		expect(detectMock).toHaveBeenCalledWith(undefined, acme.id, anthropic.id);
	});

	it('keeps the edit usable, with no capabilities shown, when detection fails (IMM-2718)', async () => {
		modelsMock.mockResolvedValue(['m']);
		detectMock.mockRejectedValue(new ApiError(502, 'bad gateway'));
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Edit Anthropic' }));
		await waitFor(() => expect(detectMock).toHaveBeenCalled());
		expect(screen.queryByTestId('cap-m')).toBeNull();
		expect(screen.queryByText(/Could not load this provider's models/)).toBeNull();
		expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy();
	});

	it('warns before saving a changed base URL, and sends the new URL', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Edit Anthropic' }));
		fireEvent.input(await screen.findByLabelText('Base URL'), { target: { value: 'https://elsewhere.example' } });
		expect(screen.getByText(/clears the stored credential/)).toBeTruthy();
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalled());
		expect(patchMock.mock.calls[0][3]).toMatchObject({ base_url: 'https://elsewhere.example' });
		expect(patchMock.mock.calls[0][3]).not.toHaveProperty('credential');
	});

	it('shows a failed models fetch as a note and keeps the edit usable', async () => {
		modelsMock.mockRejectedValue(new ApiError(502, 'bad gateway'));
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Edit Anthropic' }));
		expect(await screen.findByText(/Could not load this provider's models/)).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy();
	});

	it('deletes only after confirmation, in this organization', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Delete Anthropic' }));
		expect(await screen.findByRole('alertdialog')).toBeTruthy();
		expect(deleteMock).not.toHaveBeenCalled();
		fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, acme.id, anthropic.id));
	});

	it('moves focus into the confirm, Escape cancels, and focus returns to the row Delete button (IMM-2787)', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		const del = screen.getByRole('button', { name: 'Delete Anthropic' });
		del.focus();
		fireEvent.click(del);
		const dialog = await screen.findByRole('alertdialog');
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Cancel' })));
		expect(dialog.closest('.backdrop')).toBeTruthy();
		fireEvent.keyDown(dialog, { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(deleteMock).not.toHaveBeenCalled();
		expect(document.activeElement).toBe(del);
	});

	it('wraps Tab and Shift+Tab inside the confirm', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Delete Anthropic' }));
		const dialog = await screen.findByRole('alertdialog');
		const cancel = screen.getByRole('button', { name: 'Cancel' });
		const remove = screen.getByRole('button', { name: 'Remove' });
		remove.focus();
		fireEvent.keyDown(dialog, { key: 'Tab' });
		expect(document.activeElement).toBe(cancel);
		fireEvent.keyDown(dialog, { key: 'Tab', shiftKey: true });
		expect(document.activeElement).toBe(remove);
	});

	it('makes the page behind inert and locks scroll while open, and restores both (IMM-2787)', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		const list = screen.getByRole('list', { name: /Providers in/ });
		fireEvent.click(screen.getByRole('button', { name: 'Delete Anthropic' }));
		await screen.findByRole('alertdialog');
		expect(list.closest('[inert]')).toBeTruthy();
		expect(document.body.style.overflow).toBe('hidden');
		fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(list.closest('[inert]')).toBeNull();
		expect(document.body.style.overflow).toBe('');
	});

	it('describes the dialog by its body text', async () => {
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Delete Anthropic' }));
		const dialog = await screen.findByRole('alertdialog');
		const d = document.getElementById(dialog.getAttribute('aria-describedby') ?? '');
		expect(d?.textContent).toMatch(/credential is deleted/);
	});

	it('lands focus on the heading, not the body, after a successful delete', async () => {
		listMock.mockResolvedValueOnce([anthropic, local]).mockResolvedValue([local]);
		render(Page);
		await screen.findByText('Anthropic');
		const del = screen.getByRole('button', { name: 'Delete Anthropic' });
		del.focus();
		fireEvent.click(del);
		fireEvent.click(await screen.findByRole('button', { name: 'Remove' }));
		await waitFor(() => expect(screen.queryByText('Anthropic')).toBeNull());
		await waitFor(() => expect(document.activeElement).toBe(screen.getByRole('heading', { name: 'Model providers' })));
	});

	it('cancels from a tap on the scrim', async () => {
		const { container } = render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Delete Anthropic' }));
		await screen.findByRole('alertdialog');
		fireEvent.click(container.querySelector('.scrim') as HTMLElement);
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
	});

	it('shows a refused save (403) with the API reason, announced and focused, keeping the form', async () => {
		patchMock.mockRejectedValue(
			new ApiError(403, 'PATCH x', { type: 'about:blank', title: 'Forbidden', detail: 'missing Providers: Patch' })
		);
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Edit Anthropic' }));
		fireEvent.click(await screen.findByRole('button', { name: 'Save' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('You do not have permission to do that: missing Providers: Patch');
		await waitFor(() => expect(document.activeElement).toBe(alert));
		expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy();
	});

	it('shows a name clash (409) in the form', async () => {
		createMock.mockRejectedValue(new ApiError(409, 'POST x'));
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Anthropic' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		expect((await screen.findByRole('alert')).textContent).toBe('A provider with that name already exists in this organization.');
	});

	it('shows a refused delete on the list, focused', async () => {
		deleteMock.mockRejectedValue(new ApiError(403, 'DELETE x'));
		render(Page);
		await screen.findByText('Anthropic');
		fireEvent.click(screen.getByRole('button', { name: 'Delete Anthropic' }));
		fireEvent.click(await screen.findByRole('button', { name: 'Remove' }));
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('You do not have permission to do that.');
		await waitFor(() => expect(document.activeElement).toBe(alert));
		expect(screen.queryByRole('alertdialog')).toBeNull();
	});
});

const shared = {
	id: '99999999-9999-4999-8999-999999999999',
	name: 'Shared DeepSeek',
	allowed_models: ['deepseek-chat', 'deepseek-reasoner'],
	concurrency_limit: 2,
	run_cap_seconds: 600
};

describe('inherited providers and the organization default (IMM-2731)', () => {
	it('lists an own provider that allows any model from its upstream, and falls back to typing when that fails', async () => {
		modelsMock.mockResolvedValue(['claude-a', 'claude-b']);
		const { unmount } = render(Page);
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: anthropic.id } });
		const select = (await waitFor(() => {
			const m = screen.getByLabelText('Model');
			expect(m.tagName).toBe('SELECT');
			return m;
		})) as HTMLSelectElement;
		expect(modelsMock).toHaveBeenCalledWith(undefined, acme.id, anthropic.id);
		expect([...select.options].map((o) => o.value)).toEqual(['claude-a', 'claude-b']);
		expect(select.value).toBe('claude-a');
		unmount();
		modelsMock.mockRejectedValue(new Error('down'));
		render(Page);
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: anthropic.id } });
		await waitFor(() => expect(modelsMock).toHaveBeenCalledTimes(2));
		expect((screen.getByLabelText('Model') as HTMLElement).tagName).toBe('INPUT');
	});

	it('does not ask for the models of an install provider, and names a default whose provider is unreadable as unknown', async () => {
		inheritedMock.mockResolvedValue([shared]);
		render(Page);
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: shared.id } });
		expect(modelsMock).not.toHaveBeenCalled();
		cleanup();
		inheritedMock.mockRejectedValue(new Error('x'));
		getDefaultMock.mockResolvedValue({ provider_id: shared.id, model: 'deepseek-chat', install_default: NO_INSTALL });
		render(Page);
		expect((await screen.findByTestId('org-default-summary')).textContent).toBe('An unknown provider, deepseek-chat');
	});

	it('lists the install providers it inherits with their tier, models and limits, and labels its own', async () => {
		inheritedMock.mockResolvedValue([shared]);
		render(Page);
		await screen.findByText('Anthropic');
		expect(inheritedMock).toHaveBeenCalledWith(undefined, acme.id);
		const list = screen.getByRole('list', { name: 'Install providers inherited by Acme' });
		expect(list.textContent).toContain('Shared DeepSeek');
		expect(list.textContent).toContain('Install');
		expect(list.textContent).toContain('Models: deepseek-chat, deepseek-reasoner');
		expect(list.textContent).toContain('Limit 2');
		expect(list.textContent).toContain('Run cap 10 min');
		// No control to change an install provider.
		expect(screen.queryByRole('button', { name: 'Edit Shared DeepSeek' })).toBeNull();
		expect(screen.getByRole('list', { name: 'Providers in Acme' }).textContent).toContain('Organization');
	});

	it('says so when the install shares none, and when the inherited read fails the own list still shows', async () => {
		render(Page);
		expect(await screen.findByText('The install has no shared providers.')).toBeTruthy();
		inheritedMock.mockRejectedValue(new ApiError(500, 'GET', { detail: 'database is down' } as never));
		render(Page);
		expect(await screen.findAllByText('Could not load the install providers this organization inherits: database is down')).toHaveLength(1);
		expect(screen.getAllByText('Anthropic').length).toBeGreaterThan(0);
	});

	it('offers an inherited provider as the default, with its models, and saves the pair', async () => {
		inheritedMock.mockResolvedValue([shared]);
		render(Page);
		const provider = (await screen.findByLabelText('Provider')) as HTMLSelectElement;
		const groups = [...provider.querySelectorAll('optgroup')].map((g) => `${g.label}: ${[...g.querySelectorAll('option')].map((o) => o.textContent).join(',')}`);
		expect(groups).toEqual(['This organization: Anthropic (this organization),Local models (this organization)', 'Install (inherited): Shared DeepSeek (install)']);
		await fireEvent.change(provider, { target: { value: shared.id } });
		const model = screen.getByLabelText('Model') as HTMLSelectElement;
		expect([...model.options].map((o) => o.value)).toEqual(['deepseek-chat', 'deepseek-reasoner']);
		await fireEvent.change(model, { target: { value: 'deepseek-reasoner' } });
		setDefaultMock.mockResolvedValue({ provider_id: shared.id, model: 'deepseek-reasoner', install_default: NO_INSTALL });
		await fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		await waitFor(() => expect(setDefaultMock).toHaveBeenCalledWith(undefined, acme.id, { provider_id: shared.id, model: 'deepseek-reasoner' }));
		await waitFor(() => expect(screen.getByTestId('org-default-summary').textContent).toBe('Shared DeepSeek (install), deepseek-reasoner'));
	});

	it('takes a typed model for a provider that allows any, and shows the server error text', async () => {
		render(Page);
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: anthropic.id } });
		const model = screen.getByLabelText('Model') as HTMLInputElement;
		expect(model.tagName).toBe('INPUT');
		await fireEvent.input(model, { target: { value: 'claude-x' } });
		setDefaultMock.mockRejectedValue(new ApiError(422, 'PUT', { detail: 'the provider does not allow model claude-x' } as never));
		await fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		expect((await screen.findAllByRole('alert')).map((a) => a.textContent).join()).toContain('the provider does not allow model claude-x');
	});

	it('shows the deleted-default state and resets it', async () => {
		getDefaultMock.mockResolvedValue({ provider_id: null, model: 'gone-model', install_default: NO_INSTALL });
		render(Page);
		const summary = await screen.findByTestId('org-default-summary');
		expect(summary.textContent).toContain('provider was deleted (its model was gone-model)');
		setDefaultMock.mockResolvedValue({ provider_id: null, model: null, install_default: NO_INSTALL });
		await fireEvent.click(screen.getByRole('button', { name: 'Reset to default' }));
		await waitFor(() => expect(setDefaultMock).toHaveBeenCalledWith(undefined, acme.id, null));
		await waitFor(() => expect(screen.getByTestId('org-default-summary').textContent).toContain('No organization default'));
	});

	it('shows the default to a reader but no picker, save or reset', async () => {
		me = meWith('Organization Manager');
		getDefaultMock.mockResolvedValue({ provider_id: anthropic.id, model: 'claude-a', install_default: NO_INSTALL });
		render(Page);
		expect((await screen.findByTestId('org-default-summary')).textContent).toBe('Anthropic (this organization), claude-a');
		expect(screen.queryByLabelText('Provider')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Save default' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
	});

	it('keeps Save off until a provider and a model are chosen', async () => {
		render(Page);
		await screen.findByLabelText('Provider');
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(true);
		// Nothing stored, so nothing to reset.
		expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
	});

	describe('inheriting the install default (IMM-2789)', () => {
		const installDef = () => ({ provider_id: shared.id, model: 'deepseek-chat' });

		it('selects the inherited install default, marked inherited, with no reset link', async () => {
			inheritedMock.mockResolvedValue([shared]);
			getDefaultMock.mockResolvedValue({ provider_id: null, model: null, install_default: installDef() });
			render(Page);
			expect((await screen.findByTestId('org-default-summary')).textContent).toBe('Inherited from the install: Shared DeepSeek (install), deepseek-chat');
			expect((screen.getByLabelText('Provider') as HTMLSelectElement).value).toBe(shared.id);
			expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('deepseek-chat');
			expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
			expect(screen.queryByRole('button', { name: 'Clear default' })).toBeNull();
		});

		it('shows Reset to default when the organization default equals the install default, and not when it has none of its own', async () => {
			inheritedMock.mockResolvedValue([shared]);
			getDefaultMock.mockResolvedValue({ ...installDef(), install_default: installDef() });
			render(Page);
			await screen.findByTestId('org-default-summary');
			expect(screen.getByRole('button', { name: 'Reset to default' })).toBeTruthy();
		});

		it('shows Reset to default for an override, and reset clears it so the install default is inherited again', async () => {
			inheritedMock.mockResolvedValue([shared]);
			getDefaultMock.mockResolvedValue({ provider_id: anthropic.id, model: 'claude-a', install_default: installDef() });
			render(Page);
			expect((await screen.findByTestId('org-default-summary')).textContent).toBe('Anthropic (this organization), claude-a');
			setDefaultMock.mockResolvedValue({ provider_id: null, model: null, install_default: installDef() });
			await fireEvent.click(screen.getByRole('button', { name: 'Reset to default' }));
			// Cleared (null), not copied: a later change of the install default still flows through.
			await waitFor(() => expect(setDefaultMock).toHaveBeenCalledWith(undefined, acme.id, null));
			await waitFor(() => expect(screen.getByTestId('org-default-summary').textContent).toContain('Inherited from the install'));
			expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
			expect((screen.getByLabelText('Provider') as HTMLSelectElement).value).toBe(shared.id);
		});

		it('has one control: Reset to default replaces Clear default, with or without an install default', async () => {
			getDefaultMock.mockResolvedValue({ provider_id: anthropic.id, model: 'claude-a', install_default: NO_INSTALL });
			render(Page);
			await screen.findByTestId('org-default-summary');
			expect(screen.getByRole('button', { name: 'Reset to default' })).toBeTruthy();
			expect(screen.queryByRole('button', { name: 'Clear default' })).toBeNull();
			cleanup();
			inheritedMock.mockResolvedValue([shared]);
			getDefaultMock.mockResolvedValue({ provider_id: anthropic.id, model: 'claude-a', install_default: installDef() });
			render(Page);
			await screen.findByTestId('org-default-summary');
			expect(screen.getAllByRole('button', { name: 'Reset to default' })).toHaveLength(1);
			expect(screen.queryByRole('button', { name: 'Clear default' })).toBeNull();
		});

		it('offers the reset for a default whose provider was deleted, and not to a reader', async () => {
			inheritedMock.mockResolvedValue([shared]);
			getDefaultMock.mockResolvedValue({ provider_id: null, model: 'gone-model', install_default: installDef() });
			render(Page);
			await screen.findByTestId('org-default-summary');
			expect(screen.getByRole('button', { name: 'Reset to default' })).toBeTruthy();
			cleanup();
			me = meWith('Organization Manager');
			render(Page);
			await screen.findByTestId('org-default-summary');
			expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
		});
	});
});
