import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor } from '@testing-library/svelte';
import { getOrganizationProjectLimit, ApiError } from '$lib/api';
import Page from './+page.svelte';
import { acme, research, user, acmeAdmin, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getOrganizationProjectLimit: vi.fn() };
});
const limitMock = vi.mocked(getOrganizationProjectLimit);

describe('projects tab (IMM-2365)', () => {
	beforeEach(() => {
		limitMock.mockReset();
		limitMock.mockResolvedValue({ project_count: 3, project_limit: 50, custom: false });
	});

	it("lists the organization's projects, each linked to its sessions list (IMM-2554)", async () => {
		renderTab(Page);
		expect(screen.getByRole('heading', { name: 'Projects' })).toBeTruthy();
		expect(screen.getByRole('list', { name: 'Projects in Acme' })).toBeTruthy();
		expect(screen.getByRole('link', { name: 'Research' }).getAttribute('href')).toBe(`/projects/${research.slug}?org=${research.organization_slug}`);
	});

	it('links by project id whatever the form of the instance', () => {
		renderTab(Page, { me: user(acmeAdmin.roles, false), multiOrg: false });
		expect(screen.getByRole('link', { name: 'Research' }).getAttribute('href')).toBe(`/projects/${research.slug}?org=${research.organization_slug}`);
	});

	it('says so when there are none', () => {
		renderTab(Page, { projects: [] });
		expect(screen.getByText('No projects you can see in this organization.')).toBeTruthy();
	});

	it('shows the same list to a lesser role', () => {
		renderTab(Page, { me: user([{ role: 'Contributor', domain: research.id }]), org: acme });
		expect(screen.getByRole('link', { name: 'Research' })).toBeTruthy();
	});

	it('offers + New Project with this organization chosen, to a caller who may create projects in it', () => {
		renderTab(Page);
		expect(screen.getByRole('link', { name: '+ New Project' }).getAttribute('href')).toBe(`/projects?new=${acme.id}`);
	});

	it('hides + New Project from a caller who may not create projects in this organization', () => {
		renderTab(Page, { me: user([{ role: 'Contributor', domain: research.id }]), org: acme });
		expect(screen.queryByRole('link', { name: '+ New Project' })).toBeNull();
	});

	// IMM-2849
	it('shows how many projects the organization has against its limit, for the organization and not the visible list', async () => {
		limitMock.mockResolvedValue({ project_count: 12, project_limit: 50, custom: false });
		renderTab(Page);
		await waitFor(() => expect(screen.getByTestId('project-limit').textContent?.trim()).toBe('12 of 50 projects'));
		expect(limitMock).toHaveBeenCalledWith(undefined, acme.id);
		expect(screen.getByTestId('project-limit').classList.contains('full')).toBe(false);
	});

	it('says new projects are refused at the limit, and over it', async () => {
		limitMock.mockResolvedValue({ project_count: 50, project_limit: 50, custom: false });
		const { unmount } = renderTab(Page);
		await waitFor(() => expect(screen.getByTestId('project-limit').textContent).toContain('50 of 50 projects. New projects are refused'));
		expect(screen.getByTestId('project-limit').classList.contains('full')).toBe(true);
		unmount();
		limitMock.mockResolvedValue({ project_count: 5, project_limit: 2, custom: true });
		renderTab(Page);
		await waitFor(() => expect(screen.getByTestId('project-limit').textContent).toContain('5 of 2 projects. New projects are refused'));
	});

	it('shows no limit line when the caller may not read it', async () => {
		limitMock.mockRejectedValue(new ApiError(403, 'GET /api/v1/orgs/x/project-limit', undefined));
		renderTab(Page);
		await waitFor(() => expect(limitMock).toHaveBeenCalled());
		expect(screen.queryByTestId('project-limit')).toBeNull();
		expect(screen.getByRole('heading', { name: 'Projects' })).toBeTruthy();
	});
});
