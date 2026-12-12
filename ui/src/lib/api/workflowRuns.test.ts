import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import { workflowRunErrorText, workflowRunsRegistry } from './workflowRuns';

const R = '33333333-3333-4333-8333-333333333333';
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
const problem = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);

describe('the workflow runs registry client (IMM-3034)', () => {
	it('lists, starts, reads and cancels over the project’s run routes, with the verbs the server declares', async () => {
		const a = answering(json(200, { runs: [{ id: R }], run: { id: R, status: 'pending' } }));
		const reg = workflowRunsRegistry('acme-app', a.client);
		expect(await reg.list({ workflowID: W, limit: 5, status: 'failed', before: '1_x' })).toEqual([{ id: R }]);
		await reg.start(W, { issue: 'IMM-1' });
		await reg.get(R);
		await reg.cancel(R);
		expect(a.seen.map((r) => `${r.method} ${new URL(r.url).pathname}${new URL(r.url).search}`)).toEqual([
			`GET /api/v1/projects/acme-app/workflow-runs?workflow_id=${W}&status=failed&limit=5&before=1_x`,
			'POST /api/v1/projects/acme-app/workflow-runs',
			`GET /api/v1/projects/acme-app/workflow-runs/${R}`,
			`POST /api/v1/projects/acme-app/workflow-runs/${R}/cancel`
		]);
		expect(await a.seen[1].json()).toEqual({ workflow_id: W, inputs: { issue: 'IMM-1' } });
	});

	it('lists the project’s workflows over the project route (IMM-3036)', async () => {
		const a = answering(json(200, { workflows: [{ id: W, name: 'Issue flow', inputs: [] }] }));
		expect(await workflowRunsRegistry('p', a.client).workflows()).toEqual([{ id: W, name: 'Issue flow', inputs: [] }]);
		expect(`${a.seen[0].method} ${new URL(a.seen[0].url).pathname}`).toBe('GET /api/v1/projects/p/workflows');
	});

	it('reads a null list as empty and starts without inputs', async () => {
		const a = answering(json(200, { runs: null, run: { id: R } }));
		const reg = workflowRunsRegistry('p', a.client);
		expect(await reg.list()).toEqual([]);
		await reg.start(W);
		expect(await a.seen[1].json()).toEqual({ workflow_id: W });
	});

	it('sends permission_mode only when one is given (IMM-3236)', async () => {
		const a = answering(json(200, { run: { id: R, permission_mode: 'auto' } }));
		const reg = workflowRunsRegistry('p', a.client);
		expect((await reg.start(W, {}, { permissionMode: 'auto' })).permission_mode).toBe('auto');
		await reg.start(W, {}, {});
		expect(await a.seen[0].json()).toEqual({ workflow_id: W, inputs: {}, permission_mode: 'auto' });
		expect(await a.seen[1].json()).toEqual({ workflow_id: W, inputs: {} });
	});

	it.each([403, 404, 409, 422, 500])('throws an ApiError carrying the status for a %i, on every call', async (status) => {
		const a = answering(json(status, { title: 't', detail: 'why' }));
		const reg = workflowRunsRegistry('p', a.client);
		for (const call of [() => reg.list(), () => reg.start(W), () => reg.get(R), () => reg.cancel(R)]) {
			await expect(call()).rejects.toMatchObject({ status });
		}
	});
});

describe('workflowRunErrorText', () => {
	it('shows the server’s words for a 422 and plain words for the rest', () => {
		expect(workflowRunErrorText(problem(422, 'required inputs are missing: issue'))).toBe('That run was not started: required inputs are missing: issue');
		expect(workflowRunErrorText(problem(409))).toBe('That run has already ended.');
		expect(workflowRunErrorText(problem(403), 'cancel')).toBe('You do not have permission to cancel workflow runs in this project.');
		expect(workflowRunErrorText(problem(404))).toBe('That workflow or run is gone.');
		expect(workflowRunErrorText(new Error('x'))).toBe('Something went wrong. Please try again.');
	});
});
