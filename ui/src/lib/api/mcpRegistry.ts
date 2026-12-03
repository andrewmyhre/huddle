import { ApiError, createApiClient, projectPath, type ApiClient } from './index';
import {
	listMcpServers,
	createMcpServer,
	patchMcpServer,
	deleteMcpServer,
	connectMcpServer,
	disconnectMcpServer,
	setMcpClient,
	completeMcpOAuth,
	type McpServer,
	type CreateMcpServerInput,
	type PatchMcpServerInput
} from './mcpServers';

/**
 * Which registry a settings tab edits (IMM-2745). A project's own servers are
 * the default; an organization's and the installation's use the tier routes
 * of IMM-2742, the same operations over another path:
 *
 *   /api/v1/projects/{projectID}/mcp-servers   project
 *   /api/v1/orgs/{orgID}/mcp-servers           organization (OrganizationMCPServers)
 *   /api/v1/admin/mcp-servers                  install (InstallMCPServers, global Admin)
 *
 * One connection serves everyone a tier reaches, so the connect dialog's
 * warning (mcpConnectWarning) changes with the tier. Header servers exist at
 * the project tier only: a header's secret has no store above the project yet.
 */
export type McpScope = { tier: 'project'; id: string } | { tier: 'organization'; id: string } | { tier: 'install' };

/** The tiers a project inherits, which its own tab cannot edit. */
export type McpTier = McpServer['tier'];

/** The base path of a scope's registry. */
export function mcpScopePath(scope: McpScope): string {
	if (scope.tier === 'project') return `${projectPath(scope.id)}/mcp-servers`;
	if (scope.tier === 'organization') return `/api/v1/orgs/${encodeURIComponent(scope.id)}/mcp-servers`;
	return '/api/v1/admin/mcp-servers';
}

/**
 * The text of the shared-connection warning in the connect dialog: who acts as
 * the account being connected, per tier. `host` is the MCP server's host. The
 * account is whichever one the person signs in with on that host, which Huddle
 * cannot see (it is not the Huddle sign-in), so the text names the host and
 * tells the person to use a service account.
 */
export function mcpConnectWarning(tier: 'project' | 'organization' | 'install', host: string): string {
	if (tier === 'organization')
		return `Every member of this organization will act as you on ${host}, in every project of the organization. Their sessions get your access and your data there, and the host’s audit trail shows you.`;
	if (tier === 'install') {
		return `Every user of this installation will act as the account you sign in with on ${host}, in every organization and project. Their sessions get that account’s access and data, and the host’s audit trail shows it. Connect a dedicated service account, never a personal one.`;
	}
	return `Every member’s sessions in this project will act as you on ${host}.`;
}

type Problem = ConstructorParameters<typeof ApiError>[2];
const problemOf = (error: unknown): Problem => (error && typeof error === 'object' ? (error as Problem) : undefined);
type Json = Record<string, unknown>;

/**
 * The registry operations over one scope. The three tiers share their shapes,
 * so this is one function over a path rather than three clients; the project
 * routes keep their own typed functions above, which this uses for the project
 * tier so nothing about them changes.
 */
export interface McpRegistry {
	path: string;
	list(): Promise<McpServer[]>;
	create(input: CreateMcpServerInput | Json): Promise<McpServer>;
	patch(serverID: string, input: PatchMcpServerInput | Json): Promise<McpServer>;
	remove(serverID: string): Promise<void>;
	connect(serverID: string, opts?: { allow_write?: boolean }): Promise<{ authorize_url: string }>;
	disconnect(serverID: string): Promise<void>;
	setClient(serverID: string, input: { client_id: string; client_secret?: string }): Promise<void>;
	complete(serverID: string, pastedUrl: string): Promise<McpServer>;
}

export function mcpRegistry(scope: McpScope, client?: ApiClient): McpRegistry {
	if (scope.tier === 'project') {
		const id = scope.id;
		return {
			path: mcpScopePath(scope),
			list: () => listMcpServers(client, id),
			create: (i) => createMcpServer(client, id, i as CreateMcpServerInput),
			patch: (s, i) => patchMcpServer(client, id, s, i as PatchMcpServerInput),
			remove: (s) => deleteMcpServer(client, id, s),
			connect: (s, o) => connectMcpServer(client, id, s, o),
			disconnect: (s) => disconnectMcpServer(client, id, s),
			setClient: (s, i) => setMcpClient(client, id, s, i),
			complete: (s, u) => completeMcpOAuth(client, id, s, u)
		};
	}
	// The tier routes are typed separately by the generator; the shapes are the
	// project's, so one untyped call per verb keeps this to a single place.
	const base = scope.tier === 'organization' ? '/api/v1/orgs/{orgID}/mcp-servers' : '/api/v1/admin/mcp-servers';
	const params = (serverID?: string) => ({
		path: { ...(scope.tier === 'organization' ? { orgID: scope.id } : {}), ...(serverID ? { serverID } : {}) }
	});
	const path = mcpScopePath(scope);
	// eslint-disable-next-line @typescript-eslint/no-explicit-any
	const c = (client ?? createApiClient()) as any;
	const one = `${base}/{serverID}`;
	const fail = (what: string, response: Response, error: unknown) => new ApiError(response.status, `${what} ${path}`, problemOf(error));
	return {
		path,
		async list() {
			const { data, error, response } = await c.GET(base, { params: params() });
			if (!response.ok || !data) throw fail('GET', response, error);
			return data.servers as McpServer[];
		},
		async create(input) {
			const { data, error, response } = await c.POST(base, { params: params(), body: input });
			if (!response.ok || !data) throw fail('POST', response, error);
			return data.server as McpServer;
		},
		async patch(serverID, input) {
			const { data, error, response } = await c.PATCH(one, { params: params(serverID), body: input });
			if (!response.ok || !data) throw fail('PATCH', response, error);
			return data.server as McpServer;
		},
		async remove(serverID) {
			const { error, response } = await c.DELETE(one, { params: params(serverID) });
			if (!response.ok) throw fail('DELETE', response, error);
		},
		async connect(serverID, opts = {}) {
			const { data, error, response } = await c.POST(`${one}/connect`, {
				params: params(serverID),
				body: opts.allow_write ? { allow_write: true } : {}
			});
			if (!response.ok || typeof data?.authorize_url !== 'string') throw fail('POST connect', response, error);
			return { authorize_url: data.authorize_url as string };
		},
		async disconnect(serverID) {
			const { error, response } = await c.POST(`${one}/disconnect`, { params: params(serverID) });
			if (!response.ok) throw fail('POST disconnect', response, error);
		},
		async setClient(serverID, input) {
			const { error, response } = await c.PATCH(`${one}/oauth-client`, { params: params(serverID), body: input });
			if (!response.ok) throw fail('PATCH oauth-client', response, error);
		},
		async complete(serverID, pastedUrl) {
			const { data, error, response } = await c.POST(`${one}/oauth/complete`, { params: params(serverID), body: { url: pastedUrl } });
			if (!response.ok || !data) throw fail('POST oauth/complete', response, error);
			return data.server as McpServer;
		}
	};
}

