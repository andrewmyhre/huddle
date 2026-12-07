import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { profilesRegistry, type Profile, type ProfilesRegistry } from '$lib/api/profiles';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api/profiles', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, profilesRegistry: vi.fn() };
});

const registryMock = vi.mocked(profilesRegistry);
Element.prototype.scrollIntoView = vi.fn();

const coder: Profile = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'coder',
	description: 'Writes code',
	tier: 'organization',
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
	updated_at: '2026-11-28T00:00:00Z'
};

function stub(): ProfilesRegistry {
	const reg = { path: '/x', list: vi.fn(async () => [coder]) } as unknown as ProfilesRegistry;
	registryMock.mockReturnValue(reg);
	return reg;
}

beforeEach(() => vi.clearAllMocks());

describe('organization Profiles tab (IMM-2894)', () => {
	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('lists the organization’s profiles for %s, over the organization routes, with the controls', async (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		const list = await screen.findByRole('list', { name: 'Profiles' });
		expect(within(list).getByText('coder', { selector: 'code' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith({ tier: 'organization', id: acme.id });
		expect(reg.list).toHaveBeenCalled();
		expect(screen.getByRole('button', { name: 'Add a profile' })).toBeTruthy();
		expect(within(list).getByRole('button', { name: /Delete/ })).toBeTruthy();
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['nobody signed in', null]
	])('says what it needs, and loads nothing, for %s', (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		expect(screen.getByRole('alert').textContent).toContain('needs an Organization Admin or Owner');
		expect(screen.queryByRole('list', { name: 'Profiles' })).toBeNull();
		expect(reg.list).not.toHaveBeenCalled();
	});
});
