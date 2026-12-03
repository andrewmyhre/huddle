import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import { profileErrorText, profilesRegistry, profilesScopePath } from './profiles';

const P = '11111111-1111-4111-8111-111111111111';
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

describe('profile paths (IMM-2894)', () => {
	it('names each tier’s base path', () => {
		expect(profilesScopePath({ tier: 'project', id: 'p1' })).toBe('/api/v1/projects/p1/profiles');
		expect(profilesScopePath({ tier: 'organization', id: 'acme' })).toBe('/api/v1/orgs/acme/profiles');
		expect(profilesScopePath({ tier: 'install' })).toBe('/api/v1/admin/profiles');
	});
});

describe('the registry client over a scope', () => {
	it('lists, creates, replaces and removes over the organization routes', async () => {
		const a = answering(json(200, { profiles: [{ id: P }], profile: { id: P, name: 'coder' } }));
		const reg = profilesRegistry({ tier: 'organization', id: 'acme' }, a.client);
		expect(await reg.list()).toEqual([{ id: P }]);
		await reg.create({ name: 'coder' });
		await reg.replace(P, { name: 'coder', allowed_tools: [] });
		await reg.remove(P);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			'GET /api/v1/orgs/acme/profiles',
			'POST /api/v1/orgs/acme/profiles',
			`PUT /api/v1/orgs/acme/profiles/${P}`,
			`DELETE /api/v1/orgs/acme/profiles/${P}`
		]);
	});

	it('sends allowed_tools as given: omitted for the launch default, [] for none', async () => {
		const a = answering(json(200, { profile: { id: P } }));
		const reg = profilesRegistry({ tier: 'install' }, a.client);
		await reg.create({ name: 'a' });
		await reg.create({ name: 'b', allowed_tools: [] });
		await reg.create({ name: 'c', allowed_tools: ['Read'] });
		const bodies = await Promise.all(a.seen.map((r) => r.json()));
		expect(bodies[0]).toEqual({ name: 'a' });
		expect('allowed_tools' in (bodies[0] as object)).toBe(false);
		expect(bodies[1]).toEqual({ name: 'b', allowed_tools: [] });
		expect(bodies[2]).toEqual({ name: 'c', allowed_tools: ['Read'] });
		expect(path(a.seen[0])).toBe('/api/v1/admin/profiles');
	});

	it('reads a project’s effective set and switches an inherited profile off and on', async () => {
		const a = answering(json(200, { profiles: [{ id: P }], profile: { id: P, switched_off: true } }));
		const reg = profilesRegistry({ tier: 'project', id: 'p1' }, a.client);
		expect(await reg.effective()).toEqual([{ id: P }]);
		await reg.setUse(P, false);
		await reg.setUse(P, true);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			'GET /api/v1/projects/p1/effective-profiles',
			`PUT /api/v1/projects/p1/effective-profiles/${P}/override`,
			`DELETE /api/v1/projects/p1/effective-profiles/${P}/override`
		]);
	});

	it('throws an ApiError carrying the problem body on a refusal', async () => {
		const a = answering(json(422, { detail: 'model x is not allowed' }));
		const reg = profilesRegistry({ tier: 'install' }, a.client);
		await expect(reg.create({ name: 'a' })).rejects.toMatchObject({ status: 422, problem: { detail: 'model x is not allowed' } });
		await expect(reg.list()).rejects.toBeInstanceOf(ApiError);
	});
});

describe('profileErrorText', () => {
	it('shows the server’s own text for a 422 and a 409', () => {
		expect(profileErrorText(problem(422, 'model gpt-9 is not allowed on that provider for this project'), 'project')).toBe(
			'That profile was not saved: model gpt-9 is not allowed on that provider for this project'
		);
		expect(profileErrorText(problem(409, 'a profile with that name already exists in this tier'), 'project')).toBe(
			'a profile with that name already exists in this tier'
		);
	});

	it('falls back to words when the server sent no text', () => {
		expect(profileErrorText(problem(422), 'project')).toContain('the server refused its fields');
		expect(profileErrorText(problem(409), 'project')).toBe('A profile with that name already exists in this tier.');
	});

	it('words a 403, a 404, another status and a non-API error', () => {
		expect(profileErrorText(problem(403), 'organization', 'delete')).toBe('You do not have permission to delete this organization’s profiles.');
		expect(profileErrorText(problem(404), 'project')).toBe('That profile is already gone.');
		expect(profileErrorText(problem(500, 'the profile store failed; try again'), 'install')).toBe('the profile store failed; try again');
		expect(profileErrorText(problem(502), 'install')).toBe('The server refused that (502). Please try again.');
		expect(profileErrorText(new Error('x'), 'install')).toBe('Something went wrong. Please try again.');
	});
});
