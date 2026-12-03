import { describe, it, expect, vi, beforeEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import ProjectTokens from './ProjectTokens.svelte';
import {
	listProjectTokens,
	createProjectToken,
	revokeProjectToken,
	ApiError,
	type ProjectToken
} from '$lib/api';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectTokens: vi.fn(),
		createProjectToken: vi.fn(),
		revokeProjectToken: vi.fn()
	};
});

const listMock = vi.mocked(listProjectTokens);
const createMock = vi.mocked(createProjectToken);
const revokeMock = vi.mocked(revokeProjectToken);

const PROJECT = '33333333-3333-4333-8333-333333333333';
const SECRET = 'hgo_' + 'A'.repeat(43);
const SLUG = 'acme-app-project';

const active: ProjectToken = {
	id: '55555555-5555-4555-8555-555555555555',
	name: 'acme-app',
	role: 'Agent Client',
	permissions: [],
	status: 'active',
	created_by: '100000000000000000001',
	created_at: '2026-11-01T00:00:00Z',
	last_used_at: null,
	expires_at: null,
	revoked_at: null,
	rotated_at: null
};
const expired: ProjectToken = { ...active, id: '66666666-6666-4666-8666-666666666666', name: 'old', status: 'expired', expires_at: '2026-11-02T00:00:00Z' };
const revoked: ProjectToken = {
	...active,
	id: '77777777-7777-4777-8777-777777777777',
	name: 'gone',
	role: 'Project Agent Client',
	status: 'revoked',
	revoked_at: '2026-11-03T00:00:00Z',
	rotated_at: null
};

beforeEach(() => {
	vi.clearAllMocks();
	listMock.mockResolvedValue([]);
	createMock.mockResolvedValue({ token: active, secret: SECRET });
	revokeMock.mockResolvedValue(undefined);
});

function row(name: string): HTMLElement {
	const item = screen.getByText(name).closest('li');
	if (!item) throw new Error(`no row for ${name}`);
	return item as HTMLElement;
}

describe('ProjectTokens', () => {
	it('shows the project slug and id to use in a request path', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		expect(screen.getByTestId('project-slug').textContent).toBe(SLUG);
		expect(screen.getByTestId('project-id').textContent).toBe(PROJECT);
		expect(screen.getByText(`/api/v1/projects/${PROJECT}/sessions`)).toBeTruthy();
		await screen.findByText('No tokens yet.');
	});

	it('lists tokens with their status, never a secret, and offers revoke only for live ones', async () => {
		listMock.mockResolvedValue([active, expired, revoked]);
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });

		expect(await screen.findByText('acme-app')).toBeTruthy();
		expect(listMock).toHaveBeenCalledWith(undefined, PROJECT);
		expect(within(row('acme-app')).getByText('Active')).toBeTruthy();
		expect(within(row('old')).getByText('Expired')).toBeTruthy();
		expect(within(row('gone')).getByText('Revoked')).toBeTruthy();
		expect(within(row('gone')).getByText('Project Agent Client')).toBeTruthy();
		expect(within(row('acme-app')).getByRole('button', { name: 'Revoke' })).toBeTruthy();
		expect(within(row('old')).getByRole('button', { name: 'Revoke' })).toBeTruthy();
		expect(within(row('gone')).queryByRole('button', { name: 'Revoke' })).toBeNull();
		expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull();
	});

	it('creates an Agent Client token by default and reveals its secret once', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		const agent = screen.getByRole('button', { name: /^Agent Client/ });
		expect(agent.getAttribute('aria-pressed')).toBe('true');
		expect(screen.getByTestId('preset-help').textContent).toContain('Starts sessions and reaches only the ones it started.');

		listMock.mockResolvedValue([active]);
		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'acme-app' } });
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));

		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][1]).toBe(PROJECT);
		expect(createMock.mock.calls[0][2]).toStrictEqual({ name: 'acme-app', role: 'Agent Client' });

		const reveal = await screen.findByRole('region', { name: 'New token secret' });
		expect((within(reveal).getByLabelText('Secret') as HTMLInputElement).value).toBe(SECRET);
		expect(within(reveal).getByText(/You will not see it again/)).toBeTruthy();
		// The list never shows it, and Done drops it for good.
		expect(within(screen.getByRole('list', { name: 'Tokens' })).queryByText(SECRET)).toBeNull();
		fireEvent.click(within(reveal).getByRole('button', { name: 'Done' }));
		await waitFor(() => expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull());
		expect(document.body.innerHTML).not.toContain(SECRET);
	});

	it('sends the chosen role and expiry', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'wide' } });
		fireEvent.click(screen.getByRole('button', { name: /^Project Agent Client/ }));
		fireEvent.input(screen.getByLabelText('Expires on (optional)'), { target: { value: '2027-01-31' } });
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));

		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		const input = createMock.mock.calls[0][2];
		expect(input.role).toBe('Project Agent Client');
		expect(input.expires_at).toBe(new Date('2027-01-31T23:59:59').toISOString());
	});

	it('offers the Project Files Writer role with its description', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'import' } });
		fireEvent.click(screen.getByRole('button', { name: /^Project Files Writer/ }));
		expect(screen.getByTestId('preset-help').textContent).toMatch(/for the import tool/);
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));

		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		expect(createMock.mock.calls[0][2].role).toBe('Project Files Writer');
	});

	const box = (group: string, verb: string) =>
		within(screen.getByRole('group', { name: group })).getByRole('checkbox', { name: verb }) as HTMLInputElement;

	it('fills the grid from each preset, and marks only the preset the grid equals', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		// The default preset: Agent Client holds the Own verbs and Create, no full Read.
		expect(box('Sessions', 'Create').checked).toBe(true);
		expect(box('Sessions', 'Read own').checked).toBe(true);
		expect(box('Sessions', 'Read').checked).toBe(false);
		expect(box('Project files', 'Read').checked).toBe(false);

		fireEvent.click(screen.getByRole('button', { name: /^Project Files Writer/ }));
		expect(box('Project files', 'Read').checked).toBe(true);
		expect(box('Project files', 'Create').checked).toBe(true);
		expect(box('Project files', 'Replace or move').checked).toBe(true);
		expect(box('Project files', 'Delete').checked).toBe(false);
		// The previous preset's ticks are gone, not merged in.
		expect(box('Sessions', 'Create').checked).toBe(false);
		expect(screen.getByRole('button', { name: /^Project Files Writer/ }).getAttribute('aria-pressed')).toBe('true');
		expect(screen.getByRole('button', { name: /^Agent Client/ }).getAttribute('aria-pressed')).toBe('false');

		fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
		expect(box('Project files', 'Read').checked).toBe(false);
	});

	it('sends a hand-ticked set as permissions, with no role', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
		fireEvent.click(box('Sessions', 'Read'));
		fireEvent.click(box('Sessions', 'Create'));
		fireEvent.click(box('Project files', 'Read'));
		expect(screen.getByTestId('preset-help').textContent).toMatch(/A custom set/);
		expect(screen.getByRole('button', { name: /^Agent Client/ }).getAttribute('aria-pressed')).toBe('false');

		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'custom' } });
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));

		await waitFor(() => expect(createMock).toHaveBeenCalledTimes(1));
		const input = createMock.mock.calls[0][2];
		expect(input.role).toBeUndefined();
		expect([...(input.permissions ?? [])].sort()).toEqual(['AgentConversations: Create', 'AgentConversations: Read', 'ProjectFiles: Read']);
	});

	it('edits a preset into a custom set, and back to the preset by ticking it again', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.click(box('Sessions', 'Read'));
		expect(screen.getByRole('button', { name: /^Agent Client/ }).getAttribute('aria-pressed')).toBe('false');
		fireEvent.click(box('Sessions', 'Read'));
		expect(screen.getByRole('button', { name: /^Agent Client/ }).getAttribute('aria-pressed')).toBe('true');
	});

	it('will not create a token with nothing ticked', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'empty' } });
		expect((screen.getByRole('button', { name: 'Create token' }) as HTMLButtonElement).disabled).toBe(false);
		fireEvent.click(screen.getByRole('button', { name: 'Clear' }));
		expect((screen.getByRole('button', { name: 'Create token' }) as HTMLButtonElement).disabled).toBe(true);
		expect(screen.getByTestId('preset-help').textContent).toMatch(/tick at least one/);
	});

	it('offers only grantable permissions: no secrets, egress, tokens or role bindings', async () => {
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');
		const groups = screen.getAllByRole('group').map((g) => g.querySelector('legend')?.textContent).filter(Boolean);
		expect(groups).toEqual(['Permissions', 'Sessions', 'Messages', 'Requests', 'Project files']);
		expect(screen.queryByRole('group', { name: /secret|egress|token|binding/i })).toBeNull();
	});

	it('shows what a custom token holds', async () => {
		listMock.mockResolvedValue([{ ...active, name: 'mine', role: 'Custom', permissions: ['AgentConversations: Read', 'ProjectFiles: Read'] }]);
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('mine');
		expect(within(row('mine')).getByText('Custom')).toBeTruthy();
		expect(within(row('mine')).getByText('Holds: AgentConversations: Read, ProjectFiles: Read')).toBeTruthy();
	});

	it('shows the server\'s refusal of a set above the creator\'s own rights', async () => {
		createMock.mockRejectedValue(new ApiError(403, 'POST tokens', { status: 403, title: 'Forbidden', type: 'about:blank', detail: 'you do not hold ProjectFiles: Delete in this project, so you cannot give it to a token' }));
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');
		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'big' } });
		fireEvent.click(box('Project files', 'Delete'));
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));
		expect((await screen.findByRole('alert')).textContent).toMatch(/you do not hold ProjectFiles: Delete/);
		expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull();
	});

	it('copies the secret', async () => {
		const writeText = vi.fn().mockResolvedValue(undefined);
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'acme-app' } });
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));
		const reveal = await screen.findByRole('region', { name: 'New token secret' });
		fireEvent.click(within(reveal).getByRole('button', { name: 'Copy' }));

		await waitFor(() => expect(writeText).toHaveBeenCalledWith(SECRET));
		expect(await within(reveal).findByRole('button', { name: 'Copied' })).toBeTruthy();
	});

	it('reports a taken name and reveals nothing', async () => {
		createMock.mockRejectedValue(new ApiError(409, 'POST tokens'));
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('No tokens yet.');

		fireEvent.input(screen.getByLabelText('Token name'), { target: { value: 'acme-app' } });
		fireEvent.click(screen.getByRole('button', { name: 'Create token' }));

		expect((await screen.findByRole('alert')).textContent).toMatch(/already has a token with that name/);
		expect(screen.queryByRole('region', { name: 'New token secret' })).toBeNull();
	});

	it('asks before revoking, and revokes on confirm', async () => {
		listMock.mockResolvedValue([active]);
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });
		await screen.findByText('acme-app');

		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Revoke' }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Revoke “acme-app”?' });
		expect(revokeMock).not.toHaveBeenCalled();

		fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }));
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(revokeMock).not.toHaveBeenCalled();

		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Revoke' }));
		fireEvent.keyDown(await screen.findByRole('alertdialog'), { key: 'Escape' });
		await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull());
		expect(revokeMock).not.toHaveBeenCalled();

		listMock.mockResolvedValue([{ ...active, status: 'revoked', revoked_at: '2026-11-13T00:00:00Z' }]);
		fireEvent.click(within(row('acme-app')).getByRole('button', { name: 'Revoke' }));
		fireEvent.click(within(await screen.findByRole('alertdialog', { name: 'Revoke “acme-app”?' })).getByRole('button', { name: 'Revoke' }));

		await waitFor(() => expect(revokeMock).toHaveBeenCalledWith(undefined, PROJECT, active.id));
		expect(await screen.findByText('Revoked')).toBeTruthy();
		expect(within(row('acme-app')).queryByRole('button', { name: 'Revoke' })).toBeNull();
	});

	it('shows a 403 on the list as a message', async () => {
		listMock.mockRejectedValue(new ApiError(403, 'GET tokens'));
		render(ProjectTokens, { props: { projectID: PROJECT, slug: SLUG } });

		expect((await screen.findByRole('alert')).textContent).toMatch(/permission to manage this project’s tokens/);
	});
});
