import { ApiError, createApiClient, problemText, projectPath, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * Named sub-agent profiles at the three tiers (IMM-2894, epic IMM-2889): the
 * client the Profiles tabs call. A profile names a role (`coder`) and says which
 * provider, model, tools and system prompt it runs with. The routes (IMM-2891):
 *
 *   /api/v1/projects/{projectID}/profiles   project  (ProjectProfiles)
 *   /api/v1/orgs/{orgID}/profiles           organization (OrganizationProfiles)
 *   /api/v1/admin/profiles                  install (InstallProfiles, global Admin)
 *
 * and a project also has its effective set, the profiles it inherits too, and a
 * per-project switch-off of an inherited one:
 *
 *   GET    /api/v1/projects/{projectID}/effective-profiles
 *   PUT    .../effective-profiles/{profileID}/override     switch it off
 *   DELETE .../effective-profiles/{profileID}/override     switch it back on
 *
 * A write is create (POST) or replace (PUT), and a replace sets every field: an
 * omitted optional field is cleared. allowed_tools has three states on the wire:
 * omitted is the launch default (null in the answer), [] is no tools.
 */
export type Profile = components['schemas']['Profile'];
export type ProfileTier = Profile['tier'];
export type EffectiveProfile = components['schemas']['EffectiveProfile'];
export type ProfileBody = components['schemas']['ProfileBody'];

export type ProfileScope = { tier: 'project'; id: string } | { tier: 'organization'; id: string } | { tier: 'install' };

export const PROJECT_PROFILES_PATH = '/api/v1/projects/{projectID}/profiles' satisfies keyof paths;
export const ORGANIZATION_PROFILES_PATH = '/api/v1/orgs/{orgID}/profiles' satisfies keyof paths;
export const INSTALL_PROFILES_PATH = '/api/v1/admin/profiles' satisfies keyof paths;
const EFFECTIVE_PATH = '/api/v1/projects/{projectID}/effective-profiles' satisfies keyof paths;

/** The base path of a scope's own profiles. */
export function profilesScopePath(scope: ProfileScope): string {
	if (scope.tier === 'project') return `${projectPath(scope.id)}/profiles`;
	if (scope.tier === 'organization') return `/api/v1/orgs/${encodeURIComponent(scope.id)}/profiles`;
	return INSTALL_PROFILES_PATH;
}

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

export interface ProfilesRegistry {
	path: string;
	list(): Promise<Profile[]>;
	create(body: ProfileBody): Promise<Profile>;
	replace(profileID: string, body: ProfileBody): Promise<Profile>;
	remove(profileID: string): Promise<void>;
	/** Project tier only: the effective set. */
	effective(): Promise<EffectiveProfile[]>;
	/** Project tier only: switch an inherited profile off (false) or back on (true). */
	setUse(profileID: string, use: boolean): Promise<EffectiveProfile>;
}

/**
 * The operations over one scope. The three tiers share their shapes, so this is
 * one function over a path, as skillsRegistry is: the generated client types
 * each tier's routes separately and the calls are untyped here, in one place.
 */
export function profilesRegistry(scope: ProfileScope, client?: ApiClient): ProfilesRegistry {
	const base = scope.tier === 'project' ? PROJECT_PROFILES_PATH : scope.tier === 'organization' ? ORGANIZATION_PROFILES_PATH : INSTALL_PROFILES_PATH;
	const idParams = (profileID?: string) => ({
		path: {
			...(scope.tier === 'project' ? { projectID: scope.id } : scope.tier === 'organization' ? { orgID: scope.id } : {}),
			...(profileID ? { profileID } : {})
		}
	});
	const path = profilesScopePath(scope);
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const one = `${base}/{profileID}`;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} ${path}`, problemOf(error));
	const projectID = scope.tier === 'project' ? scope.id : '';
	return {
		path,
		async list() {
			const { data, error, response } = await c.GET(base, { params: idParams() });
			if (!response.ok || !data) throw fail('GET', response, error);
			return (data.profiles ?? []) as Profile[];
		},
		async create(body) {
			const { data, error, response } = await c.POST(base, { params: idParams(), body });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.profile as Profile;
		},
		async replace(profileID, body) {
			const { data, error, response } = await c.PUT(one, { params: idParams(profileID), body });
			if (!response.ok || !data) throw fail('PUT', response, error);
			return data.profile as Profile;
		},
		async remove(profileID) {
			const { error, response } = await c.DELETE(one, { params: idParams(profileID) });
			if (!response.ok) throw fail('DELETE', response, error);
		},
		async effective() {
			const { data, error, response } = await c.GET(EFFECTIVE_PATH, { params: { path: { projectID } } });
			if (!response.ok || !data) throw fail('GET effective-profiles', response, error);
			return (data.profiles ?? []) as EffectiveProfile[];
		},
		async setUse(profileID, use) {
			const target = `${EFFECTIVE_PATH}/{profileID}/override`;
			const args = { params: { path: { projectID, profileID } } };
			const { data, error, response } = use ? await c.DELETE(target, args) : await c.PUT(target, args);
			if (!response.ok || !data) throw fail(`${use ? 'DELETE' : 'PUT'} override`, response, error);
			return data.profile as EffectiveProfile;
		}
	};
}

const OWNER = { project: 'this project’s', organization: 'this organization’s', install: 'the installation’s' } as const;

/**
 * Plain words for a failed profile call, by status. A 422 (the validator's
 * reason: a model the tier may not use, a bad tool name) and a 409 (the name is
 * taken in this tier) carry the server's own text, shown as text only. `what` is
 * the verb for a 403 ("change").
 */
export function profileErrorText(e: unknown, tier: ProfileScope['tier'], what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 422) return detail !== '' ? `That profile was not saved: ${detail}` : 'That profile was not saved: the server refused its fields.';
		if (e.status === 409) return detail !== '' ? detail : 'A profile with that name already exists in this tier.';
		if (e.status === 403) return `You do not have permission to ${what} ${OWNER[tier]} profiles.`;
		if (e.status === 404) return 'That profile is already gone.';
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}
