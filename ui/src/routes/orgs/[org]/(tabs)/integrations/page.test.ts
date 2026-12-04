import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/svelte';
import Page from './+page.svelte';
import { listIntegrationKinds, listOrgIntegrations } from '$lib/api/integrations';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api/integrations', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listIntegrationKinds: vi.fn(), listOrgIntegrations: vi.fn() };
});

const kindsMock = vi.mocked(listIntegrationKinds);
const listMock = vi.mocked(listOrgIntegrations);

beforeEach(() => {
	vi.clearAllMocks();
	kindsMock.mockResolvedValue([]);
	listMock.mockResolvedValue([]);
});

describe('organization Integrations tab (IMM-2999)', () => {
	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('loads the organization’s kinds and installed integrations for %s, and shows the empty state', async (_n, me) => {
		renderTab(Page, { me });
		expect(await screen.findByText(/No integrations are available on this server yet/)).toBeTruthy();
		expect(kindsMock).toHaveBeenCalledWith(undefined, acme.id);
		expect(listMock).toHaveBeenCalledWith(undefined, acme.id);
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['nobody signed in', null]
	])('says what it needs, and loads nothing, for %s', (_n, me) => {
		renderTab(Page, { me });
		expect(screen.getByRole('alert').textContent).toContain('needs an Organization Admin or Owner');
		expect(kindsMock).not.toHaveBeenCalled();
		expect(listMock).not.toHaveBeenCalled();
	});
});
