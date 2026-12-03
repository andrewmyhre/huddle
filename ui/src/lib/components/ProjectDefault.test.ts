import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import ProjectDefault from './ProjectDefault.svelte';
import { listProjectProviders, patchProject, ApiError, type Project, type ProjectProviderChoices } from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listProjectProviders: vi.fn(), patchProject: vi.fn() };
});

const listMock = vi.mocked(listProjectProviders);
const patchMock = vi.mocked(patchProject);

const PROJECT = '33333333-3333-4333-8333-333333333333';
const ANTHROPIC = '11111111-1111-4111-8111-111111111111';
const OPEN = '22222222-2222-4222-8222-222222222222';
const LISTED = '44444444-4444-4444-8444-444444444444';

const choices: ProjectProviderChoices = {
	providers: [
		{ id: ANTHROPIC, name: 'Anthropic', accepts_temperature: true, anthropic: false, tier: 'organization', models: ['claude-a', 'claude-b'] },
		{ id: OPEN, name: 'Open', accepts_temperature: true, anthropic: false, tier: 'organization', models: [] },
		{ id: LISTED, name: 'Listed', accepts_temperature: true, anthropic: false, tier: 'organization', models: ['up-a', 'up-b'] }
	],
	default: null,
	default_source: null,
	subscriptions: [],
	default_subscription: null
};

const project: Project = {
	id: PROJECT,
	name: 'Research',
	slug: 'research',
	organization_id: '00000000-0000-4000-8000-000000000001',
	organization_slug: 'default',
	allowed_providers: null,
	created_by: '100000000000000000001',
	default: { provider_id: ANTHROPIC, model: 'claude-b' },
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue(choices);
	patchMock.mockResolvedValue(project);
});

describe('ProjectDefault', () => {
	it('says there is no default and offers only the project choices', async () => {
		render(ProjectDefault, { projectID: PROJECT, current: null });
		expect(screen.getByTestId('default-summary').textContent).toContain('No default');
		await screen.findByLabelText('Provider');
		expect(listMock).toHaveBeenCalledWith(undefined, PROJECT);
		const options = [...(screen.getByLabelText('Provider') as HTMLSelectElement).options].map((o) => o.textContent);
		expect(options).toEqual(['Choose a provider', 'Anthropic', 'Open', 'Listed']);
		expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('saves a provider and one of its listed models as the default', async () => {
		const onSaved = vi.fn();
		render(ProjectDefault, { projectID: PROJECT, current: null, onSaved });
		const provider = (await screen.findByLabelText('Provider')) as HTMLSelectElement;
		await fireEvent.change(provider, { target: { value: ANTHROPIC } });
		const model = screen.getByLabelText('Model') as HTMLSelectElement;
		expect([...model.options].map((o) => o.value)).toEqual(['claude-a', 'claude-b']);
		await fireEvent.change(model, { target: { value: 'claude-b' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, PROJECT, { default: { provider_id: ANTHROPIC, model: 'claude-b' } }));
		await waitFor(() => expect(onSaved).toHaveBeenCalledWith(project));
		expect(screen.getByTestId('default-summary').textContent).toBe('Anthropic, claude-b');
	});

	it('offers no model on a provider whose models could not be listed, and cannot save', async () => {
		render(ProjectDefault, { projectID: PROJECT, current: null });
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: OPEN } });
		expect(screen.queryByLabelText('Model')).toBeNull();
		expect(document.querySelector('input#default-model')).toBeNull();
		expect(screen.getByText("Huddle could not list this provider's models right now, so none can be chosen. Try again later.")).toBeTruthy();
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(true);
	});

	it('chooses an upstream-listed model from the list only', async () => {
		render(ProjectDefault, { projectID: PROJECT, current: null });
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: LISTED } });
		const model = screen.getByLabelText('Model') as HTMLSelectElement;
		expect(model.tagName).toBe('SELECT');
		expect([...model.options].map((o) => o.value)).toEqual(['up-a', 'up-b']);
		expect(model.value).toBe('up-a');
		await fireEvent.change(model, { target: { value: 'up-b' } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, PROJECT, { default: { provider_id: LISTED, model: 'up-b' } }));
	});

	it('shows a stored default the list no longer names, marked, and will not save it', async () => {
		const d = { provider_id: LISTED, model: 'old-model' };
		render(ProjectDefault, { projectID: PROJECT, current: d });
		expect(((await screen.findByLabelText('Provider')) as HTMLSelectElement).value).toBe(LISTED);
		const model = screen.getByLabelText('Model') as HTMLSelectElement;
		expect(model.value).toBe('old-model');
		expect([...model.options].map((o) => o.textContent)).toEqual(['old-model (not available)', 'up-a', 'up-b']);
		expect(screen.getByText('old-model is not one of this provider\'s models now. Choose another.')).toBeTruthy();
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(true);
		// Submitting the form another way (Enter) does not save it either.
		await fireEvent.submit(screen.getByRole('form', { name: 'Set the default' }));
		expect(patchMock).not.toHaveBeenCalled();
		await fireEvent.change(model, { target: { value: 'up-a' } });
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(false);
	});

	it('keeps a stored default visible on a provider that cannot list its models now', async () => {
		const d = { provider_id: OPEN, model: 'was-listed' };
		render(ProjectDefault, { projectID: PROJECT, current: d });
		await screen.findByLabelText('Provider');
		const model = screen.getByLabelText('Model') as HTMLSelectElement;
		expect([...model.options].map((o) => o.textContent)).toEqual(['was-listed (not available)']);
		expect(screen.getByText(/could not list this provider's models right now/)).toBeTruthy();
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(true);
		// The alert says this may pass, not that the project may no longer use it.
		const alert = screen.getByRole('alert');
		expect(alert.textContent).toContain("Huddle could not list the default provider's models right now");
		expect(alert.textContent).not.toContain('may no longer use its default');
	});

	it('offers the stored default model even when the provider list does not name it', async () => {
		const d = { provider_id: ANTHROPIC, model: 'claude-old' };
		render(ProjectDefault, { projectID: PROJECT, current: d });
		await screen.findByLabelText('Provider');
		const model = screen.getByLabelText('Model') as HTMLSelectElement;
		expect([...model.options].map((o) => o.value)).toEqual(['claude-old', 'claude-a', 'claude-b']);
		expect(model.value).toBe('claude-old');
	});

	it('moves to the first listed model when the new provider does not offer the old one', async () => {
		render(ProjectDefault, { projectID: PROJECT, current: null });
		const provider = await screen.findByLabelText('Provider');
		await fireEvent.change(provider, { target: { value: LISTED } });
		await fireEvent.change(provider, { target: { value: ANTHROPIC } });
		expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('claude-a');
		await fireEvent.change(provider, { target: { value: OPEN } });
		expect(screen.queryByLabelText('Model')).toBeNull();
		await fireEvent.change(provider, { target: { value: ANTHROPIC } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, PROJECT, { default: { provider_id: ANTHROPIC, model: 'claude-a' } }));
	});

	it('starts on the stored default and clears it with null', async () => {
		listMock.mockResolvedValue({ ...choices, default: { provider_id: ANTHROPIC, model: 'claude-b' } });
		patchMock.mockResolvedValue({ ...project, default: null });
		render(ProjectDefault, { projectID: PROJECT, current: project.default });
		const provider = (await screen.findByLabelText('Provider')) as HTMLSelectElement;
		expect(provider.value).toBe(ANTHROPIC);
		expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('claude-b');
		expect(screen.queryByRole('alert')).toBeNull();
		await fireEvent.click(screen.getByRole('button', { name: 'Reset to default' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, PROJECT, { default: null }));
		await waitFor(() => expect(screen.getByTestId('default-summary').textContent).toContain('No default'));
	});

	it('warns when the stored default is no longer allowed', async () => {
		render(ProjectDefault, { projectID: PROJECT, current: project.default });
		expect((await screen.findByRole('alert')).textContent).toContain('may no longer use its default');
	});

	it('says when the default provider was deleted, without the no-longer-allowed warning', async () => {
		render(ProjectDefault, { projectID: PROJECT, current: { provider_id: null, model: 'claude-b' } });
		await screen.findByLabelText('Provider');
		expect(screen.getByTestId('default-summary').textContent).toContain('default provider was deleted');
		expect(screen.queryByRole('alert')).toBeNull();
	});

	it('shows the API refusal of a save', async () => {
		patchMock.mockRejectedValue(new ApiError(422, 'PATCH', { status: 422, title: 'Unprocessable Entity', type: 'about:blank', detail: 'default.provider_id names no provider this project may use' }));
		render(ProjectDefault, { projectID: PROJECT, current: null });
		await fireEvent.change(await screen.findByLabelText('Provider'), { target: { value: ANTHROPIC } });
		await fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		expect((await screen.findByRole('alert')).textContent).toContain('names no provider this project may use');
	});

	it('explains a 403 on the choices, and a project with none', async () => {
		listMock.mockRejectedValue(new ApiError(403, 'GET'));
		render(ProjectDefault, { projectID: PROJECT, current: null });
		expect((await screen.findByRole('alert')).textContent).toContain('permission to start sessions');
		listMock.mockResolvedValue({ providers: [], default: null, default_source: null, subscriptions: [], default_subscription: null });
		render(ProjectDefault, { projectID: PROJECT, current: null });
		expect(await screen.findByText(/may use no provider/)).toBeTruthy();
	});

	// IMM-2731: where the default a session uses comes from, as the server says.
	describe('the source of the effective default', () => {
		const withSource = (source: ProjectProviderChoices['default_source'], def: ProjectProviderChoices['default'], install = false): ProjectProviderChoices => ({
			...choices,
			providers: install ? [{ ...choices.providers[0], tier: 'install' }, ...choices.providers.slice(1)] : choices.providers,
			default: def,
			default_source: source
		});
		const text = () => screen.getByTestId('default-source').textContent;

		it('names the organization default and says a project default overrides it', async () => {
			listMock.mockResolvedValue(withSource('organization', { provider_id: ANTHROPIC, model: 'claude-a' }));
			render(ProjectDefault, { projectID: PROJECT, current: null });
			await screen.findByLabelText('Provider');
			expect(text()).toBe("A session uses the organization's default: Anthropic, claude-a. A default set here overrides it.");
		});

		it('names the install default, and marks an install provider in the picker', async () => {
			listMock.mockResolvedValue(withSource('install', { provider_id: ANTHROPIC, model: 'claude-a' }, true));
			render(ProjectDefault, { projectID: PROJECT, current: null });
			await screen.findByLabelText('Provider');
			expect(text()).toContain("the install's default: Anthropic, claude-a");
			const options = [...(screen.getByLabelText('Provider') as HTMLSelectElement).options].map((o) => o.textContent);
			expect(options).toEqual(['Choose a provider', 'Anthropic (install)', 'Open', 'Listed']);
		});

		it("says the project's own default is its own", async () => {
			listMock.mockResolvedValue(withSource('project', { provider_id: ANTHROPIC, model: 'claude-b' }));
			render(ProjectDefault, { projectID: PROJECT, current: project.default });
			await screen.findByLabelText('Provider');
			expect(text()).toBe("A session uses this project's own default: Anthropic, claude-b.");
		});

		it('says so when no tier has a default', async () => {
			listMock.mockResolvedValue(withSource(null, null));
			render(ProjectDefault, { projectID: PROJECT, current: null });
			await screen.findByLabelText('Provider');
			expect(text()).toContain('No tier has a default');
		});

		it('says an inherited default is refused when its provider was deleted, and shows nothing extra for a stale project default', async () => {
			listMock.mockResolvedValue(withSource('organization', null));
			const { unmount } = render(ProjectDefault, { projectID: PROJECT, current: null });
			await screen.findByLabelText('Provider');
			expect(text()).toContain("the organization's default, but its provider was deleted");
			unmount();
			listMock.mockResolvedValue(withSource('project', null));
			render(ProjectDefault, { projectID: PROJECT, current: null });
			await screen.findByLabelText('Provider');
			expect(screen.queryByTestId('default-source')).toBeNull();
		});
	});

	describe('inheriting the organization or install default (IMM-2789)', () => {
		it.each(['organization', 'install'] as const)('selects the default inherited from the %s, and offers no reset', async (source) => {
			listMock.mockResolvedValue({ ...choices, default: { provider_id: ANTHROPIC, model: 'claude-b' }, default_source: source });
			render(ProjectDefault, { projectID: PROJECT, current: null });
			const provider = (await screen.findByLabelText('Provider')) as HTMLSelectElement;
			expect(provider.value).toBe(ANTHROPIC);
			expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('claude-b');
			expect(screen.getByTestId('default-summary').textContent).toContain('inherits');
			expect(screen.queryByRole('button', { name: 'Reset to default' })).toBeNull();
		});

		it('shows Reset to default whenever the project has its own, even when it equals the inherited one', async () => {
			listMock.mockResolvedValue({ ...choices, default: { provider_id: ANTHROPIC, model: 'claude-b' }, default_source: 'project' });
			render(ProjectDefault, { projectID: PROJECT, current: project.default });
			await screen.findByLabelText('Provider');
			expect(screen.getByRole('button', { name: 'Reset to default' })).toBeTruthy();
			expect(screen.queryByRole('button', { name: 'Clear default' })).toBeNull();
		});
	});
});
