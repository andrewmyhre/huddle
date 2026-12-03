import { ApiError, createApiClient, projectPath, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * A project's MCP servers (IMM-2677, epic IMM-2672): the client the settings
 * tab calls, over the generated contract (IMM-2673 registry, IMM-2674 OAuth):
 *
 *   POST  .../mcp-servers/{id}/connect       {allow_write?, scope?} -> 200 {authorize_url, expires_in}
 *         409 problem code needs_manual_client; 422 not oauth or url blocked; 502 discovery or registration failed (code oauth_refused: detail is the server's own error_description);
 *         503 callback not configured
 *   POST  .../mcp-servers/{id}/disconnect    -> 200 {server}
 *   PATCH .../mcp-servers/{id}/oauth-client  {client_id, client_secret?} (drops the old tokens)
 *   POST  .../mcp-servers/{id}/oauth/complete {url} -> 200 {server}   (IMM-2708: paste-back sign-in, oauth_callback loopback;
 *         410 expired or used, 403 wrong_user, 422 not the loopback address or the provider's own refusal, 502 exchange)
 *
 * Nothing here keeps or logs a client secret: it goes up once.
 */
export type McpServer = components['schemas']['ProjectMCPServer'];
export type CreateMcpServerInput = components['schemas']['CreateProjectMCPServerInputBody'];
export type PatchMcpServerInput = components['schemas']['PatchProjectMCPServerInputBody'];

export const MCP_SERVERS_PATH = '/api/v1/projects/{projectID}/mcp-servers' satisfies keyof paths;
export const MCP_SERVER_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}' satisfies keyof paths;
export const MCP_OAUTH_CLIENT_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}/oauth-client' satisfies keyof paths;
export const MCP_CONNECT_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}/connect' satisfies keyof paths;
export const MCP_COMPLETE_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}/oauth/complete' satisfies keyof paths;
export const MCP_DISCONNECT_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}/disconnect' satisfies keyof paths;

/** The problem `code` of a 409 connect that needs a manual client id. */
export const NEEDS_MANUAL_CLIENT = 'needs_manual_client';

type Problem = ConstructorParameters<typeof ApiError>[2];

const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

const serversPath = (projectID: string) => `${projectPath(projectID)}/mcp-servers`;

/** The project's servers by name: GET .../mcp-servers (ProjectMCPServers: Read, every member). */
export async function listMcpServers(client: ApiClient = createApiClient(), projectID: string): Promise<McpServer[]> {
	const { data, error, response } = await client.GET(MCP_SERVERS_PATH, { params: { path: { projectID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${serversPath(projectID)}`, problemOf(error));
	return data.servers;
}

/** Register a server: POST .../mcp-servers (Create). 422 carries the rule it broke, 409 a name in use. */
export async function createMcpServer(
	client: ApiClient = createApiClient(),
	projectID: string,
	input: CreateMcpServerInput
): Promise<McpServer> {
	const { data, error, response } = await client.POST(MCP_SERVERS_PATH, { params: { path: { projectID } }, body: input });
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${serversPath(projectID)}`, problemOf(error));
	return data.server;
}

/** Change a server (enabled, url, auth): PATCH .../mcp-servers/{serverID} (Patch). */
export async function patchMcpServer(
	client: ApiClient = createApiClient(),
	projectID: string,
	serverID: string,
	input: PatchMcpServerInput
): Promise<McpServer> {
	const { data, error, response } = await client.PATCH(MCP_SERVER_PATH, {
		params: { path: { projectID, serverID } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${serversPath(projectID)}/${serverID}`, problemOf(error));
	return data.server;
}

/** Remove a server and its connection: DELETE .../mcp-servers/{serverID} (Delete). */
export async function deleteMcpServer(client: ApiClient = createApiClient(), projectID: string, serverID: string): Promise<void> {
	const { error, response } = await client.DELETE(MCP_SERVER_PATH, { params: { path: { projectID, serverID } } });
	if (!response.ok) throw new ApiError(response.status, `DELETE ${serversPath(projectID)}/${serverID}`, problemOf(error));
}

/** Start a sign-in: POST .../connect. The answer is where to send the browser. */
export async function connectMcpServer(
	client: ApiClient = createApiClient(),
	projectID: string,
	serverID: string,
	opts: { allow_write?: boolean } = {}
): Promise<{ authorize_url: string }> {
	const { data, error, response } = await client.POST(MCP_CONNECT_PATH, {
		params: { path: { projectID, serverID } },
		body: opts.allow_write ? { allow_write: true } : {}
	});
	const url = data?.authorize_url;
	if (!response.ok || typeof url !== 'string')
		throw new ApiError(response.status, `POST ${serversPath(projectID)}/${serverID}/connect`, problemOf(error));
	return { authorize_url: url };
}

/** Drop the connection and revoke its tokens: POST .../disconnect. */
export async function disconnectMcpServer(client: ApiClient = createApiClient(), projectID: string, serverID: string): Promise<void> {
	const { error, response } = await client.POST(MCP_DISCONNECT_PATH, {
		params: { path: { projectID, serverID } }
	});
	if (!response.ok) throw new ApiError(response.status, `POST ${serversPath(projectID)}/${serverID}/disconnect`, problemOf(error));
}

/** Store a manual OAuth client for a server that has no dynamic registration. The secret is write-only. */
export async function setMcpClient(
	client: ApiClient = createApiClient(),
	projectID: string,
	serverID: string,
	input: { client_id: string; client_secret?: string }
): Promise<void> {
	const { error, response } = await client.PATCH(MCP_OAUTH_CLIENT_PATH, {
		params: { path: { projectID, serverID } },
		body: input
	});
	if (!response.ok) throw new ApiError(response.status, `PATCH ${serversPath(projectID)}/${serverID}/oauth-client`, problemOf(error));
}

/** Whether a failed connect says the server needs a manual client id: a 409 with the problem code. */
export function needsManualClient(e: unknown): boolean {
	if (!(e instanceof ApiError) || e.status !== 409) return false;
	return (e.problem as { code?: unknown } | undefined)?.code === NEEDS_MANUAL_CLIENT;
}

/** The problem `code` of a 502 whose detail is the MCP server's own error_description. */
export const OAUTH_REFUSED = 'oauth_refused';

/** OAuth error codes where the same request will be refused again: retrying cannot help. */
const NO_RETRY_OAUTH_ERRORS = new Set(['invalid_redirect_uri', 'invalid_client_metadata']);

/**
 * Fixed text for a failed connect, by status, except one case: a 502 coded
 * oauth_refused carries the MCP server's own words (the API strips and caps
 * them), shown as "The MCP server said: ...". It is returned as a plain string
 * and the tab renders it as text, so markup in it stays inert.
 */
export function connectErrorText(e: unknown): string {
	if (e instanceof ApiError) {
		const p = e.problem as { code?: unknown; detail?: unknown; oauth_error?: unknown } | undefined;
		if (e.status === 502 && p?.code === OAUTH_REFUSED && typeof p.detail === 'string' && p.detail.trim() !== '') {
			const said = `The MCP server said: ${p.detail.trim()}`;
			return typeof p.oauth_error === 'string' && NO_RETRY_OAUTH_ERRORS.has(p.oauth_error) ? said : `${said} Try again later.`;
		}
		if (e.status === 403) return 'You do not have permission to connect this project’s MCP servers.';
		if (e.status === 404) return 'That server is already gone.';
		if (e.status === 409) return 'That server cannot be connected right now. Reload and try again.';
		if (e.status === 422) return 'This server does not use OAuth, or its address is not allowed.';
		if (e.status === 502) return 'The server’s sign-in could not be set up. Try again later.';
		if (e.status === 503) return 'Sign-in for MCP servers is not set up on this Huddle yet.';
	}
	return 'Could not start the sign-in. Please try again.';
}

/**
 * Finish a paste-back sign-in (a server whose oauth_callback is loopback): POST
 * .../oauth/complete with the address the browser showed after signing in. The
 * address carries the authorization code, so it is sent once and not kept.
 */
export async function completeMcpOAuth(
	client: ApiClient = createApiClient(),
	projectID: string,
	serverID: string,
	pastedUrl: string
): Promise<McpServer> {
	const { data, error, response } = await client.POST(MCP_COMPLETE_PATH, {
		params: { path: { projectID, serverID } },
		body: { url: pastedUrl }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${serversPath(projectID)}/${serverID}/oauth/complete`, problemOf(error));
	return data.server;
}

/**
 * Text for a failed paste-back finish. The server's own detail is a fixed
 * sentence (expired, someone else's, not the loopback address) or, for
 * code oauth_refused, the provider's refusal as plain text; either is shown as
 * text only. It never carries the pasted address.
 */
export function completeErrorText(e: unknown): string {
	if (e instanceof ApiError) {
		const p = e.problem as { code?: unknown; detail?: unknown } | undefined;
		const detail = typeof p?.detail === 'string' ? p.detail.trim() : '';
		if (p?.code === OAUTH_REFUSED && detail !== '') return `The MCP server said: ${detail}`;
		if (detail !== '' && [403, 410, 422, 502].includes(e.status)) return detail.charAt(0).toUpperCase() + detail.slice(1) + (/[.!?]$/.test(detail) ? '' : '.');
		if (e.status === 403) return 'You do not have permission to connect this project’s MCP servers.';
		if (e.status === 404) return 'That server is already gone.';
	}
	return 'Could not finish the sign-in. Please try again.';
}

export const MCP_OVERRIDE_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}/override' satisfies keyof paths;

/**
 * A project's choice about an inherited server (IMM-2745): off stores the
 * choice not to use it, on clears it so the project uses the server as its
 * tier set it. Returns the server as the project's list shows it.
 */
export async function setMcpOverride(
	client: ApiClient = createApiClient(),
	projectID: string,
	serverID: string,
	enabled: boolean
): Promise<McpServer> {
	if (enabled) {
		const { data, error, response } = await client.DELETE(MCP_OVERRIDE_PATH, { params: { path: { projectID, serverID } } });
		if (!response.ok || !data) throw new ApiError(response.status, `DELETE ${serversPath(projectID)}/${serverID}/override`, problemOf(error));
		return data.server;
	}
	const { data, error, response } = await client.PUT(MCP_OVERRIDE_PATH, {
		params: { path: { projectID, serverID } },
		body: { enabled: false }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${serversPath(projectID)}/${serverID}/override`, problemOf(error));
	return data.server;
}

export const MCP_TOOLS_PATH = '/api/v1/projects/{projectID}/mcp-servers/{serverID}/tools' satisfies keyof paths;

/** A server's tools and the project's choice of them (IMM-2870). */
export type McpToolsView = components['schemas']['ProjectMCPToolsBody'];

/**
 * The server's tools as it lists them now, and which the project's sessions
 * load: GET .../mcp-servers/{serverID}/tools (ProjectMCPServers: Read). A
 * server that cannot be listed still answers 200, with tools_error in fixed
 * words and the selection.
 */
export async function getMcpTools(client: ApiClient = createApiClient(), projectID: string, serverID: string): Promise<McpToolsView> {
	const { data, error, response } = await client.GET(MCP_TOOLS_PATH, { params: { path: { projectID, serverID } } });
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${serversPath(projectID)}/${serverID}/tools`, problemOf(error));
	return data;
}

/**
 * Choose the tools the project's sessions load: PUT .../tools (Patch).
 * `null` is All tools (clears the choice); a list is exactly those names.
 */
export async function setMcpTools(
	client: ApiClient = createApiClient(),
	projectID: string,
	serverID: string,
	tools: string[] | null
): Promise<McpToolsView> {
	const { data, error, response } = await client.PUT(MCP_TOOLS_PATH, {
		params: { path: { projectID, serverID } },
		body: tools === null ? { all: true } : { all: false, tools }
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PUT ${serversPath(projectID)}/${serverID}/tools`, problemOf(error));
	return data;
}
