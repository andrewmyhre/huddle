import { describe, it, expect, vi, beforeEach } from 'vitest';
import type { Me } from '$lib/api';

// IMM-3243: the names a step's skill and profile pickers offer, by tier, and the Workflow Manager's names-only fallback.

const stepOptions = vi.fn();
const skillsList = vi.fn();
const profilesList = vi.fn();
const skillsTiers: unknown[] = [];

vi.mock('$lib/api/workflows', () => ({ workflowStepOptions: (org: string) => stepOptions(org) }));
vi.mock('$lib/api/skills', () => ({
	skillsRegistry: (tier: { tier: string }) => {
		skillsTiers.push(tier);
		return { list: () => skillsList(tier.tier) };
	}
}));
vi.mock('$lib/api/profiles', () => ({ profilesRegistry: (tier: { tier: string }) => ({ list: () => profilesList(tier.tier) }) }));

const { stepNameLoaders } = await import('./workflowStepNames');

const me = (...roles: [string, string][]) => ({ roles: roles.map(([role, domain]) => ({ role, domain })) }) as unknown as Me;

describe('stepNameLoaders (IMM-3243)', () => {
	beforeEach(() => {
		vi.clearAllMocks();
		skillsTiers.length = 0;
		skillsList.mockImplementation(async (tier: string) => [{ name: `${tier}-skill` }]);
		profilesList.mockImplementation(async (tier: string) => [{ name: `${tier}-profile` }]);
		stepOptions.mockResolvedValue({ skills: ['wm-skill'], profiles: ['wm-profile'] });
	});

	it('reads the organization tier for its Admin: names it, but not complete without the install tier', async () => {
		const { loadSkills, loadProfiles } = stepNameLoaders(me(['Organization Admin', 'org:o1']), 'o1');
		expect(await loadSkills()).toEqual({ names: ['organization-skill'], complete: false });
		expect(skillsTiers).toEqual([{ tier: 'organization', id: 'o1' }]);
		expect(await loadProfiles()).toEqual({ names: ['organization-profile'], complete: false });
		expect(stepOptions).not.toHaveBeenCalled();
	});

	it('reads both tiers for a global Admin who is also the organization’s Admin, complete when both answer', async () => {
		const { loadSkills } = stepNameLoaders(me(['Admin', 'global'], ['Organization Admin', 'org:o1']), 'o1');
		expect(await loadSkills()).toEqual({ names: ['organization-skill', 'install-skill'], complete: true });
		skillsList.mockImplementation(async (tier: string) => {
			if (tier === 'install') throw new Error('down');
			return [{ name: 'organization-skill' }];
		});
		expect(await loadSkills()).toEqual({ names: ['organization-skill'], complete: false });
	});

	it('falls back to the names-only step options for a Workflow Manager, who reads neither list', async () => {
		const { loadSkills, loadProfiles } = stepNameLoaders(me(['Workflow Manager', 'org:o1']), 'o1');
		expect(await loadSkills()).toEqual({ names: ['wm-skill'], complete: true });
		expect(await loadProfiles()).toEqual({ names: ['wm-profile'], complete: true });
		expect(stepOptions).toHaveBeenCalledWith('o1');
		expect(skillsList).not.toHaveBeenCalled();
	});

	it('is null (unknown) with no tier and no right to the step options, and throws when every tier fails', async () => {
		expect(await stepNameLoaders(me(['Contributor', 'org:o1']), 'o1').loadSkills()).toBeNull();
		expect(await stepNameLoaders(null, 'o1').loadProfiles()).toBeNull();
		skillsList.mockRejectedValue(new Error('down'));
		await expect(stepNameLoaders(me(['Organization Admin', 'org:o1']), 'o1').loadSkills()).rejects.toThrow('lists unavailable');
	});
});
