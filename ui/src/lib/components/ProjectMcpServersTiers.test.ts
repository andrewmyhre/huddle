import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectMcpServers from './ProjectMcpServers.svelte';
import { ApiError } from '$lib/api';
import { mcpRegistry, type McpRegistry } from '$lib/api/mcpRegistry';
import { listMcpServers, setMcpOverride, type McpServer } from '$lib/api/mcpServers';

// The tiers of the MCP servers list (IMM-2745, epic IMM-2724): the project's
// inherited rows and their switch, and the organization and install pages,
// which are the same component over another registry.

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listProjectSecrets: vi.fn().mockResolvedValue([]) };
});
vi.mock('$lib/api/mcpServers', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listMcpServers: vi.fn(), setMcpOverride: vi.fn() };
});
vi.mock('$lib/api/mcpRegistry', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, mcpRegistry: vi.fn() };
});
vi.mock('$lib/api/huddleMail', () => ({
	getHuddleMail: vi.fn(() => new Promise(() => {})),
	setHuddleMail: vi.fn()
}));

Element.prototype.scrollIntoView = vi.fn();

const PROJECT = '33333333-3333-4333-8333-333333333333';
const listMock = vi.mocked(listMcpServers);
const overrideMock = vi.mocked(setMcpOverride);
const registryMock = vi.mocked(mcpRegistry);
const realRegistry = (await vi.importActual<typeof import('$lib/api/mcpRegistry')>('$lib/api/mcpRegistry')).mcpRegistry;

const server = (over: Partial<McpServer> = {}): McpServer => ({
	id: '11111111-1111-4111-8111-111111111111',
	name: 'wiki',
	tier: 'organization',
	url: 'https://wiki.example.com/mcp',
	transport: 'http',
	auth_kind: 'oauth',
	oauth_callback: 'web',
	enabled: true,
	status: 'connected',
	status_detail: '',
	oauth_connected: true,
	client_secret_set: false,
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-23T00:00:00Z',
	updated_at: '2026-11-23T00:00:00Z',
	effective_enabled: true,
	...over
});

// Every button on a row but the Tools button, which only shows the project's choice of tools (IMM-2870).
const controls = (el: HTMLElement) => within(el).queryAllByRole('button').map((b) => b.textContent?.trim()).filter((t) => !t?.startsWith('Tools'));

async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'MCP servers' });
	return within(list).getByText(name, { selector: 'code' }).closest('li') as HTMLElement;
}

beforeEach(() => {
	vi.clearAllMocks();
	// The project page runs the real registry over the (mocked) project functions.
	registryMock.mockImplementation(realRegistry);
	listMock.mockResolvedValue([]);
	overrideMock.mockResolvedValue(server());
});
afterEach(cleanup);

describe('a project’s inherited servers', () => {
	const inherited = () => [
		server({ id: 'a', name: 'wiki', tier: 'organization' }),
		server({ id: 'b', name: 'docs', tier: 'install', override_enabled: false, effective_enabled: false }),
		server({ id: 'c', name: 'dead', tier: 'install', enabled: false, effective_enabled: false }),
		server({ id: 'd', name: 'own', tier: 'project' })
	];

	it('labels each tier, says where it is managed, and leaves a project’s own server unlabelled', async () => {
		listMock.mockResolvedValue(inherited());
		render(ProjectMcpServers, { projectID: PROJECT, canManage: true });
		const wiki = await row('wiki');
		expect(within(wiki).getByText('Organization')).toBeTruthy();
		expect(wiki.textContent).toContain('Inherited from the organization. Manage it in the organization’s MCP servers tab.');
		const docs = await row('docs');
		expect(within(docs).getByText('Install')).toBeTruthy();
		expect(docs.textContent).toContain('Inherited from the install. Manage it in Settings.');
		const own = await row('own');
		expect(within(own).queryByText('Organization')).toBeNull();
		expect(within(own).queryByText('Install')).toBeNull();
		expect(own.textContent).not.toContain('Inherited from');
		expect(within(own).queryByRole('checkbox', { name: /Use in this project/ })).toBeNull();
	});

	it('shows the switch on for an untouched server, off with a chip for an overridden one', async () => {
		listMock.mockResolvedValue(inherited());
		render(ProjectMcpServers, { projectID: PROJECT, canManage: true });
		const wiki = await row('wiki');
		expect((within(wiki).getByRole('checkbox', { name: /Use in this project/ }) as HTMLInputElement).checked).toBe(true);
		expect(within(wiki).queryByText('Off in this project')).toBeNull();
		const docs = await row('docs');
		expect((within(docs).getByRole('checkbox', { name: /Use in this project/ }) as HTMLInputElement).checked).toBe(false);
		expect(within(docs).getByText('Off in this project')).toBeTruthy();
		expect(docs.classList.contains('dim')).toBe(true);
		expect(wiki.classList.contains('dim')).toBe(false);
	});

	it('turns a server off for this project and back on, through the override route only', async () => {
		listMock.mockResolvedValue(inherited());
		overrideMock.mockResolvedValueOnce(server({ id: 'a', name: 'wiki', override_enabled: false, effective_enabled: false }));
		render(ProjectMcpServers, { projectID: PROJECT, canManage: true });
		let wiki = await row('wiki');
		await fireEvent.click(within(wiki).getByRole('checkbox', { name: /Use in this project/ }));
		await waitFor(() => expect(overrideMock).toHaveBeenCalledWith(undefined, PROJECT, 'a', false));
		wiki = await row('wiki');
		await waitFor(() => expect(within(wiki).getByText('Off in this project')).toBeTruthy());
		overrideMock.mockResolvedValueOnce(server({ id: 'a', name: 'wiki' }));
		await fireEvent.click(within(wiki).getByRole('checkbox', { name: /Use in this project/ }));
		await waitFor(() => expect(overrideMock).toHaveBeenLastCalledWith(undefined, PROJECT, 'a', true));
		await waitFor(() => expect(within(wiki).queryByText('Off in this project')).toBeNull());
		expect(registryMock).toHaveBeenCalled();
	});

	it('cannot switch on a server that its own tier disabled, and says why', async () => {
		listMock.mockResolvedValue(inherited());
		render(ProjectMcpServers, { projectID: PROJECT, canManage: true });
		const dead = await row('dead');
		expect((within(dead).getByRole('checkbox', { name: /Use in this project/ }) as HTMLInputElement).disabled).toBe(true);
		expect(within(dead).getByText('Disabled')).toBeTruthy();
		expect(dead.textContent).toContain('It is disabled at its own tier, so no project uses it.');
	});

	it('offers a member who cannot manage the project the labels and no switch', async () => {
		listMock.mockResolvedValue(inherited());
		render(ProjectMcpServers, { projectID: PROJECT, canManage: false });
		const wiki = await row('wiki');
		expect(within(wiki).getByText('Organization')).toBeTruthy();
		expect(within(wiki).queryByRole('checkbox')).toBeNull();
		expect(controls(wiki)).toEqual([]);
	});

	it('shows a refusal, and reads the list again so the switch is not left lying', async () => {
		listMock.mockResolvedValue(inherited());
		overrideMock.mockRejectedValueOnce(new ApiError(403, 'PUT x'));
		render(ProjectMcpServers, { projectID: PROJECT, canManage: true });
		const wiki = await row('wiki');
		await fireEvent.click(within(wiki).getByRole('checkbox', { name: /Use in this project/ }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to change this project’s MCP servers');
		await waitFor(() => expect(listMock).toHaveBeenCalledTimes(2));
	});
});

// A registry that answers from memory, for the organization and install pages.
function stubRegistry(servers: McpServer[]): McpRegistry {
	const reg: McpRegistry = {
		path: '/x',
		list: vi.fn(async () => servers),
		create: vi.fn(async () => server({ name: 'notes' })),
		patch: vi.fn(async () => server()),
		remove: vi.fn(async () => undefined),
		connect: vi.fn(async () => ({ authorize_url: 'https://auth.example.com/authorize?state=abc' })),
		disconnect: vi.fn(async () => undefined),
		setClient: vi.fn(async () => undefined),
		complete: vi.fn(async () => server())
	};
	registryMock.mockReturnValue(reg);
	return reg;
}

describe('the organization page', () => {
	const scope = { tier: 'organization', id: 'acme' } as const;

	it('reads the organization registry and shows its servers with the controls', async () => {
		const reg = stubRegistry([server({ status: 'needs_auth', oauth_connected: false })]);
		render(ProjectMcpServers, { scope, canManage: true });
		const wiki = await row('wiki');
		expect(registryMock).toHaveBeenCalledWith(scope);
		expect(reg.list).toHaveBeenCalled();
		expect(within(wiki).getByRole('button', { name: /Connect/ })).toBeTruthy();
		expect(within(wiki).getByRole('button', { name: /Delete/ })).toBeTruthy();
		// A row at its own tier has no tier chip and no "use in this project" switch.
		expect(within(wiki).queryByText('Organization')).toBeNull();
		expect(wiki.textContent).not.toContain('Inherited from');
		// Which tools load is a project's choice (IMM-2870), so a tier's own page has no Tools button.
		expect(within(wiki).queryByRole('button', { name: /Tools/ })).toBeNull();
		expect(screen.getByText(/inherited by every project of this organization/)).toBeTruthy();
		// Huddle Mail is the project's own opt-in, not this page's.
		expect(screen.queryByText(/Huddle Mail/)).toBeNull();
	});

	it('warns that everyone in the organization acts as the connecting account, in every project', async () => {
		const reg = stubRegistry([server({ status: 'needs_auth', oauth_connected: false })]);
		const navigate = vi.fn();
		render(ProjectMcpServers, { scope, canManage: true, navigate });
		const wiki = await row('wiki');
		await fireEvent.click(within(wiki).getByRole('button', { name: /Connect/ }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Connect wiki?' });
		const note = within(dialog).getByRole('note').textContent ?? '';
		expect(note).toContain('Every member of this organization will act as you on wiki.example.com, in every project of the organization.');
		expect(note).not.toContain('in this project will');
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Connect' }));
		await waitFor(() => expect(reg.connect).toHaveBeenCalledWith('11111111-1111-4111-8111-111111111111', { allow_write: false }));
		await waitFor(() => expect(navigate).toHaveBeenCalledWith('https://auth.example.com/authorize?state=abc'));
	});

	it('offers controls only on a row of its own tier, never on a stray row of another', async () => {
		stubRegistry([server({ id: 'a', name: 'wiki' }), server({ id: 'b', name: 'strays', tier: 'install' })]);
		render(ProjectMcpServers, { scope, canManage: true });
		expect(within(await row('wiki')).getByRole('button', { name: /Connect|Reconnect/ })).toBeTruthy();
		expect(within(await row('strays')).queryByRole('button')).toBeNull();
		expect(within(await row('strays')).queryByRole('checkbox')).toBeNull();
	});

	it('adds a server without offering a header secret, which has no store above the project', async () => {
		const reg = stubRegistry([]);
		render(ProjectMcpServers, { scope, canManage: true });
		const form = await screen.findByRole('form', { name: 'Add an MCP server' });
		expect(within(form).getByRole('radio', { name: 'OAuth' })).toBeTruthy();
		expect(within(form).getByRole('radio', { name: 'None' })).toBeTruthy();
		expect(within(form).queryByRole('radio', { name: /header/ })).toBeNull();
		await fireEvent.input(within(form).getByLabelText('Server address'), { target: { value: 'https://notes.example.com/mcp' } });
		await fireEvent.input(within(form).getByLabelText('Server name'), { target: { value: 'notes' } });
		await fireEvent.click(within(form).getByRole('button', { name: 'Add server' }));
		await waitFor(() => expect(reg.create).toHaveBeenCalled());
		expect(vi.mocked(reg.create).mock.calls[0][0]).toMatchObject({ name: 'notes', auth_kind: 'oauth' });
	});

	it('shows a 403 as the organization’s, not the project’s', async () => {
		const reg = stubRegistry([server()]);
		vi.mocked(reg.patch).mockRejectedValueOnce(new ApiError(403, 'PATCH x'));
		render(ProjectMcpServers, { scope, canManage: true });
		const wiki = await row('wiki');
		await fireEvent.click(within(wiki).getByRole('checkbox', { name: /Enabled/ }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to change this organization’s MCP servers');
	});
});

describe('the Admin page', () => {
	const scope = { tier: 'install' } as const;

	it('warns that every user of the installation acts as the connecting account', async () => {
		stubRegistry([server({ tier: 'install', status: 'needs_auth', oauth_connected: false })]);
		render(ProjectMcpServers, { scope, canManage: true });
		const wiki = await row('wiki');
		await fireEvent.click(within(wiki).getByRole('button', { name: /Connect/ }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Connect wiki?' });
		const note = within(dialog).getByRole('note').textContent ?? '';
		expect(note).toContain('Every user of this installation will act as the account you sign in with on wiki.example.com');
		expect(note).toContain('Connect a dedicated service account, never a personal one.');
		expect(screen.getByText(/inherited by every project of every organization/)).toBeTruthy();
	});

	it('uses the install registry and the installation’s own words for a refusal', async () => {
		const reg = stubRegistry([server({ tier: 'install' })]);
		vi.mocked(reg.patch).mockRejectedValueOnce(new ApiError(403, 'PATCH x'));
		render(ProjectMcpServers, { scope, canManage: true });
		expect(registryMock).toHaveBeenCalledWith(scope);
		const wiki = await row('wiki');
		await fireEvent.click(within(wiki).getByRole('checkbox', { name: /Enabled/ }));
		expect((await screen.findByRole('alert')).textContent).toContain('do not have permission to change the installation’s MCP servers');
	});
});
