import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, within, cleanup, fireEvent } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import Layout from './+layout.svelte';
import Host from '$lib/testing/PaneOutlet.svelte';
import { leftPane } from '$lib/leftPane.svelte';
import { narrow } from '$lib/narrow.svelte';
import { barTitle } from '$lib/barTitle.svelte';
import ProvidersInLayout from '$lib/testing/ProvidersInLayout.svelte';
import { listOrganizations, listProjects, getMe, listOrganizationProviders } from '$lib/api';
import { orgTabs, currentOrgTab } from '$lib/components/orgTabs';
import { acme, other, research, user, acmeAdmin, acmeOwner, providerManager, contributor } from '$lib/testing/orgFixtures';

const gotoMock = vi.hoisted(() => vi.fn());
vi.mock('$app/navigation', () => ({ goto: gotoMock }));
const route = vi.hoisted(() => ({ page: { params: { org: 'acme' }, url: { pathname: '/orgs/acme' } } }));
vi.mock('$app/state', () => route);

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listOrganizations: vi.fn(), listProjects: vi.fn(), getMe: vi.fn(), listOrganizationProviders: vi.fn() };
});

const listOrgsMock = vi.mocked(listOrganizations);
const listProjectsMock = vi.mocked(listProjects);
const getMeMock = vi.mocked(getMe);

const child = createRawSnippet(() => ({ render: () => '<p>tab page</p>' }));

function at(pathname: string, org = 'acme') {
	route.page.params.org = org;
	route.page.url.pathname = pathname;
}

const tabNames = () => within(screen.getByRole('navigation', { name: 'Organization sections' })).getAllByRole('link').map((a) => a.textContent);
const currentTab = () => {
	const cur = screen
		.getAllByRole('link')
		.filter((a) => a.getAttribute('aria-current') === 'page')
		.map((a) => a.textContent);
	return cur;
};

beforeEach(() => {
	leftPane.clear();
	barTitle.clear();
	narrow.current = false;
	vi.clearAllMocks();
	at('/orgs/acme');
	listOrgsMock.mockResolvedValue([acme, other]);
	listProjectsMock.mockResolvedValue([research]);
	getMeMock.mockResolvedValue(acmeAdmin);
});

describe('the breadcrumb (IMM-2797)', () => {
	it('is Organizations / the organization, the organization being the current page', async () => {
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		const nav = screen.getByRole('navigation', { name: 'Breadcrumb' });
		expect(within(nav).getByRole('link', { name: 'Organizations' }).getAttribute('href')).toBe('/orgs');
		expect(nav.querySelector('[aria-current="page"]')?.textContent).toBe('Acme');
	});
});

describe('organization layout (IMM-2365)', () => {
	it('loads the organization and its projects once, and shows the name above the tabs and the page', async () => {
		render(Host, { layout: Layout, children: child });
		expect(await screen.findByRole('heading', { name: 'Acme' })).toBeTruthy();
		expect(listProjectsMock).toHaveBeenCalledWith(undefined, { organization: acme.id });
		expect(screen.getByText('tab page')).toBeTruthy();
	});

	it('shows all fourteen tabs, in order, to an Organization Admin', async () => {
		getMeMock.mockResolvedValue(acmeOwner);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(tabNames()).toEqual(['Details', 'Projects', 'Providers', 'Instructions', 'Email', 'MCP servers', 'Skills', 'Profiles', 'Integrations', 'Workflows', 'Permissions', 'Tokens', 'Roles and Access', 'Invitations']);
	});

	it('hides Roles and Access and Invitations from a Provider Manager', async () => {
		getMeMock.mockResolvedValue(providerManager);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(tabNames()).toEqual(['Details', 'Projects', 'Providers']);
	});

	it('shows the Workflows tab to every role that reads workflows in the organization, and to no other (IMM-2028)', async () => {
		for (const role of ['Workflow Manager', 'Organization Manager', 'Organization Admin', 'Organization Owner']) {
			getMeMock.mockResolvedValue(user([{ role, domain: `org:${acme.id}` }]));
			render(Host, { layout: Layout, children: child });
			await screen.findByRole('heading', { name: 'Acme' });
			expect(tabNames(), role).toContain('Workflows');
			cleanup();
		}
		// A Workflow Manager sees Workflows beside the two every member sees, and nothing else.
		getMeMock.mockResolvedValue(user([{ role: 'Workflow Manager', domain: `org:${acme.id}` }]));
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(tabNames()).toEqual(['Details', 'Projects', 'Workflows']);
		cleanup();
		for (const me of [providerManager, contributor, user([{ role: 'Workflow Manager', domain: `org:${other.id}` }])]) {
			getMeMock.mockResolvedValue(me);
			render(Host, { layout: Layout, children: child });
			await screen.findByRole('heading', { name: 'Acme' });
			expect(tabNames()).not.toContain('Workflows');
			cleanup();
		}
	});

	it('shows only Details and Projects to a lesser role, and to an Admin of another organization', async () => {
		getMeMock.mockResolvedValue(contributor);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(tabNames()).toEqual(['Details', 'Projects']);
		cleanup();
		getMeMock.mockResolvedValue(user([{ role: 'Organization Admin', domain: `org:${other.id}` }]));
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(tabNames()).toEqual(['Details', 'Projects']);
	});

	it('links each tab to its own path, under the slug', async () => {
		getMeMock.mockResolvedValue(acmeOwner);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		const nav = screen.getByRole('navigation', { name: 'Organization sections' });
		expect(within(nav).getAllByRole('link').map((a) => a.getAttribute('href'))).toEqual([
			'/orgs/acme',
			'/orgs/acme/projects',
			'/orgs/acme/providers',
			'/orgs/acme/instructions',
			'/orgs/acme/email',
			'/orgs/acme/mcp-servers',
			'/orgs/acme/skills',
			'/orgs/acme/profiles',
			'/orgs/acme/integrations',
			'/orgs/acme/workflows',
			'/orgs/acme/permissions',
			'/orgs/acme/tokens',
			'/orgs/acme/access',
			'/orgs/acme/invitations'
		]);
	});

	it.each([
		['/orgs/acme', 'Details'],
		['/orgs/acme/', 'Details'],
		['/orgs/acme/projects', 'Projects'],
		['/orgs/acme/providers', 'Providers'],
		['/orgs/acme/instructions', 'Instructions'],
		['/orgs/acme/integrations', 'Integrations'],
		['/orgs/acme/email', 'Email'],
		['/orgs/acme/mcp-servers', 'MCP servers'],
		['/orgs/acme/workflows', 'Workflows'],
		['/orgs/acme/workflows/11111111-1111-4111-8111-111111111111', 'Workflows'],
		['/orgs/acme/tokens', 'Tokens'],
		['/orgs/acme/access', 'Roles and Access'],
		['/orgs/acme/invitations', 'Invitations']
	])('marks the tab a deep link to %s opens (%s) as current, and no other', async (pathname, label) => {
		getMeMock.mockResolvedValue(acmeOwner);
		at(pathname);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(currentTab().filter((t) => tabNames().includes(t))).toEqual([label]);
	});

	it('selects the tab the same way when the organization is addressed by id', async () => {
		getMeMock.mockResolvedValue(acmeOwner);
		at(`/orgs/${acme.id}/invitations`, acme.id);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		expect(currentTab()).toEqual(['Invitations']);
		// The links use the slug whichever way the page was reached.
		expect(screen.getByRole('link', { name: 'Details' }).getAttribute('href')).toBe('/orgs/acme');
	});

	it('says not found, with no tabs, for an organization the caller is not in', async () => {
		listOrgsMock.mockResolvedValue([other]);
		render(Host, { layout: Layout, children: child });
		expect(await screen.findByRole('heading', { name: 'Not found' })).toBeTruthy();
		expect(screen.queryByRole('navigation', { name: 'Organization sections' })).toBeNull();
		expect(screen.queryByText('tab page')).toBeNull();
	});
});

describe('the section menu (IMM-2941)', () => {
	it('is in the left pane, not in the page, with Back to Sessions above the entries', async () => {
		getMeMock.mockResolvedValue(acmeOwner);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		const pane = screen.getByTestId('left-pane');
		const menu = within(pane).getByRole('navigation', { name: 'Organization sections' });
		expect(within(menu).getByRole('button', { name: /Back/ })).toBeTruthy();
		// The page itself carries no tab bar any more.
		expect(screen.getAllByRole('navigation', { name: 'Organization sections' })).toHaveLength(1);
		expect(pane.contains(screen.getByText('tab page'))).toBe(false);
	});

	it('goes back to Sessions on Back and on Escape', async () => {
		getMeMock.mockResolvedValue(acmeOwner);
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		await fireEvent.click(screen.getByRole('button', { name: /Back/ }));
		expect(gotoMock).toHaveBeenLastCalledWith('/');
		gotoMock.mockClear();
		window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }));
		expect(gotoMock).toHaveBeenCalledWith('/');
	});
});

describe('document title and scrolling', () => {
	it('titles the page by section and organization', async () => {
		getMeMock.mockResolvedValue(acmeOwner);
		at('/orgs/acme/access');
		render(Host, { layout: Layout, children: child });
		await screen.findByRole('heading', { name: 'Acme' });
		await vi.waitFor(() => expect(document.title).toBe('Roles and Access - Acme'));
	});
});

describe('providers tab inside the layout', () => {
	it('uses the layout\'s organization and caller: one listOrganizations and one getMe, and no second loading state', async () => {
		getMeMock.mockResolvedValue(providerManager);
		vi.mocked(listOrganizationProviders).mockResolvedValue([]);
		at('/orgs/acme/providers');
		render(ProvidersInLayout);
		await screen.findByRole('heading', { name: 'Acme' });
		expect(await screen.findByText('No providers yet. Add one to get started.')).toBeTruthy();
		expect(listOrgsMock).toHaveBeenCalledTimes(1);
		expect(getMeMock).toHaveBeenCalledTimes(1);
		expect(screen.queryByText('Not found')).toBeNull();
	});
});

describe('tab helpers', () => {
	it('names the tab by the first segment after the organization, whatever the organization is', () => {
		expect(currentOrgTab('/orgs/x')).toBe('details');
		expect(currentOrgTab('/orgs/x/access')).toBe('access');
		expect(currentOrgTab('/orgs/x/access/')).toBe('access');
		expect(currentOrgTab('/orgs/access')).toBe('details');
		expect(currentOrgTab('/orgs/x/other')).toBeNull();
	});

	it('offers Providers on Providers: Read and the other two on RoleBindings: Read', () => {
		const keys = (m: Parameters<typeof orgTabs>[1]) => orgTabs(acme, m).map((t) => t.key);
		expect(keys(null)).toEqual(['details', 'projects']);
		expect(keys(providerManager)).toContain('providers');
		expect(keys(providerManager)).not.toContain('access');
		expect(keys(acmeAdmin)).toContain('invitations');
		expect(keys(acmeAdmin)).toContain('providers');
	});

	it('offers Instructions to an Organization Admin and Owner only (IMM-2567)', () => {
		const keys = (m: Parameters<typeof orgTabs>[1]) => orgTabs(acme, m).map((t) => t.key);
		expect(keys(acmeAdmin)).toContain('instructions');
		expect(keys(acmeOwner)).toContain('instructions');
		expect(keys(providerManager)).not.toContain('instructions');
		expect(keys(contributor)).not.toContain('instructions');
		expect(keys(null)).not.toContain('instructions');
	});

	it('offers Email to an Organization Admin and Owner only (IMM-2753)', () => {
		const keys = (m: Parameters<typeof orgTabs>[1]) => orgTabs(acme, m).map((t) => t.key);
		expect(keys(acmeAdmin)).toContain('email');
		expect(keys(acmeOwner)).toContain('email');
		expect(keys(providerManager)).not.toContain('email');
		expect(keys(contributor)).not.toContain('email');
		expect(keys(null)).not.toContain('email');
	});

	it('offers MCP servers to an Organization Admin and Owner only (IMM-2745)', () => {
		const keys = (m: Parameters<typeof orgTabs>[1]) => orgTabs(acme, m).map((t) => t.key);
		expect(keys(acmeAdmin)).toContain('mcp');
		expect(keys(acmeOwner)).toContain('mcp');
		expect(keys(providerManager)).not.toContain('mcp');
		expect(keys(contributor)).not.toContain('mcp');
		expect(keys(null)).not.toContain('mcp');
	});

	it('offers Permissions to an Organization Admin and Owner only (IMM-2908)', () => {
		const keys = (m: Parameters<typeof orgTabs>[1]) => orgTabs(acme, m).map((t) => t.key);
		expect(keys(acmeAdmin)).toContain('permissions');
		expect(keys(acmeOwner)).toContain('permissions');
		expect(keys(providerManager)).not.toContain('permissions');
		expect(keys(contributor)).not.toContain('permissions');
		expect(keys(null)).not.toContain('permissions');
		expect(orgTabs(acme, acmeAdmin).find((t) => t.key === 'permissions')?.href).toBe('/orgs/acme/permissions');
		expect(currentOrgTab('/orgs/acme/permissions')).toBe('permissions');
	});

	it('offers Tokens to an Organization Admin and Owner only: Organizations: Patch (IMM-2843)', () => {
		const keys = (m: Parameters<typeof orgTabs>[1]) => orgTabs(acme, m).map((t) => t.key);
		expect(keys(acmeAdmin)).toContain('tokens');
		expect(keys(acmeOwner)).toContain('tokens');
		expect(keys(providerManager)).not.toContain('tokens');
		expect(keys(contributor)).not.toContain('tokens');
		expect(keys(null)).not.toContain('tokens');
		expect(orgTabs(acme, acmeAdmin).find((t) => t.key === 'tokens')?.href).toBe('/orgs/acme/tokens');
	});
});

describe('the title in the phone bar (IMM-3066)', () => {
	it('registers the organization name in the bar on a phone and hides the in-page h1 from sight, not from screen readers', async () => {
		narrow.current = true;
		render(Host, { layout: Layout, children: child });
		const h1 = await screen.findByRole('heading', { level: 1, name: 'Acme' });
		expect(within(screen.getByTestId('phone-title')).getByTestId('bar-name').textContent).toBe('Acme');
		expect(h1.classList.contains('visually-hidden')).toBe(true);
	});

	it('registers nothing on desktop and keeps the h1 visible', async () => {
		render(Host, { layout: Layout, children: child });
		const h1 = await screen.findByRole('heading', { level: 1, name: 'Acme' });
		expect(within(screen.getByTestId('phone-title')).queryByTestId('bar-name')).toBeNull();
		expect(barTitle.current).toBeNull();
		expect(h1.classList.contains('visually-hidden')).toBe(false);
	});
});
