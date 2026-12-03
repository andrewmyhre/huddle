import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectSecrets from './ProjectSecrets.svelte';
import {
	ApiError,
	deleteProjectSecret,
	listProjectSecretAudit,
	listProjectSecrets,
	setProjectSecret,
	type ProjectSecret
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectSecrets: vi.fn(),
		listProjectSecretAudit: vi.fn(),
		setProjectSecret: vi.fn(),
		deleteProjectSecret: vi.fn()
	};
});

const listMock = vi.mocked(listProjectSecrets);
const auditMock = vi.mocked(listProjectSecretAudit);
const setMock = vi.mocked(setProjectSecret);
const deleteMock = vi.mocked(deleteProjectSecret);
const PROJECT = '33333333-3333-4333-8333-333333333333';
// Looks like nothing in particular: the component must treat it as a secret anyway.
const VALUE = 'http://tv.media.svc:8989/k/7f3a9c41e2';

const secret = (name: string): ProjectSecret => ({
	name,
	value_set: true,
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-19T00:00:00Z',
	updated_at: '2026-11-19T00:00:00Z'
});

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([secret('TV_URL')]);
	auditMock.mockResolvedValue([
		{ id: 'e1', actor: 'u1', kind: 'secret', action: 'set', subject: 'TV_URL', at: '2026-11-19T00:00:00Z' }
	]);
	setMock.mockResolvedValue({ secret: secret('MOVIES_URL'), created: true });
	deleteMock.mockResolvedValue(undefined);
});
afterEach(cleanup);

async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'Secrets' });
	return within(list).getByText(name).closest('li') as HTMLElement;
}

async function typeSecret(name: string, value: string) {
	const form = screen.getByRole('form');
	await fireEvent.input(within(form).getByLabelText('Secret name'), { target: { value: name } });
	await fireEvent.input(within(form).getByLabelText('Secret value'), { target: { value } });
	await fireEvent.submit(form);
}

describe('ProjectSecrets (IMM-2461)', () => {
	it('lists names and the audit, says what a secret discloses, and never shows a value', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		const list = await screen.findByRole('list', { name: 'Secrets' });
		expect(within(list).getByText('TV_URL')).toBeTruthy();
		expect(screen.getByRole('note').textContent).toContain('disclosed to everyone in the project and to its model provider');
		expect(screen.getByText('Recent changes')).toBeTruthy();
		// A textarea, so a pasted PEM keeps its line breaks (IMM-2611).
		expect(screen.getByLabelText('Secret value').tagName).toBe('TEXTAREA');
		cleanup();
		listMock.mockResolvedValue([]);
		auditMock.mockResolvedValue([]);
		render(ProjectSecrets, { projectID: PROJECT });
		expect(await screen.findByText('No secrets yet.')).toBeTruthy();
	});

	it('adds a secret, then clears the value from the form and shows only the name', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		listMock.mockResolvedValue([secret('MOVIES_URL'), secret('TV_URL')]);
		await typeSecret('MOVIES_URL', VALUE);
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, 'MOVIES_URL', VALUE));
		expect(await screen.findByText(/MOVIES_URL saved/)).toBeTruthy();
		expect((screen.getByLabelText('Secret value') as HTMLInputElement).value).toBe('');
		expect(document.body.innerHTML).not.toContain(VALUE);
	});

	// IMM-2611: a multi-line value (a PEM key) must reach the API with its line
	// breaks, exactly as typed or pasted. The value is never trimmed here.
	const PEM = '-----BEGIN PRIVATE KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQEFAASC\nabc+/xyz==\n-----END PRIVATE KEY-----\n';

	it('sends a PEM value with its \\n line breaks and trailing newline, byte for byte', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		await typeSecret('GITHUB_APP_PRIVATE_KEY', PEM);
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, 'GITHUB_APP_PRIVATE_KEY', PEM));
		expect(await screen.findByText(/GITHUB_APP_PRIVATE_KEY saved/)).toBeTruthy();
		expect((screen.getByLabelText('Secret value') as HTMLTextAreaElement).value).toBe('');
		expect(document.body.innerHTML).not.toContain('MIIEvQIBADANBgkqhkiG9w0BAQEFAASC');
	});

	// The browser normalises a textarea's line breaks to LF, so a CRLF paste arrives
	// as LF. jsdom may not normalise; either way the UI sends exactly what the element
	// holds and adds, strips or trims nothing.
	it('sends a CRLF value exactly as the textarea holds it', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		const crlf = PEM.replace(/\n/g, '\r\n');
		const field = screen.getByLabelText('Secret value') as HTMLTextAreaElement;
		await fireEvent.input(field, { target: { value: crlf } });
		const held = field.value;
		const form = screen.getByRole('form');
		await fireEvent.input(within(form).getByLabelText('Secret name'), { target: { value: 'GITHUB_APP_PRIVATE_KEY' } });
		await fireEvent.submit(form);
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, 'GITHUB_APP_PRIVATE_KEY', held));
		expect(held.replace(/\r\n/g, '\n')).toBe(PEM);
	});

	// The value is masked in every browser unless the owner presses Show (IMM-2611 follow-up).
	const shown = (field: HTMLElement) => field.classList.contains('revealed');

	it('masks the value by default, and Show reveals it and hides it again', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		const form = screen.getByRole('form');
		const field = within(form).getByLabelText('Secret value') as HTMLTextAreaElement;
		const toggle = within(form).getByRole('button', { name: 'Show' });
		expect(field.classList.contains('secret-value')).toBe(true);
		expect(shown(field)).toBe(false);
		expect(toggle.getAttribute('aria-pressed')).toBe('false');
		await fireEvent.click(toggle);
		expect(shown(field)).toBe(true);
		expect(toggle.getAttribute('aria-pressed')).toBe('true');
		await fireEvent.click(toggle);
		expect(shown(field)).toBe(false);
		expect(toggle.getAttribute('aria-pressed')).toBe('false');
	});

	it('shows the character and line count of the value, so a paste is visible', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		const form = screen.getByRole('form');
		const field = within(form).getByLabelText('Secret value');
		expect(within(form).getByText('0 characters, 0 lines')).toBeTruthy();
		await fireEvent.input(field, { target: { value: PEM } });
		expect(within(form).getByText(`${[...PEM].length} characters, 5 lines`)).toBeTruthy();
	});

	it('resets the reveal toggle after a save', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		listMock.mockResolvedValue([secret('MOVIES_URL'), secret('TV_URL')]);
		const form = screen.getByRole('form');
		const field = within(form).getByLabelText('Secret value') as HTMLTextAreaElement;
		const toggle = within(form).getByRole('button', { name: 'Show' });
		await fireEvent.click(toggle);
		await typeSecret('MOVIES_URL', VALUE);
		expect(await screen.findByText(/MOVIES_URL saved/)).toBeTruthy();
		expect(shown(field)).toBe(false);
		expect(toggle.getAttribute('aria-pressed')).toBe('false');
	});

	it('refuses a malformed name before sending', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		await typeSecret('tv-url', VALUE);
		expect(await screen.findByRole('alert')).toBeTruthy();
		expect(setMock).not.toHaveBeenCalled();
	});

	it('replaces a value only after confirming', async () => {
		setMock.mockResolvedValue({ secret: secret('TV_URL'), created: false });
		render(ProjectSecrets, { projectID: PROJECT });
		const r = await row('TV_URL');
		await fireEvent.click(within(r).getByRole('button', { name: 'Replace' }));
		const form = screen.getByRole('form', { name: 'Replace TV_URL' });
		expect((within(form).getByLabelText('Secret name') as HTMLInputElement).readOnly).toBe(true);
		await fireEvent.input(within(form).getByLabelText('Secret value'), { target: { value: VALUE } });
		await fireEvent.submit(form);
		expect(setMock).not.toHaveBeenCalled();
		const dialog = screen.getByRole('alertdialog', { name: 'Replace the value of TV_URL?' });
		// A fixed dialog (IMM-2803), focused on Cancel.
		expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBe(document.activeElement);
		await fireEvent.keyDown(dialog, { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(setMock).not.toHaveBeenCalled();
		await fireEvent.submit(form);
		await fireEvent.click(within(screen.getByRole('alertdialog', { name: 'Replace the value of TV_URL?' })).getByRole('button', { name: 'Replace' }));
		await waitFor(() => expect(setMock).toHaveBeenCalledWith(undefined, PROJECT, 'TV_URL', VALUE));
		expect(await screen.findByText(/TV_URL replaced/)).toBeTruthy();
		expect(document.body.innerHTML).not.toContain(VALUE);
	});

	it('Escape closes the delete confirm and deletes nothing', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		const r = await row('TV_URL');
		await fireEvent.click(within(r).getByRole('button', { name: 'Delete' }));
		await fireEvent.keyDown(screen.getByRole('alertdialog', { name: 'Delete TV_URL?' }), { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteMock).not.toHaveBeenCalled();
	});

	it('deletes only after confirming, and cancel deletes nothing', async () => {
		render(ProjectSecrets, { projectID: PROJECT });
		const r = await row('TV_URL');
		await fireEvent.click(within(r).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog', { name: 'Delete TV_URL?' })).getByRole('button', { name: 'Cancel' }));
		expect(deleteMock).not.toHaveBeenCalled();
		await fireEvent.click(within(r).getByRole('button', { name: 'Delete' }));
		listMock.mockResolvedValue([]);
		await fireEvent.click(within(screen.getByRole('alertdialog', { name: 'Delete TV_URL?' })).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, 'TV_URL'));
		expect(await screen.findByText('No secrets yet.')).toBeTruthy();
	});

	it('opens the delete confirm as a fixed dialog focused on Cancel, and removes the row once deleted', async () => {
		listMock.mockResolvedValue([secret('TV_URL'), secret('MOVIES_URL')]);
		render(ProjectSecrets, { projectID: PROJECT });
		const r = await row('TV_URL');
		await fireEvent.click(within(r).getByRole('button', { name: 'Delete' }));

		const dialog = screen.getByRole('alertdialog', { name: 'Delete TV_URL?' });
		expect(within(dialog).getByRole('button', { name: 'Cancel' })).toBe(document.activeElement);

		listMock.mockResolvedValue([secret('MOVIES_URL')]);
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, PROJECT, 'TV_URL'));
		await waitFor(() => expect(within(screen.getByRole('list', { name: 'Secrets' })).queryByText('TV_URL')).toBeNull());
		expect(within(screen.getByRole('list', { name: 'Secrets' })).getByText('MOVIES_URL')).toBeTruthy();
		expect(screen.queryByRole('alertdialog', { name: 'Delete TV_URL?' })).toBeNull();
	});

	it('shows a failed delete as the reason, and keeps the row', async () => {
		deleteMock.mockRejectedValue(new ApiError(403, 'DELETE /x', { type: 'about:blank', title: 'Forbidden', status: 403 }));
		render(ProjectSecrets, { projectID: PROJECT });
		const r = await row('TV_URL');
		await fireEvent.click(within(r).getByRole('button', { name: 'Delete' }));
		await fireEvent.click(within(screen.getByRole('alertdialog', { name: 'Delete TV_URL?' })).getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission to delete this project');
		expect(within(screen.getByRole('list', { name: 'Secrets' })).getByText('TV_URL')).toBeTruthy();
	});

	it('shows a refusal without the value', async () => {
		setMock.mockRejectedValue(new ApiError(403, 'PUT /x', { type: 'about:blank', title: 'Forbidden', status: 403 }));
		render(ProjectSecrets, { projectID: PROJECT });
		await row('TV_URL');
		await typeSecret('MOVIES_URL', VALUE);
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission');
		expect(document.body.innerHTML).not.toContain(VALUE);
	});
});
