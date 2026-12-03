import { describe, it, expect, vi } from 'vitest';
import { render, screen, fireEvent, waitFor } from '@testing-library/svelte';
import ProjectForm from './ProjectForm.svelte';
import type { Organization, Project, Provider, CreateProjectInput, PatchProjectInput } from '$lib/api';

const anthropic: Provider = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'Anthropic',
	kind: 'anthropic_api_key',
	base_url: 'https://api.anthropic.com',
	credential_set: true,
	inline_attachments: true,
	concurrency_limit: null,
	run_cap_seconds: null,
	allowed_models: ['claude-3-opus', 'claude-3-sonnet'],
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const openai: Provider = {
	...anthropic,
	id: '22222222-2222-4222-8222-222222222222',
	name: 'OpenAI',
	kind: 'openai_compatible',
	allowed_models: []
};

const restricted: Project = {
	id: '33333333-3333-4333-8333-333333333333',
	name: 'Research',
	slug: 'research',
	organization_id: '00000000-0000-4000-8000-000000000001',
	organization_slug: 'default',
	allowed_providers: [{ provider_id: anthropic.id, models: ['claude-3-opus'] }],
	created_by: '100000000000000000001',
	default: null,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

/** Fill name and slug on an add form. */
function fillNew() {
	fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Research' } });
	fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'research' } });
}

function lastPayload(onSubmit: ReturnType<typeof vi.fn>): CreateProjectInput | PatchProjectInput {
	return onSubmit.mock.calls[onSubmit.mock.calls.length - 1][0] as CreateProjectInput | PatchProjectInput;
}

describe('ProjectForm (add)', () => {
	it('omits allowed_providers when left at every provider (the default)', () => {
		// Sending it at all needs Providers: Read, so the default must not.
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic, openai], onSubmit } });

		fillNew();
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect(onSubmit).toHaveBeenCalledTimes(1);
		const payload = lastPayload(onSubmit);
		expect(payload).toEqual({ name: 'Research', slug: 'research' });
		expect('allowed_providers' in payload).toBe(false);
	});

	it('omits allowed_providers after choosing and switching back to every provider', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic, openai], onSubmit } });

		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));
		fireEvent.click(screen.getByLabelText('Every provider'));
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect('allowed_providers' in lastPayload(onSubmit)).toBe(false);
	});

	it('sends only the chosen providers when the choice is narrowed', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic, openai], onSubmit } });

		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));
		// Choosing starts with all providers selected; uncheck OpenAI.
		fireEvent.click(screen.getByRole('checkbox', { name: 'OpenAI' }));

		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect(onSubmit).toHaveBeenCalledTimes(1);
		expect(lastPayload(onSubmit).allowed_providers).toEqual([{ provider_id: anthropic.id }]);
	});

	it('sends an empty list, not null, when every provider is unchecked (none)', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic, openai], onSubmit } });

		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));
		fireEvent.click(screen.getByRole('checkbox', { name: 'Anthropic' }));
		fireEvent.click(screen.getByRole('checkbox', { name: 'OpenAI' }));
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		const payload = lastPayload(onSubmit);
		expect('allowed_providers' in payload).toBe(true);
		expect(payload.allowed_providers).toEqual([]);
	});

	it('adds a model chip chosen from the provider allowed list', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic], onSubmit } });

		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));
		fireEvent.change(screen.getByLabelText('Model for Anthropic'), { target: { value: 'claude-3-opus' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add model' }));

		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect(lastPayload(onSubmit).allowed_providers).toEqual([{ provider_id: anthropic.id, models: ['claude-3-opus'] }]);
	});

	it('offers only the provider allowed models, with no free text, and drops chosen ones', () => {
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic], onSubmit: vi.fn() } });
		fireEvent.click(screen.getByLabelText('Choose providers'));

		const picker = screen.getByLabelText('Model for Anthropic');
		expect(picker.tagName).toBe('SELECT');
		const values = () =>
			[...(screen.getByLabelText('Model for Anthropic') as HTMLSelectElement).options].map((o) => o.value).filter((v) => v !== '');
		expect(values()).toEqual(['claude-3-opus', 'claude-3-sonnet']);
		expect(screen.queryByPlaceholderText('Add a model id…')).toBeNull();

		fireEvent.change(picker, { target: { value: 'claude-3-opus' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add model' }));
		expect(values()).toEqual(['claude-3-sonnet']);
	});

	it("offers an all-models provider's upstream models from loadModels", async () => {
		const loadModels = vi.fn(async () => ['gpt-4o', 'gpt-4']);
		render(ProjectForm, { props: { mode: 'add', providers: [openai], loadModels, onSubmit: vi.fn() } });
		fireEvent.click(screen.getByLabelText('Choose providers'));

		await waitFor(() => expect(screen.getByLabelText('Model for OpenAI').tagName).toBe('SELECT'));
		expect(loadModels).toHaveBeenCalledWith(openai.id);
		expect(loadModels).toHaveBeenCalledTimes(1);
		const values = [...(screen.getByLabelText('Model for OpenAI') as HTMLSelectElement).options]
			.map((o) => o.value)
			.filter((v) => v !== '');
		expect(values).toEqual(['gpt-4o', 'gpt-4']);
	});

	it('does not fetch upstream models for a provider with its own allowed list', async () => {
		const loadModels = vi.fn(async () => ['other']);
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic], loadModels, onSubmit: vi.fn() } });
		fireEvent.click(screen.getByLabelText('Choose providers'));
		await new Promise((r) => setTimeout(r, 10));
		expect(loadModels).not.toHaveBeenCalled();
	});

	it('falls back to typing a model id, with a note, when the models fetch fails', async () => {
		const onSubmit = vi.fn();
		const loadModels = vi.fn(async () => {
			throw new Error('502');
		});
		render(ProjectForm, { props: { mode: 'add', providers: [openai], loadModels, onSubmit } });
		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));

		expect(await screen.findByText("Could not load this provider's models; type a model id.")).toBeTruthy();
		const input = screen.getByLabelText('Model for OpenAI');
		expect(input.tagName).toBe('INPUT');
		fireEvent.input(input, { target: { value: 'gpt-4o' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add model' }));
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect(lastPayload(onSubmit).allowed_providers).toEqual([{ provider_id: openai.id, models: ['gpt-4o'] }]);
	});

	it('keeps each provider its own models when the answers arrive out of order', async () => {
		const other: Provider = { ...openai, id: '55555555-5555-4555-8555-555555555555', name: 'Local' };
		let resolveSlow: (m: string[]) => void = () => {};
		const loadModels = vi.fn((id: string) =>
			id === openai.id ? new Promise<string[]>((r) => (resolveSlow = r)) : Promise.resolve(['llama3'])
		);
		render(ProjectForm, { props: { mode: 'add', providers: [openai, other], loadModels, onSubmit: vi.fn() } });
		fireEvent.click(screen.getByLabelText('Choose providers'));

		await waitFor(() => expect(screen.getByLabelText('Model for Local').tagName).toBe('SELECT'));
		resolveSlow(['gpt-4o']);
		await waitFor(() => expect(screen.getByLabelText('Model for OpenAI').tagName).toBe('SELECT'));
		const opts = (label: string) =>
			[...(screen.getByLabelText(label) as HTMLSelectElement).options].map((o) => o.value).filter((v) => v !== '');
		expect(opts('Model for OpenAI')).toEqual(['gpt-4o']);
		expect(opts('Model for Local')).toEqual(['llama3']);
	});

	it('disables "Choose providers" until the providers have loaded', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [], providersStatus: 'loading', onSubmit } });

		const choose = screen.getByLabelText('Choose providers') as HTMLInputElement;
		expect(choose.disabled).toBe(true);
		expect(screen.getByText('Loading providers…')).toBeTruthy();

		fillNew();
		fireEvent.click(choose);
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));
		// Never a silent "none".
		expect('allowed_providers' in lastPayload(onSubmit)).toBe(false);
	});

	it('shows the providers read-only and never sends them without Providers: Read', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [], providersStatus: 'forbidden', onSubmit } });

		expect(screen.getByText('You need access to the organization providers to change them here.')).toBeTruthy();
		expect(screen.queryByLabelText('Choose providers')).toBeNull();
		expect(screen.getByText('Every provider')).toBeTruthy();

		fillNew();
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));
		expect('allowed_providers' in lastPayload(onSubmit)).toBe(false);
	});

	it('shows the providers read-only when the providers list failed to load', () => {
		render(ProjectForm, { props: { mode: 'add', providers: [], providersStatus: 'failed', onSubmit: vi.fn() } });
		expect(screen.getByText('Could not load providers, so they cannot be changed here.')).toBeTruthy();
		expect(screen.queryByLabelText('Choose providers')).toBeNull();
	});
});

describe('ProjectForm (edit)', () => {
	it('shows the slug but does not send it', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'edit', existing: restricted, providers: [anthropic, openai], onSubmit } });

		expect(screen.getByText('research')).toBeTruthy();
		expect(screen.queryByLabelText('Slug')).toBeNull();

		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		const payload = lastPayload(onSubmit);
		expect('slug' in payload).toBe(false);
	});

	it('pre-fills the chosen providers and their model chips', () => {
		render(ProjectForm, { props: { mode: 'edit', existing: restricted, providers: [anthropic, openai], onSubmit: vi.fn() } });

		expect((screen.getByRole('checkbox', { name: 'Anthropic' }) as HTMLInputElement).checked).toBe(true);
		expect((screen.getByRole('checkbox', { name: 'OpenAI' }) as HTMLInputElement).checked).toBe(false);
		expect(screen.getByRole('button', { name: 'Remove claude-3-opus' })).not.toBeNull();
	});

	it('omits allowed_providers when the providers were not changed', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'edit', existing: restricted, providers: [anthropic, openai], onSubmit } });

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Renamed' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		const payload = lastPayload(onSubmit);
		expect(payload).toEqual({ name: 'Renamed' });
		expect('allowed_providers' in payload).toBe(false);
	});

	it('removes a model chip and sends the reduced list', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'edit', existing: restricted, providers: [anthropic, openai], onSubmit } });

		fireEvent.click(screen.getByRole('button', { name: 'Remove claude-3-opus' }));
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		expect(lastPayload(onSubmit).allowed_providers).toEqual([{ provider_id: anthropic.id }]);
	});

	it('sends a null allowed_providers when switched back to every provider', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'edit', existing: restricted, providers: [anthropic, openai], onSubmit } });

		fireEvent.click(screen.getByLabelText('Every provider'));
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		const payload = lastPayload(onSubmit);
		expect('allowed_providers' in payload).toBe(true);
		expect(payload.allowed_providers).toBeNull();
	});

	it('shows the stored restriction read-only without Providers: Read, and never sends it', () => {
		const onSubmit = vi.fn();
		render(ProjectForm, { props: { mode: 'edit', existing: restricted, providers: [], providersStatus: 'forbidden', onSubmit } });

		expect(screen.getByText('You need access to the organization providers to change them here.')).toBeTruthy();
		// The provider list could not be read, so the id stands in for the name.
		expect(screen.getByText(`${anthropic.id}: claude-3-opus`)).toBeTruthy();
		expect(screen.queryByRole('checkbox')).toBeNull();

		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		expect('allowed_providers' in lastPayload(onSubmit)).toBe(false);
	});
});

describe('ProjectForm organization choice (IMM-2243)', () => {
	const org = (slug: string, id: string): Organization => ({
		id,
		name: slug,
		slug,
		created_by: 'u',
		created_at: '2026-01-01T00:00:00Z',
		updated_at: '2026-01-01T00:00:00Z'
	});
	const orgs = [org('acme', 'o-acme'), org('beta', 'o-beta')];

	it('tells the page which organization was chosen, and drops the providers picked from the last one', async () => {
		const onSubmit = vi.fn();
		const onOrganizationChange = vi.fn();
		render(ProjectForm, { props: { mode: 'add', providers: [anthropic], organizations: orgs, onSubmit, onOrganizationChange } });
		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));
		expect(await screen.findByLabelText('Anthropic')).toBeTruthy();
		fireEvent.click(screen.getByLabelText('Anthropic'));

		fireEvent.change(screen.getByLabelText('Organization'), { target: { value: 'o-beta' } });
		expect(onOrganizationChange).toHaveBeenCalledWith('o-beta');
		expect((screen.getByLabelText('Every provider') as HTMLInputElement).checked).toBe(true);

		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));
		const sent = lastPayload(onSubmit) as CreateProjectInput;
		expect(sent.organization).toBe('o-beta');
		// Nothing chosen from acme's providers goes to beta.
		expect(sent).not.toHaveProperty('allowed_providers');
	});

	it('seeds a fresh choice from the new organization, so nothing picked before goes with it', async () => {
		const onSubmit = vi.fn();
		const view = render(ProjectForm, { props: { mode: 'add', providers: [anthropic], organizations: orgs, onSubmit } });
		fillNew();
		fireEvent.click(screen.getByLabelText('Choose providers'));
		await screen.findByLabelText('Anthropic');

		fireEvent.change(screen.getByLabelText('Organization'), { target: { value: 'o-beta' } });
		await view.rerender({ providers: [openai] });
		fireEvent.click(screen.getByLabelText('Choose providers'));
		expect((await screen.findByLabelText('OpenAI') as HTMLInputElement).checked).toBe(true);
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));
		expect((lastPayload(onSubmit) as CreateProjectInput).allowed_providers).toEqual([{ provider_id: openai.id }]);
	});
});
