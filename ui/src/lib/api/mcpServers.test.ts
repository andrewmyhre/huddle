import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import {
	connectErrorText,
	completeErrorText,
	completeMcpOAuth,
	connectMcpServer,
	createMcpServer,
	deleteMcpServer,
	disconnectMcpServer,
	listMcpServers,
	needsManualClient,
	getMcpTools,
	patchMcpServer,
	setMcpClient,
	setMcpTools
} from './mcpServers';

const P = 'p1';
const S = '11111111-1111-4111-8111-111111111111';
const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

function answering(res: Response) {
	const seen: Request[] = [];
	const fetch = vi.fn(async (input: Request) => {
		seen.push(input);
		return res;
	}) as unknown as typeof globalThis.fetch;
	return { client: createApiClient({ baseUrl: 'https://huddle.test', fetch }), seen };
}

describe('the MCP server client', () => {
	it('lists, creates, patches and deletes at the registry routes', async () => {
		let a = answering(json(200, { servers: [{ id: S }] }));
		expect(await listMcpServers(a.client, P)).toEqual([{ id: S }]);
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers`);

		a = answering(json(201, { server: { id: S } }));
		await createMcpServer(a.client, P, { name: 'm', url: 'https://x.example/mcp', transport: 'http', auth_kind: 'oauth', oauth_callback: 'web', enabled: true });
		expect(a.seen[0].method).toBe('POST');
		expect(await a.seen[0].json()).toMatchObject({ name: 'm', auth_kind: 'oauth' });

		a = answering(json(200, { server: { id: S, enabled: false } }));
		expect((await patchMcpServer(a.client, P, S, { enabled: false })).enabled).toBe(false);
		expect(a.seen[0].method).toBe('PATCH');
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}`);

		a = answering(new Response(null, { status: 204 }));
		await deleteMcpServer(a.client, P, S);
		expect(a.seen[0].method).toBe('DELETE');
	});

	it('throws an ApiError carrying the 422 problem', async () => {
		const a = answering(json(422, { status: 422, title: 'Unprocessable', detail: 'host is private' }));
		await expect(createMcpServer(a.client, P, { name: 'm', url: 'https://x', transport: 'http', auth_kind: 'oauth', oauth_callback: 'web', enabled: true })).rejects.toMatchObject({
			status: 422,
			problem: { detail: 'host is private' }
		});
	});

	it('connect posts to .../connect and returns the authorize url (assumed shape)', async () => {
		const a = answering(json(200, { authorize_url: 'https://auth.example/authorize?x=1' }));
		expect(await connectMcpServer(a.client, P, S)).toEqual({ authorize_url: 'https://auth.example/authorize?x=1' });
		expect(a.seen[0].method).toBe('POST');
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}/connect`);
		expect(await a.seen[0].json()).toEqual({});
		const w = answering(json(200, { authorize_url: 'https://auth.example/a', expires_in: 600 }));
		await connectMcpServer(w.client, P, S, { allow_write: true });
		expect(await w.seen[0].json()).toEqual({ allow_write: true });
	});

	it('connect without an authorize url is an error, not a navigation', async () => {
		const a = answering(json(200, {}));
		await expect(connectMcpServer(a.client, P, S)).rejects.toBeInstanceOf(ApiError);
	});

	it.each([400, 409, 422, 500, 502])('connect on a %i is an error even if the body carries an authorize url', async (status) => {
		const a = answering(json(status, { authorize_url: 'https://x.example/a' }));
		await expect(connectMcpServer(a.client, P, S)).rejects.toMatchObject({ status });
	});

	it('disconnect posts to .../disconnect', async () => {
		const a = answering(new Response(null, { status: 204 }));
		await disconnectMcpServer(a.client, P, S);
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}/disconnect`);
		const bad = answering(json(409, { status: 409, title: 'Conflict' }));
		await expect(disconnectMcpServer(bad.client, P, S)).rejects.toMatchObject({ status: 409 });
	});

	it('setMcpClient patches .../oauth-client with client_id and client_secret, leaving the secret out when blank', async () => {
		let a = answering(new Response(null, { status: 200 }));
		await setMcpClient(a.client, P, S, { client_id: 'abc', client_secret: 's3' });
		expect(a.seen[0].method).toBe('PATCH');
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}/oauth-client`);
		expect(await a.seen[0].json()).toEqual({ client_id: 'abc', client_secret: 's3' });
		a = answering(new Response(null, { status: 200 }));
		await setMcpClient(a.client, P, S, { client_id: 'abc' });
		expect(await a.seen[0].json()).toEqual({ client_id: 'abc' });
		const bad = answering(json(422, { status: 422, title: 'x' }));
		await expect(setMcpClient(bad.client, P, S, { client_id: '' })).rejects.toMatchObject({ status: 422 });
	});

	it('needsManualClient reads the problem code, only on a 4xx ApiError', () => {
		expect(needsManualClient(new ApiError(409, 'POST x', { code: 'needs_manual_client' } as never))).toBe(true);
		expect(needsManualClient(new ApiError(422, 'POST x', { code: 'needs_manual_client' } as never))).toBe(false);
		expect(needsManualClient(new ApiError(409, 'POST x', { code: 'other' } as never))).toBe(false);
		expect(needsManualClient(new ApiError(500, 'POST x', { code: 'needs_manual_client' } as never))).toBe(false);
		expect(needsManualClient(new ApiError(409, 'POST x'))).toBe(false);
		expect(needsManualClient(new Error('x'))).toBe(false);
	});
});

describe('connectErrorText', () => {
	const refused = (oauth_error: string, detail = 'Request it at https://x.test/s.') =>
		new ApiError(502, 'POST x', { status: 502, code: 'oauth_refused', oauth_error, detail } as never);

	it('shows the MCP server\'s own words', () => {
		expect(connectErrorText(refused('server_error'))).toBe('The MCP server said: Request it at https://x.test/s. Try again later.');
	});

	it.each(['invalid_redirect_uri', 'invalid_client_metadata'])('does not suggest trying again for %s', (code) => {
		const t = connectErrorText(refused(code));
		expect(t).toBe('The MCP server said: Request it at https://x.test/s.');
		expect(t).not.toMatch(/try again/i);
	});

	it('keeps the fixed text for a 502 without the code or with no text', () => {
		const fixed = 'The server’s sign-in could not be set up. Try again later.';
		expect(connectErrorText(new ApiError(502, 'POST x', { status: 502, detail: 'upstream said: x' } as never))).toBe(fixed);
		expect(connectErrorText(refused('x', '  '))).toBe(fixed);
		expect(connectErrorText(new ApiError(500, 'POST x', { code: 'oauth_refused', detail: 'x' } as never))).not.toContain('MCP server said');
	});
});

describe('the paste-back finish (IMM-2708)', () => {
	it('posts the address to .../oauth/complete and returns the server', async () => {
		const a = answering(json(200, { server: { id: S, status: 'connected' } }));
		const got = await completeMcpOAuth(a.client, P, S, 'http://127.0.0.1:33418/callback?code=c&state=s');
		expect(got).toMatchObject({ id: S, status: 'connected' });
		expect(a.seen[0].method).toBe('POST');
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}/oauth/complete`);
		expect(await a.seen[0].json()).toEqual({ url: 'http://127.0.0.1:33418/callback?code=c&state=s' });
	});

	it('throws an ApiError that never carries the pasted address in its message', async () => {
		const bad = answering(json(410, { status: 410, title: 'Gone', detail: 'x', code: 'expired' }));
		const err = await completeMcpOAuth(bad.client, P, S, 'http://127.0.0.1:33418/callback?code=SECRETCODE&state=s').catch((e) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err.status).toBe(410);
		expect(String(err.message)).not.toContain('SECRETCODE');
	});

	it('shows the server\'s fixed sentence, or the provider\'s words as text', () => {
		const e = (status: number, body: object) => new ApiError(status, 'POST x', { status, title: 't', ...body } as never);
		expect(completeErrorText(e(410, { detail: 'this sign-in has expired or was already used: start it again with Connect' }))).toBe(
			'This sign-in has expired or was already used: start it again with Connect.'
		);
		expect(completeErrorText(e(422, { code: 'oauth_refused', oauth_error: 'access_denied', detail: 'The user said no' }))).toBe(
			'The MCP server said: The user said no'
		);
		expect(completeErrorText(e(500, {}))).toBe('Could not finish the sign-in. Please try again.');
		expect(completeErrorText(new Error('x'))).toBe('Could not finish the sign-in. Please try again.');
	});
});

describe('the MCP tool selection client (IMM-2870)', () => {
	it('reads the tools and the choice with GET .../tools', async () => {
		const a = answering(json(200, { all: false, selected: ['a'], tools: [{ name: 'a' }, { name: 'b' }] }));
		const got = await getMcpTools(a.client, P, S);
		expect(got.selected).toEqual(['a']);
		expect(got.tools?.map((t) => t.name)).toEqual(['a', 'b']);
		expect(a.seen[0].method).toBe('GET');
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}/tools`);
	});

	it('PUTs a list as all false and null as all true', async () => {
		let a = answering(json(200, { all: false, selected: ['a', 'b'] }));
		await setMcpTools(a.client, P, S, ['a', 'b']);
		expect(a.seen[0].method).toBe('PUT');
		expect(new URL(a.seen[0].url).pathname).toBe(`/api/v1/projects/${P}/mcp-servers/${S}/tools`);
		expect(await a.seen[0].json()).toEqual({ all: false, tools: ['a', 'b'] });

		a = answering(json(200, { all: true, selected: [] }));
		await setMcpTools(a.client, P, S, null);
		expect(await a.seen[0].json()).toEqual({ all: true });
	});

	it('throws an ApiError with the status on a refusal', async () => {
		for (const call of [(c: ReturnType<typeof answering>['client']) => getMcpTools(c, P, S), (c: ReturnType<typeof answering>['client']) => setMcpTools(c, P, S, ['a'])]) {
			const a = answering(json(422, { title: 'Unprocessable', detail: 'select at least one tool, or all tools' }));
			await expect(call(a.client)).rejects.toMatchObject({ status: 422 });
		}
		const a = answering(json(404, { title: 'Not Found' }));
		await expect(getMcpTools(a.client, P, S)).rejects.toBeInstanceOf(ApiError);
	});
});
