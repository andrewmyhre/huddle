import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, render, screen, waitFor } from '@testing-library/svelte';
import { goto } from '$app/navigation';
import type { Organization, Project } from '$lib/api';
import Page from './+page.svelte';

// The real API wrappers run against a stubbed fetch, so the requests the
// screen sends, headers included, are what is asserted.

// `params` is reactive (a SvelteMap behind it), so a test can navigate in place
// by assigning it, as the router does; assigning before render works as before.
const route = vi.hoisted(() => ({ params: { path: '' } as Record<string, string>, search: (_q: string) => {} }));
vi.mock('$app/state', async () => {
	const { SvelteMap } = await import('svelte/reactivity');
	const path = new SvelteMap<string, string>([['path', '']]);
	const search = new SvelteMap<string, string>([['q', '']]);
	Object.defineProperty(route, 'url', {
		configurable: true,
		get: () => ({ searchParams: new URLSearchParams(search.get('q') ?? '') })
	});
	Object.defineProperty(route, 'search', { configurable: true, value: (q: string) => search.set('q', q) });
	Object.defineProperty(route, 'params', {
		configurable: true,
		get: () => ({ path: path.get('path') ?? '' }),
		set: (v: Record<string, string>) => path.set('path', v.path)
	});
	return { page: route };
});
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}) }));

const gotoMock = vi.mocked(goto);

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
	name: `Project ${slug}`,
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

function json(status: number, body: unknown): Response {
	return new Response(JSON.stringify(body), {
		status,
		headers: { 'Content-Type': status < 400 ? 'application/json' : 'application/problem+json' }
	});
}

/**
 * A fake API: the organizations, and projects whose slug resolves only in the
 * organization the Huddle-Organization header names (or anywhere without it,
 * as the only organization). Every request is recorded.
 */
/** What GET /api/v1/activity answers: set by a test of the full view. */
let activity: unknown[] = [];

function serve(organizations: Organization[], projects: Project[], multiple = organizations.length > 1) {
	const seen: Request[] = [];
	vi.stubGlobal(
		'fetch',
		vi.fn(async (req: Request) => {
			seen.push(req);
			const path = new URL(req.url, location.origin).pathname;
			const named = req.headers.get('Huddle-Organization');
			if (path === '/api/v1/me')
				return json(200, { id: 'u', name: 'U', email: '', avatar: '', roles: [], multiple_organizations: multiple });
			if (path === '/api/v1/orgs') return json(200, { organizations });
			if (path === '/api/v1/projects') return json(200, { projects });
			if (path === '/api/v1/providers') return json(200, { providers: [] });
			if (path === '/api/v1/me/settings')
				return json(200, { display: { messages: true, thoughts: true, tool_uses: true, hooks: true }, updated_at: null });
			if (path === '/api/v1/activity') return json(200, { sessions: activity });
			const one = path.match(/^\/api\/v1\/projects\/([^/]+)$/);
			if (one) {
				const p = projects.find((p) => p.id === one[1] || (p.slug === one[1] && (!named || p.organization_slug === named)));
				return p ? json(200, p) : json(404, { status: 404, title: 'Not Found' });
			}
			return json(404, { status: 404, title: 'Not Found' });
		})
	);
	return seen;
}

const pathOf = (r: Request) => new URL(r.url, location.origin).pathname;

beforeEach(() => {
	vi.clearAllMocks();
	activity = [];
	route.search('');
});

afterEach(() => {
	cleanup();
	vi.unstubAllGlobals();
});

// IMM-2554: the old project page is gone. Every URL it served redirects (resolvePath, src/lib/routing.ts):
//   project root, /files, /history, /conversations  ->  /projects/{slug}
//   conversations/{id}                              ->  /?session={id}
//   anything else under a project                   ->  Not found
const sessionsOf = (p: Project) => `/projects/${p.slug}?org=${p.organization_slug}`;
const S1 = 'cccccccc-0000-4000-8000-000000000001';

describe('the old project page redirects (IMM-2554)', () => {
	it.each([
		['the project itself', ''],
		['its Files tab', '/files'],
		['its History tab', '/history'],
		['its old conversation list', '/conversations']
	])('sends %s to the project sessions list', async (_n, rest) => {
		serve([defaultOrg], [research], false);
		route.params = { path: `research${rest}` };
		render(Page);

		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(sessionsOf(research), { replaceState: true }));
		expect(gotoMock).toHaveBeenCalledTimes(1);
	});

	it('sends a conversation to the Sessions page with it selected', async () => {
		serve([defaultOrg], [research], false);
		route.params = { path: `research/conversations/${S1}` };
		render(Page);

		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/?session=${S1}`, { replaceState: true }));
	});

	it('encodes an odd conversation id', async () => {
		serve([defaultOrg], [research], false);
		route.params = { path: 'research/conversations/a b' };
		render(Page);

		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith('/?session=a%20b', { replaceState: true }));
	});

	it('sends the org-qualified forms the same way when the instance has several organizations', async () => {
		serve([acme, defaultOrg], [research, acmeResearch]);
		route.params = { path: 'acme/research/files' };
		render(Page);

		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(sessionsOf(acmeResearch), { replaceState: true }));
	});

	it('sends an old /projects/{id} link, and its conversations, to the new places', async () => {
		serve([acme, defaultOrg], [research, acmeResearch]);
		route.params = { path: `projects/${acmeResearch.id}` };
		render(Page);
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(sessionsOf(acmeResearch), { replaceState: true }));

		gotoMock.mockClear();
		route.params = { path: `projects/${acmeResearch.id}/conversations/${S1}` };
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/?session=${S1}`, { replaceState: true }));
	});

	it('sends a short link of one organization to its sessions list', async () => {
		serve([acme], [acmeResearch], true);
		route.params = { path: 'research/history' };
		render(Page);

		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(sessionsOf(acmeResearch), { replaceState: true }));
	});

	it('lists the matches for a short link whose slug two organizations share, each to its sessions list', async () => {
		serve([acme, defaultOrg], [research, acmeResearch]);
		route.params = { path: 'research/conversations' };
		render(Page);

		expect(await screen.findByRole('heading', { name: 'Which project?' })).toBeTruthy();
		const links = screen.getAllByRole('link', { name: /\/ research/ });
		expect(links.map((a) => a.getAttribute('href'))).toEqual([sessionsOf(research), sessionsOf(acmeResearch)]);
		expect(gotoMock).not.toHaveBeenCalled();
	});

	it('says not found for a path that names nothing, and for an unknown page of a project', async () => {
		serve([defaultOrg], [research], false);
		route.params = { path: 'nothing/here' };
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Not found' })).toBeTruthy();
		cleanup();

		route.params = { path: 'research/sessions' };
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Not found' })).toBeTruthy();
		expect(gotoMock).not.toHaveBeenCalled();
	});

	it('says not found for the removed lab URLs (IMM-2560)', async () => {
		for (const path of ['lab', 'orgs/acme/lab']) {
			serve([defaultOrg], [research]);
			route.params = { path };
			const { unmount } = render(Page);
			expect(await screen.findByRole('heading', { name: 'Not found' }), path).toBeTruthy();
			unmount();
		}
	});
});

describe('an Activity full view path (IMM-2187)', () => {
	const S = 'aaaaaaaa-0000-4000-8000-000000000008';
	const row = (p: Project, o: Organization) => ({
		id: S,
		organization: { id: o.id, slug: o.slug, name: o.name },
		project: { id: p.id, slug: p.slug, name: p.name },
		title: 'Canvas zoom regression',
		status: 'stopped',
		state: 'stopped',
		waiting: false,
		attention: false,
		lost: false,
		detail: '',
		provider_name: 'Anthropic',
		model: 'claude-opus-5-5',
		created_by: 'u',
		created_at: '2026-11-15T10:00:00Z',
		updated_at: '2026-11-15T10:00:00Z',
		state_since: '2026-11-15T10:00:00Z',
		sub_agents: []
	});

	it('opens /{org}/{project}/activity/{session}, asking the listing for that session in that project', async () => {
		activity = [row(acmeResearch, acme)];
		const seen = serve([acme, defaultOrg], [research, acmeResearch]);
		route.params = { path: `acme/research/activity/${S}` };
		render(Page);

		expect(await screen.findByRole('heading', { level: 1, name: 'Canvas zoom regression' })).toBeTruthy();
		const list = seen.find((r) => pathOf(r) === '/api/v1/activity');
		const q = new URL(list!.url, location.origin).searchParams;
		expect([q.get('session_id'), q.get('project_id'), q.get('status')]).toEqual([
			S,
			acmeResearch.id,
			'running,queued,idle,failed,interrupted,stopped'
		]);
		expect(gotoMock).not.toHaveBeenCalled();
	});

	it('redirects the short form of a full view link to the long one', async () => {
		serve([acme, defaultOrg], [acmeResearch]);
		route.params = { path: `research/activity/${S}/agents/s1` };
		render(Page);

		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith(`/acme/research/activity/${S}/agents/s1`, { replaceState: true }));
	});
});
