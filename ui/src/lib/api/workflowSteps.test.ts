import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import { ANY_ANSWER, workflowStepErrorText, workflowStepsRegistry } from './workflowSteps';

const W = '11111111-1111-4111-8111-111111111111';
const S = '22222222-2222-4222-8222-222222222222';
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

describe('the workflow steps registry client (IMM-2029)', () => {
	it('lists, creates, patches and removes over the workflow’s step routes, with the verbs the server declares', async () => {
		const a = answering(json(200, { steps: [{ id: S }], step: { id: S, name: 'Code' } }));
		const reg = workflowStepsRegistry('acme', W, a.client);
		expect(await reg.list()).toEqual([{ id: S }]);
		await reg.create({ name: 'Code', answers: [{ label: 'done' }], skill: 'issue-flow', profile: 'coder' });
		await reg.patch(S, { position: 2 });
		await reg.remove(S);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			`GET /api/v1/orgs/acme/workflows/${W}/steps`,
			`POST /api/v1/orgs/acme/workflows/${W}/steps`,
			`PATCH /api/v1/orgs/acme/workflows/${W}/steps/${S}`,
			`DELETE /api/v1/orgs/acme/workflows/${W}/steps/${S}`
		]);
		expect(await a.seen[1].json()).toEqual({ name: 'Code', answers: [{ label: 'done' }], skill: 'issue-flow', profile: 'coder' });
		// A move sends only the position.
		expect(await a.seen[2].json()).toEqual({ position: 2 });
	});

	it('places steps with one PUT of the layout, and sends a condition as given (IMM-3037)', async () => {
		const a = answering(json(200, { steps: [{ id: S, canvas_x: 1.5, canvas_y: -2 }], step: { id: S } }));
		const reg = workflowStepsRegistry('acme', W, a.client);
		expect(await reg.setLayout([{ id: S, x: 1.5, y: -2 }])).toEqual([{ id: S, canvas_x: 1.5, canvas_y: -2 }]);
		await reg.patch(S, { answers: [{ id: S, label: 'a', condition: null }, { label: 'b', condition: 'when b' }, { id: W, label: 'c' }] });
		expect(`${a.seen[0].method} ${path(a.seen[0])}`).toBe(`PUT /api/v1/orgs/acme/workflows/${W}/steps/layout`);
		expect(await a.seen[0].json()).toEqual({ steps: [{ id: S, x: 1.5, y: -2 }] });
		// null clears, a missing key keeps: both reach the wire as written.
		expect(await a.seen[1].json()).toEqual({ answers: [{ id: S, label: 'a', condition: null }, { label: 'b', condition: 'when b' }, { id: W, label: 'c' }] });
	});

	it('throws an ApiError for a refused layout', async () => {
		const a = answering(json(422, { title: 't', detail: 'not in this workflow' }));
		await expect(workflowStepsRegistry('acme', W, a.client).setLayout([{ id: S, x: 0, y: 0 }])).rejects.toMatchObject({ status: 422 });
	});

	it('reads a null list as empty', async () => {
		const a = answering(json(200, { steps: null }));
		expect(await workflowStepsRegistry('acme', W, a.client).list()).toEqual([]);
	});

	it.each([403, 404, 409, 422, 500])('throws an ApiError carrying the status for a %i, on every call', async (status) => {
		const a = answering(json(status, { title: 't', detail: 'why' }));
		const reg = workflowStepsRegistry('acme', W, a.client);
		for (const call of [() => reg.list(), () => reg.create({ name: 'x' }), () => reg.patch(S, { name: 'x' }), () => reg.remove(S)]) {
			await expect(call()).rejects.toMatchObject({ status });
		}
	});

	it('names the implicit output Any', () => {
		expect(ANY_ANSWER).toBe('Any');
	});
});

describe('workflowStepErrorText', () => {
	it('uses the server’s words for 422 and 409', () => {
		expect(workflowStepErrorText(problem(422, '"Any" is reserved'))).toBe('That step was not saved: "Any" is reserved');
		expect(workflowStepErrorText(problem(422))).toBe('That step was not saved: the server refused its fields.');
		expect(workflowStepErrorText(problem(409, 'a step with that name already exists in this workflow'))).toBe('a step with that name already exists in this workflow');
		expect(workflowStepErrorText(problem(409))).toBe('A step with that name already exists in this workflow.');
	});
	it('words 403, 404, others and non-API errors', () => {
		expect(workflowStepErrorText(problem(403), 'delete')).toBe('You do not have permission to delete this workflow’s steps.');
		expect(workflowStepErrorText(problem(404))).toBe('That step or workflow is already gone.');
		expect(workflowStepErrorText(problem(500, 'boom'))).toBe('boom');
		expect(workflowStepErrorText(problem(500))).toBe('The server refused that (500). Please try again.');
		expect(workflowStepErrorText(new Error('x'))).toBe('Something went wrong. Please try again.');
	});
});
