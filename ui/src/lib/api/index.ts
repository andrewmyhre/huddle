import {
	ApiError as BaseApiError,
	SIGN_IN_PATH,
	createApiClient as createBaseApiClient,
	getMe as getBaseMe,
	roleLabel,
	signOut as signBaseOut
} from '@andrewmyhre/web-base-ui/api';
import type { components, paths } from './openapi';
import { foldDispatched } from '../dispatched';

export type { paths };

/** The signed-in user, as GET /api/v1/me returns it. Taken from the generated contract. */
export type Me = components['schemas']['MeOutputBody'];

/**
 * The roles whose permissions include writing projects (Projects: Create,
 * Patch and Delete, together, from docs/roles.md
 * and the role graph in roles/roles.go). Organization Manager, Organization
 * Admin and Organization Owner carry the project writes in one organization
 * (domain `org:` and its id). The global Admin holds none (IMM-2254): it
 * writes projects only where an organization binds it.
 */
export const PROJECT_WRITE_ROLES = [
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * The roles that carry Providers: Read, which the API also demands for
 * listing an organization's providers and for sending allowed_providers at
 * all on a project create or patch. /me reports role names, not
 * permissions, so this mirrors db.RolePermissions (db/rbac.go): Provider
 * Manager, Organization Manager and everything that inherits it
 * (Organization Admin, Organization Owner). The provider routes are under
 * the organization (IMM-2243), so only a binding in that organization's
 * domain counts: the global Admin holds none (IMM-2254).
 */
export const PROVIDER_READ_ROLES = [
	'Organization Manager',
	'Organization Admin',
	'Organization Owner',
	'Provider Manager'
] as const;

/**
 * The roles that carry Providers: Create, Patch and Delete (together, in
 * every role that has any): Provider Manager and the Organization Owner that
 * inherits it.
 */
export const PROVIDER_WRITE_ROLES = ['Provider Manager', 'Organization Owner'] as const;

/** The RBAC domain of an organization (db.OrganizationDomain): `org:` and its id. */
export function organizationDomain(organizationID: string): string {
	return `org:${organizationID}`;
}

/**
 * The domains in which `me` holds one of `roles`. Only Admin grants through
 * the global domain (db.AuthorizeIn, IMM-2254) and no list below holds Admin,
 * so the access checks read an organization's or a project's domain only.
 */
function domainsWith(me: Me | null, roles: readonly string[]): Set<string> {
	return new Set((me?.roles ?? []).flatMap((r) => (roles.includes(r.role) ? [r.domain] : [])));
}

/** What /me says the caller may do with projects, for hiding UI. */
export type ProjectAccess = {
	/** Create a project somewhere: a project-writing role bound globally or in some organization. */
	canCreate: boolean;
	/** Create a project in the organization named by id (Projects: Create there or globally). */
	canCreateIn: (organizationID: string) => boolean;
	/** Edit the project named by id, in the organization named by id (a project-writing role bound in its domain, its organization's, or globally). */
	canEdit: (projectID: string, organizationID?: string) => boolean;
	/** Delete the project, under the same rule as canEdit. */
	canDelete: (projectID: string, organizationID?: string) => boolean;
	/** Leave the project (IMM-2764): the caller holds a role bound in the project's own domain. An organization or global binding is not one, so it shows nothing. */
	canLeave: (projectID: string) => boolean;
	/** Edit the project's egress allow-list (ProjectEgress: Create and Delete): an Organization Admin or Owner only, not a Manager. */
	canEditEgress: (projectID: string, organizationID?: string) => boolean;
	/** Allow, remove and set the default of the project's images (ProjectImages: Create, Patch, Delete): a Project Manager and above (IMM-2484). */
	canManageImages: (projectID: string, organizationID?: string) => boolean;
	/** Register, edit, connect and remove the project's MCP servers (ProjectMCPServers: Create, Patch, Delete): a Project Manager and above (IMM-2677). */
	canManageMcp: (projectID: string, organizationID?: string) => boolean;
	/** Upload, replace and delete the project's skills, and switch inherited ones off (ProjectSkills: Create, Patch, Delete): a Project Manager and above (IMM-2880). */
	canManageSkills: (projectID: string, organizationID?: string) => boolean;
	/** Add, edit and delete the project's profiles, and switch inherited ones off (ProjectProfiles: Create, Patch, Delete): a Project Manager and above (IMM-2894). */
	canManageProfiles: (projectID: string, organizationID?: string) => boolean;
	/** Read the project's files (ProjectFiles: Read), which the project page's Files tab needs (IMM-2760). */
	canReadFiles: (projectID: string, organizationID?: string) => boolean;
	/** Link and unlink the project's integration resources (ProjectIntegrations: Create, Delete): a Project Manager and above (IMM-2999). */
	canManageIntegrations: (projectID: string, organizationID?: string) => boolean;
	/** Start and cancel the project's workflow runs (Workflows: Run, IMM-3036). */
	canRunWorkflows: (projectID: string, organizationID?: string) => boolean;
	/** List and read the project's workflow runs (WorkflowRuns: Read, IMM-3036). */
	canReadWorkflowRuns: (projectID: string, organizationID?: string) => boolean;
	/** Read the project's default permission mode and always-allow rules (PermissionRules: Read, IMM-3236). */
	canReadPermissionRules: (projectID: string, organizationID?: string) => boolean;
	/** Add always-allow rules (PermissionRules: Create), the right a run started in Auto or Auto-accept edits needs (IMM-3236). */
	canCreatePermissionRules: (projectID: string, organizationID?: string) => boolean;
};

/**
 * Read a /me answer as project access, for hiding the buttons the caller may
 * not use. The API still enforces everything (a stale /me or a revoked binding
 * answers 403), so this only hides what is already known to be refused; the
 * screens must keep handling 403.
 */
export function projectAccess(me: Me | null): ProjectAccess {
	const domains = domainsWith(me, PROJECT_WRITE_ROLES);
	const inOrg = (organizationID: string) => domains.has(organizationDomain(organizationID));
	const inDomain = (projectID: string, organizationID?: string) =>
		domains.has(projectID) || (organizationID !== undefined && inOrg(organizationID));
	return {
		// A project is created in an organization: a project's Manager may
		// change it, never create one.
		canCreate: [...domains].some((d) => d.startsWith('org:')),
		canCreateIn: inOrg,
		canEdit: inDomain,
		canDelete: inDomain,
		canLeave: (projectID) => (me?.roles ?? []).some((r) => r.domain === projectID),
		canEditEgress: (projectID, organizationID) => {
			const admins = domainsWith(me, ORGANIZATION_ADMIN_ROLES);
			return admins.has(projectID) || (organizationID !== undefined && admins.has(organizationDomain(organizationID)));
		},
		canManageImages: (projectID, organizationID) => {
			const managers = domainsWith(me, PROJECT_IMAGE_WRITE_ROLES);
			return managers.has(projectID) || (organizationID !== undefined && managers.has(organizationDomain(organizationID)));
		},
		canManageMcp: (projectID, organizationID) => {
			const managers = domainsWith(me, PROJECT_MCP_WRITE_ROLES);
			return managers.has(projectID) || (organizationID !== undefined && managers.has(organizationDomain(organizationID)));
		},
		canManageSkills: (projectID, organizationID) => {
			const managers = domainsWith(me, PROJECT_SKILLS_WRITE_ROLES);
			return managers.has(projectID) || (organizationID !== undefined && managers.has(organizationDomain(organizationID)));
		},
		canManageProfiles: (projectID, organizationID) => {
			const managers = domainsWith(me, PROJECT_PROFILES_WRITE_ROLES);
			return managers.has(projectID) || (organizationID !== undefined && managers.has(organizationDomain(organizationID)));
		},
		canReadFiles: (projectID, organizationID) => {
			const readers = domainsWith(me, PROJECT_FILES_READ_ROLES);
			return readers.has(projectID) || (organizationID !== undefined && readers.has(organizationDomain(organizationID)));
		},
		canManageIntegrations: (projectID, organizationID) => {
			const managers = domainsWith(me, PROJECT_INTEGRATIONS_WRITE_ROLES);
			return managers.has(projectID) || (organizationID !== undefined && managers.has(organizationDomain(organizationID)));
		},
		canRunWorkflows: (projectID, organizationID) => {
			const runners = domainsWith(me, PROJECT_WORKFLOW_RUN_ROLES);
			return runners.has(projectID) || (organizationID !== undefined && runners.has(organizationDomain(organizationID)));
		},
		canReadWorkflowRuns: (projectID, organizationID) => {
			const readers = domainsWith(me, PROJECT_WORKFLOW_RUNS_READ_ROLES);
			return readers.has(projectID) || (organizationID !== undefined && readers.has(organizationDomain(organizationID)));
		},
		canReadPermissionRules: (projectID, organizationID) => {
			const readers = domainsWith(me, PROJECT_PERMISSION_RULES_READ_ROLES);
			return readers.has(projectID) || (organizationID !== undefined && readers.has(organizationDomain(organizationID)));
		},
		canCreatePermissionRules: (projectID, organizationID) => {
			const creators = domainsWith(me, PROJECT_PERMISSION_RULES_CREATE_ROLES);
			return creators.has(projectID) || (organizationID !== undefined && creators.has(organizationDomain(organizationID)));
		}
	};
}

/** What /me says the caller may do with an organization's providers, for hiding UI. The API still decides. */
export type ProviderAccess = {
	/** Providers: Read in the organization (or globally): list its providers and choose them for a project. */
	canRead: (organizationID: string) => boolean;
	/** Providers: Create, Patch and Delete in the organization (or globally). */
	canWrite: (organizationID: string) => boolean;
	/** Providers: Read in some organization or globally, for the organization's Providers tab and `/providers` (not the menu, IMM-2601). */
	canReadAny: boolean;
};

export function providerAccess(me: Me | null): ProviderAccess {
	const read = domainsWith(me, PROVIDER_READ_ROLES);
	const write = domainsWith(me, PROVIDER_WRITE_ROLES);
	const inOrg = (set: Set<string>) => (organizationID: string) =>
		set.has(organizationDomain(organizationID));
	return {
		canRead: inOrg(read),
		canWrite: inOrg(write),
		canReadAny: [...read].some((d) => d.startsWith('org:'))
	};
}

/**
 * The roles that carry Organizations: Read and Patch and RoleBindings: Read,
 * Create and Delete (db/rbac.go): Organization Admin in its organization and
 * Organization Owner, which inherits it. Provider Manager does not. The
 * global Admin holds only the reads (and Organizations: Delete), so it can
 * not rename an organization or change its bindings (IMM-2254).
 */
export const ORGANIZATION_ADMIN_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/** Every user role with OrganizationIntegrations: Patch (IMM-2753, IMM-2755). A test pins it to the role table. */
export const ORGANIZATION_EMAIL_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/** Every user role with OrganizationMCPServers: Read and Patch (IMM-2745). A test pins it to the role table. */
export const ORGANIZATION_MCP_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/** Every user role with OrganizationSkills: Read and Patch (IMM-2880). A test pins it to the role table. */
export const ORGANIZATION_SKILLS_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/** Every user role with OrganizationProfiles: Read and Patch (IMM-2894). A test pins it to the role table. */
export const ORGANIZATION_PROFILES_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/**
 * Every user role with Workflows: Read (IMM-2028). A test pins it to the role table. The table
 * also lists the project roles (Contributor, Project Manager), which hold it for the later run
 * routes; only a binding in the organization's own domain reaches the workflow routes, so only
 * those count here.
 */
export const ORGANIZATION_WORKFLOWS_READ_ROLES = ['Contributor', 'Organization Admin', 'Organization Manager', 'Organization Owner', 'Project Manager', 'Workflow Manager'] as const;

/** Every user role with Workflows: Create, Patch and Delete (IMM-2028): the Workflow Manager, and the Owner that inherits it. A test pins it to the role table. */
export const ORGANIZATION_WORKFLOWS_WRITE_ROLES = ['Organization Owner', 'Workflow Manager'] as const;

/** Every user role with OrganizationPermissionRules (IMM-2906, IMM-2908). A test pins it to the role table. */
export const ORGANIZATION_PERMISSION_RULES_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/** Every user role with OrganizationIntegrations: Read and Patch (IMM-2999). A test pins it to the role table. */
export const ORGANIZATION_INTEGRATIONS_ROLES = ['Organization Admin', 'Organization Owner'] as const;

/** What /me says the caller may do with organizations, for hiding UI. The API still decides. */
export type OrganizationAccess = {
	/**
	 * Organizations: Create is open to every signed-in user (IMM-2247), so this
	 * is true whenever /me answered. /me does not say whether the instance is
	 * invite-only, where a user with no binding is refused with 403; the form
	 * shows that answer (design 2.8: the UI does not need to know the mode).
	 */
	canCreate: boolean;
	/** Organizations: Delete in the organization: its Organization Owner, or a global Admin. */
	canDelete: (organizationID: string) => boolean;
	/** Organizations: Patch in the organization (rename it). */
	canRename: (organizationID: string) => boolean;
	/** RoleBindings: Read, Create and Delete in the organization. */
	canManageBindings: (organizationID: string) => boolean;
	/** OrganizationIntegrations: Patch in the organization (its Email tab). Mirrors that permission, not Organizations: Patch. */
	canManageEmail: (organizationID: string) => boolean;
	/** OrganizationMCPServers: Read and Patch in the organization (its MCP servers tab, IMM-2745). */
	canManageMcp: (organizationID: string) => boolean;
	/** OrganizationSkills: Read and Patch in the organization (its Skills tab, IMM-2880). */
	canManageSkills: (organizationID: string) => boolean;
	/** OrganizationProfiles: Read and Patch in the organization (its Profiles tab, IMM-2894). */
	canManageProfiles: (organizationID: string) => boolean;
	/** OrganizationPermissionRules: Read, Create and Delete in the organization (its Permissions tab, IMM-2908). */
	canManagePermissionRules: (organizationID: string) => boolean;
	/** OrganizationIntegrations: Read and Patch in the organization (its Integrations tab, IMM-2999). */
	canManageIntegrations: (organizationID: string) => boolean;
	/** Workflows: Read in the organization (its Workflows tab, IMM-2028). */
	canReadWorkflows: (organizationID: string) => boolean;
	/** Workflows: Create, Patch and Delete in the organization (the Workflows tab's controls, IMM-2028). */
	canManageWorkflows: (organizationID: string) => boolean;
};

export function organizationAccess(me: Me | null): OrganizationAccess {
	const admin = domainsWith(me, ORGANIZATION_ADMIN_ROLES);
	const globalAdmin = domainsWith(me, ['Admin']).has('global');
	const owner = domainsWith(me, ['Organization Owner']);
	const inOrg = (organizationID: string) => admin.has(organizationDomain(organizationID));
	const canDelete = (organizationID: string) => globalAdmin || owner.has(organizationDomain(organizationID));
	const emailAdmin = domainsWith(me, ORGANIZATION_EMAIL_ROLES);
	const canManageEmail = (organizationID: string) => emailAdmin.has(organizationDomain(organizationID));
	const mcpAdmin = domainsWith(me, ORGANIZATION_MCP_ROLES);
	const canManageMcp = (organizationID: string) => mcpAdmin.has(organizationDomain(organizationID));
	const skillsAdmin = domainsWith(me, ORGANIZATION_SKILLS_ROLES);
	const canManageSkills = (organizationID: string) => skillsAdmin.has(organizationDomain(organizationID));
	const profilesAdmin = domainsWith(me, ORGANIZATION_PROFILES_ROLES);
	const canManageProfiles = (organizationID: string) => profilesAdmin.has(organizationDomain(organizationID));
	const permissionRulesAdmin = domainsWith(me, ORGANIZATION_PERMISSION_RULES_ROLES);
	const canManagePermissionRules = (organizationID: string) => permissionRulesAdmin.has(organizationDomain(organizationID));
	const integrationsAdmin = domainsWith(me, ORGANIZATION_INTEGRATIONS_ROLES);
	const canManageIntegrations = (organizationID: string) => integrationsAdmin.has(organizationDomain(organizationID));
	const workflowsReaders = domainsWith(me, ORGANIZATION_WORKFLOWS_READ_ROLES);
	const canReadWorkflows = (organizationID: string) => workflowsReaders.has(organizationDomain(organizationID));
	const workflowsWriters = domainsWith(me, ORGANIZATION_WORKFLOWS_WRITE_ROLES);
	const canManageWorkflows = (organizationID: string) => workflowsWriters.has(organizationDomain(organizationID));
	return {
		canCreate: me !== null,
		canDelete,
		canRename: inOrg,
		canManageBindings: inOrg,
		canManageEmail,
		canManageMcp,
		canManageSkills,
		canManageProfiles,
		canManagePermissionRules,
		canManageIntegrations,
		canReadWorkflows,
		canManageWorkflows
	};
}

/** One role the user is bound to, and the domain it applies in. */
export type MeRole = components['schemas']['MeRole'];

// The sign-in path and the role label come from @andrewmyhre/web-base-ui.
export { SIGN_IN_PATH, roleLabel };

/** Where the API's routes live: the generated paths are keyed under it. */
export const API_PREFIX = '/api/v1';

/** Ends the session. POST, answered with 204 and a cleared cookie. */
export const LOGOUT_PATH = '/api/v1/auth/logout' satisfies keyof paths;

export type ApiClient = ReturnType<typeof createApiClient>;

/**
 * The typed client, generated from the API's OpenAPI document. The UI and
 * the API share an origin (the ingress routes `/api` to the API), so the
 * base URL is empty and requests are relative. The spec's paths already
 * carry the `/api/v1` prefix and the spec names no server, so the prefix
 * must not go in `baseUrl` too. `baseUrl` and `fetch` exist for tests.
 */
export function createApiClient(
	opts: { baseUrl?: string; fetch?: typeof globalThis.fetch; organization?: string } = {}
) {
	const { organization } = opts;
	// The organization a bare project slug is resolved in (IMM-2184). A
	// signed-in user who reaches more than one organization gets 400 for a
	// slug path without it, so a screen in an organization's context sends it
	// on every request. It is not in the spec's parameters (the server reads
	// it in middleware), and web-base-ui's client takes no default headers, so
	// it is added by a fetch that wraps the real one.
	const inner = opts.fetch;
	const fetch = organization
		? (input: Request) => {
				const headers = new Headers(input.headers);
				headers.set(ORGANIZATION_HEADER, organization);
				return (inner ?? globalThis.fetch)(new Request(input, { headers }));
			}
		: inner;
	return createBaseApiClient<paths>({
		apiPrefix: API_PREFIX,
		...(opts.baseUrl !== undefined ? { baseUrl: opts.baseUrl } : {}),
		...(fetch ? { fetch: fetch as typeof globalThis.fetch } : {})
	});
}

/** The header naming the organization a project slug is resolved in (server.OrganizationHeader). */
export const ORGANIZATION_HEADER = 'Huddle-Organization';

/** The problem body (RFC 9457) Huma answers errors with, as application/problem+json. */
export type Problem = components['schemas']['ErrorModel'];

/**
 * The API answered something other than a user or "not signed in". `problem`
 * is the parsed problem body when the API sent one, for problemText.
 */
export class ApiError extends Error {
	constructor(
		readonly status: number,
		readonly operation: string = 'GET /api/v1/me',
		readonly problem?: Problem
	) {
		super(`${operation} answered ${status}`);
		this.name = 'ApiError';
	}
}

/**
 * The human-readable part of a problem body: its detail (or title), then each
 * field error as "location: message". Empty when the body carries none, so
 * the caller can fall back to its own wording. openapi-fetch hands the parsed
 * error body over as `unknown`-ish, so this checks shapes rather than trusting them.
 */
export function problemText(problem: unknown): string {
	if (!problem || typeof problem !== 'object') return '';
	const p = problem as Problem;
	const head = typeof p.detail === 'string' && p.detail !== '' ? p.detail : typeof p.title === 'string' ? p.title : '';
	const fields = (Array.isArray(p.errors) ? p.errors : [])
		.map((e) => {
			const msg = typeof e?.message === 'string' ? e.message : '';
			if (msg === '') return '';
			return typeof e.location === 'string' && e.location !== '' ? `${e.location}: ${msg}` : msg;
		})
		.filter((m) => m !== '');
	if (fields.length === 0) return head;
	return head === '' ? fields.join('; ') : `${head}: ${fields.join('; ')}`;
}

/** The problem body of an openapi-fetch error, when it looks like one. */
function asProblem(error: unknown): Problem | undefined {
	return error && typeof error === 'object' ? (error as Problem) : undefined;
}

/** One model provider, as the API returns it. The credential is write-only. */
export type Provider = components['schemas']['Provider'];
export type ModelCapability = components['schemas']['ModelCapability'];

/** The request of POST /api/v1/orgs/{orgID}/providers. */
export type CreateProviderInput = components['schemas']['CreateProviderBody'];

/** The request of PATCH /api/v1/orgs/{orgID}/providers/{providerID}. */
export type PatchProviderInput = components['schemas']['PatchProviderBody'];

/** The provider kinds the API accepts, in a fixed order for the form. */
export const PROVIDER_KINDS = [
	'anthropic_api_key',
	'openai_compatible',
	'litellm',
	'ollama',
	'deepseek'
] as const;

/** The human name of a provider kind, for lists and forms. */
export const PROVIDER_KIND_LABELS: Record<Provider['kind'], string> = {
	anthropic_api_key: 'Anthropic API key',
	openai_compatible: 'OpenAI-compatible',
	litellm: 'LiteLLM',
	ollama: 'Ollama',
	deepseek: 'DeepSeek'
};

/** A project: a named space with its own RBAC domain, and the providers it may use. */
export type Project = components['schemas']['Project'];

/** One provider a project may use; null models means every model that provider allows. */
export type ProjectProvider = components['schemas']['ProjectProvider'];

/** One provider choice in a create or patch; omit models to allow every model the provider allows. */
export type ProjectProviderInput = components['schemas']['ProjectProviderInput'];

/**
 * What the project form builds: the body of POST /api/v1/orgs/{orgID}/projects plus the
 * organization to create in (the form's choice, not part of the body). The slug is chosen once
 * here and is fixed afterwards.
 */
export type CreateProjectInput = components['schemas']['CreateOrganizationProjectInputBody'] & { organization?: string };

/** The request of PATCH /api/v1/projects/{projectID}. The slug cannot be sent. */
export type PatchProjectInput = components['schemas']['PatchProjectInputBody'];

export const PROJECTS_PATH = '/api/v1/projects' satisfies keyof paths;

/** The id-scoped route of a single project. */
export function projectPath(id: string): string {
	return `${PROJECTS_PATH}/${id}`;
}

/**
 * Every project the caller may read, sorted by slug, from GET /api/v1/projects.
 * `organization` (id or slug) keeps one organization's projects.
 */
export async function listProjects(
	client: ApiClient = createApiClient(),
	query: { organization?: string } = {}
): Promise<Project[]> {
	const { data, error, response } = await client.GET(PROJECTS_PATH, query.organization ? { params: { query } } : {});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${PROJECTS_PATH}`, asProblem(error));
	return data.projects;
}

/** Change a project: PATCH /api/v1/projects/{projectID}. */
export async function patchProject(
	client: ApiClient = createApiClient(),
	id: string,
	input: PatchProjectInput
): Promise<Project> {
	const { data, error, response } = await client.PATCH('/api/v1/projects/{projectID}', {
		params: { path: { projectID: id } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${projectPath(id)}`, asProblem(error));
	return data;
}

/** A project's default provider and model; provider_id is null once that provider has been deleted. */
export type ProjectDefault = NonNullable<Project['default']>;

/** One provider a session in a project may use, with the models it may use there (null: any model). */
export type ProjectProviderChoice = components['schemas']['ProjectProviderChoice'];

/** One of the caller's own Claude subscriptions a launch in a project may use (IMM-2959): its picker label and Claude models. */
export type ProjectSubscriptionChoice = components['schemas']['ProjectSubscriptionChoice'];

/** What a session in a project may use (IMM-2180): the providers and models, and the default while it is still allowed. */
export type ProjectProviderChoices = components['schemas']['ListProjectProvidersOutputBody'];

export const PROJECT_PROVIDERS_PATH = '/api/v1/projects/{projectID}/providers' satisfies keyof paths;

/**
 * GET .../providers: needs AgentConversations: Create in the project (as
 * starting a session does), not Providers: Read, so a project token can
 * call it too.
 */
export async function listProjectProviders(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectProviderChoices> {
	const { data, error, response } = await client.GET(PROJECT_PROVIDERS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/providers`, asProblem(error));
	return data;
}

/** Remove a project: DELETE /api/v1/projects/{projectID}, answered 204. */
export async function deleteProject(client: ApiClient = createApiClient(), id: string): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/projects/{projectID}', {
		params: { path: { projectID: id } }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${projectPath(id)}`, asProblem(error));
}

/**
 * Leave a project: DELETE /api/v1/projects/{projectID}/bindings/me (IMM-2764), answered 204. Removes only
 * the caller's own bindings in that project. 404: none left there; 409: the only Project Manager.
 */
export async function leaveProject(client: ApiClient = createApiClient(), id: string): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/projects/{projectID}/bindings/me', {
		params: { path: { projectID: id } }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${projectPath(id)}/bindings/me`, asProblem(error));
}

/** One project, by id or by slug: GET /api/v1/projects/{projectID}. A slug resolves in the client's organization. */
export async function getProject(client: ApiClient = createApiClient(), ref: string): Promise<Project> {
	const { data, error, response } = await client.GET('/api/v1/projects/{projectID}', { params: { path: { projectID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(ref)}`, asProblem(error));
	return data;
}

// ---- Project files (IMM-2429) ----

/** One entry of a project's folder listing. */
export type ProjectFileEntry = components['schemas']['ProjectFileEntry'];

/** A folder's listing: the entries, the path as asked, and whether the broker cut it short. */
export type ProjectFileListing = components['schemas']['ListProjectFilesOutputBody'];

/**
 * GET .../files?path=: one folder of a project's files, `path` relative to the
 * project's folder with no leading or trailing slash ('' is the root). A
 * project whose folder is not provisioned lists as empty. 503 while the files
 * broker is not configured or is busy (the Files tab says so calmly).
 */
export async function listProjectFiles(
	client: ApiClient = createApiClient(),
	projectID: string,
	path: string = ''
): Promise<ProjectFileListing> {
	const { data, error, response } = await client.GET('/api/v1/projects/{projectID}/files', {
		params: { path: { projectID }, query: path === '' ? {} : { path } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/files`, asProblem(error));
	return data;
}

/**
 * The URL of a file's bytes (`kind` 'content': shown inline for images and
 * PDFs, else an attachment) or always as an attachment (`kind` 'download').
 * A plain link, so the browser's own download and range handling apply; the
 * project is named by id, which needs no organization header.
 */
export function projectFileUrl(projectID: string, path: string, kind: 'content' | 'download' | 'thumb'): string {
	return `${projectPath(projectID)}/files/${kind}?path=${encodeURIComponent(path)}`;
}

/**
 * The image proxy's address for one external image (IMM-2933): the API fetches `url` itself, for a session the
 * caller reads, and answers the bytes (GET .../image-proxy). Only ever fetched after a person taps the image.
 */
export function imageProxyUrl(projectID: string, sessionID: string, url: string): string {
	return `${projectPath(projectID)}/image-proxy?session_id=${encodeURIComponent(sessionID)}&url=${encodeURIComponent(url)}`;
}

/**
 * The link to share for a file (IMM-2447): `/files/<project id>/<path>`, which
 * the API answers like the content route. Relative; the caller adds the
 * origin. The id is used, not the slug, because a pasted link carries no
 * Huddle-Organization header and an id needs none. Each path segment is
 * escaped, the slashes are not.
 */
export function projectFileLinkPath(projectID: string, path: string): string {
	return `/files/${encodeURIComponent(projectID)}/${path.split('/').map(encodeURIComponent).join('/')}`;
}

/**
 * The stable chromeless link to a file (IMM-2687): the share link plus `?view=1`.
 * The API mints a short-lived view token for the caller and answers 302 to
 * `/view/{token}/{path}`, where the file is served in a sandbox. Relative; the
 * caller adds the origin. It never expires, since each open mints a new token.
 */
export function projectFileViewPath(projectID: string, path: string): string {
	return `${projectFileLinkPath(projectID, path)}?view=1`;
}

/** The start of a file for the viewer: its bytes (at most the cap), the whole file's size, and whether it is over the cap. */
export type ProjectFileHead = { bytes: Uint8Array; size: number; tooLarge: boolean };

/**
 * Reads a file's bytes for the viewer with one Range request for `cap + 1`
 * bytes (so a file over the cap is seen without loading it); the size comes
 * from Content-Range. A 416 is an empty file (the only range that starts at 0
 * and cannot be satisfied). The content route answers non-image types as an
 * attachment, which fetch reads like any other body.
 */
export async function readProjectFileHead(
	projectID: string,
	path: string,
	cap: number,
	opts: { fetch?: typeof globalThis.fetch; signal?: AbortSignal } = {}
): Promise<ProjectFileHead> {
	const url = projectFileUrl(projectID, path, 'content');
	const res = await (opts.fetch ?? globalThis.fetch)(url, { headers: { Range: `bytes=0-${cap}` }, signal: opts.signal });
	if (res.status === 416) return { bytes: new Uint8Array(0), size: 0, tooLarge: false };
	if (!res.ok) {
		let problem;
		try {
			problem = asProblem(await res.json());
		} catch {
			problem = undefined;
		}
		throw new ApiError(res.status, `GET ${url}`, problem);
	}
	// Read through the body's reader and stop at cap + 1 bytes, whatever the
	// headers say: a 200 (Range ignored) or a chunked body has no usable length.
	const total = /\/(\d+)\s*$/.exec(res.headers.get('Content-Range') ?? '');
	const declared = Number(res.headers.get('Content-Length') ?? NaN);
	const reader = res.body?.getReader();
	const chunks: Uint8Array[] = [];
	let got = 0;
	if (reader) {
		while (got <= cap) {
			const { done, value } = await reader.read();
			if (done) break;
			chunks.push(value);
			got += value.length;
		}
		if (got > cap) await reader.cancel();
	} else {
		const b = new Uint8Array(await res.arrayBuffer());
		chunks.push(b);
		got = b.length;
	}
	const known = total ? Number(total[1]) : res.status === 200 && declared >= got ? declared : got;
	if (got > cap || known > cap) return { bytes: new Uint8Array(0), size: Math.max(known, got), tooLarge: true };
	const buf = new Uint8Array(got);
	let off = 0;
	for (const c of chunks) {
		buf.set(c, off);
		off += c.length;
	}
	return { bytes: buf, size: got, tooLarge: false };
}

// ---- Organizations (IMM-2184) ----
//
// An organization sits above projects: every project belongs to one, and a
// binding in an organization applies in each of its projects. Its paths take
// the organization's id or slug.

/** One organization. created_by is left out of the list for a caller without Organizations: Read in it. */
export type Organization = components['schemas']['Organization'];

/** The request of POST /api/v1/orgs. The slug is fixed afterwards. */
export type CreateOrganizationInput = components['schemas']['CreateOrganizationInputBody'];

/** The request of POST /api/v1/orgs/{orgID}/projects. */
export type CreateOrganizationProjectInput = components['schemas']['CreateOrganizationProjectInputBody'];

/** One role binding in an organization (project_id null) or one of its projects. */
export type RoleBinding = components['schemas']['RoleBinding'];

/** The request of POST /api/v1/orgs/{orgID}/bindings. */
export type BindInput = components['schemas']['BindInputBody'];

/** The roles bindable in an organization itself (db/rbac.go organizationScope), widest last. */
export const ORGANIZATION_ROLES = [
	'Organization Manager',
	'Organization Admin',
	'Provider Manager',
	'Organization Owner',
	// Organization scope since IMM-2254, and held by the Owner. No route
	// uses it yet, so grantableOrganizationRoles does not offer it.
	'Workflow Manager'
] as const;

/** The roles bindable in a project, also bindable in its organization (db/rbac.go projectScope user roles). */
export const PROJECT_ROLES = ['Contributor', 'Secrets Manager', 'Project Manager'] as const;

export const ORGS_PATH = '/api/v1/orgs' satisfies keyof paths;

/** The route of one organization, by id or slug. */
export function organizationPath(ref: string): string {
	return `${ORGS_PATH}/${ref}`;
}

/** The organizations the caller is bound in, sorted by slug: GET /api/v1/orgs. */
export async function listOrganizations(client: ApiClient = createApiClient()): Promise<Organization[]> {
	const { data, error, response } = await client.GET(ORGS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ORGS_PATH}`, asProblem(error));
	return data.organizations;
}

export const PERSONAL_ORGANIZATION_PATH = '/api/v1/me/personal-organization' satisfies keyof paths;

/**
 * Get or create the caller's personal organization: POST /api/v1/me/personal-organization (IMM-2734). Idempotent. A
 * 403 is a refusal (invite-only with no binding anywhere).
 */
export async function ensurePersonalOrganization(client: ApiClient = createApiClient()): Promise<Organization> {
	const { data, error, response } = await client.POST(PERSONAL_ORGANIZATION_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${PERSONAL_ORGANIZATION_PATH}`, asProblem(error));
	return data;
}

/** Add an organization: POST /api/v1/orgs (any signed-in user, who becomes its Owner). A taken slug is a 409 ApiError, a reserved one a 422. */
export async function createOrganization(
	client: ApiClient = createApiClient(),
	input: CreateOrganizationInput
): Promise<Organization> {
	const { data, error, response } = await client.POST(ORGS_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ORGS_PATH}`, asProblem(error));
	return data;
}

/** One organization: GET /api/v1/orgs/{orgID}. */
export async function getOrganization(client: ApiClient = createApiClient(), ref: string): Promise<Organization> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}`, asProblem(error));
	return data;
}

/** Rename an organization: PATCH /api/v1/orgs/{orgID}. The slug is fixed. */
export async function patchOrganization(
	client: ApiClient = createApiClient(),
	ref: string,
	input: { name: string }
): Promise<Organization> {
	const { data, error, response } = await client.PATCH('/api/v1/orgs/{orgID}', {
		params: { path: { orgID: ref } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${organizationPath(ref)}`, asProblem(error));
	return data;
}

/**
 * Remove an organization: DELETE /api/v1/orgs/{orgID}, answered 204. 409 for
 * the default organization, always, and while it has a project.
 */
export async function deleteOrganization(
	client: ApiClient = createApiClient(),
	ref: string,
	opts: { cascade?: boolean } = {}
): Promise<void> {
	// cascade=true deletes the organization's projects first (the global Admin only, IMM-2255).
	const { error, response } = await client.DELETE('/api/v1/orgs/{orgID}', {
		params: { path: { orgID: ref }, ...(opts.cascade ? { query: { cascade: true } } : {}) }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${organizationPath(ref)}`, asProblem(error));
}

/** The route of an organization's providers: /api/v1/orgs/{ref}/providers. */
export function organizationProvidersPath(ref: string): string {
	return `${organizationPath(ref)}/providers`;
}

/** An organization's providers, sorted by name: GET /api/v1/orgs/{orgID}/providers (Providers: Read there). */
export async function listOrganizationProviders(client: ApiClient = createApiClient(), ref: string): Promise<Provider[]> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/providers', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationProvidersPath(ref)}`, asProblem(error));
	return data.providers;
}

/** An install provider as an organization sees it (IMM-2731): name, id, models and limits, never a credential. */
export type InheritedProvider = components['schemas']['InheritedProvider'];

/** An organization's default provider and model (IMM-2730). A model with a null provider means the provider was deleted. */
export type OrganizationDefault = components['schemas']['OrganizationDefault'];

/** The install providers an organization inherits: GET /api/v1/orgs/{orgID}/inherited-providers (Providers: Read there). */
export async function listInheritedProviders(client: ApiClient = createApiClient(), ref: string): Promise<InheritedProvider[]> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/inherited-providers', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}/inherited-providers`, asProblem(error));
	return data.providers;
}

/** The organization's own default: GET /api/v1/orgs/{orgID}/provider-default (Providers: Read there). */
export async function getOrganizationDefault(client: ApiClient = createApiClient(), ref: string): Promise<OrganizationDefault> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/provider-default', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}/provider-default`, asProblem(error));
	return data;
}

/** Set the organization's default, a provider and model pair, or both null to clear it: PUT .../provider-default (Providers: Patch). */
export async function setOrganizationDefault(
	client: ApiClient = createApiClient(),
	ref: string,
	next: { provider_id: string; model: string } | null
): Promise<OrganizationDefault> {
	const { data, error, response } = await client.PUT('/api/v1/orgs/{orgID}/provider-default', {
		params: { path: { orgID: ref } },
		body: next ? { provider_id: next.provider_id, model: next.model } : { provider_id: null, model: null }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${organizationPath(ref)}/provider-default`, asProblem(error));
	return data;
}

/** Add a provider to an organization: POST /api/v1/orgs/{orgID}/providers. A taken name is a 409. */
export async function createOrganizationProvider(
	client: ApiClient = createApiClient(),
	ref: string,
	input: CreateProviderInput
): Promise<Provider> {
	const { data, error, response } = await client.POST('/api/v1/orgs/{orgID}/providers', {
		params: { path: { orgID: ref } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${organizationProvidersPath(ref)}`, asProblem(error));
	return data;
}

/**
 * Change an organization's provider: PATCH .../providers/{providerID}. A
 * base_url that differs from the stored one clears the stored credential
 * unless the same request sends a new one (credential_set in the answer shows it).
 */
export async function patchOrganizationProvider(
	client: ApiClient = createApiClient(),
	ref: string,
	id: string,
	input: PatchProviderInput
): Promise<Provider> {
	const { data, error, response } = await client.PATCH('/api/v1/orgs/{orgID}/providers/{providerID}', {
		params: { path: { orgID: ref, providerID: id } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${organizationProvidersPath(ref)}/${id}`, asProblem(error));
	return data;
}

/** Remove an organization's provider: DELETE .../providers/{providerID}, answered 204. */
export async function deleteOrganizationProvider(client: ApiClient = createApiClient(), ref: string, id: string): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/orgs/{orgID}/providers/{providerID}', {
		params: { path: { orgID: ref, providerID: id } }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${organizationProvidersPath(ref)}/${id}`, asProblem(error));
}

/** The model ids an organization's provider upstream lists: GET .../providers/{providerID}/models (502 when unreachable). */
export async function listOrganizationProviderModels(
	client: ApiClient = createApiClient(),
	ref: string,
	id: string
): Promise<string[]> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/providers/{providerID}/models', {
		params: { path: { orgID: ref, providerID: id } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationProvidersPath(ref)}/${id}/models`, asProblem(error));
	return data.models;
}

/**
 * What each model of an organization's provider takes as input (IMM-2718): GET .../models?detect=true asks the
 * provider and stores what it says (it never loads a llama-swap model that is not running), then lists each model's
 * images and PDFs as yes, no or unknown.
 */
export async function detectOrganizationProviderCapabilities(
	client: ApiClient = createApiClient(),
	ref: string,
	id: string
): Promise<ModelCapability[]> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/providers/{providerID}/models', {
		params: { path: { orgID: ref, providerID: id }, query: { detect: true } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationProvidersPath(ref)}/${id}/models?detect=true`, asProblem(error));
	return data.capabilities;
}

/**
 * The organization roles the bindings form may offer (design 2.8). The API
 * lets a caller grant only what it holds (db.CanGrant), so the two roles
 * that carry provider writes are offered to a caller holding them: Provider
 * Manager to a Provider Manager or an Owner; Organization Owner
 * to an Owner. The API still decides.
 */
export function grantableOrganizationRoles(me: Me | null, organizationID: string): string[] {
	const held = new Set(
		(me?.roles ?? [])
			.filter((r) => r.domain === organizationDomain(organizationID))
			.map((r) => r.role)
	);
	const owner = held.has('Organization Owner');
	return ORGANIZATION_ROLES.filter((r) => {
		if (r === 'Workflow Manager') return false;
		if (r === 'Organization Owner') return owner;
		if (r === 'Provider Manager') return owner || held.has('Provider Manager');
		return true;
	});
}

/** Add a project in an organization: POST /api/v1/orgs/{orgID}/projects (Projects: Create there or globally). */
export async function createOrganizationProject(
	client: ApiClient = createApiClient(),
	ref: string,
	input: CreateOrganizationProjectInput
): Promise<Project> {
	const { data, error, response } = await client.POST('/api/v1/orgs/{orgID}/projects', {
		params: { path: { orgID: ref } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${organizationPath(ref)}/projects`, asProblem(error));
	return data;
}

/** The bindings in an organization and its projects (global ones are not listed): GET .../bindings. */
export async function listOrganizationBindings(client: ApiClient = createApiClient(), ref: string): Promise<RoleBinding[]> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/bindings', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}/bindings`, asProblem(error));
	return data.bindings;
}

/** Bind a user to a role in the organization, or in one of its projects: POST .../bindings, answered 201. */
export async function bindOrganizationRole(
	client: ApiClient = createApiClient(),
	ref: string,
	input: BindInput
): Promise<void> {
	const { error, response } = await client.POST('/api/v1/orgs/{orgID}/bindings', {
		params: { path: { orgID: ref } },
		body: input
	});
	if (!response.ok) throw new ApiError(response.status, `POST ${organizationPath(ref)}/bindings`, asProblem(error));
}

/**
 * Remove a binding: DELETE .../bindings?subject=&role=&project=, answered 204.
 * 403 when the caller could not grant the role, 409 for the organization's last Organization Owner (whoever the caller is).
 */
export async function unbindOrganizationRole(
	client: ApiClient = createApiClient(),
	ref: string,
	binding: { subject: string; role: string; project?: string }
): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/orgs/{orgID}/bindings', {
		params: {
			path: { orgID: ref },
			query: { subject: binding.subject, role: binding.role, ...(binding.project ? { project: binding.project } : {}) }
		}
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${organizationPath(ref)}/bindings`, asProblem(error));
}

/** One pending invitation by email (IMM-2248): the organization's or one of its projects'. */
export type Invitation = components['schemas']['Invitation'];

/** The request of POST /api/v1/orgs/{orgID}/invitations. */
export type InviteInput = components['schemas']['CreateInvitationInputBody'];

/** The organization's pending, unexpired invitations, newest first: GET .../invitations (RoleBindings: Read). */
export async function listOrganizationInvitations(client: ApiClient = createApiClient(), ref: string): Promise<Invitation[]> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/invitations', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}/invitations`, asProblem(error));
	return data.invitations;
}

/**
 * Invite an email to a role in the organization, or in one of its projects: POST .../invitations, answered 201.
 * The invitee is emailed (IMM-2690): the answer's email_status says how that went, and a failed send does not fail the invitation. 409 when the same email already has that role there pending, 403 when the caller could not grant the role, 422 for an address the server refuses.
 */
export async function inviteToOrganization(
	client: ApiClient = createApiClient(),
	ref: string,
	input: InviteInput
): Promise<Invitation> {
	const { data, error, response } = await client.POST('/api/v1/orgs/{orgID}/invitations', {
		params: { path: { orgID: ref } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${organizationPath(ref)}/invitations`, asProblem(error));
	return data;
}

/**
 * Send an invitation's email again: POST .../invitations/{invitationID}/resend (IMM-2690). Answers the invitation with its new
 * email_status. 429 when its email was attempted less than a minute ago, 404 when it is gone or expired.
 */
export async function resendInvitation(client: ApiClient = createApiClient(), ref: string, invitationID: string): Promise<Invitation> {
	const { data, error, response } = await client.POST('/api/v1/orgs/{orgID}/invitations/{invitationID}/resend', {
		params: { path: { orgID: ref, invitationID } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${organizationPath(ref)}/invitations/${invitationID}/resend`, asProblem(error));
	return data;
}

/** Revoke an invitation: DELETE .../invitations/{invitationID}, answered 204. */
export async function revokeInvitation(client: ApiClient = createApiClient(), ref: string, invitationID: string): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/orgs/{orgID}/invitations/{invitationID}', {
		params: { path: { orgID: ref, invitationID } }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${organizationPath(ref)}/invitations/${invitationID}`, asProblem(error));
}

/**
 * The signed-in user, or null when the browser has no session (401). The call
 * is web-base-ui's; its ApiError becomes this module's, which carries the
 * problem body the screens read.
 */
export async function getMe(client: ApiClient = createApiClient()): Promise<Me | null> {
	try {
		return (await getBaseMe(client)) as Me | null;
	} catch (e) {
		throw asApiError(e);
	}
}

/**
 * Sign the browser out: POST /api/v1/auth/logout, which deletes the session and
 * clears the cookie. The cookie is HttpOnly, so only the API can clear it.
 */
export async function signOut(client: ApiClient = createApiClient()): Promise<void> {
	try {
		await signBaseOut(client);
	} catch (e) {
		throw asApiError(e);
	}
}

function asApiError(e: unknown): unknown {
	return e instanceof BaseApiError ? new ApiError(e.status, e.operation) : e;
}

/**
 * The live agent tree of a running session. The API sends null once the run
 * has finished (or runs on another server), although the generated schema
 * does not say so.
 */
export type LabView = components['schemas']['LabView'];

/** One agent of a LabView, with its tools in flight and its sub-agents. */
export type LabAgent = components['schemas']['LabAgent'];

/** One live background task of an agent (IMM-2926): a shell command, a monitor, a background sub-agent or a workflow. */
export type BackgroundTask = components['schemas']['BackgroundTask'];

/** One tool call in flight on a LabAgent. */
export type LabTool = components['schemas']['LabTool'];

/** A tool call a LabAgent is holding for a person's decision (IMM-2011). */
export type LabPermissionRequest = components['schemas']['LabPermissionRequest'];

/** A rule Always allow can store for a prompt (IMM-2417): one of the request's `always_allow`. */
export type AlwaysAllowOption = components['schemas']['LabAlwaysAllowOption'];

/** An always-allow rule a project has stored (IMM-2417). */
export type ProjectPermissionRule = components['schemas']['ProjectPermissionRule'];

/** The answer to a permission prompt: allow or deny, a deny's reason, and the suggestions an allow applies. */
export type PermissionAnswer = components['schemas']['AnswerPermissionInputBody'];

/** A question an agent is holding for an answer, from the live view (IMM-2015). */
export type LabQuestionRequest = components['schemas']['LabQuestionRequest'];

/** One reply to one question: picked option labels, your own answer, or None of these / discuss. */
export type QuestionReply = components['schemas']['QuestionReplyBody'];

/** One stored event of a session: `event` is the FromHarness message as protobuf JSON, proto field names. */
export type LabEvent = components['schemas']['LabEvent'];

// ---- A project's sessions (IMM-2109) ----
//
// Scoped to one project, these are the app's day-to-day session surface:
// start one, read its messages and live agent tree, send follow-ups, stop it,
// and page through its events. Openapi-fetch style: one thin,
// tested wrapper per operation, each mapping a non-2xx to an ApiError.

/** One of a project's sessions, as the list returns it (newest first). */
export type Session = components['schemas']['Conversation'];
export type DispatchedChild = components['schemas']['DispatchedChild'];

/** The request of POST .../projects/{projectID}/sessions. */
export type CreateSessionInput = components['schemas']['CreateConversationInputBody'];

/** A user message and its turn, in order (a session's thread). */
export type SessionMessage = components['schemas']['ConversationMessage'];

/** A session with every message and its live agent tree. */
export type SessionDetail = components['schemas']['SessionsRouteConversationOutputBody'];

/** A page of a session's events and the cursor after them. */
export type SessionEventsPage = components['schemas']['ListConversationEventsOutputBody'];

export const SESSIONS_PATH = '/api/v1/projects/{projectID}/sessions' satisfies keyof paths;

/** The stored statuses a session list can be filtered to (IMM-2406, conversations_status_check); '' lists every status. */
export type SessionStatusFilter = 'running' | 'queued' | 'idle' | 'stopped' | 'failed' | 'interrupted';
export const SESSION_PATH = '/api/v1/projects/{projectID}/sessions/{sessionID}' satisfies keyof paths;

/** The id-scoped route of one of a project's sessions. */
export function sessionPath(projectID: string, sessionID: string): string {
	return `/api/v1/projects/${projectID}/sessions/${sessionID}`;
}

/** One page of a project's sessions: the rows, and the cursor to the next page when more follow (IMM-2406). */
export type SessionPage = { sessions: Session[]; next_cursor?: string };

/**
 * One page of a project's sessions, newest first, optionally one status
 * only (IMM-2406). Pass the previous page's next_cursor to continue.
 * GET /api/v1/projects/{projectID}/sessions
 */
export async function listSessionPage(
	client: ApiClient = createApiClient(),
	projectID: string,
	query: { limit?: number; offset?: number; status?: SessionStatusFilter; cursor?: string; top_level?: boolean } = {}
): Promise<SessionPage> {
	// A dispatched sub-agent (IMM-2899) is shown inside its parent, not as a row of its own: top_level leaves it out
	// unless the caller asks for every session with top_level: false.
	const { data, error, response } = await client.GET(SESSIONS_PATH, { params: { path: { projectID }, query: { top_level: true, ...query } } });
	if (!response.ok || !data)
		throw new ApiError(response.status, `GET /api/v1/projects/${projectID}/sessions`, asProblem(error));
	return { sessions: data.sessions, next_cursor: data.next_cursor };
}

/** List a project's sessions, newest first (the first page). GET /api/v1/projects/{projectID}/sessions */
export async function listSessions(
	client: ApiClient = createApiClient(),
	projectID: string,
	query: { limit?: number; offset?: number; status?: SessionStatusFilter; cursor?: string } = {}
): Promise<Session[]> {
	return (await listSessionPage(client, projectID, query)).sessions;
}

/** Start a session in a project; the first message is sent once the harness says Hello. POST .../sessions */
export async function createSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	input: CreateSessionInput
): Promise<Session> {
	const { data, error, response } = await client.POST(SESSIONS_PATH, { params: { path: { projectID } }, body: input });
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST /api/v1/projects/${projectID}/sessions`, asProblem(error));
	return data.session;
}

/** Read a session and its messages. GET .../sessions/{sessionID}; a foreign one answers 404. */
export async function getSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal; onServerTime?: (ms: number) => void } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.GET(SESSION_PATH, {
		params: { path: { projectID, sessionID } },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${sessionPath(projectID, sessionID)}`, asProblem(error));
	// The server's clock from the Date header (whole seconds), so the caller can tell its own clock's offset (IMM-2590).
	const at = Date.parse(response.headers.get('Date') ?? '');
	if (!Number.isNaN(at)) opts.onServerTime?.(at);
	return data;
}

/** Page through a session's events, in seq order, after the cursor. GET .../sessions/{sessionID}/events */
export async function listSessionEvents(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	afterSeq: number,
	limit?: number,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionEventsPage> {
	const { data, error, response } = await client.GET(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/events',
		{
			params: {
				path: { projectID, sessionID },
				query: { after_seq: afterSeq, ...(limit ? { limit } : {}) }
			},
			...(opts.signal ? { signal: opts.signal } : {})
		}
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `GET ${sessionPath(projectID, sessionID)}/events`, asProblem(error));
	return data;
}

/**
 * One stretch of a session's history before a seq (IMM-2585): the events
 * within `windowSeconds` of the newest event before `beforeSeq`, at most `limit`
 * of them, oldest first. `has_older` says whether anything is stored before the
 * oldest returned. GET .../sessions/{sessionID}/events?before_seq=
 */
export async function listSessionEventsBefore(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	beforeSeq: number,
	windowSeconds: number,
	limit: number,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionEventsPage> {
	const { data, error, response } = await client.GET(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/events',
		{
			params: {
				path: { projectID, sessionID },
				query: { before_seq: beforeSeq, window_seconds: windowSeconds, limit }
			},
			...(opts.signal ? { signal: opts.signal } : {})
		}
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `GET ${sessionPath(projectID, sessionID)}/events`, asProblem(error));
	return data;
}

/** The per-turn options of a create or a message (IMM-2403): each is sent only when set. */
export type MessageOptions = { temperature?: number; output_schema?: unknown; attachments?: { project_path: string }[]; mentions?: string[] };

/** Send a message to a session, with optional per-turn options; a busy turn answers 409. POST .../sessions/{sessionID}/messages */
export async function sendSessionMessage(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	message: string,
	options: MessageOptions = {}
): Promise<SessionMessage> {
	const body: { message: string; temperature?: number; output_schema?: unknown; attachments?: { project_path: string }[]; mentions?: string[] } = { message };
	if (options.mentions && options.mentions.length > 0) body.mentions = options.mentions;
	if (options.attachments && options.attachments.length > 0) body.attachments = options.attachments;
	if (options.temperature !== undefined) body.temperature = options.temperature;
	if (options.output_schema !== undefined) body.output_schema = options.output_schema;
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/messages',
		{ params: { path: { projectID, sessionID } }, body }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/messages`, asProblem(error));
	return data.message;
}

/** Stop a running session. POST .../sessions/{sessionID}/stop, answering the session and its view. */
export async function stopSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/stop',
		{ params: { path: { projectID, sessionID } }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/stop`, asProblem(error));
	return data;
}

/**
 * Move a failed or interrupted session from the Sessions list to History (IMM-2618). POST
 * .../sessions/{sessionID}/dismiss, answering the session with `dismissed` true. Its status stays
 * what it was. Idempotent; 409 for any other status.
 */
export async function dismissSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/dismiss',
		{ params: { path: { projectID, sessionID } }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/dismiss`, asProblem(error));
	return data;
}

/**
 * Resume a stopped session (IMM-2552). POST .../sessions/{sessionID}/resume, answering the
 * session, which is idle again; the next message relaunches its harness on the same session. Idempotent on the
 * server: one that is already open is answered as it is. The one call the Sessions History list and the project
 * sessions list (IMM-2553) both use, through `SessionsController.resume`.
 */
export async function resumeSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/resume',
		{ params: { path: { projectID, sessionID } }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/resume`, asProblem(error));
	return data;
}

/**
 * Restart a session's harness (IMM-2641). POST .../sessions/{sessionID}/restart, answering the
 * session idle with no harness: it ends a turn in flight, keeps the history and the permission mode, and the
 * next message relaunches the harness with the project's current secrets, instructions and image resources.
 */
export async function restartSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/restart',
		{ params: { path: { projectID, sessionID } }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/restart`, asProblem(error));
	return data;
}

/**
 * Change the model a session runs on (IMM-2716). PUT .../sessions/{sessionID}/model with the provider and model
 * chosen from the project's allowed ones. A session whose harness runs is restarted by the same call, keeping its
 * history and permission mode; otherwise the choice is stored for its next launch. Answers the session.
 */
export async function changeSessionModel(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	choice: { provider_id?: string; model: string; subscription_id?: string },
	opts: { signal?: AbortSignal } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.PUT(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/model',
		{ params: { path: { projectID, sessionID } }, body: choice, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `PUT ${sessionPath(projectID, sessionID)}/model`, asProblem(error));
	return data;
}

/**
 * Change the image a session runs on (IMM-2780). PUT .../sessions/{sessionID}/image with an image the project
 * allows. A session whose harness runs is restarted by the same call, keeping its history and permission mode;
 * otherwise the image is stored for its next launch. Answers the session.
 */
export async function changeSessionImage(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	imageID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<SessionDetail> {
	const { data, error, response } = await client.PUT(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/image',
		{ params: { path: { projectID, sessionID } }, body: { image_id: imageID }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `PUT ${sessionPath(projectID, sessionID)}/image`, asProblem(error));
	return data;
}

/**
 * Advance the caller's read marker of a session to seq (IMM-2538). PUT
 * .../sessions/{sessionID}/read, answering the marker after the
 * write; the server only moves it forward and caps it at the last stored event.
 */
export async function markSessionRead(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	seq: number,
	opts: { signal?: AbortSignal } = {}
): Promise<number> {
	const { data, error, response } = await client.PUT(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/read',
		{ params: { path: { projectID, sessionID } }, body: { seq }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `PUT ${sessionPath(projectID, sessionID)}/read`, asProblem(error));
	return data.seq;
}

/** The response of a cancel turn: the turn being cancelled, who cancelled it and when. */
export type CancelTurnResult = components['schemas']['CancelTurnOutputBody'];

/**
 * Cancel the running turn, keeping the session (IMM-2452). POST
 * .../sessions/{sessionID}/cancel-turn, answered 202: the harness
 * cuts the turn, which completes as failed with failure `cancelled`; what is
 * queued behind it runs next, and the session goes idle once nothing
 * is. `turnID`, when given, must be the running turn, so a repeated press
 * cannot cancel the turn after it. 409 when no turn is running (or turnID is
 * not it), 501 when the harness cannot interrupt a turn; both carry the
 * server's text in the problem body. Also for the Activity bulk menu
 * (IMM-2451), which passes no turnID.
 */
export async function cancelTurn(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	turnID?: string,
	opts: { signal?: AbortSignal } = {}
): Promise<CancelTurnResult> {
	const query = turnID ? { turn_id: turnID } : {};
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/cancel-turn',
		{ params: { path: { projectID, sessionID }, query }, ...(opts.signal ? { signal: opts.signal } : {}) }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/cancel-turn`, asProblem(error));
	return data;
}

/**
 * Dismiss a finished sub-agent from the session's live agent tree
 * (IMM-2625). POST .../sessions/{sessionID}/agents/{agentID}/dismiss.
 * The server holds it for the life of the run, so it stays gone after a
 * reload and on other devices; the stream keeps the agent's events. 404 when
 * the tree no longer holds it (swept or dismissed already), 409 when it cannot
 * be dismissed (not finished, the main agent, or a running agent below it).
 * Needs AgentMessages: Create.
 */
export async function dismissSessionAgent(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	agentID: string
): Promise<void> {
	const { data, error, response } = await client.POST('/api/v1/projects/{projectID}/sessions/{sessionID}/agents/{agentID}/dismiss', {
		params: { path: { projectID, sessionID, agentID } }
	});
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/agents/${agentID}/dismiss`, asProblem(error));
}

/** The response of a compact: the compaction's request id, who asked and when. */
export type CompactResult = components['schemas']['CompactConversationOutputBody'];

/**
 * Compact the session's context now (IMM-2455). POST
 * .../sessions/{sessionID}/compact, answered 202: compaction
 * events with the response's request_id and trigger MANUAL follow, a
 * STARTED then one FINISHED (with error when it failed), and the next read's
 * `context` shows the new fill. Only while the session is idle and its
 * harness runs: 409 when a turn runs, a message is queued or the harness is
 * not running; 501 when the harness cannot compact on request. Both carry
 * the server's text in the problem body. Needs AgentMessages: Create.
 */
export async function compactSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<CompactResult> {
	const { data, error, response } = await client.POST('/api/v1/projects/{projectID}/sessions/{sessionID}/compact', {
		params: { path: { projectID, sessionID } },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/compact`, asProblem(error));
	return data;
}

/**
 * DELETE .../sessions/{sessionID} (IMM-2449): delete the
 * session for good, with its messages and events, stopping it first
 * when it is in flight on the server. 204; 404 when it is already gone; 409
 * while it is in flight on another server (try again shortly); 403 without
 * AgentConversations: Delete.
 */
export async function deleteSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/projects/{projectID}/sessions/{sessionID}', {
		params: { path: { projectID, sessionID } },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${sessionPath(projectID, sessionID)}`, asProblem(error));
}

/**
 * What a bulk delete did: how many matched, deleted, and left in place,
 * the ids it stopped but could not delete (delete each by id), and whether
 * more matched than the limit.
 */
export type DeletedSessions = components['schemas']['DeleteConversationsOutputBody'];

/**
 * DELETE /api/v1/projects/{projectID}/sessions?status=... (IMM-2449):
 * delete the oldest `limit` (at most 100) of the project's sessions in
 * the statuses named. `dryRun` deletes nothing and answers `matched`, for a
 * confirmation; a real delete must send the number it named as `limit`, so
 * a dropped dry run cannot delete 100 and sessions that match after
 * the confirmation are not deleted too. The statuses go comma separated, as
 * the server reads them.
 */
export async function deleteSessions(
	client: ApiClient = createApiClient(),
	projectID: string,
	status: SessionStatusFilter[],
	// A real delete names its limit (the server answers 422 without it); a dry run may leave it out.
	opts: { limit: number; dryRun?: false } | { dryRun: true; limit?: number }
): Promise<DeletedSessions> {
	const query: { status: SessionStatusFilter[]; limit?: number; dry_run?: boolean } = { status };
	if (opts.limit !== undefined) query.limit = opts.limit;
	if (opts.dryRun) query.dry_run = true;
	const { data, error, response } = await client.DELETE('/api/v1/projects/{projectID}/sessions', {
		params: { path: { projectID }, query },
		querySerializer: { array: { style: 'form', explode: false } }
	});
	if (!response.ok || !data)
		throw new ApiError(response.status, `DELETE /api/v1/projects/${projectID}/sessions`, asProblem(error));
	return data;
}

/**
 * POST .../sessions/{sessionID}/permissions/{requestID} (IMM-2011):
 * allow or deny a tool call the session's agent is holding. Needs
 * PermissionPrompts: Answer in the project (403 without it); 409 when the
 * request is no longer pending.
 */
export async function answerPermission(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	requestID: string,
	answer: PermissionAnswer
): Promise<void> {
	const { error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/permissions/{requestID}',
		{ params: { path: { projectID, sessionID, requestID } }, body: answer }
	);
	if (!response.ok)
		throw new ApiError(
			response.status,
			`POST ${sessionPath(projectID, sessionID)}/permissions/${encodeURIComponent(requestID)}`,
			asProblem(error)
		);
}

/**
 * Allow the held call and store a rule for the whole project (IMM-2417).
 * `suggestionID` names one of the request's `always_allow` options; empty is
 * the rule built from the call. Needs PermissionRules: Create (403 without
 * it); 422 when the rule may not be stored; 409 when the request is no longer
 * pending (the rule is stored all the same) or the harness takes no rules.
 */
export async function alwaysAllowPermission(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	requestID: string,
	suggestionID: string
): Promise<ProjectPermissionRule> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/permissions/{requestID}/always-allow',
		{ params: { path: { projectID, sessionID, requestID } }, body: { suggestion_id: suggestionID } }
	);
	if (!response.ok || !data)
		throw new ApiError(
			response.status,
			`POST ${sessionPath(projectID, sessionID)}/permissions/${encodeURIComponent(requestID)}/always-allow`,
			asProblem(error)
		);
	return data.rule;
}

/**
 * A permission mode (IMM-2581, IMM-2579): ask holds every gated call for a person, accept_edits allows a file edit
 * inside the working directory and holds the rest, auto allows each at once.
 */
export type PermissionMode = 'ask' | 'accept_edits' | 'auto';

/** What a mode change did: the mode now, the one before, and how many held prompts it allowed. */
export type PermissionModeChange = { mode: PermissionMode; previous: PermissionMode; allowedPending: number };

/**
 * Set a session's permission mode: PUT .../sessions/{sessionID}/permission-mode (IMM-2581). Needs
 * PermissionRules: Create (403 without it, and a project token has none), and PermissionPrompts: Answer too for auto.
 * Turning auto on allows the prompts the session already holds.
 */
export async function setSessionPermissionMode(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	mode: PermissionMode
): Promise<PermissionModeChange> {
	const { data, error, response } = await client.PUT(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/permission-mode',
		{ params: { path: { projectID, sessionID } }, body: { mode } }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `PUT ${sessionPath(projectID, sessionID)}/permission-mode`, asProblem(error));
	return { mode: data.mode, previous: data.previous_mode, allowedPending: data.allowed_pending };
}

/**
 * Rename a session: PATCH .../sessions/{sessionID} (IMM-2610), answering it with the new title. The
 * title is trimmed by the server and must be 1 to 200 characters with no control character (422 otherwise). 403 for
 * anyone but the person who started it or a Project Manager and above; a project token is refused.
 */
export async function renameSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	title: string
): Promise<Session> {
	const { data, error, response } = await client.PATCH('/api/v1/projects/{projectID}/sessions/{sessionID}', {
		params: { path: { projectID, sessionID } },
		body: { title }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${sessionPath(projectID, sessionID)}`, asProblem(error));
	return data.session;
}

/** Where a default permission mode comes from (IMM-2928): the nearest of the project, its organization and the install, else the built-in Ask. */
export type PermissionDefaultSource = 'project' | 'organization' | 'install' | 'default';

/**
 * A tier's default permission mode and where it comes from (IMM-2928). `mode` is what a new session starts in
 * there, from `source`; `ownMode` is this tier's own setting (null: unset, so it inherits); `inheritedMode` and
 * `inheritedSource` are what `mode` would be if the tier were unset, for the label "Inherit (auto from organization)".
 */
export type PermissionDefault = {
	mode: PermissionMode;
	ownMode: PermissionMode | null;
	source: PermissionDefaultSource;
	inheritedMode: PermissionMode;
	inheritedSource: Exclude<PermissionDefaultSource, 'project'>;
};

type PermissionDefaultBody = {
	mode: PermissionMode;
	own_mode?: string | null;
	source: PermissionDefaultSource;
	inherited_mode: PermissionMode;
	inherited_source: Exclude<PermissionDefaultSource, 'project'>;
};

function permissionDefault(b: PermissionDefaultBody): PermissionDefault {
	const own = b.own_mode;
	return {
		mode: b.mode,
		ownMode: own === 'ask' || own === 'accept_edits' || own === 'auto' ? own : null,
		source: b.source,
		inheritedMode: b.inherited_mode,
		inheritedSource: b.inherited_source
	};
}

/** The mode a new session of the project starts in: GET .../permission-mode (PermissionRules: Read). */
export async function getProjectPermissionMode(client: ApiClient = createApiClient(), projectID: string): Promise<PermissionDefault> {
	const { data, error, response } = await client.GET('/api/v1/projects/{projectID}/permission-mode', { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/permission-mode`, asProblem(error));
	return permissionDefault(data);
}

/**
 * Set the project's default mode: PUT .../permission-mode (PermissionRules: Create, and Answer for auto), or null to
 * clear it so the project inherits: DELETE .../permission-mode (both rights).
 */
export async function setProjectPermissionMode(
	client: ApiClient = createApiClient(),
	projectID: string,
	mode: PermissionMode | null
): Promise<PermissionDefault> {
	if (mode === null) {
		const { data, error, response } = await client.DELETE('/api/v1/projects/{projectID}/permission-mode', { params: { path: { projectID } } });
		if (!response.ok || !data) throw new ApiError(response.status, `DELETE ${projectPath(projectID)}/permission-mode`, asProblem(error));
		return permissionDefault(data);
	}
	const { data, error, response } = await client.PUT('/api/v1/projects/{projectID}/permission-mode', {
		params: { path: { projectID } },
		body: { mode }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${projectPath(projectID)}/permission-mode`, asProblem(error));
	return permissionDefault(data);
}

/** The organization's default mode: GET /api/v1/orgs/{orgID}/permission-mode (OrganizationPermissionRules: Read). */
export async function getOrganizationPermissionMode(client: ApiClient = createApiClient(), ref: string): Promise<PermissionDefault> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/permission-mode', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}/permission-mode`, asProblem(error));
	return permissionDefault(data);
}

/** Set the organization's default mode, or null to inherit the install's: PUT .../permission-mode (OrganizationPermissionRules: Create). */
export async function setOrganizationPermissionMode(
	client: ApiClient = createApiClient(),
	ref: string,
	mode: PermissionMode | null
): Promise<PermissionDefault> {
	const { data, error, response } = await client.PUT('/api/v1/orgs/{orgID}/permission-mode', {
		params: { path: { orgID: ref } },
		body: { mode }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${organizationPath(ref)}/permission-mode`, asProblem(error));
	return permissionDefault(data);
}

/** The install's default mode: GET /api/v1/admin/permission-mode (InstallPermissionRules: Read, the Admin). */
export async function getInstallPermissionMode(client: ApiClient = createApiClient()): Promise<PermissionDefault> {
	const { data, error, response } = await client.GET('/api/v1/admin/permission-mode');
	if (!response.ok || !data) throw new ApiError(response.status, 'GET /api/v1/admin/permission-mode', asProblem(error));
	return permissionDefault(data);
}

/** Set the install's default mode, or null to clear it (the built-in Ask): PUT /api/v1/admin/permission-mode (InstallPermissionRules: Create). */
export async function setInstallPermissionMode(client: ApiClient = createApiClient(), mode: PermissionMode | null): Promise<PermissionDefault> {
	const { data, error, response } = await client.PUT('/api/v1/admin/permission-mode', { body: { mode } });
	if (!response.ok || !data) throw new ApiError(response.status, 'PUT /api/v1/admin/permission-mode', asProblem(error));
	return permissionDefault(data);
}

export const PROJECT_PERMISSION_RULES_PATH = '/api/v1/projects/{projectID}/permission-rules' satisfies keyof paths;
export const PROJECT_PERMISSION_RULE_PATH = '/api/v1/projects/{projectID}/permission-rules/{ruleID}' satisfies keyof paths;

/** A project's always-allow rules, oldest first. GET .../permission-rules */
export async function listProjectPermissionRules(
	client: ApiClient = createApiClient(),
	projectID: string
): Promise<ProjectPermissionRule[]> {
	const { data, error, response } = await client.GET(PROJECT_PERMISSION_RULES_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/permission-rules`, asProblem(error));
	return data.rules;
}

/**
 * Add a rule from project settings (IMM-2900): POST .../permission-rules. `ruleContent` is the pattern in the SDK's
 * form (`domain:www.amazon.com.au`, `npm test:*`), empty for a whole-tool rule. Needs PermissionRules: Create (403
 * without it); 422 when the rule may not be stored (the same gate as Always allow on a prompt, a personal MCP tool
 * included). `undelivered` lists running sessions that did not take the new list.
 */
export async function createProjectPermissionRule(
	client: ApiClient = createApiClient(),
	projectID: string,
	toolName: string,
	ruleContent: string
): Promise<{ rule: ProjectPermissionRule; undelivered: string[] }> {
	const { data, error, response } = await client.POST(PROJECT_PERMISSION_RULES_PATH, {
		params: { path: { projectID } },
		body: { tool_name: toolName, rule_content: ruleContent }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${projectPath(projectID)}/permission-rules`, asProblem(error));
	return { rule: data.rule, undelivered: data.undelivered_conversations };
}

/**
 * Delete a rule: DELETE .../permission-rules/{ruleID}. Running sessions stop honouring it at once;
 * `stopped` lists any whose harness could not be told, which the server stopped instead.
 */
export async function deleteProjectPermissionRule(
	client: ApiClient = createApiClient(),
	projectID: string,
	ruleID: string
): Promise<{ stopped: string[] }> {
	const { data, error, response } = await client.DELETE(PROJECT_PERMISSION_RULE_PATH, { params: { path: { projectID, ruleID } } });
	if (!response.ok || !data)
		throw new ApiError(response.status, `DELETE ${projectPath(projectID)}/permission-rules/${ruleID}`, asProblem(error));
	// stopped_sessions is the session name of stopped_conversations (IMM-2662); an older server sends only the old key.
	return { stopped: data.stopped_sessions ?? data.stopped_conversations };
}

export const ORG_PERMISSION_RULES_PATH = '/api/v1/orgs/{orgID}/permission-rules' satisfies keyof paths;
export const ORG_PERMISSION_RULE_PATH = '/api/v1/orgs/{orgID}/permission-rules/{ruleID}' satisfies keyof paths;
export const INSTALL_PERMISSION_RULES_PATH = '/api/v1/admin/permission-rules' satisfies keyof paths;
export const INSTALL_PERMISSION_RULE_PATH = '/api/v1/admin/permission-rules/{ruleID}' satisfies keyof paths;
export const PROJECT_PERMISSION_RULE_OVERRIDE_PATH = '/api/v1/projects/{projectID}/permission-rules/{ruleID}/override' satisfies keyof paths;

/** An organization's always-allow rules, oldest first (IMM-2908): GET /orgs/{orgID}/permission-rules. OrganizationPermissionRules: Read. */
export async function listOrganizationPermissionRules(client: ApiClient = createApiClient(), orgID: string): Promise<ProjectPermissionRule[]> {
	const { data, error, response } = await client.GET(ORG_PERMISSION_RULES_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET /api/v1/orgs/${orgID}/permission-rules`, asProblem(error));
	return data.rules;
}

/** Add an organization rule: POST. OrganizationPermissionRules: Create; 422 when the rule may not be stored. */
export async function createOrganizationPermissionRule(
	client: ApiClient = createApiClient(),
	orgID: string,
	toolName: string,
	ruleContent: string
): Promise<ProjectPermissionRule> {
	const { data, error, response } = await client.POST(ORG_PERMISSION_RULES_PATH, {
		params: { path: { orgID } },
		body: { tool_name: toolName, rule_content: ruleContent }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST /api/v1/orgs/${orgID}/permission-rules`, asProblem(error));
	return data.rule;
}

/** Delete an organization rule: DELETE. OrganizationPermissionRules: Delete. */
export async function deleteOrganizationPermissionRule(client: ApiClient = createApiClient(), orgID: string, ruleID: string): Promise<void> {
	const { error, response } = await client.DELETE(ORG_PERMISSION_RULE_PATH, { params: { path: { orgID, ruleID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE /api/v1/orgs/${orgID}/permission-rules/${ruleID}`, asProblem(error));
}

/** The installation's always-allow rules, oldest first (IMM-2908): GET /admin/permission-rules. Global Admin. */
export async function listInstallPermissionRules(client: ApiClient = createApiClient()): Promise<ProjectPermissionRule[]> {
	const { data, error, response } = await client.GET(INSTALL_PERMISSION_RULES_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, 'GET /api/v1/admin/permission-rules', asProblem(error));
	return data.rules;
}

/** Add an installation rule: POST /admin/permission-rules. 422 when the rule may not be stored. */
export async function createInstallPermissionRule(
	client: ApiClient = createApiClient(),
	toolName: string,
	ruleContent: string
): Promise<ProjectPermissionRule> {
	const { data, error, response } = await client.POST(INSTALL_PERMISSION_RULES_PATH, {
		body: { tool_name: toolName, rule_content: ruleContent }
	});
	if (!response.ok || !data) throw new ApiError(response.status, 'POST /api/v1/admin/permission-rules', asProblem(error));
	return data.rule;
}

/** Delete an installation rule: DELETE /admin/permission-rules/{ruleID}. */
export async function deleteInstallPermissionRule(client: ApiClient = createApiClient(), ruleID: string): Promise<void> {
	const { error, response } = await client.DELETE(INSTALL_PERMISSION_RULE_PATH, { params: { path: { ruleID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE /api/v1/admin/permission-rules/${ruleID}`, asProblem(error));
}

/**
 * Switch an inherited rule off for a project (IMM-2908): PUT .../permission-rules/{ruleID}/override, or back on with
 * `off` false (DELETE). Needs PermissionRules: Delete in the project (a Project Manager). Answers the rule as the list shows it.
 */
export async function setProjectPermissionRuleOff(
	client: ApiClient = createApiClient(),
	projectID: string,
	ruleID: string,
	off: boolean
): Promise<ProjectPermissionRule> {
	const params = { params: { path: { projectID, ruleID } } };
	const { data, error, response } = off
		? await client.PUT(PROJECT_PERMISSION_RULE_OVERRIDE_PATH, params)
		: await client.DELETE(PROJECT_PERMISSION_RULE_OVERRIDE_PATH, params);
	if (!response.ok || !data)
		throw new ApiError(response.status, `${off ? 'PUT' : 'DELETE'} ${projectPath(projectID)}/permission-rules/${ruleID}/override`, asProblem(error));
	return data.rule;
}

/**
 * Answer the questions a session's agent is holding (IMM-2015): one reply
 * per question, in the order asked. It goes straight to the held question,
 * not through the message queue.
 */
export async function answerQuestion(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	requestID: string,
	answers: QuestionReply[]
): Promise<void> {
	const { error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/questions/{requestID}',
		{ params: { path: { projectID, sessionID, requestID } }, body: { answers } }
	);
	if (!response.ok)
		throw new ApiError(
			response.status,
			`POST ${sessionPath(projectID, sessionID)}/questions/${encodeURIComponent(requestID)}`,
			asProblem(error)
		);
}

// ---- A project's tokens (IMM-2150) ----
//
// The credentials a non-browser client sends as Authorization: Bearer
// (docs/project-tokens.md). Managed by the project's admins (Projects: Patch
// in the project, the same permission as its settings). The secret is in the
// create's answer only; the list never carries it.

/** One project token as the list shows it: never its secret. */
export type ProjectToken = components['schemas']['ProjectToken'];

/** The request of POST .../projects/{projectID}/tokens. */
export type CreateProjectTokenInput = components['schemas']['CreateProjectTokenInputBody'];

/** The create's answer: the token and its secret, shown this once. */
export type ProjectTokenCreated = components['schemas']['ProjectTokenCreatedOutputBody'];

/** One permission a custom token may hold, "Resource: Verb": the server's own enum, so a change there is a type error here. */
export type ProjectTokenPermission = NonNullable<CreateProjectTokenInput['permissions']>[number];

/**
 * The permissions a custom token can be given, grouped for the grid, in the
 * order the server's enum lists them (IMM-2468). Secrets, egress, role
 * bindings and the project's own settings are not here: a token can never
 * hold them. The server's ceiling (what the creator holds) still decides.
 */
export const PROJECT_TOKEN_GRID = [
	{
		resource: 'AgentConversations',
		label: 'Sessions',
		verbs: [
			{ verb: 'Read', label: 'Read' },
			{ verb: 'ReadOwn', label: 'Read own' },
			{ verb: 'Create', label: 'Create' },
			{ verb: 'Patch', label: 'Rename' },
			{ verb: 'Delete', label: 'Delete' }
		]
	},
	{
		resource: 'AgentMessages',
		label: 'Messages',
		verbs: [
			{ verb: 'Read', label: 'Read' },
			{ verb: 'ReadOwn', label: 'Read own' },
			{ verb: 'Create', label: 'Send' },
			{ verb: 'CreateOwn', label: 'Send own' },
			{ verb: 'Patch', label: 'Edit' }
		]
	},
	{
		resource: 'Requests',
		label: 'Requests',
		verbs: [
			{ verb: 'Read', label: 'Read' },
			{ verb: 'ReadOwn', label: 'Read own' },
			{ verb: 'Patch', label: 'Answer' },
			{ verb: 'PatchOwn', label: 'Answer own' }
		]
	},
	{
		resource: 'ProjectFiles',
		label: 'Project files',
		verbs: [
			{ verb: 'Read', label: 'Read' },
			{ verb: 'Create', label: 'Create' },
			{ verb: 'Patch', label: 'Replace or move' },
			{ verb: 'Delete', label: 'Delete' }
		]
	}
] as const;

/** "Resource: Verb", the form the server stores and checks. */
export function tokenPermissionKey(resource: string, verb: string): ProjectTokenPermission {
	return `${resource}: ${verb}` as ProjectTokenPermission;
}

/**
 * The roles a token can hold, the default first, each with one line on what it
 * reaches and the permissions it fills into the grid as a preset. The server
 * decides a role-token from roles/roles.go, not from this list: a preset
 * sent as its role keeps following the role.
 */
export const PROJECT_TOKEN_ROLES = [
	{
		role: 'Agent Client',
		help: 'Starts sessions and reaches only the ones it started.',
		permissions: [
			'AgentConversations: Create',
			'AgentConversations: ReadOwn',
			'AgentMessages: CreateOwn',
			'AgentMessages: ReadOwn',
			'Requests: ReadOwn',
			'Requests: PatchOwn'
		]
	},
	{
		role: 'Project Agent Client',
		help: 'Starts sessions and reaches every session of the project.',
		permissions: ['AgentConversations: Create', 'AgentConversations: Read', 'AgentMessages: Create', 'AgentMessages: Read']
	},
	{
		role: 'Project Files Writer',
		help: 'Reads, creates and replaces the project\'s files only, for the import tool. No sessions.',
		permissions: ['ProjectFiles: Read', 'ProjectFiles: Create', 'ProjectFiles: Patch']
	}
] as const satisfies readonly { role: Exclude<ProjectToken['role'], 'Custom'>; help: string; permissions: readonly ProjectTokenPermission[] }[];

export const PROJECT_TOKENS_PATH = '/api/v1/projects/{projectID}/tokens' satisfies keyof paths;
export const PROJECT_TOKEN_PATH = '/api/v1/projects/{projectID}/tokens/{tokenID}' satisfies keyof paths;
export const PROJECT_TOKEN_ROTATE_PATH = '/api/v1/projects/{projectID}/tokens/{tokenID}/rotate' satisfies keyof paths;

/** The concrete path of a project's tokens. */
export function projectTokensPath(projectID: string): string {
	return `${projectPath(projectID)}/tokens`;
}

/** A project's tokens, newest first, revoked and expired ones included. GET .../tokens */
export async function listProjectTokens(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectToken[]> {
	const { data, error, response } = await client.GET(PROJECT_TOKENS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectTokensPath(projectID)}`, asProblem(error));
	return data.tokens;
}

/** Create a token: POST .../tokens, answered 201 with the secret, once. A taken name is a 409 ApiError. */
export async function createProjectToken(
	client: ApiClient = createApiClient(),
	projectID: string,
	input: CreateProjectTokenInput
): Promise<ProjectTokenCreated> {
	const { data, error, response } = await client.POST(PROJECT_TOKENS_PATH, { params: { path: { projectID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${projectTokensPath(projectID)}`, asProblem(error));
	return data;
}

/** Revoke a token: DELETE .../tokens/{tokenID}, answered 204, also for one already revoked. */
export async function revokeProjectToken(
	client: ApiClient = createApiClient(),
	projectID: string,
	tokenID: string
): Promise<void> {
	const { error, response } = await client.DELETE(PROJECT_TOKEN_PATH, { params: { path: { projectID, tokenID } } });
	if (!response.ok)
		throw new ApiError(response.status, `DELETE ${projectTokensPath(projectID)}/${tokenID}`, asProblem(error));
}

// ---- Organization and install tokens (IMM-2843, epic IMM-2836) ----
//
// The same shape as a project token, one scope up. An organization token
// reaches every project of its organization (managed with Organizations:
// Patch there); an install token holds a chosen set of the six operator
// reads and must expire (managed with InstallTokens, the Admin only). The
// secret is in the create's answer only, as for a project token.

/** One organization token as the list shows it: never its secret. */
export type OrganizationToken = components['schemas']['OrganizationToken'];
export type CreateOrganizationTokenInput = components['schemas']['CreateOrganizationTokenInputBody'];
export type OrganizationTokenCreated = components['schemas']['OrganizationTokenCreatedOutputBody'];
/** One permission a custom organization token may hold: the project grid plus Projects: Read and Create. */
export type OrganizationTokenPermission = NonNullable<CreateOrganizationTokenInput['permissions']>[number];

/** One install token as the list shows it: never its secret. */
export type InstallToken = components['schemas']['InstallToken'];
export type CreateInstallTokenInput = components['schemas']['CreateInstallTokenInputBody'];
export type InstallTokenCreated = components['schemas']['InstallTokenCreatedOutputBody'];
/** One operator read an install token may hold. */
export type InstallTokenPermission = NonNullable<CreateInstallTokenInput['permissions']>[number];

/** The Projects group a custom organization token's grid adds to the project grid. Create is for a custom token only (decision 3). */
export const ORGANIZATION_TOKEN_PROJECTS_GROUP = {
	resource: 'Projects',
	label: 'Projects',
	verbs: [
		{ verb: 'Read', label: 'Read' },
		{ verb: 'Create', label: 'Create projects' }
	]
} as const;

/** The six operator reads an install token can hold, and nothing else (decision 1: no session or file content). */
export const INSTALL_TOKEN_PERMISSIONS = [
	{ key: 'Organizations: Read', label: 'Organizations' },
	{ key: 'ActivityCounts: Read', label: 'Activity counts' },
	{ key: 'Users: Read', label: 'Users' },
	{ key: 'InstallProviders: Read', label: 'Install providers' },
	{ key: 'InstallMCPServers: Read', label: 'Install MCP servers' },
	{ key: 'HarnessImages: Read', label: 'Harness images' }
] as const satisfies readonly { key: InstallTokenPermission; label: string }[];

/** The UI's default expiry for an organization token and for an install token, in days. */
export const ORGANIZATION_TOKEN_DEFAULT_DAYS = 90;
export const INSTALL_TOKEN_DEFAULT_DAYS = 90;
/** The longest an install token may live (the server's 422 bound). */
export const INSTALL_TOKEN_MAX_DAYS = 365;

/** Whether /me lets the caller manage an organization's tokens: Organizations: Patch there. The API decides. */
export function canManageOrganizationTokens(me: Me | null, organizationID: string): boolean {
	return organizationAccess(me).canRename(organizationID);
}

/** Whether /me lets the caller manage install tokens: InstallTokens is held by the Admin only. The API decides. */
export function canManageInstallTokens(me: Me | null): boolean {
	return isGlobalAdmin(me);
}

export const ORGANIZATION_TOKENS_PATH = '/api/v1/orgs/{orgID}/tokens' satisfies keyof paths;
export const ORGANIZATION_TOKEN_PATH = '/api/v1/orgs/{orgID}/tokens/{tokenID}' satisfies keyof paths;
export const INSTALL_TOKENS_PATH = '/api/v1/admin/tokens' satisfies keyof paths;
export const INSTALL_TOKEN_PATH = '/api/v1/admin/tokens/{tokenID}' satisfies keyof paths;
export const ORGANIZATION_TOKEN_ROTATE_PATH = '/api/v1/orgs/{orgID}/tokens/{tokenID}/rotate' satisfies keyof paths;
export const INSTALL_TOKEN_ROTATE_PATH = '/api/v1/admin/tokens/{tokenID}/rotate' satisfies keyof paths;

/** An organization's tokens, newest first, revoked and expired ones included. GET /orgs/{orgID}/tokens */
export async function listOrganizationTokens(client: ApiClient = createApiClient(), orgID: string): Promise<OrganizationToken[]> {
	const { data, error, response } = await client.GET(ORGANIZATION_TOKENS_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET /api/v1/orgs/${orgID}/tokens`, asProblem(error));
	return data.tokens;
}

/** Create an organization token: answered 201 with the secret, once. A taken name is a 409 ApiError. */
export async function createOrganizationToken(
	client: ApiClient = createApiClient(),
	orgID: string,
	input: CreateOrganizationTokenInput
): Promise<OrganizationTokenCreated> {
	const { data, error, response } = await client.POST(ORGANIZATION_TOKENS_PATH, { params: { path: { orgID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST /api/v1/orgs/${orgID}/tokens`, asProblem(error));
	return data;
}

/** Revoke an organization token: answered 204, also for one already revoked. */
export async function revokeOrganizationToken(client: ApiClient = createApiClient(), orgID: string, tokenID: string): Promise<void> {
	const { error, response } = await client.DELETE(ORGANIZATION_TOKEN_PATH, { params: { path: { orgID, tokenID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE /api/v1/orgs/${orgID}/tokens/${tokenID}`, asProblem(error));
}

/** The install's tokens, newest first, revoked and expired ones included. GET /admin/tokens */
export async function listInstallTokens(client: ApiClient = createApiClient()): Promise<InstallToken[]> {
	const { data, error, response } = await client.GET(INSTALL_TOKENS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${INSTALL_TOKENS_PATH}`, asProblem(error));
	return data.tokens;
}

/** Create an install token: answered 201 with the secret, once. expires_at is required. */
export async function createInstallToken(client: ApiClient = createApiClient(), input: CreateInstallTokenInput): Promise<InstallTokenCreated> {
	const { data, error, response } = await client.POST(INSTALL_TOKENS_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${INSTALL_TOKENS_PATH}`, asProblem(error));
	return data;
}

/** Revoke an install token: answered 204, also for one already revoked. */
export async function revokeInstallToken(client: ApiClient = createApiClient(), tokenID: string): Promise<void> {
	const { error, response } = await client.DELETE(INSTALL_TOKEN_PATH, { params: { path: { tokenID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE /api/v1/admin/tokens/${tokenID}`, asProblem(error));
}

// ---- Project secrets (IMM-2461) ----
//
// Write-only: a value goes up with setProjectSecret and never comes back.
// Nothing here keeps a value, and no error carries one (ApiError holds the
// method, the path and the server's problem, which never quotes a value).

export type ProjectSecret = components['schemas']['ProjectSecret'];
export type ProjectAuditEvent = components['schemas']['ProjectAuditEvent'];

export const PROJECT_SECRETS_PATH = '/api/v1/projects/{projectID}/secrets' satisfies keyof paths;
export const PROJECT_SECRET_PATH = '/api/v1/projects/{projectID}/secrets/{name}' satisfies keyof paths;
export const PROJECT_AUDIT_EVENTS_PATH = '/api/v1/projects/{projectID}/audit-events' satisfies keyof paths;

/** A project's secrets by name, never a value. GET .../secrets (Projects: Read). */
export async function listProjectSecrets(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectSecret[]> {
	const { data, error, response } = await client.GET(PROJECT_SECRETS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/secrets`, asProblem(error));
	return data.secrets;
}

/**
 * Set or replace a secret: PUT .../secrets/{name}. Secrets: Create for a new
 * name, Secrets: Patch as well to replace one (403 without it); 422 for a
 * reserved or malformed name, a value the rules refuse, or a 51st secret.
 * The answer carries the name only.
 */
export async function setProjectSecret(
	client: ApiClient = createApiClient(),
	projectID: string,
	name: string,
	value: string
): Promise<{ secret: ProjectSecret; created: boolean }> {
	const { data, error, response } = await client.PUT(PROJECT_SECRET_PATH, {
		params: { path: { projectID, name } },
		body: { value }
	});
	if (!response.ok || !data)
		throw new ApiError(response.status, `PUT ${projectPath(projectID)}/secrets/${encodeURIComponent(name)}`, asProblem(error));
	return { secret: data.secret, created: data.created };
}

/** Delete a secret: DELETE .../secrets/{name} (Secrets: Delete). 404 when it is already gone. */
export async function deleteProjectSecret(client: ApiClient = createApiClient(), projectID: string, name: string): Promise<void> {
	const { error, response } = await client.DELETE(PROJECT_SECRET_PATH, { params: { path: { projectID, name } } });
	if (!response.ok)
		throw new ApiError(response.status, `DELETE ${projectPath(projectID)}/secrets/${encodeURIComponent(name)}`, asProblem(error));
}

/** The changes to a project's secrets, newest first. GET .../audit-events?kind=secret (Projects: Read). */
export async function listProjectSecretAudit(
	client: ApiClient = createApiClient(),
	projectID: string
): Promise<ProjectAuditEvent[]> {
	const { data, error, response } = await client.GET(PROJECT_AUDIT_EVENTS_PATH, {
		params: { path: { projectID }, query: { kind: 'secret' } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/audit-events`, asProblem(error));
	return data.events;
}

// ---- Project egress allow-list (IMM-2465, ADR 0002) ----

export type ProjectEgressEntry = components['schemas']['ProjectEgressEntry'];
export type AddProjectEgressInput = components['schemas']['AddProjectEgressInputBody'];
export type DiscoveredNamespace = components['schemas']['DiscoveredNamespace'];
export type DiscoveredService = components['schemas']['DiscoveredService'];
export type DiscoveredPort = components['schemas']['DiscoveredPort'];

export const PROJECT_EGRESS_PATH = '/api/v1/projects/{projectID}/egress' satisfies keyof paths;
export const PROJECT_EGRESS_DISCOVERED_PATH = '/api/v1/projects/{projectID}/egress/discovered' satisfies keyof paths;
export const PROJECT_EGRESS_ENTRY_PATH = '/api/v1/projects/{projectID}/egress/{entryID}' satisfies keyof paths;

/** The project's allow-list. GET .../egress (ProjectEgress: Read, every member). */
export async function listProjectEgress(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectEgressEntry[]> {
	const { data, error, response } = await client.GET(PROJECT_EGRESS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/egress`, asProblem(error));
	return data.entries;
}

/** Add an entry: POST .../egress (ProjectEgress: Create). 422 with the reason, 409 for a duplicate, 503 while discovery is off or syncing. */
export async function addProjectEgress(
	client: ApiClient = createApiClient(),
	projectID: string,
	input: AddProjectEgressInput
): Promise<ProjectEgressEntry> {
	const { data, error, response } = await client.POST(PROJECT_EGRESS_PATH, { params: { path: { projectID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${projectPath(projectID)}/egress`, asProblem(error));
	return data.entry;
}

/** Remove an entry: DELETE .../egress/{entryID} (ProjectEgress: Delete). 404 when it is already gone. */
export async function deleteProjectEgress(client: ApiClient = createApiClient(), projectID: string, entryID: string): Promise<void> {
	const { error, response } = await client.DELETE(PROJECT_EGRESS_ENTRY_PATH, { params: { path: { projectID, entryID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${projectPath(projectID)}/egress/${encodeURIComponent(entryID)}`, asProblem(error));
}

/** What the picker offers: GET .../egress/discovered (ProjectEgress: Create). 503 while discovery is off or still reading the cluster. */
export async function listDiscoveredEgress(client: ApiClient = createApiClient(), projectID: string): Promise<DiscoveredNamespace[]> {
	const { data, error, response } = await client.GET(PROJECT_EGRESS_DISCOVERED_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/egress/discovered`, asProblem(error));
	return data.namespaces;
}

// ---- Floor grants (IMM-2914, IMM-2915): the global Admin's protected namespaces ----

export type FloorNamespace = components['schemas']['FloorNamespaceView'];
export type AddEgressGrantInput = components['schemas']['AddEgressGrantInputBody'];

export type AdminProject = components['schemas']['AdminProjectView'];

export const ADMIN_PROJECTS_PATH = '/api/v1/admin/projects' satisfies keyof paths;
export const ADMIN_EGRESS_FLOOR_PATH = '/api/v1/admin/egress/floor' satisfies keyof paths;
export const ADMIN_PROJECT_EGRESS_GRANTS_PATH = '/api/v1/admin/projects/{targetProjectID}/egress-grants' satisfies keyof paths;
export const ADMIN_PROJECT_EGRESS_GRANT_PATH = '/api/v1/admin/projects/{targetProjectID}/egress-grants/{entryID}' satisfies keyof paths;

/** Every project of every organization, by organization name then project name (IMM-2930): GET /admin/projects, global Admin only. */
export async function listAdminProjects(client: ApiClient = createApiClient()): Promise<AdminProject[]> {
	const { data, error, response } = await client.GET(ADMIN_PROJECTS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, 'GET /api/v1/admin/projects', asProblem(error));
	return data.projects;
}

// ---- The Admin's directory (IMM-2931): read-only, metadata only, paged ----

export const ADMIN_DIRECTORY_ORGANIZATIONS_PATH = '/api/v1/admin/directory/organizations' satisfies keyof paths;
export const ADMIN_DIRECTORY_PROJECTS_PATH = '/api/v1/admin/directory/projects' satisfies keyof paths;
export const ADMIN_DIRECTORY_SESSIONS_PATH = '/api/v1/admin/directory/sessions' satisfies keyof paths;

/** One organization of the directory: counts and metadata only. */
export type DirectoryOrganization = components['schemas']['DirectoryOrganization'];
/** One project of the directory. */
export type DirectoryProject = components['schemas']['DirectoryProject'];
/** One session of the directory: its name and state, never what was said in it. */
export type DirectorySession = components['schemas']['DirectorySession'];
/** One person's role in an organization or a project. */
export type DirectoryMember = components['schemas']['DirectoryMember'];
/** One person in a session. */
export type DirectoryParticipant = components['schemas']['DirectoryParticipant'];

/** One page of a directory list: the rows, and the cursor for the next page when there is one. */
export type DirectoryPage<T> = { rows: T[]; nextCursor: string | null };

/** The filters of the sessions list. */
export type DirectorySessionFilter = { organizationId?: string; projectId?: string; state?: DirectorySession['state'] };

/** One page of organizations by slug: GET /admin/directory/organizations (global Admin only). */
export async function listDirectoryOrganizations(client: ApiClient = createApiClient(), cursor?: string): Promise<DirectoryPage<DirectoryOrganization>> {
	const { data, error, response } = await client.GET(ADMIN_DIRECTORY_ORGANIZATIONS_PATH, { params: { query: { cursor } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_DIRECTORY_ORGANIZATIONS_PATH}`, asProblem(error));
	return { rows: data.organizations, nextCursor: data.nextCursor ?? null };
}

/** One page of projects: GET /admin/directory/projects, optionally of one organization. */
export async function listDirectoryProjects(
	client: ApiClient = createApiClient(),
	cursor?: string,
	organizationId?: string
): Promise<DirectoryPage<DirectoryProject>> {
	const { data, error, response } = await client.GET(ADMIN_DIRECTORY_PROJECTS_PATH, { params: { query: { cursor, organizationId } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_DIRECTORY_PROJECTS_PATH}`, asProblem(error));
	return { rows: data.projects, nextCursor: data.nextCursor ?? null };
}

/** One page of sessions, newest activity first: GET /admin/directory/sessions, optionally filtered. */
export async function listDirectorySessions(
	client: ApiClient = createApiClient(),
	cursor?: string,
	filter: DirectorySessionFilter = {}
): Promise<DirectoryPage<DirectorySession>> {
	const { data, error, response } = await client.GET(ADMIN_DIRECTORY_SESSIONS_PATH, { params: { query: { cursor, ...filter } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_DIRECTORY_SESSIONS_PATH}`, asProblem(error));
	return { rows: data.sessions, nextCursor: data.nextCursor ?? null };
}

/** One page of the people who hold a role in an organization: GET /admin/directory/organizations/{id}/members. */
export async function listDirectoryOrganizationMembers(client: ApiClient = createApiClient(), id: string, cursor?: string): Promise<DirectoryPage<DirectoryMember>> {
	const { data, error, response } = await client.GET('/api/v1/admin/directory/organizations/{targetOrganizationID}/members', {
		params: { path: { targetOrganizationID: id }, query: { cursor } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_DIRECTORY_ORGANIZATIONS_PATH}/${id}/members`, asProblem(error));
	return { rows: data.members, nextCursor: data.nextCursor ?? null };
}

/** One page of the people who hold a role in a project: GET /admin/directory/projects/{id}/members. */
export async function listDirectoryProjectMembers(client: ApiClient = createApiClient(), id: string, cursor?: string): Promise<DirectoryPage<DirectoryMember>> {
	const { data, error, response } = await client.GET('/api/v1/admin/directory/projects/{targetProjectID}/members', {
		params: { path: { targetProjectID: id }, query: { cursor } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_DIRECTORY_PROJECTS_PATH}/${id}/members`, asProblem(error));
	return { rows: data.members, nextCursor: data.nextCursor ?? null };
}

/** One page of the people in a session: GET /admin/directory/sessions/{id}/participants. */
export async function listDirectorySessionParticipants(client: ApiClient = createApiClient(), id: string, cursor?: string): Promise<DirectoryPage<DirectoryParticipant>> {
	const { data, error, response } = await client.GET('/api/v1/admin/directory/sessions/{targetSessionID}/participants', {
		params: { path: { targetSessionID: id }, query: { cursor } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_DIRECTORY_SESSIONS_PATH}/${id}/participants`, asProblem(error));
	return { rows: data.participants, nextCursor: data.nextCursor ?? null };
}

/** The protected floor namespaces, core included (marked). GET /admin/egress/floor, global Admin only. 503 while discovery is off. */
export async function listEgressFloor(client: ApiClient = createApiClient()): Promise<FloorNamespace[]> {
	const { data, error, response } = await client.GET(ADMIN_EGRESS_FLOOR_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, 'GET /api/v1/admin/egress/floor', asProblem(error));
	return data.namespaces;
}

/** A project's floor grants only: GET /admin/projects/{targetProjectID}/egress-grants, global Admin only. 404 for an unknown project, 422 for a malformed id. */
export async function listEgressGrants(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectEgressEntry[]> {
	const { data, error, response } = await client.GET(ADMIN_PROJECT_EGRESS_GRANTS_PATH, { params: { path: { targetProjectID: projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET /api/v1/admin/projects/${projectID}/egress-grants`, asProblem(error));
	return data.entries;
}

/** Grant a project a floor namespace or Service: POST .../egress-grants. 422 with the reason (core, not_floor, unselectable), 409 for a repeat. */
export async function addEgressGrant(client: ApiClient = createApiClient(), projectID: string, input: AddEgressGrantInput): Promise<ProjectEgressEntry> {
	const { data, error, response } = await client.POST(ADMIN_PROJECT_EGRESS_GRANTS_PATH, { params: { path: { targetProjectID: projectID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST /api/v1/admin/projects/${projectID}/egress-grants`, asProblem(error));
	return data.entry;
}

/** Revoke a floor grant: DELETE .../egress-grants/{entryID}. 404 when it is already gone. */
export async function deleteEgressGrant(client: ApiClient = createApiClient(), projectID: string, entryID: string): Promise<void> {
	const { error, response } = await client.DELETE(ADMIN_PROJECT_EGRESS_GRANT_PATH, { params: { path: { targetProjectID: projectID, entryID } } });
	if (!response.ok)
		throw new ApiError(response.status, `DELETE /api/v1/admin/projects/${projectID}/egress-grants/${encodeURIComponent(entryID)}`, asProblem(error));
}

// ---- Project internet egress (IMM-2486, ADR 0002 section 10) ----

export type ProjectInternetEgress = components['schemas']['ProjectInternetEgress'];

export const PROJECT_INTERNET_EGRESS_PATH = '/api/v1/projects/{projectID}/egress/internet' satisfies keyof paths;

/** Whether the project may reach public addresses on TCP 80 and 443. GET .../egress/internet (ProjectEgress: Read, every member). */
export async function getProjectInternetEgress(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectInternetEgress> {
	const { data, error, response } = await client.GET(PROJECT_INTERNET_EGRESS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/egress/internet`, asProblem(error));
	return data;
}

/** Turn it on (POST, ProjectEgress: Create) or off (DELETE, ProjectEgress: Delete); either is a no-op when already so. */
export async function setProjectInternetEgress(
	client: ApiClient = createApiClient(),
	projectID: string,
	enabled: boolean
): Promise<ProjectInternetEgress> {
	const params = { params: { path: { projectID } } };
	const { data, error, response } = enabled
		? await client.POST(PROJECT_INTERNET_EGRESS_PATH, params)
		: await client.DELETE(PROJECT_INTERNET_EGRESS_PATH, params);
	if (!response.ok || !data)
		throw new ApiError(response.status, `${enabled ? 'POST' : 'DELETE'} ${projectPath(projectID)}/egress/internet`, asProblem(error));
	return data;
}

// ---- A project's Kubernetes API subject (IMM-2763, ADR 0002 section 12) ----

export type ProjectKubeAccess = components['schemas']['ProjectKubeAccess'];

export const PROJECT_KUBE_ACCESS_PATH = '/api/v1/projects/{projectID}/kube-access' satisfies keyof paths;

/** The RBAC subject of the project's sessions, to bind roles to. GET .../kube-access (ProjectEgress: Read, every member). */
export async function getProjectKubeAccess(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectKubeAccess> {
	const { data, error, response } = await client.GET(PROJECT_KUBE_ACCESS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/kube-access`, asProblem(error));
	return data;
}

export type ProjectKubernetes = components['schemas']['ProjectKubernetes'];
export type KubeGrant = components['schemas']['KubeGrant'];

export const PROJECT_KUBERNETES_PATH = '/api/v1/projects/{projectID}/kubernetes' satisfies keyof paths;

/** The project's subject and the bindings that give it roles (IMM-2964). GET .../kubernetes (ProjectEgress: Read, every member). */
export async function getProjectKubernetes(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectKubernetes> {
	const { data, error, response } = await client.GET(PROJECT_KUBERNETES_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/kubernetes`, asProblem(error));
	return data;
}

// ---- A project's agent instructions (IMM-2566) ----

export type ProjectInstructions = components['schemas']['ProjectInstructions'];

/** The most a project's instructions may be, in bytes of UTF-8 (server maxInstructionsBytes). */
export const PROJECT_INSTRUCTIONS_MAX_BYTES = 32768;

export const PROJECT_INSTRUCTIONS_PATH = '/api/v1/projects/{projectID}/instructions' satisfies keyof paths;

/** The text every new session's agent gets. GET .../instructions (Projects: Read). */
export async function getProjectInstructions(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectInstructions> {
	const { data, error, response } = await client.GET(PROJECT_INSTRUCTIONS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/instructions`, asProblem(error));
	return data;
}

/** Replace the text; empty clears it. PUT .../instructions (Projects: Patch). It applies from each session's next launch. */
export async function setProjectInstructions(
	client: ApiClient = createApiClient(),
	projectID: string,
	body: string
): Promise<ProjectInstructions> {
	const { data, error, response } = await client.PUT(PROJECT_INSTRUCTIONS_PATH, { params: { path: { projectID } }, body: { body } });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${projectPath(projectID)}/instructions`, asProblem(error));
	return data;
}

// ---- An organization's agent instructions (IMM-2567) ----

export const ORGANIZATION_INSTRUCTIONS_PATH = '/api/v1/orgs/{orgID}/instructions' satisfies keyof paths;

/** The text every new session's agent in the organization gets first. GET .../instructions (Organizations: Read). */
export async function getOrganizationInstructions(client: ApiClient = createApiClient(), orgID: string): Promise<ProjectInstructions> {
	const { data, error, response } = await client.GET(ORGANIZATION_INSTRUCTIONS_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET /api/v1/orgs/${encodeURIComponent(orgID)}/instructions`, asProblem(error));
	return data;
}

/** Replace the text; empty clears it. PUT .../instructions (Organizations: Patch). It applies from each session's next launch. */
export async function setOrganizationInstructions(
	client: ApiClient = createApiClient(),
	orgID: string,
	body: string
): Promise<ProjectInstructions> {
	const { data, error, response } = await client.PUT(ORGANIZATION_INSTRUCTIONS_PATH, { params: { path: { orgID } }, body: { body } });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT /api/v1/orgs/${encodeURIComponent(orgID)}/instructions`, asProblem(error));
	return data;
}

// ---- The signed-in user's settings (IMM-2014) ----
//
// Stored on the server so they follow the user across devices; never kept in
// browser storage. Only the signed-in user reads or changes their own, and a
// project token is refused. The display filters say which content types the
// session log shows (IMM-2013 applies them).

/** The signed-in user's settings, as GET and PATCH /api/v1/me/settings answer them. */
export type UserSettings = components['schemas']['UserSettings'];

/** Which content types the session log shows: true shows the type. */
export type DisplaySettings = components['schemas']['DisplaySettings'];

/** The request of PATCH /api/v1/me/settings: fields left out are kept. */
export type PatchUserSettingsInput = components['schemas']['PatchUserSettingsInputBody'];

export const ME_SETTINGS_PATH = '/api/v1/me/settings' satisfies keyof paths;

/** The signed-in user's settings: the defaults (every type shown) if never patched. */
export async function getMySettings(client: ApiClient = createApiClient()): Promise<UserSettings> {
	const { data, error, response } = await client.GET(ME_SETTINGS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ME_SETTINGS_PATH}`, asProblem(error));
	return data;
}

/** Change the signed-in user's settings, keeping every field left out, and answer them as stored. */
export async function patchMySettings(
	client: ApiClient = createApiClient(),
	input: PatchUserSettingsInput
): Promise<UserSettings> {
	const { data, error, response } = await client.PATCH(ME_SETTINGS_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${ME_SETTINGS_PATH}`, asProblem(error));
	return data;
}

// ---- Activity (IMM-2153, IMM-2154) ----
//
// The admin Activity dashboard's listing: every project's sessions with the
// state the dashboard shows (docs/activity.md).

/** One session in GET /api/v1/activity. */
export type ActivitySession = components['schemas']['ActivitySession'];
export type SessionPullRequest = components['schemas']['SessionPullRequest'];

/** One agent below a session's root in its live view. */
export type ActivitySubAgent = components['schemas']['ActivitySubAgent'];

/** A stored status the listing filters on. */
export type ActivityStatus = NonNullable<NonNullable<paths['/api/v1/activity']['get']['parameters']['query']>['status']>[number];

/** The listing's filters. Every one is optional; status defaults to running,queued,idle on the server. */
export type ActivityQuery = {
	status?: ActivityStatus[];
	organization_id?: string;
	project_id?: string;
	/** Only this session: the full view's row (IMM-2187). */
	session_id?: string;
	model?: string;
	updated_since?: string;
	/** IMM-2603: only the sessions the caller started or joined (docs/participants.md). */
	mine?: boolean;
	/** IMM-2618: 'false' leaves out failed and interrupted sessions a person moved to History; 'true' lists only those. */
	dismissed?: 'true' | 'false';
	/** IMM-2947: ask for the per-state counts under the filters above (getActivityCounts reads them). */
	counts?: boolean;
	limit?: number;
	offset?: number;
};

export const ACTIVITY_PATH = '/api/v1/activity' satisfies keyof paths;

/**
 * The roles that carry AgentConversations: Read: Contributor and every role
 * inheriting it. GET /api/v1/activity lists the sessions of the projects where
 * a binding grants it, in any domain (docs/activity.md, db/rbac.go), so this
 * list says which roles put sessions on the page, not who may open it: see
 * canReadActivity. Checked against role-permissions.json.
 */
export const ACTIVITY_READ_ROLES = [
	'Contributor',
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * Whether /me says the caller may open the Activity page, for showing its menu
 * item: anyone with a role binding, in any domain, since the route needs only a
 * signed-in user and lists what the caller reads (a member whose roles read no
 * sessions sees an empty page, and the Admin, bound globally, is always
 * a member). The API still decides the rows.
 */
export function canReadActivity(me: Me | null): boolean {
	return (me?.roles.length ?? 0) > 0;
}

// ---- The request queue (IMM-2024) ----

/** The request queue route: the messages queued or in progress, per provider. */
export const REQUESTS_PATH = '/api/v1/requests' satisfies keyof paths;

/** One request in the queue, and the filters the listing takes. */
type WireRequestItem = components['schemas']['RequestItem'];
/**
 * `session_id` is read from the server's `session_id`, else from its older `conversation_id` (IMM-2662: the old key
 * stays on the wire until the /conversations aliases go, IMM-2666), by `listRequests`.
 */
export type RequestItem = Omit<WireRequestItem, 'conversation_id' | 'session_id'> & { session_id: string; conversation_id?: string };
/** The listing, and whether it reached the server's row cap (more exist than are shown). */
export type RequestsListing = { requests: RequestItem[]; truncated: boolean };
export type RequestsQuery = { project_id?: string; provider_id?: string; session_id?: string };

/**
 * The request queue (docs/request-queue.md): requests grouped by provider,
 * each provider's in queue order. `signal` aborts the request (a poll that a
 * newer one replaces).
 */
export async function listRequests(
	client: ApiClient = createApiClient(),
	query: RequestsQuery = {},
	opts: { signal?: AbortSignal } = {}
): Promise<RequestsListing> {
	const { data, error, response } = await client.GET(REQUESTS_PATH, {
		params: { query },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${REQUESTS_PATH}`, asProblem(error));
	return {
		requests: data.requests.map((r) => ({ ...r, session_id: r.session_id ?? r.conversation_id })),
		truncated: data.truncated === true
	};
}

/**
 * Put a queued request at the top of its session's queue (IMM-2025).
 * POST .../sessions/{sessionID}/messages/{n}/process-next answers
 * the message as it is now; 404 and 409 carry the server's reason in the
 * problem body (`problemText` of `ApiError.problem`).
 */
export async function processNextRequest(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	n: number
): Promise<SessionMessage> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/process-next',
		{ params: { path: { projectID, sessionID, n } } }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/messages/${n}/process-next`, asProblem(error));
	return data.message;
}

/**
 * Send a queued request now (IMM-2026). POST .../messages/{n}/send-now
 * stops the session's open turn (not requeued; its work stays in the
 * history) so this waiting message is taken in at once; with no turn open
 * it is process next. 404 and 409 carry the server's reason in the problem body.
 */
export async function sendNowRequest(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	n: number
): Promise<SessionMessage> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/send-now',
		{ params: { path: { projectID, sessionID, n } } }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/messages/${n}/send-now`, asProblem(error));
	return data.message;
}

/**
 * Cancel one queued message before it is sent (IMM-2786). It stays in the
 * session as a failed message with failure `cancelled`. 404 and 409 carry the
 * server's reason in the problem body.
 */
export async function cancelQueuedRequest(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	n: number
): Promise<SessionMessage> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/cancel',
		{ params: { path: { projectID, sessionID, n } } }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/messages/${n}/cancel`, asProblem(error));
	return data.message;
}

/** The response of a redirect: the message, and the session's provider and model from now on. */
export type RedirectResult = components['schemas']['RedirectOutputBody'];

/**
 * POST .../messages/{n}/redirect (IMM-2027): switch the whole session to
 * another provider and/or model from its next turn. model alone keeps the
 * provider; provider_id needs model. 404, 409 and 422 carry the server's
 * text in the problem body (`problemText` of `ApiError.problem`).
 */
export async function redirectRequest(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	n: number,
	choice: { provider_id?: string; model?: string }
): Promise<RedirectResult> {
	const { data, error, response } = await client.POST(
		'/api/v1/projects/{projectID}/sessions/{sessionID}/messages/{n}/redirect',
		{ params: { path: { projectID, sessionID, n } }, body: choice }
	);
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${sessionPath(projectID, sessionID)}/messages/${n}/redirect`, asProblem(error));
	return data;
}

/**
 * The roles that carry AgentMessages: Create, which stop-session
 * declares in the session's project (cmd/huddle-go/routes.go,
 * messagesCreate; db/rbac.go): today Contributor and every role inheriting
 * it, the same names as ACTIVITY_READ_ROLES, but a different permission, so
 * its own list. The guard checks it in the project's domain, so a binding
 * globally, in the project's organization or in the project itself passes.
 * CreateOwn (a project token's own sessions) is not a /me role, so it
 * is not mirrored here. Both lists are checked against
 * role-permissions.json, which db/uiroles_test.go generates from the role
 * table, so a change to the roles fails a test until they agree.
 */
export const SESSION_STOP_ROLES = [
	'Contributor',
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * Whether /me says the caller may stop a session of the project named
 * by id, in the organization named by id, for showing Stop. The API still
 * decides: a stale /me answers 403, which the caller must handle.
 */
export function canStopSession(me: Me | null, projectID: string, organizationID: string): boolean {
	const domains = domainsWith(me, SESSION_STOP_ROLES);
	return domains.has(projectID) || domains.has(organizationDomain(organizationID));
}

/**
 * Whether /me says the caller may start a session in the project named by id, in the organization named by id
 * (the Sessions dashboard's New Session lists only these projects, IMM-2496). AgentConversations: Create is held by
 * the same roles as AgentMessages: Create (db/rbac.go), so this reads the same list as stopping. The API still
 * decides: a stale /me answers 403, which the caller must handle.
 */
export function canCreateSession(me: Me | null, projectID: string, organizationID: string): boolean {
	return canStopSession(me, projectID, organizationID);
}

/**
 * The roles that carry AgentConversations: Delete (IMM-2449): Project
 * Manager and every role inheriting it. A Contributor can stop a
 * session but not delete it. Checked against role-permissions.json.
 */
export const SESSION_DELETE_ROLES = [
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * Whether /me says the caller may delete sessions of the project named
 * by id, in the organization named by id, for showing Delete. The API still
 * decides: a stale /me answers 403.
 */
export function canDeleteSession(me: Me | null, projectID: string, organizationID: string): boolean {
	const domains = domainsWith(me, SESSION_DELETE_ROLES);
	return domains.has(projectID) || domains.has(organizationDomain(organizationID));
}

/**
 * The sessions of the projects the caller reads sessions in, newest
 * first: GET /api/v1/activity (any signed-in user; rows filtered by the
 * server, so a caller who reads nowhere gets an empty list, not a 403). The
 * status list is sent comma separated (the spec's explode: false), not as a
 * repeated parameter, which the server would read as one value. `signal`
 * aborts the request (a poll that a newer one replaces).
 */
export async function listActivity(
	client: ApiClient = createApiClient(),
	query: ActivityQuery = {},
	opts: { signal?: AbortSignal } = {}
): Promise<ActivitySession[]> {
	const { data, error, response } = await client.GET(ACTIVITY_PATH, {
		params: { query },
		querySerializer: { array: { style: 'form', explode: false } },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ACTIVITY_PATH}`, asProblem(error));
	// parent_session_id is the session name of parent_conversation_id (IMM-2662); an older server sends only the old key.
	return foldDispatched(
		data.sessions.map((s) => {
			const parent = s.parent_session_id ?? s.parent_conversation_id;
			return parent === undefined ? s : { ...s, parent_session_id: parent };
		})
	);
}

/** The sessions in each state under the listing's filters (IMM-2947): a session can be in two, so these are not a partition. */
export type ActivityListCounts = components['schemas']['ActivityStateCounts'];

/**
 * How many sessions the caller reads are in each state, under the listing's own filters (scope, organization, project,
 * model, updated since) but not its status or page: the number a state chip's list would hold. GET /api/v1/activity
 * with counts=true, asked for one row since the counts are all that is wanted.
 */
export async function getActivityCounts(
	client: ApiClient = createApiClient(),
	query: Omit<ActivityQuery, 'status' | 'session_id' | 'limit' | 'offset' | 'counts'> = {},
	opts: { signal?: AbortSignal } = {}
): Promise<ActivityListCounts> {
	const { data, error, response } = await client.GET(ACTIVITY_PATH, {
		params: { query: { ...query, counts: true, limit: 1 } },
		querySerializer: { array: { style: 'form', explode: false } },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ACTIVITY_PATH}`, asProblem(error));
	if (!data.counts) throw new ApiError(response.status, `GET ${ACTIVITY_PATH}`, asProblem(error));
	return data.counts;
}

// ---- Activity counts for the Admin (IMM-2253) ----

/** The counts route (IMM-2252): per organization, numbers only, for the Admin. */
export const ACTIVITY_COUNTS_PATH = '/api/v1/activity/counts' satisfies keyof paths;

/** One organization's counts, and the answer to GET /api/v1/activity/counts. */
export type ActivityOrganizationCounts = components['schemas']['ActivityOrganizationCounts'];
export type ActivityStateCounts = components['schemas']['ActivityStateCounts'];
export type ActivityCounts = components['schemas']['ActivityCountsOutputBody'];

/**
 * The roles that carry ActivityCounts: Read, checked globally: only Admin
 * (db/rbac.go; checked against role-permissions.json).
 */
export const ACTIVITY_COUNTS_ROLES = ['Admin'] as const;

/**
 * Whether /me says the caller may read the counts: a global binding of a
 * role that carries ActivityCounts: Read. It decides whether the Activity
 * page asks at all; the API still decides, and a stale /me answers 403.
 */
export function canReadActivityCounts(me: Me | null): boolean {
	return domainsWith(me, ACTIVITY_COUNTS_ROLES).has('global');
}

/**
 * Whether /me lists a binding in some organization or project. The global
 * Admin binding is not a membership (IMM-2254): an Admin with none reads no
 * Activity rows, and the page shows it only the counts.
 */
export function hasMembership(me: Me | null): boolean {
	return (me?.roles ?? []).some((r) => r.domain !== 'global');
}

/** What GET /api/v1/activity/counts narrows by, as the listing's filters do. */
export type ActivityCountsQuery = {
	organization_id?: string;
	updated_since?: string;
};

/**
 * Per-organization counts of the sessions the caller does not read
 * (docs/activity.md, design 2.7): GET /api/v1/activity/counts, Admin only,
 * so anyone else gets a 403 as an ApiError. `signal` aborts a poll a newer
 * one replaces.
 */
export async function listActivityCounts(
	client: ApiClient = createApiClient(),
	query: ActivityCountsQuery = {},
	opts: { signal?: AbortSignal } = {}
): Promise<ActivityCounts> {
	const { data, error, response } = await client.GET(ACTIVITY_COUNTS_PATH, {
		params: { query },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ACTIVITY_COUNTS_PATH}`, asProblem(error));
	return data;
}

// ---- Users (IMM-2202) ----

/** The user directory route: OIDC subjects to names (docs/users.md). */
export const USERS_PATH = '/api/v1/users' as const;

/** One subject resolved: its name, and its email only where the caller may see it. */
export type DirectoryUser = components['schemas']['User'];

/** The most subjects one GET /api/v1/users may name. */
export const MAX_USER_LOOKUP = 200;
/** The longest subject GET /api/v1/users takes, in characters, as a binding's subject (the server's MaxSubjectLength). */
export const MAX_SUBJECT_LENGTH = 255;

/**
 * Resolve subjects to names: GET /api/v1/users, the subjects comma
 * separated as one parameter (explode: false). A subject that never signed
 * in, and any token:<name>, are not in the answer. At most
 * MAX_USER_LOOKUP subjects; the caller splits a longer list.
 */
export async function listUsers(client: ApiClient = createApiClient(), subjects: string[]): Promise<DirectoryUser[]> {
	const { data, error, response } = await client.GET(USERS_PATH, {
		params: { query: { subject: subjects } },
		querySerializer: { array: { style: 'form', explode: false } }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${USERS_PATH}`, asProblem(error));
	return data.users;
}

// ---- Participants (IMM-2607, server IMM-2606) ----

/** One person in a session: the owner, a joined participant, or someone invited and not joined yet. */
export type Participant = components['schemas']['Participant'];
/** What the caller may do in a session's Participants tab; the server enforces each. */
export type ParticipantYou = components['schemas']['ParticipantYou'];
export type ParticipantList = { participants: Participant[]; you: ParticipantYou };

function participantsPath(projectID: string, sessionID: string): string {
	return `${sessionPath(projectID, sessionID)}/participants`;
}

/** GET .../sessions/{id}/participants: the owner first, then the joined, then the invited. */
export async function listParticipants(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	opts: { signal?: AbortSignal } = {}
): Promise<ParticipantList> {
	const { data, error, response } = await client.GET('/api/v1/projects/{projectID}/sessions/{sessionID}/participants', {
		params: { path: { projectID, sessionID } },
		...(opts.signal ? { signal: opts.signal } : {})
	});
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${participantsPath(projectID, sessionID)}`, asProblem(error));
	return { participants: data.participants, you: data.you };
}

/** POST .../participants: invite a member of the project. */
export async function inviteParticipant(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	userID: string
): Promise<Participant> {
	const { data, error, response } = await client.POST('/api/v1/projects/{projectID}/sessions/{sessionID}/participants', {
		params: { path: { projectID, sessionID } },
		body: { user_id: userID }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${participantsPath(projectID, sessionID)}`, asProblem(error));
	return data.participant;
}

/** DELETE .../participants/{userID}: remove a participant or cancel an invitation. */
export async function removeParticipant(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string,
	userID: string
): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/projects/{projectID}/sessions/{sessionID}/participants/{userID}', {
		params: { path: { projectID, sessionID, userID } }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${participantsPath(projectID, sessionID)}/{userID}`, asProblem(error));
}

/** POST .../participants/leave: the caller leaves a session they joined. */
export async function leaveSession(
	client: ApiClient = createApiClient(),
	projectID: string,
	sessionID: string
): Promise<void> {
	const { error, response } = await client.POST('/api/v1/projects/{projectID}/sessions/{sessionID}/participants/leave', {
		params: { path: { projectID, sessionID } }
	});
	if (!response.ok) throw new ApiError(response.status, `POST ${participantsPath(projectID, sessionID)}/leave`, asProblem(error));
}

/** GET /api/v1/projects/{projectID}/members: the ids of the people who can be invited, at most 200. */
export async function listProjectMembers(client: ApiClient = createApiClient(), projectID: string): Promise<string[]> {
	const { data, error, response } = await client.GET('/api/v1/projects/{projectID}/members', { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/members`, asProblem(error));
	return data.members.map((m) => m.user_id);
}

// ---- Invitations (IMM-2609, server IMM-2606) ----

/** One open invitation to a session, as GET /api/v1/session-invitations lists it. */
type WireSessionInvitation = components['schemas']['SessionInvitation'];
/** `session_id` is the server's `session_id`, else its older `conversation_id` (IMM-2662), set by `listSessionInvitations`. */
export type SessionInvitation = Omit<WireSessionInvitation, 'conversation_id' | 'session_id'> & { session_id: string; conversation_id?: string };

/** GET /api/v1/session-invitations: the caller's open invitations, newest first, at most 100. */
export async function listSessionInvitations(
	client: ApiClient = createApiClient(),
	opts: { signal?: AbortSignal } = {}
): Promise<SessionInvitation[]> {
	const { data, error, response } = await client.GET('/api/v1/session-invitations', { ...(opts.signal ? { signal: opts.signal } : {}) });
	if (!response.ok || !data) throw new ApiError(response.status, 'GET /api/v1/session-invitations', asProblem(error));
	return data.invitations.map((i) => ({ ...i, session_id: i.session_id ?? i.conversation_id }));
}

/** POST .../participants/join: the caller accepts their invitation; the session is then in their My sessions. */
export async function joinSession(client: ApiClient = createApiClient(), projectID: string, sessionID: string): Promise<void> {
	const { error, response } = await client.POST('/api/v1/projects/{projectID}/sessions/{sessionID}/participants/join', {
		params: { path: { projectID, sessionID } }
	});
	if (!response.ok) throw new ApiError(response.status, `POST ${participantsPath(projectID, sessionID)}/join`, asProblem(error));
}

/** POST .../participants/dismiss: the caller declines their invitation. */
export async function dismissInvitation(client: ApiClient = createApiClient(), projectID: string, sessionID: string): Promise<void> {
	const { error, response } = await client.POST('/api/v1/projects/{projectID}/sessions/{sessionID}/participants/dismiss', {
		params: { path: { projectID, sessionID } }
	});
	if (!response.ok) throw new ApiError(response.status, `POST ${participantsPath(projectID, sessionID)}/dismiss`, asProblem(error));
}

// ---- The Admin page (IMM-2257) ----

/** The role that opens the Admin page: a global Admin binding (design 2.8). */
export const ADMIN_PAGE_ROLES = ['Admin'] as const;

/** Whether /me says the caller is the global Admin, for showing the Admin page and its links. The API still decides. */
export function isGlobalAdmin(me: Me | null): boolean {
	return domainsWith(me, ADMIN_PAGE_ROLES).has('global');
}

export const ADMIN_ORGANIZATIONS_PATH = '/api/v1/admin/organizations' satisfies keyof paths;
export const ADMIN_USERS_PATH = '/api/v1/admin/users' satisfies keyof paths;

export const ADMIN_PROVIDERS_PATH = '/api/v1/admin/providers' satisfies keyof paths;
export const ADMIN_PROVIDER_DEFAULT_PATH = '/api/v1/admin/provider-default' satisfies keyof paths;

/** The install-wide default provider and model (IMM-2728); a model with a null provider means the provider was deleted. */
export type InstallDefault = components['schemas']['InstallDefault'];
/** The request of PUT /api/v1/admin/provider-default: a provider and a model together, or both null to clear. */
export type SetInstallDefaultInput = components['schemas']['SetInstallDefaultInputBody'];

/** The install-wide providers, sorted by name: GET /api/v1/admin/providers (InstallProviders: Read, global Admin only). */
export async function listInstallProviders(client: ApiClient = createApiClient()): Promise<Provider[]> {
	const { data, error, response } = await client.GET(ADMIN_PROVIDERS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_PROVIDERS_PATH}`, asProblem(error));
	return data.providers;
}

/** Add an install-wide provider: POST /api/v1/admin/providers. A taken name is a 409. */
export async function createInstallProvider(client: ApiClient = createApiClient(), input: CreateProviderInput): Promise<Provider> {
	const { data, error, response } = await client.POST(ADMIN_PROVIDERS_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ADMIN_PROVIDERS_PATH}`, asProblem(error));
	return data;
}

/** Change an install-wide provider: PATCH /api/v1/admin/providers/{providerID}. A changed base_url clears the credential unless a new one is sent. */
export async function patchInstallProvider(client: ApiClient = createApiClient(), id: string, input: PatchProviderInput): Promise<Provider> {
	const { data, error, response } = await client.PATCH('/api/v1/admin/providers/{providerID}', {
		params: { path: { providerID: id } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${ADMIN_PROVIDERS_PATH}/${id}`, asProblem(error));
	return data;
}

/** Remove an install-wide provider: DELETE /api/v1/admin/providers/{providerID}, answered 204. */
export async function deleteInstallProvider(client: ApiClient = createApiClient(), id: string): Promise<void> {
	const { error, response } = await client.DELETE('/api/v1/admin/providers/{providerID}', { params: { path: { providerID: id } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${ADMIN_PROVIDERS_PATH}/${id}`, asProblem(error));
}

/** The model ids an install provider's upstream lists: GET /api/v1/admin/providers/{providerID}/models (502 when unreachable). */
export async function listInstallProviderModels(client: ApiClient = createApiClient(), id: string): Promise<string[]> {
	const { data, error, response } = await client.GET('/api/v1/admin/providers/{providerID}/models', { params: { path: { providerID: id } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_PROVIDERS_PATH}/${id}/models`, asProblem(error));
	return data.models;
}

/** The install default: GET /api/v1/admin/provider-default. */
export async function getInstallDefault(client: ApiClient = createApiClient()): Promise<InstallDefault> {
	const { data, error, response } = await client.GET(ADMIN_PROVIDER_DEFAULT_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_PROVIDER_DEFAULT_PATH}`, asProblem(error));
	return data;
}

/** Set or clear the install default: PUT /api/v1/admin/provider-default (a provider and a model it allows, or both null). */
export async function setInstallDefault(client: ApiClient = createApiClient(), input: SetInstallDefaultInput): Promise<InstallDefault> {
	const { data, error, response } = await client.PUT(ADMIN_PROVIDER_DEFAULT_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${ADMIN_PROVIDER_DEFAULT_PATH}`, asProblem(error));
	return data;
}

/** One organization in the Admin's operator view, with counts only. */
export type AdminOrganization = components['schemas']['AdminOrganization'];
/** One user in the Admin's directory, with organizations and blocked state. */
export type AdminUser = components['schemas']['AdminUser'];
/** One page of users. */
export type AdminUsersPage = components['schemas']['ListAdminUsersOutputBody'];

/** Every organization with its counts, by slug: GET /api/v1/admin/organizations (global Admin only, 403 otherwise). */
export async function listAdminOrganizations(client: ApiClient = createApiClient()): Promise<AdminOrganization[]> {
	const { data, error, response } = await client.GET(ADMIN_ORGANIZATIONS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_ORGANIZATIONS_PATH}`, asProblem(error));
	return data.organizations;
}

/** An organization's project count against its limit (IMM-2849). */
export type ProjectLimit = components['schemas']['ProjectLimit'];

/** How many projects an organization has and may have: GET /api/v1/orgs/{orgID}/project-limit (Organizations: Read there). */
export async function getOrganizationProjectLimit(client: ApiClient = createApiClient(), ref: string): Promise<ProjectLimit> {
	const { data, error, response } = await client.GET('/api/v1/orgs/{orgID}/project-limit', { params: { path: { orgID: ref } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${organizationPath(ref)}/project-limit`, asProblem(error));
	return data;
}

/**
 * Set an organization's project limit, or null for the install default:
 * PUT /api/v1/admin/organizations/{organizationID}/project-limit (the global Admin only).
 */
export async function setOrganizationProjectLimit(
	client: ApiClient = createApiClient(),
	organizationID: string,
	limit: number | null
): Promise<ProjectLimit> {
	const { data, error, response } = await client.PUT('/api/v1/admin/organizations/{organizationID}/project-limit', {
		params: { path: { organizationID } },
		body: { project_limit: limit }
	});
	if (!response.ok || !data) throw new ApiError(response.status, 'PUT /api/v1/admin/organizations/{organizationID}/project-limit', asProblem(error));
	return data;
}

/** One page of users in subject order: GET /api/v1/admin/users. Pass the previous page's next_after as `after`. */
export async function listAdminUsers(
	client: ApiClient = createApiClient(),
	query: { limit?: number; after?: string } = {}
): Promise<AdminUsersPage> {
	const { data, error, response } = await client.GET(ADMIN_USERS_PATH, { params: { query } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_USERS_PATH}`, asProblem(error));
	return data;
}

/**
 * Block a user: POST /api/v1/admin/users/{subject}/block. 409 for yourself,
 * the global Admin, or the last Owner of an organization (the problem names
 * the organizations), as an ApiError.
 */
export async function blockUser(client: ApiClient = createApiClient(), subject: string): Promise<AdminUser> {
	const { data, error, response } = await client.POST('/api/v1/admin/users/{subject}/block', { params: { path: { subject } } });
	if (!response.ok || !data) throw new ApiError(response.status, 'POST /api/v1/admin/users/{subject}/block', asProblem(error));
	return data;
}

/** Unblock a user: DELETE /api/v1/admin/users/{subject}/block. */
export async function unblockUser(client: ApiClient = createApiClient(), subject: string): Promise<AdminUser> {
	const { data, error, response } = await client.DELETE('/api/v1/admin/users/{subject}/block', { params: { path: { subject } } });
	if (!response.ok || !data) throw new ApiError(response.status, 'DELETE /api/v1/admin/users/{subject}/block', asProblem(error));
	return data;
}

// ---- Harness images: the catalog and a project's images (IMM-2484, docs/harness-images.md) ----

/** A catalog image, as the Admin's routes answer it. */
export type HarnessImage = components['schemas']['HarnessImage'];
export type CreateHarnessImageInput = components['schemas']['CreateHarnessImageInputBody'];
export type PatchHarnessImageInput = components['schemas']['PatchHarnessImageInputBody'];
/** One row of the catalog's audit (instance_audit_events, kind image). */
export type InstanceAuditEvent = components['schemas']['InstanceAuditEvent'];
/** An image a project allows, with whether it is the project's default. */
export type ProjectImage = components['schemas']['ProjectImage'];
/** A catalog image with whether the project allows it, for the managers' picker. */
export type ProjectCatalogImage = components['schemas']['ProjectCatalogImage'];
export type ProjectImages = components['schemas']['ListProjectImagesOutputBody'];

/** The stock harness image's fixed catalog id (server.StockImageID). */
export const STOCK_IMAGE_ID = '00000000-0000-4000-8000-000000000001';

export const ADMIN_IMAGES_PATH = '/api/v1/admin/images' satisfies keyof paths;
export const ADMIN_IMAGE_PATH = '/api/v1/admin/images/{imageID}' satisfies keyof paths;
export const ADMIN_IMAGE_UPDATE_TO_LATEST_PATH = '/api/v1/admin/images/{imageID}/update-to-latest' satisfies keyof paths;
export const ADMIN_IMAGES_AUDIT_PATH = '/api/v1/admin/images/audit-events' satisfies keyof paths;
export const PROJECT_IMAGES_PATH = '/api/v1/projects/{projectID}/images' satisfies keyof paths;
export const PROJECT_IMAGES_CATALOG_PATH = '/api/v1/projects/{projectID}/images/catalog' satisfies keyof paths;
export const PROJECT_IMAGES_DEFAULT_PATH = '/api/v1/projects/{projectID}/images/default' satisfies keyof paths;
export const PROJECT_IMAGE_PATH = '/api/v1/projects/{projectID}/images/{imageID}' satisfies keyof paths;

/**
 * The roles that carry ProjectImages: Create, Patch and Delete (together):
 * Project Manager and every role inheriting it (roles/roles.go), which
 * projectAccess' canManageImages reads. Checked against role-permissions.json.
 */
export const PROJECT_IMAGE_WRITE_ROLES = [
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * The roles that carry ProjectMCPServers: Create, Patch and Delete (together):
 * Project Manager and every role inheriting it (roles/roles.go), which
 * projectAccess' canManageMcp reads. Read is every member's. Checked against
 * role-permissions.json (IMM-2677).
 */
export const PROJECT_MCP_WRITE_ROLES = [
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * The roles that carry ProjectSkills: Create, Patch and Delete (together):
 * Project Manager and every role inheriting it (roles/roles.go), which
 * projectAccess' canManageSkills reads. Read is every member's. Checked against
 * role-permissions.json (IMM-2880).
 */
export const PROJECT_SKILLS_WRITE_ROLES = [
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * The roles that carry ProjectProfiles: Create, Patch and Delete (together),
 * the same as the skills' (IMM-2891, IMM-2894). Read is every member's. Checked
 * against role-permissions.json.
 */
export const PROJECT_PROFILES_WRITE_ROLES = [
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * The roles that carry ProjectIntegrations: Create and Delete (together): Project
 * Manager and every role inheriting it, which projectAccess' canManageIntegrations
 * reads. Read is every member's (IMM-2999). Checked against role-permissions.json.
 */
export const PROJECT_INTEGRATIONS_WRITE_ROLES = [
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/**
 * The roles that carry ProjectFiles: Read: every project member's role (the
 * Contributor and what inherits it), which projectAccess' canReadFiles reads
 * to show the project page's Files tab (IMM-2760). Checked against
 * role-permissions.json.
 */
export const PROJECT_FILES_READ_ROLES = [
	'Contributor',
	'Project Manager',
	'Organization Manager',
	'Organization Admin',
	'Organization Owner'
] as const;

/** Every user role with Workflows: Run (IMM-3036): the Contributor and what inherits it. A test pins it to the role table. */
export const PROJECT_WORKFLOW_RUN_ROLES = ['Contributor', 'Project Manager', 'Organization Manager', 'Organization Admin', 'Organization Owner'] as const;

/** Every user role with WorkflowRuns: Read (IMM-3036). A test pins it to the role table. */
export const PROJECT_WORKFLOW_RUNS_READ_ROLES = ['Contributor', 'Project Manager', 'Organization Manager', 'Organization Admin', 'Organization Owner'] as const;

/** Every user role with PermissionRules: Read (IMM-3236): the Contributor and what inherits it. A test pins it to the role table. */
export const PROJECT_PERMISSION_RULES_READ_ROLES = ['Contributor', 'Project Manager', 'Organization Manager', 'Organization Admin', 'Organization Owner'] as const;

/** Every user role with PermissionRules: Create (IMM-3236): the Contributor and what inherits it. A test pins it to the role table. */
export const PROJECT_PERMISSION_RULES_CREATE_ROLES = ['Contributor', 'Project Manager', 'Organization Manager', 'Organization Admin', 'Organization Owner'] as const;

/** The catalog: GET /api/v1/admin/images. Each image says whether its tag has a newer build (update_available, IMM-3109). */
export async function listHarnessCatalog(
	client: ApiClient = createApiClient()
): Promise<{ images: HarnessImage[]; default_registry: string; name_prefix: string }> {
	const { data, error, response } = await client.GET(ADMIN_IMAGES_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_IMAGES_PATH}`, asProblem(error));
	return { images: data.images, default_registry: data.default_registry ?? '', name_prefix: data.name_prefix ?? '' };
}

/** Add a catalog image: POST /api/v1/admin/images. 422 for a bad shape, 409 for a registry, name and tag the catalog has, 503 with no prefix. */
export async function createHarnessImage(client: ApiClient = createApiClient(), input: CreateHarnessImageInput): Promise<HarnessImage> {
	const { data, error, response } = await client.POST(ADMIN_IMAGES_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ADMIN_IMAGES_PATH}`, asProblem(error));
	return data.image;
}

/** Change a catalog image: PATCH /api/v1/admin/images/{imageID}; fields left out are kept. */
export async function patchHarnessImage(
	client: ApiClient = createApiClient(),
	imageID: string,
	input: PatchHarnessImageInput
): Promise<HarnessImage> {
	const { data, error, response } = await client.PATCH(ADMIN_IMAGE_PATH, { params: { path: { imageID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${ADMIN_IMAGES_PATH}/${encodeURIComponent(imageID)}`, asProblem(error));
	return data.image;
}

/** Move a catalog image to its tag's current digest: POST /api/v1/admin/images/{imageID}/update-to-latest (HarnessImages: Patch). 422 for the stock image or an image whose registry, name and tag are not a valid tag, 503 when the registry cannot be asked. */
export async function updateHarnessImageToLatest(client: ApiClient = createApiClient(), imageID: string): Promise<HarnessImage> {
	const { data, error, response } = await client.POST(ADMIN_IMAGE_UPDATE_TO_LATEST_PATH, { params: { path: { imageID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ADMIN_IMAGES_PATH}/${encodeURIComponent(imageID)}/update-to-latest`, asProblem(error));
	return data.image;
}

/** Delete a catalog image: DELETE /api/v1/admin/images/{imageID}. 409 for the stock image or one a project allows (the problem says how many). */
export async function deleteHarnessImage(client: ApiClient = createApiClient(), imageID: string): Promise<void> {
	const { error, response } = await client.DELETE(ADMIN_IMAGE_PATH, { params: { path: { imageID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${ADMIN_IMAGES_PATH}/${encodeURIComponent(imageID)}`, asProblem(error));
}

/** The install's ceiling on a profile's and a step's pod resources (IMM-3094); an empty field has no ceiling. */
export type ResourceCeiling = components['schemas']['ResourceCeilingBody'];
export const ADMIN_RESOURCE_CEILING_PATH = '/api/v1/admin/resource-ceiling' satisfies keyof paths;

/** Read the ceiling: GET /api/v1/admin/resource-ceiling (HarnessImages: Read, the global Admin; 403 for anyone else). */
export async function getResourceCeiling(client: ApiClient = createApiClient()): Promise<ResourceCeiling> {
	const { data, error, response } = await client.GET(ADMIN_RESOURCE_CEILING_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_RESOURCE_CEILING_PATH}`, asProblem(error));
	return { memory_limit: data.memory_limit, memory_request: data.memory_request, cpu_limit: data.cpu_limit };
}

/** Set the ceiling: PUT /api/v1/admin/resource-ceiling. Replaces all three fields; an empty one clears its ceiling. 422 for a bad quantity. */
export async function setResourceCeiling(client: ApiClient = createApiClient(), input: ResourceCeiling): Promise<ResourceCeiling> {
	const { data, error, response } = await client.PUT(ADMIN_RESOURCE_CEILING_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${ADMIN_RESOURCE_CEILING_PATH}`, asProblem(error));
	return { memory_limit: data.memory_limit, memory_request: data.memory_request, cpu_limit: data.cpu_limit };
}

/** The catalog's changes, newest first, at most 100: GET /api/v1/admin/images/audit-events. */
export async function listHarnessImageAudit(client: ApiClient = createApiClient()): Promise<InstanceAuditEvent[]> {
	const { data, error, response } = await client.GET(ADMIN_IMAGES_AUDIT_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ADMIN_IMAGES_AUDIT_PATH}`, asProblem(error));
	return data.events;
}

/** The project's allowed images, the default first: GET .../images (ProjectImages: Read, every member). */
export async function listProjectImages(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectImages> {
	const { data, error, response } = await client.GET(PROJECT_IMAGES_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/images`, asProblem(error));
	return data;
}

/** The whole catalog with `allowed` per image: GET .../images/catalog (ProjectImages: Create). */
export async function listProjectImageCatalog(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectCatalogImage[]> {
	const { data, error, response } = await client.GET(PROJECT_IMAGES_CATALOG_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${projectPath(projectID)}/images/catalog`, asProblem(error));
	return data.images;
}

/** Allow a catalog image: POST .../images. 404 for no such image, 409 for one already allowed. */
export async function allowProjectImage(client: ApiClient = createApiClient(), projectID: string, imageID: string): Promise<ProjectImage> {
	const { data, error, response } = await client.POST(PROJECT_IMAGES_PATH, { params: { path: { projectID } }, body: { image_id: imageID } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${projectPath(projectID)}/images`, asProblem(error));
	return data.image;
}

/** Remove an image from the project: DELETE .../images/{imageID}. 409 for the default, 404 for one not allowed. */
export async function removeProjectImage(client: ApiClient = createApiClient(), projectID: string, imageID: string): Promise<void> {
	const { error, response } = await client.DELETE(PROJECT_IMAGE_PATH, { params: { path: { projectID, imageID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${projectPath(projectID)}/images/${encodeURIComponent(imageID)}`, asProblem(error));
}

/** Make an allowed image the default: PUT .../images/default. 404 for one not allowed. */
export async function setProjectDefaultImage(client: ApiClient = createApiClient(), projectID: string, imageID: string): Promise<ProjectImage> {
	const { data, error, response } = await client.PUT(PROJECT_IMAGES_DEFAULT_PATH, { params: { path: { projectID } }, body: { image_id: imageID } });
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${projectPath(projectID)}/images/default`, asProblem(error));
	return data.image;
}

/**
 * A short form of an image reference for a narrow screen: the repository
 * (after the last `/`) and the first 12 hex digits of a digest. The whole
 * reference belongs in a title or beside it.
 */
export function shortImageReference(reference: string): string {
	const at = reference.indexOf('@sha256:');
	const repo = (at >= 0 ? reference.slice(0, at) : reference).split('/').pop() ?? reference;
	if (at < 0) return repo;
	return `${repo}@${reference.slice(at + 8, at + 20)}`;
}

// ---- Rotating a token (IMM-2842) ----
//
// POST .../tokens/{tokenID}/rotate answers 201 with the replacement, its
// secret (once) and the rotated token with its new expires_at. A revoked or
// already rotated token is a 409 ApiError, and one the scope does not have 404.

export type ProjectTokenRotated = components['schemas']['ProjectTokenRotatedOutputBody'];
export type OrganizationTokenRotated = components['schemas']['OrganizationTokenRotatedOutputBody'];
export type InstallTokenRotated = components['schemas']['InstallTokenRotatedOutputBody'];

/** Rotate a project token. */
export async function rotateProjectToken(client: ApiClient = createApiClient(), projectID: string, tokenID: string): Promise<ProjectTokenRotated> {
	const { data, error, response } = await client.POST(PROJECT_TOKEN_ROTATE_PATH, { params: { path: { projectID, tokenID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${projectTokensPath(projectID)}/${tokenID}/rotate`, asProblem(error));
	return data;
}

/** Rotate an organization token. */
export async function rotateOrganizationToken(client: ApiClient = createApiClient(), orgID: string, tokenID: string): Promise<OrganizationTokenRotated> {
	const { data, error, response } = await client.POST(ORGANIZATION_TOKEN_ROTATE_PATH, { params: { path: { orgID, tokenID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST /api/v1/orgs/${orgID}/tokens/${tokenID}/rotate`, asProblem(error));
	return data;
}

// ---- Personal API tokens (IMM-2871) ----
//
// A personal token acts as the signed-in user, narrowed by the scopes chosen
// when it is made. Managed from /account. The secret is in the create's and
// the rotate's answer only.

export type PersonalToken = components['schemas']['PersonalTokenOut'];
export type CreatePersonalTokenInput = components['schemas']['CreatePersonalTokenInputBody'];
export type PersonalTokenCreated = components['schemas']['PersonalTokenCreatedOutputBody'];
export type PersonalTokenRotated = components['schemas']['PersonalTokenRotatedOutputBody'];
export type PersonalTokenScope = NonNullable<CreatePersonalTokenInput['scopes']>[number];
export const PERSONAL_TOKENS_PATH = '/api/v1/me/tokens' satisfies keyof paths;
export const PERSONAL_TOKEN_PATH = '/api/v1/me/tokens/{tokenID}' satisfies keyof paths;
export const PERSONAL_TOKEN_ROTATE_PATH = '/api/v1/me/tokens/{tokenID}/rotate' satisfies keyof paths;

/** What a personal token may do, as the create form offers it. */
export const PERSONAL_TOKEN_SCOPES: readonly { scope: PersonalTokenScope; label: string; help: string }[] = [
	{
		scope: 'read_sessions',
		label: 'Read sessions',
		help: 'The session and activity lists, sessions, events, messages, attachments and the files a session shows.'
	},
	{ scope: 'send_messages', label: 'Send messages', help: 'Post a message or prompt to a session you can reach.' },
	{
		scope: 'manage_workflows',
		label: 'Manage workflows',
		help: 'List, read, create, change and delete an organization\'s workflows, with their steps, links and inputs. Only where your own role lets you.'
	},
	{
		scope: 'run_workflows',
		label: 'Run workflows',
		help: 'List a project\'s workflows, start and cancel runs, and list and read them. Only where your own role lets you.'
	}
];
/** A personal token lasts 30 days unless the form says otherwise, and at most a year. */
export const PERSONAL_TOKEN_DEFAULT_DAYS = 30;
export const PERSONAL_TOKEN_MAX_DAYS = 365;

/** Your personal tokens, newest first, revoked and expired ones included. GET /me/tokens */
export async function listPersonalTokens(client: ApiClient = createApiClient()): Promise<PersonalToken[]> {
	const { data, error, response } = await client.GET(PERSONAL_TOKENS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${PERSONAL_TOKENS_PATH}`, asProblem(error));
	return data.tokens;
}

/** Create a personal token: answered 201 with the secret, once. */
export async function createPersonalToken(client: ApiClient = createApiClient(), input: CreatePersonalTokenInput): Promise<PersonalTokenCreated> {
	const { data, error, response } = await client.POST(PERSONAL_TOKENS_PATH, { body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${PERSONAL_TOKENS_PATH}`, asProblem(error));
	return data;
}

/** Revoke a personal token: answered 204, also for one already revoked. */
export async function revokePersonalToken(client: ApiClient = createApiClient(), tokenID: string): Promise<void> {
	const { error, response } = await client.DELETE(PERSONAL_TOKEN_PATH, { params: { path: { tokenID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE /api/v1/me/tokens/${tokenID}`, asProblem(error));
}

/** Rotate a personal token: a replacement with its secret, and the old one in its 24 hour grace. */
export async function rotatePersonalToken(client: ApiClient = createApiClient(), tokenID: string): Promise<PersonalTokenRotated> {
	const { data, error, response } = await client.POST(PERSONAL_TOKEN_ROTATE_PATH, { params: { path: { tokenID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST /api/v1/me/tokens/${tokenID}/rotate`, asProblem(error));
	return data;
}

/** Rotate an install token. */
export async function rotateInstallToken(client: ApiClient = createApiClient(), tokenID: string): Promise<InstallTokenRotated> {
	const { data, error, response } = await client.POST(INSTALL_TOKEN_ROTATE_PATH, { params: { path: { tokenID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `POST /api/v1/admin/tokens/${tokenID}/rotate`, asProblem(error));
	return data;
}
