import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/svelte';
import ProjectMcpTools from './ProjectMcpTools.svelte';
import ProjectMcpServers from './ProjectMcpServers.svelte';
import { ApiError } from '$lib/api';
import { getMcpTools, listMcpServers, setMcpTools, type McpServer, type McpToolsView } from '$lib/api/mcpServers';

vi.mock('$lib/api/mcpServers', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, getMcpTools: vi.fn(), setMcpTools: vi.fn(), listMcpServers: vi.fn() };
});
vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return { ...actual, listProjectSecrets: vi.fn(async () => []) };
});
vi.mock('$lib/api/huddleMail', () => ({ getHuddleMail: vi.fn(() => new Promise(() => {})), setHuddleMail: vi.fn() }));

const getMock = vi.mocked(getMcpTools);
const putMock = vi.mocked(setMcpTools);
const PROJECT = '33333333-3333-4333-8333-333333333333';
const SERVER = '11111111-1111-4111-8111-111111111111';

const TOOLS = [
	{ name: 'add_tasks', description: 'Add tasks' },
	{ name: 'find_tasks' },
	{ name: 'delete_object', description: 'Delete anything' }
];
const view = (over: Partial<McpToolsView> = {}): McpToolsView => ({ all: true, selected: [], tools: TOOLS, ...over });

beforeEach(() => {
	vi.clearAllMocks();
	getMock.mockResolvedValue(view());
	putMock.mockImplementation(async (_c, _p, _s, tools) => (tools === null ? { all: true, selected: [] } : { all: false, selected: tools }));
});
afterEach(cleanup);

const isOff = (el: HTMLElement) => (el as HTMLButtonElement).disabled;
const isChecked = (el: HTMLElement) => (el as HTMLInputElement).checked;

const mount = (props: Record<string, unknown> = {}) =>
	render(ProjectMcpTools, { projectID: PROJECT, serverID: SERVER, serverName: 'todoist', canManage: true, ...props });
const open = async () => {
	await fireEvent.click(screen.getByRole('button', { name: /Tools/ }));
	await screen.findByRole('group', { name: 'Tools of todoist' });
};

describe('the tool selection panel (IMM-2870)', () => {
	it('reads nothing until it is opened, then reads once', async () => {
		mount();
		expect(getMock).not.toHaveBeenCalled();
		await open();
		expect(getMock).toHaveBeenCalledWith(undefined, PROJECT, SERVER);
		await fireEvent.click(screen.getByRole('button', { name: /Tools/ }));
		await open();
		expect(getMock).toHaveBeenCalledTimes(1);
	});

	it('starts on All tools with the tool list hidden, and Save is off until something changes', async () => {
		mount();
		await open();
		expect(isChecked(screen.getByRole('checkbox', { name: /All tools/ }))).toBe(true);
		expect(screen.queryByRole('list', { name: 'Tools' })).toBeNull();
		expect(isOff(screen.getByRole('button', { name: 'Save tools' }))).toBe(true);
		expect(screen.getByRole('button', { name: /Tools/, expanded: true }).textContent).toContain('All tools');
	});

	it('unticking All tools lists the server\'s tools, unticked, and Save needs at least one', async () => {
		mount();
		await open();
		await fireEvent.click(screen.getByRole('checkbox', { name: /All tools/ }));
		const list = screen.getByRole('list', { name: 'Tools' });
		const boxes = within(list).getAllByRole('checkbox');
		expect(boxes.map((b) => (b as HTMLInputElement).checked)).toEqual([false, false, false]);
		expect(within(list).getByText('Add tasks')).toBeTruthy();
		expect(screen.getByText(/Tick at least one tool/)).toBeTruthy();
		expect(isOff(screen.getByRole('button', { name: 'Save tools' }))).toBe(true);
		await fireEvent.click(boxes[0]);
		expect(isOff(screen.getByRole('button', { name: 'Save tools' }))).toBe(false);
	});

	it('saves exactly the ticked names and shows the count', async () => {
		mount();
		await open();
		await fireEvent.click(screen.getByRole('checkbox', { name: /All tools/ }));
		const boxes = within(screen.getByRole('list', { name: 'Tools' })).getAllByRole('checkbox');
		await fireEvent.click(boxes[0]);
		await fireEvent.click(boxes[1]);
		await fireEvent.click(screen.getByRole('button', { name: 'Save tools' }));
		await waitFor(() => expect(putMock).toHaveBeenCalledWith(undefined, PROJECT, SERVER, ['add_tasks', 'find_tasks']));
		await waitFor(() => expect(screen.getByRole('button', { name: /Tools/, expanded: true }).textContent).toContain('2 selected'));
		// Saved: nothing left to save, and the list is still showing.
		expect(isOff(screen.getByRole('button', { name: 'Save tools' }))).toBe(true);
		expect(within(screen.getByRole('list', { name: 'Tools' })).getAllByRole('checkbox')).toHaveLength(3);
	});

	it('All tools clears the choice (null)', async () => {
		getMock.mockResolvedValue(view({ all: false, selected: ['find_tasks'] }));
		mount();
		await open();
		await fireEvent.click(screen.getByRole('checkbox', { name: /All tools/ }));
		await fireEvent.click(screen.getByRole('button', { name: 'Save tools' }));
		await waitFor(() => expect(putMock).toHaveBeenCalledWith(undefined, PROJECT, SERVER, null));
		await waitFor(() => expect(screen.queryByRole('list', { name: 'Tools' })).toBeNull());
	});

	it('shows a saved choice ticked, and a saved name the server no longer lists, which can be removed', async () => {
		getMock.mockResolvedValue(view({ all: false, selected: ['find_tasks', 'gone_tool'] }));
		mount();
		await open();
		const list = screen.getByRole('list', { name: 'Tools' });
		const boxes = within(list).getAllByRole('checkbox') as HTMLInputElement[];
		expect(boxes.map((b) => b.checked)).toEqual([false, true, false, true]);
		expect(within(list).getByText('gone_tool')).toBeTruthy();
		expect(within(list).getByText(/does not list this tool now/)).toBeTruthy();
		await fireEvent.click(boxes[3]);
		await fireEvent.click(screen.getByRole('button', { name: 'Save tools' }));
		await waitFor(() => expect(putMock).toHaveBeenCalledWith(undefined, PROJECT, SERVER, ['find_tasks']));
	});

	it('says why the tools could not be listed and keeps the choice', async () => {
		getMock.mockResolvedValue({ all: false, selected: ['find_tasks'], tools_error: 'the server needs to be connected first' });
		mount();
		await open();
		expect(screen.getByText(/the server needs to be connected first/)).toBeTruthy();
		// The saved name is still shown, so it can be kept or removed.
		expect(within(screen.getByRole('list', { name: 'Tools' })).getByText('find_tasks')).toBeTruthy();
	});

	it('shows a failed read and a failed save, and keeps the draft on a failed save', async () => {
		getMock.mockRejectedValueOnce(new ApiError(404, 'GET x', { status: 404, title: 'Not Found', detail: 'no such MCP server' } as never));
		mount();
		await open();
		expect((await screen.findByRole('alert')).textContent).toContain('no such MCP server');
		cleanup();

		putMock.mockRejectedValueOnce(new ApiError(422, 'PUT x', { status: 422, title: 'x', detail: 'select at most 500 tools' } as never));
		mount();
		await open();
		await fireEvent.click(screen.getByRole('checkbox', { name: /All tools/ }));
		await fireEvent.click(within(screen.getByRole('list', { name: 'Tools' })).getAllByRole('checkbox')[2]);
		await fireEvent.click(screen.getByRole('button', { name: 'Save tools' }));
		expect((await screen.findByRole('alert')).textContent).toContain('select at most 500 tools');
		expect((within(screen.getByRole('list', { name: 'Tools' })).getAllByRole('checkbox')[2] as HTMLInputElement).checked).toBe(true);
		expect(isOff(screen.getByRole('button', { name: 'Save tools' }))).toBe(false);
	});

	it('is read-only without canManage: no Save, every box disabled', async () => {
		getMock.mockResolvedValue(view({ all: false, selected: ['find_tasks'] }));
		mount({ canManage: false });
		await open();
		expect(screen.queryByRole('button', { name: 'Save tools' })).toBeNull();
		const boxes = screen.getAllByRole('checkbox') as HTMLInputElement[];
		expect(boxes.length).toBeGreaterThan(1);
		expect(boxes.every((b) => b.disabled)).toBe(true);
	});
});

describe('the panel in the project\'s server list (IMM-2870)', () => {
	const server = (over: Partial<McpServer> = {}): McpServer => ({
		id: SERVER,
		name: 'todoist',
		tier: 'project',
		url: 'https://ai.todoist.net/mcp',
		transport: 'http',
		auth_kind: 'none',
		oauth_callback: 'web',
		enabled: true,
		status: 'connected',
		status_detail: '',
		oauth_connected: false,
		client_secret_set: false,
		created_by: 'u1',
		updated_by: 'u1',
		created_at: '2026-11-23T00:00:00Z',
		updated_at: '2026-11-23T00:00:00Z',
		...over
	});

	it('every row of the project\'s list has a Tools button, an inherited one too', async () => {
		vi.mocked(listMcpServers).mockResolvedValue([server(), server({ id: '22222222-2222-4222-8222-222222222222', name: 'wiki', tier: 'organization' })]);
		render(ProjectMcpServers, { projectID: PROJECT, canManage: true });
		const list = await screen.findByRole('list', { name: 'MCP servers' });
		expect(within(list).getAllByRole('button', { name: /Tools/ })).toHaveLength(2);
		// Opening one reads that server's tools by its id.
		await fireEvent.click(within(list).getAllByRole('button', { name: /Tools/ })[1]);
		await waitFor(() => expect(getMock).toHaveBeenCalledWith(undefined, PROJECT, '22222222-2222-4222-8222-222222222222'));
	});
});
