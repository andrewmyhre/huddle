import { describe, it, expect, vi, beforeEach } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { ApiError } from '$lib/api';
import { workflowsRegistry, workflowStepOptions, type Workflow, type WorkflowsRegistry } from '$lib/api/workflows';
import { workflowStepsRegistry, type WorkflowStep, type WorkflowStepsRegistry } from '$lib/api/workflowSteps';
import { skillsRegistry } from '$lib/api/skills';
import { profilesRegistry } from '$lib/api/profiles';
import { acme, acmeOwner, contributor, renderTab, user } from '$lib/testing/orgFixtures';

const route = vi.hoisted(() => ({ page: { params: { org: 'acme', workflowID: '11111111-1111-4111-8111-111111111111' } } }));
// The ceiling read (IMM-3094) is the Admin's: anyone else gets no hint, and a test must not reach the network.
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMe: vi.fn().mockResolvedValue(null), getResourceCeiling: vi.fn().mockRejectedValue(new Error('not the Admin')) };
});
vi.mock('$app/state', () => route);

vi.mock('$lib/api/workflows', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowsRegistry: vi.fn(), workflowStepOptions: vi.fn() };
});

vi.mock('$lib/api/workflowSteps', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, workflowStepsRegistry: vi.fn() };
});
vi.mock('$lib/api/skills', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, skillsRegistry: vi.fn() };
});

vi.mock('$lib/api/profiles', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, profilesRegistry: vi.fn() };
});

const registryMock = vi.mocked(workflowsRegistry);
const optionsMock = vi.mocked(workflowStepOptions);
const stepsMock = vi.mocked(workflowStepsRegistry);
const skillsMock = vi.mocked(skillsRegistry);
const profilesMock = vi.mocked(profilesRegistry);

const acmeManager = user([{ domain: `org:${acme.id}`, role: 'Organization Manager' }]);
const workflowManager = user([{ domain: `org:${acme.id}`, role: 'Workflow Manager' }]);
const admin = user([
	{ domain: 'global', role: 'Admin' },
	{ domain: `org:${acme.id}`, role: 'Workflow Manager' }
]);

const flow: Workflow = {
	id: '11111111-1111-4111-8111-111111111111',
	organization_id: acme.id,
	name: 'Issue flow',
	description: 'code, review, ship',
	inputs: [],
	outputs: [],
	sections: [],
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-12-01T00:00:00Z',
	updated_at: '2026-12-01T00:00:00Z'
};

function stub(get: () => Promise<Workflow>): WorkflowsRegistry {
	const reg = { get: vi.fn(get), list: vi.fn(async () => []) } as unknown as WorkflowsRegistry;
	registryMock.mockReturnValue(reg);
	return reg;
}

const oneStep = { id: 's1', name: 'Code', prompt: '', answers: [{ id: 'a1', label: 'done' }], skill: '', position: 0 } as unknown as WorkflowStep;
beforeEach(() => {
	vi.clearAllMocks();
	stepsMock.mockReturnValue({ list: vi.fn(async () => [oneStep]), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowStepsRegistry);
});

describe('one workflow (IMM-2028)', () => {
	it('shows the name, the description and a labelled place for the step graph editor', async () => {
		const reg = stub(async () => flow);
		renderTab(Page, { me: acmeOwner });
		expect(await screen.findByRole('heading', { name: 'Issue flow' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith(acme.id);
		expect(reg.get).toHaveBeenCalledWith(flow.id);
		expect(screen.getByText('code, review, ship')).toBeTruthy();
		const steps = screen.getByRole('region', { name: 'Steps' });
		expect(steps.getAttribute('data-slot')).toBe('workflow-steps');
		expect(screen.getByRole('link', { name: 'Back to workflows' }).getAttribute('href')).toBe('/orgs/acme/workflows');
	});

	it('mounts the step editor in the Steps section, over this workflow, with controls for a manager and none for a reader', async () => {
		stub(async () => flow);
		const org = renderTab(Page, { me: acmeOwner });
		const steps = await screen.findByRole('region', { name: 'Steps' });
		await fireEvent.click(within(steps).getByRole('button', { name: 'List' }));
		expect(stepsMock).toHaveBeenCalledWith(acme.id, flow.id);
		expect(await within(steps).findByText('Code', { selector: '.name' })).toBeTruthy();
		expect(within(steps).getByRole('button', { name: 'Add a step' })).toBeTruthy();
		org.unmount();
		renderTab(Page, { me: acmeManager });
		const readOnly = await screen.findByRole('region', { name: 'Steps' });
		await fireEvent.click(within(readOnly).getByRole('button', { name: 'List' }));
		expect(await within(readOnly).findByText('Code', { selector: '.name' })).toBeTruthy();
		expect(within(readOnly).queryByRole('button', { name: /^(Add a step|Edit|Move|Delete)/ })).toBeNull();
	});

	it('offers the organization’s skills to someone who may read them and the install’s to a global Admin, and nothing to a Workflow Manager', async () => {
		const lists: Record<string, string[]> = { organization: ['org-skill'], install: ['install-skill'] };
		skillsMock.mockImplementation(((scope: { tier: string }) => ({ list: vi.fn(async () => lists[scope.tier].map((name) => ({ name }))) })) as never);
		const plists: Record<string, string[]> = { organization: ['org-profile'], install: ['install-profile'] };
		profilesMock.mockImplementation(((scope: { tier: string }) => ({ list: vi.fn(async () => plists[scope.tier].map((name) => ({ name }))) })) as never);
		stub(async () => flow);
		const names = async (me: ReturnType<typeof user>) => {
			skillsMock.mockClear();
			const r = renderTab(Page, { me });
			const steps = await screen.findByRole('region', { name: 'Steps' });
			await fireEvent.click(within(steps).getByRole('button', { name: 'List' }));
			await within(steps).findByText('Code', { selector: '.name' });
			await fireEvent.click(within(steps).getByRole('button', { name: 'Add a step' }));
			await new Promise((res) => setTimeout(res, 20));
			const out = [...document.querySelectorAll('#step-skill option, #step-profile option')].map((o) => o.getAttribute('value')).filter((v) => v && v !== '__other__');
			r.unmount();
			return out;
		};
		expect(await names(acmeOwner)).toEqual(['org-skill', 'org-profile']);
		expect(skillsMock).toHaveBeenCalledWith({ tier: 'organization', id: acme.id });
		expect(await names(admin)).toEqual(['install-skill', 'install-profile']);
		expect(await names(workflowManager)).toEqual([]);
		expect(skillsMock).not.toHaveBeenCalled();
		expect(profilesMock).toHaveBeenCalledWith({ tier: 'organization', id: acme.id });
	});

	it('offers a Workflow Manager the names-only step options, without asking the skill or profile lists (IMM-3107)', async () => {
		optionsMock.mockResolvedValue({ skills: ['org-skill', 'install-skill'], profiles: ['fast'] });
		skillsMock.mockClear();
		profilesMock.mockClear();
		stub(async () => flow);
		const r = await openAdd(workflowManager);
		expect(optionsMock).toHaveBeenCalledWith(acme.id);
		expect(skillOptions()).toContain('org-skill');
		expect(skillOptions()).toContain('install-skill');
		expect([...document.querySelectorAll('#step-profile option')].map((o) => o.textContent)).toContain('fast');
		expect(skillsMock).not.toHaveBeenCalled();
		expect(profilesMock).not.toHaveBeenCalled();
		r.unmount();
	});

	async function openAdd(me: ReturnType<typeof user>) {
		const r = renderTab(Page, { me });
		const steps = await screen.findByRole('region', { name: 'Steps' });
		await fireEvent.click(within(steps).getByRole('button', { name: 'List' }));
		await within(steps).findByText('Code', { selector: '.name' });
		await fireEvent.click(within(steps).getByRole('button', { name: 'Add a step' }));
		await new Promise((res) => setTimeout(res, 20));
		return r;
	}
	const skillOptions = () => [...document.querySelectorAll('#step-skill option')].map((o) => o.textContent);

	it('does not ask the install tier of an Organization Admin who is not a global Admin, and marks no install-level value', async () => {
		skillsMock.mockImplementation(((scope: { tier: string }) => ({ list: vi.fn(async () => (scope.tier === 'organization' ? [{ name: 'org-skill' }] : [{ name: 'coder' }])) })) as never);
		profilesMock.mockImplementation((() => ({ list: vi.fn(async () => []) })) as never);
		stepsMock.mockReturnValue({ list: vi.fn(async () => [{ ...oneStep, skill: 'coder' }]), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowStepsRegistry);
		stub(async () => flow);
		const r = renderTab(Page, { me: acmeOwner });
		const steps = await screen.findByRole('region', { name: 'Steps' });
		await fireEvent.click(within(steps).getByRole('button', { name: 'List' }));
		await within(steps).findByText('Code', { selector: '.name' });
		await fireEvent.click(within(steps).getByRole('button', { name: /Edit/ }));
		await new Promise((res) => setTimeout(res, 20));
		expect(skillsMock).not.toHaveBeenCalledWith({ tier: 'install' });
		expect(skillOptions()).toContain('coder');
		expect(skillOptions().join()).not.toContain('not in this organization');
		r.unmount();
	});

	it('shows the names of the tier that answered, unmarked, when the other is rejected', async () => {
		skillsMock.mockImplementation(((scope: { tier: string }) => ({ list: vi.fn(async () => (scope.tier === 'organization' ? Promise.reject(new Error('403')) : [{ name: 'install-skill' }])) })) as never);
		profilesMock.mockImplementation((() => ({ list: vi.fn(async () => []) })) as never);
		stepsMock.mockReturnValue({ list: vi.fn(async () => [{ ...oneStep, skill: 'mine' }]), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowStepsRegistry);
		stub(async () => flow);
		const both = user([
			{ domain: 'global', role: 'Admin' },
			{ domain: `org:${acme.id}`, role: 'Organization Owner' }
		]);
		const r = renderTab(Page, { me: both });
		const steps = await screen.findByRole('region', { name: 'Steps' });
		await fireEvent.click(within(steps).getByRole('button', { name: 'List' }));
		await within(steps).findByText('Code', { selector: '.name' });
		await fireEvent.click(within(steps).getByRole('button', { name: /Edit/ }));
		await new Promise((res) => setTimeout(res, 20));
		expect(skillOptions()).toContain('install-skill');
		expect(skillOptions().join()).not.toContain('not in this organization');
		r.unmount();
	});

	it('marks an unknown value when both tiers are read', async () => {
		skillsMock.mockImplementation(((scope: { tier: string }) => ({ list: vi.fn(async () => [{ name: scope.tier }]) })) as never);
		profilesMock.mockImplementation((() => ({ list: vi.fn(async () => []) })) as never);
		stepsMock.mockReturnValue({ list: vi.fn(async () => [{ ...oneStep, skill: 'mine' }]), create: vi.fn(), patch: vi.fn(), remove: vi.fn() } as unknown as WorkflowStepsRegistry);
		stub(async () => flow);
		const both = user([
			{ domain: 'global', role: 'Admin' },
			{ domain: `org:${acme.id}`, role: 'Organization Owner' }
		]);
		const r = renderTab(Page, { me: both });
		const steps = await screen.findByRole('region', { name: 'Steps' });
		await fireEvent.click(within(steps).getByRole('button', { name: 'List' }));
		await within(steps).findByText('Code', { selector: '.name' });
		await fireEvent.click(within(steps).getByRole('button', { name: /Edit/ }));
		await new Promise((res) => setTimeout(res, 20));
		expect(skillOptions()).toContain('mine (not in this organization)');
		r.unmount();
	});

	it('shows no description line for a workflow without one', async () => {
		stub(async () => ({ ...flow, description: '' }));
		renderTab(Page, { me: acmeOwner });
		await screen.findByRole('heading', { name: 'Issue flow' });
		expect(document.querySelector('.description')).toBeNull();
	});

	it.each([404, 422])('says there is no such workflow for a %i', async (status) => {
		stub(async () => Promise.reject(new ApiError(status, 'x')));
		renderTab(Page, { me: acmeOwner });
		expect(await screen.findByRole('heading', { name: 'Not found' })).toBeTruthy();
		expect(screen.getByRole('link', { name: 'Back to workflows' })).toBeTruthy();
	});

	it('says the load failed for any other error', async () => {
		stub(async () => Promise.reject(new ApiError(500, 'x')));
		renderTab(Page, { me: acmeOwner });
		expect((await screen.findByRole('alert')).textContent).toContain('Could not load the workflow');
	});

	it('says what it needs, and loads nothing, to someone who cannot read workflows', () => {
		const reg = stub(async () => flow);
		renderTab(Page, { me: contributor });
		expect(screen.getByRole('alert').textContent).toContain('needs a Workflow Manager');
		expect(reg.get).not.toHaveBeenCalled();
	});
});

describe('export as YAML (IMM-3083)', () => {
	const exportStub = (exportYaml: WorkflowsRegistry['exportYaml']) => {
		const reg = { get: vi.fn(async () => flow), list: vi.fn(async () => []), exportYaml: vi.fn(exportYaml) } as unknown as WorkflowsRegistry;
		registryMock.mockReturnValue(reg);
		return reg;
	};

	it('shows Export YAML to a reader, and nothing to someone who may not read workflows', async () => {
		exportStub(async () => ({ filename: 'issue-flow.yaml', file: new Blob(['version: 1\n']) }));
		const r = renderTab(Page, { me: acmeManager });
		expect(await screen.findByRole('button', { name: 'Export YAML' })).toBeTruthy();
		r.unmount();
		renderTab(Page, { me: contributor });
		expect(await screen.findByText(/needs a Workflow Manager/)).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Export YAML' })).toBeNull();
	});

	it('links to the new editor for this workflow (IMM-3184)', async () => {
		exportStub(async () => ({ filename: 'issue-flow.yaml', file: new Blob(['version: 1\n']) }));
		renderTab(Page, { me: acmeManager });
		const link = await screen.findByRole('link', { name: 'Try the new editor (preview)' });
		expect(link.getAttribute('href')).toBe(`/orgs/acme/workflows/${flow.id}/editor`);
	});

	it('downloads the file under the filename the server gives', async () => {
		const reg = exportStub(async () => ({ filename: 'issue-flow.yaml', file: new Blob(['version: 1\n']) }));
		const createObjectURL = vi.fn(() => 'blob:export');
		const realCreate = URL.createObjectURL;
		const realRevoke = URL.revokeObjectURL;
		URL.createObjectURL = createObjectURL;
		URL.revokeObjectURL = vi.fn();
		const downloads: string[] = [];
		const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(function (this: HTMLAnchorElement) {
			downloads.push(`${this.download}|${this.href}`);
		});
		try {
			renderTab(Page, { me: acmeManager });
			await fireEvent.click(await screen.findByRole('button', { name: 'Export YAML' }));
			await waitFor(() => expect(downloads).toHaveLength(1));
			expect(reg.exportYaml).toHaveBeenCalledWith(flow.id);
			expect(downloads).toEqual(['issue-flow.yaml|blob:export']);
			expect(createObjectURL).toHaveBeenCalledTimes(1);
		} finally {
			click.mockRestore();
			URL.createObjectURL = realCreate;
			URL.revokeObjectURL = realRevoke;
		}
	});

	it('says why an export is refused, in the server’s words of the role', async () => {
		exportStub(async () => {
			throw new ApiError(403, 'x');
		});
		renderTab(Page, { me: acmeManager });
		await fireEvent.click(await screen.findByRole('button', { name: 'Export YAML' }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to read');
	});
});
