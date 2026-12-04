import { describe, it, expect, vi, beforeEach } from 'vitest';
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { render, screen, fireEvent, waitFor, within, cleanup } from '@testing-library/svelte';
import Page from './+page.svelte';
import { leftPane } from '$lib/leftPane.svelte';
import { orgSelection } from '$lib/orgSelection.svelte';
import { orgFilter } from '$lib/orgFilter.svelte';
import {
	listProjects,
	createOrganizationProject,
	listOrganizations,
	patchProject,
	deleteProject,
	leaveProject,
	listOrganizationProviders,
	listOrganizationProviderModels,
	listProjectTokens,
	rotateProjectToken,
	listProjectSecrets,
	listProjectSecretAudit,
	listProjectEgress,
	listDiscoveredEgress,
	listEgressFloor,
	getProjectInternetEgress,
	listProjectImages,
	listProjectImageCatalog,
	getMe,
	ApiError,
	type Organization,
	type Project,
	type Provider,
	type Me
} from '$lib/api';

import { fakeRoute } from '$lib/testing/fakePage.svelte';
import { listMcpServers } from '$lib/api/mcpServers';
import { skillsRegistry, type SkillsRegistry } from '$lib/api/skills';
import { profilesRegistry, type ProfilesRegistry } from '$lib/api/profiles';
import { getHuddleMail } from '$lib/api/huddleMail';
import { listProjectIntegrations, listIntegrationCandidates } from '$lib/api/integrations';
import { beforeNavigate } from '$app/navigation';

// The edit page lives in the URL (?edit=&tab=): a fake page whose goto moves it.
vi.mock('$lib/api/mcpServers', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listMcpServers: vi.fn(async () => []) };
});
vi.mock('$lib/api/skills', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, skillsRegistry: vi.fn() };
});
vi.mock('$lib/api/profiles', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, profilesRegistry: vi.fn() };
});
vi.mock('$lib/api/integrations', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listProjectIntegrations: vi.fn(), listIntegrationCandidates: vi.fn() };
});
vi.mock('$lib/api/huddleMail', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getHuddleMail: vi.fn(() => new Promise(() => {})), setHuddleMail: vi.fn() };
});
vi.mock('$app/state', async () => ({ page: (await import('$lib/testing/fakePage.svelte')).fakeRoute.page }));
vi.mock('$app/navigation', async () => ({
	goto: (to: string, o?: { replaceState?: boolean }) => fakeRoute.goto(to, o),
	beforeNavigate: vi.fn()
}));

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjects: vi.fn(),
		createOrganizationProject: vi.fn(),
		listOrganizations: vi.fn(),
		patchProject: vi.fn(),
		deleteProject: vi.fn(),
		leaveProject: vi.fn(),
		listOrganizationProviders: vi.fn(),
		listOrganizationProviderModels: vi.fn(),
		listProjectTokens: vi.fn(),
		rotateProjectToken: vi.fn(),
		listProjectSecrets: vi.fn(),
		listProjectSecretAudit: vi.fn(),
		listProjectEgress: vi.fn(),
		listDiscoveredEgress: vi.fn(),
		listEgressFloor: vi.fn(),
		getProjectInternetEgress: vi.fn(),
		listProjectImages: vi.fn(),
		listProjectImageCatalog: vi.fn(),
		getMe: vi.fn()
	};
});

// vi.mock swaps the runtime implementations, but the imported bindings keep
// their original (non-mock) types. vi.mocked() restores the mock types.
const listProjectsMock = vi.mocked(listProjects);
const createOrgProjectMock = vi.mocked(createOrganizationProject);
const listOrganizationsMock = vi.mocked(listOrganizations);
const patchProjectMock = vi.mocked(patchProject);
const deleteProjectMock = vi.mocked(deleteProject);
const listProvidersMock = vi.mocked(listOrganizationProviders);
const listProviderModelsMock = vi.mocked(listOrganizationProviderModels);
const getMeMock = vi.mocked(getMe);
const listProjectTokensMock = vi.mocked(listProjectTokens);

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

const research: Project = {
	id: '33333333-3333-4333-8333-333333333333',
	name: 'Research',
	slug: 'research',
	organization_id: '00000000-0000-4000-8000-000000000001',
	organization_slug: 'default',
	allowed_providers: null,
	created_by: '100000000000000000001',
	default: null,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const ops: Project = {
	...research,
	id: '44444444-4444-4444-8444-444444444444',
	name: 'Ops',
	slug: 'ops',
	allowed_providers: [{ provider_id: anthropic.id, models: ['claude-3-opus'] }]
};

const defaultOrg: Organization = {
	id: '00000000-0000-4000-8000-000000000001',
	name: 'Default',
	slug: 'default',
	created_by: 'system',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const robin: Me = {
	id: '100000000000000000001',
	name: 'Robin Vale',
	email: 'robin@example.com',
	avatar: 'https://lh3.googleusercontent.com/a/robin',
	// The operator as migration 000030 leaves it: the global Admin, and Owner
	// of the organization (IMM-2254). The Admin binding alone reads and writes
	// no project.
	roles: [
		{ role: 'Admin', domain: 'global' },
		{ role: 'Organization Owner', domain: 'org:00000000-0000-4000-8000-000000000001' }
	],
	multiple_organizations: false
};

const viewer: Me = { ...robin, roles: [{ role: 'Viewer', domain: 'global' }] };

// An Organization Manager in the default organization may create and change
// its projects and holds Providers: Read there (IMM-2243).
const manager: Me = {
	...robin,
	roles: [{ role: 'Organization Manager', domain: 'org:00000000-0000-4000-8000-000000000001' }]
};

const stockImage = {
	id: '00000000-0000-4000-8000-000000000001',
	name: 'Stock harness',
	description: '',
	reference: '192.168.77.10:30500/huddle-go-harness-claude:abc',
	builtin: true,
	default: true,
	allowed_by: 'system',
	allowed_at: '2026-11-19T00:00:00Z'
};
const codingImage = { ...stockImage, id: 'img-coding', name: 'coding', builtin: false, default: false };

beforeEach(() => {
	vi.clearAllMocks();
	leftPane.clear();
	orgSelection.clear();
	orgFilter.reset();
	try {
		localStorage.clear();
	} catch {
		// no store
	}
	fakeRoute.reset('https://huddle.test/projects');
	listProjectsMock.mockResolvedValue([]);
	createOrgProjectMock.mockResolvedValue(research);
	listOrganizationsMock.mockResolvedValue([defaultOrg]);
	patchProjectMock.mockResolvedValue(research);
	deleteProjectMock.mockResolvedValue(undefined);
	vi.mocked(leaveProject).mockResolvedValue(undefined);
	listProvidersMock.mockResolvedValue([anthropic]);
	listProviderModelsMock.mockResolvedValue([]);
	getMeMock.mockResolvedValue(robin);
	listProjectTokensMock.mockResolvedValue([]);
	vi.mocked(listProjectSecrets).mockResolvedValue([]);
	vi.mocked(listProjectSecretAudit).mockResolvedValue([]);
	vi.mocked(listProjectEgress).mockResolvedValue([]);
	vi.mocked(listDiscoveredEgress).mockResolvedValue([]);
	vi.mocked(getProjectInternetEgress).mockResolvedValue({ enabled: false });
	vi.mocked(listEgressFloor).mockResolvedValue([]);
	vi.mocked(listProjectImages).mockResolvedValue({ images: [stockImage, codingImage], default_image_id: stockImage.id });
	vi.mocked(listProjectImageCatalog).mockResolvedValue([]);
});

describe('projects page', () => {
	it('lists projects with name, slug and provider summary', async () => {
		listProjectsMock.mockResolvedValue([research, ops]);
		render(Page);

		expect(await screen.findByText('Research')).toBeTruthy();
		expect(screen.getByText('Ops')).toBeTruthy();
		expect(screen.getByText('research')).toBeTruthy();
		expect(screen.getByText('All providers')).toBeTruthy();
		expect(screen.getByText('1 provider')).toBeTruthy();
	});

	it('shows the empty state when there are no projects', async () => {
		render(Page);

		expect(await screen.findByText(/No projects yet/)).toBeTruthy();
	});

	it('shows a 403 as an inline message, not a crash', async () => {
		listProjectsMock.mockRejectedValue(new ApiError(403, 'GET /api/v1/projects'));
		render(Page);

		expect(await screen.findByText('You do not have permission to view projects.')).toBeTruthy();
	});

	it('shows a generic message for other list failures', async () => {
		listProjectsMock.mockRejectedValue(new ApiError(503, 'GET /api/v1/projects'));
		render(Page);

		expect(await screen.findByText('Could not load projects. Please try again.')).toBeTruthy();
	});

	it('creates a project from the add form and returns to the list', async () => {
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		expect(await screen.findByRole('heading', { name: 'Add a project' })).toBeTruthy();

		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Research' } });
		fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'research' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		await waitFor(() => expect(createOrgProjectMock).toHaveBeenCalledTimes(1));
		// In the one organization there is, through its own route. Providers
		// left at the default, so the key is omitted (it means the same thing
		// and needs no Providers: Read).
		expect(createOrgProjectMock.mock.calls[0][1]).toBe(defaultOrg.id);
		expect(createOrgProjectMock.mock.calls[0][2]).toStrictEqual({ name: 'Research', slug: 'research' });
		// Back on the list, reloaded with the new project included.
		expect(await screen.findByRole('heading', { name: 'Projects' })).toBeTruthy();
		expect(screen.getByRole('button', { name: 'Add project' })).toBeTruthy();
	});

	it('reports a 409 from create as "already exists" and keeps the form', async () => {
		createOrgProjectMock.mockRejectedValue(new ApiError(409, 'POST /api/v1/orgs/default/projects'));
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Research' } });
		fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'research' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect(await screen.findByText('A project with that name or slug already exists.')).toBeTruthy();
		// Still in the form, with the values typed kept.
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Research');
	});

	it('prefills the edit form and patches the project by id', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		const heading = await screen.findByRole('heading', { name: 'Edit Research' });
		expect(heading).toBeTruthy();
		// The slug is fixed once created: shown, not editable. The Tokens
		// section shows it too, as the value to put in a path (IMM-2179).
		const shown = screen.getAllByText('research');
		expect(shown.some((el) => el.classList.contains('slug-fixed'))).toBe(true);
		expect(screen.getByTestId('project-slug').textContent).toBe('research');
		expect(screen.queryByLabelText('Slug')).toBeNull();
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Research');

		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchProjectMock).toHaveBeenCalledTimes(1));
		// The providers were not touched, so they are not sent.
		expect(patchProjectMock.mock.calls[0][1]).toBe(research.id);
		expect(patchProjectMock.mock.calls[0][2]).toStrictEqual({ name: 'Research' });
		expect(await screen.findByRole('heading', { name: 'Projects' })).toBeTruthy();
	});

	it('shows the Tokens section in a project settings view', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		fireEvent.click(await screen.findByRole('tab', { name: 'Tokens' }));
		expect(await screen.findByRole('heading', { name: 'Tokens' })).toBeTruthy();
		await waitFor(() => expect(listProjectTokensMock).toHaveBeenCalledWith(undefined, research.id));
	});

	it('offers Rotate on a project token, confirms in the page and shows the new secret once (IMM-2842)', async () => {
		listProjectsMock.mockResolvedValue([research]);
		const t = { id: 't1', name: 'backend', role: 'Agent Client', permissions: [], status: 'active', created_by: 'u', created_at: '2026-11-01T00:00:00Z', last_used_at: null, expires_at: null, revoked_at: null, rotated_at: null } as never;
		listProjectTokensMock.mockResolvedValue([t]);
		vi.mocked(rotateProjectToken).mockResolvedValue({ token: { ...(t as object), name: 'backend-2' } as never, secret: 'hgo_' + 'C'.repeat(43), previous: t });
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		fireEvent.click(await screen.findByRole('tab', { name: 'Tokens' }));
		fireEvent.click(await screen.findByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotateProjectToken).toHaveBeenCalledWith(undefined, research.id, 't1'));
		expect((await screen.findByRole('region', { name: 'New token secret' })).textContent).toContain('You will not see it again');
	});

	it('sends allowed_providers when an Admin changes them', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		await screen.findByRole('heading', { name: 'Edit Research' });
		await waitFor(() => expect((screen.getByLabelText('Choose providers') as HTMLInputElement).disabled).toBe(false));
		fireEvent.click(screen.getByLabelText('Choose providers'));
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));

		await waitFor(() => expect(patchProjectMock).toHaveBeenCalledTimes(1));
		expect(patchProjectMock.mock.calls[0][2]).toStrictEqual({
			name: 'Research',
			allowed_providers: [{ provider_id: anthropic.id }]
		});
	});

	it("asks for the project's own organization's providers, not the flat route", async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		await waitFor(() => expect(listProvidersMock).toHaveBeenCalledWith(undefined, research.organization_id));
		expect(listProvidersMock).toHaveBeenCalledTimes(1);
	});

	it('never sends allowed_providers once the API refuses the list (a stale /me), and creates without them', async () => {
		listProvidersMock.mockRejectedValue(new ApiError(403, 'GET /api/v1/orgs/x/providers'));
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		expect(await screen.findByText('You need access to the organization providers to change them here.')).toBeTruthy();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Research' } });
		fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'research' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		await waitFor(() => expect(createOrgProjectMock).toHaveBeenCalledTimes(1));
		expect(createOrgProjectMock.mock.calls[0][2]).toStrictEqual({ name: 'Research', slug: 'research' });
	});

	it("shows the API's problem detail rather than the raw operation", async () => {
		listProjectsMock.mockResolvedValue([research]);
		patchProjectMock.mockRejectedValue(
			new ApiError(422, `PATCH /api/v1/projects/${research.id}`, {
				type: 'about:blank',
				title: 'Unprocessable Entity',
				detail: 'validation failed',
				errors: [{ location: 'body.name', message: 'expected length >= 1' }]
			})
		);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		fireEvent.click(await screen.findByRole('button', { name: 'Save' }));

		expect(await screen.findByText('validation failed: body.name: expected length >= 1')).toBeTruthy();
		expect(screen.queryByText(/answered 422/)).toBeNull();
	});

	it('asks before deleting, and deletes on confirm', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Delete' }));
		expect(await screen.findByRole('alertdialog')).toBeTruthy();
		expect(deleteProjectMock).not.toHaveBeenCalled();

		fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();

		fireEvent.click(screen.getByRole('button', { name: 'Delete' }));
		await screen.findByRole('alertdialog');
		// The list refetch after the delete comes back empty.
		listProjectsMock.mockResolvedValue([]);
		fireEvent.click(screen.getByRole('button', { name: 'Remove' }));
		await waitFor(() => {
			expect(deleteProjectMock).toHaveBeenCalledWith(undefined, research.id);
		});
		expect(await screen.findByText(/No projects yet/)).toBeTruthy();
	});

	it('Escape closes the Remove dialog and deletes nothing (IMM-2803)', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);
		const opener = await screen.findByRole('button', { name: 'Delete' });
		opener.focus();
		fireEvent.click(opener);
		fireEvent.keyDown(await screen.findByRole('alertdialog', { name: 'Remove “Research”?' }), { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteProjectMock).not.toHaveBeenCalled();
		expect(document.activeElement).toBe(opener);
	});

	it('shows a refused delete on the list', async () => {
		listProjectsMock.mockResolvedValue([research]);
		deleteProjectMock.mockRejectedValue(new ApiError(403, `DELETE /api/v1/projects/${research.id}`));
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Delete' }));
		await screen.findByRole('alertdialog');
		fireEvent.click(screen.getByRole('button', { name: 'Remove' }));

		// The dialog closes once the refusal is in; then the message must be on
		// the list view (a plain assertion, so a missing render fails fast).
		await waitFor(() => expect(deleteProjectMock).toHaveBeenCalledTimes(1));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(screen.queryByRole('alert')?.textContent).toBe('You do not have permission to do that.');
		// Still on the list, with the project kept.
		expect(screen.getByText('Research')).toBeTruthy();
	});

	describe('Leave project (IMM-2764)', () => {
		const member: Me = { ...robin, roles: [{ role: 'Contributor', domain: research.id }] };

		it('shows only to someone with a binding in that project', async () => {
			getMeMock.mockResolvedValue(member);
			listProjectsMock.mockResolvedValue([research, ops]);
			render(Page);
			await screen.findByText('Ops');
			// One button: for Research, where the binding is, not for Ops.
			expect(screen.getAllByRole('button', { name: /^Leave / })).toHaveLength(1);
			const row = screen.getByText('Research').closest('li') as HTMLElement;
			expect(within(row).getByRole('button', { name: 'Leave Research' })).toBeTruthy();
		});

		it('is not offered for an organization-level role', async () => {
			listProjectsMock.mockResolvedValue([research]);
			render(Page);
			await screen.findByText('Research');
			expect(screen.queryByRole('button', { name: /^Leave / })).toBeNull();
		});

		it('Escape closes the Leave dialog and leaves nothing', async () => {
			getMeMock.mockResolvedValue(member);
			listProjectsMock.mockResolvedValue([research]);
			render(Page);
			fireEvent.click(await screen.findByRole('button', { name: 'Leave Research' }));
			fireEvent.keyDown(await screen.findByRole('alertdialog', { name: 'Leave “Research”?' }), { key: 'Escape' });
			expect(screen.queryByRole('alertdialog')).toBeNull();
			expect(vi.mocked(leaveProject)).not.toHaveBeenCalled();
		});

		it('asks first, then leaves and refreshes', async () => {
			getMeMock.mockResolvedValue(member);
			listProjectsMock.mockResolvedValue([research]);
			render(Page);
			fireEvent.click(await screen.findByRole('button', { name: 'Leave Research' }));
			await screen.findByRole('alertdialog', { name: 'Leave “Research”?' });
			expect(vi.mocked(leaveProject)).not.toHaveBeenCalled();
			fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
			expect(screen.queryByRole('alertdialog')).toBeNull();

			fireEvent.click(screen.getByRole('button', { name: 'Leave Research' }));
			await screen.findByRole('alertdialog');
			listProjectsMock.mockResolvedValue([]);
			getMeMock.mockResolvedValue({ ...member, roles: [] });
			fireEvent.click(screen.getByRole('button', { name: 'Leave' }));
			await waitFor(() => expect(vi.mocked(leaveProject)).toHaveBeenCalledWith(undefined, research.id));
			expect(await screen.findByText(/No projects yet/)).toBeTruthy();
		});
	});

	it('hides add, edit and delete from a user without project write access', async () => {
		getMeMock.mockResolvedValue(viewer);
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		expect(await screen.findByText('Research')).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Add project' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	it('makes the providers read-only in the add form when they fail to load', async () => {
		listProvidersMock.mockRejectedValue(new ApiError(503, 'GET /api/v1/orgs/x/providers'));
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		expect(await screen.findByText('Could not load providers, so they cannot be changed here.')).toBeTruthy();
		expect(screen.queryByLabelText('Choose providers')).toBeNull();
	});

	it("offers an all-models provider's upstream models in the picker", async () => {
		const local: Provider = { ...anthropic, id: '55555555-5555-4555-8555-555555555555', name: 'Local', allowed_models: [] };
		listProvidersMock.mockResolvedValue([local]);
		listProviderModelsMock.mockResolvedValue(['llama3']);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		await waitFor(() => expect((screen.getByLabelText('Choose providers') as HTMLInputElement).disabled).toBe(false));
		fireEvent.click(screen.getByLabelText('Choose providers'));

		await waitFor(() => expect(screen.getByLabelText('Model for Local').tagName).toBe('SELECT'));
		expect(listProviderModelsMock).toHaveBeenCalledWith(undefined, defaultOrg.id, local.id);
		expect(screen.getByRole('option', { name: 'llama3' })).toBeTruthy();
	});
});
describe('projects page with organizations (IMM-2185)', () => {
	const acme: Organization = { ...defaultOrg, id: '00000000-0000-4000-8000-000000000002', name: 'Acme', slug: 'acme', created_by: 'u' };
	const acmeOps: Project = { ...ops, organization_id: acme.id, organization_slug: 'acme' };
	const acmeManager: Me = {
		...robin,
		roles: [{ role: 'Organization Manager', domain: `org:${acme.id}` }],
		multiple_organizations: true
	};
	// The operator owns both organizations (000030), so it may choose between them.
	const multi: Me = { ...robin, roles: [...robin.roles, { role: 'Organization Owner', domain: `org:${acme.id}` }], multiple_organizations: true };

	it('uses the long form for a caller in one organization of several', async () => {
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme]);
		listProjectsMock.mockResolvedValue([acmeOps]);
		render(Page);

		// Found by its name alone, so a short-form link fails on its href, not on the lookup.
		const link = await screen.findByRole('link', { name: 'Ops' });
		// Add project appears once /me has answered, in the same update as the form.
		await screen.findByRole('button', { name: 'Add project' });
		expect(link.getAttribute('href')).toBe(`/projects/${acmeOps.slug}?org=${acmeOps.organization_slug}`);
		expect(screen.getByRole('list', { name: 'Projects in Acme' })).toBeTruthy();
	});

	it('links a project in the short form with one organization, ungrouped', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);

		expect((await screen.findByRole('link', { name: 'Research' })).getAttribute('href')).toBe(`/projects/${research.slug}?org=${research.organization_slug}`);
		expect(screen.queryByLabelText('Organization')).toBeNull();
		expect(screen.queryByRole('link', { name: 'Default' })).toBeNull();
	});

	it('groups by organization with several, links in the long form, and filters', async () => {
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		listProjectsMock.mockResolvedValue([research, acmeOps]);
		render(Page);

		const acmeList = await screen.findByRole('list', { name: 'Projects in Acme' });
		expect(within(acmeList).getByRole('link', { name: 'Ops' }).getAttribute('href')).toBe(`/projects/${acmeOps.slug}?org=${acmeOps.organization_slug}`);
		const defaultList = screen.getByRole('list', { name: 'Projects in Default' });
		expect(within(defaultList).getByRole('link', { name: 'Research' }).getAttribute('href')).toBe(
			`/projects/${research.slug}?org=${research.organization_slug}`
		);
		expect(screen.getByRole('link', { name: 'Acme' }).getAttribute('href')).toBe('/orgs/acme');

		// Not loaded into the menu yet: every organization shows, and the filter is the shared combobox, not a native select.
		expect(screen.queryByRole('combobox', { name: 'Organization' })).toBeNull();
		expect(screen.getByRole('button', { name: 'Showing: All Organizations' })).toBeTruthy();
	});

	describe('one org picker (IMM-2793)', () => {
		beforeEach(() => {
			getMeMock.mockResolvedValue(multi);
			listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
			listProjectsMock.mockResolvedValue([research, acmeOps]);
			orgSelection.load('u', [acme, defaultOrg]);
			orgSelection.select(acme.id);
		});

		it('defaults to the working organization, and says so', async () => {
			render(Page);
			await screen.findByRole('list', { name: 'Projects in Acme' });
			expect(screen.queryByRole('list', { name: 'Projects in Default' })).toBeNull();
			expect(screen.getByText('Working in:').textContent).toBe('Working in: Acme');
			expect(screen.getByText('Showing:')).toBeTruthy();
			expect(screen.getByRole('button', { name: 'Showing: Acme' })).toBeTruthy();
			expect(document.querySelector('select#org-filter')).toBeNull();
		});

		it('widens to All organizations as a view filter, persisted, without changing the working organization', async () => {
			render(Page);
			await screen.findByRole('list', { name: 'Projects in Acme' });
			await fireEvent.click(screen.getByRole('button', { name: 'Showing: Acme' }));
			await fireEvent.click(screen.getByRole('option', { name: 'All Organizations' }));
			await screen.findByRole('list', { name: 'Projects in Default' });
			expect(screen.getByRole('list', { name: 'Projects in Acme' })).toBeTruthy();
			expect(screen.getByRole('button', { name: 'Showing: All Organizations' })).toBeTruthy();
			expect(orgSelection.selected?.id).toBe(acme.id);
			expect(screen.getByText('Working in:').textContent).toBe('Working in: Acme');
			// The same persistence as the Sessions popout: the shared filter holds it.
			expect(orgFilter.scope('u', acme.id, [acme.id, defaultOrg.id])).toBe('all');
		});

		it('reads the filter the Sessions popout set, and is voided by switching the working organization', async () => {
			orgFilter.choose('u', acme.id, 'all');
			render(Page);
			await screen.findByRole('list', { name: 'Projects in Default' });
			orgSelection.select(defaultOrg.id);
			await waitFor(() => expect(screen.queryByRole('list', { name: 'Projects in Acme' })).toBeNull());
			expect(screen.getByRole('list', { name: 'Projects in Default' })).toBeTruthy();
		});
	});

	it("lets an Organization Manager change only its organization's projects", async () => {
		getMeMock.mockResolvedValue(acmeManager);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		listProjectsMock.mockResolvedValue([research, acmeOps]);
		render(Page);

		const acmeList = await screen.findByRole('list', { name: 'Projects in Acme' });
		await waitFor(() => expect(within(acmeList).getByRole('button', { name: 'Edit' })).toBeTruthy());
		expect(within(acmeList).getByRole('button', { name: 'Delete' })).toBeTruthy();
		const defaultList = screen.getByRole('list', { name: 'Projects in Default' });
		expect(within(defaultList).queryByRole('button', { name: 'Edit' })).toBeNull();
		expect(within(defaultList).queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	it('creates in the one organization an Organization Manager may create in', async () => {
		getMeMock.mockResolvedValue(acmeManager);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		// One choice: shown, not offered.
		expect(await screen.findByText('Acme (acme)')).toBeTruthy();
		expect(screen.queryByRole('combobox', { name: 'Organization' })).toBeNull();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Ops' } });
		fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'ops' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		await waitFor(() => expect(createOrgProjectMock).toHaveBeenCalledWith(undefined, acme.id, { name: 'Ops', slug: 'ops' }));
	});

	it('opens the add form on the organization named by ?new= (IMM-2558)', async () => {
		fakeRoute.reset(`https://huddle.test/projects?new=${defaultOrg.id}`);
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		render(Page);

		const select = await screen.findByRole('combobox', { name: 'Organization' });
		expect((select as HTMLSelectElement).value).toBe(defaultOrg.id);
		expect(screen.getByRole('heading', { name: 'Add a project' })).toBeTruthy();
	});

	it('ignores ?new= for an organization the caller may not create projects in', async () => {
		fakeRoute.reset('https://huddle.test/projects?new=00000000-0000-4000-8000-0000000000ff');
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		render(Page);

		await screen.findByRole('button', { name: 'Add project' });
		expect(screen.queryByRole('heading', { name: 'Add a project' })).toBeNull();
	});

	it('lets the operator, Admin and Owner of two organizations, choose the organization of a new project', async () => {
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		const select = await screen.findByRole('combobox', { name: 'Organization' });
		expect(within(select).getAllByRole('option').map((o) => o.textContent)).toEqual(['Acme (acme)', 'Default (default)']);
		fireEvent.change(select, { target: { value: defaultOrg.id } });
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Ops' } });
		fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'ops' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		await waitFor(() => expect(createOrgProjectMock).toHaveBeenCalledWith(undefined, defaultOrg.id, { name: 'Ops', slug: 'ops' }));
	});

	it("offers only the chosen organization's providers, and forgets the choice made from another", async () => {
		const acmeProvider: Provider = { ...anthropic, id: '66666666-6666-4666-8666-666666666666', name: 'Acme only' };
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		listProvidersMock.mockImplementation(async (_c, org) => (org === acme.id ? [acmeProvider] : [anthropic]));
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		// Acme is the first choice, so its providers come first.
		await waitFor(() => expect(listProvidersMock).toHaveBeenCalledWith(undefined, acme.id));
		await waitFor(() => expect((screen.getByLabelText('Choose providers') as HTMLInputElement).disabled).toBe(false));
		fireEvent.click(screen.getByLabelText('Choose providers'));
		expect(await screen.findByLabelText('Acme only')).toBeTruthy();
		expect(screen.queryByLabelText('Anthropic')).toBeNull();

		fireEvent.change(screen.getByRole('combobox', { name: 'Organization' }), { target: { value: defaultOrg.id } });
		await waitFor(() => expect(listProvidersMock).toHaveBeenCalledWith(undefined, defaultOrg.id));
		// Back to every provider, and the other organization's provider is gone.
		await waitFor(() => expect((screen.getByLabelText('Every provider') as HTMLInputElement).checked).toBe(true));
		fireEvent.click(screen.getByLabelText('Choose providers'));
		expect(await screen.findByLabelText('Anthropic')).toBeTruthy();
		expect(screen.queryByLabelText('Acme only')).toBeNull();
	});

	it("drops a slow answer for an organization the form has left", async () => {
		const acmeProvider: Provider = { ...anthropic, id: '66666666-6666-4666-8666-666666666666', name: 'Acme only' };
		let answerAcme: (p: Provider[]) => void = () => {};
		getMeMock.mockResolvedValue(multi);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		listProvidersMock.mockImplementation((_c, org) =>
			org === acme.id ? new Promise<Provider[]>((r) => (answerAcme = r)) : Promise.resolve([anthropic])
		);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		await waitFor(() => expect(listProvidersMock).toHaveBeenCalledWith(undefined, acme.id));
		fireEvent.change(await screen.findByRole('combobox', { name: 'Organization' }), { target: { value: defaultOrg.id } });
		await waitFor(() => expect((screen.getByLabelText('Choose providers') as HTMLInputElement).disabled).toBe(false));

		// Acme's answer lands after the switch: it must not replace default's providers.
		answerAcme([acmeProvider]);
		await new Promise((r) => setTimeout(r, 20));
		fireEvent.click(screen.getByLabelText('Choose providers'));
		expect(await screen.findByLabelText('Anthropic')).toBeTruthy();
		expect(screen.queryByLabelText('Acme only')).toBeNull();
	});

	it('does not ask for providers in an organization where /me shows no Providers: Read', async () => {
		// An Organization Manager of acme only: default is not creatable, and an edit there is not offered.
		getMeMock.mockResolvedValue(acmeManager);
		listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		await waitFor(() => expect(listProvidersMock).toHaveBeenCalledWith(undefined, acme.id));
		expect(listProvidersMock).not.toHaveBeenCalledWith(undefined, defaultOrg.id);
	});

	it('creates nothing and says so when no organization is listed (no flat create exists)', async () => {
		listOrganizationsMock.mockResolvedValue([]);
		render(Page);

		fireEvent.click(await screen.findByRole('button', { name: 'Add project' }));
		fireEvent.input(await screen.findByLabelText('Name'), { target: { value: 'Ops' } });
		fireEvent.input(screen.getByLabelText('Slug'), { target: { value: 'ops' } });
		fireEvent.click(screen.getByRole('button', { name: 'Add project' }));

		expect(await screen.findByText('Create an organization first.')).toBeTruthy();
		expect(createOrgProjectMock).not.toHaveBeenCalled();
	});
});

// The edit page as tabs (IMM-2459).
describe('project edit tabs', () => {
	const editUrl = (tab?: string) => `https://huddle.test/projects?edit=${research.id}${tab ? `&tab=${tab}` : ''}`;
	const tabNames = () => screen.getAllByRole('tab').map((t) => t.textContent?.replace(/\*/g, '').trim());
	const selected = () => screen.getAllByRole('tab').find((t) => t.getAttribute('aria-selected') === 'true')?.textContent?.replace(/\*/g, '').trim();

	const listProjectSecretsCalledFor = () => vi.mocked(listProjectSecrets).mock.calls[0]?.[1];

	async function open(url = editUrl()) {
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(url);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
	}

	it('opens on General from Edit, with the project id in the URL', async () => {
		listProjectsMock.mockResolvedValue([research]);
		render(Page);
		fireEvent.click(await screen.findByRole('button', { name: 'Edit' }));
		await screen.findByRole('tablist', { name: 'Project settings' });

		expect(tabNames()).toEqual(['General', 'Providers', 'Default model', 'Instructions', 'Images', 'Tokens', 'Permissions', 'Secrets', 'Network', 'Kubernetes', 'MCP servers', 'Skills', 'Profiles', 'Integrations']);
		expect(selected()).toBe('General');
		expect(new URL(fakeRoute.href).searchParams.get('edit')).toBe(research.id);
		expect(new URL(fakeRoute.href).searchParams.get('tab')).toBeNull();
	});

	it('switches panels and writes the tab to the URL', async () => {
		await open();
		const panel = (name: string) => document.getElementById(`ps-panel-${name.toLowerCase()}`) as HTMLElement;
		expect(panel('General').hidden).toBe(false);
		expect(panel('Providers').hidden).toBe(true);

		fireEvent.click(screen.getByRole('tab', { name: /^Providers/ }));
		await waitFor(() => expect(selected()).toBe('Providers'));
		expect(new URL(fakeRoute.href).searchParams.get('tab')).toBe('providers');
		expect(panel('Providers').hidden).toBe(false);
		expect(panel('General').hidden).toBe(true);
		expect(screen.getByRole('tab', { name: /^Providers/ }).getAttribute('aria-controls')).toBe(panel('Providers').id);
	});

	it('accepts the project slug as well as the id in ?edit=', async () => {
		await open('https://huddle.test/projects?edit=research&tab=providers');
		expect(selected()).toBe('Providers');
	});

	it('hides every panel but the current one', async () => {
		await open();
		const hidden = ['general', 'providers', 'default', 'tokens', 'permissions', 'secrets'].map(
			(k) => (document.getElementById(`ps-panel-${k}`) as HTMLElement).hidden
		);
		expect(hidden).toEqual([false, true, true, true, true, true]);
	});

	it('restores the tab from the URL on a reload or pasted link', async () => {
		await open(editUrl('tokens'));
		expect(selected()).toBe('Tokens');
		expect(screen.getByRole('heading', { name: 'Tokens' })).toBeTruthy();
		expect((document.getElementById('ps-panel-general') as HTMLElement).hidden).toBe(true);
	});

	it('treats an unknown tab as General and an unknown project as the list', async () => {
		await open(editUrl('nonsense'));
		expect(selected()).toBe('General');
		cleanup();
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset('https://huddle.test/projects?edit=no-such-project');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Projects' })).toBeTruthy();
		expect(screen.queryByRole('tablist')).toBeNull();
	});

	it('follows the browser Back button between tabs', async () => {
		await open();
		fireEvent.click(screen.getByRole('tab', { name: 'Tokens' }));
		await waitFor(() => expect(selected()).toBe('Tokens'));
		fakeRoute.back();
		await waitFor(() => expect(selected()).toBe('General'));
	});

	it('moves with the arrow keys, Home and End, wrapping at the ends, with one tab stop', async () => {
		await open();
		const tab = (n: string) => screen.getByRole('tab', { name: new RegExp(`^${n}`) });
		expect(screen.getAllByRole('tab').filter((t) => t.tabIndex === 0).map((t) => t.textContent?.trim())).toEqual(['General']);

		fireEvent.keyDown(tab('General'), { key: 'ArrowRight' });
		await waitFor(() => expect(selected()).toBe('Providers'));
		expect(document.activeElement).toBe(tab('Providers'));
		fireEvent.keyDown(tab('Providers'), { key: 'End' });
		await waitFor(() => expect(selected()).toBe('Integrations'));
		fireEvent.keyDown(tab('Integrations'), { key: 'ArrowRight' });
		await waitFor(() => expect(selected()).toBe('General'));
		fireEvent.keyDown(tab('General'), { key: 'ArrowLeft' });
		await waitFor(() => expect(selected()).toBe('Integrations'));
		fireEvent.keyDown(tab('Integrations'), { key: 'Home' });
		await waitFor(() => expect(selected()).toBe('General'));
		// The keys it owns are consumed (no page scroll); others are left alone.
		const arrow = new KeyboardEvent('keydown', { key: 'ArrowRight', bubbles: true, cancelable: true });
		tab('General').dispatchEvent(arrow);
		expect(arrow.defaultPrevented).toBe(true);
		await waitFor(() => expect(selected()).toBe('Providers'));
		fireEvent.keyDown(tab('Providers'), { key: 'Home' });
		await waitFor(() => expect(selected()).toBe('General'));
		// A key it does not own is left alone.
		const other = new KeyboardEvent('keydown', { key: 'a', bubbles: true, cancelable: true });
		tab('General').dispatchEvent(other);
		expect(other.defaultPrevented).toBe(false);
		expect(selected()).toBe('General');
	});

	it('opens the Secrets tab from the URL and lists the names there', async () => {
		vi.mocked(listProjectSecrets).mockResolvedValue([
			{ name: 'TV_URL', created_at: '2026-01-01T00:00:00Z', updated_at: '2026-01-01T00:00:00Z' } as never
		]);
		await open(editUrl('secrets'));
		expect(selected()).toBe('Secrets');
		expect(await screen.findByText('TV_URL')).toBeTruthy();
		expect((document.getElementById('ps-panel-secrets') as HTMLElement).hidden).toBe(false);
		expect(listProjectSecretsCalledFor()).toBe(research.id);
	});

	it('saves the name from the General tab', async () => {
		await open();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Renamed' } });
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchProjectMock).toHaveBeenCalledTimes(1));
		expect(patchProjectMock.mock.calls[0][1]).toBe(research.id);
		expect(patchProjectMock.mock.calls[0][2]).toStrictEqual({ name: 'Renamed' });
	});

	it('saves the providers from the Providers tab, and the same Save carries a name typed on General', async () => {
		await open();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Renamed' } });
		fireEvent.click(screen.getByRole('tab', { name: /^Providers/ }));
		await waitFor(() => expect((screen.getByLabelText('Choose providers') as HTMLInputElement).disabled).toBe(false));
		fireEvent.click(screen.getByLabelText('Choose providers'));
		fireEvent.click(screen.getByRole('button', { name: 'Save' }));
		await waitFor(() => expect(patchProjectMock).toHaveBeenCalledTimes(1));
		expect(patchProjectMock.mock.calls[0][2]).toStrictEqual({
			name: 'Renamed',
			allowed_providers: [{ provider_id: anthropic.id }]
		});
	});

	it('keeps a typed value across a tab switch and back', async () => {
		await open();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Half typed' } });
		fireEvent.click(screen.getByRole('tab', { name: 'Tokens' }));
		await waitFor(() => expect(selected()).toBe('Tokens'));
		fireEvent.click(screen.getByRole('tab', { name: /^General/ }));
		await waitFor(() => expect(selected()).toBe('General'));
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Half typed');
	});

	it('shows Save only on the form tabs, since the others save themselves', async () => {
		await open();
		expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy();
		fireEvent.click(screen.getByRole('tab', { name: /^Providers/ }));
		await waitFor(() => expect(selected()).toBe('Providers'));
		expect(screen.getByRole('button', { name: 'Save' })).toBeTruthy();
		for (const n of ['Default model', 'Instructions', 'Tokens', 'Permissions', 'Secrets']) {
			fireEvent.click(screen.getByRole('tab', { name: n }));
			await waitFor(() => expect(selected()).toBe(n));
			expect(screen.queryByRole('button', { name: 'Save' })).toBeNull();
		}
	});

	it('marks the form tabs while there is an unsaved change, and not otherwise', async () => {
		await open();
		expect(screen.queryByRole('img', { name: 'unsaved changes' })).toBeNull();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
		await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Research' } });
		await waitFor(() => expect(screen.queryByRole('img', { name: 'unsaved changes' })).toBeNull());
	});

	it('counts a providers change alone as unsaved', async () => {
		await open(editUrl('providers'));
		await waitFor(() => expect((screen.getByLabelText('Choose providers') as HTMLInputElement).disabled).toBe(false));
		fireEvent.click(screen.getByLabelText('Choose providers'));
		await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
	});

	it('leaves at once from a clean form', async () => {
		await open();
		fireEvent.click(screen.getByRole('button', { name: 'Back to projects' }));
		expect(await screen.findByRole('heading', { name: 'Projects' })).toBeTruthy();
		expect(screen.queryByRole('alertdialog', { name: 'Discard unsaved changes?' })).toBeNull();
	});

	it('asks before Back to projects discards a change, and keeps it on Keep editing', async () => {
		await open();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
		await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
		fireEvent.click(screen.getByRole('button', { name: 'Back to projects' }));
		expect(await screen.findByRole('alertdialog', { name: 'Discard unsaved changes?' })).toBeTruthy();

		fireEvent.click(screen.getByRole('button', { name: 'Keep editing' }));
		expect(screen.queryByRole('alertdialog', { name: 'Discard unsaved changes?' })).toBeNull();
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Changed');
		expect(fakeRoute.href).toBe(editUrl());
	});

	it('Escape on the Unsaved changes dialog keeps editing', async () => {
		await open();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
		await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
		fireEvent.click(screen.getByRole('button', { name: 'Back to projects' }));
		fireEvent.keyDown(await screen.findByRole('alertdialog', { name: 'Discard unsaved changes?' }), { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect((screen.getByLabelText('Name') as HTMLInputElement).value).toBe('Changed');
	});

	it('discards the change and leaves on Discard changes', async () => {
		await open();
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
		await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
		fireEvent.click(screen.getByRole('button', { name: 'Back to projects' }));
		fireEvent.click(await screen.findByRole('button', { name: 'Discard changes' }));
		expect(await screen.findByRole('heading', { name: 'Projects' })).toBeTruthy();
		expect(patchProjectMock).not.toHaveBeenCalled();
	});

	describe('other ways of leaving', () => {
		const guard = () => {
			const calls = vi.mocked(beforeNavigate).mock.calls;
			return calls[calls.length - 1][0] as (n: { cancel: () => void; to: { url: URL } | null }) => void;
		};
		const nav = (href: string) => ({ cancel: vi.fn(), to: { url: new URL(href, 'https://huddle.test') } });

		it('stops a navigation away with a change unsaved, and asks', async () => {
			await open();
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
			await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
			const n = nav('/providers');
			guard()(n);
			expect(n.cancel).toHaveBeenCalledTimes(1);
			expect(await screen.findByRole('alertdialog', { name: 'Discard unsaved changes?' })).toBeTruthy();
		});

		it('lets a navigation between tabs of this project through', async () => {
			await open();
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
			await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
			const n = nav(`/projects?edit=${research.id}&tab=tokens`);
			guard()(n);
			expect(n.cancel).not.toHaveBeenCalled();
		});

		it('stops a navigation to another page even if it carries the same ?edit=', async () => {
			await open();
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
			await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
			const n = nav(`/providers?edit=${research.id}`);
			guard()(n);
			expect(n.cancel).toHaveBeenCalledTimes(1);
		});

		it('lets a tab switch through when the edit link names the project by slug', async () => {
			await open('https://huddle.test/projects?edit=research');
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
			await waitFor(() => expect(screen.getAllByRole('img', { name: 'unsaved changes' }).length).toBe(2));
			// What a tab click navigates to is by id; the guard runs before the URL moves.
			const n = nav(`/projects?edit=${research.id}&tab=tokens`);
			guard()(n);
			expect(n.cancel).not.toHaveBeenCalled();
			expect(screen.queryByRole('alertdialog', { name: 'Discard unsaved changes?' })).toBeNull();
		});

		it('does not stop a navigation from a clean form', async () => {
			await open();
			const n = nav('/providers');
			guard()(n);
			expect(n.cancel).not.toHaveBeenCalled();
		});

		it('warns on reload only while there is a change', async () => {
			await open();
			const ev = () => {
				const e = new Event('beforeunload', { cancelable: true });
				window.dispatchEvent(e);
				return e.defaultPrevented;
			};
			expect(ev()).toBe(false);
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
			await waitFor(() => expect(ev()).toBe(true));
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Research' } });
			await waitFor(() => expect(ev()).toBe(false));
		});

		it('does not warn after the change was saved', async () => {
			await open();
			fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Changed' } });
			fireEvent.click(screen.getByRole('button', { name: 'Save' }));
			await waitFor(() => expect(patchProjectMock).toHaveBeenCalledTimes(1));
			expect(await screen.findByRole('heading', { name: 'Projects' })).toBeTruthy();
			await waitFor(() => {
				const e = new Event('beforeunload', { cancelable: true });
				window.dispatchEvent(e);
				expect(e.defaultPrevented).toBe(false);
			});
		});
	});
});

describe('tab bar on a phone', () => {
	it('scrolls inside itself and may shrink in its grid cell (read from the source: no layout engine here)', () => {
		const css = readFileSync(join(process.cwd(), 'src/lib/components/TabList.svelte'), 'utf8');
		const rule = css.slice(css.indexOf('.tabs {', css.indexOf('<style>')));
		const block = rule.slice(0, rule.indexOf('}'));
		expect(block).toContain('overflow-x: auto');
		expect(block).toContain('min-width: 0');
		expect(block).toContain('max-width: 100%');
	});
});

// The Images tab (IMM-2484): every member reads it; a Project Manager and above change it.
describe('project Images tab', () => {
	const projectManager: Me = { ...robin, roles: [{ role: 'Project Manager', domain: research.id }] };
	const contributor: Me = { ...robin, roles: [{ role: 'Contributor', domain: research.id }] };
	const tabNames = () => screen.getAllByRole('tab').map((t) => t.textContent?.replace(/\*/g, '').trim());
	const imagesPanel = () => document.getElementById('ps-panel-images') as HTMLElement;

	it('gives a Project Manager an Images button, not Edit, that opens the Images tab with its controls', async () => {
		getMeMock.mockResolvedValue(projectManager);
		listProjectsMock.mockResolvedValue([research]);
		render(Page);
		const button = await screen.findByRole('button', { name: 'Images of Research' });
		expect(screen.queryByRole('button', { name: 'Edit' })).toBeNull();
		fireEvent.click(button);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(new URL(fakeRoute.href).searchParams.get('tab')).toBe('images');
		expect(tabNames()).toEqual(['Images', 'Kubernetes', 'MCP servers', 'Skills', 'Profiles', 'Integrations']);
		expect(imagesPanel().hidden).toBe(false);
		// No form tab, so no Save the role would be refused, hidden or not.
		expect(screen.queryAllByRole('button', { name: 'Save', hidden: true })).toHaveLength(0);
		expect(document.getElementById('ps-panel-general')).toBeNull();
		expect(await within(imagesPanel()).findByRole('button', { name: 'Make coding the default' })).toBeTruthy();
	});

	it('is read-only for a Contributor', async () => {
		getMeMock.mockResolvedValue(contributor);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=images`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(screen.queryByRole('button', { name: 'Images of Research' })).toBeNull();
		const panel = imagesPanel();
		expect(await within(panel).findByText('coding')).toBeTruthy();
		expect(within(panel).queryByRole('button')).toBeNull();
		expect(within(panel).getByText(/Only a Project Manager/)).toBeTruthy();
		expect(vi.mocked(listProjectImageCatalog)).not.toHaveBeenCalled();
	});

	it('lands a Contributor on Images, the first tab it can use, from a link with no tab or a form tab', async () => {
		getMeMock.mockResolvedValue(contributor);
		listProjectsMock.mockResolvedValue([research]);
		for (const url of [`https://huddle.test/projects?edit=${research.id}`, `https://huddle.test/projects?edit=${research.id}&tab=providers`]) {
			fakeRoute.reset(url);
			render(Page);
			await screen.findByRole('tablist', { name: 'Project settings' });
			await waitFor(() => expect(tabNames()).toEqual(['Images', 'Kubernetes', 'MCP servers', 'Skills', 'Profiles', 'Integrations']));
			expect(screen.getByRole('tab', { name: 'Images' }).getAttribute('aria-selected')).toBe('true');
			expect(imagesPanel().hidden).toBe(false);
			expect(screen.queryAllByRole('button', { name: 'Save', hidden: true })).toHaveLength(0);
			cleanup();
		}
	});

	it('gives an Organization Owner the controls on the Images tab', async () => {
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=images`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(imagesPanel()).findByRole('button', { name: 'Remove coding' })).toBeTruthy();
	});
});

describe('project Images tab when /me answers after the tab mounts', () => {
	it('reads the catalog once /me says the caller manages the images, and offers it', async () => {
		let answer: (m: Me) => void = () => {};
		getMeMock.mockImplementation(() => new Promise<Me>((r) => (answer = r)));
		vi.mocked(listProjectImageCatalog).mockResolvedValue([
			{ id: 'img-ops', name: 'ops', description: '', reference: 'r', builtin: false, allowed: false }
		]);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=images`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		const panel = document.getElementById('ps-panel-images') as HTMLElement;
		await within(panel).findByText('coding');
		expect(vi.mocked(listProjectImageCatalog)).not.toHaveBeenCalled();
		answer(robin);
		const pick = (await within(panel).findByLabelText('Allow an image from the catalog')) as HTMLSelectElement;
		expect(Array.from(pick.options).map((o) => o.textContent)).toEqual(['ops']);
	});
});

// The Skills tab (IMM-2880): every member reads it; a Project Manager and above change it.
describe('project Skills tab', () => {
	const projectManager: Me = { ...robin, roles: [{ role: 'Project Manager', domain: research.id }] };
	const contributor: Me = { ...robin, roles: [{ role: 'Contributor', domain: research.id }] };
	const skillsPanel = () => document.getElementById('ps-panel-skills') as HTMLElement;
	const effective = vi.fn();

	beforeEach(() => {
		effective.mockResolvedValue([
			{ id: 'a', name: 'wiki', description: 'd', tier: 'organization', file_count: 1, size_bytes: 10, sha256: 'x', updated_at: '', switched_off: false },
			{ id: 'b', name: 'mine', description: 'd', tier: 'project', file_count: 1, size_bytes: 10, sha256: 'x', updated_at: '', switched_off: false }
		]);
		vi.mocked(skillsRegistry).mockReturnValue({ path: '/x', effective } as unknown as SkillsRegistry);
	});

	it('is read-only for a Contributor: the effective list with downloads, no switch and no form', async () => {
		getMeMock.mockResolvedValue(contributor);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=skills`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(skillsPanel()).findByText('wiki', { selector: 'code' })).toBeTruthy();
		expect(vi.mocked(skillsRegistry)).toHaveBeenCalledWith({ tier: 'project', id: research.id });
		expect(within(skillsPanel()).queryAllByRole('button')).toEqual([]);
		expect(within(skillsPanel()).queryByRole('checkbox')).toBeNull();
		expect(within(skillsPanel()).queryByRole('form')).toBeNull();
	});

	it('gives a Project Manager the switch, the upload form and delete on its own skill', async () => {
		getMeMock.mockResolvedValue(projectManager);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=skills`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(skillsPanel()).findByRole('checkbox', { name: /Use in this project/ })).toBeTruthy();
		expect(within(skillsPanel()).getByRole('form', { name: 'Add a skill' })).toBeTruthy();
		expect(within(skillsPanel()).getByRole('button', { name: 'Delete mine' })).toBeTruthy();
	});
});

// The Profiles tab (IMM-2894): every member reads it; a Project Manager and above change it.
describe('project Profiles tab', () => {
	const projectManager: Me = { ...robin, roles: [{ role: 'Project Manager', domain: research.id }] };
	const contributor: Me = { ...robin, roles: [{ role: 'Contributor', domain: research.id }] };
	const profilesPanel = () => document.getElementById('ps-panel-profiles') as HTMLElement;
	const effective = vi.fn();
	const profile = (id: string, name: string, tier: string) => ({
		id, name, description: 'd', tier, provider_id: null, model: null, allowed_tools: null, system_prompt: '',
		created_by: 'u', updated_by: 'u', created_at: '', updated_at: '', switched_off: false
	});

	beforeEach(() => {
		effective.mockResolvedValue([profile('a', 'reviewer', 'organization'), profile('b', 'mine', 'project')]);
		vi.mocked(profilesRegistry).mockReturnValue({ path: '/x', effective } as unknown as ProfilesRegistry);
	});

	it('is read-only for a Contributor: the effective list with tiers, no switch and no form', async () => {
		getMeMock.mockResolvedValue(contributor);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=profiles`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(profilesPanel()).findByText('reviewer', { selector: 'code' })).toBeTruthy();
		expect(vi.mocked(profilesRegistry)).toHaveBeenCalledWith({ tier: 'project', id: research.id });
		expect(within(profilesPanel()).queryAllByRole('button')).toEqual([]);
		expect(within(profilesPanel()).queryByRole('checkbox')).toBeNull();
	});

	it('gives a Project Manager the switch, the add button and edit and delete on its own profile', async () => {
		getMeMock.mockResolvedValue(projectManager);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=profiles`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(profilesPanel()).findByRole('checkbox', { name: /Use in this project/ })).toBeTruthy();
		expect(within(profilesPanel()).getByRole('button', { name: 'Add a profile' })).toBeTruthy();
		expect(within(profilesPanel()).getByRole('button', { name: 'Edit mine' })).toBeTruthy();
		expect(within(profilesPanel()).getByRole('button', { name: 'Delete mine' })).toBeTruthy();
	});
});

// The Integrations tab (IMM-2999): every member reads the links; a Project Manager and above link and unlink.
describe('project Integrations tab', () => {
	const projectManager: Me = { ...robin, roles: [{ role: 'Project Manager', domain: research.id }] };
	const contributor: Me = { ...robin, roles: [{ role: 'Contributor', domain: research.id }] };
	const panel = () => document.getElementById('ps-panel-integrations') as HTMLElement;
	const link = {
		id: '22222222-2222-4222-8222-222222222222', kind: 'slack', resource_kind: 'channel', resource_id: 'C1',
		resource_label: '#general', created_by: 'u', created_at: '2026-12-01T00:00:00Z'
	};

	beforeEach(() => {
		vi.mocked(listProjectIntegrations).mockResolvedValue({ links: [link], linkable: [{ kind: 'slack', name: 'Slack', description: '' }], configurable: [] });
		vi.mocked(listIntegrationCandidates).mockResolvedValue([]);
	});

	it('is read-only for a Contributor: the links, no unlink and no link form', async () => {
		getMeMock.mockResolvedValue(contributor);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=integrations`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(panel()).findByText('#general')).toBeTruthy();
		expect(vi.mocked(listProjectIntegrations)).toHaveBeenCalledWith(undefined, research.id);
		expect(within(panel()).queryByRole('button')).toBeNull();
		expect(within(panel()).queryByRole('form', { name: 'Link a resource' })).toBeNull();
	});

	it('gives a Project Manager the unlink button and the link form', async () => {
		getMeMock.mockResolvedValue(projectManager);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=integrations`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(panel()).findByRole('button', { name: /Unlink/ })).toBeTruthy();
		expect(within(panel()).getByRole('form', { name: 'Link a resource' })).toBeTruthy();
	});
});

// The MCP servers tab (IMM-2677): every member reads it; a Project Manager and above change it.
describe('project MCP servers tab', () => {
	const projectManager: Me = { ...robin, roles: [{ role: 'Project Manager', domain: research.id }] };
	const contributor: Me = { ...robin, roles: [{ role: 'Contributor', domain: research.id }] };
	const mcpPanel = () => document.getElementById('ps-panel-mcp') as HTMLElement;
	const monarch = {
		id: '11111111-1111-4111-8111-111111111111',
		name: 'monarch',
		url: 'https://api.monarch.com/mcp',
		transport: 'http',
		auth_kind: 'oauth',
		oauth_callback: 'web',
		enabled: true,
		tier: 'project',
		status: 'needs_auth',
		status_detail: '',
		oauth_connected: false,
		client_secret_set: false,
		created_by: 'u',
		updated_by: 'u',
		created_at: '2026-11-23T00:00:00Z',
		updated_at: '2026-11-23T00:00:00Z'
	} as const;

	beforeEach(() => {
		vi.mocked(listMcpServers).mockResolvedValue([{ ...monarch }]);
	});

	it('is read-only for a Contributor', async () => {
		getMeMock.mockResolvedValue(contributor);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=mcp`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(mcpPanel()).findByText('monarch', { selector: 'code' })).toBeTruthy();
		// The Tools button only shows the project's choice of tools (IMM-2870); it changes nothing.
		const buttons = within(mcpPanel()).queryAllByRole('button').map((b) => b.textContent?.trim() ?? '');
		expect(buttons.filter((t) => !t.startsWith('Tools'))).toEqual([]);
		expect(within(mcpPanel()).queryByRole('form')).toBeNull();
	});

	it('gives a Project Manager the controls', async () => {
		getMeMock.mockResolvedValue(projectManager);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=mcp`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(mcpPanel()).findByRole('button', { name: /^Connect/ })).toBeTruthy();
		expect(within(mcpPanel()).getByRole('form', { name: 'Add an MCP server' })).toBeTruthy();
	});

	it('links the Secrets tab only to a caller who can open it', async () => {
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=mcp`);
		for (const [me, link] of [
			[projectManager, false],
			[robin, true]
		] as const) {
			getMeMock.mockResolvedValue(me);
			render(Page);
			await screen.findByRole('tablist', { name: 'Project settings' });
			const form = await within(mcpPanel()).findByRole('form', { name: 'Add an MCP server' });
			fireEvent.click(within(form).getByLabelText('A secret in a request header'));
			await within(form).findByLabelText('Header name');
			expect(within(form).queryByRole('link', { name: 'Open the Secrets tab' }) !== null).toBe(link);
			cleanup();
		}
	});

	it('links Huddle Mail to the organization Email tab only for a caller who may manage the organization', async () => {
		listProjectsMock.mockResolvedValue([research]);
		vi.mocked(getHuddleMail).mockResolvedValue({
			enabled: false,
			backend: 'none',
			organization_id: research.organization_id,
			organization_slug: 'default'
		});
		const orgAdmin: Me = { ...contributor, roles: [...contributor.roles, { role: 'Organization Admin', domain: `org:${research.organization_id}` }] };
		for (const [me, href] of [
			[projectManager, null],
			[orgAdmin, '/orgs/default/email']
		] as const) {
			getMeMock.mockResolvedValue(me);
			fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=mcp`);
			render(Page);
			await screen.findByRole('tablist', { name: 'Project settings' });
			await within(mcpPanel()).findByRole('switch');
			expect(within(mcpPanel()).queryByRole('link', { name: /Email settings/ })?.getAttribute('href') ?? null).toBe(href);
			cleanup();
		}
	});

	it('shows the callback result and takes the flag out of the URL, keeping the tab', async () => {
		getMeMock.mockResolvedValue(projectManager);
		listProjectsMock.mockResolvedValue([research]);
		fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=mcp&mcp_result=connected&mcp_server=monarch`);
		render(Page);
		await screen.findByRole('tablist', { name: 'Project settings' });
		expect(await within(mcpPanel()).findByText(/Connected monarch\./)).toBeTruthy();
		await waitFor(() => expect(new URL(fakeRoute.href).searchParams.has('mcp_result')).toBe(false));
		const u = new URL(fakeRoute.href);
		expect(u.searchParams.get('edit')).toBe(research.id);
		expect(u.searchParams.get('tab')).toBe('mcp');
		// The message outlives the flag.
		expect(within(mcpPanel()).getByText(/Connected monarch\./)).toBeTruthy();
	});
});

describe('Protected namespaces on the Network tab (IMM-2915)', () => {
	// Both reach the Network tab as an Organization Admin; only one is also the global Admin.
	const orgAdmin: Me = { ...robin, roles: [{ role: 'Organization Admin', domain: `org:${research.organization_id}` }] };
	const admin: Me = { ...orgAdmin, roles: [...orgAdmin.roles, { role: 'Admin', domain: 'global' }] };

	it('mounts the section for the global Admin only', async () => {
		listProjectsMock.mockResolvedValue([research]);
		for (const [me, shown] of [
			[orgAdmin, false],
			[admin, true]
		] as const) {
			vi.mocked(listEgressFloor).mockClear();
			getMeMock.mockResolvedValue(me);
			fakeRoute.reset(`https://huddle.test/projects?edit=${research.id}&tab=network`);
			render(Page);
			await screen.findByRole('tablist', { name: 'Project settings' });
			await screen.findByText('Internet');
			expect(screen.queryByRole('heading', { name: 'Protected namespaces' }) !== null).toBe(shown);
			expect(vi.mocked(listEgressFloor).mock.calls.length > 0).toBe(shown);
			cleanup();
		}
	});
});

describe('the Organizations section menu (IMM-2941)', () => {
	it('is the left pane while the page shows, for the selected organization, with Projects open', async () => {
		orgSelection.load('u', [defaultOrg]);
		render(Page);
		await waitFor(() => expect(leftPane.current?.label).toBe('Organization'));
		expect(leftPane.current?.level).toBe('section');
		cleanup();
		// It goes with the page.
		expect(leftPane.current).toBeNull();
	});
});
