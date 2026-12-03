import { describe, expect, it, vi } from 'vitest';
import { createApiClient } from './index';
import { mcpConnectWarning, mcpRegistry, mcpScopePath } from './mcpRegistry';
import { setMcpOverride } from './mcpServers';

const S = '11111111-1111-4111-8111-111111111111';
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

function answering(res: Response) {
	const seen: Request[] = [];
	const fetch = vi.fn(async (input: Request) => {
		seen.push(input);
		return res.clone();
	}) as unknown as typeof globalThis.fetch;
	return { client: createApiClient({ baseUrl: 'https://huddle.test', fetch }), seen };
}
const path = (r: Request) => new URL(r.url).pathname;

describe('the registry client over a scope (IMM-2745)', () => {
	it('names each tier’s base path', () => {
		expect(mcpScopePath({ tier: 'project', id: 'p1' })).toBe('/api/v1/projects/p1/mcp-servers');
		expect(mcpScopePath({ tier: 'organization', id: 'acme' })).toBe('/api/v1/orgs/acme/mcp-servers');
		expect(mcpScopePath({ tier: 'install' })).toBe('/api/v1/admin/mcp-servers');
	});

	it('calls the organization routes for every operation', async () => {
		const a = answering(json(200, { servers: [{ id: S }], server: { id: S }, authorize_url: 'https://auth.example/a' }));
		const reg = mcpRegistry({ tier: 'organization', id: 'acme' }, a.client);
		expect(await reg.list()).toEqual([{ id: S }]);
		await reg.create({ name: 'wiki', url: 'https://x.example/mcp' });
		await reg.patch(S, { enabled: false });
		await reg.connect(S, { allow_write: true });
		await reg.disconnect(S);
		await reg.setClient(S, { client_id: 'c' });
		await reg.complete(S, 'http://127.0.0.1:33418/callback?code=1');
		await reg.remove(S);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			'GET /api/v1/orgs/acme/mcp-servers',
			'POST /api/v1/orgs/acme/mcp-servers',
			`PATCH /api/v1/orgs/acme/mcp-servers/${S}`,
			`POST /api/v1/orgs/acme/mcp-servers/${S}/connect`,
			`POST /api/v1/orgs/acme/mcp-servers/${S}/disconnect`,
			`PATCH /api/v1/orgs/acme/mcp-servers/${S}/oauth-client`,
			`POST /api/v1/orgs/acme/mcp-servers/${S}/oauth/complete`,
			`DELETE /api/v1/orgs/acme/mcp-servers/${S}`
		]);
		expect(await a.seen[3].json()).toEqual({ allow_write: true });
	});

	it('calls the admin routes, with no organization in the path, for the install tier', async () => {
		const a = answering(json(200, { servers: [], server: { id: S }, authorize_url: 'https://auth.example/a' }));
		const reg = mcpRegistry({ tier: 'install' }, a.client);
		await reg.list();
		await reg.connect(S);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual(['GET /api/v1/admin/mcp-servers', `POST /api/v1/admin/mcp-servers/${S}/connect`]);
		expect(await a.seen[1].json()).toEqual({});
	});

	it('throws an ApiError carrying the problem, from a tier route', async () => {
		const a = answering(json(403, { status: 403, title: 'Forbidden', detail: 'no' }));
		await expect(mcpRegistry({ tier: 'install' }, a.client).list()).rejects.toMatchObject({ status: 403, problem: { detail: 'no' } });
		const b = answering(json(200, { nothing: true }));
		await expect(mcpRegistry({ tier: 'organization', id: 'x' }, b.client).connect(S)).rejects.toMatchObject({ status: 200 });
	});

	it('keeps the project tier on the project routes', async () => {
		const a = answering(json(200, { servers: [] }));
		await mcpRegistry({ tier: 'project', id: 'p1' }, a.client).list();
		expect(path(a.seen[0])).toBe('/api/v1/projects/p1/mcp-servers');
	});
});

describe('setMcpOverride (IMM-2745)', () => {
	it('PUTs enabled false to turn a server off for the project', async () => {
		const a = answering(json(200, { server: { id: S, override_enabled: false } }));
		const out = await setMcpOverride(a.client, 'p1', S, false);
		expect(`${a.seen[0].method} ${path(a.seen[0])}`).toBe(`PUT /api/v1/projects/p1/mcp-servers/${S}/override`);
		expect(await a.seen[0].json()).toEqual({ enabled: false });
		expect(out.override_enabled).toBe(false);
	});

	it('DELETEs the choice to turn it back on', async () => {
		const a = answering(json(200, { server: { id: S } }));
		await setMcpOverride(a.client, 'p1', S, true);
		expect(`${a.seen[0].method} ${path(a.seen[0])}`).toBe(`DELETE /api/v1/projects/p1/mcp-servers/${S}/override`);
	});

	it('throws the problem on a refusal', async () => {
		const a = answering(json(404, { status: 404, title: 'Not Found', detail: 'no such MCP server' }));
		await expect(setMcpOverride(a.client, 'p1', S, false)).rejects.toMatchObject({ status: 404 });
	});
});

describe('the shared-connection warning (IMM-2745)', () => {
	it('widens by tier: project members, organization members in every project, every user of the installation', () => {
		const p = mcpConnectWarning('project', 'h.example');
		const o = mcpConnectWarning('organization', 'h.example');
		const i = mcpConnectWarning('install', 'h.example');
		expect(p).toBe('Every member’s sessions in this project will act as you on h.example.');
		expect(o).toContain('Every member of this organization will act as you on h.example, in every project of the organization.');
		expect(i).toContain('Every user of this installation will act as the account you sign in with on h.example, in every organization and project.');
		expect(i).toContain('dedicated service account, never a personal one');
		expect(new Set([p, o, i]).size).toBe(3);
	});
});
