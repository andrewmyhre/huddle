import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import { workflowErrorText, workflowStepOptions, workflowsRegistry } from './workflows';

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

describe('the workflows registry client (IMM-2028)', () => {
	it('lists, reads, creates, patches and removes over the organization routes, with the verbs the server declares', async () => {
		const a = answering(json(200, { workflows: [{ id: W }], workflow: { id: W, name: 'Issue flow' } }));
		const reg = workflowsRegistry('acme', a.client);
		expect(await reg.list()).toEqual([{ id: W }]);
		expect(await reg.get(W)).toEqual({ id: W, name: 'Issue flow' });
		await reg.create({ name: 'Issue flow', description: 'd' });
		await reg.patch(W, { name: 'Renamed' });
		await reg.remove(W);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			'GET /api/v1/orgs/acme/workflows',
			`GET /api/v1/orgs/acme/workflows/${W}`,
			'POST /api/v1/orgs/acme/workflows',
			`PATCH /api/v1/orgs/acme/workflows/${W}`,
			`DELETE /api/v1/orgs/acme/workflows/${W}`
		]);
		expect(await a.seen[2].json()).toEqual({ name: 'Issue flow', description: 'd' });
		// A patch sends only what changed: the description is not in a rename.
		expect(await a.seen[3].json()).toEqual({ name: 'Renamed' });
	});

	it('reads a null list as empty', async () => {
		const a = answering(json(200, { workflows: null }));
		expect(await workflowsRegistry('acme', a.client).list()).toEqual([]);
	});

	it('throws an ApiError carrying the problem body on a refusal, for every call', async () => {
		const a = answering(json(409, { type: 'about:blank', detail: 'taken' }));
		const reg = workflowsRegistry('acme', a.client);
		for (const call of [() => reg.list(), () => reg.get(W), () => reg.create({ name: 'x' }), () => reg.patch(W, {}), () => reg.remove(W)]) {
			const e = await call().then(
				() => null,
				(x) => x
			);
			expect(e).toBeInstanceOf(ApiError);
			expect(e.status).toBe(409);
			expect(e.problem).toMatchObject({ detail: 'taken' });
		}
	});
});

describe('workflowStepOptions (IMM-3107)', () => {
	it('reads the names from the organization route and keeps nothing else', async () => {
		const a = answering(json(200, { skills: [{ name: 'review', id: 'x' }], profiles: [{ name: 'fast' }] }));
		expect(await workflowStepOptions(W, a.client)).toEqual({ skills: ['review'], profiles: ['fast'] });
		expect(path(a.seen[0])).toBe(`/api/v1/orgs/${W}/workflow-step-options`);
	});

	it('throws an ApiError carrying the status on a refusal', async () => {
		const a = answering(json(403, { title: 'Forbidden' }));
		await expect(workflowStepOptions(W, a.client)).rejects.toMatchObject({ status: 403 });
	});
});

describe('workflowErrorText', () => {
	it('words each status, carrying the server text for 422 and 409', () => {
		expect(workflowErrorText(problem(422, 'name must not be blank'))).toBe('That workflow was not saved: name must not be blank');
		expect(workflowErrorText(problem(422))).toContain('the server refused its fields');
		expect(workflowErrorText(problem(409, 'a workflow with that name already exists in this organization'))).toBe('a workflow with that name already exists in this organization');
		expect(workflowErrorText(problem(409))).toBe('A workflow with that name already exists in this organization.');
		expect(workflowErrorText(problem(403), 'delete')).toBe('You do not have permission to delete this organization’s workflows.');
		expect(workflowErrorText(problem(404))).toBe('That workflow is already gone.');
		expect(workflowErrorText(problem(500, 'boom'))).toBe('boom');
		expect(workflowErrorText(problem(500))).toBe('The server refused that (500). Please try again.');
		expect(workflowErrorText(new Error('x'))).toBe('Something went wrong. Please try again.');
	});
});
