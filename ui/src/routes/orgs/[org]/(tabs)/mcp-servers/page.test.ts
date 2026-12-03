import { describe, it, expect, vi, beforeEach } from 'vitest';
import { screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import Page from './+page.svelte';
import type { McpServer } from '$lib/api/mcpServers';
import { mcpRegistry, type McpRegistry } from '$lib/api/mcpRegistry';
import { acme, acmeAdmin, acmeOwner, contributor, providerManager, renderTab } from '$lib/testing/orgFixtures';

const route = vi.hoisted(() => ({ page: { url: new URL('http://huddle.test/orgs/acme/mcp-servers') } }));
vi.mock('$app/state', () => route);
const gotoMock = vi.hoisted(() => vi.fn());
vi.mock('$app/navigation', () => ({ goto: gotoMock }));
vi.mock('$lib/api/mcpRegistry', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, mcpRegistry: vi.fn() };
});
vi.mock('$lib/api/huddleMail', () => ({ getHuddleMail: vi.fn(), setHuddleMail: vi.fn() }));

const registryMock = vi.mocked(mcpRegistry);
Element.prototype.scrollIntoView = vi.fn();

const wiki: McpServer = {
	id: '11111111-1111-4111-8111-111111111111',
	name: 'wiki',
	tier: 'organization',
	url: 'https://wiki.example.com/mcp',
	transport: 'http',
	auth_kind: 'oauth',
	oauth_callback: 'web',
	enabled: true,
	status: 'needs_auth',
	status_detail: '',
	oauth_connected: false,
	client_secret_set: false,
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-23T00:00:00Z',
	updated_at: '2026-11-23T00:00:00Z'
};

function stub(): McpRegistry {
	const reg: McpRegistry = {
		path: '/x',
		list: vi.fn(async () => [wiki]),
		create: vi.fn(),
		patch: vi.fn(),
		remove: vi.fn(),
		connect: vi.fn(),
		disconnect: vi.fn(),
		setClient: vi.fn(),
		complete: vi.fn()
	};
	registryMock.mockReturnValue(reg);
	return reg;
}

beforeEach(() => {
	vi.clearAllMocks();
	route.page.url = new URL('http://huddle.test/orgs/acme/mcp-servers');
});

describe('organization MCP servers tab (IMM-2745)', () => {
	it.each([
		['an Organization Admin', acmeAdmin],
		['an Organization Owner', acmeOwner]
	])('lists the organization’s servers for %s, over the organization registry', async (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		const list = await screen.findByRole('list', { name: 'MCP servers' });
		expect(within(list).getByText('wiki', { selector: 'code' })).toBeTruthy();
		expect(registryMock).toHaveBeenCalledWith({ tier: 'organization', id: acme.id });
		expect(reg.list).toHaveBeenCalled();
		expect(screen.getByRole('button', { name: /Connect/ })).toBeTruthy();
	});

	it.each([
		['a Provider Manager', providerManager],
		['a Contributor', contributor],
		['nobody signed in', null]
	])('says what it needs, and loads nothing, for %s', (_n, me) => {
		const reg = stub();
		renderTab(Page, { me });
		expect(screen.getByRole('alert').textContent).toContain('needs an Organization Admin or Owner');
		expect(screen.queryByRole('list', { name: 'MCP servers' })).toBeNull();
		expect(reg.list).not.toHaveBeenCalled();
	});

	it('shows the sign-in outcome the callback brought, then drops it from the address', async () => {
		stub();
		route.page.url = new URL('http://huddle.test/orgs/acme/mcp-servers?mcp_server=wiki&mcp_result=connected');
		renderTab(Page);
		expect(await screen.findByText('Connected wiki.')).toBeTruthy();
		await waitFor(() => expect(gotoMock).toHaveBeenCalledWith('/orgs/acme/mcp-servers', { replaceState: true }));
	});

	it('warns about the whole organization when Connect is pressed', async () => {
		stub();
		renderTab(Page);
		await fireEvent.click(await screen.findByRole('button', { name: /Connect/ }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Connect wiki?' });
		expect(within(dialog).getByRole('note').textContent).toContain('Every member of this organization will act as you');
	});
});
