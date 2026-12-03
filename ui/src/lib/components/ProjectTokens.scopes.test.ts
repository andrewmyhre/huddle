import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen, fireEvent, waitFor, within } from '@testing-library/svelte';
import { createRawSnippet } from 'svelte';
import ProjectTokens from './ProjectTokens.svelte';
import {
	listProjectTokens,
	createProjectToken,
	listOrganizationTokens,
	createOrganizationToken,
	revokeOrganizationToken,
	listInstallTokens,
	createInstallToken,
	revokeInstallToken,
	ApiError,
	type ProjectToken,
	type OrganizationToken,
	type InstallToken
} from '$lib/api';
import { dayFromNow, endOfDay } from './tokenExpiry';

vi.mock('$lib/api', async (importOriginal) => {
	const actual = (await importOriginal()) as Record<string, unknown>;
	return {
		...actual,
		listProjectTokens: vi.fn(),
		createProjectToken: vi.fn(),
		listOrganizationTokens: vi.fn(),
		createOrganizationToken: vi.fn(),
		revokeOrganizationToken: vi.fn(),
		listInstallTokens: vi.fn(),
		createInstallToken: vi.fn(),
		revokeInstallToken: vi.fn()
	};
});

const ORG = '44444444-4444-4444-8444-444444444444';
const SECRET = 'hgo_' + 'B'.repeat(43);

const orgToken: OrganizationToken = {
	id: '55555555-5555-4555-8555-555555555555',
	organization_id: ORG,
	name: 'backend',
	role: 'Agent Client',
	permissions: [],
	status: 'active',
	created_by: 'u1',
	created_at: '2026-11-01T00:00:00Z',
	last_used_at: null,
	expires_at: null,
	revoked_at: null,
	rotated_at: null
};
const orgRevoked: OrganizationToken = { ...orgToken, id: '66666666-6666-4666-8666-666666666666', name: 'gone', status: 'revoked', revoked_at: '2026-11-03T00:00:00Z' };
const installToken: InstallToken = {
	id: '77777777-7777-4777-8777-777777777777',
	name: 'ops-read',
	role: 'Custom',
	permissions: ['Users: Read'],
	status: 'active',
	created_by: 'admin',
	created_at: '2026-11-01T00:00:00Z',
	last_used_at: null,
	expires_at: '2027-01-01T00:00:00Z',
	revoked_at: null,
	rotated_at: null
};

beforeEach(() => {
	vi.clearAllMocks();
	vi.mocked(listOrganizationTokens).mockResolvedValue([]);
	vi.mocked(listInstallTokens).mockResolvedValue([]);
	vi.mocked(createOrganizationToken).mockResolvedValue({ token: orgToken, secret: SECRET });
	vi.mocked(createInstallToken).mockResolvedValue({ token: installToken, secret: SECRET });
	vi.mocked(revokeOrganizationToken).mockResolvedValue(undefined);
	vi.mocked(revokeInstallToken).mockResolvedValue(undefined);
});

afterEach(() => vi.useRealTimers());

const name = (v: string) => fireEvent.input(screen.getByLabelText('Token name'), { target: { value: v } });
const submit = () => fireEvent.click(screen.getByRole('button', { name: 'Create token' }));
const expiresInput = () => screen.getByLabelText(/^Expires on/) as HTMLInputElement;
const tick = (label: string) => screen.queryByRole('checkbox', { name: label }) as HTMLInputElement | null;

describe('organization scope (IMM-2843)', () => {
	const mount = () => render(ProjectTokens, { props: { scope: 'organization', organizationID: ORG } });

	it('lists the organization’s tokens, never the project’s, and offers revoke on live ones only', async () => {
		vi.mocked(listOrganizationTokens).mockResolvedValue([orgToken, orgRevoked]);
		mount();
		expect(await screen.findByText('backend')).toBeTruthy();
		expect(listOrganizationTokens).toHaveBeenCalledWith(undefined, ORG);
		expect(listProjectTokens).not.toHaveBeenCalled();
		expect(screen.queryByTestId('project-id')).toBeNull();
		const rows = screen.getAllByRole('listitem');
		expect(within(rows[0]).getByRole('button', { name: 'Revoke' })).toBeTruthy();
		expect(within(rows[1]).queryByRole('button', { name: 'Revoke' })).toBeNull();
	});

	it('defaults the expiry to 90 days out, optional: the token is sent with that day, or with none once cleared', async () => {
		vi.useFakeTimers({ toFake: ['Date'] });
		vi.setSystemTime(new Date(2026, 10, 27, 12, 0, 0));
		mount();
		await screen.findByText('No tokens yet.');
		expect(expiresInput().value).toBe('2027-02-25');
		expect(expiresInput().required).toBe(false);
		fireEvent.input(expiresInput(), { target: { value: '2027-01-15' } });
		name('backend');
		submit();
		await waitFor(() => expect(createOrganizationToken).toHaveBeenCalled());
		const first = vi.mocked(createOrganizationToken).mock.calls[0][2];
		expect(first).toEqual({ name: 'backend', role: 'Agent Client', expires_at: endOfDay('2027-01-15').toISOString() });

		// Cleared: never expires, and nothing is sent.
		await fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
		expect(expiresInput().value).toBe('2027-02-25'); // reset to the default after a create
		fireEvent.input(expiresInput(), { target: { value: '' } });
		name('forever');
		submit();
		await waitFor(() => expect(createOrganizationToken).toHaveBeenCalledTimes(2));
		expect(vi.mocked(createOrganizationToken).mock.calls[1][2]).toEqual({ name: 'forever', role: 'Agent Client' });
	});

	it('offers Projects: Create on a custom set only: never beside a preset, and a preset drops it', async () => {
		mount();
		await screen.findByText('No tokens yet.');
		// A preset is active: no Projects group at all.
		expect(screen.queryByRole('group', { name: 'Projects' })).toBeNull();
		expect(tick('Create projects')).toBeNull();

		fireEvent.click(screen.getByRole('button', { name: 'Custom' }));
		expect(screen.getByRole('group', { name: 'Projects' })).toBeTruthy();
		fireEvent.click(tick('Create projects')!);
		name('maker');
		submit();
		await waitFor(() => expect(createOrganizationToken).toHaveBeenCalled());
		const sent = vi.mocked(createOrganizationToken).mock.calls[0][2];
		expect(sent.role).toBeUndefined();
		expect(sent.permissions).toContain('Projects: Create');

		// Choosing a preset again hides the group and removes the permission.
		await fireEvent.click(await screen.findByRole('button', { name: 'Done' }));
		fireEvent.click(screen.getByRole('button', { name: 'Custom' }));
		fireEvent.click(tick('Create projects')!);
		fireEvent.click(screen.getByRole('button', { name: /^Project Agent Client/ }));
		expect(screen.queryByRole('group', { name: 'Projects' })).toBeNull();
		name('plain');
		submit();
		await waitFor(() => expect(createOrganizationToken).toHaveBeenCalledTimes(2));
		const second = vi.mocked(createOrganizationToken).mock.calls[1][2];
		expect(second.role).toBe('Project Agent Client');
		expect(second.permissions).toBeUndefined();
	});

	it('shows the secret once with a copy button and says it will not be seen again', async () => {
		const writeText = vi.fn().mockResolvedValue(undefined);
		Object.defineProperty(navigator, 'clipboard', { value: { writeText }, configurable: true });
		vi.mocked(listOrganizationTokens).mockResolvedValue([orgToken]);
		mount();
		await screen.findByText('backend');
		name('another');
		submit();
		const reveal = await screen.findByRole('region', { name: 'New token secret' });
		expect(within(reveal).getByText(/You will not see it again/)).toBeTruthy();
		expect((within(reveal).getByLabelText('Secret') as HTMLInputElement).value).toBe(SECRET);
		fireEvent.click(within(reveal).getByRole('button', { name: 'Copy' }));
		await waitFor(() => expect(writeText).toHaveBeenCalledWith(SECRET));
		expect(within(reveal).getByRole('button', { name: 'Copied' })).toBeTruthy();
		// The list never carries it, and dismissing removes it from the page.
		expect(within(screen.getByRole('list', { name: 'Tokens' })).queryByText(SECRET)).toBeNull();
		fireEvent.click(within(reveal).getByRole('button', { name: 'Done' }));
		expect(screen.queryByDisplayValue(SECRET)).toBeNull();
		expect(document.body.textContent).not.toContain(SECRET);
	});

	it('revokes behind a confirmation, on the organization route', async () => {
		vi.mocked(listOrganizationTokens).mockResolvedValue([orgToken]);
		mount();
		await screen.findByText('backend');
		fireEvent.click(screen.getByRole('button', { name: 'Revoke' }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Revoke “backend”?' });
		expect(revokeOrganizationToken).not.toHaveBeenCalled();
		fireEvent.click(within(dialog).getByRole('button', { name: 'Revoke' }));
		await waitFor(() => expect(revokeOrganizationToken).toHaveBeenCalledWith(undefined, ORG, orgToken.id));
	});

	it('says the organization has the name when the server answers 409', async () => {
		vi.mocked(createOrganizationToken).mockRejectedValue(new ApiError(409, 'POST x', { type: 'about:blank', status: 409, title: 'Conflict' }));
		mount();
		await screen.findByText('No tokens yet.');
		name('backend');
		submit();
		expect((await screen.findByRole('alert')).textContent).toContain('This organization already has a token with that name');
	});

	it('renders a rowActions slot beside Revoke for live tokens only, and nothing without one', async () => {
		vi.mocked(listOrganizationTokens).mockResolvedValue([orgToken, orgRevoked]);
		const rowActions = createRawSnippet<[ProjectToken | OrganizationToken | InstallToken]>((t) => ({ render: () => `<button type="button">Act on ${t().name}</button>` }));
		render(ProjectTokens, { props: { scope: 'organization', organizationID: ORG, rowActions } });
		await screen.findByText('backend');
		expect(screen.getByRole('button', { name: 'Act on backend' })).toBeTruthy();
		expect(screen.queryByRole('button', { name: 'Act on gone' })).toBeNull();
	});
});

describe('install scope (IMM-2843)', () => {
	const mount = () => render(ProjectTokens, { props: { scope: 'install' } });
	const SIX = ['Organizations', 'Activity counts', 'Users', 'Install providers', 'Install MCP servers', 'Harness images'];

	it('offers exactly the six operator reads, no presets and no project grid', async () => {
		mount();
		await screen.findByText('No tokens yet.');
		expect(listInstallTokens).toHaveBeenCalledWith();
		expect(screen.getAllByRole('checkbox').map((c) => (c.closest('label') as HTMLElement).textContent?.trim())).toEqual(SIX);
		expect(screen.queryByRole('group', { name: 'Presets' })).toBeNull();
		expect(screen.queryByRole('button', { name: 'Custom' })).toBeNull();
		expect(screen.queryByRole('group', { name: 'Sessions' })).toBeNull();
		expect(screen.queryByRole('group', { name: 'Projects' })).toBeNull();
	});

	it('requires an expiry, defaulting to 90 days and capped at 365 days', async () => {
		vi.useFakeTimers({ toFake: ['Date'] });
		vi.setSystemTime(new Date(2026, 10, 27, 12, 0, 0));
		mount();
		await screen.findByText('No tokens yet.');
		const exp = expiresInput();
		expect(exp.value).toBe('2027-02-25');
		expect(exp.required).toBe(true);
		expect(exp.max).toBe(dayFromNow(365));
		fireEvent.click(tick('Users')!);
		name('ops-read');
		const create = screen.getByRole('button', { name: 'Create token' }) as HTMLButtonElement;
		expect(create.disabled).toBe(false);

		fireEvent.input(exp, { target: { value: dayFromNow(366) } });
		expect((await screen.findByTestId('expiry-problem')).textContent).toMatch(/at most 365 days/);
		expect(create.disabled).toBe(true);

		fireEvent.input(exp, { target: { value: '' } });
		expect((await screen.findByTestId('expiry-problem')).textContent).toMatch(/must expire/);
		expect(create.disabled).toBe(true);

		fireEvent.input(exp, { target: { value: dayFromNow(365) } });
		await waitFor(() => expect(screen.queryByTestId('expiry-problem')).toBeNull());
		expect(create.disabled).toBe(false);
	});

	it('creates with the ticked set and a bounded expiry, never a role', async () => {
		mount();
		await screen.findByText('No tokens yet.');
		expect((screen.getByRole('button', { name: 'Create token' }) as HTMLButtonElement).disabled).toBe(true); // nothing ticked
		fireEvent.click(tick('Users')!);
		fireEvent.click(tick('Organizations')!);
		name('ops-read');
		submit();
		await waitFor(() => expect(createInstallToken).toHaveBeenCalled());
		const sent = vi.mocked(createInstallToken).mock.calls[0][1];
		expect(sent.name).toBe('ops-read');
		expect([...(sent.permissions ?? [])].sort()).toEqual(['Organizations: Read', 'Users: Read']);
		expect(Object.keys(sent).sort()).toEqual(['expires_at', 'name', 'permissions']);
		expect(Date.parse(sent.expires_at)).toBeGreaterThan(Date.now());
		expect(Date.parse(sent.expires_at)).toBeLessThan(Date.now() + 365 * 86_400_000);
		const reveal = await screen.findByRole('region', { name: 'New token secret' });
		expect(within(reveal).getByText(/You will not see it again/)).toBeTruthy();
		expect((within(reveal).getByLabelText('Secret') as HTMLInputElement).value).toBe(SECRET);
	});

	it('lists with status and revokes behind a confirmation', async () => {
		vi.mocked(listInstallTokens).mockResolvedValue([installToken]);
		mount();
		await screen.findByText('ops-read');
		fireEvent.click(screen.getByRole('button', { name: 'Revoke' }));
		const dialog = await screen.findByRole('alertdialog', { name: 'Revoke “ops-read”?' });
		fireEvent.click(within(dialog).getByRole('button', { name: 'Revoke' }));
		await waitFor(() => expect(revokeInstallToken).toHaveBeenCalledWith(undefined, installToken.id));
	});

	it('shows the server’s refusal when the create is refused', async () => {
		vi.mocked(createInstallToken).mockRejectedValue(new ApiError(403, 'POST x', { type: 'about:blank', status: 403, title: 'Forbidden', detail: 'not held' }));
		mount();
		await screen.findByText('No tokens yet.');
		fireEvent.click(tick('Users')!);
		name('ops-read');
		submit();
		expect((await screen.findByRole('alert')).textContent).toContain('You do not have permission');
	});
});
