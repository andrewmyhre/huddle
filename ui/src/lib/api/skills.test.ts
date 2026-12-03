import { describe, expect, it, vi } from 'vitest';
import { ApiError, createApiClient } from './index';
import {
	formatBytes,
	isNameChanged,
	SKILL_MAX_BYTES,
	skillBundleHref,
	skillErrorText,
	skillsRegistry,
	skillsScopePath
} from './skills';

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
const zip = () => new File([new Uint8Array([80, 75, 3, 4])], 'pdf.zip', { type: 'application/zip' });

describe('skill paths (IMM-2880)', () => {
	it('names each tier’s base path', () => {
		expect(skillsScopePath({ tier: 'project', id: 'p1' })).toBe('/api/v1/projects/p1/skills');
		expect(skillsScopePath({ tier: 'organization', id: 'acme' })).toBe('/api/v1/orgs/acme/skills');
		expect(skillsScopePath({ tier: 'install' })).toBe('/api/v1/admin/skills');
	});

	it('downloads an inherited project skill through the effective set, an own one through the tier', () => {
		const p = { tier: 'project', id: 'p1' } as const;
		expect(skillBundleHref(p, S)).toBe(`/api/v1/projects/p1/skills/${S}/bundle`);
		expect(skillBundleHref(p, S, { inherited: true })).toBe(`/api/v1/projects/p1/effective-skills/${S}/bundle`);
		expect(skillBundleHref({ tier: 'organization', id: 'acme' }, S)).toBe(`/api/v1/orgs/acme/skills/${S}/bundle`);
		expect(skillBundleHref({ tier: 'install' }, S)).toBe(`/api/v1/admin/skills/${S}/bundle`);
	});
});

describe('the registry client over a scope', () => {
	it('uploads the zip as multipart in the bundle field, and replaces with and without rename', async () => {
		const a = answering(json(200, { skills: [{ id: S }], skill: { id: S, name: 'pdf' } }));
		const reg = skillsRegistry({ tier: 'organization', id: 'acme' }, a.client);
		expect(await reg.list()).toEqual([{ id: S }]);
		await reg.upload(zip());
		await reg.replace(S, zip(), false);
		await reg.replace(S, zip(), true);
		await reg.remove(S);
		expect(a.seen.map((r) => `${r.method} ${path(r)}${new URL(r.url).search}`)).toEqual([
			'GET /api/v1/orgs/acme/skills',
			'POST /api/v1/orgs/acme/skills',
			`PUT /api/v1/orgs/acme/skills/${S}/bundle`,
			`PUT /api/v1/orgs/acme/skills/${S}/bundle?rename=true`,
			`DELETE /api/v1/orgs/acme/skills/${S}`
		]);
		expect(a.seen[1].headers.get('content-type')).toMatch(/^multipart\/form-data; boundary=/);
		const fd = await a.seen[1].formData();
		expect((fd.get('bundle') as File).name).toBe('pdf.zip');
	});

	it('calls the admin routes, with nothing of an organization in the path, for the install tier', async () => {
		const a = answering(json(200, { skills: [] }));
		await skillsRegistry({ tier: 'install' }, a.client).list();
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual(['GET /api/v1/admin/skills']);
	});

	it('reads the effective set and switches an inherited skill off with PUT and on with DELETE', async () => {
		const a = answering(json(200, { skills: [{ id: S, switched_off: false }], skill: { id: S, switched_off: true } }));
		const reg = skillsRegistry({ tier: 'project', id: 'p1' }, a.client);
		expect(await reg.effective()).toEqual([{ id: S, switched_off: false }]);
		await reg.setUse(S, false);
		await reg.setUse(S, true);
		expect(a.seen.map((r) => `${r.method} ${path(r)}`)).toEqual([
			'GET /api/v1/projects/p1/effective-skills',
			`PUT /api/v1/projects/p1/effective-skills/${S}/override`,
			`DELETE /api/v1/projects/p1/effective-skills/${S}/override`
		]);
	});

	it('throws an ApiError carrying the problem', async () => {
		const a = answering(json(400, { status: 400, title: 'Bad Request', detail: 'SKILL.md is missing' }));
		const err = await skillsRegistry({ tier: 'install' }, a.client).upload(zip()).catch((e) => e);
		expect(err).toBeInstanceOf(ApiError);
		expect(err.status).toBe(400);
		expect((err.problem as { detail: string }).detail).toBe('SKILL.md is missing');
	});
});

describe('error words', () => {
	const e = (status: number, detail?: string) => new ApiError(status, 'x', detail ? { type: 'about:blank', detail } : undefined);

	it('shows a 400 with the validator’s own message', () => {
		expect(skillErrorText(e(400, 'SKILL.md must open with a --- frontmatter block'), 'project')).toBe(
			'That zip is not a valid skill: SKILL.md must open with a --- frontmatter block'
		);
		expect(skillErrorText(e(400), 'project')).toBe('That file is not a valid skill zip.');
	});

	it('says how big a zip may be for a 413', () => {
		expect(skillErrorText(e(413), 'project')).toBe('That file is too large. A skill zip can be at most 8 MiB.');
		expect(SKILL_MAX_BYTES).toBe(8 * 1024 * 1024);
	});

	it('tells a name that is taken from a rename the zip would cause', () => {
		const renamed = e(409, 'the bundle’s SKILL.md names a different skill than this one; pass rename=true');
		expect(isNameChanged(renamed)).toBe(true);
		expect(isNameChanged(e(409, 'a skill with that name already exists in this tier'))).toBe(false);
		expect(isNameChanged(e(400, 'names a different skill'))).toBe(false);
		expect(skillErrorText(renamed, 'project')).toContain('names a different skill');
		expect(skillErrorText(e(409, 'a skill with that name already exists in this tier'), 'project')).toContain('already exists here');
	});

	it('names the tier in a 403', () => {
		expect(skillErrorText(e(403), 'organization', 'delete')).toBe('You do not have permission to delete this organization’s skills.');
		expect(skillErrorText(e(403), 'install')).toBe('You do not have permission to change the installation’s skills.');
		expect(skillErrorText(e(404), 'project')).toBe('That skill is already gone.');
	});

	it('formats sizes', () => {
		expect([formatBytes(12), formatBytes(3500), formatBytes(2 * 1024 * 1024)]).toEqual(['12 B', '3.4 KiB', '2.0 MiB']);
	});
});
