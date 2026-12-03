import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import { skillsRegistry, type Skill, type SkillsRegistry } from '$lib/api/skills';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

vi.mock('$lib/api/skills', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, skillsRegistry: vi.fn() };
});

const registryMock = vi.mocked(skillsRegistry);
Element.prototype.scrollIntoView = vi.fn();

const pdf: Skill = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'pdf',
	description: 'Work with PDF files',
	tier: 'organization',
	file_count: 2,
	size_bytes: 1024,
	sha256: 'ab',
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-28T00:00:00Z',
	updated_at: '2026-11-28T00:00:00Z'
};

function stub(): SkillsRegistry {
	const reg = { path: '/x', list: vi.fn(async () => [pdf]) } as unknown as SkillsRegistry;
	registryMock.mockReturnValue(reg);
	return reg;
}

beforeEach(() => vi.clearAllMocks());

describe('organization Skills tab (IMM-2880)', () => {
	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('lists the organization’s skills for %s, over the organization routes, with the controls', async (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		const list = await screen.findByRole('list', { name: 'Skills' });
		expect(within(list).getByText('pdf', { selector: 'code' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith({ tier: 'organization', id: acme.id });
		expect(reg.list).toHaveBeenCalled();
		expect(screen.getByRole('form', { name: 'Add a skill' })).toBeTruthy();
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
		expect(screen.queryByRole('list', { name: 'Skills' })).toBeNull();
		expect(reg.list).not.toHaveBeenCalled();
	});
});
