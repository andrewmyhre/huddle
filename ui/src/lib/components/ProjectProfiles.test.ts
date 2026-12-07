import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectProfiles from './ProjectProfiles.svelte';
import { ApiError, listProjectProviders, listOrganizationProviders, listInheritedProviders, listInstallProviders } from '$lib/api';
import { profilesRegistry, type EffectiveProfile, type Profile, type ProfilesRegistry } from '$lib/api/profiles';

// The Profiles tab at each tier (IMM-2894, epic IMM-2889): one component over a
// registry, like the Skills tab. The registry and the provider lists are
// replaced here; the registry's own calls are tested in api/profiles.test.ts.

vi.mock('$lib/api/profiles', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, profilesRegistry: vi.fn() };
});
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectProviders: vi.fn(),
		listOrganizationProviders: vi.fn(),
		listInheritedProviders: vi.fn(),
		listInstallProviders: vi.fn(),
		getMe: vi.fn().mockResolvedValue(null),
		getResourceCeiling: vi.fn().mockRejectedValue(new Error('not the Admin'))
	};
});
Element.prototype.scrollIntoView = vi.fn();

const registryMock = vi.mocked(profilesRegistry);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const PROV = '55555555-5555-4555-8555-555555555555';
const PROV2 = '66666666-6666-4666-8666-666666666666';

const own = (over: Partial<Profile> = {}): Profile => ({
	id: 'a1',
	name: 'coder',
	description: 'Writes code',
	tier: 'project',
	provider_id: null,
	model: null,
	allowed_tools: null,
	system_prompt: '',
	memory_limit: '',
	memory_request: '',
	cpu_limit: '',
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-28T00:00:00Z',
	updated_at: '2026-11-28T00:00:00Z',
	...over
});
const eff = (over: Partial<EffectiveProfile> = {}): EffectiveProfile => ({ ...own({ id: 'e1', name: 'reviewer', tier: 'organization' }), switched_off: false, ...over });

function stub(over: Partial<ProfilesRegistry> = {}): ProfilesRegistry {
	const reg: ProfilesRegistry = {
		path: '/x',
		list: vi.fn(async () => [own()]),
		create: vi.fn(async (b) => own({ name: b.name })),
		replace: vi.fn(async (_id, b) => own({ name: b.name })),
		remove: vi.fn(async () => undefined),
		effective: vi.fn(async () => [
			eff(),
			eff({ id: 'e2', name: 'docs', tier: 'install', switched_off: true }),
			eff({ id: 'p1', name: 'mine', tier: 'project' })
		]),
		setUse: vi.fn(async (id, use) => eff({ id, switched_off: !use })),
		...over
	};
	registryMock.mockReturnValue(reg);
	return reg;
}

async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'Profiles' });
	return within(list).getByText(name, { selector: 'code' }).closest('li') as HTMLElement;
}
const names = (el: HTMLElement) => within(el).queryAllByRole('button').map((b) => b.textContent?.trim());
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);
const submit = () => fireEvent.click(screen.getByRole('button', { name: /^(Add|Save) profile$/ }));

beforeEach(() => {
	vi.clearAllMocks();
	vi.mocked(listProjectProviders).mockResolvedValue({
		default: null,
		providers: [
			{ id: PROV, name: 'Anthropic', tier: 'organization', models: ['opus', 'sonnet'], accepts_temperature: false },
			{ id: PROV2, name: 'Shared', tier: 'install', models: [], accepts_temperature: false }
		]
	} as never);
});
afterEach(cleanup);

describe('the list', () => {
	it('shows a project’s effective set with tier badges and what each profile sets', async () => {
		stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		const r = await row('reviewer');
		expect(within(r).getByText('Organization').getAttribute('data-tier')).toBe('organization');
		expect(r.textContent).toContain('Model: the dispatching session’s own');
		expect(r.textContent).toContain('Tools: launch default');
		expect(r.textContent).toContain('No system prompt');
		expect(within(await row('mine')).getByText('Project').getAttribute('data-tier')).toBe('project');
		expect(within(await row('docs')).getByText('Install')).toBeTruthy();
	});

	it('lists a tier’s own profiles over the tier registry, with no tier badge', async () => {
		const reg = stub();
		render(ProjectProfiles, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		const r = await row('coder');
		expect(registryMock).toHaveBeenCalledWith({ tier: 'organization', id: 'acme' });
		expect(reg.list).toHaveBeenCalled();
		expect(reg.effective).not.toHaveBeenCalled();
		expect(within(r).queryByText('Organization')).toBeNull();
		expect(r.textContent).toContain('Writes code');
	});

	it('says an empty tier in words, and a failed list in words', async () => {
		stub({ list: vi.fn(async () => []) });
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: true });
		expect(await screen.findByText('No profiles yet.')).toBeTruthy();
		cleanup();
		stub({ list: vi.fn(async () => { throw problem(403); }) });
		render(ProjectProfiles, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to see this organization’s profiles.');
	});

	it('shows how a profile’s tools and model read: none, a list, and a model with its provider', async () => {
		stub({
			list: vi.fn(async () => [
				own({ id: 'n', name: 'talker', allowed_tools: [] }),
				own({ id: 'l', name: 'reader', allowed_tools: ['Read', 'Grep'], system_prompt: 'Be brief.', provider_id: PROV, model: 'opus' }),
				own({ id: 'd', name: 'orphan', provider_id: null, model: 'gone-1' })
			])
		});
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: false });
		expect((await row('talker')).textContent).toContain('Tools: none');
		const r = await row('reader');
		expect(r.textContent).toContain('Tools: Read, Grep');
		expect(r.textContent).toContain('Has a system prompt');
		expect(r.textContent).toContain('Model: opus');
		expect((await row('orphan')).textContent).toContain('its provider was deleted');
	});
});

describe('read-only without permission', () => {
	it('lists with no add, edit, delete or switch', async () => {
		stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: false });
		expect(names(await row('mine'))).toEqual([]);
		expect(within(await row('reviewer')).queryByRole('checkbox')).toBeNull();
		expect(screen.queryByRole('button', { name: 'Add a profile' })).toBeNull();
		expect(screen.queryByRole('form')).toBeNull();
	});

	it('offers the controls to a manager, and an edit and delete only on the tier’s own rows', async () => {
		stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		expect(screen.getByRole('button', { name: 'Add a profile' })).toBeTruthy();
		expect(names(await row('mine'))).toEqual(['Editmine', 'Deletemine']);
		const inherited = await row('reviewer');
		expect(names(inherited)).toEqual([]);
		expect(within(inherited).getByRole('checkbox')).toBeTruthy();
	});
});

describe('switch-off', () => {
	it('switches an inherited profile off, and back on, through the registry', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		const box = within(await row('reviewer')).getByRole('checkbox') as HTMLInputElement;
		expect(box.checked).toBe(true);
		await fireEvent.click(box);
		await waitFor(() => expect(reg.setUse).toHaveBeenCalledWith('e1', false));
		await waitFor(async () => expect(within(await row('reviewer')).getByText('Off in this project')).toBeTruthy());
		const off = within(await row('docs')).getByRole('checkbox') as HTMLInputElement;
		expect(off.checked).toBe(false);
		await fireEvent.click(off);
		await waitFor(() => expect(reg.setUse).toHaveBeenCalledWith('e2', true));
	});

	it('shows a refusal and reloads what is stored', async () => {
		const reg = stub({ setUse: vi.fn(async () => { throw problem(403); }) });
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await fireEvent.click(within(await row('reviewer')).getByRole('checkbox'));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to change this project’s profiles.');
		await waitFor(() => expect(reg.effective).toHaveBeenCalledTimes(2));
	});

	it('does not offer the switch on a tier’s own list', async () => {
		stub();
		render(ProjectProfiles, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		expect(within(await row('coder')).queryByRole('checkbox')).toBeNull();
	});
});

describe('adding and editing', () => {
	it('sends the default tools as not sent, with the session’s own model', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'writer' } });
		await fireEvent.input(screen.getByLabelText('Description'), { target: { value: 'Writes docs' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalledTimes(1));
		const body = vi.mocked(reg.create).mock.calls[0][0];
		expect(body).toEqual({ name: 'writer', description: 'Writes docs', system_prompt: '' });
		expect('allowed_tools' in body).toBe(false);
		expect('provider_id' in body).toBe(false);
		expect(await screen.findByText('writer added.')).toBeTruthy();
	});

	it('tells default from none: No tools sends an empty list', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'talker' } });
		expect((screen.getByLabelText('Launch default') as HTMLInputElement).checked).toBe(true);
		expect(screen.getByText(/gets the tools a launch gives it by default/)).toBeTruthy();
		await fireEvent.click(screen.getByLabelText('No tools'));
		expect(screen.getByText(/gets no tools at all/)).toBeTruthy();
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		expect(vi.mocked(reg.create).mock.calls[0][0].allowed_tools).toEqual([]);
	});

	it('sends a listed set of tools, split on lines and commas, and refuses an empty list', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'reader' } });
		await fireEvent.click(screen.getByLabelText('Only these tools'));
		await submit();
		expect((await screen.findByRole('alert')).textContent).toContain('List at least one tool');
		expect(reg.create).not.toHaveBeenCalled();
		await fireEvent.input(screen.getByLabelText('Tools, one per line'), { target: { value: 'Read\n Grep, mcp__wiki__search \n' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		expect(vi.mocked(reg.create).mock.calls[0][0].allowed_tools).toEqual(['Read', 'Grep', 'mcp__wiki__search']);
	});

	it('limits the model picker to the models the chosen provider offers, and sends both', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'big' } });
		expect(screen.queryByLabelText('Model')).toBeNull();
		await waitFor(() => expect(within(screen.getByLabelText('Provider')).getByText('Anthropic (organization)')).toBeTruthy());
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: PROV } });
		const picker = screen.getByLabelText('Model') as HTMLSelectElement;
		expect(picker.tagName).toBe('SELECT');
		expect([...picker.options].map((o) => o.value)).toEqual(['opus', 'sonnet']);
		await fireEvent.change(picker, { target: { value: 'sonnet' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		const body = vi.mocked(reg.create).mock.calls[0][0];
		expect(body.provider_id).toBe(PROV);
		expect(body.model).toBe('sonnet');
		expect(listProjectProviders).toHaveBeenCalledWith(undefined, PROJECT);
	});

	it('types the model for a provider that allows any, and goes back to the session’s own', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'free' } });
		await waitFor(() => expect(within(screen.getByLabelText('Provider')).getByText('Shared (install)')).toBeTruthy());
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: PROV2 } });
		const typed = screen.getByLabelText('Model') as HTMLInputElement;
		expect(typed.tagName).toBe('INPUT');
		await submit();
		expect((await screen.findByRole('alert')).textContent).toContain('Choose a model');
		expect(reg.create).not.toHaveBeenCalled();
		await fireEvent.change(screen.getByLabelText('Provider'), { target: { value: '' } });
		expect(screen.queryByLabelText('Model')).toBeNull();
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		expect('model' in vi.mocked(reg.create).mock.calls[0][0]).toBe(false);
	});

	it('reads the organization’s providers, own and inherited, for an organization profile', async () => {
		stub();
		vi.mocked(listOrganizationProviders).mockResolvedValue([{ id: PROV, name: 'Own', allowed_models: ['m1'] }] as never);
		vi.mocked(listInheritedProviders).mockResolvedValue([{ id: PROV2, name: 'Inst', allowed_models: [] }] as never);
		render(ProjectProfiles, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await row('coder');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await waitFor(() => expect(within(screen.getByLabelText('Provider')).getByText('Inst (install)')).toBeTruthy());
		expect(within(screen.getByLabelText('Provider')).getByText('Own (organization)')).toBeTruthy();
		expect(listOrganizationProviders).toHaveBeenCalledWith(undefined, 'acme');
	});

	it('reads the install providers for an install profile', async () => {
		stub();
		vi.mocked(listInstallProviders).mockResolvedValue([{ id: PROV, name: 'Inst', allowed_models: ['m'] }] as never);
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: true });
		await row('coder');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await waitFor(() => expect(within(screen.getByLabelText('Provider')).getByText('Inst (install)')).toBeTruthy());
	});

	it('says so when the providers cannot be listed', async () => {
		stub();
		vi.mocked(listProjectProviders).mockRejectedValue(problem(403));
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		expect((await screen.findByText(/cannot list the providers here/)).getAttribute('role')).toBe('alert');
	});

	it('refuses a blank name before calling the server', async () => {
		const reg = stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await submit();
		expect((await screen.findByRole('alert')).textContent).toBe('Give the profile a name.');
		expect(reg.create).not.toHaveBeenCalled();
	});

	it('opens an edit with the stored values and replaces the profile', async () => {
		const reg = stub({
			list: vi.fn(async () => [own({ allowed_tools: [], description: 'Writes code', system_prompt: 'Be brief.', provider_id: PROV, model: 'opus' })])
		});
		render(ProjectProfiles, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		vi.mocked(listInheritedProviders).mockResolvedValue([]);
		vi.mocked(listOrganizationProviders).mockResolvedValue([{ id: PROV, name: 'Own', allowed_models: ['opus', 'sonnet'] }] as never);
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Edit/ }));
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('coder');
		expect((screen.getByLabelText('No tools') as HTMLInputElement).checked).toBe(true);
		expect((screen.getByLabelText('System prompt') as HTMLTextAreaElement).value).toBe('Be brief.');
		await fireEvent.input(screen.getByLabelText('System prompt'), { target: { value: 'Be terse.\nBe right.' } });
		await waitFor(() => expect((screen.getByLabelText('Model') as HTMLSelectElement).value).toBe('opus'));
		await submit();
		await waitFor(() => expect(reg.replace).toHaveBeenCalledWith('a1', expect.objectContaining({ name: 'coder', allowed_tools: [], provider_id: PROV, model: 'opus', system_prompt: 'Be terse.\nBe right.' })));
		expect(await screen.findByText('coder saved.')).toBeTruthy();
	});

	it('opens an edit of a null-tools profile on Launch default', async () => {
		stub();
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: true });
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Edit/ }));
		expect((screen.getByLabelText('Launch default') as HTMLInputElement).checked).toBe(true);
		expect((screen.getByLabelText('No tools') as HTMLInputElement).checked).toBe(false);
	});

	it('saves an edit of a null-tools profile without an allowed_tools key', async () => {
		const reg = stub();
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: true });
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Edit/ }));
		await submit();
		await waitFor(() => expect(reg.replace).toHaveBeenCalledTimes(1));
		const body = vi.mocked(reg.replace).mock.calls[0][1];
		expect(body.name).toBe('coder');
		expect('allowed_tools' in body).toBe(false);
	});

	it('closes the form on Cancel', async () => {
		stub();
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('form')).toBeNull();
		expect(screen.getByRole('button', { name: 'Add a profile' })).toBeTruthy();
	});
});

describe('the server’s refusals', () => {
	async function fill(reg: ProfilesRegistry) {
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'dup' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
	}

	it('shows the 422 text and keeps the form open', async () => {
		const reg = stub({ create: vi.fn(async () => { throw problem(422, 'model gpt-9 is not allowed on that provider for this project'); }) });
		await fill(reg);
		const alert = await screen.findByRole('alert');
		expect(alert.textContent).toBe('That profile was not saved: model gpt-9 is not allowed on that provider for this project');
		expect(screen.getByRole('form')).toBeTruthy();
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('dup');
	});

	it('shows the 409 text', async () => {
		const reg = stub({ create: vi.fn(async () => { throw problem(409, 'a profile with that name already exists in this tier'); }) });
		await fill(reg);
		expect((await screen.findByRole('alert')).textContent).toBe('a profile with that name already exists in this tier');
	});

	it('renders the server’s text as text, not markup', async () => {
		const reg = stub({ create: vi.fn(async () => { throw problem(422, '<img src=x onerror=alert(1)>'); }) });
		await fill(reg);
		const alert = await screen.findByRole('alert');
		expect(alert.querySelector('img')).toBeNull();
		expect(alert.textContent).toContain('<img src=x onerror=alert(1)>');
	});

	it('closes the form and reloads on a 404 from an edit', async () => {
		const reg = stub({ replace: vi.fn(async () => { throw problem(404); }) });
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: true });
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Edit/ }));
		await submit();
		await waitFor(() => expect(reg.list).toHaveBeenCalledTimes(2));
		expect(screen.queryByRole('form')).toBeNull();
	});
});

describe('delete', () => {
	it('asks first, then deletes and reloads', async () => {
		const reg = stub();
		render(ProjectProfiles, { scope: { tier: 'install' }, canManage: true });
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Delete/ }));
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(reg.remove).toHaveBeenCalledWith('a1'));
		expect(await screen.findByText('coder deleted.')).toBeTruthy();
	});

	it('does nothing on Cancel, and shows a refused delete', async () => {
		const reg = stub({ remove: vi.fn(async () => { throw problem(403); }) });
		render(ProjectProfiles, { scope: { tier: 'organization', id: 'acme' }, canManage: true });
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(reg.remove).not.toHaveBeenCalled();
		await fireEvent.click(within(await row('coder')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
		expect((await screen.findByRole('alert')).textContent).toBe('You do not have permission to delete this organization’s profiles.');
	});
});

describe('the Advanced limits (IMM-3094)', () => {
	const openAdvanced = () => fireEvent.click(screen.getByRole('button', { name: /Advanced/ }));

	it('sends the three fields, and shows them on the row', async () => {
		const reg = stub({ effective: vi.fn(async () => [eff({ id: 'p1', name: 'mine', tier: 'project', memory_limit: '4Gi', cpu_limit: '2' })]) });
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		expect(within(await row('mine')).getByText('Limits: 4Gi / 2 CPU')).toBeTruthy();
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		const toggle = screen.getByRole('button', { name: /Advanced/ });
		expect(toggle.getAttribute('aria-expanded')).toBe('false');
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'big' } });
		await openAdvanced();
		expect(toggle.getAttribute('aria-expanded')).toBe('true');
		await fireEvent.input(screen.getByLabelText('Memory limit (optional)'), { target: { value: '6Gi' } });
		await fireEvent.input(screen.getByLabelText('Memory request (optional)'), { target: { value: '1Gi' } });
		await fireEvent.input(screen.getByLabelText('CPU limit (optional)'), { target: { value: '1500m' } });
		await submit();
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		expect(vi.mocked(reg.create).mock.calls[0][0]).toMatchObject({ memory_limit: '6Gi', memory_request: '1Gi', cpu_limit: '1500m' });
	});

	it('refuses 9Gi and abc, and shows a 422 from the server', async () => {
		const reg = stub({ create: vi.fn(async () => Promise.reject(problem(422, 'cpu limit is over the most'))) });
		render(ProjectProfiles, { projectID: PROJECT, canManage: true });
		await row('mine');
		await fireEvent.click(screen.getByRole('button', { name: 'Add a profile' }));
		await fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'big' } });
		await openAdvanced();
		await fireEvent.input(screen.getByLabelText('Memory limit (optional)'), { target: { value: '9Gi' } });
		await submit();
		expect((await screen.findByRole('alert')).textContent).toMatch(/over the most allowed, 8Gi/);
		await fireEvent.input(screen.getByLabelText('Memory limit (optional)'), { target: { value: 'abc' } });
		await submit();
		await waitFor(() => expect(screen.getByRole('alert').textContent).toMatch(/not a Kubernetes quantity/));
		expect(reg.create).not.toHaveBeenCalled();
		await fireEvent.input(screen.getByLabelText('Memory limit (optional)'), { target: { value: '4Gi' } });
		await submit();
		await waitFor(() => expect(screen.getByRole('alert').textContent).toContain('cpu limit is over the most'));
	});
});
