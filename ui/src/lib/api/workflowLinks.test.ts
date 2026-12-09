import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import { workflowLinkErrorText, workflowLinksRegistry } from './workflowLinks';

const W = '11111111-1111-4111-8111-111111111111';
const S = '22222222-2222-4222-8222-222222222222';
const A = '33333333-3333-4333-8333-333333333333';
const T = '44444444-4444-4444-8444-444444444444';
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

describe('the workflow links registry client (IMM-2030)', () => {
	it('lists with the verdict, sets and removes over the link routes', async () => {
		const a = answering(json(200, { links: [{ id: 'l1' }], validation: { ok: false, warnings: [] }, link: { id: 'l1' } }));
		const reg = workflowLinksRegistry('acme', W, a.client);
		expect(await reg.list()).toEqual({ links: [{ id: 'l1' }], validation: { ok: false, warnings: [] } });
		await reg.set(S, A, T);
		await reg.remove('l1');
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			`GET /api/v1/orgs/acme/workflows/${W}/links`,
			`POST /api/v1/orgs/acme/workflows/${W}/links`,
			`DELETE /api/v1/orgs/acme/workflows/${W}/links/l1`
		]);
		expect(await a.seen[1].json()).toEqual({ from_step_id: S, answer_id: A, to_step_id: T });
	});

	it('sends add: true to add a parallel target, and never sends it otherwise', async () => {
		const a = answering(json(201, { link: { id: 'l2' } }));
		const reg = workflowLinksRegistry('acme', W, a.client);
		await reg.set(S, A, T, true);
		await reg.set(S, A, T, false);
		await reg.set(S, A, T);
		expect(await a.seen[0].json()).toEqual({ from_step_id: S, answer_id: A, to_step_id: T, add: true });
		expect(await a.seen[1].json()).toEqual({ from_step_id: S, answer_id: A, to_step_id: T });
		expect(await a.seen[2].json()).toEqual({ from_step_id: S, answer_id: A, to_step_id: T });
	});

	it('omits the answer for Any and the target for End', async () => {
		const a = answering(json(201, { link: { id: 'l1' } }));
		const reg = workflowLinksRegistry('acme', W, a.client);
		await reg.set(S, null, null);
		expect(await a.seen[0].json()).toEqual({ from_step_id: S });
	});

	it('reads a null list as empty', async () => {
		const a = answering(json(200, { links: null, validation: { ok: true, warnings: [] } }));
		expect((await workflowLinksRegistry('acme', W, a.client).list()).links).toEqual([]);
	});

	it('throws an ApiError carrying the status and problem', async () => {
		const reg = workflowLinksRegistry('acme', W, answering(json(422, { detail: 'nope' })).client);
		await expect(reg.list()).rejects.toMatchObject({ status: 422 });
		await expect(reg.set(S, null, null)).rejects.toMatchObject({ status: 422 });
		await expect(reg.remove('l1')).rejects.toMatchObject({ status: 422 });
	});

	it('words failures by status', () => {
		expect(workflowLinkErrorText(problem(422, 'to_step_id is not a step'))).toBe('That link was not saved: to_step_id is not a step');
		expect(workflowLinkErrorText(problem(422))).toContain('refused');
		expect(workflowLinkErrorText(problem(403), 'unlink')).toBe('You do not have permission to unlink this workflow’s links.');
		expect(workflowLinkErrorText(problem(404))).toContain('already gone');
		expect(workflowLinkErrorText(problem(500, 'boom'))).toBe('boom');
		expect(workflowLinkErrorText(problem(500))).toContain('(500)');
		expect(workflowLinkErrorText(new Error('x'))).toContain('Something went wrong');
	});
});
