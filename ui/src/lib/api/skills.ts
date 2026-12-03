import { ApiError, createApiClient, problemText, projectPath, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * Skills at the three tiers (IMM-2880, epic IMM-2875): the client the Skills
 * tabs call. A skill is an uploaded zip (the agentskills.io format); the same
 * routes exist at each tier (IMM-2877):
 *
 *   /api/v1/projects/{projectID}/skills   project  (ProjectSkills)
 *   /api/v1/orgs/{orgID}/skills           organization (OrganizationSkills)
 *   /api/v1/admin/skills                  install (InstallSkills, global Admin)
 *
 * and a project also has its effective set, the skills it inherits too, and a
 * per-project switch-off of an inherited one (IMM-2878):
 *
 *   GET    /api/v1/projects/{projectID}/effective-skills
 *   PUT    .../effective-skills/{skillID}/override     switch it off
 *   DELETE .../effective-skills/{skillID}/override     switch it back on
 *   GET    .../effective-skills/{skillID}/bundle       download any skill of the set
 *
 * The upload is multipart/form-data with the zip in the `bundle` field. A
 * replace is PUT .../{skillID}/bundle; the zip's SKILL.md names the skill, so
 * a replace that would rename it is 409 unless it carries rename=true.
 */
export type Skill = components['schemas']['Skill'];
export type SkillTier = Skill['tier'];

/** One skill of a project's effective set (IMM-2878): a Skill plus whether the project switched it off. */
export type EffectiveSkill = components['schemas']['EffectiveSkill'];

export type SkillScope = { tier: 'project'; id: string } | { tier: 'organization'; id: string } | { tier: 'install' };

export const PROJECT_SKILLS_PATH = '/api/v1/projects/{projectID}/skills' satisfies keyof paths;
export const ORGANIZATION_SKILLS_PATH = '/api/v1/orgs/{orgID}/skills' satisfies keyof paths;
export const INSTALL_SKILLS_PATH = '/api/v1/admin/skills' satisfies keyof paths;

/** The largest zip the server takes (skills.MaxUploadBytes), for the hint and a check before sending. */
export const SKILL_MAX_BYTES = 8 * 1024 * 1024;

/** The base path of a scope's own skills. */
export function skillsScopePath(scope: SkillScope): string {
	if (scope.tier === 'project') return `${projectPath(scope.id)}/skills`;
	if (scope.tier === 'organization') return `/api/v1/orgs/${encodeURIComponent(scope.id)}/skills`;
	return '/api/v1/admin/skills';
}

/** Where a skill's zip is downloaded from: a plain link, so the browser saves it with the server's file name. */
export function skillBundleHref(scope: SkillScope, skillID: string, opts: { inherited?: boolean } = {}): string {
	if (scope.tier === 'project' && opts.inherited) {
		return `${projectPath(scope.id)}/effective-skills/${encodeURIComponent(skillID)}/bundle`;
	}
	return `${skillsScopePath(scope)}/${encodeURIComponent(skillID)}/bundle`;
}

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

export interface SkillsRegistry {
	path: string;
	list(): Promise<Skill[]>;
	upload(file: File): Promise<Skill>;
	replace(skillID: string, file: File, rename: boolean): Promise<Skill>;
	remove(skillID: string): Promise<void>;
	/** Project tier only: the effective set. */
	effective(): Promise<EffectiveSkill[]>;
	/** Project tier only: switch an inherited skill off (false) or back on (true). */
	setUse(skillID: string, use: boolean): Promise<EffectiveSkill>;
}

const form = (file: File) => {
	const fd = new FormData();
	fd.append('bundle', file, file.name);
	return fd;
};

/**
 * The operations over one scope. The three tiers share their shapes, so this is
 * one function over a path, as mcpRegistry is: the generated client types each
 * tier's routes separately and the calls are untyped here, in one place.
 */
export function skillsRegistry(scope: SkillScope, client?: ApiClient): SkillsRegistry {
	const base =
		scope.tier === 'project' ? PROJECT_SKILLS_PATH : scope.tier === 'organization' ? ORGANIZATION_SKILLS_PATH : INSTALL_SKILLS_PATH;
	const idParams = (skillID?: string) => ({
		path: {
			...(scope.tier === 'project' ? { projectID: scope.id } : scope.tier === 'organization' ? { orgID: scope.id } : {}),
			...(skillID ? { skillID } : {})
		}
	});
	const path = skillsScopePath(scope);
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const one = `${base}/{skillID}`;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} ${path}`, problemOf(error));
	const projectID = scope.tier === 'project' ? scope.id : '';
	const effectiveBase = '/api/v1/projects/{projectID}/effective-skills';
	return {
		path,
		async list() {
			const { data, error, response } = await c.GET(base, { params: idParams() });
			if (!response.ok || !data) throw fail('GET', response, error);
			return (data.skills ?? []) as Skill[];
		},
		async upload(file) {
			const { data, error, response } = await c.POST(base, { params: idParams(), body: { bundle: '' }, bodySerializer: () => form(file) });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.skill as Skill;
		},
		async replace(skillID, file, rename) {
			const { data, error, response } = await c.PUT(`${one}/bundle`, {
				params: { ...idParams(skillID), query: rename ? { rename: true } : {} },
				body: { bundle: '' },
				bodySerializer: () => form(file)
			});
			if (!response.ok || !data) throw fail('PUT', response, error);
			return data.skill as Skill;
		},
		async remove(skillID) {
			const { error, response } = await c.DELETE(one, { params: idParams(skillID) });
			if (!response.ok) throw fail('DELETE', response, error);
		},
		async effective() {
			const { data, error, response } = await c.GET(effectiveBase, { params: { path: { projectID } } });
			if (!response.ok || !data) throw fail('GET effective-skills', response, error);
			return (data.skills ?? []) as EffectiveSkill[];
		},
		async setUse(skillID, use) {
			const target = `${effectiveBase}/{skillID}/override`;
			const args = { params: { path: { projectID, skillID } } };
			const { data, error, response } = use ? await c.DELETE(target, args) : await c.PUT(target, args);
			if (!response.ok || !data) throw fail(`${use ? 'DELETE' : 'PUT'} override`, response, error);
			return data.skill as EffectiveSkill;
		}
	};
}

/** Whether a failed replace is the 409 that says the zip's SKILL.md names a different skill, which rename=true allows. */
export function isNameChanged(e: unknown): boolean {
	if (!(e instanceof ApiError) || e.status !== 409) return false;
	const detail = (e.problem as { detail?: unknown } | undefined)?.detail;
	return typeof detail === 'string' && detail.includes('names a different skill');
}

const OWNER = { project: 'this project’s', organization: 'this organization’s', install: 'the installation’s' } as const;

/**
 * Plain words for a failed skill call, by status. A 400 carries the validator's
 * own message (skills.ErrInvalid: what is wrong with the zip), shown as text
 * only. `what` is the verb for a 403 ("change").
 */
export function skillErrorText(e: unknown, tier: SkillScope['tier'], what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 400) return detail !== '' ? `That zip is not a valid skill: ${detail}` : 'That file is not a valid skill zip.';
		if (e.status === 413) return `That file is too large. A skill zip can be at most ${SKILL_MAX_BYTES / (1024 * 1024)} MiB.`;
		if (e.status === 403) return `You do not have permission to ${what} ${OWNER[tier]} skills.`;
		if (e.status === 404) return 'That skill is already gone.';
		if (e.status === 409) {
			if (isNameChanged(e)) return 'That zip’s SKILL.md names a different skill, so it was not applied.';
			return 'A skill with that name already exists here. Replace that skill instead, or change the name in SKILL.md.';
		}
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}

/** A size for a row: 12 B, 3.4 KiB, 1.2 MiB. */
export function formatBytes(n: number): string {
	if (n < 1024) return `${n} B`;
	if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KiB`;
	return `${(n / (1024 * 1024)).toFixed(1)} MiB`;
}
