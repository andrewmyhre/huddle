import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import Page from './+page.svelte';

vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
import {
	listOrganizations,
	listProjects,
	createOrganization,
	patchOrganization,
	deleteOrganization,
	getMe,
	ApiError,
	type Me,
	type Organization,
	type Project
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listOrganizations: vi.fn(),
		listProjects: vi.fn(),
		createOrganization: vi.fn(),
		patchOrganization: vi.fn(),
		deleteOrganization: vi.fn(),
		getMe: vi.fn()
	};
});

const listOrganizationsMock = vi.mocked(listOrganizations);
const listProjectsMock = vi.mocked(listProjects);
const createOrganizationMock = vi.mocked(createOrganization);
const patchOrganizationMock = vi.mocked(patchOrganization);
const deleteOrganizationMock = vi.mocked(deleteOrganization);
const getMeMock = vi.mocked(getMe);

const defaultOrg: Organization = {
	id: '00000000-0000-4000-8000-000000000001',
	name: 'Default',
	slug: 'default',
	created_by: 'system',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};
const acme: Organization = { ...defaultOrg, id: '00000000-0000-4000-8000-000000000002', name: 'Acme', slug: 'acme', created_by: 'u-1' };

const research: Project = {
	id: '33333333-3333-4333-8333-333333333333',
	name: 'Research',
	slug: 'research',
	organization_id: defaultOrg.id,
	organization_slug: 'default',
	allowed_providers: null,
	created_by: 'u-1',
	default: null,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const user = (roles: Me['roles'], multiple_organizations = true): Me => ({ id: 'u-1', name: 'Robin Vale', email: '', avatar: '', roles, multiple_organizations });
// The operator as migration 000030 leaves it: Admin, and Owner of every
// existing organization. The Admin alone operates (list, delete) and renames
// nothing (IMM-2254).
const admin = user([
	{ role: 'Admin', domain: 'global' },
	{ role: 'Organization Owner', domain: `org:${acme.id}` },
	{ role: 'Organization Owner', domain: `org:${defaultOrg.id}` }
]);
const adminOnly = user([{ role: 'Admin', domain: 'global' }]);
const acmeAdmin = user([{ role: 'Organization Admin', domain: `org:${acme.id}` }]);
const manager = user([{ role: 'Manager', domain: 'global' }]);

function rowOf(name: string): HTMLElement {
	return screen.getByRole('link', { name }).closest('li') as HTMLElement;
}

beforeEach(() => {
	vi.clearAllMocks();
	listOrganizationsMock.mockResolvedValue([acme, defaultOrg]);
	listProjectsMock.mockResolvedValue([research]);
	createOrganizationMock.mockResolvedValue(acme);
	patchOrganizationMock.mockResolvedValue(acme);
	deleteOrganizationMock.mockResolvedValue(undefined);
	getMeMock.mockResolvedValue(admin);
});

describe('organizations page', () => {
	it('lists each organization with its project count and links to its page', async () => {
		render(Page);
		expect((await screen.findByRole('link', { name: 'Acme' })).getAttribute('href')).toBe('/orgs/acme');
		expect(within(rowOf('Acme')).getByText(/0 projects/)).toBeTruthy();
		expect(within(rowOf('Default')).getByText(/1 project\b/)).toBeTruthy();
		expect(screen.queryByText(/cannot be removed/)).toBeNull();
	});

	it('gives a global Admin with no binding in an organization add and delete, never rename (IMM-2254)', async () => {
		getMeMock.mockResolvedValue(adminOnly);
		listProjectsMock.mockResolvedValue([]);
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(screen.getByRole('button', { name: 'Add organization' })).toBeTruthy());
		expect(within(rowOf('Acme')).getByRole('button', { name: 'Delete' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Rename' })).toBeNull();
	});

	it('gives the operator, a global Admin and Owner, add, rename, and delete only for an empty organization', async () => {
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(screen.getByRole('button', { name: 'Add organization' })).toBeTruthy());
		expect(within(rowOf('Acme')).getByRole('button', { name: 'Delete' })).toBeTruthy();
		expect(within(rowOf('Acme')).getByRole('button', { name: 'Rename' })).toBeTruthy();
		// The default organization, which also has a project: no delete.
		expect(within(rowOf('Default')).queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	it('shows delete for the default organization once it has no projects (IMM-2247)', async () => {
		listProjectsMock.mockResolvedValue([]);
		render(Page);
		await screen.findByRole('link', { name: 'Default' });
		await waitFor(() => expect(within(rowOf('Acme')).getByRole('button', { name: 'Delete' })).toBeTruthy());
		expect(within(rowOf('Default')).getByRole('button', { name: 'Delete' })).toBeTruthy();
	});

	it('shows delete to an Owner of an empty organization, in that organization only', async () => {
		listProjectsMock.mockResolvedValue([]);
		getMeMock.mockResolvedValue(user([{ role: 'Organization Owner', domain: `org:${acme.id}` }]));
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(within(rowOf('Acme')).getByRole('button', { name: 'Delete' })).toBeTruthy());
		expect(within(rowOf('Default')).queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	it('hides delete for an organization that still has a project', async () => {
		listProjectsMock.mockResolvedValue([{ ...research, organization_id: acme.id, organization_slug: 'acme' }]);
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(within(rowOf('Acme')).getByRole('button', { name: 'Rename' })).toBeTruthy());
		expect(within(rowOf('Acme')).getByText(/1 project\b/)).toBeTruthy();
		expect(within(rowOf('Acme')).queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	it('gives an Organization Admin rename in its own organization only, and no delete', async () => {
		getMeMock.mockResolvedValue(acmeAdmin);
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(within(rowOf('Acme')).getByRole('button', { name: 'Rename' })).toBeTruthy());
		expect(within(rowOf('Default')).queryByRole('button', { name: 'Rename' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Delete' })).toBeNull();
	});

	it('gives a global Manager add (any signed-in user may create) but no rename or delete', async () => {
		getMeMock.mockResolvedValue(manager);
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(screen.getByRole('button', { name: 'Add organization' })).toBeTruthy());
		expect(screen.queryByRole('button', { name: /Rename|Delete/ })).toBeNull();
	});

	it('offers add to an Organization Admin, who is signed in', async () => {
		getMeMock.mockResolvedValue(acmeAdmin);
		render(Page);
		expect(await screen.findByRole('button', { name: 'Add organization' })).toBeTruthy();
	});

	it('hides add when /me could not be read', async () => {
		getMeMock.mockRejectedValue(new Error('down'));
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		await waitFor(() => expect(getMeMock).toHaveBeenCalled());
		expect(screen.queryByRole('button', { name: 'Add organization' })).toBeNull();
	});

	it('adds an organization', async () => {
		render(Page);
		fireEvent.click(await screen.findByRole('button', { name: 'Add organization' }));
		fireEvent.input(screen.getByLabelText('Name'), { target: { value: 'Acme' } });
		fireEvent.submit(screen.getByRole('form', { name: 'Add an organization' }));
		await waitFor(() => expect(createOrganizationMock).toHaveBeenCalledWith(undefined, { name: 'Acme', slug: 'acme' }));
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/orgs/acme'));
	});

	it('renames an organization by id', async () => {
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		fireEvent.click(await within(rowOf('Acme')).findByRole('button', { name: 'Rename' }));
		const form = screen.getByRole('form', { name: 'Rename Acme' });
		fireEvent.input(within(form).getByLabelText('Name'), { target: { value: 'Acme Inc' } });
		fireEvent.submit(form);
		await waitFor(() => expect(patchOrganizationMock).toHaveBeenCalledWith(undefined, acme.id, { name: 'Acme Inc' }));
	});

	it('shows the API reason when a delete is refused with 409', async () => {
		deleteOrganizationMock.mockRejectedValue(
			new ApiError(409, 'DELETE /api/v1/orgs/x', { type: 'about:blank', status: 409, title: 'Conflict', detail: 'the organization still has projects' })
		);
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		fireEvent.click(await within(rowOf('Acme')).findByRole('button', { name: 'Delete' }));
		fireEvent.click(within(screen.getByRole('alertdialog')).getByRole('button', { name: 'Remove' }));
		expect((await screen.findByRole('alert')).textContent).toBe('“Acme” cannot be removed. the organization still has projects');
		expect(deleteOrganizationMock).toHaveBeenCalledWith(undefined, acme.id);
	});

	it('removes only after Confirm in the shared dialog; Cancel and Escape remove nothing (IMM-2803)', async () => {
		render(Page);
		await screen.findByRole('link', { name: 'Acme' });
		const opener = await within(rowOf('Acme')).findByRole('button', { name: 'Delete' });
		opener.focus();
		fireEvent.click(opener);
		const dialog = await screen.findByRole('alertdialog', { name: 'Remove “Acme”?' });
		fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(document.activeElement).toBe(opener);
		fireEvent.click(opener);
		fireEvent.keyDown(await screen.findByRole('alertdialog'), { key: 'Escape' });
		expect(screen.queryByRole('alertdialog')).toBeNull();
		expect(deleteOrganizationMock).not.toHaveBeenCalled();
		fireEvent.click(opener);
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Remove' }));
		await waitFor(() => expect(deleteOrganizationMock).toHaveBeenCalledWith(undefined, acme.id));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
	});
});
