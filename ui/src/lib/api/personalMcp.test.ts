import { describe, expect, it, vi } from 'vitest';
import { ApiError, type ApiClient } from './index';
import {
	completeMcpOAuth,
	connectMcpServer,
	createMcpServer,
	deleteMcpServer,
	disconnectMcpServer,
	listMcpServers,
	patchMcpServer,
	setMcpClient
} from './personalMcp';

// Every call goes to the personal routes (/api/v1/me/mcp-servers), never a project's: the module is mocked in the
// component tests, so this is where the paths are pinned.
const ok = { response: { ok: true, status: 200 }, data: { servers: [], server: { id: 's' }, authorize_url: 'https://a.example/x' } };
function fake(result: object = ok) {
	const fn = vi.fn(async () => result);
	return { client: { GET: fn, POST: fn, PATCH: fn, DELETE: fn } as unknown as ApiClient, fn };
}

describe('the personal MCP client (IMM-2750)', () => {
	it.each([
		['list', (c: ApiClient) => listMcpServers(c), '/api/v1/me/mcp-servers'],
		['create', (c: ApiClient) => createMcpServer(c, { name: 'my_x' } as never), '/api/v1/me/mcp-servers'],
		['patch', (c: ApiClient) => patchMcpServer(c, 's', { enabled: false }), '/api/v1/me/mcp-servers/{serverID}'],
		['delete', (c: ApiClient) => deleteMcpServer(c, 's'), '/api/v1/me/mcp-servers/{serverID}'],
		['connect', (c: ApiClient) => connectMcpServer(c, 's'), '/api/v1/me/mcp-servers/{serverID}/connect'],
		['disconnect', (c: ApiClient) => disconnectMcpServer(c, 's'), '/api/v1/me/mcp-servers/{serverID}/disconnect'],
		['oauth-client', (c: ApiClient) => setMcpClient(c, 's', { client_id: 'c' }), '/api/v1/me/mcp-servers/{serverID}/oauth-client'],
		[
			'complete',
			(c: ApiClient) => completeMcpOAuth(c, 's', 'http://127.0.0.1:33418/callback?code=c'),
			'/api/v1/me/mcp-servers/{serverID}/oauth/complete'
		]
	])('%s calls %s', async (_n, run, path) => {
		const { client, fn } = fake();
		await run(client);
		expect((fn.mock.calls[0] as unknown as [string])[0]).toBe(path);
	});

	it('turns a refusal into an ApiError carrying the problem text', async () => {
		const { client } = fake({ response: { ok: false, status: 409 }, error: { detail: 'limit of 10' } });
		await expect(createMcpServer(client, {} as never)).rejects.toMatchObject({ status: 409, problem: { detail: 'limit of 10' } });
		await expect(createMcpServer(client, {} as never)).rejects.toBeInstanceOf(ApiError);
	});
});
