import { describe, it, expect, vi } from 'vitest';
import {
	createApiClient,
	getMe,
	setSessionPermissionMode,
	getProjectPermissionMode,
	setProjectPermissionMode,
	getOrganizationPermissionMode,
	setOrganizationPermissionMode,
	getInstallPermissionMode,
	setInstallPermissionMode,
	signOut,
	roleLabel,
	ApiError,
	SIGN_IN_PATH,
	LOGOUT_PATH,
	PROVIDER_KINDS,
	listOrganizationProviders,
	listInstallProviders,
	createInstallProvider,
	patchInstallProvider,
	deleteInstallProvider,
	listInstallProviderModels,
	getInstallDefault,
	setInstallDefault,
	createOrganizationProvider,
	patchOrganizationProvider,
	deleteOrganizationProvider,
	listOrganizationProviderModels,
	organizationProvidersPath,
	providerAccess,
	grantableOrganizationRoles,
projectPath,
	listProjects,
	patchProject,
	deleteProject,
	listProjectProviders,
	projectAccess,
	problemText,
	listSessions,
	createSession,
	getSession,
	listSessionEvents,
	sendSessionMessage,
	stopSession,
	deleteSession,
	deleteSessions,
	renameSession,
	canDeleteSession,
	sessionPath,
	listProjectTokens,
	createProjectToken,
	revokeProjectToken,
	projectTokensPath,
	PROJECT_TOKEN_ROLES,
	canManageOrganizationTokens,
	canManageInstallTokens,
	listOrganizationTokens,
	createOrganizationToken,
	revokeOrganizationToken,
	listInstallTokens,
	createInstallToken,
	revokeInstallToken,
	listPersonalTokens,
	createPersonalToken,
	revokePersonalToken,
	rotatePersonalToken,
	PROJECT_TOKEN_GRID,
	tokenPermissionKey,
	getMySettings,
	patchMySettings,
	ME_SETTINGS_PATH,
	getProject,
	ORGANIZATION_HEADER,
	listOrganizations,
	createOrganization,
	getOrganization,
	patchOrganization,
	deleteOrganization,
	organizationPath,
	createOrganizationProject,
	listOrganizationBindings,
	bindOrganizationRole,
	unbindOrganizationRole,
	listOrganizationInvitations,
	inviteToOrganization,
	revokeInvitation,
	organizationAccess,
	listActivity,
	getActivityCounts,
	listSessionPage,
	listActivityCounts,
	ACTIVITY_COUNTS_PATH,
	canReadActivityCounts,
	canReadActivity,
	listRequests,
	listSessionInvitations,
	deleteProjectPermissionRule,
	createProjectPermissionRule,
	listOrganizationPermissionRules,
	createOrganizationPermissionRule,
	deleteOrganizationPermissionRule,
	listInstallPermissionRules,
	createInstallPermissionRule,
	deleteInstallPermissionRule,
	setProjectPermissionRuleOff,
	processNextRequest,
	sendNowRequest,
	cancelQueuedRequest,
	cancelTurn,
	compactSession,
	redirectRequest,
	REQUESTS_PATH,
	ACTIVITY_PATH,
	type Organization,
	type RoleBinding,
	type UserSettings,
	type ProjectToken,
	type Me,
	type Provider,
	type CreateProviderInput,
	type Project,
	type Session,
	type SessionDetail,
	type SessionMessage,
	type SessionEventsPage,
	type CreateSessionInput,
	listUsers,
	USERS_PATH,
	shortImageReference
} from './index';

const robin: Me = {
	id: '100000000000000000001',
	name: 'Robin Vale',
	email: 'robin@example.com',
	avatar: 'https://lh3.googleusercontent.com/a/robin',
	roles: [{ role: 'Admin', domain: 'global' }],
	multiple_organizations: false
};

function json(status: number, body: unknown): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': status < 400 ? 'application/json' : 'application/problem+json' }
	});
}

/** A client whose fetch records each request and answers with res. */
function clientAnswering(res: Response) {
	const seen: Request[] = [];
	const fetch = vi.fn(async (input: Request) => {
		seen.push(input);
		return res;
	}) as unknown as typeof globalThis.fetch;
	return { client: createApiClient({ baseUrl: 'https://huddle.test', fetch }), seen };
}

describe('paths', () => {
	it('signs in and out at the API routes', () => {
		expect(SIGN_IN_PATH).toBe('/auth/google');
		expect(LOGOUT_PATH).toBe('/api/v1/auth/logout');
	});
});

describe('getMe', () => {
	it('returns the user from GET /api/v1/me, sending the session cookie', async () => {
		const { client, seen } = clientAnswering(json(200, robin));
		expect(await getMe(client)).toEqual(robin);
		expect(seen).toHaveLength(1);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/me');
		expect(seen[0].credentials).toBe('same-origin');
	});

	it('returns null when the API answers 401', async () => {
		const { client } = clientAnswering(json(401, { status: 401, title: 'Unauthorized' }));
		expect(await getMe(client)).toBeNull();
	});

	it('throws on any other failure rather than showing a signed-out page', async () => {
		const { client } = clientAnswering(json(503, { status: 503 }));
		await expect(getMe(client)).rejects.toEqual(new ApiError(503));
	});
});

describe('signOut', () => {
	it('posts to /api/v1/auth/logout through the generated client, sending the session cookie', async () => {
		const { client, seen } = clientAnswering(new Response(null, { status: 204 }));
		await signOut(client);
		expect(seen).toHaveLength(1);
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/auth/logout');
		expect(seen[0].credentials).toBe('same-origin');
	});

	it('throws when the API refuses', async () => {
		const { client } = clientAnswering(json(503, { status: 503 }));
		await expect(signOut(client)).rejects.toEqual(new ApiError(503, 'POST /api/v1/auth/logout'));
	});
});

describe('the default client', () => {
	// The app uses createApiClient() with no base URL. The spec's paths carry
	// the /api/v1 prefix, so a request must name it exactly once.
	it('requests same-origin /api/v1 paths, prefixed exactly once', async () => {
		const urls: string[] = [];
		const fetch = vi.fn(async (input: Request) => {
			urls.push(input.url);
			return input.method === 'GET' ? json(200, robin) : new Response(null, { status: 204 });
		}) as unknown as typeof globalThis.fetch;
		const client = createApiClient({ fetch });
		await getMe(client);
		await signOut(client);
		expect(urls.map((u) => new URL(u, location.origin).pathname)).toEqual(['/api/v1/me', '/api/v1/auth/logout']);
		for (const u of urls) expect(new URL(u, location.origin).origin).toBe(location.origin);
	});
});

describe('roleLabel', () => {
	it('names the role and the domain it applies in', () => {
		expect(roleLabel({ role: 'Admin', domain: 'global' })).toBe('Admin (global)');
		expect(roleLabel({ role: 'Contributor', domain: 'proj-a' })).toBe('Contributor (proj-a)');
	});
});

const provider: Provider = {
	id: '2f9e3a1e-0000-4000-8000-000000000001',
	allowed_models: [],
	name: 'Anthropic',
	kind: 'anthropic_api_key',
	base_url: 'https://api.anthropic.com',
	credential_set: true,
	inline_attachments: true,
	concurrency_limit: 4,
	run_cap_seconds: null,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const project: Project = {
	id: '5a0c8b2d-0000-4000-8000-000000000002',
	name: 'Research',
	slug: 'research',
	organization_id: '00000000-0000-4000-8000-000000000001',
	organization_slug: 'default',
	allowed_providers: [{ provider_id: provider.id, models: ['claude-3-opus'] }],
	created_by: '100000000000000000001',
	default: null,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

describe('PROVIDER_KINDS', () => {
	it('lists exactly the kinds the API accepts, in form order (IMM-2046 removed anthropic_subscription)', () => {
		expect(PROVIDER_KINDS).toEqual(['anthropic_api_key', 'openai_compatible', 'litellm', 'ollama', 'deepseek']);
	});
});

const ORG = 'acme';

describe('install provider routes (IMM-2729)', () => {
	const P = '/api/v1/admin/providers';

	it('lists GET /api/v1/admin/providers and throws the status on a 403', async () => {
		const ok = clientAnswering(json(200, { providers: [provider] }));
		expect(await listInstallProviders(ok.client)).toEqual([provider]);
		expect(ok.seen[0].method).toBe('GET');
		expect(new URL(ok.seen[0].url).pathname).toBe(P);
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listInstallProviders(no.client)).rejects.toMatchObject({ status: 403, operation: `GET ${P}` });
	});

	it('creates with POST, sending the body as given, and throws on a 409', async () => {
		const body: CreateProviderInput = { name: 'Shared', kind: 'anthropic_api_key', credential: 'sk-1', concurrency_limit: 2 };
		const ok = clientAnswering(json(201, provider));
		expect(await createInstallProvider(ok.client, body)).toEqual(provider);
		expect(ok.seen[0].method).toBe('POST');
		expect(new URL(ok.seen[0].url).pathname).toBe(P);
		expect(JSON.parse(await ok.seen[0].text())).toEqual(body);
		const no = clientAnswering(json(409, { status: 409, title: 'Conflict', type: 'about:blank' }));
		await expect(createInstallProvider(no.client, body)).rejects.toMatchObject({ status: 409, operation: `POST ${P}` });
	});

	it('patches the provider route, a null credential clears it', async () => {
		const { client, seen } = clientAnswering(json(200, provider));
		await patchInstallProvider(client, provider.id, { credential: null });
		expect(seen[0].method).toBe('PATCH');
		expect(new URL(seen[0].url).pathname).toBe(`${P}/${provider.id}`);
		expect(JSON.parse(await seen[0].text())).toEqual({ credential: null });
		const no = clientAnswering(json(404, { status: 404, title: 'Not Found', type: 'about:blank' }));
		await expect(patchInstallProvider(no.client, provider.id, {})).rejects.toMatchObject({ status: 404, operation: `PATCH ${P}/${provider.id}` });
	});

	it('deletes the provider route and returns nothing on 204', async () => {
		const ok = clientAnswering(new Response(null, { status: 204 }));
		await expect(deleteInstallProvider(ok.client, provider.id)).resolves.toBeUndefined();
		expect(ok.seen[0].method).toBe('DELETE');
		expect(new URL(ok.seen[0].url).pathname).toBe(`${P}/${provider.id}`);
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(deleteInstallProvider(no.client, provider.id)).rejects.toMatchObject({ status: 403, operation: `DELETE ${P}/${provider.id}` });
	});

	it('lists the upstream models of an install provider', async () => {
		const ok = clientAnswering(json(200, { models: ['a', 'b'], capabilities: [] }));
		expect(await listInstallProviderModels(ok.client, provider.id)).toEqual(['a', 'b']);
		expect(new URL(ok.seen[0].url).pathname).toBe(`${P}/${provider.id}/models`);
		const no = clientAnswering(json(502, { status: 502, title: 'Bad Gateway', type: 'about:blank' }));
		await expect(listInstallProviderModels(no.client, provider.id)).rejects.toMatchObject({ status: 502 });
	});

	it('reads and writes the install default at /api/v1/admin/provider-default', async () => {
		const def = { provider_id: provider.id, model: 'm1' };
		const get = clientAnswering(json(200, def));
		expect(await getInstallDefault(get.client)).toEqual(def);
		expect(new URL(get.seen[0].url).pathname).toBe('/api/v1/admin/provider-default');
		const put = clientAnswering(json(200, def));
		expect(await setInstallDefault(put.client, def)).toEqual(def);
		expect(put.seen[0].method).toBe('PUT');
		expect(JSON.parse(await put.seen[0].text())).toEqual(def);
		const bad = clientAnswering(json(422, { status: 422, title: 'Unprocessable', type: 'about:blank' }));
		await expect(setInstallDefault(bad.client, { provider_id: null, model: null })).rejects.toMatchObject({ status: 422, operation: 'PUT /api/v1/admin/provider-default' });
		await expect(getInstallDefault(clientAnswering(json(403, { status: 403, title: 'F', type: 'about:blank' })).client)).rejects.toMatchObject({ status: 403 });
	});
});

describe('organization provider routes (IMM-2243)', () => {
	it('sit under the organization, by id or slug', () => {
		expect(organizationProvidersPath(ORG)).toBe('/api/v1/orgs/acme/providers');
	});

	it('lists GET /api/v1/orgs/{org}/providers', async () => {
		const { client, seen } = clientAnswering(json(200, { providers: [provider] }));
		expect(await listOrganizationProviders(client, ORG)).toEqual([provider]);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/orgs/acme/providers');
	});

	it('throws on a 403 so the page can say so', async () => {
		const { client } = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listOrganizationProviders(client, ORG)).rejects.toMatchObject({
			status: 403,
			operation: 'GET /api/v1/orgs/acme/providers'
		});
	});

	it('creates with POST, sending the body as given', async () => {
		const { client, seen } = clientAnswering(json(201, provider));
		const body: CreateProviderInput = {
			name: 'Anthropic',
			kind: 'anthropic_api_key',
			base_url: 'https://api.anthropic.com',
			credential: 'sk-ant-123'
		};
		expect(await createOrganizationProvider(client, ORG, body)).toEqual(provider);
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/orgs/acme/providers');
		expect(JSON.parse(await seen[0].text())).toEqual(body);
	});

	it('throws with the status and problem when a create is refused', async () => {
		const { client } = clientAnswering(json(409, { status: 409, title: 'Conflict', type: 'about:blank' }));
		await expect(createOrganizationProvider(client, ORG, { name: 'x', kind: 'ollama' })).rejects.toMatchObject({
			status: 409,
			operation: 'POST /api/v1/orgs/acme/providers'
		});
	});

	it('patches the provider route with the body', async () => {
		const { client, seen } = clientAnswering(json(200, provider));
		expect(await patchOrganizationProvider(client, ORG, provider.id, { name: 'Renamed', credential: 'sk-new' })).toEqual(provider);
		expect(seen[0].method).toBe('PATCH');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/orgs/acme/providers/${provider.id}`);
		expect(JSON.parse(await seen[0].text())).toEqual({ name: 'Renamed', credential: 'sk-new' });
	});

	it('sends a null credential to clear it', async () => {
		const { client, seen } = clientAnswering(json(200, { ...provider, credential_set: false }));
		await patchOrganizationProvider(client, ORG, provider.id, { credential: null });
		expect(JSON.parse(await seen[0].text())).toEqual({ credential: null });
	});

	it('deletes the provider route and returns nothing on 204', async () => {
		const { client, seen } = clientAnswering(new Response(null, { status: 204 }));
		await expect(deleteOrganizationProvider(client, ORG, provider.id)).resolves.toBeUndefined();
		expect(seen[0].method).toBe('DELETE');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/orgs/acme/providers/${provider.id}`);
	});

	it('throws with the status on a 403 delete', async () => {
		const { client } = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(deleteOrganizationProvider(client, ORG, provider.id)).rejects.toMatchObject({
			status: 403,
			operation: `DELETE /api/v1/orgs/acme/providers/${provider.id}`
		});
	});

	it('lists the upstream models of a provider of the organization', async () => {
		const { client, seen } = clientAnswering(json(200, { models: ['gpt-4o', 'gpt-4'] }));
		expect(await listOrganizationProviderModels(client, ORG, provider.id)).toEqual(['gpt-4o', 'gpt-4']);
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/orgs/acme/providers/${provider.id}/models`);
	});

	it('throws with the status when the upstream is unreachable (502)', async () => {
		const { client } = clientAnswering(json(502, { status: 502, title: 'Bad Gateway', type: 'about:blank' }));
		await expect(listOrganizationProviderModels(client, ORG, provider.id)).rejects.toMatchObject({ status: 502 });
	});
});

describe('projectAccess', () => {
	const orgID = '00000000-0000-4000-8000-0000000000aa';
	it('gives a global Admin nothing on projects: it operates and does not write (IMM-2254)', () => {
		const access = projectAccess(robin);
		expect(access.canCreate).toBe(false);
		expect(access.canCreateIn(orgID)).toBe(false);
		expect(access.canEdit(project.id, orgID)).toBe(false);
		expect(access.canDelete(project.id, orgID)).toBe(false);
	});

	it('gives a global Admin that is an Owner of the organization the Owner rights there only', () => {
		const operator: Me = { ...robin, roles: [{ role: 'Admin', domain: 'global' }, { role: 'Organization Owner', domain: `org:${orgID}` }] };
		const access = projectAccess(operator);
		expect(access.canCreate).toBe(true);
		expect(access.canCreateIn(orgID)).toBe(true);
		expect(access.canEdit(project.id, orgID)).toBe(true);
		expect(access.canCreateIn('other')).toBe(false);
		expect(access.canEdit(project.id, 'other')).toBe(false);
	});

	it('ignores a stray global binding of a project-writing role, which the server ignores', () => {
		for (const role of ['Manager', 'Organization Manager', 'Organization Owner']) {
			const stray: Me = { ...robin, roles: [{ role, domain: 'global' }] };
			const access = projectAccess(stray);
			expect([role, access.canCreate, access.canEdit(project.id, orgID), access.canCreateIn(orgID)]).toEqual([role, false, false, false]);
		}
	});

	it('lets a project Manager edit and delete its project, but not create one', () => {
		// The binding's domain is the project's id, as stored by the API.
		const manager: Me = { ...robin, roles: [{ role: 'Organization Manager', domain: project.id }] };
		const access = projectAccess(manager);
		expect(access.canCreate).toBe(false);
		expect(access.canEdit(project.id)).toBe(true);
		expect(access.canDelete(project.id)).toBe(true);
	});

	it('refuses a Manager of a different project', () => {
		const manager: Me = { ...robin, roles: [{ role: 'Manager', domain: 'other' }] };
		const access = projectAccess(manager);
		expect(access.canCreate).toBe(false);
		expect(access.canEdit(project.id)).toBe(false);
		expect(access.canDelete(project.id)).toBe(false);
	});

	it('lets only an Organization Admin or Owner edit egress, not a Manager (ADR 0002 D6)', () => {
		const as = (role: string, domain: string): Me => ({ ...robin, roles: [{ role, domain }] });
		expect(projectAccess(as('Organization Admin', `org:${orgID}`)).canEditEgress(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Organization Owner', `org:${orgID}`)).canEditEgress(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Organization Admin', project.id)).canEditEgress(project.id)).toBe(true);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canEditEgress(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Organization Admin', `org:${orgID}`)).canEditEgress(project.id, 'other')).toBe(false);
		expect(projectAccess(as('Organization Admin', 'global')).canEditEgress(project.id, orgID)).toBe(false);
		expect(projectAccess(null).canEditEgress(project.id, orgID)).toBe(false);
	});

	it('lets a Project Manager and above manage the images, in the project or its organization (IMM-2484)', () => {
		const as = (role: string, domain: string): Me => ({ ...robin, roles: [{ role, domain }] });
		expect(projectAccess(as('Project Manager', project.id)).canManageImages(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageImages(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Organization Owner', `org:${orgID}`)).canManageImages(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Contributor', project.id)).canManageImages(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Project Manager', 'other-project')).canManageImages(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageImages(project.id, 'other')).toBe(false);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageImages(project.id)).toBe(false);
		expect(projectAccess(as('Admin', 'global')).canManageImages(project.id, orgID)).toBe(false);
		expect(projectAccess(null).canManageImages(project.id, orgID)).toBe(false);
	});

	it('canManageSkills is a Project Manager and above, in the project or its organization (IMM-2880)', () => {
		const as = (role: string, domain: string): Me => ({ ...robin, roles: [{ role, domain }] });
		expect(projectAccess(as('Project Manager', project.id)).canManageSkills(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageSkills(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Contributor', project.id)).canManageSkills(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Project Manager', 'other-project')).canManageSkills(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageSkills(project.id, 'other')).toBe(false);
		expect(projectAccess(as('Admin', 'global')).canManageSkills(project.id, orgID)).toBe(false);
		expect(projectAccess(null).canManageSkills(project.id, orgID)).toBe(false);
	});

	it('canManageMcp is a Project Manager and above, in the project or its organization (IMM-2677)', () => {
		const as = (role: string, domain: string): Me => ({ ...robin, roles: [{ role, domain }] });
		expect(projectAccess(as('Project Manager', project.id)).canManageMcp(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageMcp(project.id, orgID)).toBe(true);
		expect(projectAccess(as('Contributor', project.id)).canManageMcp(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Project Manager', 'other-project')).canManageMcp(project.id, orgID)).toBe(false);
		expect(projectAccess(as('Organization Manager', `org:${orgID}`)).canManageMcp(project.id, 'other')).toBe(false);
		expect(projectAccess(as('Admin', 'global')).canManageMcp(project.id, orgID)).toBe(false);
		expect(projectAccess(null).canManageMcp(project.id, orgID)).toBe(false);
	});

	it('gives a Viewer (and a signed-out caller) nothing', () => {
		const viewer: Me = { ...robin, roles: [{ role: 'Viewer', domain: 'global' }] };
		for (const me of [viewer, null]) {
			const access = projectAccess(me);
			expect(access.canCreate).toBe(false);
			expect(access.canEdit(project.id)).toBe(false);
			expect(access.canDelete(project.id)).toBe(false);
		}
	});
});

describe('project paths', () => {
	it('lists and adds at /api/v1/projects and scopes by id', () => {
		expect(projectPath(project.id)).toBe(`/api/v1/projects/${project.id}`);
	});
});

describe('listProjects', () => {
	it('returns the projects array from GET /api/v1/projects', async () => {
		const { client, seen } = clientAnswering(json(200, { projects: [project] }));
		expect(await listProjects(client)).toEqual([project]);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects');
	});

	it('throws with the status on a 403 so the page can show a permission message', async () => {
		const { client } = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listProjects(client)).rejects.toEqual(new ApiError(403, 'GET /api/v1/projects', { status: 403, title: 'Forbidden', type: 'about:blank' }));
	});
});

describe('listProjectProviders', () => {
	it('reads the project providers route and returns its body, the default included', async () => {
		const body = {
			providers: [{ id: provider.id, name: 'Anthropic', models: ['claude-3-opus'] }],
			default: { provider_id: provider.id, model: 'claude-3-opus' }
		};
		const { client, seen } = clientAnswering(json(200, body));
		expect(await listProjectProviders(client, 'research')).toEqual(body);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/research/providers');
	});

	it('throws with the status and problem on a 403', async () => {
		const problem = { status: 403, title: 'Forbidden', type: 'about:blank' };
		const { client } = clientAnswering(json(403, problem));
		await expect(listProjectProviders(client, project.id)).rejects.toEqual(
			new ApiError(403, `GET /api/v1/projects/${project.id}/providers`, problem)
		);
	});
});

describe('patchProject', () => {
	it('patches the id route with the body', async () => {
		const { client, seen } = clientAnswering(json(200, project));
		expect(await patchProject(client, project.id, { name: 'Renamed', allowed_providers: null })).toEqual(project);
		expect(seen[0].method).toBe('PATCH');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/projects/${project.id}`);
		expect(JSON.parse(await seen[0].text())).toEqual({ name: 'Renamed', allowed_providers: null });
	});

	it('sends a default, and null to clear it', async () => {
		for (const d of [{ provider_id: 'Anthropic', model: 'claude-3-opus' }, null]) {
			const { client, seen } = clientAnswering(json(200, project));
			await patchProject(client, project.id, { default: d });
			expect(JSON.parse(await seen[0].text())).toEqual({ default: d });
		}
	});

	it('throws with the status on a 403', async () => {
		const { client } = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(patchProject(client, project.id, { name: 'x' })).rejects.toEqual(
			new ApiError(403, `PATCH /api/v1/projects/${project.id}`, { status: 403, title: 'Forbidden', type: 'about:blank' })
		);
	});
});

describe('deleteProject', () => {
	it('deletes the id route and returns nothing on 204', async () => {
		const { client, seen } = clientAnswering(new Response(null, { status: 204 }));
		await expect(deleteProject(client, project.id)).resolves.toBeUndefined();
		expect(seen[0].method).toBe('DELETE');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/projects/${project.id}`);
	});

	it('throws with the status on a 403', async () => {
		const { client } = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(deleteProject(client, project.id)).rejects.toEqual(
			new ApiError(403, `DELETE /api/v1/projects/${project.id}`, { status: 403, title: 'Forbidden', type: 'about:blank' })
		);
	});
});

describe('problemText', () => {
	it('joins the detail with each field error', () => {
		expect(
			problemText({
				title: 'Unprocessable Entity',
				detail: 'validation failed',
				errors: [
					{ location: 'body.allowed_providers[0].models', message: 'must not be empty' },
					{ message: 'second' }
				]
			})
		).toBe('validation failed: body.allowed_providers[0].models: must not be empty; second');
	});

	it('falls back to the title, and to nothing', () => {
		expect(problemText({ title: 'Forbidden' })).toBe('Forbidden');
		expect(problemText(undefined)).toBe('');
		expect(problemText('nope')).toBe('');
	});
});

describe('project calls carry the problem body', () => {
	it('parses a 422 problem+json into the ApiError', async () => {
		const problem = { status: 422, title: 'Unprocessable Entity', detail: 'validation failed', errors: [] };
		const { client } = clientAnswering(json(422, problem));
		const err = await patchProject(client, project.id, { name: '' }).catch((e: unknown) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect((err as ApiError).status).toBe(422);
		expect((err as ApiError).problem).toEqual(problem);
		expect(problemText((err as ApiError).problem)).toBe('validation failed');
	});
});

const sessionSummary: Session['summary'] = {
	end_reason: '',
	error_count: 0,
	errors: [],
	events: 4,
	final_answer: '',
	messages: 1,
	sub_agents: 0,
	tool_calls: 2,
	total_time_ms: 1000,
	turns: 1,
	wall_time_ms: 900
};

const session: Session = {
	id: '6b9d4c1e-0000-4000-8000-000000000003',
	title: 'Research run',
	created_by: '100000000000000000001',
	harness: 'claude-agent-sdk',
	provider_id: provider.id,
	provider_name: 'Anthropic',
	model: 'claude-3-opus',
	project_id: project.id,
	status: 'running',
	summary: sessionSummary,
	unattended: false,
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

const message: SessionMessage = {
	n: 1,
	message: 'Find the top 5 risks',
	prompt_id: `conv-${session.id}-1`,
	turn_id: 'turn-1',
	sent_at: '2026-01-01T00:00:00Z',
	completed_at: null,
	success: null,
	created_by: 'user-1',
	queued: false,
	consumed_at: null,
	output_schema: null,
	structured_output: null,
	error: '',
	failure: '',
	reply: '',
	temperature: null,
	fresh: false
};

const sessionDetail: SessionDetail = {
	session,
	messages: [message],
	view: { gap: false, harness_kind: 'claude-agent-sdk', harness_version: '1.0.0', helloed: true, lost: false, stopping: false, roots: [] }
};

const eventsPage: SessionEventsPage = {
	events: [{ event: { type: 'hello' }, kind: 'hello', received_at: '2026-01-01T00:00:00Z', seq: 1 }],
	has_more: false,
	next_after_seq: 7
};

describe('sessions', () => {
	it('lists a project newest-first at its sessions route', async () => {
		const { client, seen } = clientAnswering(json(200, { sessions: [session] }));
		expect(await listSessions(client, project.id, { limit: 20 })).toEqual([session]);
		expect(seen[0].method).toBe('GET');
		const url = new URL(seen[0].url);
		expect(url.pathname).toBe(`/api/v1/projects/${project.id}/sessions`);
		expect(url.searchParams.get('limit')).toBe('20');
	});

	it('throws with the status and problem on a 403 so the page can show "You do not have permission"', async () => {
		const { client } = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listSessions(client, project.id)).rejects.toEqual(
			new ApiError(403, `GET /api/v1/projects/${project.id}/sessions`, { status: 403, title: 'Forbidden', type: 'about:blank' })
		);
	});

	it('starts a session, posting the first message and answering it', async () => {
		const input: CreateSessionInput = {
			harness: 'claude-agent-sdk',
			message: 'Find the top 5 risks',
			model: 'claude-3-opus',
			provider_id: provider.id,
			title: 'Research run'
		};
		const { client, seen } = clientAnswering(json(201, { session }));
		expect(await createSession(client, project.id, input)).toEqual(session);
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/projects/${project.id}/sessions`);
		expect(await seen[0].json()).toEqual(input);
	});

	it('reads a session with its messages and live view', async () => {
		const { client, seen } = clientAnswering(json(200, sessionDetail));
		expect(await getSession(client, project.id, session.id)).toEqual(sessionDetail);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe(sessionPath(project.id, session.id));
	});

	it('reports the server clock from the Date header of a session read (IMM-2590)', async () => {
		const res = new Response(JSON.stringify(sessionDetail), { status: 200, headers: { 'Content-Type': 'application/json', Date: 'Thu, 01 Jan 2026 00:00:10 GMT' } });
		const { client } = clientAnswering(res);
		const seenAt: number[] = [];
		await getSession(client, project.id, session.id, { onServerTime: (ms) => seenAt.push(ms) });
		expect(seenAt).toEqual([Date.parse('2026-01-01T00:00:10Z')]);
		const bare = clientAnswering(json(200, sessionDetail));
		await getSession(bare.client, project.id, session.id, { onServerTime: (ms) => seenAt.push(ms) });
		expect(seenAt).toHaveLength(1);
	});

	it('answers 404 for a foreign session', async () => {
		const { client } = clientAnswering(json(404, { status: 404, title: 'Not Found', type: 'about:blank' }));
		await expect(getSession(client, project.id, session.id)).rejects.toEqual(
			new ApiError(404, `GET ${sessionPath(project.id, session.id)}`, { status: 404, title: 'Not Found', type: 'about:blank' })
		);
	});

	it('pages events with after_seq and an optional limit', async () => {
		const { client, seen } = clientAnswering(json(200, eventsPage));
		expect(await listSessionEvents(client, project.id, session.id, 7, 500)).toEqual(eventsPage);
		const url = new URL(seen[0].url);
		expect(url.pathname).toBe(`${sessionPath(project.id, session.id)}/events`);
		expect(url.searchParams.get('after_seq')).toBe('7');
		expect(url.searchParams.get('limit')).toBe('500');
	});

	it('omits the limit query param when it is not given', async () => {
		const { client, seen } = clientAnswering(json(200, eventsPage));
		await listSessionEvents(client, project.id, session.id, 7);
		const url = new URL(seen[0].url);
		expect(url.searchParams.get('after_seq')).toBe('7');
		expect(url.searchParams.has('limit')).toBe(false);
	});

	it('sends a follow-up, and throws with the status on a 409', async () => {
		const ok = clientAnswering(json(202, { message }));
		expect(await sendSessionMessage(ok.client, project.id, session.id, 'again')).toEqual(message);
		expect(ok.seen[0].method).toBe('POST');
		expect(new URL(ok.seen[0].url).pathname).toBe(`${sessionPath(project.id, session.id)}/messages`);
		expect(await ok.seen[0].json()).toEqual({ message: 'again' });

		const busy = clientAnswering(json(409, { status: 409, title: 'Conflict', type: 'about:blank' }));
		await expect(sendSessionMessage(busy.client, project.id, session.id, 'again')).rejects.toEqual(
			new ApiError(409, `POST ${sessionPath(project.id, session.id)}/messages`, { status: 409, title: 'Conflict', type: 'about:blank' })
		);
	});

	it('sends the temperature and output schema of a follow-up only when set', async () => {
		const plain = clientAnswering(json(202, { message }));
		await sendSessionMessage(plain.client, project.id, session.id, 'again', {});
		expect(await plain.seen[0].json()).toEqual({ message: 'again' });

		const set = clientAnswering(json(202, { message }));
		await sendSessionMessage(set.client, project.id, session.id, 'again', { temperature: 0, output_schema: { type: 'object' } });
		expect(await set.seen[0].json()).toEqual({ message: 'again', temperature: 0, output_schema: { type: 'object' } });
	});

	it('sends the mentioned people of a follow-up as ids, and none when there are none (IMM-2608)', async () => {
		const some = clientAnswering(json(202, { message }));
		await sendSessionMessage(some.client, project.id, session.id, 'hi @Ada', { mentions: ['u-ada', 'u-bea'] });
		expect(await some.seen[0].json()).toEqual({ message: 'hi @Ada', mentions: ['u-ada', 'u-bea'] });
		const none = clientAnswering(json(202, { message }));
		await sendSessionMessage(none.client, project.id, session.id, 'hi', { mentions: [] });
		expect(await none.seen[0].json()).toEqual({ message: 'hi' });
	});

	it('stops a session, answering it with its view', async () => {
		const stopped: SessionDetail = { ...sessionDetail, session: { ...session, status: 'stopped' } };
		const { client, seen } = clientAnswering(json(200, stopped));
		expect((await stopSession(client, project.id, session.id)).session.status).toBe('stopped');
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe(`${sessionPath(project.id, session.id)}/stop`);
	});

	it('deletes a session, and throws with the status on a 409 (IMM-2449)', async () => {
		const ok = clientAnswering(new Response(null, { status: 204 }));
		await deleteSession(ok.client, project.id, session.id);
		expect(ok.seen[0].method).toBe('DELETE');
		expect(new URL(ok.seen[0].url).pathname).toBe(sessionPath(project.id, session.id));

		const busy = clientAnswering(json(409, { status: 409, title: 'Conflict', type: 'about:blank' }));
		await expect(deleteSession(busy.client, project.id, session.id)).rejects.toEqual(
			new ApiError(409, `DELETE ${sessionPath(project.id, session.id)}`, { status: 409, title: 'Conflict', type: 'about:blank' })
		);
	});

	it('renames a session with PATCH and answers it, throwing with the status on a refusal (IMM-2610)', async () => {
		const ok = clientAnswering(json(200, { session: { ...session, title: 'New name' } }));
		expect((await renameSession(ok.client, project.id, session.id, 'New name')).title).toBe('New name');
		expect(ok.seen[0].method).toBe('PATCH');
		expect(new URL(ok.seen[0].url).pathname).toBe(sessionPath(project.id, session.id));
		expect(await ok.seen[0].json()).toEqual({ title: 'New name' });

		const refused = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(renameSession(refused.client, project.id, session.id, 'x')).rejects.toEqual(
			new ApiError(403, `PATCH ${sessionPath(project.id, session.id)}`, { status: 403, title: 'Forbidden', type: 'about:blank' })
		);
	});

	it('deletes a project queue in bulk, the statuses comma separated (IMM-2449)', async () => {
		const answer = { matched: 4, deleted: 3, skipped: 1, stopped_ids: ['c-9'], has_more: false };
		const { client, seen } = clientAnswering(json(200, answer));
		expect(await deleteSessions(client, project.id, ['queued', 'idle'], { limit: 4 })).toEqual(answer);
		expect(seen[0].method).toBe('DELETE');
		const url = new URL(seen[0].url);
		expect(url.pathname).toBe(`/api/v1/projects/${project.id}/sessions`);
		expect(url.searchParams.getAll('status')).toEqual(['queued,idle']);
		expect(url.searchParams.get('limit')).toBe('4');
		expect(url.searchParams.has('dry_run')).toBe(false);
	});

	it('sends a dry run and a limit when asked (IMM-2449)', async () => {
		const { client, seen } = clientAnswering(json(200, { matched: 140, deleted: 0, skipped: 0, stopped_ids: [], has_more: true }));
		await deleteSessions(client, project.id, ['queued'], { dryRun: true, limit: 100 });
		const url = new URL(seen[0].url);
		expect(url.searchParams.get('dry_run')).toBe('true');
		expect(url.searchParams.get('limit')).toBe('100');
	});
});

describe('canDeleteSession (IMM-2449)', () => {
	const me = (roles: { role: string; domain: string }[]) => ({ ...robin, roles }) as never;
	it('is a Project Manager or above, in the project or its organization', () => {
		expect(canDeleteSession(me([{ role: 'Project Manager', domain: 'p-1' }]), 'p-1', 'org-a')).toBe(true);
		expect(canDeleteSession(me([{ role: 'Organization Owner', domain: 'org:org-a' }]), 'p-1', 'org-a')).toBe(true);
		expect(canDeleteSession(me([{ role: 'Contributor', domain: 'p-1' }]), 'p-1', 'org-a')).toBe(false);
		expect(canDeleteSession(me([{ role: 'Project Manager', domain: 'p-2' }]), 'p-1', 'org-a')).toBe(false);
		expect(canDeleteSession(me([{ role: 'Organization Admin', domain: 'org:org-b' }]), 'p-1', 'org-a')).toBe(false);
		expect(canDeleteSession(me([{ role: 'Admin', domain: 'global' }]), 'p-1', 'org-a')).toBe(false);
		expect(canDeleteSession(null, 'p-1', 'org-a')).toBe(false);
	});
});

describe('project tokens', () => {
	const token: ProjectToken = {
		id: '55555555-5555-4555-8555-555555555555',
		name: 'acme-app',
		role: 'Agent Client',
		permissions: [],
		status: 'active',
		created_by: robin.id,
		created_at: '2026-11-01T00:00:00Z',
		last_used_at: null,
		expires_at: null,
		revoked_at: null,
		rotated_at: null
	};

	it('lists a project tokens route', async () => {
		const { client, seen } = clientAnswering(json(200, { tokens: [token] }));
		expect(await listProjectTokens(client, project.id)).toEqual([token]);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/projects/${project.id}/tokens`);
	});

	it('creates a token, answering it and its secret', async () => {
		const answer = { token, secret: 'hgo_' + 'A'.repeat(43) };
		const { client, seen } = clientAnswering(json(201, answer));
		expect(await createProjectToken(client, project.id, { name: 'acme-app' })).toEqual(answer);
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe(projectTokensPath(project.id));
		expect(await seen[0].json()).toEqual({ name: 'acme-app' });
	});

	it('throws with the status on a 409', async () => {
		const { client } = clientAnswering(json(409, { status: 409, title: 'Conflict', type: 'about:blank' }));
		await expect(createProjectToken(client, project.id, { name: 'acme-app' })).rejects.toEqual(
			new ApiError(409, `POST ${projectTokensPath(project.id)}`, { status: 409, title: 'Conflict', type: 'about:blank' })
		);
	});

	it('revokes a token by id and returns nothing on 204', async () => {
		const { client, seen } = clientAnswering(new Response(null, { status: 204 }));
		await expect(revokeProjectToken(client, project.id, token.id)).resolves.toBeUndefined();
		expect(seen[0].method).toBe('DELETE');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/projects/${project.id}/tokens/${token.id}`);
	});

	it('offers the token roles, Agent Client first, each preset a grantable set', () => {
		expect(PROJECT_TOKEN_ROLES.map((r) => r.role)).toEqual(['Agent Client', 'Project Agent Client', 'Project Files Writer']);
		const offered = PROJECT_TOKEN_GRID.flatMap((g) => g.verbs.map((v) => tokenPermissionKey(g.resource, v.verb)));
		for (const r of PROJECT_TOKEN_ROLES) for (const p of r.permissions) expect(offered).toContain(p);
	});
});

describe('organization and install tokens (IMM-2843)', () => {
	it('canManageOrganizationTokens is Organizations: Patch in that organization only', () => {
		const orgID = 'o1';
		const as = (role: string, domain: string): Me => ({ id: 'u', name: '', email: '', avatar: '', roles: [{ role, domain }], multiple_organizations: false });
		expect(canManageOrganizationTokens(as('Organization Admin', `org:${orgID}`), orgID)).toBe(true);
		expect(canManageOrganizationTokens(as('Organization Owner', `org:${orgID}`), orgID)).toBe(true);
		expect(canManageOrganizationTokens(as('Organization Admin', 'org:other'), orgID)).toBe(false);
		expect(canManageOrganizationTokens(as('Provider Manager', `org:${orgID}`), orgID)).toBe(false);
		expect(canManageOrganizationTokens(null, orgID)).toBe(false);
	});

	it('canManageInstallTokens is the global Admin only', () => {
		const as = (role: string, domain: string): Me => ({ id: 'u', name: '', email: '', avatar: '', roles: [{ role, domain }], multiple_organizations: false });
		expect(canManageInstallTokens(as('Admin', 'global'))).toBe(true);
		expect(canManageInstallTokens(as('Admin', 'org:o1'))).toBe(false);
		expect(canManageInstallTokens(as('Organization Owner', 'org:o1'))).toBe(false);
		expect(canManageInstallTokens(null)).toBe(false);
	});

	it('requests the org and install token routes, and sends the secret-bearing create bodies as given', async () => {
		const created = { token: { id: 't' }, secret: 'hgo_x' };
		const a = clientAnswering(json(200, { tokens: [] }));
		await listOrganizationTokens(a.client, 'o1');
		expect([a.seen[0].method, new URL(a.seen[0].url).pathname]).toEqual(['GET', '/api/v1/orgs/o1/tokens']);
		const b = clientAnswering(json(201, created));
		await createOrganizationToken(b.client, 'o1', { name: 'x', permissions: ['Projects: Create'] });
		expect(await b.seen[0].json()).toEqual({ name: 'x', permissions: ['Projects: Create'] });
		const c = clientAnswering(new Response(null, { status: 204 }));
		await revokeOrganizationToken(c.client, 'o1', 't1');
		expect([c.seen[0].method, new URL(c.seen[0].url).pathname]).toEqual(['DELETE', '/api/v1/orgs/o1/tokens/t1']);
		const d = clientAnswering(json(200, { tokens: [] }));
		await listInstallTokens(d.client);
		expect(new URL(d.seen[0].url).pathname).toBe('/api/v1/admin/tokens');
		const e = clientAnswering(json(201, created));
		await createInstallToken(e.client, { name: 'x', permissions: ['Users: Read'], expires_at: '2027-01-01T00:00:00Z' });
		expect(e.seen[0].method).toBe('POST');
		const f = clientAnswering(new Response(null, { status: 204 }));
		await revokeInstallToken(f.client, 't1');
		expect([f.seen[0].method, new URL(f.seen[0].url).pathname]).toEqual(['DELETE', '/api/v1/admin/tokens/t1']);
		const g = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listInstallTokens(g.client)).rejects.toBeInstanceOf(ApiError);
	});
});

describe('personal tokens (IMM-2871)', () => {
	it('lists, creates, rotates and revokes under /me/tokens', async () => {
		const a = clientAnswering(json(200, { tokens: [] }));
		expect(await listPersonalTokens(a.client)).toEqual([]);
		expect([a.seen[0].method, new URL(a.seen[0].url).pathname]).toEqual(['GET', '/api/v1/me/tokens']);
		const b = clientAnswering(json(201, { token: { id: 't' }, secret: 'hgo_x' }));
		await createPersonalToken(b.client, { name: 'x', scopes: ['read_sessions', 'send_messages'], expires_at: '2027-01-01T00:00:00Z' });
		expect([b.seen[0].method, new URL(b.seen[0].url).pathname]).toEqual(['POST', '/api/v1/me/tokens']);
		expect(await b.seen[0].json()).toEqual({ name: 'x', scopes: ['read_sessions', 'send_messages'], expires_at: '2027-01-01T00:00:00Z' });
		const c = clientAnswering(json(201, { token: { id: 't2' }, secret: 'hgo_y', previous: { id: 't' } }));
		await rotatePersonalToken(c.client, 't1');
		expect([c.seen[0].method, new URL(c.seen[0].url).pathname]).toEqual(['POST', '/api/v1/me/tokens/t1/rotate']);
		const d = clientAnswering(new Response(null, { status: 204 }));
		await revokePersonalToken(d.client, 't1');
		expect([d.seen[0].method, new URL(d.seen[0].url).pathname]).toEqual(['DELETE', '/api/v1/me/tokens/t1']);
		const e = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listPersonalTokens(e.client)).rejects.toBeInstanceOf(ApiError);
	});
});

describe('user settings', () => {
	const settings: UserSettings = {
		display: { messages: true, thoughts: false, tool_uses: true, hooks: true, timestamps: false },
		theme: 'dark',
		palette: 'soft',
		launch_on_subscription: false,
		updated_at: '2026-11-13T00:00:00Z'
	};

	it('reads the signed-in user settings', async () => {
		const { client, seen } = clientAnswering(json(200, settings));
		expect(await getMySettings(client)).toEqual(settings);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/me/settings');
	});

	it('patches only the fields given, answering the settings as stored', async () => {
		const { client, seen } = clientAnswering(json(200, settings));
		expect(await patchMySettings(client, { display: { thoughts: false } })).toEqual(settings);
		expect(seen[0].method).toBe('PATCH');
		expect(new URL(seen[0].url).pathname).toBe(ME_SETTINGS_PATH);
		expect(await seen[0].json()).toEqual({ display: { thoughts: false } });
	});

	it('throws with the status on a refusal', async () => {
		const problem = { status: 403, title: 'Forbidden', type: 'about:blank' };
		const { client } = clientAnswering(json(403, problem));
		await expect(getMySettings(client)).rejects.toEqual(new ApiError(403, `GET ${ME_SETTINGS_PATH}`, problem));
	});
});

// ---- Organizations (IMM-2185) ----

describe('the organization header', () => {
	it('is sent on every request of a client made with an organization', async () => {
		const seen: Request[] = [];
		const fetch = vi.fn(async (input: Request) => {
			seen.push(input);
			return json(200, project);
		}) as unknown as typeof globalThis.fetch;
		const client = createApiClient({ baseUrl: 'https://huddle.test', fetch, organization: 'acme' });
		await getProject(client, 'research');
		await getProject(client, 'ops');
		expect(seen.map((r) => r.headers.get(ORGANIZATION_HEADER))).toEqual(['acme', 'acme']);
		expect(ORGANIZATION_HEADER).toBe('Huddle-Organization');
	});

	it('is not sent by a client made without one', async () => {
		const { client, seen } = clientAnswering(json(200, project));
		await getProject(client, 'research');
		expect(seen[0].headers.has(ORGANIZATION_HEADER)).toBe(false);
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/research');
	});
});

describe('listProjects by organization', () => {
	it('sends ?organization= when asked, and nothing otherwise', async () => {
		const a = clientAnswering(json(200, { projects: [project] }));
		await listProjects(a.client, { organization: 'acme' });
		expect(new URL(a.seen[0].url).searchParams.get('organization')).toBe('acme');
		const b = clientAnswering(json(200, { projects: [project] }));
		await listProjects(b.client);
		expect(new URL(b.seen[0].url).search).toBe('');
	});
});

const acmeOrg: Organization = {
	id: '00000000-0000-4000-8000-000000000002',
	name: 'Acme',
	slug: 'acme',
	created_by: '100000000000000000001',
	created_at: '2026-01-01T00:00:00Z',
	updated_at: '2026-01-01T00:00:00Z'
};

describe('organization wrappers', () => {
	it('lists, creates, reads, renames and removes at /api/v1/orgs', async () => {
		const list = clientAnswering(json(200, { organizations: [acmeOrg] }));
		expect(await listOrganizations(list.client)).toEqual([acmeOrg]);
		expect([list.seen[0].method, new URL(list.seen[0].url).pathname]).toEqual(['GET', '/api/v1/orgs']);

		const create = clientAnswering(json(201, acmeOrg));
		expect(await createOrganization(create.client, { name: 'Acme', slug: 'acme' })).toEqual(acmeOrg);
		expect([create.seen[0].method, new URL(create.seen[0].url).pathname]).toEqual(['POST', '/api/v1/orgs']);
		expect(await create.seen[0].json()).toEqual({ name: 'Acme', slug: 'acme' });

		const get = clientAnswering(json(200, acmeOrg));
		expect(await getOrganization(get.client, 'acme')).toEqual(acmeOrg);
		expect(new URL(get.seen[0].url).pathname).toBe('/api/v1/orgs/acme');

		const patch = clientAnswering(json(200, acmeOrg));
		await patchOrganization(patch.client, acmeOrg.id, { name: 'Acme Inc' });
		expect([patch.seen[0].method, new URL(patch.seen[0].url).pathname]).toEqual(['PATCH', organizationPath(acmeOrg.id)]);
		expect(await patch.seen[0].json()).toEqual({ name: 'Acme Inc' });

		const del = clientAnswering(new Response(null, { status: 204 }));
		await deleteOrganization(del.client, acmeOrg.id);
		expect([del.seen[0].method, new URL(del.seen[0].url).pathname]).toEqual(['DELETE', organizationPath(acmeOrg.id)]);
	});

	it('carries the 409 problem of a refused delete', async () => {
		const problem = { type: 'about:blank', status: 409, title: 'Conflict', detail: 'the organization still has projects' };
		const { client } = clientAnswering(json(409, problem));
		await expect(deleteOrganization(client, 'acme')).rejects.toEqual(
			new ApiError(409, 'DELETE /api/v1/orgs/acme', problem)
		);
	});

	it('creates a project in an organization', async () => {
		const { client, seen } = clientAnswering(json(201, project));
		expect(await createOrganizationProject(client, 'acme', { name: 'Research', slug: 'research' })).toEqual(project);
		expect([seen[0].method, new URL(seen[0].url).pathname]).toEqual(['POST', '/api/v1/orgs/acme/projects']);
		expect(await seen[0].json()).toEqual({ name: 'Research', slug: 'research' });
	});

	it('lists, binds and unbinds role bindings', async () => {
		const binding: RoleBinding = { subject: 'u-1', role: 'Organization Admin', project_id: null };
		const list = clientAnswering(json(200, { bindings: [binding] }));
		expect(await listOrganizationBindings(list.client, 'acme')).toEqual([binding]);
		expect(new URL(list.seen[0].url).pathname).toBe('/api/v1/orgs/acme/bindings');

		const bind = clientAnswering(json(201, binding));
		await bindOrganizationRole(bind.client, 'acme', { subject: 'u-1', role: 'Contributor', project: 'research' });
		expect(bind.seen[0].method).toBe('POST');
		expect(await bind.seen[0].json()).toEqual({ subject: 'u-1', role: 'Contributor', project: 'research' });

		const unbind = clientAnswering(new Response(null, { status: 204 }));
		await unbindOrganizationRole(unbind.client, 'acme', { subject: 'u-1', role: 'Organization Admin' });
		const u = new URL(unbind.seen[0].url);
		expect([unbind.seen[0].method, u.pathname]).toEqual(['DELETE', '/api/v1/orgs/acme/bindings']);
		expect(Object.fromEntries(u.searchParams)).toEqual({ subject: 'u-1', role: 'Organization Admin' });

		const inProject = clientAnswering(new Response(null, { status: 204 }));
		await unbindOrganizationRole(inProject.client, 'acme', { subject: 'u-1', role: 'Contributor', project: project.id });
		expect(new URL(inProject.seen[0].url).searchParams.get('project')).toBe(project.id);
	});

	it('carries the 409 of removing the last Organization Owner', async () => {
		const problem = { type: 'about:blank', status: 409, title: 'Conflict', detail: 'the last Organization Owner' };
		const { client } = clientAnswering(json(409, problem));
		await expect(unbindOrganizationRole(client, 'acme', { subject: 'u-1', role: 'Organization Admin' })).rejects.toEqual(
			new ApiError(409, 'DELETE /api/v1/orgs/acme/bindings', problem)
		);
	});
});

describe('invitations (IMM-2250)', () => {
	const invitation = {
		id: '55555555-5555-4555-8555-555555555555',
		email: 'new@example.com',
		role: 'Contributor',
		invited_by: 'u-1',
		created_at: '2026-01-01T12:00:00Z',
		expires_at: '2026-01-15T12:00:00Z'
	};

	it('lists, creates and revokes under the organization', async () => {
		const list = clientAnswering(json(200, { invitations: [invitation] }));
		expect(await listOrganizationInvitations(list.client, 'acme')).toEqual([invitation]);
		expect([list.seen[0].method, new URL(list.seen[0].url).pathname]).toEqual(['GET', '/api/v1/orgs/acme/invitations']);

		const made = clientAnswering(json(201, invitation));
		await inviteToOrganization(made.client, 'acme', { email: 'new@example.com', role: 'Contributor', project: 'research' });
		expect([made.seen[0].method, new URL(made.seen[0].url).pathname]).toEqual(['POST', '/api/v1/orgs/acme/invitations']);
		expect(await made.seen[0].json()).toEqual({ email: 'new@example.com', role: 'Contributor', project: 'research' });

		const gone = clientAnswering(new Response(null, { status: 204 }));
		await revokeInvitation(gone.client, 'acme', invitation.id);
		expect([gone.seen[0].method, new URL(gone.seen[0].url).pathname]).toEqual(['DELETE', `/api/v1/orgs/acme/invitations/${invitation.id}`]);
	});

	it('carries the 409 of a duplicate, and a refused revoke', async () => {
		const problem = { type: 'about:blank', status: 409, title: 'Conflict', detail: 'already pending' };
		const dup = clientAnswering(json(409, problem));
		await expect(inviteToOrganization(dup.client, 'acme', { email: 'a@b.co', role: 'Contributor' })).rejects.toEqual(
			new ApiError(409, 'POST /api/v1/orgs/acme/invitations', problem)
		);
		const refused = clientAnswering(json(403, { ...problem, status: 403 }));
		await expect(revokeInvitation(refused.client, 'acme', invitation.id)).rejects.toMatchObject({ status: 403 });
	});
});

describe('access in an organization', () => {
	const orgID = acmeOrg.id;
	const as = (role: string, domain: string): Me => ({ ...robin, roles: [{ role, domain }] });

	it('lets an Organization Manager create and change projects only in its organization', () => {
		const a = projectAccess(as('Organization Manager', `org:${orgID}`));
		expect(a.canCreate).toBe(true);
		expect(a.canCreateIn(orgID)).toBe(true);
		expect(a.canCreateIn('other')).toBe(false);
		expect(a.canEdit(project.id, orgID)).toBe(true);
		expect(a.canDelete(project.id, orgID)).toBe(true);
		expect(a.canEdit(project.id, 'other')).toBe(false);
		expect(a.canEdit(project.id)).toBe(false);
	});

	it('gives a project role no project writes', () => {
		const a = projectAccess(as('Project Manager', project.id));
		expect(a.canCreate).toBe(false);
		expect(a.canEdit(project.id, orgID)).toBe(false);
	});

	it('lets a global Admin create and delete organizations, and neither rename nor manage bindings (IMM-2254)', () => {
		const a = organizationAccess(robin);
		expect([a.canCreate, a.canDelete(orgID), a.canRename(orgID), a.canManageBindings(orgID)]).toEqual([true, true, false, false]);
	});

	it('lets an Organization Owner rename, manage bindings and delete only in its organization', () => {
		const a = organizationAccess(as('Organization Owner', `org:${orgID}`));
		expect([a.canDelete(orgID), a.canRename(orgID), a.canManageBindings(orgID)]).toEqual([true, true, true]);
		expect([a.canDelete('other'), a.canRename('other'), a.canManageBindings('other')]).toEqual([false, false, false]);
	});

	it('gives a Provider Manager no organization controls and no project writes', () => {
		const me = as('Provider Manager', `org:${orgID}`);
		const a = organizationAccess(me);
		expect([a.canDelete(orgID), a.canRename(orgID), a.canManageBindings(orgID)]).toEqual([false, false, false]);
		expect(projectAccess(me).canCreateIn(orgID)).toBe(false);
	});

	it('lets an Organization Owner create and change projects in its organization', () => {
		const a = projectAccess(as('Organization Owner', `org:${orgID}`));
		expect([a.canCreateIn(orgID), a.canEdit(project.id, orgID), a.canDelete(project.id, orgID)]).toEqual([true, true, true]);
		expect(a.canCreateIn('other')).toBe(false);
	});

	it('lets an Organization Admin rename and manage bindings only in its organization, never delete', () => {
		const a = organizationAccess(as('Organization Admin', `org:${orgID}`));
		expect(a.canDelete(orgID)).toBe(false);
		expect([a.canRename(orgID), a.canManageBindings(orgID)]).toEqual([true, true]);
		expect([a.canRename('other'), a.canManageBindings('other')]).toEqual([false, false]);
	});

	it('canManageEmail is OrganizationIntegrations: Patch in that organization only (IMM-2755)', () => {
		for (const role of ['Organization Admin', 'Organization Owner']) {
			const a = organizationAccess(as(role, `org:${orgID}`));
			expect([a.canManageEmail(orgID), a.canManageEmail('other')]).toEqual([true, false]);
		}
		for (const me of [as('Provider Manager', `org:${orgID}`), as('Project Manager', project.id), as('Manager', 'global'), robin, null]) {
			expect(organizationAccess(me).canManageEmail(orgID)).toBe(false);
		}
	});

	it('canManageSkills is OrganizationSkills: Patch in that organization only (IMM-2880)', () => {
		for (const role of ['Organization Admin', 'Organization Owner']) {
			const a = organizationAccess(as(role, `org:${orgID}`));
			expect([a.canManageSkills(orgID), a.canManageSkills('other')]).toEqual([true, false]);
		}
		for (const me of [as('Organization Manager', `org:${orgID}`), as('Provider Manager', `org:${orgID}`), as('Project Manager', project.id), as('Admin', 'global'), robin, null]) {
			expect(organizationAccess(me).canManageSkills(orgID)).toBe(false);
		}
	});

	it('canManagePermissionRules is OrganizationPermissionRules in that organization only (IMM-2908)', () => {
		for (const role of ['Organization Admin', 'Organization Owner']) {
			const a = organizationAccess(as(role, `org:${orgID}`));
			expect([a.canManagePermissionRules(orgID), a.canManagePermissionRules('other')]).toEqual([true, false]);
		}
		for (const me of [as('Organization Manager', `org:${orgID}`), as('Provider Manager', `org:${orgID}`), as('Project Manager', project.id), as('Admin', 'global'), robin, null]) {
			expect(organizationAccess(me).canManagePermissionRules(orgID)).toBe(false);
		}
	});

	it('canReadWorkflows and canManageWorkflows are Workflows: Read and Patch in that organization only (IMM-2028)', () => {
		const verdicts = (me: Me | null) => [organizationAccess(me).canReadWorkflows(orgID), organizationAccess(me).canManageWorkflows(orgID)];
		for (const role of ['Workflow Manager', 'Organization Owner']) {
			const a = organizationAccess(as(role, `org:${orgID}`));
			expect([verdicts(as(role, `org:${orgID}`)), a.canReadWorkflows('other'), a.canManageWorkflows('other')], role).toEqual([[true, true], false, false]);
		}
		// The Organization Manager and Admin read, and do not write.
		for (const role of ['Organization Manager', 'Organization Admin']) expect(verdicts(as(role, `org:${orgID}`)), role).toEqual([true, false]);
		// A project role is bound in a project's domain, which is not the organization's.
		for (const me of [as('Contributor', project.id), as('Project Manager', project.id), as('Provider Manager', `org:${orgID}`), as('Admin', 'global'), robin, null]) {
			expect(verdicts(me)).toEqual([false, false]);
		}
	});

	it('canManageMcp is OrganizationMCPServers: Patch in that organization only (IMM-2745)', () => {
		for (const role of ['Organization Admin', 'Organization Owner']) {
			const a = organizationAccess(as(role, `org:${orgID}`));
			expect([a.canManageMcp(orgID), a.canManageMcp('other')]).toEqual([true, false]);
		}
		for (const me of [as('Provider Manager', `org:${orgID}`), as('Project Manager', project.id), as('Manager', 'global'), as('Admin', 'global'), robin, null]) {
			expect(organizationAccess(me).canManageMcp(orgID)).toBe(false);
		}
	});

	it('gives a global Manager and an Organization Manager no organization controls beyond create', () => {
		for (const me of [as('Manager', 'global'), as('Organization Manager', `org:${orgID}`), null]) {
			const a = organizationAccess(me);
			expect([a.canDelete(orgID), a.canRename(orgID), a.canManageBindings(orgID)]).toEqual([false, false, false]);
		}
	});

	it('lets every signed-in user create an organization, and nobody who is not signed in (IMM-2247)', () => {
		for (const me of [robin, as('Manager', 'global'), as('Provider Manager', `org:${orgID}`), as('Organization Admin', `org:${orgID}`), { ...robin, roles: [] }]) {
			expect(organizationAccess(me).canCreate).toBe(true);
		}
		expect(organizationAccess(null).canCreate).toBe(false);
	});
});

describe('listActivity', () => {
	it('sends the statuses comma separated, as one parameter, with the other filters', async () => {
		const { client, seen } = clientAnswering(json(200, { sessions: [] }));
		await listActivity(client, {
			status: ['running', 'idle', 'stopped'],
			organization_id: 'org-1',
			project_id: 'p-1',
			model: 'claude-opus-5-5',
			updated_since: '2026-11-15T11:00:00.000Z',
			limit: 200
		});
		const u = new URL(seen[0].url);
		expect(u.pathname).toBe(ACTIVITY_PATH);
		expect(u.searchParams.getAll('status')).toEqual(['running,idle,stopped']);
		expect(u.searchParams.get('organization_id')).toBe('org-1');
		expect(u.searchParams.get('project_id')).toBe('p-1');
		expect(u.searchParams.get('model')).toBe('claude-opus-5-5');
		expect(u.searchParams.get('updated_since')).toBe('2026-11-15T11:00:00.000Z');
		expect(u.searchParams.get('limit')).toBe('200');
	});

	it('passes the abort signal to fetch', async () => {
		const { client, seen } = clientAnswering(json(200, { sessions: [] }));
		const controller = new AbortController();
		await listActivity(client, {}, { signal: controller.signal });
		expect(seen[0].signal.aborted).toBe(false);
		controller.abort();
		expect(seen[0].signal.aborted).toBe(true);
	});

	it('returns the sessions, and a 403 as an ApiError with its status', async () => {
		const ok = clientAnswering(json(200, { sessions: [{ id: 'c1' }] }));
		expect(await listActivity(ok.client)).toEqual([{ id: 'c1' }]);
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden' }));
		await expect(listActivity(no.client)).rejects.toMatchObject({ status: 403, operation: `GET ${ACTIVITY_PATH}` });
	});
});

describe('getActivityCounts (IMM-2947)', () => {
	it('asks the listing for counts=true and one row, with the filters and no status, and returns the counts', async () => {
		const counts = { running: 2, queued: 0, idle: 1, waiting: 1, attention: 1, lost: 0, stopping: 0, failed: 0, interrupted: 0, stopped: 7 };
		const { client, seen } = clientAnswering(json(200, { sessions: [], counts }));
		expect(await getActivityCounts(client, { mine: true, organization_id: 'o-1', project_id: 'p-1', model: 'm', updated_since: '2026-11-15T11:00:00.000Z' })).toEqual(counts);
		const u = new URL(seen[0].url);
		expect(u.pathname).toBe(ACTIVITY_PATH);
		expect(u.searchParams.get('counts')).toBe('true');
		expect(u.searchParams.get('limit')).toBe('1');
		expect(u.searchParams.get('mine')).toBe('true');
		expect(u.searchParams.get('organization_id')).toBe('o-1');
		expect(u.searchParams.get('project_id')).toBe('p-1');
		expect(u.searchParams.get('model')).toBe('m');
		expect(u.searchParams.get('updated_since')).toBe('2026-11-15T11:00:00.000Z');
		expect(u.searchParams.has('status')).toBe(false);
	});

	it('passes the abort signal, and fails on a refusal and on a server that sends no counts', async () => {
		const ok = clientAnswering(json(200, { sessions: [], counts: {} }));
		const controller = new AbortController();
		await getActivityCounts(ok.client, {}, { signal: controller.signal });
		controller.abort();
		expect(ok.seen[0].signal.aborted).toBe(true);
		await expect(getActivityCounts(clientAnswering(json(403, { status: 403, title: 'Forbidden' })).client)).rejects.toMatchObject({ status: 403, operation: `GET ${ACTIVITY_PATH}` });
		await expect(getActivityCounts(clientAnswering(json(200, { sessions: [] })).client)).rejects.toMatchObject({ operation: `GET ${ACTIVITY_PATH}` });
	});
});

describe('listActivityCounts (IMM-2253)', () => {
	it('asks GET /api/v1/activity/counts with the organization and window, and returns the answer', async () => {
		const body = { as_of: '2026-11-16T12:00:00Z', organizations: [] };
		const { client, seen } = clientAnswering(json(200, body));
		expect(await listActivityCounts(client, { organization_id: 'org-1', updated_since: '2026-11-15T11:00:00.000Z' })).toEqual(body);
		const u = new URL(seen[0].url);
		expect(u.pathname).toBe(ACTIVITY_COUNTS_PATH);
		expect(u.searchParams.get('organization_id')).toBe('org-1');
		expect(u.searchParams.get('updated_since')).toBe('2026-11-15T11:00:00.000Z');
	});

	it('passes the abort signal and throws a 403 as an ApiError with its status', async () => {
		const { client, seen } = clientAnswering(json(200, { as_of: 'x', organizations: [] }));
		const controller = new AbortController();
		await listActivityCounts(client, {}, { signal: controller.signal });
		controller.abort();
		expect(seen[0].signal.aborted).toBe(true);
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden' }));
		await expect(listActivityCounts(no.client)).rejects.toMatchObject({ status: 403, operation: `GET ${ACTIVITY_COUNTS_PATH}` });
	});
});

describe('session-named keys with a fallback to the old ones (IMM-2662)', () => {
	// Four routes have no /conversations path to twin, so the server sends the session key next to the old one, and the
	// old key alone from a server that predates it. Each read takes the new key and falls back to the old.
	it('listRequests reads session_id, else conversation_id', async () => {
		const both = clientAnswering(json(200, { requests: [{ n: 1, session_id: 's-new', conversation_id: 's-old' }], truncated: false }));
		expect((await listRequests(both.client)).requests[0].session_id).toBe('s-new');
		const old = clientAnswering(json(200, { requests: [{ n: 1, conversation_id: 's-old' }], truncated: false }));
		expect((await listRequests(old.client)).requests[0].session_id).toBe('s-old');
	});

	it('listRequests filters by the session_id query parameter', async () => {
		const { client, seen } = clientAnswering(json(200, { requests: [], truncated: false }));
		await listRequests(client, { session_id: 's-1' });
		const u = new URL(seen[0].url);
		expect(u.searchParams.get('session_id')).toBe('s-1');
		expect(u.searchParams.has('conversation_id')).toBe(false);
	});

	it('listSessionInvitations reads session_id, else conversation_id', async () => {
		const both = clientAnswering(json(200, { invitations: [{ title: 'a', session_id: 's-new', conversation_id: 's-old' }] }));
		expect((await listSessionInvitations(both.client))[0].session_id).toBe('s-new');
		const old = clientAnswering(json(200, { invitations: [{ title: 'a', conversation_id: 's-old' }] }));
		expect((await listSessionInvitations(old.client))[0].session_id).toBe('s-old');
	});

	it('listActivity reads parent_session_id, else parent_conversation_id, and leaves a root without one', async () => {
		const rows = [
			{ id: 'new', parent_session_id: 'p-new', parent_conversation_id: 'p-old' },
			{ id: 'old', parent_conversation_id: 'p-old' },
			{ id: 'root' }
		];
		const out = await listActivity(clientAnswering(json(200, { sessions: rows })).client);
		expect(out.map((r) => r.parent_session_id)).toEqual(['p-new', 'p-old', undefined]);
		expect('parent_session_id' in out[2]).toBe(false);
	});

	it('listSessionPage asks for top-level sessions unless told otherwise (IMM-2899)', async () => {
		const a = clientAnswering(json(200, { conversations: [], sessions: [] }));
		await listSessionPage(a.client, 'p');
		expect(new URL(a.seen[0].url).searchParams.get('top_level')).toBe('true');
		const b = clientAnswering(json(200, { conversations: [], sessions: [] }));
		await listSessionPage(b.client, 'p', { top_level: false });
		expect(new URL(b.seen[0].url).searchParams.get('top_level')).toBe('false');
	});

	it('listActivity folds a child whose parent is listed into the parent\'s sub-agents (IMM-2899)', async () => {
		const row = (id: string, extra: object = {}) => ({ id, title: id, model: 'm', state: 'running', waiting: false, attention: false, state_since: 't', sub_agents: [], ...extra });
		const out = await listActivity(clientAnswering(json(200, { sessions: [row('p'), row('k', { parent_session_id: 'p', state: 'waiting', waiting: true })] })).client);
		expect(out.map((r) => r.id)).toEqual(['p']);
		expect(out[0].sub_agents.map((a) => [a.id, a.state, a.waiting])).toEqual([['k', 'waiting', true]]);
	});

	it('deleteProjectPermissionRule reads stopped_sessions, else stopped_conversations', async () => {
		const both = clientAnswering(json(200, { stopped_sessions: ['new'], stopped_conversations: ['old'] }));
		expect(await deleteProjectPermissionRule(both.client, 'p', 'r')).toEqual({ stopped: ['new'] });
		const old = clientAnswering(json(200, { stopped_conversations: ['old'] }));
		expect(await deleteProjectPermissionRule(old.client, 'p', 'r')).toEqual({ stopped: ['old'] });
	});
});

describe('createProjectPermissionRule (IMM-2900)', () => {
	it('POSTs the tool and pattern and returns the rule and the undelivered sessions', async () => {
		const rule = { id: 'r1', rule: 'WebFetch(domain:x.com)' };
		const ok = clientAnswering(json(201, { rule, undelivered_conversations: ['s1'] }));
		expect(await createProjectPermissionRule(ok.client, 'p', 'WebFetch', 'domain:x.com')).toEqual({ rule, undelivered: ['s1'] });
		expect(ok.seen[0].method).toBe('POST');
		expect(new URL(ok.seen[0].url).pathname).toBe('/api/v1/projects/p/permission-rules');
		expect(JSON.parse(await ok.seen[0].text())).toEqual({ tool_name: 'WebFetch', rule_content: 'domain:x.com' });
	});

	it('throws a refusal as an ApiError with its status', async () => {
		const no = clientAnswering(json(422, { status: 422, title: 'Unprocessable Entity', detail: 'no' }));
		await expect(createProjectPermissionRule(no.client, 'p', 'Write', '')).rejects.toMatchObject({ status: 422 });
	});
});

describe('tier permission rules (IMM-2908)', () => {
	const rule = { id: 'r1', rule: 'Read' };
	const path = (r: Request) => new URL(r.url).pathname;

	it.each([
		['organization', (c: ReturnType<typeof createApiClient>) => listOrganizationPermissionRules(c, 'o1'), '/api/v1/orgs/o1/permission-rules'],
		['install', (c: ReturnType<typeof createApiClient>) => listInstallPermissionRules(c), '/api/v1/admin/permission-rules']
	])('lists the %s rules with GET', async (_n, call, want) => {
		const ok = clientAnswering(json(200, { rules: [rule] }));
		expect(await call(ok.client)).toEqual([rule]);
		expect(ok.seen[0].method).toBe('GET');
		expect(path(ok.seen[0])).toBe(want);
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden' }));
		await expect(call(no.client)).rejects.toMatchObject({ status: 403 });
	});

	it.each([
		['organization', (c: ReturnType<typeof createApiClient>) => createOrganizationPermissionRule(c, 'o1', 'Bash', 'npm test'), '/api/v1/orgs/o1/permission-rules'],
		['install', (c: ReturnType<typeof createApiClient>) => createInstallPermissionRule(c, 'Bash', 'npm test'), '/api/v1/admin/permission-rules']
	])('POSTs the tool and pattern of a %s rule and returns the rule', async (_n, call, want) => {
		const ok = clientAnswering(json(201, { rule }));
		expect(await call(ok.client)).toEqual(rule);
		expect(ok.seen[0].method).toBe('POST');
		expect(path(ok.seen[0])).toBe(want);
		expect(JSON.parse(await ok.seen[0].text())).toEqual({ tool_name: 'Bash', rule_content: 'npm test' });
		const no = clientAnswering(json(422, { status: 422, title: 'Unprocessable Entity', detail: 'no' }));
		await expect(call(no.client)).rejects.toMatchObject({ status: 422 });
	});

	it.each([
		['organization', (c: ReturnType<typeof createApiClient>) => deleteOrganizationPermissionRule(c, 'o1', 'r1'), '/api/v1/orgs/o1/permission-rules/r1'],
		['install', (c: ReturnType<typeof createApiClient>) => deleteInstallPermissionRule(c, 'r1'), '/api/v1/admin/permission-rules/r1']
	])('DELETEs a %s rule', async (_n, call, want) => {
		const ok = clientAnswering(new Response(null, { status: 204 }));
		await call(ok.client);
		expect(ok.seen[0].method).toBe('DELETE');
		expect(path(ok.seen[0])).toBe(want);
		const no = clientAnswering(json(404, { status: 404, title: 'Not Found' }));
		await expect(call(no.client)).rejects.toMatchObject({ status: 404 });
	});

	it('switches an inherited rule off with PUT and on with DELETE on its override', async () => {
		const off = clientAnswering(json(200, { rule: { ...rule, switched_off: true } }));
		expect(await setProjectPermissionRuleOff(off.client, 'p', 'r1', true)).toEqual({ ...rule, switched_off: true });
		expect(off.seen[0].method).toBe('PUT');
		expect(path(off.seen[0])).toBe('/api/v1/projects/p/permission-rules/r1/override');
		const on = clientAnswering(json(200, { rule }));
		await setProjectPermissionRuleOff(on.client, 'p', 'r1', false);
		expect(on.seen[0].method).toBe('DELETE');
		expect(path(on.seen[0])).toBe('/api/v1/projects/p/permission-rules/r1/override');
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden' }));
		await expect(setProjectPermissionRuleOff(no.client, 'p', 'r1', true)).rejects.toMatchObject({ status: 403 });
	});
});

describe('listRequests (IMM-2024)', () => {
	it('asks GET /api/v1/requests with the filters and returns the requests', async () => {
		const { client, seen } = clientAnswering(json(200, { requests: [{ n: 1 }], truncated: true }));
		expect(await listRequests(client, { project_id: 'p-1', provider_id: 'pr-1' })).toEqual({ requests: [{ n: 1 }], truncated: true });
		const u = new URL(seen[0].url);
		expect(u.pathname).toBe(REQUESTS_PATH);
		expect(u.searchParams.get('project_id')).toBe('p-1');
		expect(u.searchParams.get('provider_id')).toBe('pr-1');
	});

	it('reads a missing truncated flag as false', async () => {
		const { client } = clientAnswering(json(200, { requests: [] }));
		expect(await listRequests(client)).toEqual({ requests: [], truncated: false });
	});

	it('passes the abort signal and throws a 403 as an ApiError with its status', async () => {
		const { client, seen } = clientAnswering(json(200, { requests: [] }));
		const controller = new AbortController();
		await listRequests(client, {}, { signal: controller.signal });
		controller.abort();
		expect(seen[0].signal.aborted).toBe(true);
		const no = clientAnswering(json(403, { status: 403, title: 'Forbidden' }));
		await expect(listRequests(no.client)).rejects.toMatchObject({ status: 403, operation: `GET ${REQUESTS_PATH}` });
	});
});

describe('canReadActivityCounts (IMM-2253)', () => {
	const meWith = (roles: Me['roles']): Me => ({ ...robin, roles });

	it('is the global Admin only', () => {
		expect(canReadActivityCounts(meWith([{ role: 'Admin', domain: 'global' }]))).toBe(true);
		expect(canReadActivityCounts(meWith([{ role: 'Manager', domain: 'global' }]))).toBe(false);
		expect(canReadActivityCounts(meWith([{ role: 'Organization Owner', domain: 'org:o1' }]))).toBe(false);
		expect(canReadActivityCounts(meWith([{ role: 'Admin', domain: 'org:o1' }]))).toBe(false);
		expect(canReadActivityCounts(meWith([]))).toBe(false);
		expect(canReadActivityCounts(null)).toBe(false);
	});
});

describe('canReadActivity', () => {
	const me = (roles: Me['roles']): Me => ({ ...robin, roles });

	it('is true for a binding in any domain, whatever the role: the route lists what the caller reads', () => {
		for (const domain of ['global', 'org:o-1', 'p-1']) {
			for (const role of ['Admin', 'Organization Owner', 'Contributor', 'Provider Manager']) {
				expect(canReadActivity(me([{ role, domain }])), `${role} in ${domain}`).toBe(true);
			}
		}
	});

	it('is false without a binding, and signed out', () => {
		expect(canReadActivity(me([]))).toBe(false);
		expect(canReadActivity(null)).toBe(false);
	});
});

describe('role lists mirror the role table (role-permissions.json, from db/uiroles_test.go)', async () => {
	const { readFileSync } = await import('node:fs');
	const {
		ACTIVITY_READ_ROLES,
		SESSION_STOP_ROLES,
		SESSION_DELETE_ROLES,
		PROJECT_WRITE_ROLES,
		PROVIDER_READ_ROLES,
		PROVIDER_WRITE_ROLES,
		ORGANIZATION_ADMIN_ROLES,
		ORGANIZATION_EMAIL_ROLES,
		ORGANIZATION_MCP_ROLES,
		ORGANIZATION_SKILLS_ROLES,
		ORGANIZATION_PERMISSION_RULES_ROLES,
		PROJECT_SKILLS_WRITE_ROLES,
		PROJECT_FILES_READ_ROLES,
		PROJECT_WORKFLOW_RUN_ROLES,
		PROJECT_WORKFLOW_RUNS_READ_ROLES,
		PROJECT_PERMISSION_RULES_READ_ROLES,
		PROJECT_PERMISSION_RULES_CREATE_ROLES,
		PROJECT_PROFILES_WRITE_ROLES,
		ORGANIZATION_PROFILES_ROLES,
		ORGANIZATION_INTEGRATIONS_ROLES,
		PROJECT_INTEGRATIONS_WRITE_ROLES,
		ORGANIZATION_WORKFLOWS_READ_ROLES,
		ORGANIZATION_WORKFLOWS_WRITE_ROLES,
		ORGANIZATION_ROLES,
		ACTIVITY_COUNTS_ROLES,
		PROJECT_IMAGE_WRITE_ROLES,
		PROJECT_MCP_WRITE_ROLES
	} = await import('./index');
	const table = JSON.parse(readFileSync('src/lib/api/role-permissions.json', 'utf8')) as Record<string, string[]>;
	const sorted = (xs: readonly string[]) => [...xs].sort();

	it('ACTIVITY_READ_ROLES is every user role with AgentConversations: Read', () => {
		expect(sorted(ACTIVITY_READ_ROLES)).toEqual(sorted(table['AgentConversations: Read']));
	});

	it('ACTIVITY_COUNTS_ROLES is every user role with ActivityCounts: Read', () => {
		expect(sorted(ACTIVITY_COUNTS_ROLES)).toEqual(sorted(table['ActivityCounts: Read']));
	});

	it('SESSION_STOP_ROLES is every user role with AgentMessages: Create', () => {
		expect(sorted(SESSION_STOP_ROLES)).toEqual(sorted(table['AgentMessages: Create']));
	});

	it('SESSION_DELETE_ROLES is every user role with AgentConversations: Delete (IMM-2449)', () => {
		expect(sorted(SESSION_DELETE_ROLES)).toEqual(sorted(table['AgentConversations: Delete']));
	});

	it('PROJECT_WRITE_ROLES is every user role with Projects: Create', () => {
		expect(sorted(PROJECT_WRITE_ROLES)).toEqual(sorted(table['Projects: Create']));
	});

	it('PROVIDER_READ_ROLES is every user role with Providers: Read', () => {
		expect(sorted(PROVIDER_READ_ROLES)).toEqual(sorted(table['Providers: Read']));
	});

	it('PROVIDER_WRITE_ROLES is every user role with Providers: Create', () => {
		expect(sorted(PROVIDER_WRITE_ROLES)).toEqual(sorted(table['Providers: Create']));
	});

	it('ORGANIZATION_ADMIN_ROLES is every user role with Organizations: Patch', () => {
		expect(sorted(ORGANIZATION_ADMIN_ROLES)).toEqual(sorted(table['Organizations: Patch']));
	});

	it('ORGANIZATION_ADMIN_ROLES is every user role with OrganizationIntegrations: Read and Patch (IMM-2753)', () => {
		expect(sorted(ORGANIZATION_ADMIN_ROLES)).toEqual(sorted(table['OrganizationIntegrations: Read']));
		expect(sorted(ORGANIZATION_ADMIN_ROLES)).toEqual(sorted(table['OrganizationIntegrations: Patch']));
	});

	it('ORGANIZATION_EMAIL_ROLES is every user role with OrganizationIntegrations: Patch (IMM-2755)', () => {
		expect(sorted(ORGANIZATION_EMAIL_ROLES)).toEqual(sorted(table['OrganizationIntegrations: Patch']));
	});

	it('ORGANIZATION_MCP_ROLES is every user role with OrganizationMCPServers: Read and Patch (IMM-2745)', () => {
		expect(sorted(ORGANIZATION_MCP_ROLES)).toEqual(sorted(table['OrganizationMCPServers: Read']));
		expect(sorted(ORGANIZATION_MCP_ROLES)).toEqual(sorted(table['OrganizationMCPServers: Patch']));
	});

	it('PROJECT_PROFILES_WRITE_ROLES is every user role with ProjectProfiles: Create (IMM-2894)', () => {
		expect(sorted(PROJECT_PROFILES_WRITE_ROLES)).toEqual(sorted(table['ProjectProfiles: Create']));
	});

	it('ORGANIZATION_PROFILES_ROLES is every user role with OrganizationProfiles: Read and Patch (IMM-2894)', () => {
		expect(sorted(ORGANIZATION_PROFILES_ROLES)).toEqual(sorted(table['OrganizationProfiles: Read']));
		expect(sorted(ORGANIZATION_PROFILES_ROLES)).toEqual(sorted(table['OrganizationProfiles: Patch']));
	});

	it('ORGANIZATION_WORKFLOWS_READ_ROLES and _WRITE_ROLES are every user role with Workflows: Read, and with Workflows: Patch (IMM-2028)', () => {
		expect(sorted(ORGANIZATION_WORKFLOWS_READ_ROLES)).toEqual(sorted(table['Workflows: Read']));
		expect(sorted(ORGANIZATION_WORKFLOWS_WRITE_ROLES)).toEqual(sorted(table['Workflows: Patch']));
	});

	it('ORGANIZATION_INTEGRATIONS_ROLES is every user role with OrganizationIntegrations: Read and Patch (IMM-2999)', () => {
		expect(sorted(ORGANIZATION_INTEGRATIONS_ROLES)).toEqual(sorted(table['OrganizationIntegrations: Read']));
		expect(sorted(ORGANIZATION_INTEGRATIONS_ROLES)).toEqual(sorted(table['OrganizationIntegrations: Patch']));
	});

	it('PROJECT_INTEGRATIONS_WRITE_ROLES is every user role with ProjectIntegrations: Create (IMM-2999)', () => {
		expect(sorted(PROJECT_INTEGRATIONS_WRITE_ROLES)).toEqual(sorted(table['ProjectIntegrations: Create']));
	});

	it('PROJECT_IMAGE_WRITE_ROLES is every user role with ProjectImages: Create (IMM-2484)', () => {
		expect(sorted(PROJECT_IMAGE_WRITE_ROLES)).toEqual(sorted(table['ProjectImages: Create']));
	});

	it('ORGANIZATION_PERMISSION_RULES_ROLES is every user role with OrganizationPermissionRules: Read, Create and Delete (IMM-2908)', () => {
		for (const verb of ['Read', 'Create', 'Delete'])
			expect(sorted(ORGANIZATION_PERMISSION_RULES_ROLES)).toEqual(sorted(table[`OrganizationPermissionRules: ${verb}`]));
	});

	it('ORGANIZATION_SKILLS_ROLES is every user role with OrganizationSkills: Read and Patch (IMM-2880)', () => {
		expect(sorted(ORGANIZATION_SKILLS_ROLES)).toEqual(sorted(table['OrganizationSkills: Read']));
		expect(sorted(ORGANIZATION_SKILLS_ROLES)).toEqual(sorted(table['OrganizationSkills: Patch']));
	});

	it('PROJECT_SKILLS_WRITE_ROLES is every user role with ProjectSkills: Create (IMM-2880)', () => {
		expect(sorted(PROJECT_SKILLS_WRITE_ROLES)).toEqual(sorted(table['ProjectSkills: Create']));
	});

	it('PROJECT_WORKFLOW_RUN_ROLES and PROJECT_WORKFLOW_RUNS_READ_ROLES are every user role with Workflows: Run, and with WorkflowRuns: Read (IMM-3036)', () => {
		expect(sorted(PROJECT_WORKFLOW_RUN_ROLES)).toEqual(sorted(table['Workflows: Run']));
		expect(sorted(PROJECT_WORKFLOW_RUNS_READ_ROLES)).toEqual(sorted(table['WorkflowRuns: Read']));
	});

	it('PROJECT_PERMISSION_RULES_READ_ROLES and PROJECT_PERMISSION_RULES_CREATE_ROLES are every user role with PermissionRules: Read, and with Create (IMM-3236)', () => {
		expect(sorted(PROJECT_PERMISSION_RULES_READ_ROLES)).toEqual(sorted(table['PermissionRules: Read']));
		expect(sorted(PROJECT_PERMISSION_RULES_CREATE_ROLES)).toEqual(sorted(table['PermissionRules: Create']));
	});

	it('PROJECT_FILES_READ_ROLES is every user role with ProjectFiles: Read (IMM-2760)', () => {
		expect(sorted(PROJECT_FILES_READ_ROLES)).toEqual(sorted(table['ProjectFiles: Read']));
	});

	it('PROJECT_MCP_WRITE_ROLES is every user role with ProjectMCPServers: Create (IMM-2677)', () => {
		expect(sorted(PROJECT_MCP_WRITE_ROLES)).toEqual(sorted(table['ProjectMCPServers: Create']));
	});

	it('ORGANIZATION_ROLES is every user role of organization scope', () => {
		expect(sorted(ORGANIZATION_ROLES)).toEqual(sorted(table['scope: organization']));
	});
});

describe('listUsers (IMM-2202)', () => {
	it('asks GET /api/v1/users with the subjects comma separated, as the route reads them', async () => {
		const ada = { subject: '700000000000000000001', name: 'Ada Example', email: 'ada@example.com' };
		const { client, seen } = clientAnswering(json(200, { users: [ada] }));
		expect(await listUsers(client, [ada.subject, 'token:ci'])).toEqual([ada]);
		expect(USERS_PATH).toBe('/api/v1/users');
		const url = new URL(seen[0].url);
		expect(seen[0].method).toBe('GET');
		expect(url.pathname).toBe('/api/v1/users');
		expect(url.searchParams.getAll('subject')).toEqual([`${ada.subject},token:ci`]);
	});

	it('throws on a 401 so the directory backs off', async () => {
		const { client } = clientAnswering(json(401, { status: 401, title: 'Unauthorized', type: 'about:blank' }));
		await expect(listUsers(client, ['x'])).rejects.toMatchObject({ status: 401, operation: 'GET /api/v1/users' });
	});
});

describe('providerAccess (IMM-2243)', () => {
	const acme = '00000000-0000-4000-8000-000000000002';
	const other = '00000000-0000-4000-8000-000000000003';
	const as = (role: string, domain: string): Me => ({ ...robin, roles: [{ role, domain }] });

	it('reads and writes in the organization where a Provider Manager or Owner is bound, and only there', () => {
		for (const role of ['Provider Manager', 'Organization Owner']) {
			const a = providerAccess(as(role, `org:${acme}`));
			expect([role, a.canRead(acme), a.canWrite(acme), a.canReadAny]).toEqual([role, true, true, true]);
			expect([role, a.canRead(other), a.canWrite(other)]).toEqual([role, false, false]);
		}
	});

	it('lets an Organization Manager or Admin read but not write (Providers: Read only)', () => {
		for (const role of ['Organization Manager', 'Organization Admin']) {
			const a = providerAccess(as(role, `org:${acme}`));
			expect([role, a.canRead(acme), a.canWrite(acme)]).toEqual([role, true, false]);
		}
	});

	it('counts a global Admin and a stray global Manager for nothing (IMM-2254)', () => {
		const admin = providerAccess(as('Admin', 'global'));
		expect([admin.canRead(other), admin.canWrite(other), admin.canReadAny]).toEqual([false, false, false]);
		const manager = providerAccess(as('Manager', 'global'));
		expect([manager.canRead(other), manager.canWrite(other), manager.canReadAny]).toEqual([false, false, false]);
	});

	it('ignores a binding in a project, a role without the permission, and no /me', () => {
		for (const me of [as('Admin', 'some-project'), as('Contributor', `org:${acme}`), as('Contributor', 'global'), { ...robin, roles: [] }, null]) {
			const a = providerAccess(me);
			expect([a.canRead(acme), a.canWrite(acme), a.canReadAny]).toEqual([false, false, false]);
		}
	});
});

describe('grantableOrganizationRoles (IMM-2243)', () => {
	const org = '00000000-0000-4000-8000-000000000002';
	const roles = (...rs: [string, string][]): Me => ({ ...robin, roles: rs.map(([role, domain]) => ({ role, domain })) });

	it('offers Owner and Provider Manager to an Owner, and never Workflow Manager, which nobody can grant yet', () => {
		expect(grantableOrganizationRoles(roles(['Organization Owner', `org:${org}`]), org)).toEqual(['Organization Manager', 'Organization Admin', 'Provider Manager', 'Organization Owner']);
	});

	it('offers a global Admin only what anyone may be given in an organization it is not in: the Admin grants nothing', () => {
		expect(grantableOrganizationRoles(roles(['Admin', 'global']), org)).toEqual(['Organization Manager', 'Organization Admin']);
	});

	it('offers an Organization Admin neither, and a Provider Manager only its own role', () => {
		expect(grantableOrganizationRoles(roles(['Organization Admin', `org:${org}`]), org)).toEqual(['Organization Manager', 'Organization Admin']);
		expect(grantableOrganizationRoles(roles(['Organization Admin', `org:${org}`], ['Provider Manager', `org:${org}`]), org)).toEqual([
			'Organization Manager',
			'Organization Admin',
			'Provider Manager'
		]);
	});

	it('does not count a role held in another organization', () => {
		expect(grantableOrganizationRoles(roles(['Organization Owner', 'org:someone-else']), org)).toEqual(['Organization Manager', 'Organization Admin']);
	});
});

// ---- The Admin page (IMM-2257) ----

describe('the admin routes', () => {
	it('isGlobalAdmin is a global Admin binding only', async () => {
		const { isGlobalAdmin } = await import('./index');
		const me = (roles: { role: string; domain: string }[]) => ({ ...robin, roles }) as never;
		expect(isGlobalAdmin(me([{ role: 'Admin', domain: 'global' }]))).toBe(true);
		expect(isGlobalAdmin(me([{ role: 'Admin', domain: 'org:o1' }]))).toBe(false);
		expect(isGlobalAdmin(me([{ role: 'Organization Owner', domain: 'global' }]))).toBe(false);
		expect(isGlobalAdmin(null)).toBe(false);
	});

	it('deleteOrganization sends cascade=true only when asked', async () => {
		const a = clientAnswering(new Response(null, { status: 204 }));
		await deleteOrganization(a.client, 'acme');
		expect(new URL(a.seen[0].url).search).toBe('');
		const b = clientAnswering(new Response(null, { status: 204 }));
		await deleteOrganization(b.client, 'acme', { cascade: true });
		expect(new URL(b.seen[0].url).search).toBe('?cascade=true');
		expect(b.seen[0].method).toBe('DELETE');
	});

	it('listAdminUsers pages with limit and after, and block and unblock use the block route', async () => {
		const { listAdminUsers, blockUser, unblockUser } = await import('./index');
		const a = clientAnswering(json(200, { users: [], next_after: 's2' }));
		expect((await listAdminUsers(a.client, { limit: 2, after: 's1' })).next_after).toBe('s2');
		expect(new URL(a.seen[0].url).search).toBe('?limit=2&after=s1');
		const u = { subject: 's1', name: 'N', first_seen: '', last_seen: '', admin: false, organizations: [], blocked: true };
		const b = clientAnswering(json(200, u));
		await blockUser(b.client, 's1');
		expect([b.seen[0].method, new URL(b.seen[0].url).pathname]).toEqual(['POST', '/api/v1/admin/users/s1/block']);
		const c = clientAnswering(json(200, u));
		await unblockUser(c.client, 's1');
		expect([c.seen[0].method, new URL(c.seen[0].url).pathname]).toEqual(['DELETE', '/api/v1/admin/users/s1/block']);
	});

	it('listAdminOrganizations and the user routes throw the problem on a refusal', async () => {
		const { listAdminOrganizations, blockUser } = await import('./index');
		const problem = { status: 409, title: 'Conflict', type: 'about:blank', detail: 'last Owner of: acme' };
		const a = clientAnswering(json(409, problem));
		await expect(blockUser(a.client, 's1')).rejects.toMatchObject({ status: 409, problem });
		const b = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(listAdminOrganizations(b.client)).rejects.toMatchObject({ status: 403 });
	});
});

describe('the organization project limit (IMM-2849)', () => {
	it('reads it from the organization route and sets it on the Admin route, a null body clearing it', async () => {
		const { getOrganizationProjectLimit, setOrganizationProjectLimit } = await import('./index');
		const a = clientAnswering(json(200, { project_count: 3, project_limit: 50, custom: false }));
		expect(await getOrganizationProjectLimit(a.client, 'acme')).toEqual({ project_count: 3, project_limit: 50, custom: false });
		expect([a.seen[0].method, new URL(a.seen[0].url).pathname]).toEqual(['GET', '/api/v1/orgs/acme/project-limit']);
		const b = clientAnswering(json(200, { project_count: 3, project_limit: 9, custom: true }));
		await setOrganizationProjectLimit(b.client, 'o-1', 9);
		expect([b.seen[0].method, new URL(b.seen[0].url).pathname, await b.seen[0].clone().json()]).toEqual(['PUT', '/api/v1/admin/organizations/o-1/project-limit', { project_limit: 9 }]);
		const c = clientAnswering(json(200, { project_count: 3, project_limit: 50, custom: false }));
		await setOrganizationProjectLimit(c.client, 'o-1', null);
		expect(await c.seen[0].clone().json()).toEqual({ project_limit: null });
	});

	it('throws the problem on a refusal', async () => {
		const { getOrganizationProjectLimit, setOrganizationProjectLimit } = await import('./index');
		const a = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(getOrganizationProjectLimit(a.client, 'acme')).rejects.toMatchObject({ status: 403 });
		const b = clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' }));
		await expect(setOrganizationProjectLimit(b.client, 'o-1', 1)).rejects.toMatchObject({ status: 403 });
	});
});

describe('processNextRequest (IMM-2025)', () => {
	it('POSTs the message path with no body and returns the message', async () => {
		const { client, seen } = clientAnswering(json(200, { message: { n: 3 } }));
		expect(await processNextRequest(client, 'p-1', 'c-1', 3)).toEqual({ n: 3 });
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/p-1/sessions/c-1/messages/3/process-next');
	});

	it('throws an ApiError carrying the status and the server text on 409', async () => {
		const { client } = clientAnswering(json(409, { status: 409, title: 'Conflict', detail: 'the message is not queued' }));
		await expect(processNextRequest(client, 'p-1', 'c-1', 3)).rejects.toMatchObject({
			status: 409,
			problem: { detail: 'the message is not queued' }
		});
	});
});

describe('cancelTurn (IMM-2452)', () => {
	const result = { turn_id: 't-1', cancelled_by: 'u-1', cancelled_at: '2026-11-19T10:00:00Z' };

	it('POSTs the cancel-turn path with the turn and returns who cancelled it', async () => {
		const { client, seen } = clientAnswering(json(202, result));
		expect(await cancelTurn(client, 'p-1', 'c-1', 't-1')).toEqual(result);
		expect(seen[0].method).toBe('POST');
		const url = new URL(seen[0].url);
		expect(url.pathname).toBe('/api/v1/projects/p-1/sessions/c-1/cancel-turn');
		expect(url.searchParams.get('turn_id')).toBe('t-1');
	});

	it('sends no turn_id without one, so whichever turn is running is cancelled', async () => {
		const { client, seen } = clientAnswering(json(202, result));
		await cancelTurn(client, 'p-1', 'c-1');
		expect(new URL(seen[0].url).searchParams.has('turn_id')).toBe(false);
	});

	it.each([409, 501])('throws an ApiError carrying the status and the server text on %i', async (status) => {
		const { client } = clientAnswering(json(status, { status, title: 'No', detail: 'no turn' }));
		await expect(cancelTurn(client, 'p-1', 'c-1')).rejects.toMatchObject({ status, problem: { detail: 'no turn' } });
	});
});

describe('compactSession (IMM-2455)', () => {
	const result = { request_id: 'r-1', requested_by: 'u-1', requested_at: '2026-11-19T10:00:00Z' };

	it('POSTs the compact path with no body and returns the request', async () => {
		const { client, seen } = clientAnswering(json(202, result));
		expect(await compactSession(client, 'p-1', 'c-1')).toEqual(result);
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/p-1/sessions/c-1/compact');
	});

	it.each([409, 501])('throws an ApiError carrying the status and the server text on %i', async (status) => {
		const { client } = clientAnswering(json(status, { status, title: 'No', detail: 'not idle' }));
		await expect(compactSession(client, 'p-1', 'c-1')).rejects.toMatchObject({ status, problem: { detail: 'not idle' } });
	});
});

describe('sendNowRequest (IMM-2026)', () => {
	it('POSTs the send-now path with no body and returns the message', async () => {
		const { client, seen } = clientAnswering(json(200, { message: { n: 3 } }));
		expect(await sendNowRequest(client, 'p-1', 'c-1', 3)).toEqual({ n: 3 });
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/p-1/sessions/c-1/messages/3/send-now');
	});

	it('throws an ApiError carrying the status and the server text on 409', async () => {
		const { client } = clientAnswering(json(409, { status: 409, title: 'Conflict', detail: 'no interrupt_turn' }));
		await expect(sendNowRequest(client, 'p-1', 'c-1', 3)).rejects.toMatchObject({ status: 409, problem: { detail: 'no interrupt_turn' } });
	});
});

describe('cancelQueuedRequest (IMM-2786)', () => {
	it('POSTs the cancel path with no body and returns the message', async () => {
		const { client, seen } = clientAnswering(json(200, { message: { n: 3, failure: 'cancelled' } }));
		expect(await cancelQueuedRequest(client, 'p-1', 'c-1', 3)).toEqual({ n: 3, failure: 'cancelled' });
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/p-1/sessions/c-1/messages/3/cancel');
	});

	it('throws an ApiError carrying the status and the server text on 409', async () => {
		const { client } = clientAnswering(json(409, { status: 409, title: 'Conflict', detail: 'already with the agent' }));
		await expect(cancelQueuedRequest(client, 'p-1', 'c-1', 3)).rejects.toMatchObject({ status: 409, problem: { detail: 'already with the agent' } });
	});
});

describe('redirectRequest (IMM-2027)', () => {
	it('POSTs the choice as JSON to the redirect path and returns the result', async () => {
		const { client, seen } = clientAnswering(json(200, { message: { n: 3 }, provider_id: 'pr-2', provider_name: 'Qwen', model: 'm' }));
		const out = await redirectRequest(client, 'p-1', 'c-1', 3, { provider_id: 'pr-2', model: 'm' });
		expect(out.provider_name).toBe('Qwen');
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/p-1/sessions/c-1/messages/3/redirect');
		expect(await seen[0].json()).toEqual({ provider_id: 'pr-2', model: 'm' });
	});

	it('throws an ApiError carrying the status and the server text on 422', async () => {
		const { client } = clientAnswering(json(422, { status: 422, title: 'Unprocessable', detail: 'model is required' }));
		await expect(redirectRequest(client, 'p-1', 'c-1', 3, { provider_id: 'x' })).rejects.toMatchObject({
			status: 422,
			problem: { detail: 'model is required' }
		});
	});
});

describe('projectFileLinkPath (IMM-2447)', () => {
	it('is /files/<id>/<path> with each segment escaped and the slashes kept', async () => {
		const { projectFileLinkPath } = await import('./index');
		expect(projectFileLinkPath('11111111-1111-4111-8111-111111111111', 'docs/my notes/a#1.txt')).toBe(
			'/files/11111111-1111-4111-8111-111111111111/docs/my%20notes/a%231.txt'
		);
		expect(projectFileLinkPath('p', 'a.png')).toBe('/files/p/a.png');
	});
});

describe('projectFileViewPath (IMM-2687)', () => {
	it('is the share link plus ?view=1', async () => {
		const { projectFileViewPath } = await import('./index');
		expect(projectFileViewPath('p', 'docs/my notes/a#1.html')).toBe('/files/p/docs/my%20notes/a%231.html?view=1');
	});
});

describe('shortImageReference (IMM-2484)', () => {
	it('keeps the repository and the first 12 hex digits of a digest', () => {
		expect(shortImageReference(`192.168.77.10:30500/huddle-go-harness-coding@sha256:${'0123456789abcdef'.repeat(4)}`)).toBe('huddle-go-harness-coding@0123456789ab');
	});
	it('keeps a tagged reference whole, after the registry', () => {
		expect(shortImageReference('192.168.77.10:30500/huddle-go-harness-claude:d7106013')).toBe('huddle-go-harness-claude:d7106013');
		expect(shortImageReference('plain')).toBe('plain');
	});
});

describe('permission modes (IMM-2581)', () => {
	it('sets a session\'s mode with PUT and returns what changed', async () => {
		const { client, seen } = clientAnswering(json(200, { mode: 'auto', previous_mode: 'ask', allowed_pending: 2 }));
		expect(await setSessionPermissionMode(client, 'research', 'c-1', 'auto')).toEqual({ mode: 'auto', previous: 'ask', allowedPending: 2 });
		expect(seen[0].method).toBe('PUT');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/projects/research/sessions/c-1/permission-mode');
		expect(JSON.parse(await seen[0].text())).toEqual({ mode: 'auto' });
	});

	it('throws with the status on a refusal', async () => {
		const problem = { status: 403, title: 'Forbidden', type: 'about:blank' };
		const { client } = clientAnswering(json(403, problem));
		await expect(setSessionPermissionMode(client, 'research', 'c-1', 'auto')).rejects.toEqual(
			new ApiError(403, 'PUT /api/v1/projects/research/sessions/c-1/permission-mode', problem)
		);
	});

	it('reads and sets the project default, and clears it with DELETE', async () => {
		const body = { mode: 'auto', own_mode: null, source: 'organization', inherited_mode: 'auto', inherited_source: 'organization' };
		const read = clientAnswering(json(200, body));
		expect(await getProjectPermissionMode(read.client, 'research')).toEqual({ mode: 'auto', ownMode: null, source: 'organization', inheritedMode: 'auto', inheritedSource: 'organization' });
		expect(read.seen[0].method).toBe('GET');
		expect(new URL(read.seen[0].url).pathname).toBe('/api/v1/projects/research/permission-mode');
		const write = clientAnswering(json(200, { ...body, own_mode: 'ask', mode: 'ask', source: 'project', previous_mode: 'inherit' }));
		expect(await setProjectPermissionMode(write.client, 'research', 'ask')).toMatchObject({ mode: 'ask', ownMode: 'ask', source: 'project' });
		expect(write.seen[0].method).toBe('PUT');
		expect(JSON.parse(await write.seen[0].text())).toEqual({ mode: 'ask' });
		const clear = clientAnswering(json(200, body));
		expect(await setProjectPermissionMode(clear.client, 'research', null)).toMatchObject({ ownMode: null });
		expect(clear.seen[0].method).toBe('DELETE');
		expect(new URL(clear.seen[0].url).pathname).toBe('/api/v1/projects/research/permission-mode');
		const problem = { status: 403, title: 'Forbidden', type: 'about:blank' };
		const refused = clientAnswering(json(403, problem));
		await expect(setProjectPermissionMode(refused.client, 'research', 'auto')).rejects.toMatchObject({ status: 403, operation: 'PUT /api/v1/projects/research/permission-mode' });
	});

	it('reads and sets the organization and install defaults, null clearing', async () => {
		const body = { mode: 'auto', own_mode: 'auto', source: 'organization', inherited_mode: 'ask', inherited_source: 'default' };
		const org = clientAnswering(json(200, body));
		expect(await getOrganizationPermissionMode(org.client, 'acme')).toMatchObject({ ownMode: 'auto', inheritedSource: 'default' });
		expect(new URL(org.seen[0].url).pathname).toBe('/api/v1/orgs/acme/permission-mode');
		const orgSet = clientAnswering(json(200, body));
		await setOrganizationPermissionMode(orgSet.client, 'acme', null);
		expect(orgSet.seen[0].method).toBe('PUT');
		expect(JSON.parse(await orgSet.seen[0].text())).toEqual({ mode: null });
		const inst = clientAnswering(json(200, { ...body, source: 'install' }));
		expect(await getInstallPermissionMode(inst.client)).toMatchObject({ source: 'install' });
		expect(new URL(inst.seen[0].url).pathname).toBe('/api/v1/admin/permission-mode');
		const instSet = clientAnswering(json(200, body));
		await setInstallPermissionMode(instSet.client, 'accept_edits');
		expect(JSON.parse(await instSet.seen[0].text())).toEqual({ mode: 'accept_edits' });
		const problem = { status: 403, title: 'Forbidden', type: 'about:blank' };
		const bad = () => clientAnswering(json(403, problem)).client;
		await expect(getInstallPermissionMode(bad())).rejects.toMatchObject({ status: 403, operation: 'GET /api/v1/admin/permission-mode' });
		await expect(setOrganizationPermissionMode(bad(), 'acme', 'auto')).rejects.toMatchObject({ status: 403, operation: 'PUT /api/v1/orgs/acme/permission-mode' });
		await expect(getOrganizationPermissionMode(bad(), 'acme')).rejects.toMatchObject({ status: 403 });
		await expect(setInstallPermissionMode(bad(), null)).rejects.toMatchObject({ status: 403, operation: 'PUT /api/v1/admin/permission-mode' });
	});
});

describe('the Admin directory (IMM-2931)', () => {
	it('lists each kind from its own route with the cursor and filters, and returns the rows and the next cursor', async () => {
		const m = await import('./index');
		const run = async (body: unknown, call: (c: ReturnType<typeof clientAnswering>['client']) => Promise<{ rows: unknown[]; nextCursor: string | null }>, path: string, search: string, rows: unknown[]) => {
			const a = clientAnswering(json(200, body));
			const got = await call(a.client);
			expect(got.rows).toEqual(rows);
			expect(got.nextCursor).toBe(search === '' ? null : 'n1');
			expect([a.seen[0].method, new URL(a.seen[0].url).pathname, new URL(a.seen[0].url).search]).toEqual(['GET', path, search]);
		};
		await run({ organizations: [{ id: 'o' }] }, (c) => m.listDirectoryOrganizations(c), '/api/v1/admin/directory/organizations', '', [{ id: 'o' }]);
		await run({ organizations: [{ id: 'o' }], nextCursor: 'n1' }, (c) => m.listDirectoryOrganizations(c, 'c1'), '/api/v1/admin/directory/organizations', '?cursor=c1', [{ id: 'o' }]);
		await run({ projects: [{ id: 'p' }], nextCursor: 'n1' }, (c) => m.listDirectoryProjects(c, 'c1', 'org-1'), '/api/v1/admin/directory/projects', '?cursor=c1&organizationId=org-1', [{ id: 'p' }]);
		await run({ sessions: [{ id: 's' }], nextCursor: 'n1' }, (c) => m.listDirectorySessions(c, 'c1', { projectId: 'p1', state: 'idle' }), '/api/v1/admin/directory/sessions', '?cursor=c1&projectId=p1&state=idle', [{ id: 's' }]);
		await run({ members: [{ user: 'u' }], nextCursor: 'n1' }, (c) => m.listDirectoryOrganizationMembers(c, 'o1', 'c1'), '/api/v1/admin/directory/organizations/o1/members', '?cursor=c1', [{ user: 'u' }]);
		await run({ members: [{ user: 'u' }], nextCursor: 'n1' }, (c) => m.listDirectoryProjectMembers(c, 'p1', 'c1'), '/api/v1/admin/directory/projects/p1/members', '?cursor=c1', [{ user: 'u' }]);
		await run({ participants: [{ user: 'u' }], nextCursor: 'n1' }, (c) => m.listDirectorySessionParticipants(c, 's1', 'c1'), '/api/v1/admin/directory/sessions/s1/participants', '?cursor=c1', [{ user: 'u' }]);
	});

	it('throws the problem on a refusal, from every route', async () => {
		const m = await import('./index');
		const refusal = () => clientAnswering(json(403, { status: 403, title: 'Forbidden', type: 'about:blank' })).client;
		for (const call of [
			() => m.listDirectoryOrganizations(refusal()),
			() => m.listDirectoryProjects(refusal()),
			() => m.listDirectorySessions(refusal()),
			() => m.listDirectoryOrganizationMembers(refusal(), 'o'),
			() => m.listDirectoryProjectMembers(refusal(), 'p'),
			() => m.listDirectorySessionParticipants(refusal(), 's')
		]) {
			await expect(call()).rejects.toMatchObject({ status: 403 });
		}
	});
});
