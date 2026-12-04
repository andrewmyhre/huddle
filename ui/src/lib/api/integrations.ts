import { ApiError, createApiClient, problemText, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * Organization integrations and a project's links to them (IMM-2999, epic
 * IMM-2989, ADR 0004): the client the organization's Integrations tab and the
 * project's Integrations tab call.
 *
 *   GET    /api/v1/orgs/{orgID}/integrations/kinds     what can be installed, with each kind's fields
 *   GET    /api/v1/orgs/{orgID}/integrations           what is installed
 *   PUT    /api/v1/orgs/{orgID}/integrations/{kind}    install or replace
 *   DELETE /api/v1/orgs/{orgID}/integrations/{kind}    remove
 *   GET    /api/v1/projects/{projectID}/integrations                  links, and what can be linked to
 *   GET    /api/v1/projects/{projectID}/integrations/candidates/{kind} what a kind offers
 *   POST   /api/v1/projects/{projectID}/integrations                  link
 *   DELETE /api/v1/projects/{projectID}/integrations/links/{linkID}   unlink
 *   GET    /api/v1/projects/{projectID}/integrations/config/{kind}    the project's own config for a kind
 *   PUT    /api/v1/projects/{projectID}/integrations/config/{kind}    save it
 *   DELETE /api/v1/projects/{projectID}/integrations/config/{kind}    remove it
 *   GET    /api/v1/projects/{projectID}/integrations/volumes/classes  the storage classes a volume may use (IMM-3031)
 *
 * Secrets are write-only: an answer says only which secret fields have a stored
 * value (secrets_set), and nothing here keeps or logs one: it goes up once.
 */
export type IntegrationKind = components['schemas']['IntegrationKind'];
export type IntegrationLevel = components['schemas']['IntegrationLevel'];
export type ProjectIntegrationConfig = components['schemas']['ProjectIntegrationConfig'];
export type ProjectConfigurableIntegration = components['schemas']['ProjectConfigurableIntegration'];
export type SetProjectConfigInput = Omit<components['schemas']['SetProjectIntegrationConfigInputBody'], '$schema'>;
export type OrgIntegration = components['schemas']['OrganizationIntegration'];
export type SetIntegrationInput = Omit<components['schemas']['SetOrganizationIntegrationInputBody'], '$schema'>;
export type ProjectIntegrationLink = components['schemas']['ProjectIntegrationLink'];
export type ProjectLinkableIntegration = components['schemas']['ProjectLinkableIntegration'];
export type ProjectIntegrationResource = components['schemas']['ProjectIntegrationResource'];
export type ProjectVolumeClass = components['schemas']['ProjectVolumeClass'];
export type ProjectIntegrations = {
	links: ProjectIntegrationLink[];
	linkable: ProjectLinkableIntegration[];
	configurable: ProjectConfigurableIntegration[];
};

export const ORG_INTEGRATION_KINDS_PATH = '/api/v1/orgs/{orgID}/integrations/kinds' satisfies keyof paths;
export const ORG_INTEGRATIONS_PATH = '/api/v1/orgs/{orgID}/integrations' satisfies keyof paths;
export const ORG_INTEGRATION_PATH = '/api/v1/orgs/{orgID}/integrations/{kind}' satisfies keyof paths;
export const GITHUB_INSTALL_PATH = '/api/v1/orgs/{orgID}/integrations/github/install' satisfies keyof paths;
export const PROJECT_INTEGRATIONS_PATH = '/api/v1/projects/{projectID}/integrations' satisfies keyof paths;
export const PROJECT_INTEGRATION_CANDIDATES_PATH = '/api/v1/projects/{projectID}/integrations/candidates/{kind}' satisfies keyof paths;
export const PROJECT_INTEGRATION_CONFIG_PATH = '/api/v1/projects/{projectID}/integrations/config/{kind}' satisfies keyof paths;
export const PROJECT_VOLUME_CLASSES_PATH = '/api/v1/projects/{projectID}/integrations/volumes/classes' satisfies keyof paths;
export const PROJECT_INTEGRATION_LINK_PATH = '/api/v1/projects/{projectID}/integrations/links/{linkID}' satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);
const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, what, problemOf(error));
const org = (orgID: string) => `/api/v1/orgs/${encodeURIComponent(orgID)}/integrations`;
const proj = (projectID: string) => `/api/v1/projects/${encodeURIComponent(projectID)}/integrations`;

/** GET .../integrations/kinds (OrganizationIntegrations: Read). Empty while no integration is compiled in. */
export async function listIntegrationKinds(client: ApiClient = createApiClient(), orgID: string): Promise<IntegrationKind[]> {
	const { data, error, response } = await client.GET(ORG_INTEGRATION_KINDS_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw fail(`GET ${org(orgID)}/kinds`, response, error);
	return data.kinds ?? [];
}

/** GET .../integrations (OrganizationIntegrations: Read): the installed ones. */
export async function listOrgIntegrations(client: ApiClient = createApiClient(), orgID: string): Promise<OrgIntegration[]> {
	const { data, error, response } = await client.GET(ORG_INTEGRATIONS_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw fail(`GET ${org(orgID)}`, response, error);
	return data.integrations ?? [];
}

/** PUT .../integrations/{kind} (OrganizationIntegrations: Patch). A secret left out keeps its stored value. 422 says which rule the body broke. */
export async function setOrgIntegration(client: ApiClient = createApiClient(), orgID: string, kind: string, body: SetIntegrationInput): Promise<OrgIntegration> {
	const { data, error, response } = await client.PUT(ORG_INTEGRATION_PATH, { params: { path: { orgID, kind } }, body });
	if (!response.ok || !data) throw fail(`PUT ${org(orgID)}/${kind}`, response, error);
	return data;
}

/**
 * POST .../integrations/github/install (OrganizationIntegrations: Patch): the Huddle GitHub App's install page on github.com with a
 * one-time state (10 minutes, single use) bound to this organization and the caller. Send the browser there; GitHub brings it back
 * to the server's Setup URL, which binds the installation and redirects to the Integrations page with ?github=<code>. 409 while the
 * operator has not configured the App.
 */
export async function startGitHubInstall(client: ApiClient = createApiClient(), orgID: string): Promise<string> {
	const { data, error, response } = await client.POST(GITHUB_INSTALL_PATH, { params: { path: { orgID } } });
	if (!response.ok || !data) throw fail(`POST ${org(orgID)}/github/install`, response, error);
	return data.url;
}

/** The page on github.com where the account that installed the App uninstalls or configures it. */
export function githubManageUrl(installationID: number, login: string, accountType?: string): string {
	if (accountType === 'Organization' && login) {
		return `https://github.com/organizations/${encodeURIComponent(login)}/settings/installations/${installationID}`;
	}
	return `https://github.com/settings/installations/${installationID}`;
}

/** What the Integrations page says for the ?github=<code> the Setup URL redirects with. */
export const GITHUB_INSTALL_MESSAGES: Record<string, { ok: boolean; text: string }> = {
	installed: { ok: true, text: 'GitHub is connected.' },
	pending_approval: {
		ok: false,
		text: "The owner of that GitHub account has to approve the installation first. Once they have, press 'Install on GitHub' again and save the settings page there (leave 'Redirect on update' ticked) to finish connecting."
	},
	installation_not_found: { ok: false, text: 'GitHub did not confirm that installation for the Huddle App. Start again from here.' },
	installation_suspended: { ok: false, text: 'That installation is suspended on GitHub. Unsuspend it there, then start again.' },
	installation_claimed: { ok: false, text: 'That GitHub installation is already connected to another organization.' },
	installation_not_yours: { ok: false, text: "GitHub does not list that installation among the ones your own GitHub account can access, so it was not connected. Install the App from your own account, or ask the account's owner." },
	installation_invalid: { ok: false, text: 'GitHub did not send a usable installation. Start again from here.' },
	github_unavailable: { ok: false, text: 'GitHub could not be reached to confirm the installation. Try again in a moment.' }
};

/** DELETE .../integrations/{kind} (OrganizationIntegrations: Delete): removes the integration, its secrets and every project link to it. */
export async function removeOrgIntegration(client: ApiClient = createApiClient(), orgID: string, kind: string): Promise<void> {
	const { error, response } = await client.DELETE(ORG_INTEGRATION_PATH, { params: { path: { orgID, kind } } });
	if (!response.ok) throw fail(`DELETE ${org(orgID)}/${kind}`, response, error);
}

/** GET .../projects/{projectID}/integrations (ProjectIntegrations: Read, every member). */
export async function listProjectIntegrations(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectIntegrations> {
	const { data, error, response } = await client.GET(PROJECT_INTEGRATIONS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw fail(`GET ${proj(projectID)}`, response, error);
	return { links: data.links ?? [], linkable: data.linkable ?? [], configurable: data.configurable ?? [] };
}

/** GET .../integrations/candidates/{kind} (ProjectIntegrations: Create): what the kind offers the caller to link. 502 when the provider cannot be reached. */
export async function listIntegrationCandidates(client: ApiClient = createApiClient(), projectID: string, kind: string): Promise<ProjectIntegrationResource[]> {
	const { data, error, response } = await client.GET(PROJECT_INTEGRATION_CANDIDATES_PATH, { params: { path: { projectID, kind } } });
	if (!response.ok || !data) throw fail(`GET ${proj(projectID)}/candidates/${kind}`, response, error);
	return data.resources ?? [];
}

/** POST .../integrations (ProjectIntegrations: Create). The server takes only the pair the kind offers and stores its own label. */
export async function linkIntegrationResource(
	client: ApiClient = createApiClient(),
	projectID: string,
	body: { kind: string; resource_kind: string; resource_id: string }
): Promise<ProjectIntegrationLink> {
	const { data, error, response } = await client.POST(PROJECT_INTEGRATIONS_PATH, { params: { path: { projectID } }, body });
	if (!response.ok || !data) throw fail(`POST ${proj(projectID)}`, response, error);
	return data;
}

/** DELETE .../integrations/links/{linkID} (ProjectIntegrations: Delete). */
export async function unlinkIntegrationResource(client: ApiClient = createApiClient(), projectID: string, linkID: string): Promise<void> {
	const { error, response } = await client.DELETE(PROJECT_INTEGRATION_LINK_PATH, { params: { path: { projectID, linkID } } });
	if (!response.ok) throw fail(`DELETE ${proj(projectID)}/links/${linkID}`, response, error);
}

/** PUT .../integrations/config/{kind} (ProjectIntegrations: Create). A secret left out keeps its stored value. 422 says which rule the body broke. */
export async function setProjectIntegrationConfig(
	client: ApiClient = createApiClient(),
	projectID: string,
	kind: string,
	body: SetProjectConfigInput
): Promise<ProjectIntegrationConfig> {
	const { data, error, response } = await client.PUT(PROJECT_INTEGRATION_CONFIG_PATH, { params: { path: { projectID, kind } }, body });
	if (!response.ok || !data) throw fail(`PUT ${proj(projectID)}/config/${kind}`, response, error);
	return data;
}

/** DELETE .../integrations/config/{kind} (ProjectIntegrations: Delete): removes the saved config and its sealed secrets. */
export async function removeProjectIntegrationConfig(client: ApiClient = createApiClient(), projectID: string, kind: string): Promise<void> {
	const { error, response } = await client.DELETE(PROJECT_INTEGRATION_CONFIG_PATH, { params: { path: { projectID, kind } } });
	if (!response.ok) throw fail(`DELETE ${proj(projectID)}/config/${kind}`, response, error);
}

/** GET .../integrations/volumes/classes (ProjectIntegrations: Read): the classes the cluster has and the operator allows, with each one's size limits. 404 while volumes is not installed, 422 while it is off. */
export async function listVolumeClasses(client: ApiClient = createApiClient(), projectID: string): Promise<ProjectVolumeClass[]> {
	const { data, error, response } = await client.GET(PROJECT_VOLUME_CLASSES_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw fail(`GET ${proj(projectID)}/volumes/classes`, response, error);
	return data.classes ?? [];
}

/**
 * Plain words for a failed integration call, by status. The server's own text
 * is shown for 404, 409, 422 and 502 (which rule broke, which resource was not
 * offered, why the provider could not be reached), as text only; it never
 * carries a secret.
 */
export function integrationErrorText(e: unknown, what = 'change'): string {
	if (e instanceof ApiError) {
		const detail = problemText(e.problem);
		if (e.status === 403) return `You do not have permission to ${what} integrations here.`;
		if (detail !== '') return detail;
		return `The server refused that (${e.status}). Please try again.`;
	}
	return 'Something went wrong. Please try again.';
}
