import { ApiError, createApiClient, type ApiClient } from './index';
import type { components, paths } from './openapi';

/**
 * The signed-in user's own MCP servers (IMM-2750): the client the account page's Connections section calls, over the
 * personal routes of IMM-2746 (/api/v1/me/mcp-servers, keyed by the session's subject; another user's server is a 404).
 * The wire shapes are the project routes', so the sign-in error text and the manual-client check are shared with
 * the project client rather than copied.
 */
export { needsManualClient, connectErrorText, completeErrorText } from './mcpServers';
export type McpServer = components['schemas']['ProjectMCPServer'];
export type CreateMcpServerInput = components['schemas']['CreatePersonalMCPServerInputBody'];
export type PatchMcpServerInput = components['schemas']['PatchPersonalMCPServerInputBody'];

export const ME_MCP_SERVERS_PATH = '/api/v1/me/mcp-servers' satisfies keyof paths;
export const ME_MCP_SERVER_PATH = '/api/v1/me/mcp-servers/{serverID}' satisfies keyof paths;
export const ME_MCP_OAUTH_CLIENT_PATH = '/api/v1/me/mcp-servers/{serverID}/oauth-client' satisfies keyof paths;
export const ME_MCP_CONNECT_PATH = '/api/v1/me/mcp-servers/{serverID}/connect' satisfies keyof paths;
export const ME_MCP_COMPLETE_PATH = '/api/v1/me/mcp-servers/{serverID}/oauth/complete' satisfies keyof paths;
export const ME_MCP_DISCONNECT_PATH = '/api/v1/me/mcp-servers/{serverID}/disconnect' satisfies keyof paths;

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);

/** The caller's servers by name: GET /api/v1/me/mcp-servers. */
export async function listMcpServers(client: ApiClient = createApiClient()): Promise<McpServer[]> {
	const { data, error, response } = await client.GET(ME_MCP_SERVERS_PATH);
	if (!response.ok || !data) throw new ApiError(response.status, `GET ${ME_MCP_SERVERS_PATH}`, problemOf(error));
	return data.servers;
}

/** Add a server: POST /me/mcp-servers. 422 carries the rule it broke, 409 a name in use or the limit of 10. */
export async function createMcpServer(client: ApiClient = createApiClient(), input: CreateMcpServerInput): Promise<McpServer> {
	const { data, error, response } = await client.POST(ME_MCP_SERVERS_PATH, {
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `POST ${ME_MCP_SERVERS_PATH}`, problemOf(error));
	return data.server;
}

/** Change a server: PATCH /me/mcp-servers/{serverID}. */
export async function patchMcpServer(
	client: ApiClient = createApiClient(),
	serverID: string,
	input: PatchMcpServerInput
): Promise<McpServer> {
	const { data, error, response } = await client.PATCH(ME_MCP_SERVER_PATH, {
		params: { path: { serverID } },
		body: input
	});
	if (!response.ok || !data) throw new ApiError(response.status, `PATCH ${ME_MCP_SERVERS_PATH}/${serverID}`, problemOf(error));
	return data.server;
}

/** Remove a server and its connection: DELETE /me/mcp-servers/{serverID}. */
export async function deleteMcpServer(client: ApiClient = createApiClient(), serverID: string): Promise<void> {
	const { error, response } = await client.DELETE(ME_MCP_SERVER_PATH, {
		params: { path: { serverID } }
	});
	if (!response.ok) throw new ApiError(response.status, `DELETE ${ME_MCP_SERVERS_PATH}/${serverID}`, problemOf(error));
}

/** Start a sign-in: POST .../connect. The answer is where to send the browser. */
export async function connectMcpServer(
	client: ApiClient = createApiClient(),
	serverID: string,
	opts: { allow_write?: boolean } = {}
): Promise<{ authorize_url: string }> {
	const { data, error, response } = await client.POST(ME_MCP_CONNECT_PATH, {
		params: { path: { serverID } },
		body: opts.allow_write ? { allow_write: true } : {}
	});
	const url = data?.authorize_url;
	if (!response.ok || typeof url !== 'string')
		throw new ApiError(response.status, `POST ${ME_MCP_SERVERS_PATH}/${serverID}/connect`, problemOf(error));
	return { authorize_url: url };
}

/** Drop the connection and revoke its tokens: POST .../disconnect. */
export async function disconnectMcpServer(client: ApiClient = createApiClient(), serverID: string): Promise<void> {
	const { error, response } = await client.POST(ME_MCP_DISCONNECT_PATH, {
		params: { path: { serverID } }
	});
	if (!response.ok) throw new ApiError(response.status, `POST ${ME_MCP_SERVERS_PATH}/${serverID}/disconnect`, problemOf(error));
}

/** Store a manual OAuth client for a server that has no dynamic registration. The secret is write-only. */
export async function setMcpClient(
	client: ApiClient = createApiClient(),
	serverID: string,
	input: { client_id: string; client_secret?: string }
): Promise<void> {
	const { error, response } = await client.PATCH(ME_MCP_OAUTH_CLIENT_PATH, {
		params: { path: { serverID } },
		body: input
	});
	if (!response.ok) throw new ApiError(response.status, `PATCH ${ME_MCP_SERVERS_PATH}/${serverID}/oauth-client`, problemOf(error));
}

/** Finish a paste-back sign-in with the address the browser showed; sent once and not kept. */
export async function completeMcpOAuth(client: ApiClient = createApiClient(), serverID: string, pastedUrl: string): Promise<McpServer> {
	const { data, error, response } = await client.POST(ME_MCP_COMPLETE_PATH, {
		params: { path: { serverID } },
		body: { url: pastedUrl }
	});
	if (!response.ok || !data)
		throw new ApiError(response.status, `POST ${ME_MCP_SERVERS_PATH}/${serverID}/oauth/complete`, problemOf(error));
	return data.server;
}
