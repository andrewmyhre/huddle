import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { listOrganizationTokens, rotateOrganizationToken } from '$lib/api';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listOrganizationTokens: vi.fn(), rotateOrganizationToken: vi.fn() };
});

const listMock = vi.mocked(listOrganizationTokens);

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([]);
});

describe('organization Tokens tab (IMM-2843)', () => {
	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('shows the token form and the organization’s tokens to %s', async (_n, me) => {
		renderTab(Page, { me });
		expect(await screen.findByRole('heading', { name: 'Tokens' })).toBeTruthy();
		expect(screen.getByRole('form', { name: 'Create a token' })).toBeTruthy();
		expect(listMock).toHaveBeenCalledWith(undefined, acme.id);
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['nobody signed in', null]
	])('refuses %s, and requests nothing', (_n, me) => {
		renderTab(Page, { me });
		expect(screen.getByRole('alert').textContent).toContain('needs an Organization Admin or Owner');
		expect(screen.queryByRole('form', { name: 'Create a token' })).toBeNull();
		expect(listMock).not.toHaveBeenCalled();
	});

	it('offers Rotate on a token, confirms in the page, and shows the new secret once (IMM-2842)', async () => {
		const t = { id: 't1', organization_id: 'o', name: 'backend', role: 'Agent Client', permissions: [], status: 'active', created_by: 'u', created_at: '2026-11-01T00:00:00Z', last_used_at: null, expires_at: null, revoked_at: null, rotated_at: null } as never;
		listMock.mockResolvedValue([t]);
		vi.mocked(rotateOrganizationToken).mockResolvedValue({ token: { ...(t as object), name: 'backend-2' } as never, secret: 'hgo_' + 'C'.repeat(43), previous: t });
		renderTab(Page, { me: acmeAdmin });
		fireEvent.click(await screen.findByRole('button', { name: 'Rotate' }));
		fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Rotate' }));
		await waitFor(() => expect(rotateOrganizationToken).toHaveBeenCalledWith(undefined, acme.id, 't1'));
		expect((await screen.findByRole('region', { name: 'New token secret' })).textContent).toContain('You will not see it again');
	});
});
