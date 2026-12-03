import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import Page from './+page.svelte';
import { listOrganizations, getMe, ApiError, type Me, type Organization } from '$lib/api';

vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listOrganizations: vi.fn(), getMe: vi.fn() };
});

const listOrgsMock = vi.mocked(listOrganizations);
const getMeMock = vi.mocked(getMe);

const org = (slug: string, id: string): Organization => ({
	id,
	name: slug.toUpperCase(),
	slug,
	created_by: 'u-1',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
});
const acme = org('acme', '00000000-0000-4000-8000-000000000002');
const beta = org('beta', '00000000-0000-4000-8000-000000000003');

const me = (...bindings: [string, string][]): Me => ({
	id: 'u-1',
	name: 'Ada',
	email: '',
	avatar: '',
	roles: bindings.map(([role, domain]) => ({ role, domain })),
	multiple_organizations: true
});

beforeEach(() => {
	vi.clearAllMocks();
	listOrgsMock.mockResolvedValue([acme, beta]);
});

describe('/providers (moved under the organization, IMM-2243)', () => {
	it('goes straight to the only organization whose providers the caller reads', async () => {
		getMeMock.mockResolvedValue(me(['Provider Manager', `org:${acme.id}`], ['Contributor', `org:${beta.id}`]));
		render(Page);
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/orgs/acme/providers', { replaceState: true }));
	});

	it('offers the choice when the caller reads the providers of several', async () => {
		getMeMock.mockResolvedValue(me(['Provider Manager', `org:${acme.id}`], ['Organization Owner', `org:${beta.id}`]));
		render(Page);
		const link = await screen.findByRole('link', { name: 'BETA' });
		expect(link.getAttribute('href')).toBe('/orgs/beta/providers');
		expect(screen.getByRole('link', { name: 'ACME' }).getAttribute('href')).toBe('/orgs/acme/providers');
		expect(goto).not.toHaveBeenCalled();
	});

	it('says so when the caller reads the providers of none', async () => {
		getMeMock.mockResolvedValue(me(['Contributor', `org:${acme.id}`]));
		render(Page);
		expect(await screen.findByText('You do not manage providers in any organization.')).toBeTruthy();
		expect(goto).not.toHaveBeenCalled();
	});

	it('shows a failure to load as an alert', async () => {
		listOrgsMock.mockRejectedValue(new ApiError(500, 'GET /api/v1/orgs'));
		getMeMock.mockResolvedValue(me());
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('Could not load your organizations');
	});
});
