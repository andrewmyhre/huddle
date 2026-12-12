import { readFileSync } from 'node:fs';
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, cleanup, waitFor, within, fireEvent } from '@testing-library/svelte';
import Page from './+page.svelte';
import Host from '$lib/testing/PaneOutlet.svelte';
import { createRawSnippet, type Component, type Snippet } from 'svelte';
import { narrow } from '$lib/narrow.svelte';
import { barTitle } from '$lib/barTitle.svelte';
import { leftPane } from '$lib/leftPane.svelte';
import { ApiError, createSession, getMe, getProject, listProjectFiles, listProjects, listSessionPage, projectAccess, type Me, type Organization, type Project, type Session } from '$lib/api';
import { goto } from '$app/navigation';
import { orgSelection } from '$lib/orgSelection.svelte';
import { orgNotice } from '$lib/orgNotice.svelte';

const route = vi.hoisted(() => ({ params: { slug: 'research' } as Record<string, string>, url: new URL('https://huddle.test/projects/research') }));
vi.mock('$app/state', () => ({ page: route }));
vi.mock('$app/navigation', () => ({ goto: vi.fn(async () => {}), beforeNavigate: vi.fn() }));
vi.mock('$lib/api', async (importOriginal) => ({
	...((await importOriginal()) as Record<string, unknown>),
	// IMM-3242: the real projectAccess unless a test narrows it.
	projectAccess: vi.fn(((await importOriginal()) as typeof import('$lib/api')).projectAccess),
	getMe: vi.fn(),
	getProject: vi.fn(),
	listProjects: vi.fn(),
	listProjectFiles: vi.fn(),
	listSessionPage: vi.fn(),
	createSession: vi.fn()
}));

vi.mock('$lib/api/workflowRuns', async (importOriginal) => ({
	...((await importOriginal()) as Record<string, unknown>),
	workflowRunsRegistry: vi.fn(() => ({ workflows: vi.fn(async () => [{ id: 'w-1', name: 'Issue flow', inputs: [] }]), page: vi.fn(async () => ({ runs: [], nextBefore: undefined })), get: vi.fn() }))
}));

const org = (slug: string, id: string): Organization => ({ id, slug, name: slug, created_at: '', updated_at: '' }) as Organization;
const defaultOrg = org('default', 'o-default');
const acme = org('acme', 'o-acme');
const project = (id: string, slug: string, name: string, o: Organization): Project =>
	({ id, slug, name, organization_id: o.id, organization_slug: o.slug }) as Project;
const mine = project('11111111-1111-4111-8111-111111111111', 'research', 'Research', defaultOrg);
const theirs = project('22222222-2222-4222-8222-222222222222', 'research', 'Acme research', acme);
const acmeOnly = project('33333333-3333-4333-8333-333333333333', 'ops', 'Ops', acme);
const as = (role: string, domain: string): Me => ({ id: 'u', roles: [{ role, domain }] }) as unknown as Me;

const at = (slug: string, search = '') => {
	route.params = { slug };
	route.url = new URL(`https://huddle.test/projects/${slug}${search}`);
};

beforeEach(() => {
	cleanup();
	narrow.current = false;
	barTitle.clear();
	localStorage.clear();
	leftPane.clear();
	orgSelection.clear();
	orgSelection.load('u', [defaultOrg, acme]);
	orgSelection.select(defaultOrg.id);
	vi.mocked(goto).mockReset();
	vi.mocked(getMe).mockReset().mockResolvedValue(as('Contributor', mine.id));
	vi.mocked(getProject).mockReset();
	vi.mocked(listProjects).mockReset().mockResolvedValue([theirs, mine, acmeOnly]);
	vi.mocked(listProjectFiles).mockReset().mockResolvedValue({ path: '', truncated: false, entries: [{ name: 'docs', kind: 'dir', size: 0, mod_time: '2026-11-19T10:00:00Z' }] });
	vi.mocked(createSession).mockReset();
	vi.mocked(listSessionPage).mockReset().mockResolvedValue({ sessions: [{ id: 's1', status: 'idle', title: 'Alpha', project_id: mine.id, updated_at: new Date().toISOString() } as Session] });
	at('research');
});
afterEach(cleanup);

describe('slug resolution (IMM-2779)', () => {
	it('opens the selected organization\'s project when another organization has the same slug', async () => {
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Research' })).toBeTruthy();
		await waitFor(() => expect(listSessionPage).toHaveBeenCalledWith(undefined, mine.id));
		cleanup();
		orgSelection.select(acme.id);
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Acme research' })).toBeTruthy();
		await waitFor(() => expect(listSessionPage).toHaveBeenLastCalledWith(undefined, theirs.id));
	});

	it('switches to the one other organization that has the slug', async () => {
		at('ops');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Ops' })).toBeTruthy();
		expect(orgSelection.selected?.slug).toBe('acme');
	});

	it('does not flip the organization back when the person switches to one without the slug (IMM-2796)', async () => {
		at('ops');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Ops' })).toBeTruthy();
		expect(orgSelection.selected?.slug).toBe('acme');
		vi.mocked(goto).mockClear();
		// The switcher's choice: the default organization has no 'ops'.
		orgSelection.select(defaultOrg.id);
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/projects', { replaceState: true }));
		await new Promise((r) => setTimeout(r, 30));
		expect(orgSelection.selected?.slug).toBe('default');
		expect(screen.queryByRole('heading', { name: 'Ops' })).toBeNull();
	});

	it('says so exactly once when a link with ?org= switches the organization (IMM-2796)', async () => {
		orgNotice.clear();
		const show = vi.spyOn(orgNotice, 'show');
		at('ops', '?org=acme');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Ops' })).toBeTruthy();
		expect(orgSelection.selected?.slug).toBe('acme');
		expect(show).toHaveBeenCalledTimes(1);
		expect(orgNotice.message).toBe('Switched to acme');
		show.mockRestore();
	});

	it('says not found for a slug nobody has, and for one two other organizations share', async () => {
		at('nope');
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('No such project');
		cleanup();
		orgSelection.select(defaultOrg.id);
		vi.mocked(listProjects).mockResolvedValue([theirs, { ...theirs, id: 'x', organization_id: 'o-third', organization_slug: 'third' }]);
		at('research');
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('No such project');
	});

	it('redirects an old project id to the slug in its own organization, selecting it first, keeping the folder and file', async () => {
		vi.mocked(getProject).mockResolvedValue(theirs);
		orgSelection.select(defaultOrg.id);
		let selectedAtGoto = '';
		vi.mocked(goto).mockImplementation(async () => {
			selectedAtGoto = orgSelection.selected?.slug ?? '';
		});
		at(theirs.id, '?tab=files&path=docs&file=docs%2Fn.md');
		render(Page);
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/projects/research?tab=files&path=docs&file=docs%2Fn.md&org=acme', { replaceState: true }));
		expect(selectedAtGoto).toBe('acme');
		expect(getProject).toHaveBeenCalledWith(undefined, theirs.id);
	});

	it('replaces an org already on an old id link, and adds one to a bare id', async () => {
		vi.mocked(getProject).mockResolvedValue(mine);
		at(mine.id, '?org=acme&tab=files');
		render(Page);
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/projects/research?tab=files&org=default', { replaceState: true }));
		cleanup();
		vi.mocked(goto).mockClear();
		at(mine.id);
		render(Page);
		await waitFor(() => expect(goto).toHaveBeenCalledWith('/projects/research?org=default', { replaceState: true }));
	});

	it('lets a project whose slug looks like an id win over the id route', async () => {
		vi.mocked(listProjects).mockResolvedValue([project('real-id', '44444444-4444-4444-8444-444444444444', 'Odd slug', defaultOrg)]);
		at('44444444-4444-4444-8444-444444444444');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Odd slug' })).toBeTruthy();
		expect(getProject).not.toHaveBeenCalled();
		expect(goto).not.toHaveBeenCalled();
	});

	it('opens the organization a link names when the slug exists in two, and the selected one without it', async () => {
		orgSelection.select(defaultOrg.id);
		at('research', '?org=acme');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Acme research' })).toBeTruthy();
		expect(orgSelection.selected?.slug).toBe('acme');
		cleanup();
		orgSelection.select(acme.id);
		at('research');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Acme research' })).toBeTruthy();
		cleanup();
		orgSelection.select(defaultOrg.id);
		at('research');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Research' })).toBeTruthy();
	});

	it('ignores an org that is not one of the caller\'s', async () => {
		at('research', '?org=stranger');
		render(Page);
		expect(await screen.findByRole('heading', { name: 'Research' })).toBeTruthy();
		expect(orgSelection.selected?.slug).toBe('default');
	});

	it('resolves the slug again when the menu\'s organization changes', async () => {
		at('research');
		render(Page);
		await screen.findByRole('heading', { name: 'Research' });
		orgSelection.select(acme.id);
		expect(await screen.findByRole('heading', { name: 'Acme research' }, { timeout: 4000 })).toBeTruthy();
	});

	it('does not let the link\'s org override the menu after the person changes it', async () => {
		at('research', '?org=acme');
		render(Page);
		await screen.findByRole('heading', { name: 'Acme research' });
		orgSelection.select(defaultOrg.id);
		expect(await screen.findByRole('heading', { name: 'Research' }, { timeout: 4000 })).toBeTruthy();
	});

	it('says not found for an old id nobody can see', async () => {
		vi.mocked(getProject).mockRejectedValue(new ApiError(404, 'GET', undefined));
		at(mine.id);
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('No such project');
		expect(goto).not.toHaveBeenCalled();
	});
});

describe('the tabs (IMM-2779)', () => {
	it('shows Sessions by default, and links both tabs with the current one marked', async () => {
		render(Page);
		const nav = await screen.findByRole('navigation', { name: 'Project' });
		expect(within(nav).getByRole('link', { name: 'Sessions' }).getAttribute('href')).toBe('/projects/research?org=default');
		expect(within(nav).getByRole('link', { name: 'Sessions' }).getAttribute('aria-current')).toBe('page');
		expect(within(nav).getByRole('link', { name: 'Files' }).getAttribute('href')).toBe('/projects/research?tab=files&org=default');
		expect(within(nav).getByRole('link', { name: 'Files' }).getAttribute('aria-current')).toBeNull();
		await screen.findByRole('region', { name: 'Active sessions' }, { timeout: 4000 });
		expect(listProjectFiles).not.toHaveBeenCalled();
	});

	it('shows Files for ?tab=files without reading any session', async () => {
		at('research', '?tab=files');
		render(Page);
		const list = await screen.findByRole('list', { name: 'Files' }, { timeout: 4000 });
		expect(within(list).getByRole('link', { name: /docs/ }).getAttribute('href')).toBe('/projects/research?tab=files&path=docs&org=default');
		expect(within(screen.getByRole('navigation', { name: 'Project' })).getByRole('link', { name: 'Files' }).getAttribute('aria-current')).toBe('page');
		expect(listSessionPage).not.toHaveBeenCalled();
		expect(listProjectFiles).toHaveBeenCalledWith(expect.anything(), mine.id, '');
	});

	it('keeps Files working for a caller who may not read sessions', async () => {
		vi.mocked(listSessionPage).mockRejectedValue(new ApiError(403, 'GET', undefined));
		at('research', '?tab=files');
		render(Page);
		await screen.findByRole('list', { name: 'Files' }, { timeout: 4000 });
		expect(screen.queryByRole('alert')).toBeNull();
	});

	it('says so inside the Files tab when ProjectFiles: Read is missing', async () => {
		vi.mocked(listProjectFiles).mockRejectedValue(new ApiError(403, 'GET', undefined));
		at('research', '?tab=files');
		render(Page);
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have access to this project\'s files');
		expect(screen.getByRole('heading', { name: 'Research' })).toBeTruthy();
	});

	it('opens a folder from the deep link', async () => {
		at('research', '?tab=files&path=docs');
		render(Page);
		await screen.findByRole('list', { name: 'Files in docs' }, { timeout: 4000 });
		expect(listProjectFiles).toHaveBeenCalledWith(expect.anything(), mine.id, 'docs');
	});

	it('opens a file from the deep link by its path from the root, with its folder\'s Back link', async () => {
		const fetchMock = vi.fn<typeof fetch>().mockResolvedValue(new Response('hi', { status: 206, headers: { 'Content-Range': 'bytes 0-1/2' } }));
		vi.stubGlobal('fetch', fetchMock);
		at('research', '?tab=files&file=docs%2Fa%20b%2Fn.txt');
		render(Page);
		expect(await screen.findByTitle('Rendered n.txt')).toBeTruthy();
		expect(screen.getByRole('link', { name: 'Back to docs/a b' }).getAttribute('href')).toBe('/projects/research?tab=files&path=docs%2Fa%20b&org=default');
		expect(String(fetchMock.mock.calls[0][0])).toBe(`/api/v1/projects/${mine.id}/files/content?path=docs%2Fa%20b%2Fn.txt`);
		vi.unstubAllGlobals();
	});
});

describe('the Files tab gate, URL and no session (IMM-2760)', () => {
	const filesLink = () => screen.queryByRole('link', { name: 'Files' });

	it('switches tabs through the links, and a reload of the Files link lands on Files', async () => {
		render(Page);
		const nav = await screen.findByRole('navigation', { name: 'Project' });
		const href = within(nav).getByRole('link', { name: 'Files' }).getAttribute('href') as string;
		expect(href).toBe('/projects/research?tab=files&org=default');
		await screen.findByRole('region', { name: 'Active sessions' }, { timeout: 4000 });
		cleanup();
		// A reload: the same URL, a fresh page.
		const u = new URL(href, 'https://huddle.test');
		at('research', u.search);
		render(Page);
		await screen.findByRole('list', { name: 'Files' }, { timeout: 4000 });
		expect(screen.queryByRole('region', { name: 'Active sessions' })).toBeNull();
		expect(screen.getByRole('link', { name: 'Files' }).getAttribute('aria-current')).toBe('page');
		expect(screen.getByRole('link', { name: 'Sessions' }).getAttribute('aria-current')).toBeNull();
	});

	it('shows no Files tab to a caller without ProjectFiles: Read, and a ?tab=files link opens Sessions without listing files', async () => {
		vi.mocked(getMe).mockResolvedValue(as('Provider Manager', 'org:o-default'));
		at('research', '?tab=files');
		render(Page);
		const sessions = await screen.findByRole('link', { name: 'Sessions' });
		await waitFor(() => expect(getMe).toHaveBeenCalled());
		expect(sessions.getAttribute('aria-current')).toBe('page');
		expect(screen.queryByRole('list', { name: 'Files' })).toBeNull();
		expect(filesLink()).toBeNull();
		await screen.findByRole('region', { name: 'Active sessions' }, { timeout: 4000 });
		expect(listProjectFiles).not.toHaveBeenCalled();
	});

	it('shows no Files tab when /me failed, and one for a role bound in the organization', async () => {
		vi.mocked(getMe).mockRejectedValue(new ApiError(500, 'GET', undefined));
		render(Page);
		await screen.findByRole('region', { name: 'Active sessions' }, { timeout: 4000 });
		expect(filesLink()).toBeNull();
		cleanup();
		vi.mocked(getMe).mockResolvedValue(as('Organization Admin', 'org:o-default'));
		render(Page);
		await screen.findByRole('region', { name: 'Active sessions' }, { timeout: 4000 });
		expect(filesLink()).toBeTruthy();
	});

	it('does not start a session by opening the Files tab', async () => {
		at('research', '?tab=files');
		render(Page);
		await screen.findByRole('list', { name: 'Files' }, { timeout: 4000 });
		expect(createSession).not.toHaveBeenCalled();
		expect(listSessionPage).not.toHaveBeenCalled();
	});
});

describe('the Edit project link (IMM-2703)', () => {
	const header = async () => {
		render(Page);
		await screen.findByRole('heading', { name: 'Research' });
		return screen.getByRole('banner', { hidden: true }) as HTMLElement;
	};

	it('shows to an editor, to the project edit page', async () => {
		vi.mocked(getMe).mockResolvedValue(as('Organization Manager', mine.id));
		const h = await header();
		expect(within(h).getByRole('link', { name: 'Edit project' }).getAttribute('href')).toBe(`/projects?edit=${mine.id}`);
	});

	it('shows to an editor by their organization role', async () => {
		vi.mocked(getMe).mockResolvedValue(as('Organization Owner', `org:${defaultOrg.id}`));
		expect(within(await header()).getByRole('link', { name: 'Edit project' })).toBeTruthy();
	});

	it('is hidden from a caller who may not edit, and when /me failed', async () => {
		const h = await header();
		expect(within(h).queryByRole('link', { name: 'Edit project' })).toBeNull();
		cleanup();
		vi.mocked(getMe).mockRejectedValue(new Error('down'));
		expect(within(await header()).queryByRole('link', { name: 'Edit project' })).toBeNull();
	});
});

describe('the breadcrumb (IMM-2797)', () => {
	const trail = async () => {
		render(Page);
		await screen.findByRole('heading', { name: 'Research' });
		return screen.getByRole('navigation', { name: 'Breadcrumb' });
	};

	it('is Projects / the project, the project being the current page, with no other back link', async () => {
		const nav = await trail();
		expect([...nav.querySelectorAll('li')].map((li) => li.textContent?.trim())).toEqual(['Projects', 'Research']);
		expect(within(nav).getByRole('link', { name: 'Projects' }).getAttribute('href')).toBe('/projects');
		expect(nav.querySelector('[aria-current="page"]')?.textContent).toBe('Research');
		expect(screen.queryByRole('link', { name: 'Back to projects' })).toBeNull();
	});

	it('leads with the organization when there are several', async () => {
		vi.mocked(getMe).mockResolvedValue({ ...as('Contributor', mine.id), multiple_organizations: true } as Me);
		orgSelection.load('u', [{ ...defaultOrg, name: 'Default Org' }, acme]);
		const nav = await trail();
		expect(within(nav).getAllByRole('link').map((a) => [a.textContent?.trim(), a.getAttribute('href')])).toEqual([['Default Org', '/orgs/default'], ['Projects', '/projects']]);
	});

	it('is the one back on a failed load too', async () => {
		vi.mocked(getProject).mockRejectedValue(new ApiError(404, 'GET /x', { type: 'about:blank', status: 404, title: 'Not Found' }));
		vi.mocked(listProjects).mockResolvedValue([]);
		at('nope');
		render(Page);
		const nav = await screen.findByRole('navigation', { name: 'Breadcrumb' });
		expect(within(nav).getByRole('link', { name: 'Projects' }).getAttribute('href')).toBe('/projects');
	});
});

describe('touch targets and phone width (IMM-2779)', () => {
	// Layout is not computed in happy-dom, so the rules are read from the source, as the dashboard's width test does.
	const css = readFileSync('src/routes/projects/[slug]/+page.svelte', 'utf8');
	it('gives the tabs and the header links a 44px floor, and lets the page shrink below its content', () => {
		expect(css).toMatch(/\.tabs a \{[^}]*min-height: var\(--touch, 44px\);/);
		expect(css).toMatch(/\.lede a \{[^}]*min-height: var\(--touch, 44px\);/);
		expect(css).toMatch(/\.stack \{[^}]*min-width: 0;/);
	});
});

describe('the Organizations section menu (IMM-2941)', () => {
	it('is the left pane while the project page shows, and goes with it', async () => {
		render(Page);
		await screen.findByRole('heading', { name: 'Research' });
		await waitFor(() => expect(leftPane.current?.label).toBe('Organization'));
		expect(leftPane.current?.level).toBe('section');
		cleanup();
		expect(leftPane.current).toBeNull();
	});
});

describe('the Workflows tab (IMM-3036)', () => {
	const tabLink = () => screen.queryByRole('link', { name: 'Workflows' });

	it('is shown to a Contributor and opens the Run list and the runs', async () => {
		at('research', '?tab=workflows');
		render(Page);
		await screen.findByRole('heading', { name: 'Research' });
		expect(tabLink()?.getAttribute('href')).toBe('/projects/research?tab=workflows&org=default');
		expect(tabLink()?.getAttribute('aria-current')).toBe('page');
		expect(await screen.findByRole('button', { name: /^Run Issue flow/ })).toBeTruthy();
		expect(await screen.findByText('No runs yet.')).toBeTruthy();
	});

	it('is not shown to a Workflow Manager, who holds neither right in the project, and the link opens Sessions', async () => {
		vi.mocked(getMe).mockResolvedValue(as('Workflow Manager', `org:${defaultOrg.id}`));
		at('research', '?tab=workflows');
		render(Page);
		await screen.findByRole('heading', { name: 'Research' });
		expect(tabLink()).toBeNull();
		expect(screen.queryByRole('button', { name: /^Run / })).toBeNull();
	});
});

describe('the Run form’s Permission mode on the Workflows tab (IMM-3242)', () => {
	const modeSelect = async () => {
		at('research', '?tab=workflows');
		render(Page);
		await fireEvent.click(await screen.findByRole('button', { name: /^Run Issue flow/ }));
		return (await screen.findByLabelText('Permission mode')) as HTMLSelectElement;
	};
	const disabled = (s: HTMLSelectElement) => [...s.options].filter((o) => o.disabled).map((o) => o.value);

	afterEach(async () => {
		const actual = (await vi.importActual('$lib/api')) as typeof import('$lib/api');
		vi.mocked(projectAccess).mockImplementation(actual.projectAccess);
	});

	it('offers Auto and Auto-accept edits to a Contributor, who holds PermissionRules: Create', async () => {
		// The project default is not read here: that read is the run form's own test.
		const actual = (await vi.importActual('$lib/api')) as typeof import('$lib/api');
		vi.mocked(projectAccess).mockImplementation((me) => ({ ...actual.projectAccess(me), canReadPermissionRules: () => false }));
		expect(disabled(await modeSelect())).toEqual([]);
	});

	it('disables Auto and Auto-accept edits without PermissionRules: Create', async () => {
		// No fixed role holds Workflows: Run without Create, so the one right is taken away here.
		const actual = (await vi.importActual('$lib/api')) as typeof import('$lib/api');
		vi.mocked(projectAccess).mockImplementation((me) => ({ ...actual.projectAccess(me), canReadPermissionRules: () => false, canCreatePermissionRules: () => false }));
		const select = await modeSelect();
		expect(disabled(select)).toEqual(['accept_edits', 'auto']);
		expect(select.querySelector('option[value="auto"]')?.textContent).toBe('Auto (Needs the right to add always-allow rules)');
	});
});

describe('the title in the phone bar (IMM-3066)', () => {
	const none = createRawSnippet(() => ({ render: () => '<span></span>' }));
	const renderIt = () => render(Host, { layout: Page as unknown as Component<{ children: Snippet }>, children: none });
	const inBar = () => within(screen.getByTestId('phone-title'));

	it('registers the name in the bar on a phone and hides the in-page h1 from sight, not from screen readers', async () => {
		narrow.current = true;
		vi.mocked(getProject).mockResolvedValue(mine);
		renderIt();
		const h1 = await screen.findByRole('heading', { level: 1, name: 'Research' });
		expect(inBar().getByTestId('bar-name').textContent).toBe('Research');
		expect(h1.classList.contains('visually-hidden')).toBe(true);
	});

	it('registers nothing on desktop and keeps the h1 visible', async () => {
		narrow.current = false;
		vi.mocked(getProject).mockResolvedValue(mine);
		renderIt();
		const h1 = await screen.findByRole('heading', { level: 1, name: 'Research' });
		expect(inBar().queryByTestId('bar-name')).toBeNull();
		expect(barTitle.current).toBeNull();
		expect(h1.classList.contains('visually-hidden')).toBe(false);
	});
});

describe('the Edit project button beside the name in the phone bar (IMM-3067)', () => {
	const none = createRawSnippet(() => ({ render: () => '<span></span>' }));
	const renderIt = () => render(Host, { layout: Page as unknown as Component<{ children: Snippet }>, children: none });
	const inBar = () => within(screen.getByTestId('phone-title'));

	it('on a phone is in the bar after the name, absent from the page body, and opens the editor', async () => {
		narrow.current = true;
		vi.mocked(getMe).mockResolvedValue(as('Organization Manager', mine.id));
		vi.mocked(getProject).mockResolvedValue(mine);
		renderIt();
		await screen.findByRole('heading', { level: 1, name: 'Research' });
		const link = await inBar().findByRole('link', { name: 'Edit project' });
		expect(link.getAttribute('href')).toBe(`/projects?edit=${mine.id}`);
		const name = inBar().getByTestId('bar-name');
		expect(name.compareDocumentPosition(link) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(screen.getAllByRole('link', { name: 'Edit project' })).toHaveLength(1);
		expect(within(screen.getByRole('banner', { hidden: true })).queryByRole('link', { name: 'Edit project' })).toBeNull();
	});

	it('on desktop is in the page body and not in the bar', async () => {
		narrow.current = false;
		vi.mocked(getMe).mockResolvedValue(as('Organization Manager', mine.id));
		vi.mocked(getProject).mockResolvedValue(mine);
		renderIt();
		await screen.findByRole('heading', { level: 1, name: 'Research' });
		expect(within(screen.getByRole('banner', { hidden: true })).getByRole('link', { name: 'Edit project' })).toBeTruthy();
		expect(screen.getAllByRole('link', { name: 'Edit project' })).toHaveLength(1);
		expect(inBar().queryByRole('link', { name: 'Edit project' })).toBeNull();
	});

	it('on a phone is not shown to a caller who may not edit', async () => {
		narrow.current = true;
		vi.mocked(getProject).mockResolvedValue(mine);
		renderIt();
		await screen.findByRole('heading', { level: 1, name: 'Research' });
		expect(inBar().getByTestId('bar-name')).toBeTruthy();
		expect(screen.queryByRole('link', { name: 'Edit project' })).toBeNull();
	});
});

describe('no signed-in user (IMM-3078)', () => {
	it('offers sign-in, not a spinner, when /me returned nothing', async () => {
		orgSelection.clear();
		orgSelection.markSignedOut();
		at('research', '?tab=files&org=default&file=docs%2Fa.md');
		render(Page);
		await screen.findByText('You are not signed in.');
		expect(screen.getByRole('link', { name: 'Sign in with Google' }).getAttribute('href')).toBe('/auth/google');
		expect(screen.queryByText('Loading the project…')).toBeNull();
		expect(getProject).not.toHaveBeenCalled();
	});

	it('shows an error with Retry, not a spinner, when /me failed', async () => {
		orgSelection.clear();
		orgSelection.markMeFailed();
		render(Page);
		await screen.findByRole('alert');
		expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
		expect(screen.queryByText('Loading the project…')).toBeNull();
	});

	it('remembers the shared link, so sign-in comes back to it', async () => {
		at('research', '?tab=files&file=docs%2Fa.md');
		orgSelection.clear();
		orgSelection.markSignedOut();
		render(Page);
		const link = await screen.findByRole('link', { name: 'Sign in with Google' });
		expect(listProjects).not.toHaveBeenCalled();
		link.addEventListener('click', (e) => e.preventDefault());
		link.click();
		expect(JSON.parse(sessionStorage.getItem('huddle.signInReturn') ?? '{}').path).toBe('/projects/research?tab=files&file=docs%2Fa.md');
	});

	it('still waits quietly while it is not known yet who is signed in', async () => {
		orgSelection.clear();
		render(Page);
		expect(screen.getByText('Loading the project…')).toBeTruthy();
		expect(screen.queryByRole('link', { name: 'Sign in with Google' })).toBeNull();
	});
});
