import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import AdminInstallProviders from './AdminInstallProviders.svelte';
import {
	ApiError,
	createInstallProvider,
	deleteInstallProvider,
	getInstallDefault,
	listInstallProviderModels,
	listInstallProviders,
	patchInstallProvider,
	setInstallDefault,
	type Provider
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listInstallProviders: vi.fn(),
		createInstallProvider: vi.fn(),
		patchInstallProvider: vi.fn(),
		deleteInstallProvider: vi.fn(),
		listInstallProviderModels: vi.fn(),
		getInstallDefault: vi.fn(),
		setInstallDefault: vi.fn()
	};
});

const listMock = vi.mocked(listInstallProviders);
const createMock = vi.mocked(createInstallProvider);
const patchMock = vi.mocked(patchInstallProvider);
const deleteMock = vi.mocked(deleteInstallProvider);
const modelsMock = vi.mocked(listInstallProviderModels);
const getDefaultMock = vi.mocked(getInstallDefault);
const setDefaultMock = vi.mocked(setInstallDefault);

const shared: Provider = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'Shared Claude',
	kind: 'anthropic_api_key',
	base_url: 'https://api.anthropic.com',
	credential_set: true,
	inline_attachments: true,
	concurrency_limit: 4,
	run_cap_seconds: 1800,
	allowed_models: ['claude-sonnet'],
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};
const loose: Provider = {
	...shared,
	id: '22222222-2222-4222-8222-222222222222',
	name: 'Loose Local',
	kind: 'ollama',
	base_url: 'http://ollama:11434',
	credential_set: false,
	concurrency_limit: null,
	run_cap_seconds: null,
	allowed_models: []
};

const problem = (status: number, detail: string) => new ApiError(status, 'x', { type: 'about:blank', status, title: 'T', detail });

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([shared, loose]);
	getDefaultMock.mockResolvedValue({ provider_id: null, model: null });
	modelsMock.mockResolvedValue(['m-a', 'm-b']);
	setDefaultMock.mockResolvedValue({ provider_id: shared.id, model: 'claude-sonnet' });
});

async function ready() {
	render(AdminInstallProviders);
	return screen.findByRole('list', { name: 'Install providers' });
}
const rowOf = (name: string) => within(screen.getByRole('list', { name: 'Install providers' })).getByText(name).closest('li') as HTMLElement;

describe('the list', () => {
	it('shows the cost warning, each provider and nudges for a missing limit or model list', async () => {
		await ready();
		expect(screen.getByRole('note').textContent).toMatch(/Every user shares an install provider's credential/);
		expect(screen.getByRole('note').textContent).toMatch(/concurrency limit/);
		expect(screen.getByRole('note').textContent).toMatch(/allowed models/);
		const a = within(rowOf('Shared Claude'));
		expect(a.getByText('Credential set')).toBeTruthy();
		expect(a.getByText('Limit 4')).toBeTruthy();
		expect(a.getByText('Run cap 30 min')).toBeTruthy();
		expect(a.getByText('Models: claude-sonnet')).toBeTruthy();
		const b = within(rowOf('Loose Local'));
		expect(b.getByText('No credential')).toBeTruthy();
		expect(b.getByText('No concurrency limit').classList.contains('flag')).toBe(true);
		expect(b.getByText('Every model allowed').classList.contains('flag')).toBe(true);
		expect(a.getByText('Limit 4').classList.contains('flag')).toBe(false);
	});

	it('never shows a credential value, only whether one is set', async () => {
		listMock.mockResolvedValue([{ ...shared, credential: 'sk-secret' } as Provider]);
		await ready();
		expect(document.body.textContent).not.toContain('sk-secret');
	});

	it('says there are none, and shows the API reason when the list cannot be read', async () => {
		listMock.mockResolvedValue([]);
		render(AdminInstallProviders);
		expect(await screen.findByText(/No install providers yet/)).toBeTruthy();
	});

	it('shows a list failure as an alert', async () => {
		listMock.mockRejectedValue(problem(403, 'nope'));
		render(AdminInstallProviders);
		const alert = await screen.findByText(/Could not load the install providers\. You do not have permission\./);
		expect(alert.getAttribute('role')).toBe('alert');
	});

	it('gives every control a phone-sized target through the shared button class', async () => {
		await ready();
		for (const b of [...rowOf('Shared Claude').querySelectorAll('button')]) expect(b.classList.contains('button')).toBe(true);
		expect(screen.getByRole('button', { name: 'Add provider' }).classList.contains('button')).toBe(true);
	});
});

describe('add, edit and delete', () => {
	it('adds a provider through the form and reloads', async () => {
		createMock.mockResolvedValue(shared);
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Fresh' } });
		fireEvent.input(screen.getByLabelText('Credential'), { target: { value: 'sk-1' } });
		fireEvent.click(screen.getAllByRole('button', { name: 'Add provider' })[0]);
		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).toMatchObject({ name: 'Fresh', credential: 'sk-1' });
		await screen.findByRole('list', { name: 'Install providers' });
		expect(listMock).toHaveBeenCalledTimes(2);
	});

	it('edits a provider by id and offers its upstream models', async () => {
		patchMock.mockResolvedValue(shared);
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Edit Shared Claude' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Renamed' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchMock).toHaveBeenCalledTimes(1));
		expect(patchMock.mock.calls[0][1]).toBe(shared.id);
		expect(patchMock.mock.calls[0][2]).toMatchObject({ name: 'Renamed' });
		expect(modelsMock).toHaveBeenCalledWith(undefined, shared.id);
	});

	it('still edits when the upstream models cannot be listed, with a note', async () => {
		modelsMock.mockRejectedValue(problem(502, 'down'));
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Edit Shared Claude' }));
		expect(await screen.findByText(/Could not load this provider's models/)).toBeTruthy();
		expect(screen.getByLabelText('Name')).toBeTruthy();
	});

	it('shows the server reason for a refused save and keeps the form', async () => {
		createMock.mockRejectedValue(problem(409, 'dup'));
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Shared Claude' } });
		fireEvent.click(screen.getAllByRole('button', { name: 'Add provider' })[0]);
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toContain('The provider was not saved. dup');
		expect(screen.getByLabelText('Name')).toBeTruthy();
	});

	it('confirms before deleting, and Cancel deletes nothing', async () => {
		deleteMock.mockResolvedValue(undefined);
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Delete Loose Local' }));
		const dialog = screen.getByRole('alertdialog');
		expect(dialog.textContent).toContain('Remove “Loose Local”?');
		fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteMock).not.toHaveBeenCalled();
		fireEvent.click(screen.getByRole('button', { name: 'Delete Loose Local' }));
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Remove' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, loose.id));
		await screen.findByText('Removed Loose Local.');
	});

	it('warns when the provider being deleted is the install default, and Escape closes', async () => {
		getDefaultMock.mockResolvedValue({ provider_id: shared.id, model: 'claude-sonnet' });
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Delete Shared Claude' }));
		const dialog = screen.getByRole('alertdialog');
		expect(dialog.textContent).toContain('It is the install default');
		fireEvent.keyDown(dialog, { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(deleteMock).not.toHaveBeenCalled();
	});

	it('shows the server reason for the reserved install slug 409, not a canned name clash', async () => {
		createMock.mockRejectedValue(problem(409, 'an organization already holds the slug install'));
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Fresh' } });
		fireEvent.click(screen.getAllByRole('button', { name: 'Add provider' })[0]);
		const text = (await screen.findByRole('alert')).textContent ?? '';
		expect(text).toContain('an organization already holds the slug install');
		expect(text).not.toContain('already exists');
	});

	it('falls back to canned text only when the server sent no reason', async () => {
		createMock.mockRejectedValue(new ApiError(409, 'POST x'));
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Add provider' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Fresh' } });
		fireEvent.click(screen.getAllByRole('button', { name: 'Add provider' })[0]);
		expect((await screen.findByRole('alert')).textContent).toContain('That conflicts with an existing provider.');
	});

	it('shows a refused delete as an alert', async () => {
		deleteMock.mockRejectedValue(problem(403, 'no'));
		await ready();
		fireEvent.click(screen.getByRole('button', { name: 'Delete Loose Local' }));
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Remove' }));
		expect((await screen.findByRole('alert')).textContent).toContain('The provider was not removed. You do not have permission. no');
	});
});

describe('the install default', () => {
	it('says no default is set, and what that means', async () => {
		await ready();
		expect(screen.getByText(/No install default is set/)).toBeTruthy();
	});

	it('shows the current pair', async () => {
		getDefaultMock.mockResolvedValue({ provider_id: shared.id, model: 'claude-sonnet' });
		await ready();
		expect(screen.getByText('Now: Shared Claude with claude-sonnet.')).toBeTruthy();
		expect(within(rowOf('Shared Claude')).getByText('Default')).toBeTruthy();
		expect(within(rowOf('Loose Local')).queryByText('Default')).toBeNull();
		expect((screen.getByLabelText('Default provider') as HTMLSelectElement).value).toBe(shared.id);
		expect((screen.getByLabelText('Default model') as HTMLInputElement).value).toBe('claude-sonnet');
	});

	it('says so when the default provider was deleted', async () => {
		getDefaultMock.mockResolvedValue({ provider_id: null, model: 'gone-model' });
		await ready();
		expect(screen.getByText(/The default provider was deleted \(its model was gone-model\)/)).toBeTruthy();
	});

	it('saves a provider and model pair, with the allowed models as suggestions', async () => {
		await ready();
		fireEvent.change(screen.getByLabelText('Default provider'), { target: { value: shared.id } });
		await waitFor(() => expect(document.querySelectorAll('#install-default-models option').length).toBe(1));
		expect(modelsMock).not.toHaveBeenCalled();
		fireEvent.input(screen.getByLabelText('Default model'), { target: { value: 'claude-sonnet' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		await waitFor(() => expect(setDefaultMock).toHaveBeenCalledTimes(1));
		expect(setDefaultMock.mock.calls[0][1]).toEqual({ provider_id: shared.id, model: 'claude-sonnet' });
		await screen.findByText('The install default is now Shared Claude with claude-sonnet.');
	});

	it('suggests the upstream models for a provider with no allowed list', async () => {
		await ready();
		fireEvent.change(screen.getByLabelText('Default provider'), { target: { value: loose.id } });
		await waitFor(() => expect(document.querySelectorAll('#install-default-models option').length).toBe(2));
		expect(modelsMock).toHaveBeenCalledWith(undefined, loose.id);
	});

	it('will not save a provider without a model, and says why', async () => {
		await ready();
		fireEvent.change(screen.getByLabelText('Default provider'), { target: { value: shared.id } });
		expect(screen.getByText('A provider needs a model, and a model needs a provider.')).toBeTruthy();
		expect((screen.getByRole('button', { name: 'Save default' }) as HTMLButtonElement).disabled).toBe(true);
		expect(setDefaultMock).not.toHaveBeenCalled();
	});

	it('clears a deleted default: the picker shows none and Clear default sends both nulls', async () => {
		getDefaultMock.mockResolvedValue({ provider_id: null, model: 'gone-model' });
		setDefaultMock.mockResolvedValue({ provider_id: null, model: null });
		await ready();
		expect((screen.getByLabelText('Default model') as HTMLInputElement).value).toBe('');
		expect(screen.queryByText('A provider needs a model, and a model needs a provider.')).toBeNull();
		const clear = screen.getByRole('button', { name: 'Clear default' }) as HTMLButtonElement;
		expect(clear.disabled).toBe(false);
		fireEvent.click(clear);
		await waitFor(() => expect(setDefaultMock).toHaveBeenCalledTimes(1));
		expect(setDefaultMock.mock.calls[0][1]).toEqual({ provider_id: null, model: null });
		await screen.findByText('The install default is cleared.');
	});

	it('clears the default by sending both as null', async () => {
		getDefaultMock.mockResolvedValue({ provider_id: shared.id, model: 'claude-sonnet' });
		setDefaultMock.mockResolvedValue({ provider_id: null, model: null });
		await ready();
		fireEvent.change(screen.getByLabelText('Default provider'), { target: { value: '' } });
		fireEvent.click(screen.getByRole('button', { name: 'Clear default' }));
		await waitFor(() => expect(setDefaultMock).toHaveBeenCalledTimes(1));
		expect(setDefaultMock.mock.calls[0][1]).toEqual({ provider_id: null, model: null });
		await screen.findByText('The install default is cleared.');
	});

	it('shows the server reason when the pair is refused', async () => {
		setDefaultMock.mockRejectedValue(problem(422, 'model not allowed'));
		await ready();
		fireEvent.change(screen.getByLabelText('Default provider'), { target: { value: shared.id } });
		fireEvent.input(screen.getByLabelText('Default model'), { target: { value: 'nope' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save default' }));
		expect((await screen.findByRole('alert')).textContent).toContain('The default was not saved. model not allowed');
	});

	it('shows a failure to read the default without hiding the providers', async () => {
		getDefaultMock.mockRejectedValue(problem(500, 'boom'));
		await ready();
		expect(screen.getByText(/Could not load the install default\. boom/)).toBeTruthy();
		expect(screen.queryByLabelText('Default provider')).toBeNull();
		expect(rowOf('Shared Claude')).toBeTruthy();
	});
});
