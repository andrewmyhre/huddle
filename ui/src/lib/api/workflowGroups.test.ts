import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import { workflowGroupErrorText, workflowGroupsRegistry } from './workflowGroups';

const W = '11111111-1111-4111-8111-111111111111';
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
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);

describe('the workflow groups registry client (IMM-3170)', () => {
	it('lists, creates, patches and removes over the group routes', async () => {
		const a = answering(json(200, { groups: [{ id: 'g1' }], group: { id: 'g1' } }));
		const reg = workflowGroupsRegistry('acme', W, a.client);
		expect(await reg.list()).toEqual([{ id: 'g1' }]);
		await reg.create({ label: 'Plan', color: 'blue' });
		await reg.patch('g1', { label: 'Build' });
		await reg.remove('g1');
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			`GET /api/v1/orgs/acme/workflows/${W}/groups`,
			`POST /api/v1/orgs/acme/workflows/${W}/groups`,
			`PATCH /api/v1/orgs/acme/workflows/${W}/groups/g1`,
			`DELETE /api/v1/orgs/acme/workflows/${W}/groups/g1`
		]);
		expect(await a.seen[1].json()).toEqual({ label: 'Plan', color: 'blue' });
		expect(await a.seen[2].json()).toEqual({ label: 'Build' });
	});

	it('reads a null list as empty', async () => {
		expect(await workflowGroupsRegistry('acme', W, answering(json(200, { groups: null })).client).list()).toEqual([]);
	});

	it('throws an ApiError carrying the status', async () => {
		const reg = workflowGroupsRegistry('acme', W, answering(json(422, { detail: 'nope' })).client);
		await expect(reg.list()).rejects.toMatchObject({ status: 422 });
		await expect(reg.create({ label: 'x' })).rejects.toMatchObject({ status: 422 });
		await expect(reg.patch('g1', {})).rejects.toMatchObject({ status: 422 });
		await expect(reg.remove('g1')).rejects.toMatchObject({ status: 422 });
	});

	it('words failures by status', () => {
		expect(workflowGroupErrorText(problem(422, 'label must not be blank'))).toBe('That group was not saved: label must not be blank');
		expect(workflowGroupErrorText(problem(422))).toContain('refused');
		expect(workflowGroupErrorText(problem(403), 'delete')).toBe('You do not have permission to delete this workflow’s groups.');
		expect(workflowGroupErrorText(problem(404))).toContain('already gone');
		expect(workflowGroupErrorText(problem(500))).toContain('500');
		expect(workflowGroupErrorText(new Error('x'))).toContain('Something went wrong');
	});
});
