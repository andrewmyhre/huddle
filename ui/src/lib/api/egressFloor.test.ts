import { describe, expect, it, vi } from 'vitest';
import { ApiError, addEgressGrant, createApiClient, deleteEgressGrant, listEgressFloor, listEgressGrants } from './index';

const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

function answering(res: Response) {
	const seen: Request[] = [];
	const fetch = vi.fn(async (input: Request) => {
		seen.push(input);
		return res.clone();
	}) as unknown as typeof globalThis.fetch;
	return { client: createApiClient({ baseUrl: 'https://huddle.test', fetch }), seen };
}
const P = '33333333-3333-4333-8333-333333333333';
const G = '44444444-4444-4444-8444-444444444444';

describe('floor grant client (IMM-2915)', () => {
	it('lists a project\'s floor grants from the admin route (IMM-2916)', async () => {
		const { client, seen } = answering(json(200, { entries: [{ id: G, kind: 'namespace', namespace: 'kube-system', floor: true }] }));
		const out = await listEgressGrants(client, P);
		expect(out[0].id).toBe(G);
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/admin/projects/${P}/egress-grants`);
	});

	it('throws the status on a refused grant list (IMM-2916)', async () => {
		const { client } = answering(json(404, { title: 'x', status: 404 }));
		await expect(listEgressGrants(client, P)).rejects.toMatchObject({ status: 404 });
	});

	it('lists the floor from the admin route', async () => {
		const { client, seen } = answering(json(200, { namespaces: [{ name: 'kube-system', core: false, grantable: true, services: [] }] }));
		const out = await listEgressFloor(client);
		expect(out[0].name).toBe('kube-system');
		expect(seen[0].method).toBe('GET');
		expect(new URL(seen[0].url).pathname).toBe('/api/v1/admin/egress/floor');
	});

	it('throws the status on a refused list', async () => {
		const { client } = answering(json(403, { title: 'x', status: 403 }));
		await expect(listEgressFloor(client)).rejects.toMatchObject({ status: 403 });
	});

	it('posts a grant to the target project and returns the entry', async () => {
		const { client, seen } = answering(json(201, { entry: { id: G, kind: 'namespace', namespace: 'kube-system', floor: true } }));
		const out = await addEgressGrant(client, P, { namespace: 'kube-system' });
		expect(out.id).toBe(G);
		expect(seen[0].method).toBe('POST');
		expect(new URL(seen[0].url).pathname).toBe(`/api/v1/admin/projects/${P}/egress-grants`);
		expect(await seen[0].json()).toEqual({ namespace: 'kube-system' });
	});

	it('throws an ApiError carrying the reason on a 422', async () => {
		const { client } = answering(json(422, { title: 'x', status: 422, detail: 'core namespace' }));
		await expect(addEgressGrant(client, P, { namespace: 'huddle-go' })).rejects.toBeInstanceOf(ApiError);
	});

	it('deletes a grant by id, and throws when refused', async () => {
		const ok = answering(new Response(null, { status: 204 }));
		await deleteEgressGrant(ok.client, P, G);
		expect(ok.seen[0].method).toBe('DELETE');
		expect(new URL(ok.seen[0].url).pathname).toBe(`/api/v1/admin/projects/${P}/egress-grants/${G}`);
		const bad = answering(json(404, { title: 'x', status: 404 }));
		await expect(deleteEgressGrant(bad.client, P, G)).rejects.toMatchObject({ status: 404 });
	});
});
