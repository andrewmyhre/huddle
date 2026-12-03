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

import NewSessionForm from './NewSessionForm.svelte';
import { SessionController } from './sessions/sessionController.svelte';
import { findMessageField, messageField, typeMarkdown } from './sessions/editorTestKit';

const project = (o: Partial<Project>): Project =>
	({ id: 'p-1', slug: 'web', name: 'Web', organization_id: 'o-1', organization_slug: 'acme', allowed_providers: null, default: null, created_at: '', updated_at: '', ...o }) as Project;
const projects = [project({ id: 'p-1', name: 'Web' }), project({ id: 'p-2', slug: 'api', name: 'API' })];
const anthropic = { id: 'prov-1', name: 'Anthropic', accepts_temperature: true, models: ['claude-3-opus', 'claude-3-haiku'] };
const STOCK = '00000000-0000-4000-8000-000000000001';
const image = (id: string, name: string, def = false) => ({ id, name, description: '', reference: 'r', builtin: false, default: def, allowed_by: '', allowed_at: '' });

beforeEach(() => {
	vi.clearAllMocks();
	api.listSessionPage.mockResolvedValue({ sessions: [] });
	api.listProjectProviders.mockResolvedValue({ providers: [anthropic], default: null });
	api.listProjectImages.mockResolvedValue({ images: [image(STOCK, 'Stock', true), image('img-2', 'coding')], default_image_id: STOCK });
	api.createSession.mockResolvedValue({ id: 'c-new', title: '', status: 'running', project_id: 'p-1' } as Session);
});

function mount(o: Record<string, unknown> = {}) {
	const onstarted = vi.fn();
	const view = render(NewSessionForm, { props: { projects, organization: { id: 'o-1', name: 'Acme' }, onstarted, ...o } as never });
	return { ...view, onstarted };
}

const toggle = () => screen.getByRole('button', { name: /Advanced options/ });
const ADVANCED = ['Provider', 'Model', 'Image', 'Title', 'Temperature', 'Output schema'];

describe('the New session form (IMM-2594)', () => {
	it('shows the message and the Project picker, and nothing else, until Advanced options is opened', async () => {
		mount();
		await screen.findByLabelText('First message');
		expect(screen.getByLabelText('Project')).toBeTruthy();
		expect(screen.queryByLabelText('Organization')).toBeNull();
		expect(toggle().getAttribute('aria-expanded')).toBe('false');
		for (const l of ADVANCED) expect(screen.queryByLabelText(l), l).toBeNull();
		// Not a second way in: the composer's own Options cog is off, so the options live in one place.
		expect(screen.queryByRole('button', { name: 'Options' })).toBeNull();
	});

	it('has no aria-controls while Advanced options is collapsed, and points at the panel when open', async () => {
		mount();
		await screen.findByLabelText('First message');
		expect(toggle().hasAttribute('aria-controls')).toBe(false);
		await fireEvent.click(toggle());
		expect(document.getElementById(toggle().getAttribute('aria-controls')!)).toBeTruthy();
	});

	it('opens every other option under Advanced options, and closes them again', async () => {
		mount();
		await screen.findByLabelText('First message');
		await fireEvent.click(toggle());
		expect(toggle().getAttribute('aria-expanded')).toBe('true');
		const panel = document.getElementById(toggle().getAttribute('aria-controls')!)!;
		for (const l of ADVANCED) expect(panel.contains(screen.getByLabelText(l)), l).toBe(true);
		await fireEvent.click(toggle());
		expect(screen.queryByLabelText('Provider')).toBeNull();
	});

	it('keeps the controller\'s defaults while collapsed: the project\'s provider, first model and default image', async () => {
		const { onstarted } = mount();
		await typeMarkdown(await findMessageField('First message'), 'hello');
		const start = screen.getByRole('button', { name: 'Start session' }) as HTMLButtonElement;
		await waitFor(() => expect(start.disabled).toBe(false));
		await fireEvent.click(start);
		await waitFor(() => expect(onstarted).toHaveBeenCalledWith('c-new', expect.objectContaining({ id: 'p-1' })));
		expect(api.createSession.mock.calls[0][2]).toMatchObject({ message: 'hello', provider_id: 'prov-1', model: 'claude-3-opus', image_id: STOCK });
	});

	it('sends a value chosen under Advanced options', async () => {
		const { onstarted } = mount();
		await screen.findByLabelText('First message');
		await fireEvent.click(toggle());
		await fireEvent.change(screen.getByLabelText('Model'), { target: { value: 'claude-3-haiku' } });
		await fireEvent.input(screen.getByLabelText('Title'), { target: { value: 'My title' } });
		await typeMarkdown(messageField('First message'), 'hi');
		await fireEvent.click(screen.getByRole('button', { name: 'Start session' }));
		await waitFor(() => expect(onstarted).toHaveBeenCalled());
		expect(api.createSession.mock.calls[0][2]).toMatchObject({ model: 'claude-3-haiku', title: 'My title' });
	});

	it('opens Advanced options by itself when Start finds an invalid option in it, so the error is not hidden', async () => {
		mount();
		await screen.findByLabelText('First message');
		await fireEvent.click(toggle());
		await fireEvent.input(screen.getByLabelText('Temperature'), { target: { value: '9' } });
		await fireEvent.click(toggle());
		expect(toggle().getAttribute('aria-expanded')).toBe('false');
		await typeMarkdown(messageField('First message'), 'hi');
		const start = screen.getByRole('button', { name: 'Start session' }) as HTMLButtonElement;
		await waitFor(() => expect(start.disabled).toBe(false));
		await fireEvent.click(start);
		await waitFor(() => expect(toggle().getAttribute('aria-expanded')).toBe('true'));
		expect(screen.getByRole('alert').textContent).toMatch(/temperature|0 and 2|between/i);
		expect(api.createSession).not.toHaveBeenCalled();
	});

	it('shows only the selected organization\'s projects, with no organization picker', async () => {
		mount({ projects: [...projects, project({ id: 'p-3', name: 'Docs', organization_id: 'o-2', organization_slug: 'beta' })] });
		await screen.findByLabelText('First message');
		const names = Array.from((screen.getByLabelText('Project') as HTMLSelectElement).options).map((o) => o.textContent);
		expect(names).toEqual(['Web', 'API']);
		expect(screen.queryByLabelText('Organization')).toBeNull();
	});

	it('reads nothing and mounts no controller while inactive', () => {
		mount({ active: false });
		expect(api.listProjectProviders).not.toHaveBeenCalled();
	});

	it('destroys the controller when it goes inactive', async () => {
		const destroy = vi.spyOn(SessionController.prototype, 'destroy');
		const view = mount();
		await screen.findByLabelText('First message');
		expect(destroy).not.toHaveBeenCalled();
		await view.rerender({ active: false });
		await waitFor(() => expect(destroy).toHaveBeenCalledTimes(1));
		destroy.mockRestore();
	});
});

describe('the starting project (IMM-2795)', () => {
	const picked = async () => (await screen.findByLabelText('Project') as HTMLSelectElement).value;

	it('starts at the preselected project, and says once that it used it', async () => {
		const onpreselected = vi.fn();
		const { rerender } = mount({ preselect: 'p-2', onpreselected });
		expect(await picked()).toBe('p-2');
		expect(onpreselected).toHaveBeenCalledTimes(1);
		// Consumed once: a later change of the list does not bring it back over a person's pick.
		await fireEvent.change(screen.getByLabelText('Project'), { target: { value: 'p-1' } });
		await rerender({ preselect: 'p-2', onpreselected });
		expect(await picked()).toBe('p-1');
		expect(onpreselected).toHaveBeenCalledTimes(1);
	});

	it('ignores a preselect that is not offered, and does not report it used', async () => {
		const onpreselected = vi.fn();
		mount({ preselect: 'p-9', onpreselected });
		expect(await picked()).toBe('p-1');
		expect(onpreselected).not.toHaveBeenCalled();
	});

	it('starts at the default (last session) project when none is preselected, else the first', async () => {
		mount({ defaultProject: 'p-2' });
		expect(await picked()).toBe('p-2');
	});

	it('a default that is not offered falls back to the first', async () => {
		mount({ defaultProject: 'p-9' });
		expect(await picked()).toBe('p-1');
	});

	it('the preselect beats the default', async () => {
		mount({ preselect: 'p-1', defaultProject: 'p-2' });
		expect(await picked()).toBe('p-1');
	});
});
