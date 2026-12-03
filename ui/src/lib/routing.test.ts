// The paths below that say conversations are the legacy links this file keeps redirecting (IMM-2662): they are the old names on purpose.
import { describe, it, expect, vi } from 'vitest';
import { ApiError, type Organization, type Project } from '$lib/api';
import { isPersonalOrgSlug, usesOrgPath, legacySessionOf, activityHref, activityOf, activityUnder, isMultiOrg, projectHref, projectPageHref, projectFilesHref, resolveProjectSlug, resolvePath, type ResolverDeps } from './routing';

const org = (slug: string, id: string): Organization => ({
	id,
	name: slug.toUpperCase(),
	slug,
	created_by: 'system',
	created_at: '2026-11-14T00:00:00Z',
	updated_at: '2026-11-14T00:00:00Z'
});

const defaultOrg = org('default', '00000000-0000-4000-8000-000000000001');
const acme = org('acme', '00000000-0000-4000-8000-000000000002');

const project = (slug: string, id: string, o: Organization): Project => ({
	id,
	name: slug,
	slug,
	organization_id: o.id,
	organization_slug: o.slug,
	allowed_providers: null,
	created_by: 'u',
	default: null,
	created_at: '2026-11-14T00:00:00Z',
	updated_at: '2026-11-14T00:00:00Z'
});

const research = project('research', '33333333-3333-4333-8333-333333333333', defaultOrg);
const acmeResearch = project('research', '44444444-4444-4444-8444-444444444444', acme);

/** A fake API holding `projects`: a slug resolves only in the organization named, an id anywhere. */
function deps(projects: Project[]): ResolverDeps & { getProject: ReturnType<typeof vi.fn> } {
	const getProject = vi.fn(async (ref: string, organization?: string) => {
		const p = projects.find(
			(p) => p.id === ref || (p.slug === ref && (organization === undefined || p.organization_slug === organization))
		);
		if (!p) throw new ApiError(404, `GET /api/v1/projects/${ref}`);
		return p;
	});
	return { getProject, listProjects: async () => projects };
}

const split = (path: string) => path.split('/').filter((s) => s !== '');

describe('projectHref', () => {
	it('leaves the organization out with one organization and puts it first with several', () => {
		expect(projectHref(research, false)).toBe('/research');
		expect(projectHref(acmeResearch, true)).toBe('/acme/research');
		expect(projectHref(research, false, 'history')).toBe('/research/history');
		expect(projectHref(acmeResearch, true, 'history')).toBe('/acme/research/history');
	});

	it("reads the instance's form from /me, not from the caller's organizations", () => {
		expect(isMultiOrg(null)).toBe(false);
		expect(isMultiOrg({ multiple_organizations: false })).toBe(false);
		expect(isMultiOrg({ multiple_organizations: true })).toBe(true);
	});
});

// IMM-2554: the old project page is gone, so every path it served redirects.
const sessionsOf = (p: Project) => `/projects/${p.slug}?org=${p.organization_slug}`;

describe('resolvePath with one organization', () => {
	const orgs = { multiOrg: false, organizations: [defaultOrg] };

	it('sends /{project}, /files, /history and the old /conversations list to the sessions list, resolving the slug in the one organization', async () => {
		const d = deps([research]);
		for (const rest of ['', '/history', '/files', '/conversations']) {
			expect(await resolvePath(split(`/research${rest}`), orgs, d), rest).toEqual({ kind: 'redirect', to: sessionsOf(research) });
		}
		expect((await resolvePath(split('/research/files/x'), orgs, d)).kind).toBe('not-found');
		expect(d.getProject).toHaveBeenCalledWith('research', 'default');
	});

	it('sends a conversation to the Sessions page, the id decoded in the path and encoded in the href', async () => {
		const d = deps([research]);
		expect(await resolvePath(split('/research/conversations/c1'), orgs, d)).toEqual({ kind: 'redirect', to: '/?session=c1' });
		expect(await resolvePath(['research', 'conversations', 'a b/c%d'], orgs, d)).toEqual({ kind: 'redirect', to: '/?session=a%20b%2Fc%25d' });
		expect((await resolvePath(split('/research/conversations/c1/x'), orgs, d)).kind).toBe('not-found');
	});

	it('sends a multi-organization link for its organization the same way', async () => {
		const d = deps([research]);
		for (const rest of ['', '/history', '/conversations']) {
			expect(await resolvePath(split(`/default/research${rest}`), orgs, d), rest).toEqual({ kind: 'redirect', to: sessionsOf(research) });
		}
		expect(await resolvePath(split('/default/research/conversations/c1'), orgs, d)).toEqual({ kind: 'redirect', to: '/?session=c1' });
	});

	it('does not read /{org}/{project} as a project path when the first part is no organization', async () => {
		expect(await resolvePath(split('/other/research/conversations'), orgs, deps([research]))).toEqual({
			kind: 'not-found',
			candidates: []
		});
	});

	it('sends an old /projects/{id} link to the sessions list or the session', async () => {
		const d = deps([research]);
		expect(await resolvePath(split(`/projects/${research.id}/conversations`), orgs, d)).toEqual({ kind: 'redirect', to: sessionsOf(research) });
		expect(await resolvePath(split(`/projects/${research.id}`), orgs, d)).toEqual({ kind: 'redirect', to: sessionsOf(research) });
		expect(await resolvePath(split(`/projects/${research.id}/files`), orgs, d)).toEqual({ kind: 'redirect', to: sessionsOf(research) });
		expect(await resolvePath(split(`/projects/${research.id}/conversations/c1`), orgs, d)).toEqual({ kind: 'redirect', to: '/?session=c1' });
	});

	it('is not found for an unknown project or page', async () => {
		expect((await resolvePath(split('/nope/conversations'), orgs, deps([research]))).kind).toBe('not-found');
		expect((await resolvePath(split('/research/bogus'), orgs, deps([research]))).kind).toBe('not-found');
		expect((await resolvePath(split('/research/history/x'), orgs, deps([research]))).kind).toBe('not-found');
		expect((await resolvePath(split('/research/chat'), orgs, deps([research]))).kind).toBe('not-found');
		// The sessions list is a route of its own, not a project sub-path.
		expect((await resolvePath(split('/research/sessions'), orgs, deps([research]))).kind).toBe('not-found');
	});

	it('throws anything but a 403 or 404 for the page to show', async () => {
		const d: ResolverDeps = {
			getProject: async () => {
				throw new ApiError(503, 'GET');
			},
			listProjects: async () => []
		};
		await expect(resolvePath(split('/research/conversations'), orgs, d)).rejects.toEqual(new ApiError(503, 'GET'));
	});
});

describe('resolvePath when a project shares the organization slug', () => {
	const web = project('web', '55555555-5555-4555-8555-555555555555', defaultOrg);
	const named = project('default', '66666666-6666-4666-8666-666666666666', defaultOrg);
	const huddleOrg = org('huddle', '00000000-0000-4000-8000-000000000003');
	const huddle = project('huddle', '77777777-7777-4777-8777-777777777777', defaultOrg);

	it('with one organization, still reads /{org}/{project}/... as the long form', async () => {
		const orgs = { multiOrg: false, organizations: [defaultOrg] };
		expect(await resolvePath(split('/default/web/history'), orgs, deps([named, web]))).toEqual({ kind: 'redirect', to: sessionsOf(web) });
		// The project named like the organization keeps its own pages.
		expect(await resolvePath(split('/default/history'), orgs, deps([named, web]))).toEqual({ kind: 'redirect', to: sessionsOf(named) });
		expect(await resolvePath(split('/default'), orgs, deps([named, web]))).toEqual({ kind: 'redirect', to: sessionsOf(named) });
	});

	it('with several, reads an old /{project}/conversations as a short link when the organization has no such project', async () => {
		const orgs = { multiOrg: true, organizations: [huddleOrg, defaultOrg] };
		expect(await resolvePath(split('/huddle/conversations'), orgs, deps([huddle]))).toEqual({ kind: 'redirect', to: sessionsOf(huddle) });
	});

	it('with several, offers the matches when that short link is ambiguous', async () => {
		const orgs = { multiOrg: true, organizations: [huddleOrg, defaultOrg] };
		const other = project('huddle', '88888888-8888-4888-8888-888888888888', huddleOrg);
		expect(await resolvePath(split('/huddle/conversations'), orgs, deps([huddle, other]))).toEqual({
			kind: 'not-found',
			candidates: [huddle, other]
		});
	});

	it('with several, still prefers a real project of the organization', async () => {
		const orgs = { multiOrg: true, organizations: [huddleOrg, defaultOrg] };
		const conv = project('conversations', '99999999-9999-4999-8999-999999999999', huddleOrg);
		// The organization's own project named `conversations` is that project, not a short link.
		expect(await resolvePath(split('/huddle/conversations'), orgs, deps([huddle, conv]))).toEqual({ kind: 'redirect', to: sessionsOf(conv) });
		expect(await resolvePath(split('/huddle/conversations/history'), orgs, deps([huddle, conv]))).toEqual({ kind: 'redirect', to: sessionsOf(conv) });
	});
});

describe('resolvePath with several organizations', () => {
	const orgs = { multiOrg: true, organizations: [acme, defaultOrg] };

	it('sends /{org}/{project} and /history to the sessions list, resolving the slug in that organization', async () => {
		const d = deps([research, acmeResearch]);
		expect(await resolvePath(split('/acme/research'), orgs, d)).toEqual({ kind: 'redirect', to: sessionsOf(acmeResearch) });
		expect(await resolvePath(split('/acme/research/history'), orgs, d)).toEqual({ kind: 'redirect', to: sessionsOf(acmeResearch) });
		expect(await resolvePath(split('/acme/research/conversations/c1'), orgs, d)).toEqual({ kind: 'redirect', to: '/?session=c1' });
		expect(d.getProject).toHaveBeenCalledWith('research', 'acme');
	});

	it('redirects an organization alone to its page', async () => {
		expect(await resolvePath(split('/acme'), orgs, deps([]))).toEqual({ kind: 'redirect', to: '/orgs/acme' });
	});

	it('sends a single-organization link to the sessions list when one project has the slug', async () => {
		for (const rest of ['', '/history', '/conversations', '/files']) {
			expect(await resolvePath(split(`/research${rest}`), orgs, deps([acmeResearch])), rest).toEqual({ kind: 'redirect', to: sessionsOf(acmeResearch) });
		}
		expect(await resolvePath(split('/research/conversations/c1'), orgs, deps([acmeResearch]))).toEqual({ kind: 'redirect', to: '/?session=c1' });
	});

	it('offers the matches when several organizations have the slug', async () => {
		expect(await resolvePath(split('/research/conversations'), orgs, deps([research, acmeResearch]))).toEqual({
			kind: 'not-found',
			candidates: [research, acmeResearch]
		});
	});

	it('sends an old /projects/{id} link to the sessions list', async () => {
		expect(await resolvePath(split(`/projects/${acmeResearch.id}/conversations`), orgs, deps([acmeResearch]))).toEqual({
			kind: 'redirect',
			to: sessionsOf(acmeResearch)
		});
	});

	it('is not found for a project the organization does not have', async () => {
		expect((await resolvePath(split('/default/zzz/conversations'), orgs, deps([acmeResearch]))).kind).toBe('not-found');
	});

	it('uses the long form for a caller in only one of them', async () => {
		const mine = { multiOrg: true, organizations: [acme] };
		const d = deps([acmeResearch]);
		expect(await resolvePath(split('/acme/research'), mine, d)).toEqual({ kind: 'redirect', to: sessionsOf(acmeResearch) });
		expect(d.getProject).toHaveBeenCalledWith('research', 'acme');
		expect(await resolvePath(split('/research/history'), mine, d)).toEqual({ kind: 'redirect', to: sessionsOf(acmeResearch) });
	});
});

describe('the Activity full view (IMM-2187)', () => {
	const one = { multiOrg: false, organizations: [defaultOrg] };
	const several = { multiOrg: true, organizations: [acme, defaultOrg] };
	const S = 'aaaaaaaa-0000-4000-8000-000000000001';

	it('reads activity/{session} and activity/{session}/agents/{agent}, and nothing else', () => {
		expect(activityOf(['activity', S])).toEqual({ sessionID: S });
		expect(activityOf(['activity', S, 'agents', 'a 1'])).toEqual({ sessionID: S, agentID: 'a 1' });
		for (const rest of [[], ['activity'], ['activity', ''], ['activity', S, 'agents'], ['activity', S, 'agents', ''], ['activity', S, 'x', 'a'], ['activity', S, 'agents', 'a', 'b'], ['conversations', S]]) {
			expect(activityOf(rest), rest.join('/')).toBeNull();
		}
	});

	it('builds the path under the project, the organization first with several, the ids encoded', () => {
		expect(activityHref(research, false, { sessionID: S })).toBe(`/research/activity/${S}`);
		expect(activityHref(acmeResearch, true, { sessionID: S, agentID: 'a/1 x' })).toBe(`/acme/research/activity/${S}/agents/a%2F1%20x`);
	});

	it('lands on a session and on a sub-agent with one organization', async () => {
		expect(await resolvePath(split(`/research/activity/${S}`), one, deps([research]))).toEqual({
			kind: 'activity',
			project: research,
			target: { sessionID: S }
		});
		// The router hands the path decoded, so an id that needs encoding still lands rather than redirecting forever.
		expect(await resolvePath([...split(`/research/activity/${S}/agents`), 'a 1'], one, deps([research]))).toEqual({
			kind: 'activity',
			project: research,
			target: { sessionID: S, agentID: 'a 1' }
		});
	});

	it('lands with several organizations, and redirects the other form to the canonical one', async () => {
		expect(await resolvePath(split(`/acme/research/activity/${S}/agents/a1`), several, deps([research, acmeResearch]))).toEqual({
			kind: 'activity',
			project: acmeResearch,
			target: { sessionID: S, agentID: 'a1' }
		});
		expect(await resolvePath([...split(`/research/activity/${S}/agents`), 'a 1'], several, deps([acmeResearch]))).toEqual({
			kind: 'redirect',
			to: `/acme/research/activity/${S}/agents/a%201`
		});
		expect(await resolvePath(split(`/default/research/activity/${S}`), one, deps([research]))).toEqual({
			kind: 'redirect',
			to: `/research/activity/${S}`
		});
		expect(await resolvePath(split(`/projects/${acmeResearch.id}/activity/${S}`), several, deps([acmeResearch]))).toEqual({
			kind: 'redirect',
			to: `/acme/research/activity/${S}`
		});
	});

	it('is not found for a malformed activity path', async () => {
		expect((await resolvePath(split('/research/activity'), one, deps([research]))).kind).toBe('not-found');
		expect((await resolvePath(split(`/research/activity/${S}/agent/a1`), one, deps([research]))).kind).toBe('not-found');
	});

	it("reads a full view under the same project's path, for switching agents in place", () => {
		expect(activityUnder(split(`/research/activity/${S}/agents/a1`), research, false)).toEqual({ sessionID: S, agentID: 'a1' });
		expect(activityUnder(split(`/acme/research/activity/${S}`), acmeResearch, true)).toEqual({ sessionID: S });
		expect(activityUnder(split(`/research/activity/${S}`), acmeResearch, true)).toBeNull();
		expect(activityUnder(split(`/other/activity/${S}`), research, false)).toBeNull();
		expect(activityUnder(split('/research/conversations'), research, false)).toBeNull();
	});
});

describe('conversation URLs (IMM-2401, IMM-2554)', () => {
	it('reads conversations/{id} and nothing else', () => {
		expect(legacySessionOf(['conversations', 'c 1'])).toBe('c 1');
		for (const rest of [[], ['conversations'], ['conversations', ''], ['conversations', 'a', 'b'], ['activity', 'a']]) {
			expect(legacySessionOf(rest), rest.join('/')).toBeNull();
		}
	});
});

describe('projectPageHref and projectFilesHref (IMM-2779)', () => {
	it('the page is by slug, encoded, and names the organization when it is known', () => {
		expect(projectPageHref({ slug: 'a b' })).toBe('/projects/a%20b');
		expect(projectPageHref(research)).toBe('/projects/research?org=default');
		expect(projectPageHref({ slug: 'general', organization_slug: 'u-0123 456' })).toBe('/projects/general?org=u-0123%20456');
	});

	it('every folder and file link is one form: ?tab=files&path=<folder>&file=<path>, then org', () => {
		expect(projectFilesHref({ slug: 'research' })).toBe('/projects/research?tab=files');
		expect(projectFilesHref({ slug: 'research' }, { path: 'docs/a b' })).toBe('/projects/research?tab=files&path=docs%2Fa%20b');
		expect(projectFilesHref({ slug: 'research' }, { file: 'notes.md' })).toBe('/projects/research?tab=files&file=notes.md');
		expect(projectFilesHref(research, { path: 'docs', file: 'docs/n#1.md' })).toBe('/projects/research?tab=files&path=docs&file=docs%2Fn%231.md&org=default');
		expect(projectFilesHref(acmeResearch)).toBe('/projects/research?tab=files&org=acme');
	});
});

describe('resolveProjectSlug (IMM-2779)', () => {
	const other = project('research', '77777777-7777-4777-8777-777777777777', acme);
	const solo = project('only-acme', '88888888-8888-4888-8888-888888888888', acme);
	it('takes the selected organization\'s project when several organizations share the slug', () => {
		expect(resolveProjectSlug([other, research], 'research', defaultOrg.id)).toEqual({ kind: 'found', project: research });
		expect(resolveProjectSlug([research, other], 'research', acme.id)).toEqual({ kind: 'found', project: other });
	});
	it('switches to the one other organization that has the slug', () => {
		expect(resolveProjectSlug([research, solo], 'only-acme', defaultOrg.id)).toEqual({ kind: 'switch', project: solo });
	});
	it('is not found when none or several others have it, and the selection does not help', () => {
		expect(resolveProjectSlug([research], 'nope', defaultOrg.id).kind).toBe('not-found');
		const third = project('research', '99999999-9999-4999-8999-999999999999', org('x', '12121212-1212-4212-8212-121212121212'));
		expect(resolveProjectSlug([other, third], 'research', defaultOrg.id).kind).toBe('not-found');
	});
	it('with no organization selected, one match is found and several are not', () => {
		expect(resolveProjectSlug([research, solo], 'only-acme', null)).toEqual({ kind: 'found', project: solo });
		expect(resolveProjectSlug([research, other], 'research', null).kind).toBe('not-found');
	});
});

describe('personal organizations (IMM-2736)', () => {
	const mine = org('u-0123456789ab', '00000000-0000-4000-8000-000000000009');
	const general = project('general', '55555555-5555-4555-8555-555555555555', mine);
	const myResearch = project('research', '66666666-6666-4666-8666-666666666666', mine);

	it('knows a personal slug by its shape, and no ordinary slug', () => {
		expect(isPersonalOrgSlug('u-0123456789ab')).toBe(true);
		expect(isPersonalOrgSlug('u-0123456789abcdef0123456789abcdef0123')).toBe(true);
		for (const s of ['default', 'u-', 'u-xyz', 'u-0123456789a', 'user-0123456789ab', 'U-0123456789ab', undefined]) {
			expect(isPersonalOrgSlug(s)).toBe(false);
		}
		expect(usesOrgPath(general, false)).toBe(true);
		expect(usesOrgPath(research, false)).toBe(false);
	});

	it('puts the organization in a personal project path even with one shared organization', () => {
		expect(projectHref(general, false)).toBe('/u-0123456789ab/general');
		expect(projectHref(general, false, 'history')).toBe('/u-0123456789ab/general/history');
		expect(projectHref(research, false)).toBe('/research');
		expect(activityHref(general, false, { sessionID: 's1' })).toBe('/u-0123456789ab/general/activity/s1');
		expect(activityUnder(split('/u-0123456789ab/general/activity/s1'), general, false)).toEqual({ sessionID: 's1' });
		expect(activityUnder(split('/general/activity/s1'), general, false)).toBeNull();
	});

	it('resolves a personal path with one shared organization, and the shared one still beats a same-slug personal project', async () => {
		const d = deps([research, myResearch, general]);
		const ctx = { multiOrg: false, organizations: [mine, defaultOrg] };
		// The personal organization listed first is not "the instance's one".
		expect(await resolvePath(split('/research/activity/s1'), ctx, d)).toEqual({ kind: 'activity', project: research, target: { sessionID: 's1' } });
		expect(await resolvePath(split('/u-0123456789ab/research/activity/s1'), ctx, d)).toEqual({
			kind: 'activity',
			project: myResearch,
			target: { sessionID: 's1' }
		});
		expect(await resolvePath(split('/u-0123456789ab'), ctx, d)).toEqual({ kind: 'redirect', to: '/orgs/u-0123456789ab' });
		// A personal project reached by its bare slug is redirected to its own form.
		const bare = await resolvePath(split('/general/activity/s1'), { multiOrg: false, organizations: [mine] }, d);
		expect(bare).toEqual({ kind: 'redirect', to: '/u-0123456789ab/general/activity/s1' });
	});
});
