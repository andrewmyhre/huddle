import { organizationAccess, type Me } from '$lib/api';
import { workflowStepOptions } from '$lib/api/workflows';
import { skillsRegistry } from '$lib/api/skills';
import { profilesRegistry } from '$lib/api/profiles';

/** The names a loader found, and whether every tier that applies answered (NamePicker's NameList). */
export type StepNameList = { names: string[]; complete: boolean };

/**
 * The loaders of the names a step's skill and profile pickers offer (IMM-3243: moved here from the classic workflow
 * page so the new editor uses the same ones): the organization's skills or profiles (for a person who may read them)
 * and the install's (for the global Admin). A Workflow Manager holds neither right, so it reads the names-only step
 * options (IMM-3107), the organization's and the install's together; a project's own skills and profiles resolve at
 * run time.
 */
export function stepNameLoaders(me: Me | null, orgID: string): { loadSkills: () => Promise<StepNameList | null>; loadProfiles: () => Promise<StepNameList | null> } {
	const access = organizationAccess(me);
	const canManage = access.canManageWorkflows(orgID);
	const globalAdmin = (me?.roles ?? []).some((r) => r.role === 'Admin' && r.domain === 'global');
	async function loadSkills(): Promise<StepNameList | null> {
		const tiers = [...(access.canManageSkills(orgID) ? [skillsRegistry({ tier: 'organization', id: orgID })] : []), ...(globalAdmin ? [skillsRegistry({ tier: 'install' })] : [])];
		if (tiers.length === 0 && canManage) return { names: (await workflowStepOptions(orgID)).skills, complete: true };
		return namesOf(await Promise.allSettled(tiers.map((r) => r.list())), tiers.length === 2);
	}
	/** The names a step's profile picker offers, by the same rule as the skills. */
	async function loadProfiles(): Promise<StepNameList | null> {
		const tiers = [...(access.canManageProfiles(orgID) ? [profilesRegistry({ tier: 'organization', id: orgID })] : []), ...(globalAdmin ? [profilesRegistry({ tier: 'install' })] : [])];
		if (tiers.length === 0 && canManage) return { names: (await workflowStepOptions(orgID)).profiles, complete: true };
		return namesOf(await Promise.allSettled(tiers.map((r) => r.list())), tiers.length === 2);
	}
	return { loadSkills, loadProfiles };
}

/**
 * The names from the tiers that answered. No tier to ask (a Workflow Manager may write workflows but not read the
 * lists) is null, "unknown", not empty. Complete means both the organization and install tiers were asked and
 * answered; install names apply in every organization, so a partial list cannot say a name is missing. Every tier
 * failing throws, so the field falls back to text.
 */
function namesOf(results: PromiseSettledResult<{ name: string }[]>[], both: boolean): StepNameList | null {
	if (results.length === 0) return null;
	const ok = results.filter((r): r is PromiseFulfilledResult<{ name: string }[]> => r.status === 'fulfilled');
	if (ok.length === 0) throw new Error('lists unavailable');
	return { names: ok.flatMap((r) => r.value.map((x) => x.name)), complete: both && ok.length === results.length };
}
