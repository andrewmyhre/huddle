import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import type { Session, Project } from '$lib/api';

const api = vi.hoisted(() => ({
	listSessionPage: vi.fn(),
	listProjectProviders: vi.fn(),
	listProjectImages: vi.fn(),
	createSession: vi.fn()
}));
vi.mock('$lib/api', async (importOriginal) => ({ ...(await importOriginal<typeof import('$lib/api')>()), ...api }));

import NewSessionDialog from './NewSessionDialog.svelte';
import { SessionController } from './sessions/sessionController.svelte';
import { findMessageField, messageField, typeMarkdown } from './sessions/editorTestKit';

const project = (o: Partial<Project>): Project =>
	({ id: 'p-1', slug: 'web', name: 'Web', organization_id: 'o-1', organization_slug: 'acme', allowed_providers: null, default: null, created_at: '', updated_at: '', ...o }) as Project;
const projects = [
	project({ id: 'p-1', name: 'Web' }),
	project({ id: 'p-2', slug: 'api', name: 'API' }),
	project({ id: 'p-3', slug: 'docs', name: 'Docs', organization_id: 'o-2', organization_slug: 'beta' })
];
const acme = { id: 'o-1', name: 'Acme' };
const beta = { id: 'o-2', name: 'Beta' };
const anthropic = { id: 'prov-1', name: 'Anthropic', accepts_temperature: false, models: ['claude-3-opus'] };
const STOCK = '00000000-0000-4000-8000-000000000001';
const image = (id: string, name: string, def = false) => ({ id, name, description: '', reference: 'r', builtin: false, default: def, allowed_by: '', allowed_at: '' });

beforeEach(() => {
	vi.clearAllMocks();
	api.listSessionPage.mockResolvedValue({ sessions: [] });
	api.listProjectProviders.mockResolvedValue({ providers: [anthropic], default: null });
	api.listProjectImages.mockResolvedValue({ images: [image(STOCK, 'Stock harness', true)], default_image_id: STOCK });
	api.createSession.mockResolvedValue({ id: 'c-new', title: '', status: 'running', project_id: 'p-1' } as Session);
});

function mount(o: Record<string, unknown> = {}) {
	const onstarted = vi.fn();
	const view = render(NewSessionDialog, { props: { open: true, projects, organization: acme, onstarted, ...o } as never });
	return { ...view, onstarted };
}

const openAdvanced = async () => {
	await fireEvent.click(await screen.findByRole('button', { name: /Advanced options/ }));
};
/** Click Start once the controller has loaded the project's providers and the form is startable. */
const start = async () => {
	const b = screen.getByRole('button', { name: 'Start session' }) as HTMLButtonElement;
	await waitFor(() => expect(b.disabled).toBe(false));
	await fireEvent.click(b);
};
const options = (label: string) => Array.from((screen.getByLabelText(label) as HTMLSelectElement).options).map((o) => o.textContent);

describe('NewSessionDialog pickers', () => {
	it('has no Organization picker, and offers the selected organization\'s projects', async () => {
		mount();
		await screen.findByLabelText('First message');
		expect(screen.queryByLabelText('Organization')).toBeNull();
		expect(options('Project')).toEqual(['Web', 'API']);
	});

	it('follows the selected organization: another one offers its projects and loads that project\'s form', async () => {
		const view = mount();
		await screen.findByLabelText('First message');
		expect(api.listProjectProviders).toHaveBeenCalledWith(expect.anything(), 'p-1');
		await view.rerender({ organization: beta });
		await waitFor(() => expect(options('Project')).toEqual(['Docs']));
		await waitFor(() => expect(api.listProjectProviders).toHaveBeenCalledWith(expect.anything(), 'p-3'));
		await screen.findByLabelText('First message');
	});

	it('with no organization selected, offers every project named with its organization', async () => {
		mount({ organization: null });
		await screen.findByLabelText('First message');
		expect(options('Project')).toEqual(['acme / Web', 'acme / API', 'beta / Docs']);
	});

	it('says so when the caller can start a session nowhere', () => {
		mount({ projects: [] });
		expect(screen.getByRole('status').textContent).toContain('do not have a project where you can start a session in Acme');
		expect(screen.queryByLabelText('First message')).toBeNull();
	});

	it('preselects the default image and shows the picker only when the project allows several', async () => {
		api.listProjectImages.mockResolvedValue({ images: [image(STOCK, 'Stock harness', true), image('img-2', 'coding')], default_image_id: STOCK });
		mount();
		await openAdvanced();
		const select = (await screen.findByLabelText('Image')) as HTMLSelectElement;
		expect(select.value).toBe(STOCK);
		expect(Array.from(select.options).map((o) => o.textContent)).toEqual(['Stock harness (default)', 'coding']);
	});

	it('shows no image picker with a single image', async () => {
		mount();
		await openAdvanced();
		expect(screen.queryByLabelText('Image')).toBeNull();
	});

	it('shows why a project\'s form could not load, in place of the form', async () => {
		api.listSessionPage.mockRejectedValue(new Error('503'));
		mount();
		expect((await screen.findByRole('alert')).textContent).toMatch(/Could not load/);
		expect(screen.queryByLabelText('First message')).toBeNull();
	});
});

describe('NewSessionDialog validation and create', () => {
	it('keeps Start off until there is a first message', async () => {
		mount();
		const btn = (await screen.findByRole('button', { name: 'Start session' })) as HTMLButtonElement;
		expect(btn.disabled).toBe(true);
		await typeMarkdown(messageField('First message'), '   ');
		expect(btn.disabled).toBe(true);
		await typeMarkdown(messageField('First message'), 'hello');
		expect(btn.disabled).toBe(false);
		expect(api.createSession).not.toHaveBeenCalled();
	});

	it('creates the session in the chosen project, with its organization, then hands the id and project to the page and closes', async () => {
		const { onstarted } = mount();
		await screen.findByLabelText('First message');
		await fireEvent.change(screen.getByLabelText('Project'), { target: { value: 'p-2' } });
		await waitFor(() => expect(api.listProjectProviders).toHaveBeenCalledWith(expect.anything(), 'p-2'));
		await typeMarkdown(messageField('First message'), 'hello');
		await start();
		await waitFor(() => expect(onstarted).toHaveBeenCalledTimes(1));
		const [client, projectID, input] = api.createSession.mock.calls[0];
		expect(projectID).toBe('p-2');
		expect(input).toMatchObject({ message: 'hello', provider_id: 'prov-1', model: 'claude-3-opus' });
		expect(client).toBeTruthy();
		expect(onstarted).toHaveBeenCalledWith('c-new', expect.objectContaining({ id: 'p-2', organization_slug: 'acme' }));
		// Closed: the backdrop is hidden, and the form is gone.
		await waitFor(() => expect(screen.getByTestId('new-session-backdrop').hasAttribute('hidden')).toBe(true));
		expect(screen.queryByLabelText('First message')).toBeNull();
	});

	it('sends the chosen image when the project allows several', async () => {
		api.listProjectImages.mockResolvedValue({ images: [image(STOCK, 'Stock harness', true), image('img-2', 'coding')], default_image_id: STOCK });
		mount();
		await openAdvanced();
		await fireEvent.change(await screen.findByLabelText('Image'), { target: { value: 'img-2' } });
		await typeMarkdown(messageField('First message'), 'hi');
		await start();
		await waitFor(() => expect(api.createSession).toHaveBeenCalled());
		expect(api.createSession.mock.calls[0][2].image_id).toBe('img-2');
	});

	it('stays open and says why when the create is refused', async () => {
		const { ApiError } = await import('$lib/api');
		api.createSession.mockRejectedValue(new ApiError(403, 'POST', undefined));
		const { onstarted } = mount();
		await screen.findByLabelText('First message');
		await typeMarkdown(messageField('First message'), 'hi');
		await start();
		expect((await screen.findByRole('alert')).textContent).toContain('permission');
		expect(onstarted).not.toHaveBeenCalled();
		expect(screen.getByTestId('new-session-backdrop').hasAttribute('hidden')).toBe(false);
	});

	it('is a dialog named New session that Done closes without creating anything', async () => {
		const { onstarted } = mount();
		await screen.findByLabelText('First message');
		expect(screen.getByRole('dialog', { name: 'New session' })).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
		expect(screen.getByTestId('new-session-backdrop').hasAttribute('hidden')).toBe(true);
		expect(onstarted).not.toHaveBeenCalled();
		expect(api.createSession).not.toHaveBeenCalled();
	});

	it('reads nothing while closed', () => {
		mount({ open: false });
		expect(api.listProjectProviders).not.toHaveBeenCalled();
	});
});

describe('NewSessionDialog controllers and focus', () => {
	it('destroys the project\'s controller when the dialog closes, and the old one when another project is chosen', async () => {
		const destroy = vi.spyOn(SessionController.prototype, 'destroy');
		mount();
		await screen.findByLabelText('First message');
		expect(destroy).not.toHaveBeenCalled();
		await fireEvent.change(screen.getByLabelText('Project'), { target: { value: 'p-2' } });
		await waitFor(() => expect(destroy).toHaveBeenCalledTimes(1));
		await screen.findByLabelText('First message');
		await fireEvent.click(screen.getByRole('button', { name: 'Done' }));
		await waitFor(() => expect(destroy).toHaveBeenCalledTimes(2));
		destroy.mockRestore();
	});

	it('keeps Tab inside the dialog even when its first and last controls are a select and Done', async () => {
		mount();
		await screen.findByLabelText('First message');
		const dialog = screen.getByRole('dialog', { name: 'New session' });
		const first = screen.getByLabelText('Project');
		const done = screen.getByRole('button', { name: 'Done' });
		first.focus();
		await fireEvent.keyDown(dialog, { key: 'Tab', shiftKey: true });
		expect(document.activeElement).toBe(done);
		await fireEvent.keyDown(dialog, { key: 'Tab' });
		expect(document.activeElement).toBe(first);
	});
});
