import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import PersonalMcpServers from './PersonalMcpServers.svelte';
import { ApiError } from '$lib/api';
import {
	completeMcpOAuth,
	connectMcpServer,
	createMcpServer,
	deleteMcpServer,
	disconnectMcpServer,
	listMcpServers,
	patchMcpServer,
	setMcpClient,
	type McpServer
} from '$lib/api/personalMcp';

vi.mock('$lib/api/personalMcp', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listMcpServers: vi.fn(),
		createMcpServer: vi.fn(),
		patchMcpServer: vi.fn(),
		deleteMcpServer: vi.fn(),
		connectMcpServer: vi.fn(),
		completeMcpOAuth: vi.fn(),
		disconnectMcpServer: vi.fn(),
		setMcpClient: vi.fn()
	};
});

Element.prototype.scrollIntoView = vi.fn();

const listMock = vi.mocked(listMcpServers);
const createMock = vi.mocked(createMcpServer);
const patchMock = vi.mocked(patchMcpServer);
const deleteMock = vi.mocked(deleteMcpServer);
const connectMock = vi.mocked(connectMcpServer);
const completeMock = vi.mocked(completeMcpOAuth);
const disconnectMock = vi.mocked(disconnectMcpServer);
const clientMock = vi.mocked(setMcpClient);

const server = (over: Partial<McpServer> = {}): McpServer => ({
	id: '11111111-1111-4111-8111-111111111111',
	name: 'my_wiki',
	tier: 'personal',
	url: 'https://wiki.example.com/mcp',
	transport: 'http',
	auth_kind: 'oauth',
	oauth_callback: 'web',
	enabled: true,
	status: 'needs_auth',
	status_detail: 'Not connected: sign in to connect this server.',
	oauth_connected: false,
	client_secret_set: false,
	created_by: 'u1',
	updated_by: 'u1',
	created_at: '2026-11-25T00:00:00Z',
	updated_at: '2026-11-25T00:00:00Z',
	...over
});

const problem = (status: number, detail: string, extra: object = {}) =>
	new ApiError(status, 'POST x', {
		status,
		title: 'x',
		detail,
		...extra
	} as never);

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([server()]);
	createMock.mockResolvedValue(server({ name: 'my_notes' }));
	patchMock.mockResolvedValue(server({ enabled: false }));
	deleteMock.mockResolvedValue(undefined);
	completeMock.mockResolvedValue(server({ status: 'connected', oauth_connected: true }));
	connectMock.mockResolvedValue({
		authorize_url: 'https://auth.example.com/authorize?state=abc'
	});
	disconnectMock.mockResolvedValue(undefined);
	clientMock.mockResolvedValue(undefined);
});
afterEach(cleanup);

async function row(name: string): Promise<HTMLElement> {
	const list = await screen.findByRole('list', { name: 'Your MCP servers' });
	return within(list).getByText(name, { selector: 'code' }).closest('li') as HTMLElement;
}

describe('the personal list (IMM-2750)', () => {
	it('calls the personal list route and says when there are none', async () => {
		listMock.mockResolvedValue([]);
		render(PersonalMcpServers);
		expect(await screen.findByText('You have no personal MCP servers yet.')).toBeTruthy();
		expect(listMock).toHaveBeenCalledWith();
	});

	it('shows host, auth and the server’s own status detail, with a word and an icon per status, and no tier chip', async () => {
		listMock.mockResolvedValue([
			server({
				name: 'my_a',
				status: 'connected',
				status_detail: '',
				oauth_connected: true
			}),
			server({
				id: '2',
				name: 'my_b',
				status: 'error',
				status_detail: 'The server could not be reached.'
			})
		]);
		render(PersonalMcpServers);
		const a = await row('my_a');
		expect(within(a).getByText(/Connected/)).toBeTruthy();
		expect(a.textContent).toContain('wiki.example.com');
		const b = await row('my_b');
		expect(within(b).getByText(/Error/)).toBeTruthy();
		expect(within(b).getByText('The server could not be reached.')).toBeTruthy();
		expect(b.querySelector('.chip-tier')).toBeNull();
	});

	it('shows Connect for a signed-out oauth server (no Disconnect) and Reconnect plus Disconnect for a connected one', async () => {
		listMock.mockResolvedValue([
			server(),
			server({
				id: '2',
				name: 'my_b',
				status: 'connected',
				oauth_connected: true
			})
		]);
		render(PersonalMcpServers);
		const a = await row('my_wiki');
		expect(within(a).getByRole('button', { name: /^Connect/ })).toBeTruthy();
		expect(within(a).queryByRole('button', { name: /Reconnect/ })).toBeNull();
		expect(within(a).queryByRole('button', { name: /Disconnect/ })).toBeNull();
		const b = await row('my_b');
		expect(within(b).getByRole('button', { name: /Reconnect/ })).toBeTruthy();
		expect(within(b).getByRole('button', { name: /Disconnect/ })).toBeTruthy();
	});

	it('offers no Connect for a server with no sign-in, but still Delete and the enabled switch', async () => {
		listMock.mockResolvedValue([server({ auth_kind: 'none', status: 'connected' })]);
		render(PersonalMcpServers);
		const r = await row('my_wiki');
		expect(within(r).queryByRole('button', { name: /Connect/ })).toBeNull();
		expect(within(r).getByRole('button', { name: /Delete/ })).toBeTruthy();
		expect(within(r).getByRole('checkbox')).toBeTruthy();
	});

	it('shows the list error as text', async () => {
		listMock.mockRejectedValue(problem(500, 'boom'));
		render(PersonalMcpServers);
		expect(await screen.findByText('Could not load your MCP servers. Please try again.')).toBeTruthy();
	});

	it('gives every button and field a 44px floor', () => {
		const css = import.meta.glob('./PersonalMcpServers.svelte', {
			query: '?raw',
			import: 'default',
			eager: true
		});
		const text = Object.values(css)[0] as string;
		expect((text.match(/min-height: 44px/g) ?? []).length).toBeGreaterThanOrEqual(3);
		expect(text).toMatch(/\.mcp :global\(\.button\)\s*\{[^}]*min-height: 44px/);
	});
});

describe('connect, reconnect and disconnect', () => {
	it('asks first, says only the user acts, then sends the browser to the sign-in address', async () => {
		const navigate = vi.fn();
		render(PersonalMcpServers, { navigate });
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /^Connect/ }));
		const dialog = await screen.findByRole('alertdialog', {
			name: 'Connect my_wiki?'
		});
		expect(dialog.textContent).toContain('Sessions you start will act as you on wiki.example.com');
		expect(connectMock).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Connect' }));
		await waitFor(() => expect(navigate).toHaveBeenCalledWith('https://auth.example.com/authorize?state=abc'));
		expect(connectMock).toHaveBeenCalledWith(undefined, '11111111-1111-4111-8111-111111111111', { allow_write: false });
	});

	it('never navigates to an address that is not plain https', async () => {
		connectMock.mockResolvedValue({ authorize_url: 'javascript:alert(1)' });
		const navigate = vi.fn();
		render(PersonalMcpServers, { navigate });
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /^Connect/ }));
		await fireEvent.click(
			within(await screen.findByRole('alertdialog')).getByRole('button', {
				name: 'Connect'
			})
		);
		expect(await screen.findByRole('alert')).toBeTruthy();
		expect(navigate).not.toHaveBeenCalled();
	});

	it('shows the server’s own refusal text when a connect is refused', async () => {
		connectMock.mockRejectedValue(problem(502, 'invalid_scope: no such scope', { code: 'oauth_refused' }));
		render(PersonalMcpServers, { navigate: vi.fn() });
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /^Connect/ }));
		await fireEvent.click(
			within(await screen.findByRole('alertdialog')).getByRole('button', {
				name: 'Connect'
			})
		);
		expect((await screen.findByRole('alert')).textContent).toContain('The MCP server said: invalid_scope: no such scope');
	});

	it('opens the manual client form on a needs_manual_client 409', async () => {
		connectMock.mockRejectedValue(problem(409, 'needs a client', { code: 'needs_manual_client' }));
		render(PersonalMcpServers, { navigate: vi.fn() });
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /^Connect/ }));
		await fireEvent.click(
			within(await screen.findByRole('alertdialog')).getByRole('button', {
				name: 'Connect'
			})
		);
		const form = await screen.findByRole('form', {
			name: 'OAuth client for my_wiki'
		});
		await fireEvent.input(within(form).getByLabelText('Client id'), {
			target: { value: 'cid' }
		});
		await fireEvent.submit(form);
		await waitFor(() => expect(clientMock).toHaveBeenCalledWith(undefined, '11111111-1111-4111-8111-111111111111', { client_id: 'cid' }));
	});

	it('disconnects after a confirmation and reloads', async () => {
		listMock.mockResolvedValue([server({ status: 'connected', oauth_connected: true })]);
		render(PersonalMcpServers);
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /Disconnect/ }));
		const dialog = await screen.findByRole('alertdialog', {
			name: 'Disconnect my_wiki?'
		});
		expect(disconnectMock).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Disconnect' }));
		await waitFor(() => expect(disconnectMock).toHaveBeenCalledWith(undefined, '11111111-1111-4111-8111-111111111111'));
		expect(await screen.findByText(/my_wiki disconnected/)).toBeTruthy();
		expect(listMock).toHaveBeenCalledTimes(2);
	});

	it('finishes a paste-back sign-in and says so', async () => {
		listMock.mockResolvedValue([server({ oauth_callback: 'loopback' })]);
		render(PersonalMcpServers);
		await fireEvent.click(
			within(await row('my_wiki')).getByRole('button', {
				name: /Paste address/
			})
		);
		const form = await screen.findByRole('form', {
			name: 'Finish signing in to my_wiki'
		});
		await fireEvent.input(within(form).getByLabelText(/Address of the page/), {
			target: { value: 'http://127.0.0.1:33418/callback?code=c&state=s' }
		});
		await fireEvent.submit(form);
		await waitFor(() =>
			expect(completeMock).toHaveBeenCalledWith(
				undefined,
				'11111111-1111-4111-8111-111111111111',
				'http://127.0.0.1:33418/callback?code=c&state=s'
			)
		);
		expect(await screen.findByText('my_wiki connected.')).toBeTruthy();
	});
});

describe('add, enable and remove', () => {
	const fill = async (name: string, url: string) => {
		await fireEvent.input(screen.getByLabelText('Server address'), {
			target: { value: url }
		});
		await fireEvent.input(screen.getByLabelText('Server name'), {
			target: { value: name }
		});
	};

	it('adds a server by the personal route with a my_ name, and offers only OAuth or none', async () => {
		render(PersonalMcpServers);
		await screen.findByRole('list');
		const radios = screen.getAllByRole('radio').map((r) => (r as HTMLInputElement).value);
		expect(radios).toEqual(['oauth', 'none']);
		await fill('my_notes', 'https://notes.example.com/mcp');
		await fireEvent.submit(screen.getByRole('form', { name: 'Add a personal MCP server' }));
		await waitFor(() =>
			expect(createMock).toHaveBeenCalledWith(undefined, {
				name: 'my_notes',
				url: 'https://notes.example.com/mcp',
				transport: 'http',
				auth_kind: 'oauth',
				oauth_callback: 'web',
				enabled: true
			})
		);
		expect(await screen.findByText('my_notes added. Connect it to sign in.')).toBeTruthy();
	});

	it('refuses a name without the my_ prefix before calling the API', async () => {
		render(PersonalMcpServers);
		await screen.findByRole('list');
		await fill('wiki', 'https://notes.example.com/mcp');
		await fireEvent.submit(screen.getByRole('form', { name: 'Add a personal MCP server' }));
		expect(createMock).not.toHaveBeenCalled();
		expect(screen.getByText('A personal server’s name starts with my_.')).toBeTruthy();
	});

	it('shows the API’s refusal text when an add fails', async () => {
		createMock.mockRejectedValue(problem(409, 'you already have 10 servers'));
		render(PersonalMcpServers);
		await screen.findByRole('list');
		await fill('my_notes', 'https://notes.example.com/mcp');
		await fireEvent.submit(screen.getByRole('form', { name: 'Add a personal MCP server' }));
		expect((await screen.findByRole('alert')).textContent).toContain('you already have 10 servers');
	});

	it('toggles enabled through the personal patch route', async () => {
		render(PersonalMcpServers);
		await fireEvent.click(within(await row('my_wiki')).getByRole('checkbox'));
		await waitFor(() => expect(patchMock).toHaveBeenCalledWith(undefined, '11111111-1111-4111-8111-111111111111', { enabled: false }));
	});

	it('deletes after a confirmation', async () => {
		render(PersonalMcpServers);
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /Delete/ }));
		const dialog = await screen.findByRole('alertdialog', {
			name: 'Delete my_wiki?'
		});
		expect(deleteMock).not.toHaveBeenCalled();
		await fireEvent.click(within(dialog).getByRole('button', { name: 'Delete' }));
		await waitFor(() => expect(deleteMock).toHaveBeenCalledWith(undefined, '11111111-1111-4111-8111-111111111111'));
	});

	it('shows a delete refusal and reloads on a 404', async () => {
		deleteMock.mockRejectedValue(problem(404, 'gone'));
		render(PersonalMcpServers);
		await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: /Delete/ }));
		await fireEvent.click(
			within(await screen.findByRole('alertdialog')).getByRole('button', {
				name: 'Delete'
			})
		);
		expect((await screen.findByRole('alert')).textContent).toContain('That server is already gone.');
		expect(listMock).toHaveBeenCalledTimes(2);
	});
});

describe('Escape on a confirm (IMM-2803)', () => {
	it('closes Connect, Disconnect and Delete without calling the server', async () => {
		listMock.mockResolvedValue([server({ status: 'connected', oauth_connected: true })]);
		render(PersonalMcpServers);
		for (const [button, title] of [
			[/^Reconnect/, 'Reconnect my_wiki?'],
			[/Disconnect/, 'Disconnect my_wiki?'],
			[/Delete/, 'Delete my_wiki?']
		] as const) {
			await fireEvent.click(within(await row('my_wiki')).getByRole('button', { name: button }));
			await fireEvent.keyDown(await screen.findByRole('alertdialog', { name: title }), { key: 'Escape' });
			expect(screen.queryByRole('alertdialog')).toBeNull();
		}
		expect(connectMock).not.toHaveBeenCalled();
		expect(disconnectMock).not.toHaveBeenCalled();
		expect(deleteMock).not.toHaveBeenCalled();
	});
});

describe('the sign-in outcome', () => {
	it('shows a connected callback once and hands it back', async () => {
		const handled = vi.fn();
		render(PersonalMcpServers, {
			callback: { result: 'connected', server: 'my_wiki', error: '' },
			onCallbackHandled: handled
		});
		expect(await screen.findByText(/Connected my_wiki\./)).toBeTruthy();
		expect(handled).toHaveBeenCalledTimes(1);
	});

	it('shows an error callback with its fixed text', async () => {
		render(PersonalMcpServers, {
			callback: { result: 'error', server: 'my_wiki', error: 'denied' }
		});
		expect((await screen.findByRole('alert')).textContent).toContain('The sign-in was cancelled or refused at the server.');
	});
});
